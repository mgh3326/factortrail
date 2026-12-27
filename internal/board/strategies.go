package board

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// StrategySource is the AT strategy approval API as the page uses it.
type StrategySource interface {
	List(context.Context) ([]autotrader.Strategy, error)
	Activity(context.Context, string) (autotrader.StrategyActivity, error)
	Approve(context.Context, autotrader.StrategyAction) (autotrader.StrategyActionResult, error)
	Pause(context.Context, autotrader.StrategyAction) (autotrader.StrategyActionResult, error)
	// ApprovalsEnabled is false when no approval token is configured; the
	// page then shows no Approve or Pause button and refuses both routes.
	ApprovalsEnabled() bool
}

// WithStrategies enables the /strategies page and its nav link.
func WithStrategies(source StrategySource) Option {
	return func(s *server) { s.strategies = source }
}

const (
	actionApprove = "approve"
	actionPause   = "pause"
)

// stageForAction is the only stage each action applies to.
var stageForAction = map[string]string{actionApprove: "live_candidate", actionPause: "live"}

var actionText = map[string]string{actionApprove: "승인", actionPause: "중지"}

// strategyGroups lists the page's stage groups in display order. A stage that
// no group names falls into the last group, so no strategy is hidden.
var strategyGroups = []struct {
	Title  string
	Stages []string
}{
	{"live", []string{"live"}},
	{"live_candidate", []string{"live_candidate"}},
	{"mock_running", []string{"mock_running"}},
	{"backtest", []string{"backtest", "backtest_passed"}},
	{"기타", nil},
}

type strategyView struct {
	autotrader.Strategy
	Market, Budget, ProfitFactor, Trades, Net string
	// Evidence is the evidence keys of the current version's stage event.
	Evidence             []string
	CanApprove, CanPause bool
	Activity             *strategyActivityView
}

type strategyActivityView struct {
	Status, NextReviewDate, Failure                string
	Sources                                        []strategyActivitySourceView
	Signals, Fills                                 []strategyActivityRowView
	WatchReasons                                   []strategyWatchReasonView
	SignalsNotice, FillsNotice, WatchReasonsNotice string
	// PlannedNotice and ChildrenNotice replace their table when AT did not
	// provide the source or could not read it, so a gap never looks empty.
	PlannedNotice, ChildrenNotice string
	// PlannedTruncated names the markets whose plans AT cut at its bound.
	PlannedTruncated  string
	PlannedOrders     []plannedOrderView
	ExecutionChildren []executionChildView
}

type strategyActivitySourceView struct {
	Name, State, Reason string
}

type strategyActivityRowView struct {
	Time, Symbol, Side, Quantity, Price, Venue, Source string
}

type strategyWatchReasonView struct {
	Market, Symbol, Reason, Detail string
}

// These lists mirror the sources that feed each collection in AT's activity
// response. Keep the coverage map in one place so missing source status cannot
// make an incomplete result look authoritative.
var strategyActivityListSources = map[string][]string{
	"signals": {"mock_strategy_orders", "kis_mock_signal_ledger", "kiwoom_mock_signal_ledger", "kis_live_p2_nxt_events", "kis_us_daymarket_pilot_events"},
	"fills":   {"mock_strategy_orders", "kis_mock_order_ledger", "kiwoom_mock_order_ledger", "kis_live_p2_nxt_events", "kis_us_daymarket_pilot_events"},
	"watch":   {"level_plan_watch_reasons"},
}

type strategyGroup struct {
	Title string
	Items []strategyView
}

func newStrategyView(st autotrader.Strategy, approvals bool) strategyView {
	const none = "값 없음"
	v := strategyView{Strategy: st, Market: strings.Join(st.Markets, ", "), Budget: none, ProfitFactor: none, Trades: none, Net: none}
	if v.Market == "" {
		v.Market = none
	}
	// AT's registry has no per-strategy budget: these are the shared limits.
	if st.Budget.MarketKRW != "" {
		v.Budget = "시장 " + st.Budget.MarketKRW + " KRW"
		if st.Budget.DefaultSymbolKRW != "" {
			v.Budget += " · 기본 종목 " + st.Budget.DefaultSymbolKRW + " KRW"
		}
	}
	if latest, ok := st.Latest(); ok {
		m := latest.Metrics()
		if m.ProfitFactor != nil {
			v.ProfitFactor = m.ProfitFactor.String()
		}
		if m.Trades != nil {
			v.Trades = strconv.FormatInt(*m.Trades, 10)
		}
		if m.NetAfterCost != nil {
			v.Net = m.NetAfterCost.String()
		}
		v.Evidence = latest.EvidenceRefs
	}
	v.CanApprove = approvals && st.Stage == stageForAction[actionApprove]
	v.CanPause = approvals && st.Stage == stageForAction[actionPause]
	return v
}

func groupStrategies(list []autotrader.Strategy, approvals bool, activity map[string]strategyActivityView) []strategyGroup {
	groups := make([]strategyGroup, len(strategyGroups))
	for i, g := range strategyGroups {
		groups[i].Title = g.Title
	}
	for _, st := range list {
		i := len(groups) - 1
		for gi, g := range strategyGroups {
			for _, stage := range g.Stages {
				if stage == st.Stage {
					i = gi
				}
			}
		}
		groups[i].Items = append(groups[i].Items, newStrategyView(st, approvals))
		item := &groups[i].Items[len(groups[i].Items)-1]
		if detail, ok := activity[st.StrategyID]; ok {
			item.Activity = &detail
		}
	}
	return groups
}

func (s server) strategiesPage(w http.ResponseWriter, r *http.Request) {
	if s.strategies == nil {
		http.NotFound(w, r)
		return
	}
	// The page shares one AT budget (hk 9126). A list past it renders the last
	// good list with a delay notice; with no list at all, the page says so.
	ctx, cancel := withATBudget(r.Context())
	defer cancel()
	read := budgetedRead(ctx, s.atReads, "strategies:list", func(c context.Context) ([]autotrader.Strategy, error) {
		return s.strategies.List(c)
	})
	if !read.Usable() {
		message := "전략 목록을 불러올 수 없습니다."
		if read.Delayed {
			message = "AT 응답 지연으로 전략 목록을 아직 불러오지 못했습니다. 잠시 후 다시 시도해 주세요."
		}
		s.strategyError(w, r, read.Err, message)
		return
	}
	list := read.Value
	notice := ""
	if read.Stale {
		notice = atDelayReason(read.At)
	}
	id := r.URL.Query().Get("activity")
	activities := make(map[string]strategyActivityView, 1)
	for _, st := range list {
		if st.StrategyID != id {
			continue
		}
		activity := budgetedRead(ctx, s.atReads, "strategies:activity:"+st.StrategyID, func(c context.Context) (autotrader.StrategyActivity, error) {
			return s.strategies.Activity(c, st.StrategyID)
		})
		if !activity.Usable() {
			activities[st.StrategyID] = strategyActivityFailureView(activity.Err)
			continue
		}
		activities[st.StrategyID] = newStrategyActivityView(activity.Value)
	}
	s.render(w, r, "strategies", struct {
		Groups    []strategyGroup
		Approvals bool
		Empty     bool
		Notice    string
	}{groupStrategies(list, s.strategies.ApprovalsEnabled(), activities), s.strategies.ApprovalsEnabled(), len(list) == 0, notice}, http.StatusOK)
}

func newStrategyActivityView(activity autotrader.StrategyActivity) strategyActivityView {
	view := strategyActivityView{Status: strategyStatusLabel(activity.Status), NextReviewDate: "값 없음"}
	if activity.NextReviewDate != nil {
		view.NextReviewDate = *activity.NextReviewDate
	}
	for name, source := range activity.Sources {
		item := strategyActivitySourceView{Name: name}
		if source.Available {
			item.State = "제공"
		} else {
			item.State = "조회 실패"
			if source.Reason == "not_persisted" {
				item.State = "미제공"
			}
			item.Reason = source.Reason
			if item.Reason == "" {
				item.Reason = "사유 없음"
			}
		}
		view.Sources = append(view.Sources, item)
	}
	sort.Slice(view.Sources, func(i, j int) bool { return view.Sources[i].Name < view.Sources[j].Name })
	for _, row := range activity.Signals {
		view.Signals = append(view.Signals, strategyActivityRow(row))
	}
	for _, row := range activity.Fills {
		view.Fills = append(view.Fills, strategyActivityRow(row))
	}
	view.PlannedNotice = sourceNotice(activity.Sources, "planned_orders", "AT가 예정 주문을 아직 제공하지 않습니다.")
	view.PlannedTruncated = strings.Join(activity.Sources["planned_orders"].TruncatedMarkets, ", ")
	for _, row := range activity.PlannedOrders {
		view.PlannedOrders = append(view.PlannedOrders, newPlannedOrderView(row))
	}
	view.ChildrenNotice = sourceNotice(activity.Sources, "execution_children", "AT가 E1 주문 요청을 아직 제공하지 않습니다.")
	for _, row := range activity.ExecutionChildren {
		view.ExecutionChildren = append(view.ExecutionChildren, newExecutionChildView(row))
	}
	for _, row := range activity.WhyNotBought["level_plan_watch_reasons"] {
		view.WatchReasons = append(view.WatchReasons, strategyWatchReasonView{
			Market: activityValue(row, "market"), Symbol: activityValue(row, "symbol"),
			Reason: activityValue(row, "reason_code"), Detail: activityValue(row, "reason_detail"),
		})
	}
	view.SignalsNotice = strategyActivityListNotice(activity.Sources, "signals", len(view.Signals) > 0)
	view.FillsNotice = strategyActivityListNotice(activity.Sources, "fills", len(view.Fills) > 0)
	view.WatchReasonsNotice = strategyActivityListNotice(activity.Sources, "watch", len(view.WatchReasons) > 0)
	return view
}

func strategyActivityListNotice(sources map[string]autotrader.StrategyActivitySource, list string, hasRows bool) string {
	var unavailable []string
	for _, name := range strategyActivityListSources[list] {
		source, ok := sources[name]
		if !ok || !source.Available {
			unavailable = append(unavailable, name)
		}
	}
	if len(unavailable) == 0 {
		return ""
	}
	if hasRows {
		return "조회 실패 원천: " + strings.Join(unavailable, ", ")
	}
	return "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · " + strings.Join(unavailable, ", ")
}

func strategyStatusLabel(status string) string {
	switch status {
	case "research":
		return "연구"
	case "mock_running":
		return "모의 실행 중"
	case "live_running":
		return "실전 실행 중"
	default:
		return "값 없음"
	}
}

func strategyActivityFailureView(err error) strategyActivityView {
	view := strategyActivityView{Status: "조회 불가"}
	var refusal *autotrader.StrategyRefusal
	if errors.As(err, &refusal) {
		switch refusal.Status {
		case http.StatusUnauthorized:
			view.Failure = "AT 조회 불가 (HTTP 401 인증 거부)"
		case http.StatusNotFound:
			view.Failure = "AT 조회 불가 (HTTP 404)"
		default:
			if refusal.Status != 0 {
				view.Failure = "AT 조회 실패 (HTTP " + strconv.Itoa(refusal.Status) + ")"
			} else {
				view.Failure = "AT 조회 실패: " + refusal.Code
			}
		}
	} else {
		view.Failure = "AT 조회 실패"
	}
	return view
}

func strategyActivityRow(row autotrader.StrategyActivityRow) strategyActivityRowView {
	fillPrice := activityValue(row, "fill_price")
	priceKeys := []string{"price", "avg_fill_price", "intended_price", "entry_price", "exit_price"}
	if activityValue(row, "source") == "mock_strategy_orders" {
		if activityValue(row, "side") == "sell" {
			priceKeys = []string{"exit_price", "entry_price"}
		} else {
			priceKeys = []string{"entry_price", "exit_price"}
		}
	}
	return strategyActivityRowView{
		Time:   activityValue(row, "created_at", "at", "activity_at", "opened_at", "closed_at"),
		Symbol: activityValue(row, "symbol"), Side: activityValue(row, "side"),
		Quantity: activityValue(row, "quantity", "filled_qty", "intended_quantity"),
		Price:    firstActivityValue(fillPrice, activityValue(row, priceKeys...)),
		Venue:    activityValue(row, "venue"), Source: activityValue(row, "source"),
	}
}

func firstActivityValue(values ...string) string {
	for _, value := range values {
		if value != "" && value != "값 없음" {
			return value
		}
	}
	return "값 없음"
}

func activityValue(row autotrader.StrategyActivityRow, keys ...string) string {
	if value := activityValueFrom(row, keys...); value != "" {
		return value
	}
	if payload, ok := row["payload"]; ok {
		var nested autotrader.StrategyActivityRow
		if json.Unmarshal(payload, &nested) == nil {
			if value := activityValueFrom(nested, keys...); value != "" {
				return value
			}
		}
	}
	return "값 없음"
}

func activityValueFrom(row autotrader.StrategyActivityRow, keys ...string) string {
	for _, key := range keys {
		raw, ok := row[key]
		if !ok || len(raw) == 0 || string(raw) == "null" {
			continue
		}
		var value string
		if err := json.Unmarshal(raw, &value); err == nil {
			return value
		}
		var number json.Number
		if err := json.Unmarshal(raw, &number); err == nil {
			return number.String()
		}
	}
	return ""
}

// strategyConfirm shows what the operator is about to decide. It reads the
// strategy fresh, so the SHA, market and budget on screen are AT's current
// values, and mints the request id of this click.
func (s server) strategyConfirm(w http.ResponseWriter, r *http.Request) {
	if s.strategies == nil || !s.strategies.ApprovalsEnabled() {
		http.NotFound(w, r)
		return
	}
	id := r.URL.Query().Get("strategy")
	action := r.URL.Query().Get("action")
	if stageForAction[action] == "" || !autotrader.ValidStrategyID(id) {
		http.NotFound(w, r)
		return
	}
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	list, err := s.strategies.List(r.Context())
	if err != nil {
		s.strategyError(w, r, err, "전략 목록을 불러올 수 없습니다.")
		return
	}
	for _, st := range list {
		if st.StrategyID != id {
			continue
		}
		if st.Stage != stageForAction[action] {
			s.render(w, r, "error", "이 전략은 현재 "+st.Stage+" 단계라 "+actionText[action]+"할 수 없습니다.", http.StatusConflict)
			return
		}
		requestID, err := autotrader.NewRequestID()
		if err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		s.render(w, r, "strategy-confirm", struct {
			Strategy  strategyView
			Action    string
			Text      string
			RequestID string
			Operator  string
		}{newStrategyView(st, true), action, actionText[action], requestID, identity.Email}, http.StatusOK)
		return
	}
	http.NotFound(w, r)
}

// strategyAct sends the decision to AT. The operator is the verified Access
// identity of this request; no form field can name one.
func (s server) strategyAct(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.strategies == nil || !s.strategies.ApprovalsEnabled() || !sameOrigin(r) {
			http.NotFound(w, r)
			return
		}
		identity, ok := auth.IdentityFrom(r.Context())
		if !ok {
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		call := autotrader.StrategyAction{
			StrategyID:    r.PostFormValue("strategy"),
			CodeSHA:       r.PostFormValue("code_sha"),
			Market:        r.PostFormValue("market"),
			RequestID:     r.PostFormValue("request_id"),
			OperatorEmail: identity.Email,
		}
		if !autotrader.ValidStrategyID(call.StrategyID) || !autotrader.ValidRequestID(call.RequestID) || !autotrader.ValidRegistryMarket(call.Market) {
			http.NotFound(w, r)
			return
		}
		do := s.strategies.Approve
		if action == actionPause {
			do = s.strategies.Pause
		}
		result, err := do(r.Context(), call)
		if err != nil {
			s.strategyError(w, r, err, actionText[action]+"하지 못했습니다.", &strategyActionRetry{
				ActionPath: "/strategies/" + action,
				ActionText: actionText[action],
				Strategy:   call.StrategyID,
				CodeSHA:    call.CodeSHA,
				Market:     call.Market,
				RequestID:  call.RequestID,
			})
			return
		}
		s.render(w, r, "strategy-result", struct {
			Text   string
			Result autotrader.StrategyActionResult
		}{actionText[action], result}, http.StatusOK)
	}
}

type strategyFailure struct {
	Message, Code, Reason                string
	ActionPath, ActionText               string
	Strategy, CodeSHA, Market, RequestID string
	UnknownOutcome                       bool
}

type strategyActionRetry struct {
	ActionPath, ActionText               string
	Strategy, CodeSHA, Market, RequestID string
}

// strategyError shows AT's refusal by its closed code, as AT sent it. A
// failure that is not a refusal shows no code.
func (s server) strategyError(w http.ResponseWriter, r *http.Request, err error, message string, retry ...*strategyActionRetry) {
	failure := strategyFailure{Message: message}
	status := http.StatusBadGateway
	var refusal *autotrader.StrategyRefusal
	switch {
	case errors.As(err, &refusal):
		failure.Code, failure.Reason = refusal.Code, autotrader.StrategyRefusalCodes[refusal.Code]
		switch refusal.Code {
		case "timeout":
			status = http.StatusGatewayTimeout
		case "approval_role_not_provisioned":
			status = http.StatusServiceUnavailable
		case "upstream_unavailable", "schema_mismatch", "approval_disabled":
		default:
			status = http.StatusConflict
		}
	}
	if len(retry) > 0 && retry[0] != nil {
		if status >= http.StatusInternalServerError {
			status = http.StatusConflict
		}
		failure.UnknownOutcome = !errors.As(err, &refusal) || refusal.Code == "timeout" || refusal.Code == "upstream_unavailable" || refusal.Code == "schema_mismatch"
		if failure.UnknownOutcome {
			failure.Message = "처리 결과를 확인할 수 없습니다"
			failure.ActionPath = retry[0].ActionPath
			failure.ActionText = retry[0].ActionText
			failure.Strategy = retry[0].Strategy
			failure.CodeSHA = retry[0].CodeSHA
			failure.Market = retry[0].Market
			failure.RequestID = retry[0].RequestID
		}
	}
	s.render(w, r, "strategy-failure", failure, status)
}
