package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

const LatestMinuteCount = 30

type LatestStatus string

const (
	LatestOK            LatestStatus = "ok"
	LatestSessionClosed LatestStatus = "session_closed"
	LatestNoData        LatestStatus = "confirmed_no_data"
	LatestPartial       LatestStatus = "partial"
	LatestUnsupported   LatestStatus = "unsupported"
	LatestProviderError LatestStatus = "provider_error"
	LatestAuthFailure   LatestStatus = "auth_failure"
)

func (s LatestStatus) valid() bool {
	switch s {
	case LatestOK, LatestSessionClosed, LatestNoData, LatestPartial, LatestUnsupported, LatestProviderError:
		return true
	default:
		return false
	}
}

func LatestErrorStatus(err error) LatestStatus {
	var call *CallError
	if errors.As(err, &call) {
		switch call.Code {
		case ErrorCodeAuthMissing, ErrorCodeAuthInvalid:
			return LatestAuthFailure
		}
	}
	return LatestProviderError
}

func (s LatestStatus) Label() string {
	switch s {
	case LatestOK:
		return "수신 완료"
	case LatestSessionClosed:
		return "장 종료"
	case LatestNoData:
		return "데이터 없음 확인"
	case LatestPartial:
		return "부분 수신"
	case LatestUnsupported:
		return "미지원"
	case LatestAuthFailure:
		return "인증 실패"
	default:
		return "제공처 오류"
	}
}

type LatestPricePoint struct {
	Venue           string          `json:"venue"`
	Session         string          `json:"session"`
	Source          string          `json:"source"`
	MarketTime      time.Time       `json:"market_time"`
	FirstReceivedAt time.Time       `json:"first_received_at"`
	ReadAt          time.Time       `json:"read_at"`
	Price           json.RawMessage `json:"price,omitempty"`
	Close           json.RawMessage `json:"close,omitempty"`
	Open            json.RawMessage `json:"open,omitempty"`
	High            json.RawMessage `json:"high,omitempty"`
	Low             json.RawMessage `json:"low,omitempty"`
	Volume          json.RawMessage `json:"volume,omitempty"`
}

type LatestMinuteRead struct {
	State          string `json:"state"`
	RemainingRange *struct {
		From time.Time `json:"from"`
		To   time.Time `json:"to"`
	} `json:"remaining_range"`
	RequestID    json.RawMessage `json:"request_id"`
	RequestState string          `json:"request_state"`
}

type LatestMinutesResult struct {
	Key           MinuteRequestKey   `json:"key"`
	Quote         *LatestPricePoint  `json:"quote"`
	Bars          []LatestPricePoint `json:"bars"`
	QuoteStatus   LatestStatus       `json:"quote_status"`
	BarsStatus    LatestStatus       `json:"bars_status"`
	MinuteRead    LatestMinuteRead   `json:"minute_read"`
	ProviderCalls int                `json:"provider_calls"`
}

func validLatestKey(key MinuteRequestKey) bool {
	if key.Market == "us" && key.Session == "US_DAY" {
		key.Session = "US_REGULAR"
	}
	return validMinuteRequestKey(key)
}

// Latest reads one venue/session through AT's machine-token minute API.
func (m *MinuteRequests) Latest(ctx context.Context, key MinuteRequestKey) (LatestMinutesResult, error) {
	var result LatestMinutesResult
	if !validLatestKey(key) {
		return result, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{"market": {key.Market}, "symbol": {key.Symbol}, "venue": {key.Venue}, "session": {key.Session}, "minutes": {strconv.Itoa(LatestMinuteCount)}}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, m.base+"/trading/api/research-minutes/latest?"+query.Encode(), nil)
	if err != nil {
		return result, &CallError{Code: ErrorCodeValidationError}
	}
	req.Header.Set(minuteRequestHeader, m.token)
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return result, &CallError{Code: ErrorCodeUpstreamUnavailable}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return result, statusError(resp.StatusCode, nil)
	}
	const limit = 256 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &result) != nil ||
		!result.QuoteStatus.valid() || !result.BarsStatus.valid() || len(result.Bars) > LatestMinuteCount ||
		(result.MinuteRead.State != "complete" && result.MinuteRead.State != "partial") ||
		(result.Key != (MinuteRequestKey{}) && result.Key != key) {
		return LatestMinutesResult{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	matches := func(point LatestPricePoint) bool {
		return point.Venue == key.Venue && point.Session == key.Session
	}
	if result.Quote != nil && !matches(*result.Quote) {
		return LatestMinutesResult{}, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	for _, bar := range result.Bars {
		if !matches(bar) {
			return LatestMinutesResult{}, &CallError{Code: ErrorCodeSchemaMismatch}
		}
	}
	result.Key = key
	return result, nil
}
