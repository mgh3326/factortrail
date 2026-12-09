package board

import (
	"fmt"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// planView is one row's derived level plan as the board renders it. The list
// and the symbol detail build it from the same row and the same run, so both
// pages show the same plan for the same row (hk 8542).
type planView struct {
	Present bool
	// Absent is the Korean line for a row with no plan of its own.
	Absent string
	// Identity names the stored plan row, for example "계획 #90001 v2".
	Identity string
	// Status is one of the closed plan stages (planStages); StageReason says
	// why the plan stands at that stage and not a later one.
	Status      string
	StageReason string
	// WatchReason is the closed reason a watch row waits for.
	WatchReason string
	Kind        string
	// Scope is the account the plan targets. It says nothing about whether
	// a strategy is approved or running: that is Operation (hk 8589).
	Scope      string
	Operation  string
	Where      string
	Basis      string
	Expiry     string
	Trigger    string
	TakeProfit string
	StopLeg    string
	OrderPrice string
	Quantity   string
	Target     string
	// StopInvalidation keeps the plan's own stop and invalidation prices.
	StopInvalidation string
	HoldReason       string
	Thesis           string
	NextReview       string
}

// attachPlan returns the row's own derived plan when the response proves that
// it belongs to this row: the plan names this symbol and this run, and its row
// kind is the row's own (hk 8589). A plan is never looked up by symbol alone.
// A sell row takes only a reduce plan, never the buy plan of the same symbol
// (hk 8541). When a field needed for the proof is missing the plan is not
// shown and the reason is no_link_evidence.
func attachPlan(row autotrader.ScoringRow, board, runID string) (*autotrader.DerivedLevelPlan, string) {
	plan := row.DerivedLevelPlan
	if plan == nil {
		return nil, row.DerivedLevelPlanReason
	}
	if plan.Symbol == "" || plan.ScoringRunID == "" || runID == "" {
		return nil, "no_link_evidence"
	}
	if plan.Symbol != row.Symbol || !strings.EqualFold(plan.ScoringRunID, runID) {
		return nil, "no_plan_for_run"
	}
	switch board {
	case "buy":
		if plan.Side != nil && *plan.Side != "buy" {
			return nil, "row_kind_mismatch"
		}
		want := effectiveRowKind(row.RowKind)
		kind := planRowKindValue(plan)
		switch {
		case kind == want:
		case kind != "":
			return nil, "row_kind_mismatch"
		case want != "new_entry":
			// A plan stored before the row kind was recorded means new_entry
			// (candidate-scoring v1); it proves nothing for an add_on row.
			return nil, "no_link_evidence"
		}
	case "sell":
		if plan.Side == nil || *plan.Side != "reduce" {
			return nil, "no_reduce_plan"
		}
	default:
		return nil, "not_applicable_board"
	}
	return plan, ""
}

// planRowKindValue is the buy row kind the plan was built from. A plan stored
// before hk 8541 carries only the older inputs key; empty means not recorded.
func planRowKindValue(plan *autotrader.DerivedLevelPlan) string {
	if plan == nil {
		return ""
	}
	if plan.RowKind != nil {
		return *plan.RowKind
	}
	return plan.Inputs.ScoringRowKind
}

func newPlanView(row autotrader.ScoringRow, market, board, session, venue, runID string, now time.Time, evidence planEvidence) planView {
	plan, reason := attachPlan(row, board, runID)
	if plan == nil {
		return planView{Absent: planAbsentText(board, reason)}
	}
	view := planView{Present: true, Identity: "계획", Scope: "실계좌 대상", Operation: evidence.operation()}
	if plan.PlanID != nil {
		view.Identity = fmt.Sprintf("계획 #%d", *plan.PlanID)
	}
	if plan.PlanVersion != 0 {
		view.Identity += fmt.Sprintf(" v%d", plan.PlanVersion)
	}
	if plan.MockOnly {
		view.Scope = "모의 전용"
	}
	view.Status, view.StageReason, view.WatchReason = planStage(plan, now, evidence)
	view.Kind = planKindLabel(plan, row, board)
	view.Where = planWhere(market, session, venue, plan.Market)
	view.Basis = planBasisTime(plan.DataCutoff)
	view.Expiry = planExpiryTime(plan.ValidUntil)
	view.Trigger, view.TakeProfit, view.StopLeg = planTriggerText(plan, market)
	view.OrderPrice = planOrderPriceText(plan, market, board)
	view.Quantity = planQuantityText(plan, market, board)
	if board == "buy" {
		view.Target = planPriceText(plan.QuoteCurrency, market, plan.SellTargetPrice)
		view.StopInvalidation = joinText(planPriceText(plan.QuoteCurrency, market, plan.StopPrice), planPriceText(plan.QuoteCurrency, market, plan.InvalidationPrice))
	}
	if isHoldPlan(plan) {
		view.HoldReason, view.Thesis, view.NextReview = planHoldText(plan)
	}
	return view
}

func planAbsentText(board, reason string) string {
	if board == "sell" {
		switch reason {
		case "", "no_reduce_plan", "row_kind_mismatch":
			return "감축 계획 없음"
		}
	}
	switch reason {
	case "no_link_evidence":
		return "계획 없음 (연결 증거 없음)"
	case "no_plan_for_run", "row_kind_mismatch":
		return "계획 없음"
	case "":
		return "계획 없음(사유 미확인)"
	}
	return "계획 없음(" + derivedPlanReason(reason) + ")"
}

// The closed plan stages in order. A plan stands at the latest stage the
// stored evidence proves; what cannot be proven shows the closest earlier
// stage with its reason (hk 8589).
const (
	stageValid     = "계획 유효"
	stageBlocked   = "데이터·정책 차단"
	stageUnsent    = "미제출"
	stageWatching  = "감시 중"
	stageSubmitted = "제출"
	stageFilled    = "체결"
)

// planEvidence is what the board read about the plan beyond the plan itself:
// the E1 intents and fills of the strategy rows that name the plan, and the
// registry and runner state of the strategy. The zero value is "nothing read".
type planEvidence struct {
	// OrdersRead is true when the strategy activity source with the E1
	// intents was read; OrdersReason says why it was not.
	OrdersRead   bool
	OrdersReason string
	// Intent, Submitted and Filled are about this plan's id and version only.
	Intent, Submitted, Filled bool
	// Approved is the registry stage live; Running is the runner's live_running.
	StrategyRead, Approved, Running bool
	StrategyReason                  string
}

func (e planEvidence) operation() string {
	switch {
	case !e.StrategyRead:
		return "미승인·미가동"
	case e.Approved && e.Running:
		return "전략 승인됨 · 가동 중"
	case e.Approved:
		return "전략 승인됨 · 미가동"
	case e.Running:
		return "미승인 · 가동 중"
	}
	return "미승인·미가동"
}

// planStage returns the plan's stage, why it is not a later stage, and the
// watch reason a watch plan waits for.
func planStage(plan *autotrader.DerivedLevelPlan, now time.Time, ev planEvidence) (stage, reason, watch string) {
	if plan.State == "watch" {
		code := ""
		if plan.ReasonCode != nil {
			code = *plan.ReasonCode
			watch = derivedWatchReason(code)
		}
		if watch == "" && isHoldPlan(plan) {
			watch = "장기 보유 판단"
		}
		switch {
		case ev.Filled:
			return stageFilled, "", watch
		case ev.Submitted:
			return stageSubmitted, "", watch
		case isHoldPlan(plan) || code == "long_horizon_hold":
			// A long-horizon hold judgement is the only watch plan that waits
			// by design; every other watch reason is a refusal (hk 7906).
			return stageWatching, "", watch
		case code == "":
			return stageBlocked, "차단 사유 미기록", ""
		}
		return stageBlocked, watch, ""
	}
	expired := false
	if expiry, ok := parsePlanTime(plan.ValidUntil); ok && !expiry.After(now) {
		expired = true
	}
	switch {
	case ev.Filled:
		return stageFilled, "", ""
	case ev.Submitted:
		return stageSubmitted, "", ""
	case expired:
		return stageBlocked, "계획 만료", ""
	case !ev.OrdersRead:
		return stageValid, fallback(ev.OrdersReason, "주문 기록 미조회") + " · 제출 여부 확인 불가", ""
	case ev.StrategyRead && ev.Approved && ev.Running && !ev.Intent:
		return stageWatching, "", ""
	case ev.Intent:
		return stageUnsent, "주문 의도 발급 · 송신 기록 없음", ""
	}
	return stageUnsent, "주문 의도·송신 기록 없음", ""
}

func isHoldPlan(plan *autotrader.DerivedLevelPlan) bool {
	if plan == nil {
		return false
	}
	if plan.LongHorizon != nil && plan.LongHorizon.Judgement != nil && *plan.LongHorizon.Judgement == "hold" {
		return true
	}
	return plan.Held != nil && plan.Held.Decision == "hold"
}

func planKindLabel(plan *autotrader.DerivedLevelPlan, row autotrader.ScoringRow, board string) string {
	switch board {
	case "sell":
		if isHoldPlan(plan) {
			return "계속 보유"
		}
		if plan.Held != nil && plan.Held.Decision == "watch" {
			return "감축 관찰"
		}
		return "보유분 감축"
	case "buy":
		kind := planRowKindValue(plan)
		if kind == "" {
			kind = row.RowKind
		}
		return rowKindLabel(kind)
	default:
		return label(board)
	}
}

func planWhere(market, session, venue, planMarket string) string {
	if planMarket != "" {
		market = planMarket
	}
	parts := []string{label(market)}
	if venue != "" {
		parts = append(parts, venue)
	}
	if session != "" {
		parts = append(parts, sessionHeading(session))
	}
	return strings.Join(parts, " · ")
}

func planBasisTime(value string) string {
	if value == "" {
		return ""
	}
	if at, ok := parsePlanTime(&value); ok {
		return "기준 " + date(at)
	}
	return "기준 " + value
}

func planExpiryTime(value *string) string {
	if value == nil || *value == "" {
		return ""
	}
	return "만료 " + planValidDate(value)
}

func parsePlanTime(value *string) (time.Time, bool) {
	if value == nil || *value == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, *value)
	if err != nil {
		return time.Time{}, false
	}
	return at, true
}

func planPriceText(currency, market string, value *string) string {
	if value == nil || *value == "" {
		return ""
	}
	return displayPlanPriceForMarket(market, currency, value)
}

// planTriggerText separates what starts the order from how it is priced.
// A buy plan states its ask condition; a reduce plan states its take-profit
// and stop legs from the same trigger.
func planTriggerText(plan *autotrader.DerivedLevelPlan, market string) (trigger, takeProfit, stopLeg string) {
	if plan.Trigger == nil {
		return "", "", ""
	}
	params := plan.Trigger.Params
	price := func(key string) string {
		if params[key] == "" {
			return ""
		}
		value := params[key]
		return planPriceText(plan.QuoteCurrency, market, &value)
	}
	context := planQuoteContext(params)
	switch plan.Trigger.Kind {
	case "ask_at_or_below":
		return joinText(labelled("매도호가 ≤ ", price("price")), context), "", ""
	case "price_at_or_below":
		return labelled("가격 ≤ ", price("price")), "", ""
	case "price_at_or_above":
		return labelled("가격 ≥ ", price("price")), "", ""
	case "bid_target_or_stop":
		target := labelled("매수호가 ≥ ", price("target_price"))
		if depth := params["min_bid_depth"]; depth != "" {
			target = joinText(target, "호가 잔량 ≥ "+displayPlanQuantity(market, &depth))
		}
		return "", joinText(target, context), labelled("매수호가 ≤ ", price("stop_price"))
	default:
		return "발동 조건 미확인(" + plan.Trigger.Kind + ")", "", ""
	}
}

func planQuoteContext(params map[string]string) string {
	var parts []string
	if params["venue"] != "" {
		parts = append(parts, params["venue"])
	}
	if params["session"] != "" {
		parts = append(parts, sessionHeading(params["session"]))
	}
	if age := params["max_quote_age_seconds"]; age != "" {
		parts = append(parts, "견적 "+age+"초 이내")
	}
	return strings.Join(parts, " · ")
}

func planOrderPriceText(plan *autotrader.DerivedLevelPlan, market, board string) string {
	if order := plan.OrderPrice; order != nil {
		lower := planPriceText(plan.QuoteCurrency, market, &order.LowerBound)
		upper := planPriceText(plan.QuoteCurrency, market, &order.UpperBound)
		switch order.Method {
		case "limit_at_plan":
			return joinText(labelled("지정가 ", lower), labelled("상한 ", upper))
		case "limit_at_bid":
			return joinText("최우선 매수호가", labelled("하한 ", lower), labelled("상한 ", upper))
		case "limit_zone":
			return lower + " – " + upper
		default:
			return "미확인(" + order.Method + ")"
		}
	}
	// A buy plan stored before the v2 order price keeps its limit fields.
	if board == "buy" && (plan.BuyLimitPrice != nil || plan.BuyMaxPrice != nil) {
		return joinText(labelled("지정가 ", planPriceText(plan.QuoteCurrency, market, plan.BuyLimitPrice)), labelled("상한 ", planPriceText(plan.QuoteCurrency, market, plan.BuyMaxPrice)))
	}
	return ""
}

func labelled(prefix, value string) string {
	if value == "" {
		return ""
	}
	return prefix + value
}

func planQuantityText(plan *autotrader.DerivedLevelPlan, market, board string) string {
	if board == "sell" {
		var parts []string
		if plan.Held != nil {
			if planned := plan.Held.Quantity.Planned; planned != nil {
				parts = append(parts, "감축 수량 "+displayPlanQuantity(market, planned))
			}
			if held := plan.Held.Quantity.Held; held != nil {
				parts = append(parts, "보유 "+displayPlanQuantity(market, held))
			}
		}
		return strings.Join(parts, " · ")
	}
	var parts []string
	if plan.Quantity != nil {
		parts = append(parts, "수량 "+displayPlanQuantity(market, plan.Quantity))
	}
	if plan.Notional != nil {
		amount := displayPlanAmountForMarket(market, plan.QuoteCurrency, plan.Notional)
		if plan.QuoteCurrency != "" {
			amount += " " + plan.QuoteCurrency
		}
		parts = append(parts, "금액 "+amount)
	}
	return strings.Join(parts, " · ")
}

var holdReasons = map[string]string{
	"thesis_intact":   "논지 유지",
	"thesis_weakened": "논지 약화",
	"thesis_broken":   "논지 훼손",
}

var thesisStates = map[string]string{
	"intact":     "유지",
	"weakened":   "약화",
	"broken":     "훼손",
	"unreviewed": "미검토",
}

func planHoldText(plan *autotrader.DerivedLevelPlan) (reason, thesis, nextReview string) {
	if plan.Held != nil && plan.Held.Reason != nil {
		reason = holdReasons[*plan.Held.Reason]
		if reason == "" {
			reason = *plan.Held.Reason
		}
	}
	state := ""
	if plan.LongHorizon != nil {
		state = plan.LongHorizon.ThesisState
		nextReview = plan.LongHorizon.NextReviewDate
	}
	if plan.Held != nil && plan.Held.Thesis != nil {
		if state == "" {
			state = plan.Held.Thesis.State
		}
		if nextReview == "" {
			nextReview = plan.Held.Thesis.NextReviewDate
		}
	}
	if text := thesisStates[state]; text != "" {
		thesis = text
	} else {
		thesis = state
	}
	return reason, thesis, nextReview
}

func joinText(parts ...string) string {
	var kept []string
	for _, part := range parts {
		if part != "" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, " · ")
}
