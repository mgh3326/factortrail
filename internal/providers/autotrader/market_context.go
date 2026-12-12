package autotrader

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

const marketContextPath = "/trading/api/research-minutes/market-context"

// MarketContextTimeout is above AT's own 20 second request deadline.
const MarketContextTimeout = 30 * time.Second

// MarketContextPart is one part of AT's point-in-time market context (hk 8849).
// Status is ok, fetched, backfilled, not_available or unsupported. Items carry
// event_time, known_at and backfilled per item.
type MarketContextPart struct {
	Status        string           `json:"status"`
	Reason        string           `json:"reason"`
	ErrorClass    string           `json:"error_class"`
	Backfilled    bool             `json:"backfilled"`
	Source        any              `json:"source"`
	BasisTime     any              `json:"basis_time"`
	Items         []map[string]any `json:"items"`
	ProviderCalls int              `json:"provider_calls"`
}

// MarketContext is AT's answer for one market, symbol and as_of.
type MarketContext struct {
	Market             string            `json:"market"`
	Symbol             string            `json:"symbol"`
	AsOf               time.Time         `json:"as_of"`
	ReadAt             time.Time         `json:"read_at"`
	Live               bool              `json:"live"`
	FundingRate        MarketContextPart `json:"funding_rate"`
	OpenInterest       MarketContextPart `json:"open_interest"`
	SymbolInvestorFlow MarketContextPart `json:"symbol_investor_flow"`
	MarketInvestorFlow MarketContextPart `json:"market_investor_flow"`
	ProgramTrading     MarketContextPart `json:"program_trading"`
	ShortCredit        MarketContextPart `json:"short_credit"`
	ProviderCalls      int               `json:"provider_calls"`
}

// MarketContext reads the stored-first, fetch-once context for market (kr or
// crypto) and symbol as of asOf through the research-minutes machine-token
// endpoint.
func (m *MinuteRequests) MarketContext(ctx context.Context, market, symbol string, asOf time.Time) (MarketContext, error) {
	var result MarketContext
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	if market != "kr" && market != "crypto" || symbol == "" || len(symbol) > 20 || asOf.IsZero() {
		return result, &CallError{Code: ErrorCodeValidationError}
	}
	query := url.Values{"market": {market}, "symbol": {symbol}, "as_of": {asOf.UTC().Format(time.RFC3339)}}
	callCtx, cancel := context.WithTimeout(ctx, MarketContextTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(callCtx, http.MethodGet, m.base+marketContextPath+"?"+query.Encode(), nil)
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
		return result, &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	if result.Market != market {
		return result, &CallError{Code: ErrorCodeSchemaMismatch, Status: resp.StatusCode}
	}
	return result, nil
}
