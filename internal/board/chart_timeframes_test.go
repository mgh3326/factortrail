package board

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// madeAPI is a chart API with a traded bar for every slot of the interval asked
// for, except the unproven ones: no row at all, so their bar is incomplete.
type madeAPI struct{ unproven func(time.Time) bool }

func (m madeAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	step := time.Minute
	if q.Interval == chartapi.Interval1d {
		step = 24 * time.Hour
	}
	for at := q.From.UTC().Truncate(step); at.Before(q.To); at = at.Add(step) {
		if m.unproven != nil && m.unproven(at) {
			continue
		}
		price := 100 + int(at.Unix()/3600*7%23)
		bar := chartapi.Bar{Open: strconv.Itoa(price), High: strconv.Itoa(price + 2),
			Low: strconv.Itoa(price - 2), Close: strconv.Itoa(price + 1), Volume: "1"}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed, Bar: &bar})
	}
	return out, nil
}

type madeListing struct{}

func (madeListing) ReadListingVenue(context.Context, string) (string, error) { return "NASD", nil }

// madeNow is a Saturday, so the week's sessions are closed.
var madeNow = time.Date(2026, 12, 12, 12, 30, 0, 0, time.UTC)

func madeHandler(t *testing.T, api madeAPI, options ...Option) http.Handler {
	t.Helper()
	nowFunc = func() time.Time { return madeNow }
	t.Cleanup(func() { nowFunc = time.Now })
	source := chartseries.Readers{API: api, Listing: madeListing{}}
	h, err := New(&fixture{}, append([]Option{WithChart(source)}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com")
}

var madeSymbols = map[string]string{"upbit": "KRW-BTC", "kr": "005930", "us": "AAPL"}

var chartTFLink = regexp.MustCompile(`<a href="([^"]+)" hx-get="[^"]+" hx-target="#symbol-chart" hx-swap="outerHTML"[^>]*>([0-9]+[mhd])</a>`)

// requireSwitch checks the timeframe links of a chart page and that the page
// of tf links to its own practice mode.
func requireSwitch(t *testing.T, page, market, symbol, tf string, want []string) {
	t.Helper()
	var labels []string
	for _, match := range chartTFLink.FindAllStringSubmatch(page, -1) {
		labels = append(labels, match[2])
		if got := html.UnescapeString(match[1]); got != chartLink(market, symbol, match[2]) {
			t.Errorf("%s %s link = %q, want %q", market, match[2], got, chartLink(market, symbol, match[2]))
		}
	}
	if !slices.Equal(labels, want) {
		t.Errorf("%s timeframes = %v, want %v", market, labels, want)
	}
	if got := practicePageLink(t, page, "연습 모드"); got != practiceURL(market, symbol, tf, "", 0) {
		t.Errorf("%s %s practice link = %q", market, tf, got)
	}
}

func TestChartTimeframeSwitchAndPracticeLinksByMarket(t *testing.T) {
	h := madeHandler(t, madeAPI{})
	for market, want := range map[string][]string{
		"upbit": {"15m", "1h", "4h", "12h", "1d"}, "kr": {"15m", "1h", "4h", "1d"}, "us": {"15m", "1h", "4h", "1d"},
	} {
		symbol := madeSymbols[market]
		// Every page carries the whole switch, so the new timeframes are
		// enough: this fixture's periodic prices make 1h and 1d slow.
		for _, tf := range want[2 : len(want)-1] {
			page := request(t, h, http.MethodGet, chartLink(market, symbol, tf), true, http.StatusOK)
			requireSwitch(t, page, market, symbol, tf, want)
		}
	}
	for _, market := range []string{"kr", "us"} {
		link := chartLink(market, madeSymbols[market], "12h")
		request(t, h, http.MethodGet, link, true, http.StatusNotFound)
		request(t, h, http.MethodGet, link+"&practice=1", true, http.StatusNotFound)
		request(t, h, http.MethodGet, chartDataLink(market, madeSymbols[market], "12h"), false, http.StatusNotFound)
	}
	binance, _ := binanceGapFixture(t, WithChartPractice(&practiceMemory{}))
	for _, tf := range []string{"4h", "12h"} {
		page := request(t, binance, http.MethodGet, chartLink("binance", "BTCUSDT", tf), true, http.StatusOK)
		requireSwitch(t, page, "binance", "BTCUSDT", tf, []string{"15m", "1h", "4h", "12h", "1d"})
	}
}

func TestFourHourBarsFollowEachMarketsGrid(t *testing.T) {
	h := madeHandler(t, madeAPI{})
	for market, opens := range map[string][]string{
		"upbit": {"00:00", "04:00", "08:00", "12:00", "16:00", "20:00"},
		"kr":    {"00:00", "04:00"}, // 09:00 and 13:00 KST
		"us":    {"14:30", "18:30"}, // 09:30 and 13:30 in New York, winter
	} {
		t.Run(market, func(t *testing.T) {
			d := chartJSON(t, request(t, h, http.MethodGet, chartLink(market, madeSymbols[market], "4h"), true, http.StatusOK))
			if d.TF != "4h" || d.StepSec != 14400 {
				t.Fatalf("tf %s step %d", d.TF, d.StepSec)
			}
			drawn, shifted := 0, 0
			for _, bar := range d.Bars {
				if bar.S != "ok" {
					continue
				}
				drawn++
				at := time.Unix(bar.T, 0).UTC()
				want := opens
				if market == "kr" && at.Format(time.DateOnly) == "2026-11-19" {
					want = []string{"01:00", "05:00"} // KRX shifted this session one hour later.
					shifted++
				}
				if !slices.Contains(want, at.Format("15:04")) {
					t.Fatalf("4h bar opens at %s UTC, want one of %v", at, want)
				}
			}
			if market == "kr" && shifted != 2 {
				t.Fatalf("drew %d shifted-session bars, want 2", shifted)
			}
			// 40 days hold at least 27 sessions of two bars.
			if drawn < 50 {
				t.Fatalf("drew %d bars", drawn)
			}
		})
	}
}

// A KR or US session holds two 4h bars, too few for a pivot or an FVG, so the
// live and practice pages say so; where pivots can form they are drawn.
func TestOverlaysOnFourAndTwelveHoursAreDrawnOrNamedUnavailable(t *testing.T) {
	h := madeHandler(t, madeAPI{}, WithChartPractice(&practiceMemory{}))
	for _, tc := range []struct {
		market, tf string
		drawn      bool
	}{
		{"upbit", "4h", true}, {"upbit", "12h", true}, {"kr", "4h", false}, {"us", "4h", false},
		{"kr", "1h", true},
	} {
		symbol := madeSymbols[tc.market]
		live := request(t, h, http.MethodGet, chartLink(tc.market, symbol, tc.tf), true, http.StatusOK)
		replay := request(t, h, http.MethodGet, practiceURL(tc.market, symbol, tc.tf, "", 0), false, http.StatusOK)
		d := chartJSON(t, live)
		if got := len(d.Pivots) != 0; got != tc.drawn {
			t.Errorf("%s %s: %d pivots, want drawn=%v", tc.market, tc.tf, len(d.Pivots), tc.drawn)
		}
		if !tc.drawn && (len(d.FVG) != 0 || len(chartJSON(t, replay).Pivots) != 0) {
			t.Errorf("%s %s drew what its note calls unavailable", tc.market, tc.tf)
		}
		for page, body := range map[string]string{"live": live, "practice": replay} {
			if got := strings.Contains(body, sessionFourHourNote); got == tc.drawn {
				t.Errorf("%s %s %s page: unavailable note shown=%v", tc.market, tc.tf, page, got)
			}
		}
	}
}

func TestUpbitTwelveHourBarNeedsAllTwelveHours(t *testing.T) {
	broken := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hole := broken.Add(5 * time.Hour)
	h := madeHandler(t, madeAPI{unproven: func(at time.Time) bool { return at.Equal(hole) }})
	d := chartJSON(t, request(t, h, http.MethodGet, chartLink("upbit", "KRW-BTC", "12h"), true, http.StatusOK))
	if d.StepSec != 43200 {
		t.Fatalf("step %d", d.StepSec)
	}
	states := map[int64]string{}
	for _, bar := range d.Bars {
		at := time.Unix(bar.T, 0).UTC()
		if at.Minute() != 0 || at.Hour()%12 != 0 {
			t.Fatalf("12h bar opens at %s", at)
		}
		states[bar.T] = bar.S
	}
	for at, want := range map[time.Time]string{
		broken.Add(-12 * time.Hour): "ok", broken: "unknown", broken.Add(12 * time.Hour): "ok",
	} {
		if states[at.Unix()] != want {
			t.Errorf("bar %s is %q, want %q", at, states[at.Unix()], want)
		}
	}
}

func TestBinanceTwelveHourChartReadsNativeKlines(t *testing.T) {
	var mu sync.Mutex
	var intervals []string
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		intervals = append(intervals, r.URL.Query().Get("interval")+" "+r.URL.Query().Get("limit"))
		mu.Unlock()
		open := madeNow.Truncate(12 * time.Hour).Add(-12 * time.Hour)
		raw, err := json.Marshal([][]any{{open.UnixMilli(), "1", "3", "1", "2", "1", open.Add(12*time.Hour).UnixMilli() - 1}})
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}))
	h := madeHandler(t, madeAPI{}, WithBinance(&fakeBinance{klines: reader}))
	d := chartJSON(t, request(t, h, http.MethodGet, chartLink("binance", "BTCUSDT", "12h"), true, http.StatusOK))
	if d.StepSec != 43200 || len(d.Bars) != 1 {
		t.Fatalf("12h data: step %d bars %d", d.StepSec, len(d.Bars))
	}
	// 40 days of 12h bars, and one more to drop the open one.
	if !slices.Contains(intervals, "12h 81") {
		t.Fatalf("kline requests = %v", intervals)
	}
}

// practiceRoundTrip walks one replay on tf: step a bar, save a box plan there,
// and read the record back graded on the same timeframe.
func practiceRoundTrip(t *testing.T, h http.Handler, mem *practiceMemory, market, symbol, tf string) {
	t.Helper()
	before := len(mem.rows)
	page := request(t, h, http.MethodGet, practiceURL(market, symbol, tf, "", 0), false, http.StatusOK)
	first := chartJSON(t, page)
	next := practicePageLink(t, page, "다음 봉")
	stepped := request(t, h, http.MethodGet, next, false, http.StatusOK)
	d := chartJSON(t, stepped)
	if d.TF != tf || d.LastT <= first.LastT || !strings.Contains(next, "tf="+tf) {
		t.Fatalf("%s %s step: %s -> tf %s last %d", market, tf, next, d.TF, d.LastT)
	}
	action := regexp.MustCompile(`method="post" action="([^"]+)"`).FindStringSubmatch(stepped)
	if len(action) != 2 {
		t.Fatalf("%s %s: no practice form", market, tf)
	}
	values := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"110"}, "bottom": {"105"},
		"stop": {"100"}, "target": {"130"}, "rr_entry": {"110"}, "rr_stop": {"100"}, "rr_target": {"130"}, "deadline": {"3"},
	}
	r := httptest.NewRequest(http.MethodPost, html.UnescapeString(action[1]), strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != before+1 {
		t.Fatalf("%s %s save: %d, %d rows", market, tf, rec.Code, len(mem.rows))
	}
	row := mem.rows[before]
	if row.TF != tf || row.CursorAt.Unix() != d.LastT {
		t.Fatalf("%s %s stored %+v", market, tf, row)
	}
	saved := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, saved, `data-outcome="pending"`)
	atSave := request(t, h, http.MethodGet, practicePageLink(t, saved, "현재까지 결과 확인"), false, http.StatusOK)
	requireText(t, atSave, `data-outcome="pending"`)
	graded := request(t, h, http.MethodGet, practicePageLink(t, atSave, "다음 5봉"), false, http.StatusOK)
	rejectText(t, graded, `data-outcome="pending"`, `data-outcome="unavailable"`)
}

func TestPracticeReplaysAndRecordsOnIntradayFrames(t *testing.T) {
	for _, tc := range []struct{ market, tf string }{
		{"upbit", "4h"}, {"upbit", "12h"}, {"kr", "4h"}, {"us", "4h"},
		{"upbit", "15m"}, {"kr", "15m"}, {"us", "15m"},
	} {
		t.Run(tc.market+" "+tc.tf, func(t *testing.T) {
			mem := &practiceMemory{}
			h := madeHandler(t, madeAPI{}, WithChartPractice(mem))
			practiceRoundTrip(t, h, mem, tc.market, madeSymbols[tc.market], tc.tf)
		})
	}
	for _, tf := range []string{"15m", "4h", "12h"} {
		t.Run("binance "+tf, func(t *testing.T) {
			mem := &practiceMemory{}
			reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
				step := binancepublic.Intervals[r.URL.Query().Get("interval")]
				var rows [][]any
				for i := 8; i >= 1; i-- {
					open := madeNow.Truncate(step).Add(-time.Duration(i) * step)
					rows = append(rows, []any{open.UnixMilli(), "111", "115", "104", "112", "1", open.Add(step).UnixMilli() - 1})
				}
				raw, err := json.Marshal(rows)
				if err != nil {
					return nil, err
				}
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
			}))
			h := madeHandler(t, madeAPI{}, WithChartPractice(mem), WithBinance(&fakeBinance{klines: reader}))
			practiceRoundTrip(t, h, mem, "binance", "BTCUSDT", tf)
		})
	}
}

// gridSource serves one bar per slot of a market's 4h or 12h grid and keeps the
// spans it was asked for.
type gridSource struct{ spans []chartseries.Span }

func (g *gridSource) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	g.spans = append(g.spans, chartseries.Span{From: q.From, Until: q.Until})
	venue, segment, offsets := "upbit", "", []time.Duration{0, 4 * time.Hour, 8 * time.Hour, 12 * time.Hour, 16 * time.Hour, 20 * time.Hour}
	switch {
	case q.TF == "12h":
		offsets = []time.Duration{0, 12 * time.Hour}
	case q.Market == "kr":
		venue, segment, offsets = "KRX", "KRX_REGULAR", offsets[:2]
	}
	step := chartStep(q.TF)
	out := chartseries.Result{Source: chartseries.Database}
	for day := q.From.UTC().Truncate(24 * time.Hour); day.Before(q.Until); day = day.Add(24 * time.Hour) {
		if q.Market == "kr" && (day.Weekday() == time.Saturday || day.Weekday() == time.Sunday) {
			continue
		}
		for _, offset := range offsets {
			at := day.Add(offset)
			if at.Before(q.From) || !at.Before(q.Until) || at.Add(step).After(q.AsOf) {
				continue
			}
			out.Bars = append(out.Bars, chartseries.Bar{Row: chartseries.Row{At: at, Venue: venue, Segment: segment,
				Open: "1", High: "3", Low: "1", Close: "2"}, End: at.Add(step), Complete: true})
		}
	}
	return out, nil
}

// An old record is graded on bars up to its deadline, which on 4h and 12h can
// be far longer than one read covers.
func TestOldPracticeRecordReadsALongSpanInPieces(t *testing.T) {
	anchor := time.Date(2025, 3, 3, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ market, symbol, tf string }{
		{"upbit", "KRW-BTC", "12h"}, {"upbit", "KRW-BTC", "4h"}, {"kr", "005930", "4h"},
	} {
		t.Run(tc.market+" "+tc.tf, func(t *testing.T) {
			source := &gridSource{}
			row := predictions.PracticeRow{Market: tc.market, Symbol: tc.symbol, TF: tc.tf, CursorAt: anchor, Deadline: predictions.PracticeMaxDeadline}
			bars := server{chart: source}.practiceHistory(context.Background(), row, madeNow)
			if len(source.spans) < 2 || len(bars) <= row.Deadline {
				t.Fatalf("read %d bars in %d pieces", len(bars), len(source.spans))
			}
			for i, b := range bars {
				if i > 0 && !b.At.After(bars[i-1].At) {
					t.Fatalf("bar %d at %s repeats or goes back", i, b.At)
				}
				if tc.market == "upbit" && i > 0 && !b.At.Equal(bars[i-1].End) {
					t.Fatalf("bar lost between %s and %s", bars[i-1].At, b.At)
				}
			}
			for _, span := range source.spans {
				// The stored reader stops at 60,000 minutes and loads an hour past Until.
				if span.Until.Sub(span.From)+time.Hour >= 60000*time.Minute {
					t.Errorf("one read spans %s", span.Until.Sub(span.From))
				}
			}
		})
	}
}

func TestDrawnLineOnTwelveHourChart(t *testing.T) {
	lines := &memLines{}
	h := madeHandler(t, madeAPI{}, WithChartLines(lines))
	post := func(market, symbol, at string, status int) string {
		t.Helper()
		form := url.Values{"market": {market}, "symbol": {symbol}, "tf": {"12h"}, "kind": {"horizontal"}, "t1": {at}, "p1": {"110"}}
		r := httptest.NewRequest(http.MethodPost, "/symbol/chart/lines", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("HX-Request", "true")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		if rec.Code != status {
			t.Fatalf("post = %d, want %d: %.500s", rec.Code, status, rec.Body.String())
		}
		return rec.Body.String()
	}
	open := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	post("upbit", "KRW-BTC", strconv.FormatInt(open.Add(4*time.Hour).Unix(), 10), http.StatusUnprocessableEntity)
	body := post("upbit", "KRW-BTC", strconv.FormatInt(open.Unix(), 10), http.StatusOK)
	if len(lines.rows) != 1 || lines.rows[0].TF != "12h" {
		t.Fatalf("saved %+v", lines.rows)
	}
	d := chartJSON(t, body)
	if len(d.Drawn) != 1 {
		t.Fatalf("drawn = %+v", d.Drawn)
	}
	post("kr", "005930", strconv.FormatInt(open.Unix(), 10), http.StatusNotFound)
}

func TestTopDownPracticeStaysBinanceOnlyAndTakesTwelveHours(t *testing.T) {
	mem := &topDownMemory{}
	h := madeHandler(t, madeAPI{}, WithChartPractice(mem))
	for market, symbol := range madeSymbols {
		page := request(t, h, http.MethodGet, chartLink(market, symbol, "4h"), true, http.StatusOK)
		rejectText(t, page, "하향식 연습")
		request(t, h, http.MethodGet, topDownURL(market, symbol, "4h", "setup"), false, http.StatusNotFound)
	}
	binance, _ := binanceGapFixture(t, WithChartPractice(mem))
	request(t, binance, http.MethodGet, topDownURL("binance", "BTCUSDT", "12h", "setup"), false, http.StatusUnauthorized)
	signedIn := withOperator(binance, "op@example.com")
	page := request(t, signedIn, http.MethodGet, topDownURL("binance", "BTCUSDT", "12h", "setup"), false, http.StatusOK)
	requireText(t, page, `<select name="td_zone_tf"><option>12h</option><option selected>4h</option></select>`,
		`<select name="td_trigger_tf"><option>4h</option><option selected>1h</option></select>`)
}

// The same candles make the same structures whatever their length: the Binance
// fixture serves one series for 1h and 12h.
func TestTwelveHourChartDrawsTheSameStructuresAsOneHour(t *testing.T) {
	h, _ := binanceGapFixture(t)
	read := func(tf string) chartData {
		return chartJSON(t, request(t, h, http.MethodGet, chartLink("binance", "BTCUSDT", tf), true, http.StatusOK))
	}
	one, twelve := read("1h"), read("12h")
	t.Logf("OB %d/%d FVG %d/%d patterns %d/%d pivots %d/%d", len(one.OB), len(twelve.OB), len(one.FVG), len(twelve.FVG),
		len(one.Patterns), len(twelve.Patterns), len(one.Pivots), len(twelve.Pivots))
	if len(twelve.OB) == 0 || len(twelve.OB) != len(one.OB) || len(twelve.FVG) == 0 || len(twelve.FVG) != len(one.FVG) ||
		len(twelve.Patterns) != len(one.Patterns) || len(twelve.Pivots) != len(one.Pivots) {
		t.Fatal("12h draws different structures from 1h")
	}
}

func TestFifteenMinuteChartByMarket(t *testing.T) {
	h := madeHandler(t, madeAPI{})
	for market, symbol := range madeSymbols {
		t.Run(market, func(t *testing.T) {
			page := request(t, h, http.MethodGet, chartLink(market, symbol, "15m"), true, http.StatusOK)
			d := chartJSON(t, page)
			if d.TF != "15m" || d.StepSec != 900 || len(d.Bars) == 0 {
				t.Fatalf("tf=%s step=%d bars=%d", d.TF, d.StepSec, len(d.Bars))
			}
			if got := practicePageLink(t, page, "연습 모드"); got != practiceURL(market, symbol, "15m", "", 0) {
				t.Fatalf("practice link = %s", got)
			}
		})
	}
}

func TestPracticeHistoryDays(t *testing.T) {
	for _, market := range []string{"upbit", "kr", "us", "binance"} {
		for _, tc := range []struct {
			tf         string
			bars, days int
		}{
			{"15m", 96, 3}, {"15m", 97, 4}, {"1h", 25, 4},
			{"4h", 7, 4}, {"1d", 3, 5},
		} {
			if got := practiceHistoryDays(market, tc.tf, tc.bars); got != tc.days {
				t.Errorf("%s %s %d bars = %d days, want %d", market, tc.tf, tc.bars, got, tc.days)
			}
		}
	}
}

func TestBinanceFifteenMinuteChartPagesToSlotLimit(t *testing.T) {
	const step = 15 * time.Minute
	for _, days := range []int{14, 20} {
		t.Run(strconv.Itoa(days), func(t *testing.T) {
			want := min(days*96, chartMaxSlot)
			end := madeNow.Truncate(step)
			first := end.Add(-time.Duration(want) * step)
			next := first
			calls := 0
			reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
				calls++
				q := r.URL.Query()
				startMS, startErr := strconv.ParseInt(q.Get("startTime"), 10, 64)
				endMS, endErr := strconv.ParseInt(q.Get("endTime"), 10, 64)
				limit, limitErr := strconv.Atoi(q.Get("limit"))
				start := time.UnixMilli(startMS)
				until := time.UnixMilli(endMS + 1)
				if days == 14 && calls == 4 {
					if q.Has("startTime") || endErr != nil || limitErr != nil || q.Get("interval") != "15m" ||
						endMS != first.UnixMilli() || limit != indicatorMaxMAPeriod+2 {
						t.Fatalf("invalid warmup request: %s", r.URL.RawQuery)
					}
					until = first
					start = first.Add(-time.Duration(limit-1) * step)
				} else if startErr != nil || endErr != nil || limitErr != nil || q.Get("interval") != "15m" ||
					!start.Equal(next) || until.After(end) || limit < 1 || limit > 500 || until.Sub(start) != time.Duration(limit)*step {
					t.Fatalf("invalid page %d: %s", calls, r.URL.RawQuery)
				}
				if calls <= 3 {
					next = until
				}
				var rows [][]any
				for open := start; open.Before(until); open = open.Add(step) {
					rows = append(rows, []any{open.UnixMilli(), "111", "115", "104", "112", "1", open.Add(step).UnixMilli() - 1})
				}
				raw, err := json.Marshal(rows)
				if err != nil {
					t.Fatal(err)
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
			}))
			if days == 14 {
				h := madeHandler(t, madeAPI{}, WithBinance(&fakeBinance{klines: reader}))
				page := request(t, h, http.MethodGet, chartLink("binance", "BTCUSDT", "15m")+"&panels=1", true, http.StatusOK)
				d := chartJSON(t, page)
				if len(d.Bars) != want || d.StepSec != 900 || d.FirstT != first.Unix() || d.LastT != end.Add(-step).Unix() {
					t.Fatalf("chart bars=%d step=%d first=%d last=%d", len(d.Bars), d.StepSec, d.FirstT, d.LastT)
				}
			} else {
				s := server{binance: &fakeBinance{klines: reader}}
				in, ok := s.binanceBars(context.Background(), &chartView{Practice: &practiceView{}}, "BTCUSDT", "15m", days, madeNow.Add(time.Minute), false)
				if !ok || len(in.bars) != want {
					t.Fatalf("ok=%v bars=%d want=%d", ok, len(in.bars), want)
				}
				for i, b := range in.bars {
					if !b.At.Equal(first.Add(time.Duration(i) * step)) {
						t.Fatalf("bar %d at %s", i, b.At)
					}
				}
			}
			wantCalls := 3
			if days == 14 {
				wantCalls++ // Separate indicator warmup.
			}
			if calls != wantCalls || !next.Equal(end) {
				t.Fatalf("calls=%d last page ends %s", calls, next)
			}
		})
	}
}

func TestStockPracticeHistoryCoversDeadlineAcrossWeekend(t *testing.T) {
	for _, tc := range []struct {
		market, tf      string
		anchor, wantEnd time.Time
		deadline        int
	}{
		{"kr", "15m", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 14, 1, 15, 0, 0, time.UTC), 30},
		{"us", "15m", time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), time.Date(2026, 12, 14, 15, 45, 0, 0, time.UTC), 30},
		{"kr", "4h", time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 15, 6, 30, 0, 0, time.UTC), 5},
		{"us", "4h", time.Date(2026, 12, 11, 14, 30, 0, 0, time.UTC), time.Date(2026, 12, 15, 21, 0, 0, 0, time.UTC), 5},
	} {
		t.Run(tc.market+"/"+tc.tf, func(t *testing.T) {
			step := chartMarketStep(tc.market, tc.tf)
			now := tc.wantEnd.AddDate(0, 0, 2)
			venue, segment := "KRX", "KRX_REGULAR"
			if tc.market == "us" {
				venue, segment = "NASD", "US_REGULAR"
			}
			src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				var bars []chartseries.Bar
				for day := tc.anchor; !day.After(tc.wantEnd); day = day.AddDate(0, 0, 1) {
					for _, slot := range chartseries.EquityChartSlots(tc.market, segment, step, day) {
						if slot.From.Before(q.From) || !slot.From.Before(q.Until) {
							continue
						}
						bars = append(bars, chartseries.Bar{Row: chartseries.Row{At: slot.From, Venue: venue, Segment: segment,
							Open: "100", High: "102", Low: "98", Close: "101"}, End: slot.Until, Complete: true})
					}
				}
				return chartseries.Result{Bars: bars}, nil
			})
			row := predictions.PracticeRow{Market: tc.market, Symbol: madeSymbols[tc.market], TF: tc.tf,
				CursorAt: tc.anchor, Deadline: tc.deadline}
			bars := (server{chart: src}).practiceHistory(context.Background(), row, now)
			if len(bars) != tc.deadline+1 || !bars[len(bars)-1].End.Equal(tc.wantEnd) {
				t.Fatalf("got %d bars up to %+v, want %d bars ending %s", len(bars), bars, tc.deadline+1, tc.wantEnd)
			}
		})
	}
}
