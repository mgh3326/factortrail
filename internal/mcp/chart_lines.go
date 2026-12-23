package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// LineStore is the Factortrail-owned set of operator chart lines (hk 8843). The
// three line tools are listed only when Options.Lines is set, which happens
// only when FACTORTRAIL_PREDICTIONS_POSTGRES_DSN is: the lines live in the same
// schema and pool as the predictions.
type LineStore interface {
	InsertLine(context.Context, predictions.Line) (predictions.LineRow, error)
	ListLines(context.Context, predictions.LineFilter) ([]predictions.LineRow, error)
	RetireLine(context.Context, int64) (predictions.LineRow, error)
}

// codeNotFound and codeAlreadyRetired are the closed codes of chart_line_retire,
// beside the codes of the prediction tools.
const (
	codeNotFound       = "not_found"
	codeAlreadyRetired = "already_retired"
)

func lineStoreError(err error) error {
	var rejected *predictions.Rejected
	switch {
	case errors.As(err, &rejected):
		return toolErr(codeRejected, strings.TrimPrefix(rejected.Constraint, "chart_lines_"))
	case errors.Is(err, predictions.ErrInvalid):
		return toolErr(codeInvalidArgument, strings.TrimPrefix(err.Error(), predictions.ErrInvalid.Error()+": "))
	case errors.Is(err, predictions.ErrLineNotFound):
		return toolErr(codeNotFound, "no such line")
	case errors.Is(err, predictions.ErrLineRetired):
		return toolErr(codeAlreadyRetired, "the line is already retired")
	default:
		return toolErr(codeStoreUnavailable, "the line store did not answer")
	}
}

type lineAnchorIn struct {
	Time  string `json:"time"`
	Price string `json:"price"`
}

type lineSaveIn struct {
	Symbol  string         `json:"symbol"`
	TF      string         `json:"tf"`
	Kind    string         `json:"kind"`
	Anchors []lineAnchorIn `json:"anchors"`
	Label   string         `json:"label,omitempty"`
	AsOf    string         `json:"as_of,omitempty"`
}

// refuseEmptyAsOf refuses a chart_line_save whose as_of is "", null or {}. It
// runs before the schema check, which passes "" (the handler cannot tell that
// from an omitted as_of, a live line) and answers the others in its own words.
func refuseEmptyAsOf(next gmcp.MethodHandler) gmcp.MethodHandler {
	return func(ctx context.Context, method string, req gmcp.Request) (gmcp.Result, error) {
		if call, ok := req.(*gmcp.CallToolRequest); ok && method == "tools/call" && call.Params != nil && call.Params.Name == "chart_line_save" {
			var args map[string]json.RawMessage
			if json.Unmarshal(call.Params.Arguments, &args) == nil && givenEmpty(args, "as_of") {
				result := &gmcp.CallToolResult{}
				result.SetError(toolErr(codeInvalidArgument, "as_of is given but empty; omit it for a live line"))
				return result, nil
			}
		}
		return next(ctx, method, req)
	}
}

func registerChartLineSave(s *gmcp.Server, store LineStore) {
	s.AddReceivingMiddleware(refuseEmptyAsOf)
	no := false
	anchor := closedObject([]string{"time", "price"}, map[string]*jsonschema.Schema{
		"time":  rfc3339Prop("Open time of the bar the point sits on, aligned to tf in UTC."),
		"price": {Type: "string", Pattern: decimalPattern, MaxLength: intPtr(40), Description: "Price, exact decimal string."},
	})
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_line_save",
		Description: "Draw one line on the operator's board chart for a symbol and timeframe, and return the stored line. " +
			"kind horizontal takes 1 anchor, trend 2 (a line through them), channel 3 (the first two make the base line, the third gives the parallel one). " +
			"Anchor times are bar open times aligned to tf in UTC; the first two anchors of a trend or channel may come in either order. " +
			"The server clock sets created_at, and the board judges a live line with the closed bars that close after it. " +
			"as_of makes a replay line: it is a RFC3339 past instant not before 2017-01-01, every anchor must be at or before it, " +
			"and the line is judged with closed bars that close after as_of instead of created_at. " +
			"Lines are inserted and retired, never edited: this server's database role can change nothing else.",
		InputSchema: closedObject(
			[]string{"symbol", "tf", "kind", "anchors"},
			map[string]*jsonschema.Schema{
				"symbol": strProp("EXCHANGE:TICKER, UPBIT:BTCKRW or BINANCE:BTCUSDT."),
				"tf":     enumProp("Bar timeframe of the chart the line belongs to.", timeframes...),
				"kind":   enumProp("horizontal: 1 anchor. trend: 2. channel: 3.", predictions.KindHorizontal, predictions.KindTrend, predictions.KindChannel),
				"anchors": {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(3), Items: anchor,
					Description: "The anchor points, in the order the kind describes."},
				"label": {Type: "string", MaxLength: intPtr(predictions.MaxLabel), Description: "Optional name shown beside the line."},
				"as_of": rfc3339Prop("Optional replay point (UTC, in the past, not before 2017-01-01). Every anchor is at or before it."),
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in lineSaveIn) (*gmcp.CallToolResult, any, error) {
		if _, err := parseChartSymbol(in.Symbol); err != nil {
			return nil, nil, err
		}
		line := predictions.Line{Symbol: in.Symbol, TF: in.TF, Kind: in.Kind, Label: strings.TrimSpace(in.Label)}
		for _, a := range in.Anchors {
			at, err := time.Parse(time.RFC3339, a.Time)
			if err != nil {
				return nil, nil, toolErr(codeInvalidArgument, "anchor time must be RFC3339")
			}
			line.Anchors = append(line.Anchors, predictions.Anchor{At: at.UTC(), Price: a.Price})
		}
		if in.AsOf != "" {
			asOf, err := time.Parse(time.RFC3339, in.AsOf)
			if err != nil {
				return nil, nil, toolErr(codeInvalidArgument, "as_of must be RFC3339")
			}
			asOf = asOf.UTC()
			if !asOf.Before(nowFunc().UTC()) {
				return nil, nil, toolErr(codeInvalidArgument, "as_of must be in the past")
			}
			line.ReplayAsOf = &asOf
		}
		row, err := store.InsertLine(ctx, line)
		if err != nil {
			return nil, nil, writeUnsaved(lineStoreError(err), "chart_line_list")
		}
		return nil, row, nil
	})
}

type lineListIn struct {
	Symbol         string `json:"symbol,omitempty"`
	TF             string `json:"tf,omitempty"`
	Mode           string `json:"mode,omitempty"`
	IncludeRetired bool   `json:"include_retired,omitempty"`
	Limit          *int   `json:"limit,omitempty"`
}

// lineListRow keeps replay_as_of on every listed row, null for a live line.
type lineListRow struct {
	predictions.LineRow
	ReplayAsOf *time.Time `json:"replay_as_of"`
}

type lineListOut struct {
	Count int           `json:"count"`
	Lines []lineListRow `json:"lines"`
}

func registerChartLineList(s *gmcp.Server, store LineStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "chart_line_list",
		Description: "List the operator's saved chart lines, newest first by created_at. mode live (default) lists live lines only, replay lists replay lines only, all lists both. Retired lines are left out unless include_retired is true. Every row carries replay_as_of (null for a live line). Prices are exact decimal strings.",
		InputSchema: closedObject(nil, map[string]*jsonschema.Schema{
			"symbol":          strProp("EXCHANGE:TICKER filter."),
			"tf":              enumProp("Timeframe filter.", timeframes...),
			"mode":            enumProp("live: live lines only. replay: replay lines only. all: both. Default live.", predictions.LineModeLive, predictions.LineModeReplay, predictions.LineModeAll),
			"include_retired": {Type: "boolean", Description: "Also list retired lines. Default false."},
			"limit":           intProp("Rows to return, 1 to 200. Default 50.", 1, predictions.MaxListLimit),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in lineListIn) (*gmcp.CallToolResult, any, error) {
		mode := in.Mode
		if mode == "" {
			mode = predictions.LineModeLive
		}
		switch mode {
		case predictions.LineModeLive, predictions.LineModeReplay, predictions.LineModeAll:
		default:
			return nil, nil, toolErr(codeInvalidArgument, "mode must be live, replay or all")
		}
		f := predictions.LineFilter{Symbol: in.Symbol, TF: in.TF, Mode: mode, IncludeRetired: in.IncludeRetired}
		if in.Limit != nil {
			if *in.Limit < 1 {
				return nil, nil, toolErr(codeInvalidArgument, "limit is 1 to 200")
			}
			f.Limit = *in.Limit
		}
		rows, err := store.ListLines(ctx, f)
		if err != nil {
			return nil, nil, lineStoreError(err)
		}
		lines := make([]lineListRow, len(rows))
		for i, row := range rows {
			lines[i] = lineListRow{LineRow: row, ReplayAsOf: row.ReplayAsOf}
		}
		return nil, lineListOut{Count: len(rows), Lines: lines}, nil
	})
}

type lineRetireIn struct {
	ID int64 `json:"id"`
}

func registerChartLineRetire(s *gmcp.Server, store LineStore) {
	yes := true
	no := false
	one := float64(1)
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_line_retire",
		Description: "Retire one active saved chart line by id and return it. A retired line is no longer drawn or judged on the board and cannot be revived or edited; " +
			"the server clock sets retired_at. Draw a new line instead of changing one.",
		InputSchema: closedObject([]string{"id"}, map[string]*jsonschema.Schema{
			"id": {Type: "integer", Minimum: &one, Description: "The line's id, from chart_line_save or chart_line_list."},
		}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &yes, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in lineRetireIn) (*gmcp.CallToolResult, any, error) {
		row, err := store.RetireLine(ctx, in.ID)
		if err != nil {
			return nil, nil, writeUnsaved(lineStoreError(err), "chart_line_list")
		}
		return nil, row, nil
	})
}
