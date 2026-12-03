package mcp

import (
	"context"
	"errors"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func registerLatestSymbol(s *gmcp.Server, client *autotrader.MinuteRequests) {
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "latest_symbol",
		Description: "Fetch a quote and the last 30 closed one-minute bars for one venue and session, with partial coverage and request status.",
		InputSchema: objectSchema([]string{"market", "symbol", "venue", "session"}, map[string]*jsonschema.Schema{
			"market": strProp("kr or us"), "symbol": strProp("Symbol"),
			"venue": strProp("AT listing venue"), "session": strProp("AT session segment"),
		}),
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in autotrader.MinuteRequestKey) (*gmcp.CallToolResult, any, error) {
		result, err := client.Latest(ctx, in)
		if err != nil {
			return nil, nil, minuteToolError(err)
		}
		return nil, result, nil
	})
}

type retrospectiveMinutesIn struct {
	Symbol string  `json:"symbol"`
	Market string  `json:"market"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Cutoff string  `json:"cutoff"`
	Cursor *string `json:"cursor,omitempty"`
}

func registerRetrospectiveMinutes(s *gmcp.Server, reader Retro) {
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "retro_symbol_minutes",
		Description: "Read stored closed minute bars as of a receipt cutoff. Later reconstructions appear under restored.",
		InputSchema: objectSchema([]string{"market", "symbol", "from", "to", "cutoff"}, map[string]*jsonschema.Schema{
			"market": strProp("kr or us"), "symbol": strProp("Symbol"),
			"from": dateProp("First date"), "to": dateProp("Last date"),
			"cutoff": strProp("RFC3339 receipt cutoff"), "cursor": cursorProp(),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in retrospectiveMinutesIn) (*gmcp.CallToolResult, any, error) {
		if reader == nil {
			return nil, nil, errNoUpstream
		}
		from, err := parseDate("from", in.From)
		if err != nil {
			return nil, nil, err
		}
		to, err := parseDate("to", in.To)
		if err != nil {
			return nil, nil, err
		}
		cutoff, err := time.Parse(time.RFC3339, in.Cutoff)
		if err != nil {
			return nil, nil, errors.New("cutoff must be RFC3339")
		}
		if (in.Market != "kr" && in.Market != "us") || !autotrader.ValidSymbol(in.Symbol) {
			return nil, nil, errors.New("invalid market or symbol")
		}
		market := autotrader.GetBarsParamsMarket(in.Market)
		view, err := autotrader.ReadRetrospectiveMinutes(ctx, reader, autotrader.GetBarsParams{
			Market: &market, Symbol: in.Symbol, Tf: "1m", From: from, To: to, Cursor: in.Cursor,
		}, time.Time{}, cutoff)
		if err != nil {
			return nil, nil, minuteToolError(err)
		}
		return nil, view, nil
	})
}

func minuteToolError(err error) error {
	var call *autotrader.CallError
	if errors.As(err, &call) && call.Code == autotrader.ErrorCodeValidationError {
		return err
	}
	status := autotrader.LatestErrorStatus(err)
	return errors.New(string(status) + " · " + status.Label())
}
