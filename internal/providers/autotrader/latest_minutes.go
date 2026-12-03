package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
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
	Value           json.RawMessage `json:"value,omitempty"`
}

type LatestMinuteRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

type LatestMinuteRead struct {
	State          string             `json:"state"`
	RemainingRange *LatestMinuteRange `json:"remaining_range"`
	RequestID      json.RawMessage    `json:"request_id"`
	RequestState   string             `json:"request_state"`
}

type LatestMinutesResult struct {
	ReadAt        time.Time          `json:"read_at"`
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

type latestWireResponse struct {
	Key    MinuteRequestKey `json:"key"`
	ReadAt time.Time        `json:"read_at"`
	Quote  struct {
		LatestPricePoint
		Status LatestStatus `json:"status"`
	} `json:"quote"`
	MinuteRead struct {
		Status         LatestStatus       `json:"status"`
		State          string             `json:"state"`
		Bars           []LatestPricePoint `json:"bars"`
		RemainingStart *time.Time         `json:"remaining_start"`
		RemainingEnd   *time.Time         `json:"remaining_end"`
		RequestID      json.RawMessage    `json:"request_id"`
		RequestState   string             `json:"request_state"`
	} `json:"minute_read"`
	ProviderCalls int `json:"provider_calls"`
}

// Latest reads one venue/session through AT's machine-token minute API.
func (m *MinuteRequests) Latest(ctx context.Context, key MinuteRequestKey) (LatestMinutesResult, error) {
	var result LatestMinutesResult
	key.Symbol = strings.ToUpper(strings.TrimSpace(key.Symbol))
	if key.Market == "kr" {
		if key.Venue == "NXT" {
			key.Venue = "NTX"
		}
		if len(key.Symbol) > 0 && len(key.Symbol) < 6 && strings.Trim(key.Symbol, "0123456789") == "" {
			key.Symbol = strings.Repeat("0", 6-len(key.Symbol)) + key.Symbol
		}
	}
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
	if resp.StatusCode == http.StatusForbidden {
		return result, &CallError{Code: ErrorCodeAuthInvalid, Status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		return result, statusError(resp.StatusCode, nil)
	}
	const limit = 256 * 1024
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	var wire latestWireResponse
	if err != nil || len(body) > limit || json.Unmarshal(body, &wire) != nil ||
		wire.Key != key || wire.ReadAt.IsZero() ||
		!wire.Quote.Status.valid() || !wire.MinuteRead.Status.valid() ||
		len(wire.MinuteRead.Bars) > LatestMinuteCount {
		return result, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	minutes := wire.MinuteRead
	switch minutes.State {
	case "complete", "partial":
	case "":
		if minutes.Status == LatestOK || minutes.Status == LatestPartial {
			return result, &CallError{Code: ErrorCodeSchemaMismatch}
		}
	default:
		return result, &CallError{Code: ErrorCodeSchemaMismatch}
	}
	project := func(point *LatestPricePoint) {
		point.Venue, point.Session, point.ReadAt = key.Venue, key.Session, wire.ReadAt
	}
	for i := range minutes.Bars {
		project(&minutes.Bars[i])
	}
	result = LatestMinutesResult{
		Key: key, ReadAt: wire.ReadAt, QuoteStatus: wire.Quote.Status, BarsStatus: minutes.Status,
		Bars: minutes.Bars, ProviderCalls: wire.ProviderCalls,
		MinuteRead: LatestMinuteRead{State: minutes.State, RequestID: minutes.RequestID, RequestState: minutes.RequestState},
	}
	if len(wire.Quote.Price) > 0 && string(wire.Quote.Price) != "null" {
		project(&wire.Quote.LatestPricePoint)
		result.Quote = &wire.Quote.LatestPricePoint
	}
	if minutes.RemainingStart != nil && minutes.RemainingEnd != nil {
		result.MinuteRead.RemainingRange = &LatestMinuteRange{From: *minutes.RemainingStart, To: *minutes.RemainingEnd}
	}
	return result, nil
}
