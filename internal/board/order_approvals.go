package board

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// OrderBoardSource is the AT order approval, order request and level plan API
// as the pages use it.
type OrderBoardSource interface {
	Pending(context.Context, string) (autotrader.PendingApprovals, error)
	Proposal(context.Context, string, string) (autotrader.ApprovalDetail, error)
	Decide(context.Context, autotrader.ApprovalDecision) (autotrader.ApprovalOutcome, error)
	Preview(context.Context, string, int64, string) (autotrader.OrderPreview, error)
	CreateRequest(context.Context, autotrader.OrderRequest) (autotrader.OrderRequestResult, error)
	LevelPlans(context.Context, string, string) (autotrader.PlanBatch, error)
	// LevelPlansEnabled is false when no level plan token is configured; the
	// candidate detail then offers no order request.
	LevelPlansEnabled() bool
}

// WithOrderBoard enables the approval inbox, the order request pages and the
// order request section of the candidate detail.
func WithOrderBoard(source OrderBoardSource) Option {
	return func(s *server) { s.orders = source }
}

var approvalActionText = map[string]string{
	autotrader.ApprovalApprove:        "승인",
	autotrader.ApprovalDeny:           "거부",
	autotrader.ApprovalLossCutConfirm: "손실 매도 2차 확인",
}

// approvalBlockReasons are why AT says a proposal cannot be decided now
// (app/services/trader_page/approval_inbox.py).
var approvalBlockReasons = map[string]string{
	"terminal":         "이미 끝난 제안입니다.",
	"auto_approved":    "자동 승인된 제안입니다.",
	"not_published":    "승인 요청이 게시되지 않았습니다.",
	"not_human_card":   "사람이 승인하는 요청이 아닙니다.",
	"nonce_used":       "이미 사용한 승인 요청입니다.",
	"expired":          "유효기간이 지났습니다.",
	"no_pending_rungs": "대기 중인 단계가 없습니다.",
}

// rungResultText are AT's per-rung results of an approval (RungOutcomeResult).
var rungResultText = map[string]string{
	"submitted_acked":      "체결 대기(접수)",
	"submitted_resting":    "주문 유지(대기)",
	"needs_reconfirm":      "재확인 필요",
	"guard_blocked":        "가드에 의해 차단됨",
	"unverified":           "확인 불가(수동 확인 필요)",
	"error":                "오류",
	"cancelled":            "취소 확인",
	"approval_required":    "추가 승인 필요",
	"expired":              "제안 만료",
	"invalid_valid_until":  "유효기간 오류",
	"defer_session_closed": "주문 가능 세션 아님",
	"calendar_unknown":     "시장 세션 확인 불가",
	"no_executable_window": "다음 가능 세션 전 만료",
}

var rungStateText = map[string]string{
	"pending_approval": "승인 대기", "revalidating": "재검증 중", "needs_reconfirm": "재확인 필요",
	"approved": "승인됨", "submitting": "송신 중", "acked": "접수", "resting": "미체결 대기",
	"partially_filled": "일부 체결", "filled": "체결", "unverified": "확인 불가", "rejected": "거부",
	"cancelled": "취소", "expired": "만료", "voided": "무효", "voided_local_stale": "무효", "superseded": "대체됨",
}

// named returns the Korean text of an AT code with the code beside it. A code
// without a text keeps the code, labelled unknown.
func named(texts map[string]string, code string) string {
	if text, ok := texts[code]; ok {
		return text
	}
	return "알 수 없는 값 (" + unknown(code) + ")"
}

func sideText(side string) string {
	switch side {
	case "buy":
		return "매수"
	case "sell":
		return "매도"
	case "reduce":
		return "축소(매도)"
	default:
		return unknown(side)
	}
}

type approvalRungView struct {
	Index                                            int
	Side, Quantity, Price, Notional, State, Distance string
	BrokerOrderID, FilledQty, VoidReason             string
}

type approvalView struct {
	ID, Symbol, Market, Account, Side, OrderType, Lifecycle string
	Quantity, Notional, ValidUntil, Remaining, Channel      string
	Distance, DistanceAsOf, ExitIntent, Tier, Block         string
	Caveats                                                 []string
	Rungs                                                   []approvalRungView
	LossCut, CanDecide                                      bool
	Nonce, ApprovalHash                                     string
}

func newApprovalView(item autotrader.ApprovalItem) approvalView {
	optional := func(value *string) string {
		if value == nil || *value == "" {
			return "미제공"
		}
		return *value
	}
	percent := func(value *string) string {
		if value == nil || *value == "" {
			return ""
		}
		return *value + " %"
	}
	when := func(value *string) string {
		if value == nil {
			return "미제공"
		}
		return activityTime(*value)
	}
	v := approvalView{
		ID: item.ProposalID, Symbol: item.Symbol, Market: item.Market, Account: item.AccountMode,
		Side: sideText(item.Side), OrderType: item.OrderType, Lifecycle: item.LifecycleState,
		Quantity: exactNumber(deref(item.TotalQuantity)), Notional: exactNumber(deref(item.TotalNotional)),
		ValidUntil: when(item.ValidUntil), Remaining: "미제공", Channel: optional(item.ApprovalChannel),
		Distance: percent(item.DistancePct), DistanceAsOf: when(item.DistancePriceAsof),
		Caveats: item.Caveats, Tier: optional(item.Tier),
		LossCut: item.RequiresTwoStep,
	}
	if item.BrokerAccountID != nil && *item.BrokerAccountID != "" {
		v.Account += " · " + *item.BrokerAccountID
	}
	if item.ExitIntent != nil && *item.ExitIntent != "" {
		v.ExitIntent = *item.ExitIntent
		if v.ExitIntent == "loss_cut" {
			v.ExitIntent = "손실 매도 (loss_cut)"
		}
	}
	if item.ExpiresInSeconds != nil {
		v.Remaining = remainingText(*item.ExpiresInSeconds)
	}
	if item.BlockReason != nil && *item.BlockReason != "" {
		v.Block = named(approvalBlockReasons, *item.BlockReason)
	}
	nonce, hash, bound := item.Binding()
	v.Nonce, v.ApprovalHash = nonce, hash
	v.CanDecide = item.Actionable && bound
	for _, rung := range item.Rungs {
		v.Rungs = append(v.Rungs, approvalRungView{
			Index: rung.RungIndex, Side: sideText(rung.Side), Quantity: exactNumber(rung.Quantity),
			Price: exactNumber(deref(rung.LimitPrice)), Notional: exactNumber(deref(rung.Notional)),
			State: named(rungStateText, rung.State), Distance: percent(rung.DistancePct),
			BrokerOrderID: deref(rung.BrokerOrderID), FilledQty: deref(rung.FilledQty), VoidReason: deref(rung.VoidReason),
		})
	}
	return v
}

var plainDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

// exactNumber shows a price, quantity or amount of an order without rounding
// it, since Upbit KRW prices go below one won: what is approved or requested
// must read as AT sent it. Only the padding zeros go and thousands are grouped.
func exactNumber(value string) string {
	switch {
	case value == "":
		return "미제공"
	case !plainDecimal.MatchString(value):
		return value
	default:
		return grouped(trimDecimal(value))
	}
}

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func remainingText(seconds int64) string {
	switch {
	case seconds <= 0:
		return "만료"
	case seconds < 60:
		return strconv.FormatInt(seconds, 10) + "초"
	case seconds < 3600:
		return strconv.FormatInt(seconds/60, 10) + "분"
	default:
		return strconv.FormatInt(seconds/3600, 10) + "시간 " + strconv.FormatInt(seconds%3600/60, 10) + "분"
	}
}

// orderOperator returns the verified Access email of the request, or answers
// the refusal itself. No form field, query or header can name an operator.
func (s server) orderOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	if s.orders == nil {
		http.NotFound(w, r)
		return "", false
	}
	// These pages post plain forms. Under the board's no-referrer policy a
	// browser sends such a post with "Origin: null", which sameOrigin refuses.
	// same-origin keeps the real Origin and still sends no referrer elsewhere.
	w.Header().Set("Referrer-Policy", "same-origin")
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return "", false
	}
	return identity.Email, true
}

// orderPoster is orderOperator for a POST, which also needs a same-origin
// Origin header.
func (s server) orderPoster(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return "", false
	}
	return s.orderOperator(w, r)
}

func (s server) approvalInbox(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderOperator(w, r)
	if !ok {
		return
	}
	page, err := s.orders.Pending(r.Context(), operator)
	if err != nil {
		s.orderError(w, r, err, orderFailure{Message: "승인함을 불러올 수 없습니다."})
		return
	}
	items := make([]approvalView, 0, len(page.Items))
	for _, item := range page.Items {
		items = append(items, newApprovalView(item))
	}
	s.render(w, r, "approval-inbox", struct {
		AsOf  string
		Items []approvalView
	}{activityTime(page.AsOf), items}, http.StatusOK)
}

func (s server) approvalDetail(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderOperator(w, r)
	if !ok {
		return
	}
	id := r.URL.Query().Get("id")
	if !autotrader.ValidProposalID(id) {
		http.NotFound(w, r)
		return
	}
	detail, err := s.orders.Proposal(r.Context(), operator, id)
	if err != nil {
		s.orderError(w, r, err, orderFailure{Message: "제안을 불러올 수 없습니다."})
		return
	}
	s.render(w, r, "approval-detail", struct {
		AsOf string
		Item approvalView
	}{activityTime(detail.AsOf), newApprovalView(detail.Item)}, http.StatusOK)
}

type approvalConfirmPage struct {
	Item                                      approvalView
	Action, Text, Operator, ConfirmationToken string
}

// approvalConfirm is the first click of an approve or deny. It reads the
// proposal fresh and carries the binding on screen into the POST.
func (s server) approvalConfirm(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderOperator(w, r)
	if !ok {
		return
	}
	id, action := r.URL.Query().Get("id"), r.URL.Query().Get("action")
	if !autotrader.ValidProposalID(id) || (action != autotrader.ApprovalApprove && action != autotrader.ApprovalDeny) {
		http.NotFound(w, r)
		return
	}
	detail, err := s.orders.Proposal(r.Context(), operator, id)
	if err != nil {
		s.orderError(w, r, err, orderFailure{Message: "확인 화면을 만들지 못했습니다.", ProposalID: id})
		return
	}
	item := newApprovalView(detail.Item)
	if !item.CanDecide {
		reason := item.Block
		if reason == "" {
			reason = "게시된 승인 요청이 없습니다."
		}
		s.orderFailurePage(w, r, orderFailure{Message: "지금은 " + approvalActionText[action] + "할 수 없습니다.", Note: reason, ProposalID: id}, http.StatusConflict)
		return
	}
	s.render(w, r, "approval-confirm", approvalConfirmPage{Item: item, Action: action, Text: approvalActionText[action], Operator: operator}, http.StatusOK)
}

type rungResultView struct {
	Index  int
	Result string
}

func rungResults(results []autotrader.ApprovalRungResult) []rungResultView {
	views := make([]rungResultView, 0, len(results))
	for _, result := range results {
		views = append(views, rungResultView{result.RungIndex, named(rungResultText, result.Result)})
	}
	return views
}

type approvalResultPage struct {
	ID, Headline, Note string
	Rungs              []rungResultView
}

// notAcceptedResults are the rung results with which AT records that no order of
// the rung was accepted (revalidation.py at df84a9f). Any other result that is
// not an acceptance, "unverified" or one the board does not know, proves
// neither: the order may be live at the broker.
var notAcceptedResults = map[string]bool{
	"needs_reconfirm": true, "guard_blocked": true, "error": true, "cancelled": true,
	"approval_required": true, "expired": true, "invalid_valid_until": true,
	"defer_session_closed": true, "calendar_unknown": true, "no_executable_window": true,
}

// rungTally counts the rungs the broker accepted and those whose outcome is
// unknown.
func rungTally(results []autotrader.ApprovalRungResult) (accepted, unknownRungs int) {
	for _, result := range results {
		switch {
		case result.Result == "submitted_acked" || result.Result == "submitted_resting":
			accepted++
		case !notAcceptedResults[result.Result]:
			unknownRungs++
		}
	}
	return accepted, unknownRungs
}

func rungCounts(accepted, unknownRungs int) string {
	return "접수된 단계 " + strconv.Itoa(accepted) + "개, 접수 여부를 알 수 없는 단계 " + strconv.Itoa(unknownRungs) + "개."
}

// checkBrokerNote is what the operator must do while an order may be live.
const checkBrokerNote = "주문이 브로커에 살아 있거나 체결되었을 수 있습니다. 브로커 주문 내역을 확인하기 전에는 다시 승인하거나 새 승인 요청을 만들지 마세요."

// approvalHeadline says what a handled decision did. An approval AT handled
// may still have sent nothing, so the rung results decide the wording, and a
// rung of unknown outcome outranks every other wording.
func approvalHeadline(outcome autotrader.ApprovalOutcome) (headline, note string) {
	if outcome.Reason == autotrader.ApprovalDenied {
		return "거부했습니다", "거부한 대기 단계 " + strconv.Itoa(len(outcome.RejectedRungs)) + "개"
	}
	accepted, unknownRungs := rungTally(outcome.RungResults)
	switch {
	case unknownRungs > 0:
		headline = "주문 접수 여부를 확인할 수 없습니다"
		note = rungCounts(accepted, unknownRungs) + " " + checkBrokerNote
	case outcome.Reason == autotrader.ApprovalNeedsReconfirm:
		headline = "재확인이 필요합니다"
		note = "주문 조건이 바뀌어 AT가 다시 확인을 요구합니다. 단계별 결과를 보고 상세 화면에서 새 승인 요청을 확인하세요."
		if accepted > 0 {
			note = "접수된 단계가 " + strconv.Itoa(accepted) + "개 있습니다. " + note
		}
		return headline, note
	case len(outcome.RungResults) == 0:
		headline = "승인 처리됨 · 접수 여부 미확인"
		note = "AT가 단계별 결과를 보내지 않았습니다. " + checkBrokerNote
	case accepted == len(outcome.RungResults):
		headline = "승인했고 주문이 접수되었습니다"
	case accepted == 0:
		headline = "승인 처리됐지만 접수된 주문이 없습니다"
		note = "단계별 결과를 확인하세요."
	default:
		headline = "일부 주문만 접수되었습니다"
		note = "단계별 결과를 확인하세요."
	}
	if outcome.Reason == autotrader.ApprovalPartlyWindowBlocked {
		note = strings.TrimSpace("일부 단계는 주문 가능 시간이 아니어서 보내지 않았습니다. " + note)
	}
	return headline, note
}

// approvalAct is the second click: it sends the decision with the binding the
// confirm page showed and the Access email of this request.
func (s server) approvalAct(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		operator, ok := s.orderPoster(w, r)
		if !ok {
			return
		}
		decision := autotrader.ApprovalDecision{
			ProposalID:    r.PostFormValue("id"),
			Action:        action,
			Nonce:         r.PostFormValue("nonce"),
			ApprovalHash:  r.PostFormValue("approval_hash"),
			OperatorEmail: operator,
		}
		if action == autotrader.ApprovalLossCutConfirm {
			decision.ConfirmationToken = r.PostFormValue("confirmation_token")
		}
		if !autotrader.ValidProposalID(decision.ProposalID) || decision.Nonce == "" || decision.ApprovalHash == "" ||
			(action == autotrader.ApprovalLossCutConfirm && decision.ConfirmationToken == "") {
			http.NotFound(w, r)
			return
		}
		outcome, err := s.orders.Decide(r.Context(), decision)
		if err != nil {
			s.orderError(w, r, err, orderFailure{
				Message:    approvalActionText[action] + " 처리를 하지 못했습니다.",
				ProposalID: decision.ProposalID, LossCutToken: decision.ConfirmationToken,
				Write: true, CheckBroker: true,
			})
			return
		}
		if outcome.Reason == autotrader.ApprovalLossCutRequired {
			s.lossCutPage(w, r, operator, decision.ProposalID, outcome.ConfirmationToken, true)
			return
		}
		headline, note := approvalHeadline(outcome)
		s.render(w, r, "approval-result", approvalResultPage{decision.ProposalID, headline, note, rungResults(outcome.RungResults)}, http.StatusOK)
	}
}

// lossCutPage is the confirm page of a loss cut's second click. AT published a
// new binding with the confirmation token, so the proposal is read again. The
// token travels only in POST bodies. Only a read failure right after the first
// approval proves that no loss sell was sent; a later review may follow a
// failed confirmation whose nonce is already consumed.
func (s server) lossCutPage(w http.ResponseWriter, r *http.Request, operator, id, token string, afterFirstApproval bool) {
	failure := orderFailure{Message: "손실 매도 2차 확인 화면을 만들지 못했습니다.", ProposalID: id, LossCutToken: token}
	if afterFirstApproval {
		failure.Message += " 아직 주문은 확정되지 않았습니다."
	} else {
		failure.Unknown, failure.Note = true, checkBrokerNote
	}
	detail, err := s.orders.Proposal(r.Context(), operator, id)
	if err != nil {
		s.orderError(w, r, err, failure)
		return
	}
	item := newApprovalView(detail.Item)
	if item.Nonce == "" || item.ApprovalHash == "" {
		failure.Unknown = true
		failure.Note = strings.TrimSpace("AT가 2차 확인에 쓸 승인 요청을 돌려주지 않았습니다. " + item.Block + " " + checkBrokerNote)
		s.orderFailurePage(w, r, failure, http.StatusConflict)
		return
	}
	s.render(w, r, "approval-confirm", approvalConfirmPage{
		Item: item, Action: autotrader.ApprovalLossCutConfirm, Text: approvalActionText[autotrader.ApprovalLossCutConfirm],
		Operator: operator, ConfirmationToken: token,
	}, http.StatusOK)
}

// lossCutReview rebuilds the second confirm page after a failed read, without
// deciding anything.
func (s server) lossCutReview(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderPoster(w, r)
	if !ok {
		return
	}
	id, token := r.PostFormValue("id"), r.PostFormValue("confirmation_token")
	if !autotrader.ValidProposalID(id) || token == "" || len(token) > 256 {
		http.NotFound(w, r)
		return
	}
	s.lossCutPage(w, r, operator, id, token, false)
}

// orderFailure is what a failed order page shows.
type orderFailure struct {
	Message, Note, Code, Reason, Detail string
	Remedies                            []string
	Rungs                               []rungResultView
	ProposalID                          string
	// LossCutToken keeps a loss cut's second step reachable after a failure.
	LossCutToken string
	// Write marks a failed POST: when AT's answer is not a refusal, the
	// outcome is unknown.
	Write, Unknown bool
	// MayBeSent marks rungs that were accepted, or may have been.
	MayBeSent bool
	// CheckBroker adds the broker-order warning when the outcome is unknown.
	CheckBroker bool
	// Retry resends an order request with the same request id.
	Retry *orderRetry
}

type orderRetry struct {
	PlanID    int64
	Account   string
	RequestID string
}

// unknownOutcome are the codes after which a POST may or may not have acted.
var unknownOutcome = map[string]bool{
	"timeout": true, "upstream_unavailable": true, "schema_mismatch": true, "internal_error": true,
	"web_approval_dead_letter": true, "web_approval_in_progress": true,
}

// orderError shows a refusal by its closed code with the Korean reason. An
// error that is not a refusal shows no code.
func (s server) orderError(w http.ResponseWriter, r *http.Request, err error, failure orderFailure) {
	var refusal *autotrader.OrderRefusal
	if !errors.As(err, &refusal) {
		failure.Unknown = failure.Unknown || failure.Write
		s.orderFailurePage(w, r, failure, http.StatusBadGateway)
		return
	}
	failure.Code, failure.Reason = refusal.Code, autotrader.OrderRefusalCodes[refusal.Code]
	failure.Detail = orderDetailText(refusal.Detail)
	for _, remedy := range refusal.Remedies {
		failure.Remedies = append(failure.Remedies, autotrader.OrderRemedies[remedy])
	}
	failure.Rungs = rungResults(refusal.RungResults)
	failure.Unknown = failure.Unknown || (failure.Write && unknownOutcome[refusal.Code])
	// A refusal can still carry rungs that were sent, or may have been. Such a
	// page offers no way to send the decision again.
	if accepted, unknownRungs := rungTally(refusal.RungResults); accepted+unknownRungs > 0 {
		failure.MayBeSent = true
		failure.Message = "AT가 거절로 답했지만 접수되었거나 접수 여부를 알 수 없는 단계가 있습니다."
		failure.Note = rungCounts(accepted, unknownRungs) + " " + checkBrokerNote
		// Many codes read "no order was sent", which those rungs contradict.
		failure.Reason = "접수되지 않은 단계의 사유: " + failure.Reason
		failure.LossCutToken, failure.Unknown = "", false
	}
	// A retry is offered only where sending the same request again can help.
	if !unknownOutcome[refusal.Code] && refusal.Code != "mock_account_busy" {
		failure.Retry = nil
	}
	status := http.StatusConflict
	switch refusal.Code {
	case "timeout":
		status = http.StatusGatewayTimeout
	case "upstream_unavailable", "schema_mismatch", "gate_not_configured", "token_rejected", "operator_not_allowed":
		status = http.StatusBadGateway
	case "at_disabled":
		status = http.StatusServiceUnavailable
	case "proposal_not_found", "plan_not_found":
		status = http.StatusNotFound
	case "validation_error":
		status = http.StatusBadRequest
	}
	s.orderFailurePage(w, r, failure, status)
}

func (s server) orderFailurePage(w http.ResponseWriter, r *http.Request, failure orderFailure, status int) {
	if failure.Unknown {
		failure.Message = "처리 결과를 확인할 수 없습니다"
		if failure.CheckBroker {
			failure.Note = strings.TrimSpace(failure.Note + " " + checkBrokerNote)
		}
	}
	// A proxy may replace a gateway error page, which would drop the warning
	// that an order may be live, or the form that continues the same request or
	// loss cut.
	keep := failure.Unknown || failure.MayBeSent || failure.Retry != nil || failure.LossCutToken != ""
	if keep && status >= http.StatusInternalServerError {
		status = http.StatusConflict
	}
	s.render(w, r, "order-failure", failure, status)
}
