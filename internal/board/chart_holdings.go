package board

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func WithHoldings(reader autotrader.HoldingsReader) Option {
	return func(s *server) { s.holdings = reader }
}

type chartHoldingLine struct {
	Price float64 `json:"price"`
	Label string  `json:"label"`
}

type chartHoldingsResponse struct {
	Lines   []chartHoldingLine `json:"lines"`
	State   string             `json:"state"`
	Message string             `json:"message"`
}

func holdingsOperator(ctx context.Context) bool {
	identity, ok := auth.IdentityFrom(ctx)
	return ok && identity.Email != ""
}

func (s server) symbolChartHoldings(w http.ResponseWriter, r *http.Request) {
	market := chartHoldingsMarket(r.URL.Query().Get("market"), r.URL.Query().Get("product"))
	symbol := r.URL.Query().Get("symbol")
	if s.holdings == nil || market == "" || !holdingsOperator(r.Context()) || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	result, err := s.holdings.ReadHoldings(r.Context(), market)
	out := chartHoldingsResponse{
		Lines: []chartHoldingLine{}, State: "unavailable", Message: "보유 내역을 조회할 수 없습니다.",
	}
	if err == nil {
		failed := 0
		for _, account := range result.Accounts {
			if account.Status != "ok" {
				failed++
			}
		}
		if failed == 0 || failed < len(result.Accounts) {
			out.Lines = holdingLines(result, symbol)
			out.State = "complete"
			out.Message = holdingsFreshness(result, nowFunc())
			switch {
			case failed > 0 || result.Skipped > 0:
				out.State = "partial"
				out.Message = "일부 보유 내역을 확인할 수 없습니다. " + out.Message
			case hasUnplottableHolding(result, symbol):
				out.State = "partial"
				out.Message = "보유 내역에 평단선으로 표시할 수 없는 항목이 있습니다. " + out.Message
			case len(out.Lines) == 0:
				out.Message = "표시할 평단선이 없습니다. " + out.Message
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(out)
}

func chartHoldingsMarket(market, product string) string {
	if market == "" {
		market = "kr" // Keep already-open KR chart tabs working through a rolling deploy.
	}
	product = normalizeChartProduct(market, product)
	switch market {
	case "kr":
		return "kr"
	case "us":
		return "us"
	case "upbit":
		return "crypto"
	case "binance":
		if product == "futures" {
			return "crypto_futures"
		}
		return "crypto"
	default:
		return ""
	}
}

func normalizeChartProduct(market, product string) string {
	if market == "binance" && product == "futures" {
		return "futures"
	}
	return ""
}

func chartHoldingsURL(market, product, symbol string, sessions ...string) string {
	query := url.Values{"market": {market}, "symbol": {symbol}}
	if product = normalizeChartProduct(market, product); product != "" {
		query.Set("product", product)
	}
	if len(sessions) > 0 {
		if session := chartSessionQueryValue(market, "", sessions[0]); session != "" {
			query.Set("session", session)
		}
	}
	return "/symbol/chart/holdings?" + query.Encode()
}

func hasUnplottableHolding(result autotrader.Holdings, symbol string) bool {
	for _, account := range result.Accounts {
		if account.Status != "ok" {
			continue
		}
		for _, position := range account.Positions {
			if holdingSymbolMatches(result.Market, position.Symbol, symbol) {
				price, priceOK := parsePrice(position.AverageCost)
				quantity, quantityOK := parsePrice(position.Quantity)
				if !priceOK || !quantityOK || !(price > 0 && quantity > 0) || math.IsInf(price, 0) || math.IsInf(quantity, 0) {
					return true
				}
			}
		}
	}
	return false
}

func holdingsFreshness(result autotrader.Holdings, now time.Time) string {
	readAt := result.ReadAt.In(kst)
	layout := "15:04"
	if readAt.Year() != now.In(kst).Year() || readAt.YearDay() != now.In(kst).YearDay() {
		layout = "2006-01-02 15:04"
	}
	cacheAge := "캐시 경과 시간 알 수 없음"
	if result.CacheAgeSeconds != nil {
		cacheAge = fmt.Sprintf("캐시 경과 %.1f초", *result.CacheAgeSeconds)
	}
	return readAt.Format(layout) + " 조회 · " + cacheAge
}

func holdingLines(result autotrader.Holdings, symbol string) []chartHoldingLine {
	lines := []chartHoldingLine{}
	for _, account := range result.Accounts {
		if account.Status != "ok" {
			continue
		}
		for _, position := range account.Positions {
			if !holdingSymbolMatches(result.Market, position.Symbol, symbol) {
				continue
			}
			price, priceOK := parsePrice(position.AverageCost)
			quantity, quantityOK := parsePrice(position.Quantity)
			if !priceOK || !quantityOK || !(price > 0 && quantity > 0) || math.IsInf(price, 0) || math.IsInf(quantity, 0) {
				continue
			}
			label := fmt.Sprintf("평단 %s · %s주", grouped(trimDecimal(*position.AverageCost)),
				grouped(trimDecimal(*position.Quantity)))
			if result.Market == "crypto_futures" && position.Side != nil {
				side := map[string]string{"long": "롱", "short": "숏"}[*position.Side]
				if side != "" {
					label += " · " + side
				}
			}
			if len(result.Accounts) > 1 {
				label += " · " + account.Label
			}
			if account.Source == autotrader.HoldingSourceManual {
				label += " · 수동 기록"
			}
			lines = append(lines, chartHoldingLine{Price: price, Label: label})
		}
	}
	return lines
}

func holdingSymbolMatches(market, position, chart string) bool {
	position = autotrader.NormalizeResearchSymbol(market, position)
	chart = autotrader.NormalizeResearchSymbol(market, chart)
	if market == "us" {
		return strings.EqualFold(strings.ReplaceAll(position, "-", "."), strings.ReplaceAll(chart, "-", "."))
	}
	return position == chart
}
