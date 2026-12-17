package board

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func journalFixtureBars(start, end time.Time, step time.Duration, venue string) []chartseries.Bar {
	var bars []chartseries.Bar
	for at := start; at.Before(end); at = at.Add(step) {
		bars = append(bars, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: venue, Open: "100", High: "110", Low: "95", Close: "101"},
			End: at.Add(step), Complete: true,
		})
	}
	return bars
}

func TestJournalChartWindow(t *testing.T) {
	hour := time.Hour
	opened := time.Date(2026, 1, 5, 2, 30, 0, 0, time.UTC)
	closed := opened.Add(2 * hour)
	late := closed.Add(48 * hour)
	soon := closed.Add(5 * hour)
	for _, tc := range []struct {
		name, tf              string
		closedAt              *time.Time
		now, from, until, end time.Time
	}{
		{"open", "1h", nil, late, opened.Truncate(hour).Add(-61 * hour), late, late},
		{"closed", "1h", &closed, late, opened.Truncate(hour).Add(-61 * hour), closed.Add(21 * hour), closed},
		{"recent close", "1h", &closed, soon, opened.Truncate(hour).Add(-61 * hour), soon, closed},
		{"switch", "15m", &closed, late, opened.Add(-61 * 15 * time.Minute), closed.Add(21 * 15 * time.Minute), closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := predictions.TradeJournalEntry{Market: "upbit", Symbol: "BTC", OpenedAt: opened, ClosedAt: tc.closedAt}
			q, end := journalChartWindow(entry, tc.tf, tc.now)
			if q.TF != tc.tf || !q.From.Equal(tc.from) || !q.Until.Equal(tc.until) || !q.AsOf.Equal(tc.now) || !end.Equal(tc.end) {
				t.Fatalf("window %+v, trade end %v", q, end)
			}
		})
	}
}

func TestJournalDetailChartStoredBarsAndOverlays(t *testing.T) {
	entry := handlerJournalEntry(1, "BTCUSDT")
	entry.Market, entry.Source, entry.SourceRef = "binance", "practice", "17"
	entry.Targets = []string{"115", "125"}
	entry.TPLevels = []predictions.TradeJournalTPLevel{{Price: "113", Weight: "0.5"}}
	closed := entry.OpenedAt.Add(2 * time.Hour)
	entry.ClosedAt = &closed
	plan := predictions.TopDownPracticeRow{ID: 17, OwnerEmail: entry.OwnerEmail, Market: entry.Market, Symbol: entry.Symbol,
		ZoneStartAt: entry.OpenedAt.Add(-3 * time.Hour), ZoneBottom: "96", ZoneTop: "105"}
	now := closed.Add(7 * 24 * time.Hour)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	var queries []chartseries.Request
	stored := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		queries = append(queries, q)
		step := journalChartStep(q.TF)
		return chartseries.Result{Bars: journalFixtureBars(q.From, q.Until.Add(2*step), step, "binance")}, nil
	})
	h, err := New(&fixture{}, WithTradeJournal(newMemJournal(entry)),
		WithChart(chartseries.Readers{Stored: stored, API: &chartAPINeverCalled{t: t}}),
		WithChartPractice(&pendingPractices{plans: []predictions.TopDownPracticeRow{plan}}))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, entry.OwnerEmail)
	body := request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, body, `class="journal-plot"`, `href="?tf=1h" aria-current="true"`, `journal-marker entry`, `journal-marker exit`,
		`journal-level stop`, `journal-level target`, `journal-level tp`, `journal-band zone`, `journal-band risk`, `journal-band reward`,
		"최초 손절가 90", "목표 2 125", "분할 청산 1 (0.5) 113", practiceTime(entry.OpenedAt), practiceTime(closed))
	if got := strings.Count(body, `class="journal-candle `); got != 82 {
		t.Fatalf("hourly candle count = %d, want 60 before + 2 during + 20 after", got)
	}
	for _, unexpected := range []string{"ZgotmplZ", "NaN", "봉 자료가 부족합니다"} {
		if strings.Contains(body, unexpected) {
			t.Fatalf("unexpected chart output %q", unexpected)
		}
	}
	for _, tf := range []string{"15m", "4h", "1d"} {
		switched := request(t, h, http.MethodGet, "/journal/1?tf="+tf, false, http.StatusOK)
		requireText(t, switched, `href="?tf=`+tf+`" aria-current="true"`, `class="journal-plot"`)
		if queries[len(queries)-1].TF != tf {
			t.Fatalf("%s switch query = %+v", tf, queries[len(queries)-1])
		}
	}
	now = now.Add(14 * 24 * time.Hour)
	replayed := request(t, h, http.MethodGet, "/journal/1", false, http.StatusOK)
	svg := regexp.MustCompile(`(?s)<svg class="journal-plot".*?</svg>`)
	if svg.FindString(body) != svg.FindString(replayed) {
		t.Fatal("closed entry chart changed after the post-close window")
	}
}

func TestJournalChartShowsMissingParts(t *testing.T) {
	entry := handlerJournalEntry(1, "BTCUSDT")
	entry.Market = "binance"
	closed := entry.OpenedAt.Add(3 * time.Hour)
	entry.ClosedAt = &closed
	now := closed.Add(2 * time.Hour)
	noBars := false
	source := testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		if noBars {
			return chartseries.Result{}, nil
		}
		// Storage begins after entry and the last bar is still forming.
		return chartseries.Result{Bars: journalFixtureBars(entry.OpenedAt.Add(time.Hour), now.Add(time.Hour), time.Hour, "binance")}, nil
	})
	s := server{chart: source}
	chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "1h", now)
	if chart.Plot == nil || len(chart.Plot.Candles) != 4 {
		t.Fatalf("expected four closed bars: %+v", chart.Plot)
	}
	if notes := strings.Join(chart.Notes, " "); !strings.Contains(notes, "진입 전 봉 자료가 부족합니다.") ||
		!strings.Contains(notes, "진입부터 청산 또는 현재까지") || strings.Contains(notes, "청산 후") {
		t.Fatalf("missing parts = %s", notes)
	}
	noBars = true
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(source), WithTradeJournal(newMemJournal(entry)))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, withOperator(h, entry.OwnerEmail), http.MethodGet, "/journal/1", false, http.StatusOK)
	requireText(t, body, "진입 전 봉 자료가 부족합니다.", "진입부터 청산 또는 현재까지", "청산 후 봉 자료가 부족합니다.")
	if strings.Contains(body, `class="journal-plot"`) {
		t.Fatal("rendered an empty chart")
	}
}

func TestPendingJournalChartPreview(t *testing.T) {
	plan := pendingPlan(1, "100", "95", "105", "110", 5)
	plan.ZoneStartAt, plan.ZoneTop, plan.ZoneBottom = plan.TriggerAt, "101", "98"
	rig := newPendingRig(t, nil, plan)
	source := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{Bars: journalFixtureBars(q.From, q.Until, journalChartStep(q.TF), "binance")}, nil
	})
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: pendingBars()}),
		WithChart(source), WithChartPractice(rig.practice), WithTradeJournal(rig.journal))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, pendingOwner)
	queue := request(t, h, http.MethodGet, "/journal/pending", false, http.StatusOK)
	requireText(t, queue, "일지 작성", "pending=practice%3A1")
	body := request(t, h, http.MethodGet, "/journal/new?pending=practice%3A1&days=30", false, http.StatusOK)
	requireText(t, body, `data-journal-chart-tf`, `class="journal-plot"`, "최초 손절가 95", `journal-band zone`)
	form := url.Values{"pending": {"practice:1"}, "tf": {"15m"}, "market": {"binance"}, "symbol": {"BTCUSDT"},
		"opened_at": {plan.TriggerAt.Add(time.Hour).In(kst).Format(practiceDateTime)}, "entry_price": {"100"},
		"initial_stop": {"92"}, "target_1": {"105"}, "tp_price_1": {"104"}, "tp_weight_1": {"1"}}
	res := journalPost(t, h, "/journal/chart-preview", form, "http://example.com")
	if res.Code != http.StatusOK || len(rig.journal.entries) != 0 {
		t.Fatalf("preview status = %d; journal entries = %d", res.Code, len(rig.journal.entries))
	}
	requireText(t, res.Body.String(), `class="journal-plot"`, "최초 손절가 92", "분할 청산 1 (1) 104", `journal-band zone`)
	form.Del("opened_at")
	res = journalPost(t, h, "/journal/chart-preview", form, "http://example.com")
	requireText(t, res.Body.String(), "진입 시각·진입가를 입력하면")
}

type chartAPINeverCalled struct{ t *testing.T }

func (api *chartAPINeverCalled) Bars(context.Context, chartapi.Query) (chartapi.Response, error) {
	api.t.Fatal("journal chart called the chart API")
	return chartapi.Response{}, nil
}

func TestJournalEquityFifteenMinuteWindowSpansWeekend(t *testing.T) {
	for _, market := range []string{"us", "kr"} {
		t.Run(market, func(t *testing.T) {
			entry := handlerJournalEntry(1, "SYNTH")
			entry.Market = market
			zone := kst
			hour, minute := 15, 30
			if market == "us" {
				var err error
				zone, err = time.LoadLocation("America/New_York")
				if err != nil {
					t.Fatal(err)
				}
				hour, minute = 16, 0
			}
			close := time.Date(2026, 12, 4, hour, minute, 0, 0, zone)
			entry.OpenedAt = close.Add(-30 * time.Minute)
			entry.ClosedAt = &close
			q, _ := journalChartWindow(entry, "15m", close.AddDate(0, 0, 14))
			want := time.Date(2026, 12, 7, 14, 30, 0, 0, zone)
			if market == "kr" {
				want = want.Add(-30 * time.Minute)
			}
			if !q.Until.Equal(want) {
				t.Fatalf("20th post-close bar ends %v; request ends %v", want, q.Until)
			}
			if !q.From.Before(close.AddDate(0, 0, -1)) {
				t.Fatalf("pre-entry window starts too late: %v", q.From)
			}
		})
	}
}

func TestJournalChartKeepsKRXAfterHoursCandles(t *testing.T) {
	entry := handlerJournalEntry(1, "SYNTH")
	entry.OpenedAt = time.Date(2026, 12, 4, 16, 5, 0, 0, kst)
	closed := entry.OpenedAt.Add(40 * time.Minute)
	entry.ClosedAt = &closed
	s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		bars := journalFixtureBars(entry.OpenedAt.Add(-5*time.Minute), closed, 15*time.Minute, "KRX")
		for i := range bars {
			bars[i].Segment = "KRX_AFTER"
		}
		return chartseries.Result{Bars: bars}, nil
	})}
	chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "15m", closed.Add(time.Hour))
	if chart.Plot == nil || len(chart.Plot.Candles) != 3 || strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산") {
		t.Fatalf("after-hours chart = %+v", chart)
	}
}

func TestJournalChartReportsMissingEntryAndExitBuckets(t *testing.T) {
	entry := handlerJournalEntry(1, "BTCUSDT")
	entry.Market = "binance"
	base := entry.OpenedAt
	entry.OpenedAt = base.Add(5 * time.Minute)
	closed := base.Add(52 * time.Minute)
	entry.ClosedAt = &closed
	for _, missing := range []time.Time{base, base.Add(45 * time.Minute)} {
		t.Run(missing.Format("15:04"), func(t *testing.T) {
			s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
				bars := journalFixtureBars(base.Add(-time.Hour), closed.Add(time.Hour), 15*time.Minute, "binance")
				return chartseries.Result{Bars: slices.DeleteFunc(bars, func(b chartseries.Bar) bool {
					return b.At.Equal(missing)
				})}, nil
			})}
			chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "15m", closed.Add(time.Hour))
			if chart.Plot == nil || !strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산") {
				t.Fatalf("missing trade bucket at %v: %v", missing, chart.Notes)
			}
		})
	}
}

func TestJournalDailyChartCountsOnlyClosedUSSessions(t *testing.T) {
	entry := handlerJournalEntry(1, "SYNTH")
	entry.Market = "us"
	friday := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	monday := friday.AddDate(0, 0, 3)
	entry.OpenedAt = friday.Add(15 * time.Hour)
	closed := friday.Add(21 * time.Hour)
	entry.ClosedAt = &closed
	s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		bars := journalFixtureBars(friday, friday.AddDate(0, 0, 1), 24*time.Hour, "NASD")
		bars[0].End = closed
		return chartseries.Result{Bars: bars}, nil
	})}
	for _, tc := range []struct {
		hour    int
		missing bool
	}{{16, false}, {21, true}} {
		chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "1d", monday.Add(time.Duration(tc.hour)*time.Hour))
		if got := strings.Contains(strings.Join(chart.Notes, " "), "청산 후 봉 자료가 부족합니다."); got != tc.missing {
			t.Fatalf("Monday %02d UTC: missing post-close = %v, notes %v", tc.hour, got, chart.Notes)
		}
	}
}

func TestJournalChartKeepsCandlesAcrossEquitySessions(t *testing.T) {
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	date := func(day, hour, minute int, zone *time.Location) time.Time {
		return time.Date(2026, 12, day, hour, minute, 0, 0, zone)
	}
	type series struct {
		start, end time.Time
		segment    string
	}
	for _, tc := range []struct {
		name, market, venue string
		opened, closed      time.Time
		series              []series
		want                int
	}{
		{"US pre to regular", "us", "NASD", date(4, 9, 0, ny), date(4, 11, 0, ny), []series{
			{date(4, 9, 0, ny), date(4, 9, 30, ny), "US_PRE"},
			{date(4, 9, 30, ny), date(4, 11, 0, ny), "US_REGULAR"},
		}, 8},
		{"KR regular to after", "kr", "KRX", date(4, 15, 15, kst), date(4, 17, 0, kst), []series{
			{date(4, 15, 15, kst), date(4, 15, 30, kst), "KRX_REGULAR"},
			{date(4, 16, 0, kst), date(4, 17, 0, kst), "KRX_AFTER"},
		}, 5},
		{"KR after to next regular", "kr", "KRX", date(4, 16, 5, kst), date(7, 9, 30, kst), []series{
			{date(4, 16, 0, kst), date(4, 20, 0, kst), "KRX_AFTER"},
			{date(7, 9, 0, kst), date(7, 9, 30, kst), "KRX_REGULAR"},
		}, 18},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := handlerJournalEntry(1, "SYNTH")
			entry.Market, entry.OpenedAt, entry.ClosedAt = tc.market, tc.opened, &tc.closed
			var rows []chartseries.Bar
			for _, series := range tc.series {
				group := journalFixtureBars(series.start, series.end, 15*time.Minute, tc.venue)
				for i := range group {
					group[i].Segment = series.segment
				}
				rows = append(rows, group...)
			}
			s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
				return chartseries.Result{Bars: rows}, nil
			})}
			chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "15m", tc.closed.Add(time.Hour))
			if chart.Plot == nil || len(chart.Plot.Candles) != tc.want {
				t.Fatalf("want %d candles across sessions; chart %+v", tc.want, chart)
			}
			if strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산") {
				t.Fatalf("complete trade: %v", chart.Notes)
			}
			rows = rows[:len(rows)-1]
			chart = s.journalChart(context.Background(), entry.OwnerEmail, entry, "15m", tc.closed.Add(time.Hour))
			if !strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산") {
				t.Fatalf("missing candle in closing session: %v", chart.Notes)
			}
		})
	}
}

func TestJournalDailyKRCoverageMatchesTradingDate(t *testing.T) {
	date := time.Date(2026, 12, 4, 0, 0, 0, 0, kst)
	entry := handlerJournalEntry(1, "SYNTH")
	entry.OpenedAt = date.Add(10 * time.Hour)
	close := date.Add(15 * time.Hour)
	entry.ClosedAt = &close
	for _, hour := range []int{0, 9} {
		at := date.Add(time.Duration(hour) * time.Hour)
		s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
			bars := journalFixtureBars(at, at.Add(time.Hour), 24*time.Hour, "KRX")
			bars[0].End = date.Add(20 * time.Hour)
			return chartseries.Result{Bars: bars}, nil
		})}
		chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "1d", date.Add(22*time.Hour))
		if chart.Plot == nil || strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산") {
			t.Errorf("stored timestamp %v: %+v", at, chart)
		}
	}
}

func TestJournalUpbitCoverageUsesReadTimeAndKeepsCandleCutoff(t *testing.T) {
	entry := handlerJournalEntry(1, "KRW-BTC")
	entry.Market = "upbit"
	closed := entry.OpenedAt.Add(time.Hour)
	entry.ClosedAt = &closed
	windowEnd := closed.Add(21 * time.Hour)
	receipt := windowEnd.Add(2 * time.Hour)
	source := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		bars := journalFixtureBars(entry.OpenedAt, closed, time.Hour, "upbit")
		bars[0].Expected, bars[0].Present, bars[0].Complete = 60, 20, false
		if !q.AsOf.Before(receipt) {
			chartseries.ApplyUpbitCoverage(bars, []chartseries.Span{{From: entry.OpenedAt, Until: closed}})
		}
		// Even if the reader returns a bar that starts in the request window,
		// the chart must exclude it if it did not close inside that window.
		extra := journalFixtureBars(windowEnd.Add(-time.Minute), windowEnd, time.Hour, "upbit")
		return chartseries.Result{Bars: append(bars, extra...)}, nil
	})
	s := server{chart: source}
	for _, tc := range []struct {
		now     time.Time
		missing bool
	}{{receipt.Add(-time.Minute), true}, {receipt, false}} {
		chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "1h", tc.now)
		if chart.Plot == nil || len(chart.Plot.Candles) != 1 ||
			strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산") != tc.missing {
			t.Errorf("read at %v: %+v", tc.now, chart)
		}
	}
}

func TestJournalChartPrefersStoredNXTEntryOverOverlappingKRXAfter(t *testing.T) {
	date := time.Date(2026, 12, 4, 0, 0, 0, 0, kst)
	entry := handlerJournalEntry(1, "SYNTH")
	entry.OpenedAt = date.Add(15*time.Hour + 45*time.Minute)
	nxtStart := date.Add(15*time.Hour + 40*time.Minute)
	krxStart := date.Add(16 * time.Hour)
	for _, tc := range []struct {
		name        string
		closeMinute int
		nxt, krx    bool
		want        time.Time
		missing     bool
	}{
		{"NXT only", 15, true, false, nxtStart, false},
		{"both at early exit", 15, true, true, nxtStart, false},
		{"both at late exit", 60, true, true, nxtStart, false},
		{"KRX fallback", 60, false, true, krxStart, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			closed := krxStart.Add(time.Duration(tc.closeMinute) * time.Minute)
			entry.ClosedAt = &closed
			var bars []chartseries.Bar
			add := func(at time.Time, segment, venue string) {
				b := journalFixtureBars(at, at.Add(time.Minute), 4*time.Hour, venue)[0]
				b.Segment = segment
				bars = append(bars, b)
			}
			if tc.nxt {
				add(nxtStart, "NXT_POST", "NTX")
			}
			if tc.krx {
				add(krxStart, "KRX_AFTER", "KRX")
			}
			s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
				return chartseries.Result{Bars: bars}, nil
			})}
			chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "4h", date.Add(22*time.Hour))
			if chart.Plot == nil || len(chart.Plot.Candles) != 1 || !strings.Contains(chart.Plot.Candles[0].Label, practiceTime(tc.want)) {
				t.Fatalf("expected the candle at %v: %+v", tc.want, chart)
			}
			if got := strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산"); got != tc.missing {
				t.Fatalf("missing entry = %v; want %v: %v", got, tc.missing, chart.Notes)
			}
		})
	}
}

func TestJournalChartKeepsOverlappingEntryAndExitCandles(t *testing.T) {
	date := time.Date(2026, 12, 4, 0, 0, 0, 0, kst)
	entry := handlerJournalEntry(1, "SYNTH")
	entry.OpenedAt = date.Add(15*time.Hour + 45*time.Minute)
	closed := date.Add(16*time.Hour + 50*time.Minute)
	entry.ClosedAt = &closed
	nxt := date.Add(15*time.Hour + 40*time.Minute)
	krx := date.Add(16 * time.Hour)
	for _, tc := range []struct {
		name, segment, venue string
		exit                 time.Time
		missing              bool
	}{
		{"overlapping KRX exit", "KRX_AFTER", "KRX", krx, false},
		{"fallback NXT exit", "NXT_POST", "NTX", nxt.Add(time.Hour), false},
		{"missing closed exit", "", "", time.Time{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := journalFixtureBars(nxt, nxt.Add(time.Minute), time.Hour, "NTX")
			bars[0].Segment = "NXT_POST"
			if !tc.exit.IsZero() {
				exitBar := journalFixtureBars(tc.exit, tc.exit.Add(time.Minute), time.Hour, tc.venue)[0]
				exitBar.Segment = tc.segment
				bars = append(bars, exitBar)
			}
			s := server{chart: testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
				return chartseries.Result{Bars: bars}, nil
			})}
			chart := s.journalChart(context.Background(), entry.OwnerEmail, entry, "1h", date.Add(22*time.Hour))
			want := len(bars)
			if chart.Plot == nil || len(chart.Plot.Candles) != want || !strings.Contains(chart.Plot.Candles[0].Label, practiceTime(nxt)) {
				t.Fatalf("expected %d candles starting with the NXT entry: %+v", want, chart)
			}
			if want == 2 && !strings.Contains(chart.Plot.Candles[1].Label, practiceTime(tc.exit)) {
				t.Fatalf("exit candle at %v was not plotted", tc.exit)
			}
			if got := strings.Contains(strings.Join(chart.Notes, " "), "진입부터 청산"); got != tc.missing {
				t.Fatalf("missing trade data = %v; want %v: %v", got, tc.missing, chart.Notes)
			}
		})
	}
}
