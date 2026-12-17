package board

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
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
			if q.TF != tc.tf || !q.From.Equal(tc.from) || !q.Until.Equal(tc.until) || !q.AsOf.Equal(tc.until) || !end.Equal(tc.end) {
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
