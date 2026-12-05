package autotrader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// The board's order APIs as of auto_trader@df84a9f: proposal approvals (hk
// 8469), order requests from level plans (hk 8471) and the level plan v2 read
// (hk 8002).
const (
	orderApprovalsPath    = "/trading/api/order-approvals"
	orderRequestsPath     = "/trading/api/order-requests"
	levelPlansV2Path      = "/trading/api/level-plans/v2"
	orderApprovalTokenHdr = "X-Order-Approval-Token"
	levelPlansTokenHdr    = "X-Level-Plans-Token"
	orderBodyLimit        = 1 << 20
	orderReadTimeout      = 8 * time.Second
	// A decision or a mock send calls the broker inside AT before it answers.
	orderWriteTimeout = 30 * time.Second
)

// The decisions of the approval routes; each is also the last path segment.
const (
	ApprovalApprove        = "approve"
	ApprovalDeny           = "deny"
	ApprovalLossCutConfirm = "loss-cut-confirm"
)

// The reasons of a decision AT handled.
const (
	ApprovalApproved            = "approved"
	ApprovalPartlyWindowBlocked = "approved_with_window_block"
	ApprovalDenied              = "denied"
	ApprovalNeedsReconfirm      = "needs_reconfirm"
	ApprovalLossCutRequired     = "loss_cut_confirmation_required"
)

// The outcomes of an order request. Live accounts end in the first three,
// mock accounts in the last three or unresolved.
const (
	RequestPendingApproval = "pending_operator_approval"
	RequestNotPublished    = "not_published"
	RequestUnresolved      = "unresolved"
	RequestAccepted        = "accepted"
	RequestRejected        = "rejected"
	RequestUncertain       = "uncertain"
)

var (
	proposalIDPattern   = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	orderAccountPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// ValidProposalID reports whether id has the shape of a proposal id.
func ValidProposalID(id string) bool { return proposalIDPattern.MatchString(id) }

// ValidOrderAccount reports whether name has the shape of an AT account name.
// Which accounts exist and which plan they take is AT's decision.
func ValidOrderAccount(name string) bool { return orderAccountPattern.MatchString(name) }

// ValidPlanMarket reports whether m is a level plan market.
func ValidPlanMarket(m string) bool {
	switch m {
	case "kr", "kr_nxt", "us", "us_day", "upbit", "binance":
		return true
	}
	return false
}

// ApprovalRung is one rung of a proposal.
type ApprovalRung struct {
	RungIndex     int     `json:"rung_index"`
	Side          string  `json:"side"`
	Quantity      string  `json:"quantity"`
	LimitPrice    *string `json:"limit_price"`
	Notional      *string `json:"notional"`
	State         string  `json:"state"`
	BrokerOrderID *string `json:"broker_order_id"`
	FilledQty     *string `json:"filled_qty"`
	VoidReason    *string `json:"void_reason"`
	DistancePct   *string `json:"distance_pct"`
}

// ApprovalItem is one proposal of the approval inbox with the published
// binding a decision must echo. Nonce is null once used.
type ApprovalItem struct {
	ProposalID        string         `json:"proposal_id"`
	Symbol            string         `json:"symbol"`
	Market            string         `json:"market"`
	AccountMode       string         `json:"account_mode"`
	BrokerAccountID   *string        `json:"broker_account_id"`
	Side              string         `json:"side"`
	OrderType         string         `json:"order_type"`
	Action            string         `json:"action"`
	ExitIntent        *string        `json:"exit_intent"`
	RequiresTwoStep   bool           `json:"requires_two_step"`
	CardKind          *string        `json:"card_kind"`
	LifecycleState    string         `json:"lifecycle_state"`
	Rungs             []ApprovalRung `json:"rungs"`
	TotalQuantity     *string        `json:"total_quantity"`
	TotalNotional     *string        `json:"total_notional"`
	DistancePct       *string        `json:"distance_pct"`
	DistancePriceAsof *string        `json:"distance_price_asof"`
	Tier              *string        `json:"tier"`
	Caveats           []string       `json:"caveats"`
	ValidUntil        *string        `json:"valid_until"`
	ExpiresInSeconds  *int64         `json:"expires_in_seconds"`
	ApprovedAt        *string        `json:"approved_at"`
	ApprovedByChannel *string        `json:"approved_by_channel"`
	CommitLeaseActive bool           `json:"commit_lease_active"`
	Actionable        bool           `json:"actionable"`
	BlockReason       *string        `json:"block_reason"`
	Nonce             *string        `json:"nonce"`
	ApprovalHash      *string        `json:"approval_hash"`
	ApprovalChannel   *string        `json:"approval_channel"`
}

// Binding returns the nonce and approval hash a decision echoes, or false when
// the proposal has no unused published binding.
func (i ApprovalItem) Binding() (nonce, hash string, ok bool) {
	if i.Nonce == nil || i.ApprovalHash == nil || *i.Nonce == "" || *i.ApprovalHash == "" {
		return "", "", false
	}
	return *i.Nonce, *i.ApprovalHash, true
}

// PendingApprovals is the approval inbox.
type PendingApprovals struct {
	AsOf  string         `json:"as_of"`
	Items []ApprovalItem `json:"items"`
}

// ApprovalDetail is one proposal.
type ApprovalDetail struct {
	AsOf string       `json:"as_of"`
	Item ApprovalItem `json:"item"`
}

// ApprovalDecision is one operator click. OperatorEmail is the verified Access
// email; the caller takes it from the request context, never from client
// input. Nonce and ApprovalHash are the ones the operator saw.
type ApprovalDecision struct {
	ProposalID        string
	Action            string
	Nonce             string
	ApprovalHash      string
	ConfirmationToken string
	OperatorEmail     string
}

// ApprovalRungResult is what happened to one rung of an approval.
type ApprovalRungResult struct {
	RungIndex int    `json:"rung_index"`
	Result    string `json:"result"`
}

// ApprovalOutcome is a decision AT handled. ConfirmationToken is set only with
// ApprovalLossCutRequired: the first approve click of a loss cut.
type ApprovalOutcome struct {
	Reason            string
	ConfirmationToken string
	RejectedRungs     []int
	RungResults       []ApprovalRungResult
}

// PlanSummary is the plan row an order request preview was made from.
type PlanSummary struct {
	Market            string  `json:"market"`
	PlanID            int64   `json:"plan_id"`
	PlanVersion       int64   `json:"plan_version"`
	LatestPlanVersion int64   `json:"latest_plan_version"`
	BatchID           int64   `json:"batch_id"`
	ScoringRunID      *string `json:"scoring_run_id"`
	Symbol            string  `json:"symbol"`
	State             string  `json:"state"`
	ReasonCode        *string `json:"reason_code"`
	Side              *string `json:"side"`
	Session           *string `json:"session"`
	Venue             *string `json:"venue"`
	AccountType       *string `json:"account_type"`
	MockOnly          bool    `json:"mock_only"`
	RuleVersion       *string `json:"rule_version"`
	Expiry            *string `json:"expiry"`
}

// EstimatedCost is AT's policy estimate of the round-trip cost.
type EstimatedCost struct {
	Basis            string `json:"basis"`
	RoundTripCostBps string `json:"round_trip_cost_bps"`
	Amount           string `json:"amount"`
	Currency         string `json:"currency"`
	PolicyVersion    string `json:"policy_version"`
}

// PlanOrder is the order a plan row makes.
type PlanOrder struct {
	Market              string         `json:"market"`
	Symbol              string         `json:"symbol"`
	Session             string         `json:"session"`
	Venue               string         `json:"venue"`
	Side                string         `json:"side"`
	Leg                 string         `json:"leg"`
	OrderType           string         `json:"order_type"`
	LimitPrice          string         `json:"limit_price"`
	Quantity            string         `json:"quantity"`
	Notional            string         `json:"notional"`
	QuoteCurrency       string         `json:"quote_currency"`
	EstimatedCost       *EstimatedCost `json:"estimated_cost"`
	EstimatedCostReason *string        `json:"estimated_cost_reason"`
	Expiry              string         `json:"expiry"`
	InvalidationPrice   *string        `json:"invalidation_price"`
	StopPrice           *string        `json:"stop_price"`
	SellTargetPrice     *string        `json:"sell_target_price"`
	Strategy            string         `json:"strategy"`
}

// StoredQuote is the newest stored minute close AT shows beside a preview. It
// is not a live quote.
type StoredQuote struct {
	Price           string `json:"price"`
	BarStart        string `json:"bar_start"`
	FirstReceivedAt string `json:"first_received_at"`
	Venue           string `json:"venue"`
	Source          string `json:"source"`
}

// PreviewAccount is one account the plan's market has, with why it cannot take
// the plan (nil when it can).
type PreviewAccount struct {
	Account     string
	AccountType string
	Refusal     *OrderRefusal
}

// OrderPreview is what a request would make. Reading it writes nothing.
type OrderPreview struct {
	Plan        PlanSummary
	Accounts    []PreviewAccount
	Account     string
	AccountType string
	Refusal     *OrderRefusal
	Order       *PlanOrder
	Quote       *StoredQuote
	QuoteReason string
}

// OrderRequest asks AT to make the order of one plan row for one account.
// RequestID is minted once per confirm page and repeated on a retry: AT acts
// on it once.
type OrderRequest struct {
	PlanID        int64
	Account       string
	RequestID     string
	OperatorEmail string
}

// OrderRequestResult is AT's answer to an order request.
type OrderRequestResult struct {
	RequestID   string                     `json:"request_id"`
	Replayed    bool                       `json:"replayed"`
	PlanID      int64                      `json:"plan_id"`
	PlanVersion int64                      `json:"plan_version"`
	Account     string                     `json:"account"`
	AccountType string                     `json:"account_type"`
	Outcome     string                     `json:"outcome"`
	ProposalID  *string                    `json:"proposal_id"`
	MockRef     *string                    `json:"mock_ref"`
	Order       PlanOrder                  `json:"order"`
	Detail      map[string]json.RawMessage `json:"detail"`
}

// DetailText returns the identifier-shaped text of one result detail field, or
// "" when it is absent or prose.
func (r OrderRequestResult) DetailText(key string) string {
	var text string
	if json.Unmarshal(r.Detail[key], &text) != nil {
		var number json.Number
		if json.Unmarshal(r.Detail[key], &number) != nil {
			return ""
		}
		text = number.String()
	}
	return identifier(text)
}

// PlanRow is one level plan row of the v2 read.
type PlanRow struct {
	PlanID        int64   `json:"plan_id"`
	PlanVersion   int64   `json:"plan_version"`
	Symbol        string  `json:"symbol"`
	State         string  `json:"state"`
	ReasonCode    *string `json:"reason_code"`
	Side          string  `json:"side"`
	Session       string  `json:"session"`
	Venue         string  `json:"venue"`
	AccountType   string  `json:"account_type"`
	QuoteCurrency string  `json:"quote_currency"`
	MockOnly      bool    `json:"mock_only"`
	OrderPrice    *struct {
		LowerBound string `json:"lower_bound"`
		UpperBound string `json:"upper_bound"`
	} `json:"order_price"`
	Quantity          *string `json:"quantity"`
	Notional          *string `json:"notional"`
	Expiry            *string `json:"expiry"`
	InvalidationPrice *string `json:"invalidation_price"`
	StopPrice         *string `json:"stop_price"`
	SellTargetPrice   *string `json:"sell_target_price"`
}

// PlanBatch is the symbol's rows in the newest stored batch of one plan
// market. NoBatch is true when AT stores no batch for the market.
type PlanBatch struct {
	NoBatch     bool
	Market      string
	BatchID     int64
	SessionDate string
	CutoffAt    string
	Plans       []PlanRow
}

// OrderBoard calls the order approval and order request APIs with the board's
// order approval token, and reads level plans with the level plan token.
type OrderBoard struct {
	base, token, levelToken string
	client                  *http.Client
}

// NewOrderBoard validates the origin and tokens. levelPlansToken may be empty,
// which leaves plan reading off.
func NewOrderBoard(base, approvalToken, levelPlansToken string) (*OrderBoard, error) {
	origin, err := parseBaseURL(base)
	if err != nil {
		return nil, errors.New("invalid FACTORTRAIL_ORDER_APPROVAL_BASE_URL")
	}
	if u, _ := url.Parse(origin); u.Path != "" || strings.Contains(base, "#") {
		return nil, errors.New("FACTORTRAIL_ORDER_APPROVAL_BASE_URL must be an origin")
	}
	if !validToken(approvalToken) {
		return nil, errors.New("invalid FACTORTRAIL_ORDER_APPROVAL_TOKEN")
	}
	if levelPlansToken != "" && !validToken(levelPlansToken) {
		return nil, errors.New("invalid FACTORTRAIL_LEVEL_PLANS_TOKEN")
	}
	return &OrderBoard{base: origin, token: approvalToken, levelToken: levelPlansToken, client: readHTTPClient(nil)}, nil
}

// LevelPlansEnabled reports whether a level plan token is configured.
func (b *OrderBoard) LevelPlansEnabled() bool { return b.levelToken != "" }

// Pending reads the approval inbox.
func (b *OrderBoard) Pending(ctx context.Context, operator string) (PendingApprovals, error) {
	var page PendingApprovals
	body, err := b.operatorCall(ctx, operator, orderReadTimeout, http.MethodGet, orderApprovalsPath+"/pending", nil)
	if err != nil {
		return page, err
	}
	if json.Unmarshal(body, &page) != nil || page.Items == nil {
		return PendingApprovals{}, schemaMismatch()
	}
	for _, item := range page.Items {
		if !ValidProposalID(item.ProposalID) || item.Symbol == "" {
			return PendingApprovals{}, schemaMismatch()
		}
	}
	return page, nil
}

// Proposal reads one proposal with its current binding.
func (b *OrderBoard) Proposal(ctx context.Context, operator, id string) (ApprovalDetail, error) {
	var detail ApprovalDetail
	if !ValidProposalID(id) {
		return detail, &OrderRefusal{Code: "validation_error"}
	}
	body, err := b.operatorCall(ctx, operator, orderReadTimeout, http.MethodGet, orderApprovalsPath+"/"+id, nil)
	if err != nil {
		return detail, err
	}
	if json.Unmarshal(body, &detail) != nil || !strings.EqualFold(detail.Item.ProposalID, id) || detail.Item.Symbol == "" {
		return ApprovalDetail{}, schemaMismatch()
	}
	return detail, nil
}

// Decide sends one approve, deny or loss cut confirmation. Every answer other
// than a handled decision is an *OrderRefusal.
func (b *OrderBoard) Decide(ctx context.Context, d ApprovalDecision) (ApprovalOutcome, error) {
	var outcome ApprovalOutcome
	confirm := d.Action == ApprovalLossCutConfirm
	if !ValidProposalID(d.ProposalID) || (d.Action != ApprovalApprove && d.Action != ApprovalDeny && !confirm) ||
		d.Nonce == "" || len(d.Nonce) > 128 || d.ApprovalHash == "" || len(d.ApprovalHash) > 256 ||
		len(d.ConfirmationToken) > 256 || confirm != (d.ConfirmationToken != "") {
		return outcome, &OrderRefusal{Code: "validation_error"}
	}
	// AT's BoardApprovalRequest; the token goes only with the confirmation.
	payload, err := json.Marshal(struct {
		Nonce             string `json:"nonce"`
		ApprovalHash      string `json:"approval_hash"`
		ConfirmationToken string `json:"confirmation_token,omitempty"`
	}{d.Nonce, d.ApprovalHash, d.ConfirmationToken})
	if err != nil {
		return outcome, &OrderRefusal{Code: "validation_error"}
	}
	body, err := b.operatorCall(ctx, d.OperatorEmail, orderWriteTimeout, http.MethodPost, orderApprovalsPath+"/"+d.ProposalID+"/"+d.Action, payload)
	if err != nil {
		return outcome, err
	}
	var answer struct {
		Handled           *bool                `json:"handled"`
		Reason            string               `json:"reason"`
		ConfirmationToken string               `json:"confirmation_token"`
		RejectedRungs     []int                `json:"rejected_rungs"`
		RungResults       []ApprovalRungResult `json:"rung_results"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Handled == nil || answer.Reason == "" {
		return outcome, schemaMismatch()
	}
	if !*answer.Handled {
		code, detail := classifyOrderCode(answer.Reason)
		return outcome, &OrderRefusal{Code: code, Detail: detail, Status: http.StatusOK, RungResults: answer.RungResults}
	}
	switch answer.Reason {
	case ApprovalApproved, ApprovalPartlyWindowBlocked, ApprovalDenied, ApprovalNeedsReconfirm:
	case ApprovalLossCutRequired:
		if answer.ConfirmationToken == "" || len(answer.ConfirmationToken) > 256 {
			return outcome, schemaMismatch()
		}
	default:
		return outcome, &OrderRefusal{Code: "upstream_unavailable", Status: http.StatusOK, RungResults: answer.RungResults}
	}
	return ApprovalOutcome{Reason: answer.Reason, ConfirmationToken: answer.ConfirmationToken, RejectedRungs: answer.RejectedRungs, RungResults: answer.RungResults}, nil
}

// previewRefusal is AT's refusal object inside a 200 preview.
type previewRefusal struct {
	Error    string   `json:"error"`
	Reason   string   `json:"reason"`
	Remedies []string `json:"remedies"`
}

func (p *previewRefusal) refusal() *OrderRefusal {
	if p == nil {
		return nil
	}
	return atRefusal(http.StatusOK, p.Error, p.Reason, p.Remedies)
}

// Preview reads the order a plan row would make, for an account when one is
// named. It creates nothing.
func (b *OrderBoard) Preview(ctx context.Context, operator string, planID int64, account string) (OrderPreview, error) {
	var preview OrderPreview
	if planID <= 0 || (account != "" && !ValidOrderAccount(account)) {
		return preview, &OrderRefusal{Code: "validation_error"}
	}
	query := url.Values{"plan_id": {strconv.FormatInt(planID, 10)}}
	if account != "" {
		query.Set("account", account)
	}
	body, err := b.operatorCall(ctx, operator, orderReadTimeout, http.MethodGet, orderRequestsPath+"/preview?"+query.Encode(), nil)
	if err != nil {
		return preview, err
	}
	var answer struct {
		Success  bool         `json:"success"`
		Plan     *PlanSummary `json:"plan"`
		Accounts []struct {
			Account     string          `json:"account"`
			AccountType string          `json:"account_type"`
			Refusal     *previewRefusal `json:"refusal"`
		} `json:"accounts"`
		Account     *string         `json:"account"`
		AccountType *string         `json:"account_type"`
		Refusal     *previewRefusal `json:"refusal"`
		Order       *PlanOrder      `json:"order"`
		Quote       *StoredQuote    `json:"quote"`
		QuoteReason *string         `json:"quote_reason"`
	}
	if json.Unmarshal(body, &answer) != nil || !answer.Success || answer.Plan == nil || answer.Plan.PlanID != planID ||
		answer.Plan.Symbol == "" || answer.Accounts == nil || deref(answer.Account) != account {
		return preview, schemaMismatch()
	}
	preview = OrderPreview{
		Plan: *answer.Plan, Account: account, AccountType: deref(answer.AccountType),
		Refusal: answer.Refusal.refusal(), Order: answer.Order, Quote: answer.Quote, QuoteReason: deref(answer.QuoteReason),
	}
	for _, a := range answer.Accounts {
		if !ValidOrderAccount(a.Account) || !validAccountType(a.AccountType) {
			return OrderPreview{}, schemaMismatch()
		}
		preview.Accounts = append(preview.Accounts, PreviewAccount{Account: a.Account, AccountType: a.AccountType, Refusal: a.Refusal.refusal()})
	}
	// An accepted account needs a known type and an order to confirm.
	if account != "" && preview.Refusal == nil && (!validAccountType(preview.AccountType) || preview.Order == nil) {
		return OrderPreview{}, schemaMismatch()
	}
	return preview, nil
}

// CreateRequest sends one order request.
func (b *OrderBoard) CreateRequest(ctx context.Context, r OrderRequest) (OrderRequestResult, error) {
	var result OrderRequestResult
	if r.PlanID <= 0 || !ValidOrderAccount(r.Account) || !ValidRequestID(r.RequestID) {
		return result, &OrderRefusal{Code: "validation_error"}
	}
	// AT's OrderRequestBody: exactly these three fields.
	payload, err := json.Marshal(struct {
		PlanID    int64  `json:"plan_id"`
		Account   string `json:"account"`
		RequestID string `json:"request_id"`
	}{r.PlanID, r.Account, r.RequestID})
	if err != nil {
		return result, &OrderRefusal{Code: "validation_error"}
	}
	body, err := b.operatorCall(ctx, r.OperatorEmail, orderWriteTimeout, http.MethodPost, orderRequestsPath, payload)
	if err != nil {
		return result, err
	}
	if json.Unmarshal(body, &result) != nil || result.RequestID != r.RequestID || result.PlanID != r.PlanID ||
		result.Account != r.Account || !validAccountType(result.AccountType) || result.Outcome == "" {
		return OrderRequestResult{}, schemaMismatch()
	}
	live := result.AccountType == "live"
	switch result.Outcome {
	case RequestUnresolved:
	case RequestPendingApproval, RequestNotPublished:
		if !live || !ValidProposalID(deref(result.ProposalID)) {
			return OrderRequestResult{}, schemaMismatch()
		}
	case RequestAccepted, RequestRejected, RequestUncertain:
		if live {
			return OrderRequestResult{}, schemaMismatch()
		}
	default:
		return OrderRequestResult{}, &OrderRefusal{Code: "upstream_unavailable", Status: http.StatusOK}
	}
	return result, nil
}

// LevelPlans reads the symbol's rows in the newest stored batch of one plan
// market. Which row can make an order is the order request preview's decision,
// so no row is filtered here.
func (b *OrderBoard) LevelPlans(ctx context.Context, market, symbol string) (PlanBatch, error) {
	var batch PlanBatch
	if b.levelToken == "" {
		return batch, &OrderRefusal{Code: "at_disabled"}
	}
	if !ValidPlanMarket(market) || !ValidSymbol(symbol) {
		return batch, &OrderRefusal{Code: "validation_error"}
	}
	header := http.Header{}
	header.Set(levelPlansTokenHdr, b.levelToken)
	body, err := b.call(ctx, orderReadTimeout, http.MethodGet, levelPlansV2Path+"?"+url.Values{"market": {market}, "symbol": {symbol}}.Encode(), header, nil)
	if err != nil {
		return batch, err
	}
	var answer struct {
		Success     *bool     `json:"success"`
		Error       string    `json:"error"`
		Schema      string    `json:"schema_version"`
		Market      string    `json:"market"`
		BatchID     int64     `json:"batch_id"`
		SessionDate string    `json:"session_date"`
		CutoffAt    string    `json:"cutoff_at"`
		Plans       []PlanRow `json:"plans"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Success == nil || answer.Market != market {
		return batch, schemaMismatch()
	}
	if !*answer.Success {
		if answer.Error != "no_batch" {
			return batch, &OrderRefusal{Code: "upstream_unavailable", Status: http.StatusOK}
		}
		return PlanBatch{NoBatch: true, Market: market}, nil
	}
	if answer.Schema != "level-plans/v2" || answer.Plans == nil {
		return batch, schemaMismatch()
	}
	for _, plan := range answer.Plans {
		if plan.PlanID <= 0 || plan.Symbol != symbol {
			return batch, schemaMismatch()
		}
	}
	return PlanBatch{Market: market, BatchID: answer.BatchID, SessionDate: answer.SessionDate, CutoffAt: answer.CutoffAt, Plans: answer.Plans}, nil
}

// operatorCall sends a request of the approval or order request routes, which
// all need the board token and exactly one operator email.
func (b *OrderBoard) operatorCall(ctx context.Context, operator string, timeout time.Duration, method, target string, payload []byte) ([]byte, error) {
	if operator == "" || strings.ContainsAny(operator, "\r\n") {
		return nil, &OrderRefusal{Code: "validation_error"}
	}
	header := http.Header{}
	header.Set(orderApprovalTokenHdr, b.token)
	header.Set(strategyOperatorHdr, operator)
	return b.call(ctx, timeout, method, target, header, payload)
}

// call sends one request and returns the 200 body. Any other outcome is an
// *OrderRefusal, except a cancelled caller.
func (b *OrderBoard) call(ctx context.Context, timeout time.Duration, method, target string, header http.Header, payload []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, b.base+target, bytes.NewReader(payload))
	if err != nil {
		return nil, &OrderRefusal{Code: "validation_error"}
	}
	req.Header = header
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := b.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &OrderRefusal{Code: "timeout"}
		}
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, &OrderRefusal{Code: "upstream_unavailable"}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, orderBodyLimit+1))
	if err != nil || len(body) > orderBodyLimit {
		return nil, &OrderRefusal{Code: "upstream_unavailable", Status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, parseOrderRefusal(resp.StatusCode, body)
	}
	return body, nil
}

func schemaMismatch() *OrderRefusal {
	return &OrderRefusal{Code: "schema_mismatch", Status: http.StatusOK}
}

func validAccountType(kind string) bool { return kind == "live" || kind == "mock" }

func deref(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}
