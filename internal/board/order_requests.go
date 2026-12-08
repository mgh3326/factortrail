package board

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// orderPlanMarkets are the level plan markets of one candidate market, the
// inverse of boardMarket.
func orderPlanMarkets(market string) []string {
	switch market {
	case "kr":
		return []string{"kr", "kr_nxt"}
	case "us":
		return []string{"us", "us_day"}
	default:
		return []string{market}
	}
}

func orderPlansURL(market, symbol string) string {
	return "/order-requests/plans?" + url.Values{"market": {market}, "symbol": {symbol}}.Encode()
}

func orderPreviewURL(planID int64, account string) string {
	query := url.Values{"plan_id": {strconv.FormatInt(planID, 10)}}
	if account != "" {
		query.Set("account", account)
	}
	return "/order-requests/preview?" + query.Encode()
}

// orderReasonText are the sub-reasons of order request refusals
// (app/services/order_requests/plan.py, vocabulary.py and mock.py).
var orderReasonText = map[string]string{
	"pre_v2_row":                "v2 이전에 저장된 플랜 행입니다.",
	"no_order_rule":             "주문 규칙이 없는 행입니다.",
	"expiry_missing":            "만료 시각이 없습니다.",
	"fractional_quantity":       "수량이 정수가 아닙니다.",
	"fractional_price":          "가격이 정수가 아닙니다.",
	"account_plan_set":          "계좌 전용 플랜 묶음이라 다른 계좌를 쓸 수 없습니다.",
	"symbol":                    "종목 코드를 해석할 수 없습니다.",
	"price_off_tick":            "가격이 호가 단위에 맞지 않습니다.",
	"asset_not_tradable":        "거래할 수 없는 종목입니다.",
	"opposite_open_order":       "같은 종목에 반대 방향 미체결 주문이 있습니다.",
	"insufficient_buying_power": "매수 가능 금액이 부족합니다.",
	"broker_read_failed":        "브로커 조회가 실패했습니다.",
	"paper_account_not_active":  "모의 계좌가 활성 상태가 아닙니다.",
	"journal_write_failed":      "기록 저장에 실패해 보내지 않았습니다.",
	"already_claimed":           "같은 모의 주문이 이미 처리 중이었습니다.",
}

// orderDetailText explains AT's identifier-shaped sub-reason where it is
// known, and shows it as AT sent it otherwise.
func orderDetailText(detail string) string {
	if detail == "" {
		return ""
	}
	if names, ok := strings.CutPrefix(detail, "missing:"); ok {
		return "AT에 모의 계좌 설정이 없습니다: " + names
	}
	for _, texts := range []map[string]string{orderReasonText, autotrader.OrderRefusalCodes} {
		if text, ok := texts[detail]; ok {
			return text + " (" + detail + ")"
		}
	}
	return detail
}

var quoteReasonText = map[string]string{
	"quote_source_unsupported": "이 시장은 저장 시세 원천이 없습니다.",
	"quote_read_failed":        "저장 시세를 읽지 못했습니다.",
	"no_recent_stored_quote":   "최근 저장 시세가 없습니다.",
}

// notPublishedStates are the dispatch states AT reports for a proposal that was
// stored but not published, when it has no failure code.
var notPublishedStates = map[string]string{
	"pending": "승인 요청을 게시하는 중입니다.", "failed": "승인 요청 게시가 실패했습니다.",
	"partial_failed": "승인 요청 게시가 일부 실패했습니다.", "sent_superseded": "승인 요청이 대체되었습니다.",
	"failed_superseded": "승인 요청이 대체되었습니다.",
}

func planStateText(state string) string {
	switch state {
	case "active":
		return "실행 대상 (active)"
	case "watch":
		return "관찰 (watch)"
	default:
		return unknown(state)
	}
}

type planRowView struct {
	PlanID, Version                                       int64
	Side, State, Reason, Session, Venue, AccountType      string
	Price, Quantity, Notional, Target, Stop, Invalidation string
	Expiry                                                string
	MockOnly                                              bool
}

type planBatchView struct {
	Market, SessionDate, Cutoff string
	NoBatch                     bool
	Code, Reason                string
	Rows                        []planRowView
}

type planSectionView struct {
	// Off is set when plan reading is off here or at AT: no request button.
	Off     bool
	Batches []planBatchView
}

func newPlanRowView(plan autotrader.PlanRow) planRowView {
	price := func(value *string) string { return exactNumber(deref(value)) }
	v := planRowView{
		PlanID: plan.PlanID, Version: plan.PlanVersion, Side: sideText(plan.Side), State: planStateText(plan.State),
		Reason: deref(plan.ReasonCode), Session: plan.Session, Venue: plan.Venue, AccountType: plan.AccountType,
		Price: "미제공", Quantity: exactNumber(deref(plan.Quantity)),
		Notional: exactNumber(deref(plan.Notional)),
		Target:   price(plan.SellTargetPrice), Stop: price(plan.StopPrice), Invalidation: price(plan.InvalidationPrice),
		Expiry: "미제공", MockOnly: plan.MockOnly,
	}
	if plan.OrderPrice != nil {
		v.Price = exactNumber(plan.OrderPrice.LowerBound) + " – " + exactNumber(plan.OrderPrice.UpperBound)
	}
	if plan.Expiry != nil {
		v.Expiry = activityTime(*plan.Expiry)
	}
	return v
}

// orderPlanSection reads the symbol's current plan rows. Every row gets the
// request button: AT's preview decides which row can make an order.
func (s server) orderPlanSection(ctx context.Context, market, symbol string) planSectionView {
	if !s.orders.LevelPlansEnabled() {
		return planSectionView{Off: true}
	}
	var section planSectionView
	for _, planMarket := range orderPlanMarkets(market) {
		batch, err := s.orders.LevelPlans(ctx, planMarket, symbol)
		view := planBatchView{Market: planMarket}
		if err != nil {
			var refusal *autotrader.OrderRefusal
			if !errors.As(err, &refusal) {
				view.Reason = "플랜 읽기가 중단되었습니다."
			} else if refusal.Code == "at_disabled" {
				return planSectionView{Off: true}
			} else {
				view.Code, view.Reason = refusal.Code, autotrader.OrderRefusalCodes[refusal.Code]
			}
		} else {
			view.NoBatch = batch.NoBatch
			view.SessionDate, view.Cutoff = batch.SessionDate, activityTime(batch.CutoffAt)
			for _, plan := range batch.Plans {
				view.Rows = append(view.Rows, newPlanRowView(plan))
			}
		}
		section.Batches = append(section.Batches, view)
	}
	return section
}

// orderPlans is the candidate detail's order request section. It only reads.
func (s server) orderPlans(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.orderOperator(w, r); !ok {
		return
	}
	market, symbol := r.URL.Query().Get("market"), r.URL.Query().Get("symbol")
	if !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	s.render(w, r, "order-plans", s.orderPlanSection(r.Context(), market, symbol), http.StatusOK)
}

type orderValuesView struct {
	Symbol, Market, Session, Venue, Side, Leg, OrderType        string
	Price, Quantity, Notional, Currency, Cost, Expiry, Strategy string
	Target, Stop, Invalidation                                  string
}

func newOrderValuesView(order autotrader.PlanOrder) orderValuesView {
	price := func(value *string) string { return exactNumber(deref(value)) }
	v := orderValuesView{
		Symbol: order.Symbol, Market: order.Market, Session: order.Session, Venue: order.Venue,
		Side: sideText(order.Side), Leg: order.Leg, OrderType: order.OrderType, Currency: order.QuoteCurrency,
		Price:    exactNumber(order.LimitPrice),
		Quantity: exactNumber(order.Quantity),
		Notional: exactNumber(order.Notional),
		Cost:     "미확인", Expiry: activityTime(order.Expiry), Strategy: order.Strategy,
		Target: price(order.SellTargetPrice), Stop: price(order.StopPrice), Invalidation: price(order.InvalidationPrice),
	}
	if cost := order.EstimatedCost; cost != nil {
		v.Cost = "추정 " + exactNumber(cost.Amount) + " " + cost.Currency + " · 왕복 " + cost.RoundTripCostBps + "bp"
	} else if reason := deref(order.EstimatedCostReason); reason != "" {
		v.Cost = "미확인 (" + reason + ")"
	}
	return v
}

// accountDestination says what confirming a request for the account does.
func accountDestination(accountType string) string {
	switch accountType {
	case "live":
		return "실계좌 · 보드 승인함으로 갑니다. 승인하기 전에는 브로커로 주문이 나가지 않습니다."
	case "mock":
		return "모의 계좌 · 승인 단계 없이 확정하면 곧바로 모의 주문을 보냅니다."
	default:
		return "AT가 이 계좌를 알지 못합니다."
	}
}

type refusalView struct {
	Code, Reason, Detail string
	Remedies             []string
}

func newRefusalView(refusal *autotrader.OrderRefusal) *refusalView {
	if refusal == nil {
		return nil
	}
	v := &refusalView{Code: refusal.Code, Reason: autotrader.OrderRefusalCodes[refusal.Code], Detail: orderDetailText(refusal.Detail)}
	for _, remedy := range refusal.Remedies {
		v.Remedies = append(v.Remedies, autotrader.OrderRemedies[remedy])
	}
	return v
}

type previewAccountView struct {
	Account, Type, URL string
	Selected           bool
	Refusal            *refusalView
}

type orderPreviewPage struct {
	PlanID, Version, LatestVersion                        int64
	Symbol, Market, State, Side, Session, Venue, PlanType string
	Rule, Expiry, Reason, Back                            string
	MockOnly                                              bool
	Accounts                                              []previewAccountView
	Account, AccountType, Destination                     string
	Order                                                 *orderValuesView
	Quote, QuoteNote                                      string
	Refusal                                               *refusalView
	CanConfirm                                            bool
	Operator, RequestID                                   string
}

func newOrderPreviewPage(preview autotrader.OrderPreview) orderPreviewPage {
	plan := preview.Plan
	page := orderPreviewPage{
		PlanID: plan.PlanID, Version: plan.PlanVersion, LatestVersion: plan.LatestPlanVersion,
		Symbol: plan.Symbol, Market: plan.Market, State: planStateText(plan.State), Side: sideText(deref(plan.Side)),
		Session: unknown(deref(plan.Session)), Venue: unknown(deref(plan.Venue)), PlanType: unknown(deref(plan.AccountType)),
		Rule: unknown(deref(plan.RuleVersion)), Expiry: activityTime(deref(plan.Expiry)), Reason: deref(plan.ReasonCode),
		Back: (selection{Market: boardMarket(plan.Market), Board: "buy"}).url("/", ""), MockOnly: plan.MockOnly,
		Account: preview.Account, AccountType: preview.AccountType, Refusal: newRefusalView(preview.Refusal),
	}
	for _, account := range preview.Accounts {
		kind := "모의 · 즉시 전송"
		if account.AccountType == "live" {
			kind = "실계좌 · 보드 승인"
		}
		page.Accounts = append(page.Accounts, previewAccountView{
			Account: account.Account, Type: kind, URL: orderPreviewURL(plan.PlanID, account.Account),
			Selected: account.Account == preview.Account, Refusal: newRefusalView(account.Refusal),
		})
	}
	if preview.Account != "" {
		page.Destination = accountDestination(preview.AccountType)
	}
	if preview.Order != nil {
		values := newOrderValuesView(*preview.Order)
		page.Order = &values
	}
	if quote := preview.Quote; quote != nil {
		page.Quote = exactNumber(quote.Price) + " · " + quoteSessionBasis(boardMarket(plan.Market), quote.Venue, quote.BarStart) +
			" · " + quote.Venue + " · " + quote.Source +
			" · 분봉 " + activityTime(quote.BarStart) + " · 최초 수신 " + activityTime(quote.FirstReceivedAt)
	} else if preview.QuoteReason != "" {
		page.QuoteNote = named(quoteReasonText, preview.QuoteReason)
	}
	page.CanConfirm = preview.Account != "" && preview.Refusal == nil && preview.Order != nil
	return page
}

// quoteSessionBasis is the trading day and session of the stored minute price
// beside a preview.
func quoteSessionBasis(market, venue, barStart string) string {
	at, err := time.Parse(time.RFC3339Nano, barStart)
	if err != nil {
		return "거래일 미확인 · 세션 미확인"
	}
	return "거래일 " + tradingDay(market, at) + " · " + minuteSessionName(market, venue, at)
}

// orderQuery reads the plan id and account of a preview or confirm page.
func orderQuery(planID, account string) (int64, string, bool) {
	id, err := strconv.ParseInt(planID, 10, 64)
	return id, account, err == nil && id > 0 && (account == "" || autotrader.ValidOrderAccount(account))
}

// orderPreview shows what a request would make. It creates nothing.
func (s server) orderPreview(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderOperator(w, r)
	if !ok {
		return
	}
	planID, account, valid := orderQuery(r.URL.Query().Get("plan_id"), r.URL.Query().Get("account"))
	if !valid {
		http.NotFound(w, r)
		return
	}
	preview, err := s.orders.Preview(r.Context(), operator, planID, account)
	if err != nil {
		s.orderError(w, r, err, orderFailure{Message: "승인 요청 미리보기를 불러올 수 없습니다."})
		return
	}
	s.render(w, r, "order-preview", newOrderPreviewPage(preview), http.StatusOK)
}

// orderConfirm is the page whose form creates the request. It previews again
// and mints the one request id its form, and any retry of it, sends.
func (s server) orderConfirm(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderOperator(w, r)
	if !ok {
		return
	}
	planID, account, valid := orderQuery(r.URL.Query().Get("plan_id"), r.URL.Query().Get("account"))
	if !valid || account == "" {
		http.NotFound(w, r)
		return
	}
	preview, err := s.orders.Preview(r.Context(), operator, planID, account)
	if err != nil {
		s.orderError(w, r, err, orderFailure{Message: "확인 화면을 만들지 못했습니다."})
		return
	}
	page := newOrderPreviewPage(preview)
	if !page.CanConfirm {
		s.render(w, r, "order-preview", page, http.StatusConflict)
		return
	}
	page.RequestID, err = autotrader.NewRequestID()
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	page.Operator = operator
	s.render(w, r, "order-confirm", page, http.StatusOK)
}

type orderResultPage struct {
	Live                           bool
	Headline, Note, Account        string
	RequestID, ProposalID, MockRef string
	PlanID, PlanVersion            int64
	Order                          orderValuesView
	Details                        []orderResultDetail
	Replayed                       bool
	Retry                          *orderRetry
}

type orderResultDetail struct{ Name, Value string }

// newOrderResultPage words a live result and a mock result differently: only a
// live one waits for the board's approval.
func newOrderResultPage(result autotrader.OrderRequestResult) orderResultPage {
	page := orderResultPage{
		Live: result.AccountType == "live", Account: result.Account, RequestID: result.RequestID,
		ProposalID: deref(result.ProposalID), MockRef: deref(result.MockRef),
		PlanID: result.PlanID, PlanVersion: result.PlanVersion, Order: newOrderValuesView(result.Order), Replayed: result.Replayed,
	}
	retry := &orderRetry{result.PlanID, result.Account, result.RequestID}
	switch result.Outcome {
	case autotrader.RequestPendingApproval:
		page.Headline = "보드 승인 대기"
		page.Note = "실계좌 승인 요청을 만들었습니다. 승인함에서 승인하기 전에는 브로커로 주문이 나가지 않습니다."
	case autotrader.RequestNotPublished:
		page.Headline = "실계좌 제안은 만들었지만 승인 요청을 게시하지 못했습니다"
		page.Note = notPublishedReason(result.DetailText("code"))
	case autotrader.RequestAccepted:
		page.Headline = "모의 계좌 결과 · 주문 접수"
		page.Note = "모의 계좌에서 처리했습니다. 승인함에는 올라가지 않습니다."
	case autotrader.RequestRejected:
		page.Headline = "모의 계좌 결과 · 주문 거부"
		page.Note = "모의 주문이 만들어지지 않았습니다."
	case autotrader.RequestUncertain:
		page.Headline = "모의 계좌 결과 · 불확실"
		page.Note = "모의 주문이 나갔는지 확인할 수 없습니다. 모의 주문 내역에서 확인하세요."
		page.Retry = retry
	default:
		page.Headline = "처리 결과를 확인할 수 없습니다"
		if !page.Live {
			page.Headline = "모의 계좌 결과 · 확인할 수 없습니다"
		}
		page.Note = "AT가 이 요청을 끝까지 처리했는지 알 수 없습니다."
		page.Retry = retry
	}
	for _, key := range []string{"code", "error_class", "error_code", "status", "reason", "correlation_id", "ledger_id", "client_order_id", "ledger_tracking_unavailable", "result_unrecorded"} {
		value := result.DetailText(key)
		if value == "" && string(result.Detail[key]) == "true" {
			value = "true"
		}
		if value != "" {
			if key == "reason" {
				value = orderDetailText(value)
			}
			page.Details = append(page.Details, orderResultDetail{key, value})
		}
	}
	return page
}

// notPublishedReason explains why AT did not publish a stored live proposal. A
// code it does not know is shown as upstream_unavailable.
func notPublishedReason(code string) string {
	if text, ok := notPublishedStates[code]; ok {
		return text + " (" + code + ")"
	}
	if text, ok := autotrader.OrderRefusalCodes[code]; ok {
		return text + " (" + code + ")"
	}
	return autotrader.OrderRefusalCodes["upstream_unavailable"] + " (upstream_unavailable)"
}

// orderCreate sends the request of one confirm form.
func (s server) orderCreate(w http.ResponseWriter, r *http.Request) {
	operator, ok := s.orderPoster(w, r)
	if !ok {
		return
	}
	planID, account, valid := orderQuery(r.PostFormValue("plan_id"), r.PostFormValue("account"))
	requestID := r.PostFormValue("request_id")
	if !valid || account == "" || !autotrader.ValidRequestID(requestID) {
		http.NotFound(w, r)
		return
	}
	result, err := s.orders.CreateRequest(r.Context(), autotrader.OrderRequest{PlanID: planID, Account: account, RequestID: requestID, OperatorEmail: operator})
	if err != nil {
		s.orderError(w, r, err, orderFailure{
			Message: "승인 요청을 만들지 못했습니다.", Write: true,
			Retry: &orderRetry{planID, account, requestID},
		})
		return
	}
	s.render(w, r, "order-result", newOrderResultPage(result), http.StatusOK)
}
