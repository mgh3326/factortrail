package board

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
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
	symbol := r.URL.Query().Get("symbol")
	if s.holdings == nil || !holdingsOperator(r.Context()) || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	result, err := s.holdings.ReadHoldings(r.Context(), "kr")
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
			case len(out.Lines) == 0:
				out.Message = "표시할 평단선이 없습니다. " + out.Message
			}
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(out)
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
			if position.Symbol != symbol {
				continue
			}
			price, priceOK := parsePrice(position.AverageCost)
			quantity, quantityOK := parsePrice(position.Quantity)
			if !priceOK || !quantityOK || !(price > 0 && quantity > 0) || math.IsInf(price, 0) || math.IsInf(quantity, 0) {
				continue
			}
			label := fmt.Sprintf("평단 %s · %s주", grouped(trimDecimal(*position.AverageCost)),
				grouped(trimDecimal(*position.Quantity)))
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
