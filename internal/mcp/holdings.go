package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type holdingsInput struct {
	Market string  `json:"market,omitempty"`
	Symbol *string `json:"symbol,omitempty"`
}

type holdingsReadTime struct {
	ReadAt          time.Time `json:"read_at"`
	CacheAgeSeconds *float64  `json:"cache_age_seconds"`
}

type holdingsAccountOutput struct {
	autotrader.HoldingAccount
	holdingsReadTime
}

type holdingsOutput struct {
	holdingsReadTime
	Market   string                  `json:"market"`
	Accounts []holdingsAccountOutput `json:"accounts"`
	Skipped  int                     `json:"skipped"`
	Note     string                  `json:"note"`
}

func registerHoldings(s *gmcp.Server, reader autotrader.HoldingsReader) {
	closed := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "holdings",
		Description: "계좌별 보유 종목과 평단을 조회합니다.",
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed},
		InputSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"market": {Type: "string", Enum: []any{"kr", "us", "crypto", "crypto_futures"}, Default: []byte(`"kr"`)},
				"symbol": {Type: "string", Description: "조회할 종목 코드. 생략하면 모든 종목을 반환합니다."},
			},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in holdingsInput) (*gmcp.CallToolResult, holdingsOutput, error) {
		var symbol string
		if in.Symbol != nil {
			symbol = *in.Symbol
			if !autotrader.ValidSymbol(symbol) || strings.TrimSpace(symbol) == "" {
				return nil, holdingsOutput{}, errors.New("종목 코드가 올바르지 않습니다.")
			}
		}
		if reader == nil {
			return nil, holdingsOutput{}, errors.New("보유 종목 조회가 설정되지 않았습니다.")
		}
		market := in.Market
		if market == "" {
			market = "kr"
		}
		result, err := reader.ReadHoldings(ctx, market)
		if err != nil {
			var callErr *autotrader.CallError
			if errors.As(err, &callErr) && callErr.Code == autotrader.ErrorCodeFeatureOff {
				return nil, holdingsOutput{}, errors.New("AT의 보유 종목 조회 기능이 꺼져 있습니다.")
			}
			return nil, holdingsOutput{}, errors.New("보유 종목을 조회하지 못했습니다.")
		}
		note := "read_at은 AT 조회 시각이며 이후 거래는 반영되지 않습니다. cache_age_seconds는 AT 캐시 경과 시간이며 average_cost는 해당 출처의 평단입니다. source가 manual이면 수동 기록입니다. status가 error인 계좌는 보유 내역을 조회할 수 없습니다. error_class가 price_unavailable이면 현재가를 조회하지 못했습니다."
		if result.CacheAgeSeconds == nil {
			note += " 캐시 경과 시간은 알 수 없습니다(unknown)."
		}
		if len(result.Accounts) == 0 {
			note += fmt.Sprintf(" %s 시장에 조회된 계좌가 없습니다.", market)
		}
		readTime := holdingsReadTime{ReadAt: result.ReadAt, CacheAgeSeconds: result.CacheAgeSeconds}
		out := holdingsOutput{
			holdingsReadTime: readTime,
			Market:           result.Market, Accounts: make([]holdingsAccountOutput, 0, len(result.Accounts)),
			Skipped: result.Skipped, Note: note,
		}
		symbol = autotrader.NormalizeResearchSymbol(market, symbol)
		if market == "crypto" && symbol != "" && !strings.Contains(symbol, "-") {
			symbol = "KRW-" + symbol
		}
		for _, account := range result.Accounts {
			if symbol != "" && account.Status == "ok" {
				account.Positions = slices.DeleteFunc(account.Positions, func(row autotrader.HoldingPosition) bool {
					return row.Symbol != symbol
				})
			}
			out.Accounts = append(out.Accounts, holdingsAccountOutput{HoldingAccount: account, holdingsReadTime: readTime})
		}
		return nil, out, nil
	})
}
