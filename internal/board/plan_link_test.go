package board

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// The 12-09 13:40 run of the operator's repro (hk 8589).
const reproRunID = "f4d79a48-0adb-46b8-8205-387ef3c6a7a6"

func reproPlan() *at.DerivedLevelPlan {
	return &at.DerivedLevelPlan{
		PlanID: new(int64(35764)), BatchID: new(int64(4101)), PlanVersion: 235,
		Symbol: "KRW-BTC", ScoringRunID: reproRunID,
		State: "active", Side: new("buy"), Horizon: new("short"), RowKind: new("new_entry"), QuoteCurrency: "KRW",
		Trigger:    &at.PlanTrigger{Kind: "ask_at_or_below", Params: map[string]string{"price": "58100000", "session": "continuous", "venue": "UPBIT"}},
		OrderPrice: &at.PlanOrderPrice{Method: "limit_at_plan", LowerBound: "58100000", UpperBound: "58200000"},
		Quantity:   new("0.001"), Notional: new("58100"),
		StopPrice: new("55000000"), InvalidationPrice: new("54000000"),
		Atr: new("900000"), SupportPrice: new("58000000"), ResistancePrice: new("61000000"),
		LastBarAt: new("2026-12-09T04:35:00Z"), DataCutoff: "2026-12-09T04:40:00+00:00",
		ValidUntil: new("2026-12-10T04:40:00Z"),
	}
}

// reproRun is the f4d79a48 shape: the new-entry row has plan #35764 v235 and
// AT attached the same symbol-level plan to the add-on row too.
func reproRun(addOnPlan *at.DerivedLevelPlan, addOnReason string) at.ScoringRun {
	cutoff := time.Date(2026, 12, 9, 4, 40, 0, 0, time.UTC)
	return at.ScoringRun{
		ScoringRunSummary: at.ScoringRunSummary{
			ID: reproRunID, Market: "upbit", Venue: "UPBIT", Session: "continuous",
			CutoffAt: cutoff, StoredAt: cutoff.Add(time.Minute),
		},
		Boards: map[string][]at.ScoringRow{
			"buy": {
				{Symbol: "KRW-BTC", Name: "비트코인", RowKind: "new_entry", Rank: new(1), BuyStrength: "0.5",
					Factors: map[string]at.ScoringFactor{}, DerivedLevelPlan: reproPlan()},
				{Symbol: "KRW-BTC", Name: "비트코인", RowKind: "add_on", Rank: new(2), BuyStrength: "0.3",
					Factors: map[string]at.ScoringFactor{}, DerivedLevelPlan: addOnPlan, DerivedLevelPlanReason: addOnReason},
			},
			"sell": {},
		},
	}
}

func reproPage(t *testing.T, run at.ScoringRun, rowKind string, opts ...Option) string {
	return reproPageMode(t, run, rowKind, "", opts...)
}

func reproPageMode(t *testing.T, run at.ScoringRun, rowKind, priceMode string, opts ...Option) string {
	t.Helper()
	nowFunc = func() time.Time { return time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	source := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := New(source, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return request(t, h, "GET", "/symbol?detail=retro&board=buy&market=upbit&row_kind="+rowKind+"&run="+reproRunID+"&symbol=KRW-BTC&price_mode="+priceMode, false, 200)
}

// Acceptance 1: the add-on row without its own plan shows no plan card; the
// new-entry row shows #35764 v235. AT attached the new-entry plan to the
// add-on row as well, which is the leak the operator saw.
func TestAddOnRowNeverBorrowsTheNewEntryPlan(t *testing.T) {
	for name, addOn := range map[string]*at.DerivedLevelPlan{
		"no plan":                     nil,
		"new-entry plan attached too": reproPlan(),
	} {
		t.Run(name, func(t *testing.T) {
			run := reproRun(addOn, "no_plan_for_run")
			addOnPage := reproPage(t, run, "add_on")
			requireText(t, addOnPage, "계획 없음")
			rejectText(t, addOnPage, "#35764", "v235", "지정가 58,100,000")
			requireText(t, planSection(addOnPage), "계획 없음")
			rejectText(t, planSection(addOnPage), "58,100,000")
			requireLine(t, lines(addOnPage), "first-plan", "missing", "계획 없음")

			entryPage := reproPage(t, reproRun(addOn, "no_plan_for_run"), "new_entry")
			requireText(t, entryPage, "계획 #35764 v235", "주문 가격: 지정가 58,100,000 · 상한 58,200,000")
		})
	}
}

// The stored-plan line of the detail names the row's own plan only.
func TestStoredPlanLineIsTheRowsOwnPlan(t *testing.T) {
	run := reproRun(reproPlan(), "")
	addOn := reproPage(t, run, "add_on")
	got := lines(addOn)
	requireLine(t, got, "first-plan", "missing", "계획 없음")
	if strings.Contains(got["first-plan"], "35764") {
		t.Fatalf("add-on stored plan line shows the new-entry plan: %q", got["first-plan"])
	}
	entry := lines(reproPage(t, reproRun(reproPlan(), ""), "new_entry"))
	requireLine(t, entry, "first-plan", "value", "계획 #35764 v235")
}

// When the response cannot prove the link the board says so and names no plan.
func TestPlanWithoutLinkEvidenceIsNotShown(t *testing.T) {
	noKind := reproPlan()
	noKind.RowKind = nil // an add-on row cannot claim a plan whose kind is unknown
	noRun := reproPlan()
	noRun.ScoringRunID = ""
	for name, tc := range map[string]struct {
		rowKind string
		plan    *at.DerivedLevelPlan
	}{
		"add-on row, plan row kind not recorded": {"add_on", noKind},
		"new-entry row, plan names no run":       {"new_entry", noRun},
	} {
		t.Run(name, func(t *testing.T) {
			run := reproRun(nil, "")
			row := &run.Boards["buy"][1]
			if tc.rowKind == "new_entry" {
				row = &run.Boards["buy"][0]
			}
			row.DerivedLevelPlan = tc.plan
			source := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}, rawPlans: true}
			nowFunc = func() time.Time { return time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC) }
			t.Cleanup(func() { nowFunc = time.Now })
			h, err := New(source)
			if err != nil {
				t.Fatal(err)
			}
			page := request(t, h, "GET", "/symbol?board=buy&market=upbit&row_kind="+tc.rowKind+"&run="+reproRunID+"&symbol=KRW-BTC", false, 200)
			requireText(t, page, "계획 없음 (연결 증거 없음)")
			rejectText(t, planSection(page), "#35764", "58,100,000")
		})
	}
}

// A plan stored before the row kind existed is a new-entry plan by contract.
func TestPlanWithoutRowKindLinksToTheNewEntryRowOnly(t *testing.T) {
	legacy := reproPlan()
	legacy.RowKind = nil
	if plan, reason := attachPlan(at.ScoringRow{Symbol: "KRW-BTC", RowKind: "new_entry", DerivedLevelPlan: legacy}, "buy", reproRunID); plan == nil {
		t.Fatalf("new-entry row refused its legacy plan: %q", reason)
	}
	if plan, reason := attachPlan(at.ScoringRow{Symbol: "KRW-BTC", RowKind: "add_on", DerivedLevelPlan: legacy}, "buy", reproRunID); plan != nil || reason != "no_link_evidence" {
		t.Fatalf("add-on row took a legacy plan: %v %q", plan, reason)
	}
	// Another run's plan is no plan for this run.
	other := reproPlan()
	other.ScoringRunID = prevRunID
	if plan, reason := attachPlan(at.ScoringRow{Symbol: "KRW-BTC", RowKind: "new_entry", DerivedLevelPlan: other}, "buy", reproRunID); plan != nil || reason != "no_plan_for_run" {
		t.Fatalf("another run's plan attached: %v %q", plan, reason)
	}
}

// Acceptance 2: each of the six stages comes from its own stored evidence, and
// the account scope and the strategy state are separate labels.
func TestPlanStagesFromEvidence(t *testing.T) {
	now := time.Date(2026, 12, 9, 5, 0, 0, 0, time.UTC)
	active := func() *at.DerivedLevelPlan {
		p := reproPlan()
		return p
	}
	watch := &at.DerivedLevelPlan{State: "watch", ReasonCode: new("long_horizon_hold"), LongHorizon: &at.PlanLongHorizon{Judgement: new("hold")}}
	blocked := &at.DerivedLevelPlan{State: "watch", ReasonCode: new("stale_bars")}
	read := planEvidence{OrdersRead: true, StrategyRead: true}
	for _, tc := range []struct {
		name   string
		plan   *at.DerivedLevelPlan
		ev     planEvidence
		stage  string
		reason string
	}{
		{"valid, nothing read", active(), planEvidence{}, stageValid, "주문 기록 미조회"},
		{"valid, source named", active(), planEvidence{OrdersReason: "전략 활동 조회 연결 없음"}, stageValid, "전략 활동 조회 연결 없음"},
		{"blocked by data", blocked, read, stageBlocked, "오래된 가격 봉"},
		{"blocked by expiry", func() *at.DerivedLevelPlan { p := active(); p.ValidUntil = new("2026-12-09T04:00:00Z"); return p }(), read, stageBlocked, "계획 만료"},
		{"unsent: orders read, none", active(), read, stageUnsent, "주문 의도·송신 기록 없음"},
		{"unsent: intent without child", active(), planEvidence{OrdersRead: true, Intent: true}, stageUnsent, "주문 의도 발급"},
		{"watching: hold plan", watch, read, stageWatching, ""},
		{"watching: runner live", active(), planEvidence{OrdersRead: true, StrategyRead: true, Approved: true, Running: true}, stageWatching, ""},
		{"submitted", active(), planEvidence{OrdersRead: true, Intent: true, Submitted: true}, stageSubmitted, ""},
		{"filled", active(), planEvidence{OrdersRead: true, Intent: true, Submitted: true, Filled: true}, stageFilled, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stage, reason, _ := planStage(tc.plan, now, tc.ev)
			if stage != tc.stage || !strings.Contains(reason, tc.reason) {
				t.Fatalf("planStage = %q, %q; want %q containing %q", stage, reason, tc.stage, tc.reason)
			}
		})
	}
	closed := map[string]bool{stageValid: true, stageBlocked: true, stageUnsent: true, stageWatching: true, stageSubmitted: true, stageFilled: true}
	for _, stage := range []string{stageValid, stageBlocked, stageUnsent, stageWatching, stageSubmitted, stageFilled} {
		if !closed[stage] {
			t.Fatalf("stage %q is not in the closed list", stage)
		}
	}
}

// "실전" never stands alone as an approval or running label. The account scope
// is 실계좌 대상 and the strategy state is a separate 미승인·미가동 until the
// registry says live and the runner says it runs.
func TestLiveScopeIsNotAnApprovalLabel(t *testing.T) {
	list := reproPage(t, reproRun(nil, "no_plan_for_run"), "new_entry")
	requireText(t, list, "실계좌 대상", "미승인·미가동")
	rejectText(t, list, "실전")

	mock := reproPlan()
	mock.MockOnly = true
	run := reproRun(nil, "no_plan_for_run")
	run.Boards["buy"][0].DerivedLevelPlan = mock
	requireText(t, reproPage(t, run, "new_entry"), "모의 전용", "미승인·미가동")

	for _, tc := range []struct {
		ev   planEvidence
		want string
	}{
		{planEvidence{}, "미승인·미가동"},
		{planEvidence{StrategyRead: true}, "미승인·미가동"},
		{planEvidence{StrategyRead: true, Approved: true}, "전략 승인됨 · 미가동"},
		{planEvidence{StrategyRead: true, Approved: true, Running: true}, "전략 승인됨 · 가동 중"},
	} {
		if got := tc.ev.operation(); got != tc.want {
			t.Errorf("operation(%+v) = %q, want %q", tc.ev, got, tc.want)
		}
	}
}

type fakeStrategies struct {
	list     []at.Strategy
	activity map[string]at.StrategyActivity
	failList bool
}

func (f fakeStrategies) List(context.Context) ([]at.Strategy, error) {
	if f.failList {
		return nil, errors.New("down")
	}
	return f.list, nil
}
func (f fakeStrategies) Activity(_ context.Context, id string) (at.StrategyActivity, error) {
	return f.activity[id], nil
}
func (fakeStrategies) Approve(context.Context, at.StrategyAction) (at.StrategyActionResult, error) {
	return at.StrategyActionResult{}, errors.New("unused")
}
func (fakeStrategies) Pause(context.Context, at.StrategyAction) (at.StrategyActionResult, error) {
	return at.StrategyActionResult{}, errors.New("unused")
}
func (fakeStrategies) ApprovalsEnabled() bool { return false }

func activityRow(planID, version, action, state string) at.StrategyActivityRow {
	row := at.StrategyActivityRow{}
	set := func(key, value string) {
		if value != "" {
			row[key] = []byte(`"` + value + `"`)
		}
	}
	set("level_plan_id", planID)
	set("plan_version", version)
	set("action", action)
	set("state", state)
	return row
}

// The detail reads the strategy source once and proves each later stage only
// from rows that name this plan's id and version.
func TestDetailStageFollowsStrategyActivity(t *testing.T) {
	sources := map[string]at.StrategyActivitySource{"execution_children": {Available: true}}
	live := at.Strategy{StrategyID: "live_one", Markets: []string{"upbit"}, Stage: "live", Version: 1}
	for name, tc := range map[string]struct {
		activity at.StrategyActivity
		want     []string
		reject   []string
		stage    string
	}{
		"nothing sent": {at.StrategyActivity{Status: "live_running", Sources: sources},
			[]string{"감시 중", "전략 승인됨 · 가동 중"}, []string{"체결", "미제출"}, "감시 중"},
		"intent only": {at.StrategyActivity{Status: "research", Sources: sources,
			ExecutionChildren: []at.StrategyActivityRow{activityRow("35764", "235", "", "")}},
			[]string{"미제출 (주문 의도 발급 · 송신 기록 없음)"}, []string{"· 제출 (", "· 제출</small>", "체결"}, ""},
		"submitted": {at.StrategyActivity{Status: "live_running", Sources: sources,
			ExecutionChildren: []at.StrategyActivityRow{activityRow("35764", "235", "buy", "accepted")}},
			[]string{"· 제출</small>"}, []string{"체결"}, "제출"},
		"another plan's child": {at.StrategyActivity{Status: "research", Sources: sources,
			ExecutionChildren: []at.StrategyActivityRow{activityRow("35764", "234", "buy", "accepted"), activityRow("99999", "235", "buy", "accepted")}},
			[]string{"미제출 (주문 의도·송신 기록 없음)"}, []string{"· 제출</small>", "체결"}, ""},
		"filled": {at.StrategyActivity{Status: "live_running", Sources: sources,
			ExecutionChildren: []at.StrategyActivityRow{activityRow("35764", "235", "buy", "accepted")},
			Fills:             []at.StrategyActivityRow{activityRow("35764", "235", "", "")}},
			[]string{"· 체결</small>"}, nil, "체결"},
		"source not provided": {at.StrategyActivity{Status: "research"},
			[]string{"계획 유효 (AT가 E1 주문 요청을 아직 제공하지 않습니다. · 제출 여부 확인 불가)"}, []string{"미제출", "체결"}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			page := reproPage(t, reproRun(nil, "no_plan_for_run"), "new_entry",
				WithStrategies(fakeStrategies{list: []at.Strategy{live}, activity: map[string]at.StrategyActivity{"live_one": tc.activity}}))
			requireText(t, planSection(page), tc.want...)
			rejectText(t, planSection(page), tc.reject...)
			stage := lines(page)["first-coin-stage-buy-new-entry"]
			parts := strings.SplitN(stage, " | ", 3)
			if len(parts) < 2 || !strings.HasPrefix(parts[1], tc.stage) {
				t.Errorf("selected row stage line = %q, want it to start with %q", stage, tc.stage)
			}
		})
	}
	t.Run("strategy list unreadable", func(t *testing.T) {
		page := reproPage(t, reproRun(nil, "no_plan_for_run"), "new_entry", WithStrategies(fakeStrategies{failList: true}))
		requireText(t, planSection(page), "계획 유효 (전략 목록 조회 실패 · 제출 여부 확인 불가)", "미승인·미가동")
	})
}

func TestSelectedCoinStageUsesOwnViewOnly(t *testing.T) {
	strategies := &countingStrategies{fakeStrategies: fakeStrategies{
		list: []at.Strategy{{StrategyID: "live_one", Markets: []string{"upbit"}, Stage: "live", Version: 1}},
		activity: map[string]at.StrategyActivity{"live_one": {
			Status: "live_running", Sources: map[string]at.StrategyActivitySource{"execution_children": {Available: true}},
			ExecutionChildren: []at.StrategyActivityRow{activityRow("35764", "235", "buy", "accepted"), activityRow("48000", "7", "buy", "accepted")},
		}},
	}}
	addOn := reproPlan()
	addOn.PlanID = new(int64(48000))
	addOn.PlanVersion = 7
	addOn.RowKind = new("add_on")
	run := reproRun(addOn, "")
	baseline := lines(reproPage(t, run, "new_entry"))
	selectedPage := reproPage(t, run, "new_entry", WithStrategies(strategies))
	selected := lines(selectedPage)
	if got, want := selected["first-coin-stage-buy-add-on"], baseline["first-coin-stage-buy-add-on"]; got != want {
		t.Errorf("unselected add-on stage = %q, want unchanged %q", got, want)
	}
	if strategies.listCalls.Load() != 1 || strategies.activityCalls.Load() != 1 {
		t.Errorf("selected row read strategies list/activity %d/%d times, want 1/1", strategies.listCalls.Load(), strategies.activityCalls.Load())
	}

	// With add-on selected, new-entry remains the cutoff-only row.
	addOnSelected := lines(reproPage(t, run, "add_on", WithStrategies(strategies)))
	if got, want := addOnSelected["first-coin-stage-buy-new-entry"], baseline["first-coin-stage-buy-new-entry"]; got != want {
		t.Errorf("unselected new-entry stage = %q, want unchanged %q", got, want)
	}
	if got := addOnSelected["first-coin-stage-buy-add-on"]; !strings.Contains(got, "제출") {
		t.Errorf("selected add-on stage = %q, want its submitted plan", got)
	}
}

func TestSelectedCoinStageUsesCurrentAndRetrospectivePlanTime(t *testing.T) {
	// The selected view expires after the run cutoff but before the present.
	expiring := reproPlan()
	expiring.ValidUntil = new("2026-12-09T04:50:00Z")
	run := reproRun(nil, "")
	run.Boards["buy"][0].DerivedLevelPlan = expiring
	page := reproPage(t, run, "new_entry")
	requireText(t, planSection(page), "데이터·정책 차단", "계획 만료")
	requireLine(t, lines(page), "first-coin-stage-buy-new-entry", "데이터·정책 차단")

	// Retrospective stages use the selected view at cutoff, with no live evidence.
	strategies := &countingStrategies{fakeStrategies: fakeStrategies{
		list: []at.Strategy{{StrategyID: "live_one", Markets: []string{"upbit"}, Stage: "live", Version: 1}},
		activity: map[string]at.StrategyActivity{"live_one": {
			Status: "live_running", Sources: map[string]at.StrategyActivitySource{"execution_children": {Available: true}},
			ExecutionChildren: []at.StrategyActivityRow{activityRow("35764", "235", "buy", "accepted")},
			Fills:             []at.StrategyActivityRow{activityRow("35764", "235", "", "")},
		}},
	}}
	page = reproPageMode(t, reproRun(nil, ""), "new_entry", "retro", WithStrategies(strategies))
	if strings.Contains(planSection(page), "체결") || strings.Contains(lines(page)["first-coin-stage-buy-new-entry"], "체결") {
		t.Fatal("retrospective plan or selected stage says 체결")
	}
}

// Acceptance 2: Upbit movers name the missing source; KR movers are unchanged.
func TestUpbitMoversNameTheMissingSource(t *testing.T) {
	h, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, h, "GET", "/movers?market=upbit", false, 200)
	requireText(t, page, "업비트 코인별 시세 스냅샷", "거래소 시각과 우리 수신 시각", "data-missing-source=\"movers\"")
	rejectText(t, page, "오늘 움직임은 국내부터 제공합니다")
	request(t, h, "GET", "/movers?market=upbit", true, 404)
}

// Acceptance 3: the coin detail shows every field of the evidence block, or
// says unknown with the reason.
func TestCoinDetailShowsEvidenceOrUnknownWithReason(t *testing.T) {
	page := reproPage(t, reproRun(nil, "no_plan_for_run"), "new_entry")
	got := lines(page)
	requireLine(t, got, "first-coin-quote", "missing", "거래소 시각 미확인", "우리 수신 시각 미확인", "업비트 최신 시세 조회 없음")
	requireLine(t, got, "first-coin-orderbook", "missing", "거래소 시각 미확인", "우리 수신 시각 미확인", "업비트 호가 조회 없음")
	requireLine(t, got, "first-coin-support", "value", "마지막 확정 봉 2026-12-09 13:35 KST", "지지 58,000,000", "저항 61,000,000", "ATR 900000",
		"봉 개수·시간대 미확인(계획이 봉 목록을 주지 않음)")
	requireLine(t, got, "first-coin-stage-buy-new-entry", "value", "금액 수량 0.001 · 금액 58,100 KRW",
		"발동 매도호가 ≤ 58,100,000", "무효화 55,000,000 · 54,000,000", "만료 2026-12-10 13:40 KST")
	requireLine(t, got, "first-coin-stage-buy-add-on", "missing", "계획 없음", "금액·발동 조건·무효화·만료 모두 미확인")
	requireLine(t, got, "first-coin-next", "value", "다음 점수 회차 미확인(AT가 회차 일정을 주지 않음)", "계획 만료 2026-12-10 13:40 KST까지 유효")

	// A plan that omits a field says so.
	bare := reproPlan()
	bare.Atr, bare.SupportPrice, bare.LastBarAt, bare.StopPrice, bare.InvalidationPrice, bare.ValidUntil = nil, nil, nil, nil, nil, nil
	run := reproRun(nil, "no_plan_for_run")
	run.Boards["buy"][0].DerivedLevelPlan = bare
	got = lines(reproPage(t, run, "new_entry"))
	requireLine(t, got, "first-coin-support", "value", "마지막 확정 봉 미확인(계획이 마지막 봉 시각을 주지 않음)", "지지 미확인(계획이 지지가를 주지 않음)", "ATR 미확인(계획이 ATR을 주지 않음)")
	requireLine(t, got, "first-coin-stage-buy-new-entry", "value", "무효화 미확인(계획이 손절·무효화가를 주지 않음)", "만료 미확인(계획이 만료 시각을 주지 않음)")
	requireLine(t, got, "first-coin-next", "value", "계획 갱신 시각 미확인(계획이 만료 시각을 주지 않음)")
}
