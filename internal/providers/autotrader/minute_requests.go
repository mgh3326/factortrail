package autotrader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const (
	minuteRequestsPath  = "/trading/api/research-minutes/requests"
	minuteRequestHeader = "X-Research-Minutes-Ingest-Token"
)

// MinuteRequestKey names one venue-bound request for the current market session.
type MinuteRequestKey struct {
	Market  string `json:"market"`
	Symbol  string `json:"symbol"`
	Venue   string `json:"venue"`
	Session string `json:"session"`
}

// MinuteRequestStatus is the endpoint's current state for one request key.
type MinuteRequestStatus struct {
	Key          MinuteRequestKey `json:"key"`
	State        string           `json:"state"`
	FirstBarTime *time.Time       `json:"first_bar_time"`
	LastBarTime  *time.Time       `json:"last_bar_time"`
}

// MinuteRequests calls AT's token-gated, idempotent minute-gap request API.
type MinuteRequests struct {
	base, token string
	client      *http.Client
}

func NewMinuteRequests(base, token string) (*MinuteRequests, error) {
	origin, err := parseBaseURL(base)
	if err != nil {
		return nil, errors.New("invalid FACTORTRAIL_SCORING_BASE_URL")
	}
	u, _ := url.Parse(origin)
	if u.Path != "" || strings.Contains(base, "#") {
		return nil, errors.New("FACTORTRAIL_SCORING_BASE_URL must be an origin")
	}
	if len(token) == 0 || len(token) > maxTokenFileBytes || strings.IndexFunc(token, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 {
		return nil, errors.New("invalid FACTORTRAIL_RESEARCH_MINUTES_REQUEST_TOKEN")
	}
	return &MinuteRequests{base: origin, token: token, client: readHTTPClient(nil)}, nil
}

func validMinuteRequestKey(key MinuteRequestKey) bool {
	if key.Market != "kr" && key.Market != "us" || !ValidSymbol(key.Symbol) {
		return false
	}
	switch key.Venue {
	case "KRX":
		return key.Market == "kr" && (key.Session == "KRX_REGULAR" || key.Session == "KRX_AFTER")
	case "NTX":
		return key.Market == "kr" && (key.Session == "NXT_PRE" || key.Session == "NXT_OVERLAP" || key.Session == "NXT_POST")
	case "NASD", "NYSE", "AMEX":
		return key.Market == "us" && (key.Session == "US_PRE" || key.Session == "US_REGULAR" || key.Session == "US_POST")
	default:
		return false
	}
}

func (m *MinuteRequests) Submit(ctx context.Context, key MinuteRequestKey) (MinuteRequestStatus, error) {
	return m.call(ctx, http.MethodPost, key)
}

func (m *MinuteRequests) Status(ctx context.Context, key MinuteRequestKey) (MinuteRequestStatus, error) {
	return m.call(ctx, http.MethodGet, key)
}

func (m *MinuteRequests) call(ctx context.Context, method string, key MinuteRequestKey) (MinuteRequestStatus, error) {
	var status MinuteRequestStatus
	if !validMinuteRequestKey(key) {
		return status, &CallError{Code: ErrorCodeValidationError}
	}
	var body []byte
	if method == http.MethodPost {
		var err error
		body, err = json.Marshal(key)
		if err != nil {
			return status, &CallError{Code: ErrorCodeValidationError}
		}
	}
	query := url.Values{}
	if method == http.MethodGet {
		query.Set("market", key.Market)
		query.Set("symbol", key.Symbol)
		query.Set("venue", key.Venue)
		query.Set("session", key.Session)
	}
	target := m.base + minuteRequestsPath
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, method, target, bytes.NewReader(body))
	if err != nil {
		return status, &CallError{Code: ErrorCodeValidationError}
	}
	req.Header.Set(minuteRequestHeader, m.token)
	req.Header.Set("Accept", "application/json")
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return status, &CallError{Code: ErrorCodeUpstreamUnavailable}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return status, &CallError{Code: ErrorCodeUpstreamUnavailable, Status: resp.StatusCode}
	}
	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, 16*1024+1))
	if err != nil || len(responseBody) > 16*1024 {
		return status, &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	if err := json.Unmarshal(responseBody, &status); err != nil {
		return status, &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	if status.Key != key || !validMinuteRequestState(status.State) {
		return status, fmt.Errorf("%w", &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode})
	}
	return status, nil
}

func validMinuteRequestState(state string) bool {
	switch state {
	case "queued", "collecting", "filled", "unsupported", "expired":
		return true
	default:
		return false
	}
}
