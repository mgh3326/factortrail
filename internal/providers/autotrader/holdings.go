package autotrader

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

// holdingDecimal matches the Python format(Decimal, "f") form AT writes for numeric fields.
var holdingDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func validHoldingDecimal(s *string) bool {
	return s == nil || holdingDecimal.MatchString(*s)
}

const (
	holdingsTimeout     = 25 * time.Second
	HoldingSourceManual = "manual"
	HoldingSourceBroker = "broker"
)

// HoldingsReader is shared by the retro tool and the KR chart.
type HoldingsReader interface {
	ReadHoldings(context.Context, string) (Holdings, error)
}

type Holdings struct {
	Market          string           `json:"market"`
	ReadAt          time.Time        `json:"read_at"`
	CacheAgeSeconds *float64         `json:"cache_age_seconds"`
	Accounts        []HoldingAccount `json:"accounts"`
	Skipped         int              `json:"skipped"`
}

type HoldingAccount struct {
	Source     string            `json:"source"`
	Label      string            `json:"label"`
	Status     string            `json:"status"`
	ErrorClass string            `json:"error_class,omitempty"`
	Positions  []HoldingPosition `json:"positions"`
}

type HoldingPosition struct {
	Symbol           string  `json:"symbol"`
	Side             *string `json:"side"`
	Name             *string `json:"name"`
	Quantity         *string `json:"quantity"`
	AverageCost      *string `json:"average_cost"`
	CurrentPrice     *string `json:"current_price"`
	EvaluationAmount *string `json:"evaluation_amount"`
	ProfitLoss       *string `json:"profit_loss"`
	ProfitRate       *string `json:"profit_rate"`
	Currency         *string `json:"currency"`
	PriceAsOf        *string `json:"price_as_of"`
}

func (p *Provider) ReadHoldings(ctx context.Context, market string) (Holdings, error) {
	switch market {
	case "kr", "us", "crypto", "crypto_futures":
	default:
		return Holdings{}, &CallError{Code: ErrorCodeValidationError}
	}
	base, err := url.Parse(p.client.Server)
	if err != nil {
		return Holdings{}, &CallError{Code: ErrorCodeUpstreamUnavailable}
	}
	target := base.ResolveReference(&url.URL{
		Path: "/trading/api/holdings", RawQuery: url.Values{"market": {market}}.Encode(),
	})
	body, err := readResponse(ctx, holdingsTimeout, p.maxBody, func(ctx context.Context) (*http.Response, error) {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
		if err != nil {
			return nil, err
		}
		if err := p.client.applyEditors(ctx, req, nil); err != nil {
			return nil, err
		}
		return p.client.Client.Do(req)
	})
	if err != nil {
		return Holdings{}, err
	}
	return decodeHoldings(body, market)
}

func decodeHoldings(body []byte, market string) (Holdings, error) {
	// Read AT account labels only to classify provenance. Never return the raw label.
	var payload struct {
		Market          string    `json:"market"`
		ReadAt          time.Time `json:"read_at"`
		CacheAgeSeconds *float64  `json:"cache_age_seconds"`
		Accounts        []struct {
			Account    string            `json:"account"`
			Status     string            `json:"status"`
			ErrorClass string            `json:"error_class"`
			Positions  []json.RawMessage `json:"positions"`
		} `json:"accounts"`
	}
	schemaError := &CallError{Code: ErrorCodeSchemaMismatch, Status: http.StatusOK}
	if err := json.Unmarshal(body, &payload); err != nil || payload.Market != market ||
		payload.ReadAt.IsZero() || payload.Accounts == nil ||
		(payload.CacheAgeSeconds != nil && *payload.CacheAgeSeconds < 0) {
		return Holdings{}, schemaError
	}
	result := Holdings{
		Market: market, ReadAt: payload.ReadAt, CacheAgeSeconds: payload.CacheAgeSeconds,
		Accounts: make([]HoldingAccount, 0, len(payload.Accounts)),
	}
	for i, row := range payload.Accounts {
		account := HoldingAccount{
			Label: fmt.Sprintf("계좌 %d", i+1), Status: row.Status, Source: holdingSource(row.Account),
		}
		// AT can flag quote enrichment at account level while the balances are usable.
		// A balance failure takes precedence and never exposes any attached rows.
		if row.Status == "error" {
			account.ErrorClass = row.ErrorClass
			if row.ErrorClass == "price_unavailable" && len(row.Positions) > 0 {
				account.Status = "ok"
			}
		}
		switch account.Status {
		case "error":
		case "ok":
			if row.Positions == nil {
				return Holdings{}, schemaError
			}
			account.Positions = make([]HoldingPosition, 0, len(row.Positions))
			for _, raw := range row.Positions {
				var position struct {
					HoldingPosition
					Quantity json.RawMessage `json:"quantity"`
				}
				if err := json.Unmarshal(raw, &position); err != nil || strings.TrimSpace(position.Symbol) == "" ||
					len(position.Quantity) == 0 || json.Unmarshal(position.Quantity, &position.HoldingPosition.Quantity) != nil ||
					!validHoldingDecimal(position.HoldingPosition.Quantity) ||
					!validHoldingDecimal(position.AverageCost) || !validHoldingDecimal(position.CurrentPrice) ||
					!validHoldingDecimal(position.EvaluationAmount) || !validHoldingDecimal(position.ProfitLoss) ||
					!validHoldingDecimal(position.ProfitRate) {
					result.Skipped++
					continue
				}
				account.Positions = append(account.Positions, position.HoldingPosition)
			}
		default:
			return Holdings{}, schemaError
		}
		result.Accounts = append(result.Accounts, account)
	}
	return result, nil
}

func holdingSource(account string) string {
	switch account {
	case "kis_live", "toss_live", "upbit":
		return HoldingSourceBroker
	case "manual":
		return HoldingSourceManual
	default:
		return "unknown"
	}
}
