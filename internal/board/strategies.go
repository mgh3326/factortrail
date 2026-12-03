package board

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// StrategySource is the AT strategy approval API as the page uses it.
type StrategySource interface {
	List(context.Context) ([]autotrader.Strategy, error)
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
	CanApprove, CanPause                      bool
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
	if st.BudgetKRW != nil {
		v.Budget = st.BudgetKRW.String() + " KRW"
	}
	if st.Metrics.ProfitFactor != nil {
		v.ProfitFactor = st.Metrics.ProfitFactor.String()
	}
	if st.Metrics.Trades != nil {
		v.Trades = strconv.FormatInt(*st.Metrics.Trades, 10)
	}
	if st.Metrics.NetAfterCost != nil {
		v.Net = st.Metrics.NetAfterCost.String()
	}
	v.CanApprove = approvals && st.Stage == stageForAction[actionApprove]
	v.CanPause = approvals && st.Stage == stageForAction[actionPause]
	return v
}

func groupStrategies(list []autotrader.Strategy, approvals bool) []strategyGroup {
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
	}
	return groups
}

func (s server) strategiesPage(w http.ResponseWriter, r *http.Request) {
	if s.strategies == nil {
		http.NotFound(w, r)
		return
	}
	list, err := s.strategies.List(r.Context())
	if err != nil {
		s.strategyError(w, r, err, "전략 목록을 불러올 수 없습니다.")
		return
	}
	s.render(w, r, "strategies", struct {
		Groups    []strategyGroup
		Approvals bool
		Empty     bool
	}{groupStrategies(list, s.strategies.ApprovalsEnabled()), s.strategies.ApprovalsEnabled(), len(list) == 0}, http.StatusOK)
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
		version, verr := strconv.ParseInt(r.PostFormValue("version"), 10, 64)
		call := autotrader.StrategyAction{
			StrategyID:    r.PostFormValue("strategy"),
			CodeSHA:       r.PostFormValue("code_sha"),
			Version:       version,
			RequestID:     r.PostFormValue("request_id"),
			OperatorEmail: identity.Email,
		}
		if verr != nil || version < 0 || !autotrader.ValidStrategyID(call.StrategyID) || !autotrader.ValidRequestID(call.RequestID) {
			http.NotFound(w, r)
			return
		}
		do := s.strategies.Approve
		if action == actionPause {
			do = s.strategies.Pause
		}
		result, err := do(r.Context(), call)
		if err != nil {
			s.strategyError(w, r, err, actionText[action]+"하지 못했습니다.")
			return
		}
		s.render(w, r, "strategy-result", struct {
			Text   string
			Result autotrader.StrategyActionResult
		}{actionText[action], result}, http.StatusOK)
	}
}

type strategyFailure struct {
	Message, Code, Reason string
}

// strategyError shows AT's refusal by its closed code, as AT sent it. A
// failure that is not a refusal shows no code.
func (s server) strategyError(w http.ResponseWriter, r *http.Request, err error, message string) {
	failure := strategyFailure{Message: message}
	status := http.StatusBadGateway
	var refusal *autotrader.StrategyRefusal
	switch {
	case errors.As(err, &refusal):
		failure.Code, failure.Reason = refusal.Code, autotrader.StrategyRefusalCodes[refusal.Code]
		switch refusal.Code {
		case "timeout":
			status = http.StatusGatewayTimeout
		case "upstream_unavailable", "schema_mismatch", "registry_token_invalid", "approval_token_invalid", "approval_disabled":
		default:
			status = http.StatusConflict
		}
	}
	s.render(w, r, "strategy-failure", failure, status)
}
