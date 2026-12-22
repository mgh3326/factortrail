package board

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func exampleJSON(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "autotrader", "candidate-scoring", "v1", "examples", name))
	if err != nil {
		t.Fatal(err)
	}
	var value any
	if err := yaml.Unmarshal(raw, &value); err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func buyPlan() *at.DerivedLevelPlan {
	return &at.DerivedLevelPlan{
		PlanID: new(int64(90001)), BatchID: new(int64(4101)), PlanVersion: 2,
		Symbol: "KRW-BTC", State: "active", Side: new("buy"), Horizon: new("short"), RowKind: new("new_entry"),
		QuoteCurrency: "KRW", MockOnly: true,
		Trigger:    &at.PlanTrigger{Kind: "ask_at_or_below", Params: map[string]string{"price": "150000000", "session": "continuous", "venue": "UPBIT", "max_quote_age_seconds": "5"}},
		OrderPrice: &at.PlanOrderPrice{Method: "limit_at_plan", LowerBound: "150000000", UpperBound: "151000000"},
		Quantity:   new("0.001"), Notional: new("150000"),
		SellTargetPrice: new("165000000"), StopPrice: new("140000000"),
		DataCutoff: "2026-12-07T03:17:00+00:00", ValidUntil: new("2026-12-08T03:17:00Z"),
	}
}

func upbitRun() at.ScoringRun {
	cutoff := time.Date(2026, 12, 7, 3, 17, 0, 0, time.UTC)
	return at.ScoringRun{
		ScoringRunSummary: at.ScoringRunSummary{
			ID: runID, Market: "upbit", Venue: "UPBIT", Session: "continuous",
			CutoffAt: cutoff, StoredAt: cutoff.Add(time.Minute),
		},
		Boards: map[string][]at.ScoringRow{
			"buy": {
				{Symbol: "KRW-BTC", Name: "비트코인", RowKind: "new_entry", Rank: new(1), BuyStrength: "0.5",
					Factors: map[string]at.ScoringFactor{}, DerivedLevelPlan: buyPlan()},
			},
			"sell": {
				{Symbol: "KRW-BTC", Name: "비트코인", Factors: map[string]at.ScoringFactor{}, DerivedLevelPlanReason: "no_reduce_plan"},
			},
		},
	}
}

// Acceptance 1: the a197acda shape. The same symbol sits on the buy and sell
// boards with only a buy plan; the sell tab says 감축 계획 없음 and never
// shows the buy plan's trigger, price or quantity.
func TestSellBoardNeverTakesTheBuyPlan(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := upbitRun()
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})

	buy := request(t, h, "GET", "/?market=upbit&board=buy", false, 200)
	requireText(t, buy, "신규 진입", "매수 발동 조건: 매도호가 ≤ 150,000,000",
		"주문 가격: 지정가 150,000,000 · 상한 151,000,000", "수량 0.001 · 금액 150,000 KRW")

	sell := request(t, h, "GET", "/?market=upbit&board=sell", false, 200)
	requireText(t, sell, "감축 계획 없음", "비트코인")
	rejectText(t, sell, "매수 발동 조건", "주문 가격", "수량 0.001", "150,000,000", "목표:")

	// The pre-8541 payload put the buy plan on the sell row. A sell row
	// still takes only a reduce plan.
	legacy := upbitRun()
	legacy.Boards["sell"] = []at.ScoringRow{{
		Symbol: "KRW-BTC", Factors: map[string]at.ScoringFactor{},
		DerivedLevelPlan: buyPlan(),
	}}
	sell = request(t, handlerFor(t, &fixture{run: legacy, runs: []at.ScoringRunSummary{legacy.ScoringRunSummary}}), "GET", "/?market=upbit&board=sell", false, 200)
	requireText(t, sell, "감축 계획 없음")
	rejectText(t, sell, "매수 발동 조건", "주문 가격", "150,000,000")
}

// Acceptance 2: the 2f3b3ccb shape. The list and the detail render the same
// derived plan for 005930, and the point-in-time line stays separate.
func TestListAndDetailRenderTheSameDerivedPlan(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "005930", Name: "삼성전자", RowKind: "new_entry", Rank: new(1), BuyStrength: "0.5",
		Factors: map[string]at.ScoringFactor{},
		DerivedLevelPlan: &at.DerivedLevelPlan{
			PlanID: new(int64(90001)), PlanVersion: 2, Symbol: "005930",
			State: "active", Side: new("buy"), RowKind: new("new_entry"), QuoteCurrency: "KRW",
			Trigger:    &at.PlanTrigger{Kind: "ask_at_or_below", Params: map[string]string{"price": "71000", "session": "regular", "venue": "KRX"}},
			OrderPrice: &at.PlanOrderPrice{Method: "limit_at_plan", LowerBound: "71000", UpperBound: "72000"},
			Quantity:   new("2"), Notional: new("142000"),
			DataCutoff: "2026-12-07T03:00:00+00:00", ValidUntil: new("2026-12-08T03:00:00Z"),
		},
	}}
	run.LevelPlan = nil
	run.LevelPlanReason = "no_plan_proven_at_cutoff"
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})

	list := request(t, h, "GET", "/?market=kr&board=buy&run="+runID, false, 200)
	requireText(t, list, "계획 #90001 v2 · 주문 아님 · 실계좌 대상 · 미승인·미가동 · 계획 유효",
		"매수 발동 조건: 매도호가 ≤ 71,000 · KRX · 정규장",
		"주문 가격: 지정가 71,000 · 상한 72,000", "수량 2 · 금액 142,000 KRW")

	detail := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=005930&row_kind=new_entry", false, 200)
	requireText(t, detail, "회차 후 생성 계획", "계획 #90001 v2 · 주문 아님 · 실계좌 대상 · 미승인·미가동 · 계획 유효",
		"매수 발동 조건: 매도호가 ≤ 71,000 · KRX · 정규장",
		"주문 가격: 지정가 71,000 · 상한 72,000", "수량 2 · 금액 142,000 KRW",
		"기준 시점 계획", "기준 시점에 확인된 계획 없음")
}

// A US plan keeps its fractional quantity through planQuantityText.
func TestPlanQuantityTextKeepsUSFractionalQuantity(t *testing.T) {
	plan := &at.DerivedLevelPlan{Quantity: new("0.5")}
	if got := planQuantityText(plan, "us", "buy"); got != "수량 0.5" {
		t.Fatalf("planQuantityText = %q, want %q", got, "수량 0.5")
	}
}

// Acceptance 3: a reduce row keeps its take-profit and stop legs apart from
// the order price bounds; a long-horizon hold row says 계속 보유 with its
// reason, thesis state and next review date.
func TestReduceAndHoldPlansRenderTheirOwnEvidence(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("upbit")
	run.Venue = "UPBIT"
	run.Session = "continuous"
	run.Boards["sell"] = []at.ScoringRow{
		{
			Symbol: "KRW-BTC", Name: "비트코인", Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{
				PlanID: new(int64(90002)), PlanVersion: 2, Symbol: "KRW-BTC",
				State: "active", Side: new("reduce"), Horizon: new("short"), QuoteCurrency: "KRW",
				Trigger: &at.PlanTrigger{Kind: "bid_target_or_stop", Params: map[string]string{
					"target_price": "120", "stop_price": "95", "min_bid_depth": "5",
					"session": "continuous", "venue": "UPBIT", "max_quote_age_seconds": "5",
				}},
				OrderPrice: &at.PlanOrderPrice{Method: "limit_at_bid", LowerBound: "93", UpperBound: "120",
					Params: map[string]string{"stop_price": "95", "max_slippage_bps": "100"}},
				Held: &at.PlanHeld{Decision: "reduce", Quantity: at.PlanHeldQuantity{
					Held: new("10"), Planned: new("3"), ReservationState: "known",
				}},
				DataCutoff: "2026-12-07T03:17:00+00:00", ValidUntil: new("2026-12-08T03:17:00Z"),
			},
		},
		{
			Symbol: "KRW-ETH", Name: "이더리움", Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{
				PlanID: new(int64(90003)), PlanVersion: 2, Symbol: "KRW-ETH",
				State: "watch", Side: new("reduce"), Horizon: new("long"), QuoteCurrency: "KRW",
				ReasonCode:  new("long_horizon_hold"),
				LongHorizon: &at.PlanLongHorizon{Judgement: new("hold"), ThesisState: "intact", NextReviewDate: "2026-12-14"},
				Held: &at.PlanHeld{Decision: "hold", Reason: new("thesis_intact"), Quantity: at.PlanHeldQuantity{
					Held: new("4"), ReservationState: "known",
				}},
				DataCutoff: "2026-12-07T03:17:00+00:00",
			},
		},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=upbit&board=sell", false, 200)
	requireText(t, body,
		"보유분 감축", "계획 유효",
		"익절 조건: 매수호가 ≥ 120 · 호가 잔량 ≥ 5 · UPBIT · 상시 거래 · 견적 5초 이내",
		"손절 조건: 매수호가 ≤ 95",
		"주문 가격: 최우선 매수호가 · 하한 93 · 상한 120",
		"감축 수량 3 · 보유 10",
		"계속 보유", "감시 중 · 장기 보유 판단",
		"보유 사유: 논지 유지", "논지 상태: 유지", "다음 검토: 2026-12-14",
	)
}

// Acceptance 4: a buy row separates the trigger from the order price and
// quantity, and labels an add-on plan 추가 매수.
func TestBuyPlanSeparatesTriggerFromOrderPrice(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("upbit")
	run.Venue = "UPBIT"
	run.Session = "continuous"
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: "KRW-SOL", Name: "솔라나", RowKind: "add_on", Rank: new(1), BuyStrength: "0.5",
		Factors: map[string]at.ScoringFactor{},
		DerivedLevelPlan: &at.DerivedLevelPlan{
			PlanID: new(int64(90004)), PlanVersion: 2, Symbol: "KRW-SOL",
			State: "active", Side: new("buy"), Horizon: new("short"), RowKind: new("add_on"), QuoteCurrency: "KRW",
			Trigger: &at.PlanTrigger{Kind: "ask_at_or_below", Params: map[string]string{
				"price": "195000", "session": "continuous", "venue": "UPBIT", "max_quote_age_seconds": "5",
			}},
			OrderPrice: &at.PlanOrderPrice{Method: "limit_at_plan", LowerBound: "195000", UpperBound: "195000"},
			Quantity:   new("1"), Notional: new("195000"),
			DataCutoff: "2026-12-07T03:17:00+00:00", ValidUntil: new("2026-12-08T03:17:00Z"),
		},
	}}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=upbit&board=buy", false, 200)
	requireText(t, body,
		"추가 매수",
		"매수 발동 조건: 매도호가 ≤ 195,000 · UPBIT · 상시 거래 · 견적 5초 이내</small>",
		"주문 가격: 지정가 195,000 · 상한 195,000</small>",
		"수량 1 · 금액 195,000 KRW",
	)
}

// Acceptance 5: the board shows only the statuses it has evidence for.
func TestBoardPlanStatusVocabulary(t *testing.T) {
	nowFunc = func() time.Time { return time.Date(2026, 12, 7, 4, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{
		{Symbol: "111111", Rank: new(1), Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{State: "active", Side: new("buy"), RowKind: new("new_entry"), ValidUntil: new("2026-12-08T00:00:00Z")}},
		{Symbol: "222222", Rank: new(2), Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{State: "active", Side: new("buy"), RowKind: new("new_entry"), ValidUntil: new("2026-12-06T00:00:00Z")}},
		{Symbol: "333333", Rank: new(3), Factors: map[string]at.ScoringFactor{},
			DerivedLevelPlan: &at.DerivedLevelPlan{State: "watch", ReasonCode: new("missing_bars")}},
	}
	h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})

	// The rows fragment is board output without the site header.
	rows := request(t, h, "GET", "/?market=kr&board=buy&run="+runID, true, 200)
	requireText(t, rows, "계획 유효", "데이터·정책 차단 (계획 만료)", "데이터·정책 차단 (가격 봉 누락)")
	rejectText(t, rows, "감시 중", "조건 충족", "브로커", "체결", "미제출", "계획 만료</small>")

	for symbol, status := range map[string]string{"111111": "계획 유효", "222222": "데이터·정책 차단 (계획 만료)", "333333": "데이터·정책 차단 (가격 봉 누락)"} {
		detail := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol="+symbol, false, 200)
		plan := planSection(detail)
		requireText(t, plan, "회차 후 생성 계획", status)
		rejectText(t, plan, "감시 중", "조건 충족", "브로커", "체결", "미제출")
	}
}

// planSection cuts the detail page's level-plan panel out of the site chrome,
// whose menu links to the order screen.
func planSection(body string) string {
	const marker = "<h2>레벨 계획</h2>"
	start := strings.Index(body, marker)
	if start < 0 {
		return body
	}
	end := strings.Index(body[start+len(marker):], "</section>")
	if end < 0 {
		return body[start:]
	}
	return body[start : start+len(marker)+end]
}

// Acceptance 6: the default upbit run renders when the background list+run
// refresh cannot finish inside its budget. The pinned run link already
// worked; the default page used to show an empty loading page.
func TestUpbitDefaultRunLoadsWhenRefreshIsSlow(t *testing.T) {
	previous := backgroundDetailBudget
	backgroundDetailBudget = 50 * time.Millisecond
	t.Cleanup(func() { backgroundDetailBudget = previous })
	h := upbitDefaultHandler(t)
	body := request(t, h, "GET", "/?market=upbit", false, http.StatusOK)
	requireText(t, body, "가상전자", "회차 11111111", "저장된 최신 회차")
	rejectText(t, body, "불러오는 중", "회차를 불러오지 못했습니다")
}

// upbitDefaultHandler serves the pinned run_page.yaml and run.yaml as an
// upbit upstream whose run detail is slower than backgroundDetailBudget.
func upbitDefaultHandler(t *testing.T) http.Handler {
	t.Helper()
	page := exampleJSON(t, "run_page.yaml")
	runBody := exampleJSON(t, "run.yaml")
	var pageValue map[string]any
	if err := json.Unmarshal(page, &pageValue); err != nil {
		t.Fatal(err)
	}
	pageValue["runs"].([]any)[0].(map[string]any)["market"] = "upbit"
	pageValue["runs"].([]any)[0].(map[string]any)["venue"] = "UPBIT"
	pageValue["runs"].([]any)[0].(map[string]any)["session"] = "continuous"
	page, _ = json.Marshal(pageValue)
	var runValue map[string]any
	if err := json.Unmarshal(runBody, &runValue); err != nil {
		t.Fatal(err)
	}
	runValue["market"] = "upbit"
	runValue["venue"] = "UPBIT"
	runValue["session"] = "continuous"
	runBody, _ = json.Marshal(runValue)

	const id = "11111111-1111-4111-8111-111111111111"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/trading/api/candidate-scoring/runs":
			_, _ = w.Write(page)
		case "/trading/api/candidate-scoring/runs/" + id:
			// The background refresh gives up at backgroundDetailBudget; the
			// request path must still render this run.
			time.Sleep(150 * time.Millisecond)
			_, _ = w.Write(runBody)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	client, err := at.NewScoring(server.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(client)
	if err != nil {
		t.Fatal(err)
	}
	return h
}
