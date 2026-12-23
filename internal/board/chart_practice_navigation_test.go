package board

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/topdown"
)

func replayStockBar(at time.Time, venue, price string) chartseries.Bar {
	return chartseries.Bar{Row: chartseries.Row{
		At: at, Venue: venue, Segment: "US_REGULAR", Open: price, High: price, Low: price, Close: price,
	}, End: at.Add(time.Hour), Complete: true}
}

func TestPracticeSearchesEarlierWindows(t *testing.T) {
	span := time.Duration(topdown.MarketDays("us", "1h")) * 24 * time.Hour
	after := time.Date(2026, 7, 6, 13, 30, 0, 0, time.UTC)
	before := after.Add(-3 * span)
	nowFunc = func() time.Time { return after.Add(3 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	entry := practiceURL("us", "XYZ", "1h", "", 0)
	jump := entry + "&venue=NASD&jump=" + url.QueryEscape(after.In(kst).Format(practiceDateTime))
	const noCandle = "이 시간단위에는 선택한 시점 이전에 마감한 봉이 없습니다."
	for _, name := range []string{"jump", "previous", "exhausted", "error", "previous error", "nonfirst"} {
		t.Run(name, func(t *testing.T) {
			var reads int
			source := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				reads++
				if (name == "error" || name == "previous error") && reads == 2 {
					return chartseries.Result{}, errors.New("replay test read failed")
				}
				rows := []chartseries.Bar{
					replayStockBar(after, "NASD", "20"), replayStockBar(after.Add(time.Hour), "NASD", "21"),
				}
				if name != "exhausted" {
					rows = append(rows, replayStockBar(before.Add(-2*time.Hour), "NYSE", "8"),
						replayStockBar(before.Add(-time.Hour), "NASD", "9"), replayStockBar(before, "NASD", "10"))
				}
				var result chartseries.Result
				for _, row := range rows {
					if !row.At.Before(q.From) && row.At.Before(q.Until) {
						result.Bars = append(result.Bars, row)
					}
				}
				return result, nil
			})
			h, err := New(&fixture{}, WithChart(source))
			if err != nil {
				t.Fatal(err)
			}
			checkTarget := func(link string) {
				t.Helper()
				page := request(t, h, http.MethodGet, link, false, http.StatusOK)
				if got := chartJSON(t, page).LastT; got != before.Unix() {
					t.Fatalf("landed at %d, want %d", got, before.Unix())
				}
			}
			switch name {
			case "jump":
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, jump, nil))
				if rec.Code != http.StatusSeeOther {
					t.Fatalf("jump returned %d after %d reads, want redirect", rec.Code, reads)
				}
				checkTarget(rec.Header().Get("Location"))
			case "previous":
				page := request(t, h, http.MethodGet, entry+"&cursor="+strconv.FormatInt(after.Unix(), 10), false, http.StatusOK)
				checkTarget(practicePageLink(t, page, "이전 봉"))
			case "exhausted":
				page := request(t, h, http.MethodGet, jump, false, http.StatusOK)
				requireText(t, page, noCandle)
				if reads != 13 {
					t.Fatalf("got %d reads, want initial read plus 12 windows", reads)
				}
			case "error", "previous error":
				link := jump
				if name == "previous error" {
					link = entry + "&cursor=" + strconv.FormatInt(after.Unix(), 10)
				}
				page := request(t, h, http.MethodGet, link, false, http.StatusOK)
				requireText(t, page, "차트 봉을 불러오지 못했습니다")
				rejectText(t, page, noCandle)
			case "nonfirst":
				page := request(t, h, http.MethodGet, entry+"&cursor="+strconv.FormatInt(after.Add(time.Hour).Unix(), 10), false, http.StatusOK)
				practicePageLink(t, page, "이전 봉")
				if reads != 1 {
					t.Fatalf("read %d windows for a cursor with an in-window predecessor", reads)
				}
			}
		})
	}
}

func TestPracticeCarriesShownVenueAcrossWindowBoundary(t *testing.T) {
	days := topdown.MarketDays("us", "1h")
	old := time.Date(2026, 6, 1, 13, 30, 0, 0, time.UTC)
	target := old.AddDate(0, 0, days).Add(-time.Hour)
	nowFunc = func() time.Time { return target.Add(2 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	source := practiceChartSource{
		replayStockBar(old, "NASD", "10"),
		replayStockBar(target.AddDate(0, 0, -1), "NYSE", "20"),
		replayStockBar(target, "NASD", "11"),
	}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	entry := practiceWindowURL("us", "XYZ", "1h", strconv.FormatInt(old.Unix(), 10), 0, old.Add(time.Hour))
	page := request(t, h, http.MethodGet, entry, false, http.StatusOK)
	next := htmlLinkQuery(t, practicePageLink(t, page, "다음 봉"))
	if next.Get("venue") != "NASD" || next.Get("cursor") != strconv.FormatInt(target.Unix(), 10) {
		t.Fatalf("next = %v, want NASD at %s", next, target)
	}
	requireText(t, page, `name="venue" value="NASD"`, `action="/symbol/chart/practice?`)
	path := "/symbol/chart?" + next.Encode()
	stepped := chartJSON(t, request(t, h, http.MethodGet, path, false, http.StatusOK))
	if stepped.LastT != target.Unix() || stepped.Bars[len(stepped.Bars)-1].O != "11" {
		t.Fatalf("next page shows %+v", stepped.Bars)
	}
	next.Del("venue")
	defaultPage := request(t, h, http.MethodGet, "/symbol/chart?"+next.Encode(), false, http.StatusOK)
	next.Set("venue", "unknown")
	if got := request(t, h, http.MethodGet, "/symbol/chart?"+next.Encode(), false, http.StatusOK); got != defaultPage {
		t.Fatal("an unknown venue changed the default page")
	}
	if data := chartJSON(t, defaultPage); data.LastT == target.Unix() {
		t.Fatal("fixture did not cross a venue selection boundary")
	}
	for _, tc := range []struct{ market, symbol, venue, segment string }{
		{"kr", "005930", "KRX", "KRX_REGULAR"}, {"upbit", "KRW-BTC", "upbit", ""},
	} {
		row := replayStockBar(target, tc.venue, "1")
		row.Segment = tc.segment
		h, err := New(&fixture{}, WithChart(practiceChartSource{row}), WithChartPractice(&practiceMemory{}))
		if err != nil {
			t.Fatal(err)
		}
		page := request(t, h, http.MethodGet, practiceURL(tc.market, tc.symbol, "1h", "", 0)+"&venue="+tc.venue, false, http.StatusOK)
		if strings.Contains(page, "venue=") || strings.Contains(page, `name="venue"`) {
			t.Fatalf("%s replay carries a venue", tc.market)
		}
	}
}

func htmlLinkQuery(t *testing.T, link string) url.Values {
	t.Helper()
	u, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func TestPracticePreviousOpensFallbackVenueCandle(t *testing.T) {
	now := time.Date(2026, 7, 6, 16, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	days := topdown.MarketDays("us", "1h")
	start, _ := chartDateWindow(now, days)
	olderStart := start.AddDate(0, 0, -days)
	target := olderStart.Add(time.Hour)
	current := now.Add(-time.Hour)
	src := practiceChartSource{
		replayStockBar(olderStart.Add(-time.Hour), "NASD", "9"),
		replayStockBar(target, "NYSE", "10"),
		replayStockBar(current, "NASD", "11"),
	}
	h, err := New(&fixture{}, WithChart(src))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, h, http.MethodGet, practiceURL("us", "XYZ", "1h", "", 0), false, http.StatusOK)
	link := practicePageLink(t, page, "이전 봉")
	prev := chartJSON(t, request(t, h, http.MethodGet, link, false, http.StatusOK))
	if prev.LastT != target.Unix() || htmlLinkQuery(t, link).Get("venue") != "NYSE" {
		t.Fatalf("previous link %s landed at %d, want NYSE at %d", link, prev.LastT, target.Unix())
	}
}

type practiceBinanceReads struct {
	indicatorBinanceSource
	pages int
}

func (s *practiceBinanceReads) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	s.pages++
	return s.indicatorBinanceSource.ClosedUntil(ctx, symbol, tf, cutoff, count)
}

func (s *practiceBinanceReads) ClosedRange(ctx context.Context, symbol, tf string, from, to time.Time) ([]binancepublic.Kline, error) {
	s.pages++
	return s.indicatorBinanceSource.ClosedRange(ctx, symbol, tf, from, to)
}

func TestPracticeBinanceBackwardPageBudget(t *testing.T) {
	now := time.Date(2026, 7, 6, 16, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	src := &practiceBinanceReads{}
	h, err := New(&fixture{}, WithBinance(src))
	if err != nil {
		t.Fatal(err)
	}
	link := practiceURL("binance", "BTCUSDT", "15m", "", 0) +
		"&jump=" + url.QueryEscape(now.In(kst).Format(practiceDateTime))
	page := request(t, h, http.MethodGet, link, false, http.StatusOK)
	requireText(t, page, "이 시간단위에는 선택한 시점 이전에 마감한 봉이 없습니다.")
	const initialPages = 3
	if got := src.pages - initialPages; got != 12 {
		t.Fatalf("made %d extra page reads, want 12", got)
	}
}

func TestPracticeBinancePreviousPrecedesFirstDisplayedCandle(t *testing.T) {
	now := time.Date(2026, 7, 6, 16, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	count := topdown.BinanceCount("1h", topdown.MarketDays("binance", "1h"))
	first := now.Add(-time.Duration(count+8) * time.Hour)
	before := first.Add(-time.Hour)
	bar := func(at time.Time) binancepublic.Kline {
		return binancepublic.Kline{Open: at, Close: at.Add(time.Hour), O: "100", H: "102", L: "98", C: "101"}
	}
	src := indicatorBinanceSource{klines: []binancepublic.Kline{bar(before), bar(first), bar(first.Add(time.Hour))}}
	for i := count - 2; i > 0; i-- {
		src.klines = append(src.klines, bar(now.Add(-time.Duration(i)*time.Hour)))
	}
	h, err := New(&fixture{}, WithBinance(src))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, h, http.MethodGet, practiceURL("binance", "BTCUSDT", "1h", strconv.FormatInt(first.Unix(), 10), 0), false, http.StatusOK)
	link := practicePageLink(t, page, "이전 봉")
	if got := htmlLinkQuery(t, link).Get("cursor"); got != strconv.FormatInt(before.Unix(), 10) {
		t.Fatalf("previous cursor %s, want %d before the first displayed candle", got, before.Unix())
	}
}

func TestPracticeWritesRequireTheRenderedVenueAndCursor(t *testing.T) {
	at := time.Date(2026, 7, 6, 13, 30, 0, 0, time.UTC)
	nowFunc = func() time.Time { return at.Add(3 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	for _, tc := range []struct {
		name   string
		source practiceChartSource
	}{
		{"venue", practiceChartSource{replayStockBar(at, "NYSE", "12")}},
		{"cursor", practiceChartSource{replayStockBar(at.Add(-time.Hour), "NASD", "12")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := &structureMemory{}
			raw, err := New(&fixture{}, WithChart(tc.source), WithChartPractice(mem))
			if err != nil {
				t.Fatal(err)
			}
			h := withOperator(raw, "op@example.com")
			cursor := strconv.FormatInt(at.Unix(), 10)
			plan := strings.Replace(practiceURL("us", "XYZ", "1h", cursor, 0), "/symbol/chart?", "/symbol/chart/practice?", 1)
			structure := structureSaveURL("us", "XYZ", "1h", cursor, cursor)
			forms := []struct {
				name, action string
				values       url.Values
			}{
				{"plan", plan, url.Values{
					"kind": {"order_block"}, "direction": {"bull"}, "top": {"12"}, "bottom": {"11"},
					"stop": {"10"}, "target": {"20"}, "rr_entry": {"11"}, "rr_stop": {"10"}, "rr_target": {"20"}, "deadline": {"5"},
				}},
				{"structure", structure, url.Values{"state": {"kept"}}},
			}
			for _, f := range forms {
				t.Run(f.name, func(t *testing.T) {
					r := httptest.NewRequest(http.MethodPost, f.action+"&venue=NASD", strings.NewReader(f.values.Encode()))
					r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
					r.Header.Set("Origin", "http://"+r.Host)
					rec := httptest.NewRecorder()
					h.ServeHTTP(rec, r)
					if rec.Code != http.StatusConflict || len(mem.rows) != 0 || len(mem.structureRows) != 0 {
						t.Fatalf("status = %d, saved plans = %d, saved structure rows = %d", rec.Code, len(mem.rows), len(mem.structureRows))
					}
					requireText(t, rec.Body.String(), "다시 여세요")
				})
			}
		})
	}
}
