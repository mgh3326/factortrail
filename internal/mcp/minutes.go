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
		Description: "Latest quote and up to 30 closed one-minute bars for one kr or us symbol on one venue and session. It reads the latest-price API, not stored history; use get_bars for past dates. quote_status and bars_status are reported separately as ok, partial, session_closed, confirmed_no_data, unsupported or provider_error. When the bars are partial, minute_read gives the remaining range and the state of the request for it.",
		InputSchema: closedSchema([]string{"market", "symbol", "venue", "session"}, map[string]*jsonschema.Schema{
			"market": strProp("kr or us"), "symbol": strProp("Symbol"),
			"venue":   strProp("kr: KRX or NTX. us: NASD, NYSE or AMEX."),
			"session": strProp("KRX: KRX_REGULAR or KRX_AFTER. NTX: NXT_PRE, NXT_OVERLAP or NXT_POST. us venues: US_PRE, US_REGULAR, US_POST or US_DAY."),
		}),
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in autotrader.MinuteRequestKey) (*gmcp.CallToolResult, any, error) {
		if client == nil {
			return nil, nil, errors.New("latest prices are not configured")
		}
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
		Description: "Stored one-minute bars for one kr or us symbol over a date range of at most 366 days, split by what had been received at a cutoff. data holds bars received by the cutoff and not revised after it. restored holds bars received or revised after the cutoff, with their current values. unproven_count counts bars with no receipt time. Bars that had not closed by the cutoff are left out. The split is applied to each stored page, so a short or empty page can still carry a next_cursor. Use get_bars for bars without a cutoff.",
		InputSchema: closedSchema([]string{"market", "symbol", "from", "to", "cutoff"}, map[string]*jsonschema.Schema{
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
