package mcp

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type holdingsInput struct {
	Market string `json:"market,omitempty"`
	Symbol string `json:"symbol,omitempty"`
}

type holdingsOutput struct {
	autotrader.Holdings
	Note string `json:"note"`
}

func registerHoldings(s *gmcp.Server, reader autotrader.HoldingsReader) {
	closed := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "holdings",
		Description: "브로커 계좌별 보유 종목과 평단을 조회합니다.",
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &closed},
		InputSchema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"market": {Type: "string", Enum: []any{"kr", "us", "crypto"}, Default: []byte(`"kr"`)},
				"symbol": {Type: "string", Description: "조회할 종목 코드. 생략하면 모든 종목을 반환합니다."},
			},
			AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
		},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in holdingsInput) (*gmcp.CallToolResult, holdingsOutput, error) {
		if in.Symbol != "" && !autotrader.ValidSymbol(in.Symbol) {
			return nil, holdingsOutput{}, errors.New("종목 코드가 올바르지 않습니다.")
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
		note := "read_at은 AT 조회 시각이며 이후 거래는 반영되지 않습니다. cache_age_seconds는 AT 캐시 경과 시간이며 average_cost는 브로커가 제공한 평단입니다. status가 error인 계좌는 조회할 수 없습니다."
		if len(result.Accounts) == 0 {
			note += fmt.Sprintf(" %s 시장에 조회된 계좌가 없습니다.", market)
		}
		if in.Symbol != "" {
			for i := range result.Accounts {
				account := &result.Accounts[i]
				if account.Status == "ok" {
					account.Positions = slices.DeleteFunc(account.Positions, func(row autotrader.HoldingPosition) bool {
						return row.Symbol != in.Symbol
					})
				}
			}
		}
		return nil, holdingsOutput{Holdings: result, Note: note}, nil
	})
}
