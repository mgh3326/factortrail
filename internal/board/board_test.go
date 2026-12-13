package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const runID = "11111111-1111-4111-8111-111111111111"

type fixture struct {
	run  at.ScoringRun
	runs []at.ScoringRunSummary
	byID map[string]at.ScoringRun
	err  error
	// rawPlans serves the plans exactly as written. By default a plan that
	// names no symbol or run gets its row's, as AT always sets them.
	rawPlans bool
}

// linkPlans gives every plan the symbol and run of the row it sits on unless
// the plan already names them, as AT does (hk 8589).
func (f *fixture) linkPlans(run at.ScoringRun) at.ScoringRun {
	if f.rawPlans {
		return run
	}
	for _, rows := range run.Boards {
		for _, row := range rows {
			if plan := row.DerivedLevelPlan; plan != nil {
				if plan.Symbol == "" {
					plan.Symbol = row.Symbol
				}
				if plan.ScoringRunID == "" {
					plan.ScoringRunID = run.ID
				}
			}
		}
	}
	return run
}

type blockingRunsSource struct {
	*fixture
	started chan struct{}
	release chan struct{}
}

func (s *blockingRunsSource) Runs(ctx context.Context, market string) ([]at.ScoringRunSummary, error) {
	select {
	case s.started <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.release:
		return s.fixture.runs, nil
	}
}

func (f *fixture) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	if len(f.runs) == 0 {
		return []at.ScoringRunSummary{}, f.err
	}
	return f.runs[:1], f.err
}

func (f *fixture) Runs(context.Context, string) ([]at.ScoringRunSummary, error) {
	return f.runs, f.err
}

func (f *fixture) Run(_ context.Context, _ string, id string) (at.ScoringRun, error) {
	if run, ok := f.byID[id]; ok {
		return f.linkPlans(run), f.err
	}
	return f.linkPlans(f.run), f.err
}

func (f *fixture) Symbol(context.Context, string, string, string) (at.ScoringRun, error) {
	return f.linkPlans(f.run), f.err
}

type dataUseReaderFixture map[string]time.Time

func (r dataUseReaderFixture) LatestStoredTimes(context.Context, string, string) map[string]time.Time {
	return r
}

func testRun(market string) at.ScoringRun {
	cutoff := time.Date(2026, 11, 30, 5, 10, 0, 0, time.UTC)
	basis := cutoff.Add(-time.Minute)
	return at.ScoringRun{
		ScoringRunSummary: at.ScoringRunSummary{
			ID: runID, Market: market, Session: "regular", CutoffAt: cutoff, StoredAt: cutoff,
			PriceBasisAt: &basis,
		},
		Boards: map[string][]at.ScoringRow{"buy": {}, "sell": {}},
	}
}

func request(t *testing.T, handler http.Handler, method, url string, fragment bool, status int) string {
	t.Helper()
	r := httptest.NewRequest(method, url, nil)
	if fragment {
		r.Header.Set("HX-Request", "true")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s = %d, want %d. Body: %s", method, url, w.Code, status, w.Body.String())
	}
	return w.Body.String()
}

func requireText(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(body, text) {
			t.Errorf("response missing %q", text)
		}
	}
}

func rejectText(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(body, text) {
			t.Errorf("response contains %q", text)
		}
	}
}

func handlerFor(t *testing.T, source *fixture) http.Handler {
	t.Helper()
	var opts []Option
	if source.err == nil {
		opts = append(opts, func(s *server) {
			runs := source.runs
			if len(runs) == 0 && source.run.ID != "" {
				runs = []at.ScoringRunSummary{source.run.ScoringRunSummary}
			}
			if source.run.Market != "" {
				s.latest.store(source.run.Market, runs, source.linkPlans(source.run))
				return
			}
			for _, market := range markets {
				s.latest.store(market, nil, at.ScoringRun{})
			}
		})
	}
	h, err := New(source, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func uncachedHandlerFor(t *testing.T, source *fixture) http.Handler {
	t.Helper()
	h, err := New(source)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func withTestLatest(run at.ScoringRun) Option {
	return func(s *server) {
		if run.ID != "" {
			s.latest.store(run.Market, []at.ScoringRunSummary{run.ScoringRunSummary}, run)
		}
	}
}

func TestBoardPageAndFragments(t *testing.T) {
	run := testRun("kr")
	for rank := 25; rank > 0; rank-- {
		run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{
			Name: fmt.Sprintf("가상기업 %02d", rank), Symbol: fmt.Sprintf("SYN%02d", rank), Rank: &rank,
			BuyStrength: "377/500", Readiness: "7e-1",
		})
	}
	run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{
		Symbol: "SYNX", Name: "<script>synthetic</script>", ExclusionReason: "market_risk",
	})
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h := handlerFor(t, f)
	body := request(t, h, "GET", "/", false, 200)
	requireText(t, body, "저장된 최신 회차", "후보 컷오프", "국내 · KRX 정규장", "점수에 쓴 가격 기준: 2026-11-30 14:09 KST",
		"2026-11-30 14:10 KST", "회차 11111111", "저장 점수(회차 기준)", "후보 점수는 해당 회차에 저장된 입력으로 계산합니다", " 전", "75.4점", "70%", "SYN20", "더 보기", "미국", "업비트", "바이낸스",
		`hx-target="#board-rows"`, "src=\""+assetURL("htmx.min.js")+"\"", "후보 점수표", "오늘 움직임", `/movers?market=kr`)
	rejectText(t, body, "SYN21", "선물 숏 후보", `id="movers"`, "hx-get=\"/movers", "every 15s")
	if strings.Index(body, `aria-label="시장"`) > strings.Index(body, "run-picker") {
		t.Error("market switch should appear before run selection")
	}
	requireText(t, body, "현재 장:", "저장 점수: KRX 정규장 14:10", "점수 시각", "시장 흐름", "준비 중", "감축 · 현금 확보", "감축")
	rejectText(t, body, `href="/?board=buy&amp;market=us&amp;run=`, "매도 검토")
	if strings.Count(body, `class="candidate"`) != 20 {
		t.Error("initial page should render 20 candidates")
	}
	base := "/?market=kr&run=" + runID
	body = request(t, h, "GET", base+"&limit=40", true, 200)
	requireText(t, body, `id="board-rows"`, "SYN25", "순위 제외", "시장 위험", "&lt;script&gt;synthetic&lt;/script&gt;")
	rejectText(t, body, "<html", "더 보기", "<script>synthetic")
	for _, q := range []string{"syn25", "가상기업 25"} {
		body = request(t, h, "GET", base+"&q="+url.QueryEscape(q), true, 200)
		requireText(t, body, "SYN25")
		rejectText(t, body, "SYN24", "더 보기")
	}
	body = request(t, h, "GET", base+"&q=absent", true, 200)
	requireText(t, body, "검색 결과 없음")
	body = request(t, h, "GET", base+"&q=SYN&limit=20", true, 200)
	requireText(t, body, `name="q" value="SYN"`, `name="limit" value="40"`)
	body = request(t, h, "GET", base+"&limit=40", false, 200)
	requireText(t, body, "<html", "SYN25", " selected")
	rejectText(t, body, `id="run-notice"`, "/assets/run-notice.js", "새 회차")
}

func TestPinnedRunPageKeepsCachedHistoryInPicker(t *testing.T) {
	selected := testRun("kr")
	latest := selected.ScoringRunSummary
	latest.ID = "22222222-2222-4222-8222-222222222222"
	latest.CutoffAt = latest.CutoffAt.Add(24 * time.Hour)
	f := &fixture{run: selected, runs: []at.ScoringRunSummary{latest, selected.ScoringRunSummary}}
	h := handlerFor(t, f)
	body := request(t, h, "GET", "/?market=kr&run="+selected.ID, false, http.StatusOK)
	requireText(t, body,
		`<option value="">저장된 최신 회차 · KRX 정규장 · 2026-12-01 14:10 KST</option>`,
		`<option value="22222222-2222-4222-8222-222222222222">`,
		`<option value="11111111-1111-4111-8111-111111111111" selected>`)
}

func TestBuyRowsSeparateEntryKindsAndRenderOnePlan(t *testing.T) {
	run := testRun("kr")
	newRank, addRank, legacyRank := 2, 2, 3
	newEntry := at.ScoringRow{
		Symbol: "005930", Name: "삼성전자", Rank: &newRank, RowKind: "new_entry", BuyStrength: "1",
		Factors: map[string]at.ScoringFactor{"alpha_entry": {Usage: "used", Percentile: "0.8"}},
	}
	plan := &at.DerivedLevelPlan{
		State: "active", RowKind: new("new_entry"), Side: new("buy"),
		BuyLimitPrice: stringPointer("71000"), BuyMaxPrice: stringPointer("72000"),
		Quantity: stringPointer("2"), Notional: stringPointer("142000"),
	}
	newEntry.DerivedLevelPlan = plan
	addOn := at.ScoringRow{
		Symbol: "005930", Name: "삼성전자", Rank: &addRank, RowKind: "add_on", BuyStrength: "-1",
		AddOnEvidence: map[string]any{
			"position_qty": "10", "average_cost": "70000", "unrealized_pct": "0.12",
			"reason_codes": []any{"below_threshold", "stale_position"}, "future_metric": "kept",
		},
		Factors:                map[string]at.ScoringFactor{"beta_addon": {Usage: "used", Percentile: "0.2"}},
		DerivedLevelPlanReason: "row_kind_mismatch",
	}
	legacy := at.ScoringRow{Symbol: "000660", Name: "SK하이닉스", Rank: &legacyRank, BuyStrength: "0.5", Factors: map[string]at.ScoringFactor{}}
	run.Boards["buy"] = []at.ScoringRow{newEntry, addOn, legacy}
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})

	board := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, board,
		"삼성전자", "신규 진입", "추가 매수", "보유 수량: 10", "평균 단가: 70,000",
		"미실현 수익률: &#43;0.12%", "사유 코드: below_threshold, stale_position", "future metric: kept",
		`href="/symbol?board=buy&amp;market=kr&amp;row_kind=new_entry&amp;run=`+runID+`&amp;symbol=005930"`,
		`href="/symbol?board=buy&amp;market=kr&amp;row_kind=add_on&amp;run=`+runID+`&amp;symbol=005930"`,
		"계획 있는 종목 1개", "계획 없음", "주문 가격: 지정가 71,000 · 상한 72,000")
	if got := strings.Count(board, "주문 가격: 지정가 71,000 · 상한 72,000"); got != 1 {
		t.Fatalf("rendered plan detail %d times, want once", got)
	}
	if got := strings.Count(board, `class="candidate"`); got != 3 {
		t.Fatalf("rendered %d candidate rows, want 3", got)
	}
	rejectText(t, board, `{"position_qty"`, `"average_cost":"70000"`)
	if strings.Count(board, "신규 진입") < 2 {
		t.Fatalf("legacy row did not default to 신규 진입: %s", board)
	}

	newDetail := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930&row_kind=new_entry", false, 200)
	requireText(t, newDetail, "신규 진입", "&#43;100.0점", "<h4>alpha entry</h4>")
	rejectText(t, newDetail, "<h4>beta addon</h4>")
	addOnDetail := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930&row_kind=add_on", false, 200)
	requireText(t, addOnDetail, "추가 매수", "-100.0점", "<h4>beta addon</h4>")
	rejectText(t, addOnDetail, "<h4>alpha entry</h4>")
	legacyDetail := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=000660", false, 200)
	requireText(t, legacyDetail, "신규 진입")
}

func TestAddOnOnlyPlanAndLegacyDetailFallback(t *testing.T) {
	run := testRun("kr")
	rank := 4
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "005930", RowKind: "add_on", Rank: &rank, BuyStrength: "0.4",
		Factors:          map[string]at.ScoringFactor{},
		DerivedLevelPlan: &at.DerivedLevelPlan{State: "active", RowKind: new("add_on"), BuyLimitPrice: stringPointer("70000")},
	}}
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
	board := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, board, "계획 있는 종목 1개", "주문 가격: 지정가 70,000")

	legacyLink := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930", false, 200)
	requireText(t, legacyLink, "추가 매수", "저장 점수(회차 기준)")
	request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930&row_kind=new_entry", false, 404)
}

func TestBuyRowsWithoutPlanKeepNoPlanReason(t *testing.T) {
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{
		{Symbol: "005930", RowKind: "new_entry", Rank: new(2), Factors: map[string]at.ScoringFactor{}, DerivedLevelPlanReason: "no_plan_for_run"},
		{Symbol: "005930", RowKind: "add_on", Rank: new(2), Factors: map[string]at.ScoringFactor{}, DerivedLevelPlanReason: "no_plan_for_run"},
	}
	board := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, board, "계획 없음")
	rejectText(t, board, "계획은 신규 진입 행 기준", "계획 있는 종목 1개")
}

func TestBuyRankDeltasUseRowKind(t *testing.T) {
	const curID = "22222222-2222-4222-8222-222222222222"
	prev := testRun("kr")
	prev.Boards["buy"] = []at.ScoringRow{
		{Symbol: "005930", RowKind: "new_entry", Rank: new(2), Factors: map[string]at.ScoringFactor{}},
		{Symbol: "005930", RowKind: "add_on", Rank: new(9), Factors: map[string]at.ScoringFactor{}},
	}
	cur := testRun("kr")
	cur.ID = curID
	cur.Boards["buy"] = []at.ScoringRow{
		{Symbol: "005930", RowKind: "new_entry", Rank: new(2), Factors: map[string]at.ScoringFactor{}},
		{Symbol: "005930", RowKind: "add_on", Rank: new(8), Factors: map[string]at.ScoringFactor{}},
	}
	source := &fixture{run: cur, runs: []at.ScoringRunSummary{cur.ScoringRunSummary}, byID: map[string]at.ScoringRun{runID: prev, curID: cur}}
	body := request(t, handlerFor(t, source), "GET", "/?market=kr&run="+curID+"&prev_run="+runID, true, 200)
	if got := strings.Count(body, "유지"); got != 1 {
		t.Fatalf("new-entry rank delta text count = %d, want one", got)
	}
	if got := strings.Count(body, "▲1"); got != 1 {
		t.Fatalf("add-on rank delta text count = %d, want one", got)
	}
	rejectText(t, body, "▼7")
}

func TestHeldAndCashSummaryStateText(t *testing.T) {
	run := testRun("kr")
	observed := run.CutoffAt.Add(-7 * 24 * time.Hour)
	run.Boards["sell"] = []at.ScoringRow{{Symbol: "SYN", HoldingsOldestObservedAt: &observed}}
	run.Boards["cash_raising"] = []at.ScoringRow{}
	run.States = map[string]at.ScoringBoardState{
		"sell":         {State: "held", Reason: "holdings_snapshot_stale"},
		"cash_raising": {State: "empty", Reason: "no_cash_raising_candidates"},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body, "보류", "오래된 보유 스냅숏", "보유 관찰 시각 2026-11-23 14:10 KST · 컷오프 기준 7일 전", "후보 없음")
	rejectText(t, body, "회차 관찰 시각")
	body = request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr&run="+runID, false, 200)
	requireText(t, body, `href="/?board=sell&amp;market=kr&amp;run=`+runID+`"`)
	rejectText(t, body, `href="/?board=buy&amp;market=us&amp;run=`)
}

func TestHeldSummaryReportsUnknownObservationTime(t *testing.T) {
	run := testRun("kr")
	run.Boards["sell"] = []at.ScoringRow{{Symbol: "SYN"}}
	run.States = map[string]at.ScoringBoardState{"sell": {State: "held", Reason: "holdings_snapshot_stale"}}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body, "보유 관찰 시각 미확인")
	rejectText(t, body, "회차 관찰 시각", "10분 전")
}

func TestSummarySkipsMissingBoardsButKeepsUnknownPresentState(t *testing.T) {
	run := testRun("kr")
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	rejectText(t, body, "<strong>현금 확보</strong>")
	// The first handler's background refresh can still read its Boards map.
	run = testRun("kr")
	run.Boards["cash_raising"] = []at.ScoringRow{}
	body = request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body, "<strong>현금 확보</strong><span class=\"state-pill\">상태 미확인</span>")
}

func TestBinanceShowsFuturesBoardsAndSummary(t *testing.T) {
	run := testRun("binance")
	run.Boards["futures_close"] = []at.ScoringRow{}
	run.Boards["futures_short"] = []at.ScoringRow{}
	run.States = map[string]at.ScoringBoardState{
		"futures_close": {State: "empty", Reason: "no_futures_close_candidates"},
		"futures_short": {State: "ranked"},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=binance", false, 200)
	requireText(t, body, "선물 포지션 청산", "선물 숏 후보", "후보 없음", "후보 있음", "선물 청산 후보 없음")
	rejectText(t, body, "no_futures_close_candidates")
}

func TestFilterLengthMatchesBrowserUTF16Units(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{"256 Korean characters", strings.Repeat("한", 256), true},
		{"257 Korean characters", strings.Repeat("한", 257), false},
		{"128 emoji", strings.Repeat("😀", 128), true},
		{"129 emoji", strings.Repeat("😀", 129), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, valid := parseSelection(url.Values{"q": {tc.value}})
			if valid != tc.valid {
				t.Fatalf("filter validity = %v, want %v (UTF-16 length %d)", valid, tc.valid, filterLength(tc.value))
			}
		})
	}
}

func TestBoardStates(t *testing.T) {
	for _, tc := range []struct {
		name, board, state, reason, text string
	}{
		{"sell empty", "sell", "empty", "no_positions", "보유 없음"},
		{"close empty", "futures_close", "empty", "no_positions", "보유 없음"},
		{"close unavailable", "futures_close", "unavailable", "position_snapshot_unavailable", "포지션 스냅숏 미수신"},
		{"funding empty", "cash_raising", "empty", "no_ranked_buy_candidates", "no ranked buy candidates"},
		{"short unavailable", "futures_short", "unavailable", "snapshot_unavailable", "스냅숏을 불러올 수 없음"},
		{"hidden despite rows", "futures_close", "not_applicable", "", "매수 후보"},
		{"historical", "buy", "", "", "후보 데이터 없음"},
		{"all excluded", "buy", "empty", "no_ranked_candidates", "순위가 매겨진 후보 없음"},
		{"held", "sell", "held", "holdings_snapshot_stale", "오래된 보유 스냅숏"},
		{"unavailable reason", "sell", "unavailable", "holdings_snapshot_unavailable", "보유 스냅숏 미수신"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := testRun("binance")
			run.PriceBasisAt = nil
			run.PriceBasisReason = "not_recorded"
			if tc.state != "" {
				run.Boards[tc.board] = []at.ScoringRow{}
				run.States = map[string]at.ScoringBoardState{tc.board: {State: tc.state, Reason: tc.reason}}
			}
			if tc.name == "all excluded" || tc.state == "held" {
				run.Boards[tc.board] = []at.ScoringRow{{Symbol: "SYN-EXCLUDED", ExclusionReason: "market_risk"}}
			}
			if tc.state == "not_applicable" {
				run.Boards[tc.board] = []at.ScoringRow{{Symbol: "SYN-HIDDEN"}}
			}
			h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
			body := request(t, h, "GET", "/?market=binance&board="+tc.board, false, 200)
			requireText(t, body, tc.text, "점수에 쓴 가격 기준: 미기록")
			if tc.state == "not_applicable" {
				rejectText(t, body, "선물 포지션 청산", "SYN-HIDDEN")
			}
			if tc.name == "all excluded" || tc.state == "held" {
				requireText(t, body, "순위 제외", "SYN-EXCLUDED")
			}
			if tc.state == "unavailable" {
				requireText(t, body, "데이터를 사용할 수 없습니다")
				rejectText(t, body, "보유 없음")
			}
		})
	}
}

func TestSymbolPage(t *testing.T) {
	run := testRun("us")
	run.Name = "<b>가상기업</b>"
	run.Symbol = "SYN.X"
	run.LevelPlanReason = "no_plan_proven_at_cutoff"
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: run.Symbol, BuyStrength: "0.754", ExclusionReason: "market_risk",
		Factors: map[string]at.ScoringFactor{
			"momentum": {Usage: "used", Percentile: "1/3", Observation: &at.ScoringObservation{
				Value: "0.1", Source: "<synthetic>", EventAt: run.CutoffAt, FirstObservedAt: run.StoredAt,
			}},
			"flow":     {Usage: "present_but_stale", Reason: "stale"},
			"news":     {Usage: "missing", Reason: "missing_data"},
			"rsi":      {UsageReason: "not_recorded"},
			"turnover": {Usage: "used", Percentile: "-1/4"},
		},
	}}
	f := &fixture{run: run}
	h := handlerFor(t, f)
	target := "/symbol?market=us&run=" + runID + "&symbol=SYN.X"
	body := request(t, h, "GET", target, false, 200)
	requireText(t, body, "실시간 RSI(5분) · 참고 · 점수 미반영", "분봉 자료 연결 없음")
	live := body[strings.Index(body, `id="live-rsi"`):]
	live = live[:strings.Index(live, "</section>")]
	if strings.Contains(live, "0.00") || strings.Contains(live, "NaN") {
		t.Fatalf("missing live RSI rendered a number: %s", live)
	}
	requireText(t, body, "&lt;b&gt;가상기업&lt;/b&gt;", "SYN.X", "75.4점", "미확인", "시장 위험", "사용됨", "오래된 값 있음",
		"오래된 데이터", "미사용", "기록 없음", "백분위", "1/3", "사용 요인 미기록 · 준비율 미기록", "긍정 기여 · 사용 요인",
		"부정 기여 · 사용 요인", "오래된 값 있음", "미사용 요인", "사용 상태 미확인", "오래된 데이터", "데이터 누락", "기록 없음", "저장 백분위", "1/3", "-1/4", "기여 방향 긍정", "기여 방향 부정", "&lt;synthetic&gt;", "최초 수신", "‹ 점수표", "레벨 계획", "기준 시점에 확인된 계획 없음")
	positive := strings.Index(body, "긍정 기여 · 사용 요인")
	negative := strings.Index(body, "부정 기여 · 사용 요인")
	stale := strings.Index(body, "오래된 값 있음")
	unused := strings.Index(body, "미사용 요인")
	if !(positive >= 0 && positive < negative && negative < stale && stale < unused) {
		t.Fatalf("factor groups are not ordered used positive, used negative, stale, unused: %d %d %d %d", positive, negative, stale, unused)
	}
	rejectText(t, body, "<b>가상기업</b>", "<synthetic>", `id="run-notice"`)
	request(t, h, "GET", target+"&board=sell", false, 404)
	f.run.LevelPlan = &at.ScoringLevelPlan{State: "active", MockOnly: true, QuoteCurrency: "USD", RationaleCodes: []string{"missing_bars", "unknown_code"}, BuyLimitPrice: stringPtr("100"), BuyMaxPrice: stringPtr("105"), SellTargetPrice: stringPtr("120"), StopPrice: stringPtr("95"), ValidUntil: stringPtr("2026-12-01T00:00:00Z")}
	// A stored run never changes, so the board keeps its reads: the edited run is a new process.
	h = handlerFor(t, f)
	body = request(t, h, "GET", target, false, 200)
	requireText(t, body, "기록 당시 상태 · 활성", "모의 전용 · 실거래 계획이 아닙니다", "매수 지정가·상한", "100.00 – 105.00", "목표", "120.00", "손절", "95.00", "2026-12-01 09:00 KST · 기준 컷오프 뒤", "가격 봉 누락", "기타 계획 근거")
	requireText(t, body, "<dt>손절</dt>")
	rejectText(t, body, "<dt>손절·무효화</dt>")
	rejectText(t, body, "유효")
	f.run.LevelPlan.ValidUntil = stringPtr("2026-11-30T04:00:00Z")
	body = request(t, h, "GET", target, false, 200)
	requireText(t, body, "기준 컷오프까지 만료됨")
	run.Boards["buy"][0].Factors = nil
	body = request(t, h, "GET", target, false, 200)
	requireText(t, body, "저장된 요인이 없습니다")
}

func TestSymbolPageLabelsStoredPlanAndExpiryAtCutoff(t *testing.T) {
	run := testRun("kr")
	run.Symbol = "005930"
	run.LevelPlan = &at.ScoringLevelPlan{State: "active", ValidUntil: stringPtr("2026-11-30T04:00:00Z")}
	run.Boards["buy"] = []at.ScoringRow{{Symbol: run.Symbol}}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=kr&run="+runID+"&symbol=005930", false, 200)
	requireText(t, body, "기록 당시 상태 · 활성", "2026-11-30 13:00 KST · 기준 컷오프까지 만료됨")
	rejectText(t, body, "유효")
}

func stringPtr(value string) *string { return &value }

func TestChartLinksUseQualifiedMarketAndProduct(t *testing.T) {
	for _, tc := range []struct {
		market, board, symbol, want string
	}{
		{"kr", "buy", "005930", "symbol=KRX%3A005930"},
		{"upbit", "buy", "KRW-BTC", "symbol=UPBIT%3ABTCKRW"},
		{"binance", "buy", "BTCUSDT", "symbol=BINANCE%3ABTCUSDT"},
		{"binance", "futures_short", "BTCUSDT", "symbol=BINANCE%3ABTCUSDT.P"},
		{"us", "buy", "AAPL", ""},
		{"upbit", "buy", "UNKNOWN", ""},
	} {
		t.Run(tc.market+"/"+tc.board+"/"+tc.symbol, func(t *testing.T) {
			got := chartURL(tc.market, tc.board, tc.symbol)
			if tc.want == "" {
				if got != "" {
					t.Fatalf("chartURL = %q, want omitted", got)
				}
			} else if !strings.Contains(got, tc.want) {
				t.Fatalf("chartURL = %q, want it to contain %q", got, tc.want)
			}
		})
	}
}

func TestLevelPlanRationaleVocabularyIsTranslated(t *testing.T) {
	codes := []string{
		"swing_support", "atr_support_fallback", "swing_resistance", "atr_target_fallback", "atr_stop",
		"support_invalidation", "recent_range_target", "budget_default", "budget_watchlist", "watchlist_bounds_applied",
		"watchlist_max_buy_clamped", "watchlist_min_sell_raised", "daily_plan_bounds_applied", "daily_plan_max_buy_clamped",
		"fx_converted_budget", "flow_supportive", "flow_against", "disclosure_recent_unclassified", "consensus_upside",
		"mock_unlisted_candidate", "mock_venue", "insufficient_history", "bars_unavailable", "stale_bars", "price_missing",
		"zone_empty", "risk_too_wide", "target_too_close", "budget_below_one_share", "budget_below_min_notional",
		"calendar_unknown", "watchlist_side_sell_only", "watchlist_max_buy_below_zone", "daily_plan_row_not_actionable",
		"fx_unavailable", "halted_suspect", "symbol_not_nxt_eligible", "expiry_passed", "missing_bars",
	}
	for _, code := range codes {
		if got := planRationale(code); got == code || !containsHangul(got) {
			t.Errorf("planRationale(%q) = %q, want Korean text", code, got)
		}
	}
}

func containsHangul(value string) bool {
	for _, r := range value {
		if r >= '가' && r <= '힣' {
			return true
		}
	}
	return false
}

func TestSymbolChartLinkUsesSelectedMarketAndBoard(t *testing.T) {
	run := testRun("binance")
	run.Boards["futures_short"] = []at.ScoringRow{{Symbol: "BTCUSDT"}}
	h := handlerFor(t, &fixture{run: run})
	body := request(t, h, "GET", "/symbol?market=binance&run="+runID+"&board=futures_short&symbol=BTCUSDT", false, 200)
	requireText(t, body, `href="https://www.tradingview.com/chart/?symbol=BINANCE%3ABTCUSDT.P"`, "차트 열기")

	run = testRun("us")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "AAPL"}}
	h = handlerFor(t, &fixture{run: run})
	body = request(t, h, "GET", "/symbol?market=us&run="+runID+"&symbol=AAPL", false, 200)
	rejectText(t, body, "차트 열기", "tradingview.com/chart")
}

func TestRawCandidateScoreCanWrap(t *testing.T) {
	body := request(t, handlerFor(t, &fixture{}), "GET", "/assets/app.css", false, 200)
	requireText(t, body, ".candidate-score { min-width: 0; overflow-wrap: anywhere; }")
	rejectText(t, body, ".candidate-score { white-space: nowrap; }")
}

func TestScoreSignsAndFactorUsageLabels(t *testing.T) {
	if got := score(at.ScoringRow{BuyStrength: "3/4"}, "buy"); got != "+75.0점" {
		t.Fatalf("positive score = %q, want explicit plus", got)
	}
	if got := scoreTone(at.ScoringRow{BuyStrength: "-0.25"}, "buy"); got != "down" {
		t.Fatalf("negative score tone = %q, want down", got)
	}
	for key, want := range map[string]string{"used": "사용됨", "present_but_stale": "오래된 값 있음", "missing": "데이터 누락"} {
		if got := label(key); got != want {
			t.Errorf("label(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestThemeStylesAreAvailable(t *testing.T) {
	body := request(t, handlerFor(t, &fixture{}), "GET", "/assets/app.css", false, 200)
	requireText(t, body, "color-scheme: dark", "@media (prefers-color-scheme: light)", "--up:", "--down:", "grid-template-columns: minmax(0, 1.6fr")
}

func TestEmptyAndUnavailablePages(t *testing.T) {
	h := handlerFor(t, &fixture{})
	body := request(t, h, "GET", "/?market=upbit", false, 200)
	requireText(t, body, "저장된 최신 회차 없음", "저장된 점수 회차가 없습니다")
	request(t, h, "GET", "/?market=invalid", false, 404)
	request(t, h, "GET", "/?run=../", false, 404)
	request(t, h, "GET", "/?limit=-20", false, 404)
	request(t, h, "GET", "/symbol", false, 404)
	request(t, h, "GET", "/assets/HTMX-LICENSE", false, 404)
	request(t, h, "POST", "/", false, 405)

	f := &fixture{err: &at.CallError{Code: at.ErrorCodeTimeout}}
	h = uncachedHandlerFor(t, f)
	body = request(t, h, "GET", "/", false, 200)
	requireText(t, body, "불러오는 중")
	upstreamFailure := &fixture{err: &at.CallError{Code: at.ErrorCodeUpstreamUnavailable}}
	body = request(t, uncachedHandlerFor(t, upstreamFailure), "GET", "/symbol?market=kr&run="+runID+"&symbol=SYN", false, 502)
	requireText(t, body, "종목 상세를 불러올 수 없습니다")

	for _, tc := range []struct {
		name   string
		err    error
		status int
		text   string
	}{
		{"not found", &at.CallError{Status: http.StatusNotFound}, http.StatusNotFound, "저장된 데이터를 찾을 수 없습니다"},
		{"unavailable", &at.CallError{Code: at.ErrorCodeUpstreamUnavailable}, http.StatusBadGateway, "점수 회차를 불러올 수 없습니다"},
		{"timeout", &at.CallError{Code: at.ErrorCodeTimeout}, http.StatusGatewayTimeout, "응답 시간이 초과되었습니다"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixture{run: testRun("kr"), err: tc.err}
			h := handlerFor(t, f)
			body := request(t, h, "GET", "/?market=kr&run="+runID+"&q=SYN", true, tc.status)
			requireText(t, body, `id="board-rows"`, tc.text)
			rejectText(t, body, "<html", "<head>")
		})
	}
}

func TestLatestBoardUsesCacheWhileATListIsSlow(t *testing.T) {
	run := testRun("binance")
	rank := 1
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "BTCUSDT", Name: "가상 비트코인", Rank: &rank}}
	source := &blockingRunsSource{fixture: &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, started: make(chan struct{}, 1), release: make(chan struct{})}
	h, err := New(source, withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { close(source.release) })
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/?market=binance", nil).WithContext(ctx)
	res := httptest.NewRecorder()
	h.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("cached request status = %d, want 200", res.Code)
	}
	requireText(t, res.Body.String(), "가상 비트코인", "회차 생성 <span data-generated>2026-11-30 14:10 KST", "마지막 정상 수신")
	select {
	case <-source.started:
	case <-time.After(time.Second):
		t.Fatal("background AT list refresh did not start")
	}
}

func TestColdLatestBoardShowsTabAndBackgroundError(t *testing.T) {
	f := &fixture{err: &at.CallError{Code: at.ErrorCodeUpstreamUnavailable}}
	h := uncachedHandlerFor(t, f)
	body := request(t, h, "GET", "/?market=binance", false, http.StatusOK)
	requireText(t, body, "바이낸스", "불러오는 중")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status := request(t, h, "GET", "/latest-status?market=binance", false, http.StatusOK)
		if strings.Contains(status, `"failed":true`) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("cold latest refresh failure was not exposed through status")
}

func TestLatestStatusIncludesCachedRunIdentity(t *testing.T) {
	run := testRun("us")
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
	status := request(t, h, "GET", "/latest-status?market=us", false, http.StatusOK)
	requireText(t, status, `"run_id":"`+run.ID+`"`, `"fetched_at":`)
}

func TestLatestBoardKeepsCachedRunAndShowsRefreshFailure(t *testing.T) {
	run := testRun("binance")
	rank := 1
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "BTCUSDT", Name: "저장된 비트코인", Rank: &rank}}
	source := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}, err: &at.CallError{Code: at.ErrorCodeTimeout}}
	h, err := New(source, withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=binance", false, http.StatusOK)
	requireText(t, body, "저장된 비트코인", "회차 생성 <span data-generated>2026-11-30 14:10 KST")
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		status := request(t, h, "GET", "/latest-status?market=binance", false, http.StatusOK)
		if strings.Contains(status, `"failed":true`) {
			stale := request(t, h, "GET", "/?market=binance", false, http.StatusOK)
			requireText(t, stale, "저장된 비트코인", "마지막 저장 회차를 표시합니다")
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("cached run refresh failure was not exposed")
}

func TestCoverageUsesStoredFactorsAndUnknownWhenUnrecorded(t *testing.T) {
	factor := func(usage, reason string) at.ScoringFactor {
		return at.ScoringFactor{Usage: usage, UsageReason: reason, Percentile: "1/3"}
	}
	full := map[string]at.ScoringFactor{
		"rsi":      factor("used", ""),
		"momentum": factor("used", ""),
		"turnover": factor("missing", "missing_data"),
	}
	if got := coverage(at.ScoringRow{Factors: full}); got != "2/3" {
		t.Fatalf("coverage = %q, want 2/3", got)
	}
	if got := coverage(at.ScoringRow{Factors: full}); got != "2/3" {
		t.Fatalf("stored factor coverage = %q, want 2/3", got)
	}
	// The count and detail list both include every stored factor.
	withExtra := map[string]at.ScoringFactor{"news_direction": factor("used", "")}
	for name, item := range full {
		withExtra[name] = item
	}
	if got := coverage(at.ScoringRow{Factors: withExtra}); got != "3/4" {
		t.Fatalf("coverage counts all displayed factors, got %q", got)
	}
	for name, tc := range map[string]struct {
		factors map[string]at.ScoringFactor
	}{
		"null usage": {map[string]at.ScoringFactor{
			"rsi": factor("", ""), "momentum": factor("used", ""), "turnover": factor("used", ""),
		}},
		"not recorded": {map[string]at.ScoringFactor{
			"rsi": factor("", "not_recorded"), "momentum": factor("used", ""), "turnover": factor("used", ""),
		}},
		"unrecorded fallback": {map[string]at.ScoringFactor{
			"rsi": factor("", "not_recorded"), "momentum": factor("used", ""),
		}},
	} {
		if got := coverage(at.ScoringRow{Factors: tc.factors}); got != "미기록" {
			t.Errorf("%s coverage = %q, want 미기록", name, got)
		}
	}
	if got := coverage(at.ScoringRow{Factors: map[string]at.ScoringFactor{
		"rsi": factor("used", ""), "momentum": factor("used", ""),
	}}); got != "2/2" {
		t.Fatalf("coverage counts the same stored factors as detail, got %q", got)
	}
	if got := coverage(at.ScoringRow{Factors: map[string]at.ScoringFactor{
		"rsi": factor("used", ""), "rsi_5m": factor("used", ""),
	}}); got != "2/2" {
		t.Fatalf("coverage includes scored historical RSI, got %q", got)
	}
	// The same stored-field denominator applies to every board.
	if got := coverage(at.ScoringRow{Factors: full}); got != "2/3" {
		t.Fatalf("sell coverage = %q, want 2/3", got)
	}
	if got := coverage(at.ScoringRow{}); got != "미확인" {
		t.Fatalf("empty buy factors = %q, want 미확인", got)
	}
	if got := coverage(at.ScoringRow{}); got != "미확인" {
		t.Fatalf("empty sell factors = %q, want 미확인", got)
	}
}

func TestDataUsePanelMatchesStoredFactorStatesAndUnknownReaderTable(t *testing.T) {
	run := testRun("kr")
	run.PolicyVersion = "v5"
	used := at.ScoringFactor{Usage: "used", Percentile: "1/3", ValidationState: "validated"}
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "207940", Factors: map[string]at.ScoringFactor{
			"momentum": used, "rsi": used, "turnover": used, "volatility": used,
			"distance_to_support": used, "sector_strength": used, "event_direction": used, "rsi_5m": used,
		},
		ProvisionalFactors: map[string]at.ProvisionalFactor{
			"event_direction": {State: "used", Value: stringPointer("1"), Weight: stringPointer("0.5"), Source: "analyst_action"},
			"rsi_5m":          {State: "used", Value: stringPointer("63.45"), Weight: stringPointer("0.5"), Source: "kr_rsi_5m"},
		},
	}}
	run.FactorValidation = map[string]at.FactorValidation{
		"sector_strength": {ValidationState: "validated", Source: "daily_bars", SourceState: "wired", FirstStoredSession: stringPointer("2026-11-30")},
		"event_direction": {ValidationState: "provisional", Source: "toss_ai", SourceState: "wired"},
		"rsi_5m":          {ValidationState: "provisional", Source: "kr_rsi_5m", SourceState: "wired"},
	}
	stored := time.Date(2026, 12, 2, 1, 2, 0, 0, time.UTC)
	h, err := newHandlerWithDataUseAndRSI(&fixture{run: run}, nil, dataUseReaderFixture{
		"toss_investor_rankings": stored,
		"event_direction":        stored,
	}, nil, 30*time.Second, 20*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=207940", false, 200)
	requireText(t, body,
		"사용 요인 8/8", "데이터 사용", "토스 투자자 순위", "장중 수급", "섹터 강도",
		"토스 AI", "event_direction · 출처 analyst_action", "rsi_5m", "검증된 요인 · 섹터 강도",
		"2026-12-02 10:02 KST", "회차 컷오프 전 사용 가능", "가능 · 최초 적재 2026-11-30", "반영")
	boardBody := request(t, h, "GET", "/?market=kr&board=buy&run="+runID, false, 200)
	requireText(t, boardBody, "사용 요인 8/8")
	for _, tc := range []struct{ name, want, reject string }{
		{"장중 수급", "2026-12-02 10:02 KST", "확인 불가"},
		{"토스 AI", "2026-12-02 10:02 KST", "<td>반영</td>"},
		{"event_direction · 출처 analyst_action", "반영", "2026-12-02 10:02 KST"},
		{"섹터 강도", "확인 불가", "2026-12-02 10:02 KST"},
	} {
		row := dataUseRow(t, body, tc.name)
		if !strings.Contains(row, tc.want) || (tc.reject != "" && strings.Contains(row, tc.reject)) {
			t.Errorf("data-use row %q = %q; want %q and not %q", tc.name, row, tc.want, tc.reject)
		}
	}
	if row := dataUseRow(t, body, "토스 AI"); !strings.Contains(row, "<td>해당 없음</td>") || !strings.Contains(row, "<td>미반영</td>") {
		t.Errorf("Toss AI row with analyst_action source = %q, want not-applicable and not-applied", row)
	}
}

func TestDataUseTossAIRowTracksResolvedEventSource(t *testing.T) {
	storedAt := time.Date(2026, 12, 2, 1, 2, 0, 0, time.UTC)
	for _, tc := range []struct{ source, cutoff, applied string }{
		{"toss_ai", "가능", "반영"},
		{"analyst_action", "해당 없음", "미반영"},
		{"earnings_result", "해당 없음", "미반영"},
	} {
		run := testRun("kr")
		row := at.ScoringRow{ProvisionalFactors: map[string]at.ProvisionalFactor{
			"event_direction": {State: "used", Value: stringPointer("1"), Weight: stringPointer("0.5"), Source: tc.source},
		}}
		items := buildDataUse(run, row, map[string]time.Time{"event_direction": storedAt})
		var toss, direction *dataUseItem
		for i := range items {
			item := &items[i]
			switch item.Name {
			case "토스 AI":
				toss = item
			case "event_direction · 출처 " + tc.source:
				direction = item
			}
		}
		if toss == nil || toss.StoredAt != date(storedAt) || toss.Cutoff != tc.cutoff || toss.Applied != tc.applied {
			t.Errorf("source %q Toss AI row = %#v", tc.source, toss)
		}
		if direction == nil || direction.Applied != "반영" || direction.StoredAt != "확인 불가" {
			t.Errorf("source %q event_direction row = %#v", tc.source, direction)
		}
	}
}

func dataUseRow(t *testing.T, page, name string) string {
	t.Helper()
	needle := `<tr data-input="` + name + `">`
	start := strings.Index(page, needle)
	if start < 0 {
		t.Fatalf("data-use row %q not found", name)
	}
	end := strings.Index(page[start:], "</tr>")
	if end < 0 {
		t.Fatalf("data-use row %q is not closed", name)
	}
	return page[start : start+end+len("</tr>")]
}

func stringPointer(value string) *string { return &value }

func TestDataUseCutoffStateMappings(t *testing.T) {
	for _, tc := range []struct{ reason, want string }{
		{"time_unproven", "불가"},
		{"not_collected", "불가"},
		{"stale", "가능 · 오래됨"},
		{"not_applicable", "해당 없음"},
		{"", "미확인"},
	} {
		if got := cutoffFromUnusedReason(tc.reason); got != tc.want {
			t.Errorf("unused reason %q maps to %q, want %q", tc.reason, got, tc.want)
		}
	}
	cutoff := time.Date(2026, 11, 30, 5, 10, 0, 0, time.UTC)
	for _, tc := range []struct {
		state, first, firstReason, want string
	}{
		{"wired", "2026-11-29", "", "가능 · 최초 적재 2026-11-29"},
		{"wired", "2026-12-01", "", "불가"},
		{"wired", "", "no_stored_session", "불가"},
		{"not_collected", "", "source_not_collected", "불가"},
		{"not_applicable", "", "not_applicable", "해당 없음"},
		{"not_tracked", "", "not_tracked", "미확인"},
		{"unknown", "", "", "미확인"},
	} {
		v := at.FactorValidation{SourceState: tc.state, FirstStoredSessionReason: tc.firstReason}
		if tc.first != "" {
			v.FirstStoredSession = stringPointer(tc.first)
		}
		if got := cutoffFromValidation(v, cutoff, "kr"); got != tc.want {
			t.Errorf("validation state %q session %q maps to %q, want %q", tc.state, tc.first, got, tc.want)
		}
	}
}

func TestReadinessIsSeparateFromUsedFactors(t *testing.T) {
	if got := readiness(at.ScoringRow{Readiness: "0.55"}); got != "55%" {
		t.Fatalf("readiness 0.55 = %q, want 55%%", got)
	}
	for _, row := range []at.ScoringRow{
		{},
		{Readiness: "", ReadinessReason: "not_recorded"},
		{Readiness: "0", ReadinessReason: "not_recorded"},
	} {
		if got := readiness(row); got != "미기록" {
			t.Errorf("unrecorded readiness = %q, want 미기록", got)
		}
		if got := readinessTitle(row); got != "" {
			t.Errorf("unrecorded readiness title = %q, want empty", got)
		}
	}
	if got := readinessTitle(at.ScoringRow{Readiness: "7e-1"}); got != "7e-1" {
		t.Fatalf("readiness title = %q, want raw 7e-1", got)
	}
}

func groupMembers(groups []factorGroup) map[string][]string {
	members := map[string][]string{}
	for _, group := range groups {
		for _, item := range group.Factors {
			members[group.Title] = append(members[group.Title], item.Name)
		}
	}
	return members
}

func TestNeutralAndUnknownContributionStayDistinct(t *testing.T) {
	members := groupMembers(factorGroups(map[string]at.ScoringFactor{
		"zero":    {Usage: "used", Percentile: "0"},
		"zeroRat": {Usage: "used", Percentile: "0/5"},
		"pos":     {Usage: "used", Percentile: "1/3"},
		"neg":     {Usage: "used", Percentile: "-1/4"},
		"empty":   {Usage: "used", Percentile: ""},
		"broken":  {Usage: "used", Percentile: "abc"},
	}))
	contains := func(title, name string) bool {
		for _, got := range members[title] {
			if got == name {
				return true
			}
		}
		return false
	}
	for _, name := range []string{"zero", "zeroRat"} {
		if !contains("중립 기여 · 사용 요인", name) {
			t.Errorf("known zero percentile %q is not under the neutral heading: %v", name, members)
		}
	}
	for _, name := range []string{"empty", "broken"} {
		if !contains("기여도 미확인 · 사용 요인", name) {
			t.Errorf("unknown percentile %q is not under the unknown heading: %v", name, members)
		}
	}
	if contains("기여도 미확인 · 사용 요인", "zero") || contains("중립 기여 · 사용 요인", "empty") {
		t.Errorf("neutral and unknown percentiles share a heading: %v", members)
	}
}

func TestUnusedStaleMissingStayDistinct(t *testing.T) {
	members := groupMembers(factorGroups(map[string]at.ScoringFactor{
		"flow": {Usage: "present_but_stale", Reason: "missing"},
		"news": {Usage: "missing", Reason: "missing_data"},
		"rsi":  {UsageReason: "not_recorded"},
	}))
	contains := func(title, name string) bool {
		for _, got := range members[title] {
			if got == name {
				return true
			}
		}
		return false
	}
	if !contains("오래된 값 있음", "flow") {
		t.Errorf("stale factor is not stale: %v", members)
	}
	if !contains("미사용 요인", "news") {
		t.Errorf("recorded-missing factor is not unused: %v", members)
	}
	if !contains("사용 상태 미확인", "rsi") {
		t.Errorf("unrecorded factor does not stay unknown: %v", members)
	}
	if contains("데이터 누락", "momentum") {
		t.Errorf("detail listed a factor absent from stored fields: %v", members)
	}
}

func TestObservationFormattingKeepsRawInTitle(t *testing.T) {
	observed := func(value string) *at.ScoringObservation {
		return &at.ScoringObservation{Value: value, Source: "synthetic", EventAt: time.Now(), FirstObservedAt: time.Now()}
	}
	for _, tc := range []struct {
		name, factor, value, market, text, title string
	}{
		{"rsi", "rsi", "63.45", "kr", "63.5", "63.45"},
		{"momentum", "momentum", "0.01234", "us", "+1.23%", "0.01234"},
		{"distance", "distance_to_support", "-0.005", "kr", "-0.50%", "-0.005"},
		{"consensus", "consensus_revision", "0", "kr", "+0.00%", "0"},
		{"volatility", "volatility", "0.008765", "us", "+0.88%", "0.008765"},
		{"turnover kr large", "turnover", "123456789", "kr", "1.23억", "123456789"},
		{"turnover kr small", "turnover", "54321", "upbit", "5.43만", "54321"},
		{"turnover us large", "turnover", "2500000", "us", "2.50M", "2500000"},
		{"turnover us small", "turnover", "1500", "binance", "1.50K", "1500"},
		{"turnover below unit", "turnover", "999", "us", "999", ""},
		{"direction raw", "news_direction", "1", "us", "1", ""},
		{"unparseable raw", "rsi", "abc", "kr", "abc", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := observed(tc.value)
			if got := observationText(tc.factor, obs, tc.market); got != tc.text {
				t.Fatalf("observationText = %q, want %q", got, tc.text)
			}
			if got := observationTitle(tc.factor, obs, tc.market); got != tc.title {
				t.Fatalf("observationTitle = %q, want %q", got, tc.title)
			}
		})
	}
	if got := observationText("rsi", nil, "kr"); got != "미제공" {
		t.Fatalf("nil observation = %q, want 미제공", got)
	}
	if got := scoreTitle(at.ScoringRow{BuyStrength: "377/500"}, "buy"); got != "377/500" {
		t.Fatalf("buy score title = %q, want raw fraction", got)
	}
	if got := scoreTitle(at.ScoringRow{ReduceBasis: "4313/6293"}, "sell"); got != "" {
		t.Fatalf("sell score title = %q, want empty for raw display", got)
	}
}

func TestBoardSeparatesUsedFactorsAndReadiness(t *testing.T) {
	run := testRun("kr")
	run.PolicyVersion = "v4"
	used := func() map[string]at.ScoringFactor {
		return map[string]at.ScoringFactor{
			"rsi":                 {Usage: "used", Percentile: "1/3", Observation: &at.ScoringObservation{Value: "63.4", Source: "synthetic", EventAt: run.CutoffAt, FirstObservedAt: run.StoredAt}},
			"momentum":            {Usage: "used", Percentile: "1/4"},
			"turnover":            {Usage: "used", Percentile: "-1/4", Observation: &at.ScoringObservation{Value: "123456789", Source: "synthetic", EventAt: run.CutoffAt, FirstObservedAt: run.StoredAt}},
			"volatility":          {Usage: "used", Percentile: "1/5"},
			"distance_to_support": {Usage: "used", Percentile: "1/6"},
		}
	}
	rank := 1
	run.Boards["buy"] = []at.ScoringRow{
		{Symbol: "SYN-NEW", Rank: &rank, BuyStrength: "377/500", Readiness: "0.55", Factors: used()},
		{Symbol: "SYN-OLD", ReadinessReason: "not_recorded", Factors: map[string]at.ScoringFactor{
			"rsi": {UsageReason: "not_recorded"}, "momentum": {UsageReason: "not_recorded"}, "turnover": {UsageReason: "not_recorded"},
		}},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body, "사용 요인 5/5 · 준비율 55%", "사용 요인 미기록 · 준비율 미기록", `title="377/500"`, `title="0.55"`)
	requireText(t, body, "산식 v4", "매수 점수 읽는 법", "사용한 요인의 백분위를 가중평균", "주문 결과와 비용 차감 후 수익률")
	rejectText(t, body, "0/5", "0/10")

	sell := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr&board=sell", false, 200)
	rejectText(t, sell, "매수 점수 읽는 법")
}

func TestHtmxKeepsAccessTargetIntact(t *testing.T) {
	body := request(t, handlerFor(t, &fixture{}), "GET", "/?market=upbit", false, 200)
	requireText(t, body, `"code":"401","swap":false`, `"code":"403","swap":false`, `"code":"[45]..","swap":true,"error":true`)
	i401 := strings.Index(body, `"code":"401","swap":false`)
	i403 := strings.Index(body, `"code":"403","swap":false`)
	i45 := strings.Index(body, `"code":"[45].."`)
	if !(i401 >= 0 && i403 >= 0 && i45 >= 0 && i401 < i45 && i403 < i45) {
		t.Fatalf("401/403 must disable swaps before the 4xx/5xx rule: %d %d %d", i401, i403, i45)
	}
}

func TestSymbolNeutralFactorRendersExplicitHeading(t *testing.T) {
	run := testRun("us")
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "SYN.X", BuyStrength: "0",
		Factors: map[string]at.ScoringFactor{
			"momentum": {Usage: "used", Percentile: "0"},
			"flow":     {Usage: "used", Percentile: ""},
		},
	}}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=us&run="+runID+"&symbol=SYN.X", false, 200)
	requireText(t, body, "중립 기여 · 사용 요인", "기여도 미확인 · 사용 요인", "기여 방향 중립")
}

func TestUsageLabelKeepsReasonTextIntact(t *testing.T) {
	if got := usageLabel("missing"); got != "미사용" {
		t.Fatalf("usageLabel(missing) = %q, want 미사용", got)
	}
	if got := usageLabel("used"); got != "사용됨" {
		t.Fatalf("usageLabel(used) = %q, want 사용됨", got)
	}
	if got := label("missing"); got != "데이터 누락" {
		t.Fatalf("label(missing) = %q, want 데이터 누락 for the reason line", got)
	}
}

func TestCoverageUsesSameStoredFactorSetForEveryBoard(t *testing.T) {
	recorded := map[string]at.ScoringFactor{
		"rsi": {Usage: "used", Percentile: "1/3"}, "momentum": {Usage: "used", Percentile: "1/4"},
	}
	if got := coverage(at.ScoringRow{Factors: recorded}); got != "2/2" {
		t.Errorf("coverage = %q, want 2/2", got)
	}
}

func TestHeaderCountMatchesDetailForStoredExtras(t *testing.T) {
	run := testRun("kr")
	run.PolicyVersion = "v4"
	stored := map[string]at.ScoringFactor{
		"rsi": {Usage: "used", Percentile: "1/3"}, "momentum": {Usage: "used", Percentile: "1/4"},
		"turnover": {Usage: "used", Percentile: "1/5"}, "volatility": {Usage: "used", Percentile: "1/6"},
		"distance_to_support": {Usage: "used", Percentile: "1/7"},
		"news_direction":      {Usage: "missing", Reason: "missing_data"},
		"investor_flow":       {Usage: "missing", Reason: "missing_data"},
	}
	rank := 1
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "SYN", Rank: &rank, BuyStrength: "1/2", Readiness: "0.55", Factors: stored}}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body, "사용 요인 5/7 · 준비율 55%")
	rejectText(t, body, "5/5")
}

func TestStaleFactorKeepsDataMissingReason(t *testing.T) {
	run := testRun("us")
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "SYN.X",
		Factors: map[string]at.ScoringFactor{
			"flow": {Usage: "present_but_stale", Reason: "missing"},
		},
	}}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=us&run="+runID+"&symbol=SYN.X", false, 200)
	requireText(t, body, "요인 상태 · 오래된 값 있음", "요인 사유 · 데이터 누락")
	rejectText(t, body, "요인 사유 · 미사용")
}

func TestBoardPrevRunDeltas(t *testing.T) {
	const curID = "22222222-2222-4222-8222-222222222222"
	rank := func(value int) *int { return &value }
	row := func(symbol string, current *int) at.ScoringRow {
		return at.ScoringRow{Symbol: symbol, Name: "종목 " + symbol, Rank: current, BuyStrength: "1/1", Readiness: "1"}
	}
	prev := testRun("kr")
	prev.Boards["buy"] = []at.ScoringRow{
		row("AAA", rank(1)), row("BBB", rank(2)), row("CCC", rank(3)), row("DDD", nil), row("GGG", rank(1)),
	}
	cur := testRun("kr")
	cur.ID = curID
	cur.Boards["buy"] = []at.ScoringRow{
		row("AAA", rank(2)), row("BBB", rank(1)), row("CCC", rank(3)),
		row("EEE", rank(4)), row("DDD", nil), row("GGG", nil),
	}
	source := &fixture{
		run:  cur,
		runs: []at.ScoringRunSummary{cur.ScoringRunSummary},
		byID: map[string]at.ScoringRun{runID: prev, curID: cur},
	}
	handler := handlerFor(t, source)

	fragment := request(t, handler, "GET", "/?market=kr&board=buy&run="+curID+"&prev_run="+runID, true, 200)
	requireText(t, fragment, "▲1", "▼1", "유지", "신규")
	if got := strings.Count(fragment, "rank-delta"); got != 4 {
		t.Fatalf("delta spans = %d, want 4 (DDD and GGG carry none)", got)
	}
	plain := request(t, handler, "GET", "/?market=kr&board=buy&run="+curID, true, 200)
	rejectText(t, plain, "rank-delta")
	same := request(t, handler, "GET", "/?market=kr&board=buy&run="+curID+"&prev_run="+curID, true, 200)
	rejectText(t, same, "rank-delta")
	bogus := request(t, handler, "GET", "/?market=kr&board=buy&run="+curID+"&prev_run=zzz", true, 200)
	rejectText(t, bogus, "rank-delta")
}

func TestBuyBoardShowsDerivedPlanCells(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{
		{
			Symbol: "111111", Rank: new(1), BuyStrength: "0.5", Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{
				PlanID: new(int64(90001)), PlanVersion: 2,
				State: "active", MockOnly: true, QuoteCurrency: "KRW",
				BuyLimitPrice: new("100.10"), BuyMaxPrice: new("105"),
				Quantity: new("10"), Notional: new("1001.00"),
				SellTargetPrice: new("120"), StopPrice: new("95"),
				ValidUntil: new("2026-12-01T00:00:00Z"),
				DataCutoff: "2026-11-30T05:00:00+00:00",
			},
		},
		{
			Symbol: "222222", Rank: new(2), BuyStrength: "0.4", Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{
				State: "watch", MockOnly: false, QuoteCurrency: "KRW",
				ReasonCode: new("missing_bars"),
				ValidUntil: new("2026-12-02T00:00:00Z"),
			},
		},
		{
			Symbol: "333333", Rank: new(3), BuyStrength: "0.3", Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlanReason: "no_plan_for_run",
		},
	}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/?market=kr&board=buy&run="+runID, false, 200)
	requireText(t, body,
		"계획 #90001 v2 · 주문 아님 · 모의 전용 · 미승인·미가동 · 계획 유효 (주문 기록 미조회 · 제출 여부 확인 불가)", "모의 전용",
		"신규 진입 · 국내 · 정규장 · 기준 2026-11-30 14:00 KST · 만료 2026-12-01 09:00 KST",
		"주문 가격: 지정가 100 · 상한 105", "수량 10 · 금액 1,001 KRW",
		"목표: 120", "손절·무효화: 95",
		"데이터·정책 차단 (가격 봉 누락)", "만료 2026-12-02 09:00 KST",
		"계획 없음",
	)
}

func TestBuyBoardWatchUnknownReasonRendersCode(t *testing.T) {
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "111111", Factors: map[string]at.ScoringFactor{},
		DerivedLevelPlan: &at.DerivedLevelPlan{
			State: "watch", QuoteCurrency: "KRW", ReasonCode: new("future_reason"),
		},
	}}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/?market=kr&board=buy&run="+runID, false, 200)
	requireText(t, body, "데이터·정책 차단 (future_reason)")
	rejectText(t, body, "기타 계획 근거")
}

func TestSellBoardShowsDerivedPlanCells(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	run.States = map[string]at.ScoringBoardState{"sell": {State: "held", Reason: "holdings_snapshot_stale"}}
	run.Boards["sell"] = []at.ScoringRow{
		{
			Symbol: "111111", Factors: map[string]at.ScoringFactor{},
			HoldingsOldestObservedAt: &run.CutoffAt,
			DerivedLevelPlan: &at.DerivedLevelPlan{
				State: "active", Side: new("reduce"), QuoteCurrency: "KRW",
				Trigger:    &at.PlanTrigger{Kind: "bid_target_or_stop", Params: map[string]string{"target_price": "120", "stop_price": "95"}},
				OrderPrice: &at.PlanOrderPrice{Method: "limit_at_bid", LowerBound: "93", UpperBound: "120"},
				Held: &at.PlanHeld{Decision: "reduce", Quantity: at.PlanHeldQuantity{
					Held: new("10"), Planned: new("3"), ReservationState: "known",
				}},
			},
		},
		{
			Symbol: "222222", Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlanReason: "source_unavailable",
		},
	}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/?market=kr&board=sell&run="+runID, false, 200)
	requireText(t, body,
		"계획 · 주문 아님 · 실계좌 대상 · 미승인·미가동 · 계획 유효", "보유분 감축",
		"익절 조건: 매수호가 ≥ 120", "손절 조건: 매수호가 ≤ 95",
		"주문 가격: 최우선 매수호가 · 하한 93 · 상한 120",
		"감축 수량 3 · 보유 10",
		"계획 없음(계획 정보를 불러올 수 없음)",
	)
}

func TestFuturesBoardsShowMissingPlanReason(t *testing.T) {
	run := testRun("binance")
	run.Boards["futures_close"] = []at.ScoringRow{{
		Symbol: "BTCUSDT", Factors: map[string]at.ScoringFactor{},
		DerivedLevelPlanReason: "plan_product_unsupported",
	}}
	run.Boards["futures_short"] = []at.ScoringRow{{
		Symbol: "ETHUSDT", Factors: map[string]at.ScoringFactor{},
	}}
	run.States = map[string]at.ScoringBoardState{
		"futures_close": {State: "held"},
		"futures_short": {State: "ranked"},
	}
	for _, board := range []string{"futures_close", "futures_short"} {
		body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/?market=binance&board="+board+"&run="+runID, false, 200)
		if board == "futures_close" {
			requireText(t, body, "계획 없음(상품 미지원)")
		} else {
			requireText(t, body, "계획 없음(사유 미확인)")
		}
		rejectText(t, body, "계획 · 주문 아님")
	}
}

func TestDerivedPlanVocabulary(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	valid := "2026-12-01T00:00:00Z"
	expired := "2026-11-30T04:00:00Z"
	for _, tc := range []struct {
		name, status, stageReason, watch string
		plan                             *at.DerivedLevelPlan
	}{
		{"active valid", stageValid, "주문 기록 미조회 · 제출 여부 확인 불가", "", &at.DerivedLevelPlan{State: "active", ValidUntil: &valid}},
		{"active expired", stageBlocked, "계획 만료", "", &at.DerivedLevelPlan{State: "active", ValidUntil: &expired}},
		{"active no expiry", stageValid, "주문 기록 미조회 · 제출 여부 확인 불가", "", &at.DerivedLevelPlan{State: "active"}},
		{"watch blocked", stageBlocked, "가격 봉 누락", "", &at.DerivedLevelPlan{State: "watch", ReasonCode: new("missing_bars")}},
		{"watch hold", stageWatching, "", "장기 보유 판단", &at.DerivedLevelPlan{State: "watch", ReasonCode: new("long_horizon_hold")}},
		{"watch no reason", stageBlocked, "차단 사유 미기록", "", &at.DerivedLevelPlan{State: "watch"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status, reason, watch := planStage(tc.plan, now, planEvidence{})
			if status != tc.status || reason != tc.stageReason || watch != tc.watch {
				t.Fatalf("planStage = %q, %q, %q, want %q, %q, %q", status, reason, watch, tc.status, tc.stageReason, tc.watch)
			}
		})
	}
	for reason, want := range map[string]string{
		"no_plan_for_run": "해당 회차의 계획 없음", "no_reduce_plan": "감축 계획 없음",
		"not_applicable_board": "이 보드에는 계획 없음", "row_kind_mismatch": "다른 행 기준 계획",
		"plan_product_unsupported": "상품 미지원",
		"source_unavailable":       "계획 정보를 불러올 수 없음",
	} {
		if got := derivedPlanReason(reason); got != want {
			t.Errorf("derivedPlanReason(%q) = %q, want %q", reason, got, want)
		}
	}
	if got := derivedPlanReason(""); !containsHangul(got) {
		t.Errorf("derivedPlanReason(\"\") = %q, want Korean fallback", got)
	}
	if got := derivedPlanReason("future_reason"); got != "future_reason" {
		t.Errorf("derivedPlanReason(future_reason) = %q, want code as-is", got)
	}
	for _, code := range []string{
		"symbol_not_nxt_eligible", "halted_suspect", "calendar_unknown", "expiry_passed",
		"insufficient_history", "stale_bars", "price_missing", "zone_empty", "risk_too_wide",
		"target_too_close", "budget_below_one_share", "budget_below_min_notional", "fx_unavailable",
		"daily_plan_row_not_actionable", "watchlist_max_buy_below_zone", "watchlist_side_sell_only",
		"missing_bars", "bars_unavailable", "mock_unlisted_candidate", "mock_venue",
	} {
		if got := derivedWatchReason(code); got == code || !containsHangul(got) {
			t.Errorf("derivedWatchReason(%q) = %q, want Korean text", code, got)
		}
	}
	if got := planValidDate(new("2026-12-01T00:00:00Z")); got != "2026-12-01 09:00 KST" {
		t.Errorf("planValidDate = %q", got)
	}
	if got := planValidDate(nil); got == "" {
		t.Error("planValidDate(nil) must never be blank")
	}
}
