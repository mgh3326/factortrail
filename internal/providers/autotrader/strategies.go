package autotrader

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// The strategy approval API (hk 8221) paths and headers.
const (
	strategiesPath       = "/trading/api/strategy-approval/strategies"
	strategyRegistryPath = "/trading/api/strategy-registry/strategies"
	strategyReadHeader   = "X-Strategy-Registry-Token"
	strategyApproveHdr   = "X-Strategy-Approval-Token"
	strategyOperatorHdr  = "X-Operator-Email"
	strategyBodyLimit    = 1 << 20
	strategyActionBody   = 16 * 1024
	strategyCallTimeout  = 8 * time.Second
	strategyActionApprov = "approve"
	strategyActionPause  = "pause"
)

var strategyIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
var codeSHAPattern = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)
var requestIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// ValidStrategyID reports whether id has the registry's strategy id shape.
func ValidStrategyID(id string) bool { return strategyIDPattern.MatchString(id) }

// ValidRequestID reports whether id has the shape NewRequestID produces.
func ValidRequestID(id string) bool { return requestIDPattern.MatchString(id) }

// NewRequestID returns a fresh per-click request id: 128 random bits as hex.
func NewRequestID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// StrategyMetrics are the latest registry metrics. Absent values stay nil so
// the page can say "no value" instead of showing a zero.
type StrategyMetrics struct {
	ProfitFactor *json.Number `json:"profit_factor_after_cost"`
	Trades       *int64       `json:"trades"`
	NetAfterCost *json.Number `json:"net_after_cost"`
}

// StrategyStageEvent is one append-only registry stage event.
type StrategyStageEvent struct {
	Version      int64     `json:"version"`
	Stage        string    `json:"stage"`
	At           time.Time `json:"at"`
	EvidenceRefs []string  `json:"evidence_refs"`
}

// Strategy is one registry entry with its current stage and history.
type Strategy struct {
	StrategyID   string               `json:"strategy_id"`
	CodeSHA      string               `json:"code_sha"`
	Markets      []string             `json:"markets"`
	BudgetKRW    *json.Number         `json:"budget_krw"`
	Stage        string               `json:"stage"`
	Version      int64                `json:"version"`
	Metrics      StrategyMetrics      `json:"metrics"`
	EvidenceRefs []string             `json:"evidence_refs"`
	History      []StrategyStageEvent `json:"history"`
}

// StrategyActivityRow retains the source-specific fields returned by AT's
// activity projection. The source ledgers intentionally have different row
// shapes; the board extracts only the common fields it displays.
type StrategyActivityRow map[string]json.RawMessage

// StrategyActivitySource describes whether one optional activity source was
// read successfully. A missing value is not equivalent to an empty result.
type StrategyActivitySource struct {
	Available bool   `json:"available"`
	Reason    string `json:"reason"`
	// TruncatedMarkets names the plan markets AT cut at its per-market bound
	// (planned_orders only).
	TruncatedMarkets []string `json:"truncated_markets"`
}

// StrategyActivity is the read-only registry and recent-activity projection
// for one strategy.
type StrategyActivity struct {
	StrategyID     string                            `json:"strategy_id"`
	Stage          string                            `json:"stage"`
	History        []StrategyStageEvent              `json:"history"`
	Status         string                            `json:"status"`
	Signals        []StrategyActivityRow             `json:"signals"`
	Fills          []StrategyActivityRow             `json:"fills"`
	WhyNotBought   map[string][]StrategyActivityRow  `json:"why_not_bought"`
	NextReviewDate *string                           `json:"next_review_date"`
	Sources        map[string]StrategyActivitySource `json:"sources"`
	// PlannedOrders are the active level plan rows of the strategy's rule
	// version in the newest live batch: what stratrun would order next.
	// ExecutionChildren are the E1 intents issued for the strategy and the
	// child requests sent under them. An AT that predates them omits both
	// keys and their sources entries.
	PlannedOrders     []StrategyActivityRow `json:"planned_orders"`
	ExecutionChildren []StrategyActivityRow `json:"execution_children"`
}

// Bounds AT applies to the activity lists; a longer list is a schema mismatch.
const (
	maxActivityRows       = 20
	maxPlannedOrderRows   = 120 // AT returns at most 20 per plan market, six markets
	maxExecutionChildRows = 20
)

// StrategyAction names one operator decision. OperatorEmail is the verified
// Access email; the caller takes it from the request context, never from
// client input.
type StrategyAction struct {
	StrategyID    string
	CodeSHA       string
	Version       int64
	RequestID     string
	OperatorEmail string
}

// StrategyActionResult is AT's acknowledgement of an applied action.
type StrategyActionResult struct {
	StrategyID string `json:"strategy_id"`
	Stage      string `json:"stage"`
	Version    int64  `json:"version"`
}

// StrategyRefusalCodes is the closed set of refusal codes AT may answer with,
// each with the operator-facing reason. Any other code is not shown.
var StrategyRefusalCodes = map[string]string{
	"strategy_not_found":     "등록된 전략이 아닙니다.",
	"not_live_candidate":     "live_candidate 단계가 아니어서 승인할 수 없습니다.",
	"not_live":               "live 단계가 아니어서 중지할 수 없습니다.",
	"code_sha_mismatch":      "확인한 코드 SHA가 현재 등록된 값과 다릅니다. 목록을 새로고침한 뒤 다시 확인하세요.",
	"version_mismatch":       "확인한 뒤 전략이 변경되었습니다. 목록을 새로고침한 뒤 다시 확인하세요.",
	"evidence_missing":       "승인에 필요한 근거가 등록되어 있지 않습니다.",
	"budget_over_cap":        "예산이 1단계 파일럿 한도를 넘습니다.",
	"operator_not_allowed":   "이 운영자는 승인 권한이 없습니다.",
	"request_id_conflict":    "같은 요청 ID가 다른 내용으로 이미 사용되었습니다.",
	"approval_disabled":      "AT 쪽 승인 기능이 꺼져 있습니다.",
	"approval_token_invalid": "승인 토큰이 거부되었습니다.",
	"registry_token_invalid": "전략 조회 토큰이 거부되었습니다.",
	"validation_error":       "요청 형식이 거부되었습니다.",
	"upstream_unavailable":   "AT에 연결할 수 없습니다.",
	"timeout":                "AT 응답 시간이 초과되었습니다.",
	"schema_mismatch":        "AT 응답 형식을 해석할 수 없습니다.",
}

// StrategyRefusal is AT's refusal of a call, carried by a code from
// StrategyRefusalCodes. The upstream body is never copied into it.
type StrategyRefusal struct {
	Code   string
	Status int
}

func (e *StrategyRefusal) Error() string { return "strategy api refused: " + e.Code }

// Strategies calls the strategy approval API. Without an approval token it
// can only read.
type Strategies struct {
	base, readToken, approvalToken string
	client                         *http.Client
}

// NewStrategies validates the origin and tokens. approvalToken may be empty,
// which leaves the client read-only.
func NewStrategies(base, readToken, approvalToken string) (*Strategies, error) {
	origin, err := parseBaseURL(base)
	if err != nil {
		return nil, errors.New("invalid FACTORTRAIL_STRATEGY_BASE_URL")
	}
	if u, _ := url.Parse(origin); u.Path != "" || strings.Contains(base, "#") {
		return nil, errors.New("FACTORTRAIL_STRATEGY_BASE_URL must be an origin")
	}
	if !validToken(readToken) {
		return nil, errors.New("invalid FACTORTRAIL_STRATEGY_READ_TOKEN")
	}
	if approvalToken != "" && !validToken(approvalToken) {
		return nil, errors.New("invalid FACTORTRAIL_STRATEGY_APPROVAL_TOKEN")
	}
	return &Strategies{base: origin, readToken: readToken, approvalToken: approvalToken, client: readHTTPClient(nil)}, nil
}

func validToken(token string) bool {
	return len(token) > 0 && len(token) <= maxTokenFileBytes &&
		strings.IndexFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e }) < 0
}

// ApprovalsEnabled reports whether an approval token is configured.
func (s *Strategies) ApprovalsEnabled() bool { return s.approvalToken != "" }

// List reads every registry strategy with its history.
func (s *Strategies) List(ctx context.Context) ([]Strategy, error) {
	body, err := s.do(ctx, http.MethodGet, strategiesPath, nil, nil, strategyBodyLimit)
	if err != nil {
		return nil, err
	}
	var page struct {
		Strategies []Strategy `json:"strategies"`
	}
	if err := json.Unmarshal(body, &page); err != nil || page.Strategies == nil {
		return nil, &StrategyRefusal{Code: "schema_mismatch", Status: http.StatusOK}
	}
	for _, st := range page.Strategies {
		if !ValidStrategyID(st.StrategyID) || !codeSHAPattern.MatchString(st.CodeSHA) || st.Stage == "" {
			return nil, &StrategyRefusal{Code: "schema_mismatch", Status: http.StatusOK}
		}
	}
	return page.Strategies, nil
}

// Activity reads the registry history and recent activity for one strategy.
func (s *Strategies) Activity(ctx context.Context, strategyID string) (StrategyActivity, error) {
	var activity StrategyActivity
	if !ValidStrategyID(strategyID) {
		return activity, &StrategyRefusal{Code: "validation_error"}
	}
	body, err := s.do(ctx, http.MethodGet, strategyRegistryPath+"/"+url.PathEscape(strategyID)+"/activity", nil, nil, strategyBodyLimit)
	if err != nil {
		return activity, err
	}
	if err := json.Unmarshal(body, &activity); err != nil || activity.StrategyID != strategyID || activity.Stage == "" ||
		(activity.Status != "research" && activity.Status != "mock_running" && activity.Status != "live_running") ||
		activity.Signals == nil || activity.Fills == nil || activity.WhyNotBought == nil || activity.Sources == nil {
		return StrategyActivity{}, &StrategyRefusal{Code: "schema_mismatch", Status: http.StatusOK}
	}
	if len(activity.Signals) > maxActivityRows || len(activity.Fills) > maxActivityRows ||
		len(activity.PlannedOrders) > maxPlannedOrderRows || len(activity.ExecutionChildren) > maxExecutionChildRows {
		return StrategyActivity{}, &StrategyRefusal{Code: "schema_mismatch", Status: http.StatusOK}
	}
	return activity, nil
}

// Approve asks AT to promote a live_candidate strategy to live.
func (s *Strategies) Approve(ctx context.Context, a StrategyAction) (StrategyActionResult, error) {
	return s.act(ctx, strategyActionApprov, a)
}

// Pause asks AT to pause a live strategy.
func (s *Strategies) Pause(ctx context.Context, a StrategyAction) (StrategyActionResult, error) {
	return s.act(ctx, strategyActionPause, a)
}

func (s *Strategies) act(ctx context.Context, action string, a StrategyAction) (StrategyActionResult, error) {
	var result StrategyActionResult
	if s.approvalToken == "" {
		return result, &StrategyRefusal{Code: "approval_disabled"}
	}
	if !ValidStrategyID(a.StrategyID) || !codeSHAPattern.MatchString(a.CodeSHA) || !ValidRequestID(a.RequestID) ||
		a.OperatorEmail == "" || strings.ContainsAny(a.OperatorEmail, "\r\n") {
		return result, &StrategyRefusal{Code: "validation_error"}
	}
	payload, err := json.Marshal(struct {
		CodeSHA   string `json:"code_sha"`
		Version   int64  `json:"version"`
		RequestID string `json:"request_id"`
	}{a.CodeSHA, a.Version, a.RequestID})
	if err != nil {
		return result, &StrategyRefusal{Code: "validation_error"}
	}
	header := http.Header{}
	header.Set(strategyApproveHdr, s.approvalToken)
	header.Set(strategyOperatorHdr, a.OperatorEmail)
	body, err := s.do(ctx, http.MethodPost, strategiesPath+"/"+url.PathEscape(a.StrategyID)+"/"+action, payload, header, strategyActionBody)
	if err != nil {
		return result, err
	}
	if err := json.Unmarshal(body, &result); err != nil || result.StrategyID != a.StrategyID || result.Stage == "" {
		return StrategyActionResult{}, &StrategyRefusal{Code: "schema_mismatch", Status: http.StatusOK}
	}
	return result, nil
}

// do sends one request and returns the 200 body. Any other outcome is a
// *StrategyRefusal whose code is in StrategyRefusalCodes.
func (s *Strategies) do(ctx context.Context, method, path string, payload []byte, extra http.Header, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, strategyCallTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, s.base+path, bytes.NewReader(payload))
	if err != nil {
		return nil, &StrategyRefusal{Code: "validation_error"}
	}
	req.Header.Set(strategyReadHeader, s.readToken)
	req.Header.Set("Accept", "application/json")
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for name, values := range extra {
		req.Header[name] = values
	}
	resp, err := s.client.Do(req)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, &StrategyRefusal{Code: "timeout"}
		}
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		return nil, &StrategyRefusal{Code: "upstream_unavailable"}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, &StrategyRefusal{Code: "upstream_unavailable", Status: resp.StatusCode}
	}
	if resp.StatusCode == http.StatusOK {
		return body, nil
	}
	var refusal struct {
		Code string `json:"code"`
	}
	if json.Unmarshal(body, &refusal) == nil {
		if _, known := StrategyRefusalCodes[refusal.Code]; known {
			return nil, &StrategyRefusal{Code: refusal.Code, Status: resp.StatusCode}
		}
	}
	return nil, &StrategyRefusal{Code: "upstream_unavailable", Status: resp.StatusCode}
}
