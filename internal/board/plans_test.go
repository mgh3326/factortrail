package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/tradeplanscore"
)

type fakePlans struct {
	rows    []predictions.PlanRow
	err     error
	filters []predictions.PlanFilter
}

func (f *fakePlans) ListPlans(_ context.Context, filter predictions.PlanFilter) ([]predictions.PlanRow, error) {
	f.filters = append(f.filters, filter)
	return f.rows, f.err
}

type mapBars map[time.Time]predictionscore.Lookup

func (m mapBars) TargetBars(_ context.Context, _ predictionscore.Symbol, _ string, opens []time.Time) map[time.Time]predictionscore.Lookup {
	out := map[time.Time]predictionscore.Lookup{}
	for _, o := range opens {
		if l, ok := m[o]; ok {
			out[o] = l
		}
	}
	return out
}

// btcDaily are the real BINANCE:BTCUSDT daily bars of 2026-11-21 to 2026-12-11.
func btcDaily(t *testing.T) mapBars {
	t.Helper()
	raw, err := os.ReadFile("../tradeplanscore/testdata/btcusdt_1d_2026-11-21_12-11.json")
	if err != nil {
		t.Fatal(err)
	}
	var rows [][]any
	if err := json.Unmarshal(raw, &rows); err != nil {
		t.Fatal(err)
	}
	bars := mapBars{}
	for _, r := range rows {
		open := time.UnixMilli(int64(r[0].(float64))).UTC()
		bars[open] = predictionscore.Lookup{Bar: predictionscore.Bar{
			OpenAt: open, CloseAt: open.Add(24 * time.Hour), Open: r[1].(string), High: r[2].(string), Low: r[3].(string), Close: r[4].(string),
		}}
	}
	return bars
}

func btcPlans() []predictions.PlanRow {
	nov26 := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	dec12 := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	mk := func(id int64, published time.Time, mode, low, high, stop, rule string, targets ...string) predictions.PlanRow {
		return predictions.PlanRow{
			ID: id, CreatedAt: published, AuthorKind: "analyst", Author: "쉽알남", Symbol: "BINANCE:BTCUSDT", TF: "1d", Side: "long",
			PublishedAt: published, EntryLow: low, EntryHigh: high, EntryRule: rule, Stop: stop, Targets: targets,
			Partial: "half_at_t1_then_stop_to_entry", ExpiresAt: published.Add(14 * 24 * time.Hour), RecordMode: mode,
			Context: json.RawMessage(`{"version":1,"funding_rate":{"unavailable":"api_missing"},"volume":{"status":"ok","value":{"ratio":"1.40"}}}`),
		}
	}
	plans := []predictions.PlanRow{
		mk(4, dec12, "live", "45678.98", "45678.98", "44000", "touch", "48000", "50000"),
		mk(3, nov26, "retro", "52553.31", "53898.49", "51000", "close_back", "56000", "58000"),
		mk(2, nov26, "retro", "52553.31", "53898.49", "51000", "touch", "56000", "58000"),
		mk(1, nov26, "retro", "57157.25", "58748.73", "56000", "touch", "62000", "65000"),
	}
	rationale := "0.618–0.786 되돌림에서 단타 진입"
	plans[3].Rationale = &rationale
	return plans
}

func plansHandler(t *testing.T, src PlanSource, bars predictionscore.BarReader) http.Handler {
	t.Helper()
	nowFunc = func() time.Time { return time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithTradePlans(src, bars))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestPlansPageShowsAuthorAggregatesAndEachPlanDrawnOnItsChart(t *testing.T) {
	src := &fakePlans{rows: btcPlans()}
	body := request(t, plansHandler(t, src, btcDaily(t)), http.MethodGet, "/plans", false, http.StatusOK)

	if len(src.filters) != 1 || src.filters[0].Limit != predictions.MaxListLimit {
		t.Errorf("filters = %+v", src.filters)
	}
	if got := strings.Count(body, `class="panel plan-card"`); got != 4 {
		t.Errorf("plan cards = %d, want 4", got)
	}
	if got := strings.Count(body, `class="chart-svg plan-svg"`); got != 4 {
		t.Errorf("plan charts = %d, want 4", got)
	}
	// every chart carries its zone box, a stop line and a target line
	for _, want := range []string{`class="plan-zone"`, `class="plan-line stop"`, `class="plan-line target`} {
		if got := strings.Count(body, want); got < 4 {
			t.Errorf("%s appears %d times, want at least once per plan", want, got)
		}
	}
	// the four outcomes of the real BTCUSDT daily bars
	for _, state := range []string{"stopped", "ambiguous", "not_triggered", "pending"} {
		if !strings.Contains(body, `data-state="`+state+`"`) {
			t.Errorf("no card in state %s", state)
		}
	}
	requireText(t, body,
		"손절 · -1.0000R", "판정 불가", "미진입", "대기",
		"한 봉이 손절가와 목표에 모두 닿아 순서를 알 수 없습니다(R 없음)",
		"진입 확정 전에 손절가에 닿아 계획이 무효입니다",
		"작성자별 집계", "쉽알남", "맥락 구간별 비교", "확인 봉 거래량 평균 이상", "자료 없음",
		"0.618–0.786 되돌림에서 단타 진입", `class="plan-mark entry"`, `class="plan-mark exit"`,
		`href="/plans"`, // the menu link
	)
	// live and retro rows are never merged
	if !strings.Contains(body, `data-mode="live"`) || !strings.Contains(body, `data-mode="retro"`) {
		t.Error("aggregate rows of both record modes expected apart")
	}
	if got := strings.Count(body, `<tr data-mode="`); got < 4 {
		t.Errorf("table rows = %d", got)
	}
}

func TestPlansPageFiltersAndRefusals(t *testing.T) {
	src := &fakePlans{rows: btcPlans()[:1]}
	h := plansHandler(t, src, btcDaily(t))
	request(t, h, http.MethodGet, "/plans?record_mode=live&author_kind=analyst", false, http.StatusOK)
	if f := src.filters[0]; f.RecordMode != "live" || f.AuthorKind != "analyst" {
		t.Errorf("filter = %+v", f)
	}
	for _, bad := range []string{"/plans?record_mode=blind", "/plans?author_kind=robot"} {
		request(t, h, http.MethodGet, bad, false, http.StatusNotFound)
	}
	// without the option there is no page and no menu entry
	plain, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	request(t, plain, http.MethodGet, "/plans", false, http.StatusNotFound)
	rejectText(t, request(t, plain, http.MethodGet, "/", false, http.StatusOK), `href="/plans"`)
}

func TestPlansPageStatesWhatItCannotShow(t *testing.T) {
	empty := request(t, plansHandler(t, &fakePlans{}, btcDaily(t)), http.MethodGet, "/plans", false, http.StatusOK)
	requireText(t, empty, "기록된 매매 계획이 없습니다")
	failed := request(t, plansHandler(t, &fakePlans{err: context.DeadlineExceeded}, btcDaily(t)), http.MethodGet, "/plans", false, http.StatusOK)
	requireText(t, failed, "매매 계획을 불러오지 못했습니다")
	// a plan whose bars cannot be read is unknown, drawn without candles, never a loss
	body := request(t, plansHandler(t, &fakePlans{rows: btcPlans()[3:]}, mapBars{}), http.MethodGet, "/plans", false, http.StatusOK)
	requireText(t, body, `data-state="unknown"`, "판정에 필요한 봉이 없습니다(손실로 세지 않음)", "공개 이후 닫힌 봉이 아직 없습니다")
	rejectText(t, body, `data-state="stopped"`)
}

func longRun(n int) []predictionscore.Bar {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	out := make([]predictionscore.Bar, n)
	for i := range out {
		o := t0.Add(time.Duration(i) * 15 * time.Minute)
		out[i] = predictionscore.Bar{OpenAt: o, CloseAt: o.Add(15 * time.Minute), Open: "100", High: "101", Low: "99", Close: "100"}
	}
	return out
}

func scoredOver(bars []predictionscore.Bar, entry, exit int) tradeplanscore.Scored {
	sc := tradeplanscore.Scored{Bars: bars}
	sc.EntryLow, sc.EntryHigh, sc.Stop, sc.Targets = "98", "100", "95", []string{"105"}
	if entry >= 0 {
		o, p := bars[entry].OpenAt, "100"
		sc.EntryBarOpen, sc.EntryPrice = &o, &p
	}
	if exit >= 0 {
		o, p := bars[exit].OpenAt, "95"
		sc.ExitBarOpen, sc.ExitPrice = &o, &p
	}
	return sc
}

// A plan with more bars than the chart holds still draws its exit, and a plan
// still waiting draws the newest bars, not the oldest.
func TestLongPlanChartKeepsTheExitAndTheLatestBars(t *testing.T) {
	bars := longRun(400)
	marks := func(c planChart) map[string]bool {
		m := map[string]bool{}
		for _, k := range c.Marks {
			m[k.Kind] = true
		}
		return m
	}
	decided := planChartOf(scoredOver(bars, 20, 300), planCard{})
	if len(decided.Candles) != planMaxBars || !marks(decided)["exit"] {
		t.Errorf("decided: %d candles, marks %v, want %d candles with the exit mark", len(decided.Candles), marks(decided), planMaxBars)
	}
	waiting := planChartOf(scoredOver(bars, -1, -1), planCard{})
	wantTip := bars[len(bars)-1].OpenAt.In(kst).Format("01-02 15:04")
	if last := waiting.Candles[len(waiting.Candles)-1].Tip; !strings.HasPrefix(last, wantTip) {
		t.Errorf("waiting plan's last drawn bar = %q, want the newest bar %s", last, wantTip)
	}
	short := planChartOf(scoredOver(bars, 20, 60), planCard{})
	if !marks(short)["entry"] || !marks(short)["exit"] {
		t.Errorf("a plan that fits one window loses a mark: %v", marks(short))
	}
}

// Every reason the scorer can give is worded on the page: a bare badge says nothing.
func TestEveryScorerReasonHasAnOperatorLabel(t *testing.T) {
	for _, reason := range tradeplanscore.Reasons {
		if planReasonLabel(reason) == "" {
			t.Errorf("reason %q has no label", reason)
		}
	}
}

func TestPlansPageShowsTheEntryLevelsOfALadderPlanAndOnlyThose(t *testing.T) {
	rows := btcPlans()
	ladder, plain := rows[3], rows[2]
	ladder.Ladder = []predictions.LadderLevel{{Price: "58748.73", Weight: "0.25"}, {Price: "57953", Weight: "0.25"}, {Price: "57157.25", Weight: "0.5"}}
	body := request(t, plansHandler(t, &fakePlans{rows: []predictions.PlanRow{ladder}}, btcDaily(t)), http.MethodGet, "/plans", false, http.StatusOK)
	requireText(t, body, "분할 진입 · 체결 비중", "58748.73 (25%)", "57953 (25%)", "57157.25 (50%)")
	if got := strings.Count(body, `class="plan-level`); got != 3 {
		t.Errorf("ladder levels listed = %d, want 3", got)
	}
	if got := strings.Count(body, `class="plan-line ladder`); got != 3 {
		t.Errorf("ladder lines drawn = %d, want 3", got)
	}
	body = request(t, plansHandler(t, &fakePlans{rows: []predictions.PlanRow{plain}}, btcDaily(t)), http.MethodGet, "/plans", false, http.StatusOK)
	if strings.Contains(body, "분할 진입") || strings.Contains(body, `plan-line ladder`) {
		t.Error("a plan without a ladder shows ladder levels")
	}
}

func TestPercentOfWeights(t *testing.T) {
	for in, want := range map[string]string{"0.25": "25%", "0.5": "50%", "1": "100%", "0.125": "12.5%", "0.3333": "33.33%"} {
		if got := percentOf(in); got != want {
			t.Errorf("percentOf(%s) = %s, want %s", in, got, want)
		}
	}
}

func TestRRListPlansResolveFullQuoteSuffix(t *testing.T) {
	row := btcPlans()[0]
	row.EntryLow, row.EntryHigh, row.Stop, row.Targets = "100", "100", "90", []string{"120"}
	tusd, busd, usdt := row, row, row
	tusd.ID, tusd.Symbol = 5, "BINANCE:BTCTUSD"
	busd.ID, busd.Symbol = 6, "BINANCE:BTCBUSD"
	usdt.ID, usdt.Symbol = 7, "BINANCE:BTCUSDT"
	h := plansHandler(t, &fakePlans{rows: []predictions.PlanRow{tusd, busd, usdt}}, mapBars{})
	usd := postChart(h, "/plans", url.Values{"rr_account": {"10000"}, "rr_currency": {"USD"}, "rr_percent": {"1"}}, false, sameOriginHeader)
	if usd.Code != http.StatusOK {
		t.Fatalf("USD sizing response: %d", usd.Code)
	}
	table := section(t, usd.Body.String(), "매매 계획 손익비")
	requireText(t, table, "BINANCE:BTCTUSD", "BINANCE:BTCBUSD", "계좌 통화를 고르세요.")
	rejectText(t, table, "9.75609756")
	if strings.Count(table, "계좌 통화를 고르세요.") != 2 {
		t.Fatalf("TUSD and BUSD rows should each show the currency notice: %s", table)
	}
	usdtPost := postChart(h, "/plans", url.Values{"rr_account": {"10000"}, "rr_currency": {"USDT"}, "rr_percent": {"1"}}, false, sameOriginHeader)
	table = section(t, usdtPost.Body.String(), "매매 계획 손익비")
	requireText(t, table, "9.75609756")
	if strings.Count(table, "9.75609756") != 1 {
		t.Fatal("only the USDT plan should be sized from a USDT account")
	}
}

func TestStockPlansPage(t *testing.T) {
	day := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ symbol, market, venue, currency string }{{"KRX:005930", "kr", "KRX", "KRW"}, {"NYSE:BRK.B", "us", "NYSE", "USD"}} {
		p := btcPlans()[0]
		p.Symbol, p.TF, p.PublishedAt, p.ExpiresAt = tc.symbol, "1d", day, day.Add(48*time.Hour)
		p.EntryLow, p.EntryHigh, p.Stop, p.Targets, p.EntryRule, p.Partial = "100", "110", "90", []string{"130"}, "touch", "none"
		p.Ladder = nil
		row, link := planRiskReward(p)
		if row.Currency != tc.currency || !strings.Contains(link, "market="+tc.market) || !strings.Contains(link, "symbol="+strings.Split(tc.symbol, ":")[1]) || !strings.Contains(link, "tf=1d") {
			t.Fatalf("%s: %s %s", p.Symbol, row.Currency, link)
		}
		reader := predictionscore.Reader{Stored: planDailySource{tc.venue, day}}
		sc := tradeplanscore.Score(context.Background(), reader, []predictions.PlanRow{p}, p.ExpiresAt).Rows[0]
		card := planCardOf(sc)
		c := card.Chart
		if len(c.Candles) != 2 || len(c.Marks) != 2 || c.Marks[0].Kind != "entry" || c.Marks[0].X != c.Candles[0].WickX || c.Marks[1].X != c.Candles[1].WickX {
			t.Fatalf("%s: %+v %+v", p.Symbol, c.Marks, c.Candles)
		}
		body := request(t, plansHandler(t, &fakePlans{rows: []predictions.PlanRow{p}}, reader), http.MethodGet, "/plans", false, http.StatusOK)
		requireText(t, body, tc.symbol, "market="+tc.market, "진입 110", "정리 130")
	}
}

type planDailySource struct {
	venue string
	day   time.Time
}

func (s planDailySource) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	first := chartseries.StockOpen(q.Market, s.day)
	return chartseries.Result{Bars: chartseries.Daily(q, []chartseries.Row{
		{At: first, Venue: s.venue, Open: "112", High: "115", Low: "105", Close: "112", Volume: "10"},
		{At: first.AddDate(0, 0, 1), Venue: s.venue, Open: "112", High: "133", Low: "111", Close: "130", Volume: "10"},
	})}, nil
}
