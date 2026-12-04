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
	"time"
)

const latestContextPath = "/trading/api/research-minutes/latest-context"

// LatestContextPart is one independently-confirmed research-data section.
type LatestContextPart struct {
	Status     string           `json:"status"`
	Items      []map[string]any `json:"items"`
	ErrorClass string           `json:"error_class"`
}

// LatestResearchContext is the read-only symbol context returned by AT.
type LatestResearchContext struct {
	Market        string            `json:"market"`
	Symbol        string            `json:"symbol"`
	ReadAt        time.Time         `json:"read_at"`
	News          LatestContextPart `json:"news"`
	Disclosures   LatestContextPart `json:"disclosures"`
	Calendar      LatestContextPart `json:"calendar_events"`
	InvestorFlows LatestContextPart `json:"investor_flows"`
	ProviderCalls int               `json:"provider_calls"`
}

// LatestContext reads current news, disclosures, calendar events and symbol
// flows through the research-minutes machine-token endpoint.
func (m *MinuteRequests) LatestContext(ctx context.Context, market, symbol string) (LatestResearchContext, error) {
	var result LatestResearchContext
	if market != "kr" && market != "us" || !ValidSymbol(symbol) {
		return result, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{"market": {market}, "symbol": {symbol}}
	target := m.base + latestContextPath + "?" + query.Encode()
	callCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, target, nil)
	if err != nil {
		return result, &CallError{Code: ErrorCodeValidationError}
	}
	req.Header.Set(minuteRequestHeader, m.token)
	req.Header.Set("Accept", "application/json")
	resp, err := m.client.Do(req)
	if err != nil {
		return result, transportError(callCtx, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, DefaultMaxResponseBytes+1))
	if err != nil {
		return result, transportError(callCtx, err)
	}
	if int64(len(body)) > DefaultMaxResponseBytes {
		return result, &CallError{Code: ErrorCodeUpstreamUnavailable, Status: resp.StatusCode}
	}
	if resp.StatusCode != http.StatusOK {
		return result, statusError(resp.StatusCode, body)
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil {
		return result, &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return result, fmt.Errorf("latest context response has trailing data")
	}
	if result.Market != market || result.Symbol != symbol {
		return result, &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	return result, nil
}
