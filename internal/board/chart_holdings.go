package board

import (
	"context"
	"fmt"
	"math"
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

func (s server) holdingLines(ctx context.Context, symbol string, now time.Time) []chartHoldingLine {
	identity, ok := auth.IdentityFrom(ctx)
	if !ok || identity.Email == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	result, err := s.holdings.ReadHoldings(ctx, "kr")
	if err != nil {
		return nil
	}
	readAt := result.ReadAt.In(kst)
	layout := "15:04"
	if readAt.Year() != now.In(kst).Year() || readAt.YearDay() != now.In(kst).YearDay() {
		layout = "2006-01-02 15:04"
	}
	var lines []chartHoldingLine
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
			label := fmt.Sprintf("평단 %s · %s주 · %s 기준", grouped(trimDecimal(*position.AverageCost)),
				grouped(trimDecimal(*position.Quantity)), readAt.Format(layout))
			if len(result.Accounts) > 1 {
				label += " · " + account.Label
			}
			lines = append(lines, chartHoldingLine{Price: price, Label: label})
		}
	}
	return lines
}
