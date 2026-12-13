package mcp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// PositionStore is the Factortrail-owned virtual position event record (hk
// 8872). The board writes it; this server only reads it. The position_list
// tool is listed only when Options.Positions is set.
type PositionStore interface {
	ListPositions(context.Context, predictions.PositionFilter) ([]predictions.PositionEventRow, error)
}

func positionStoreError(err error) error {
	switch {
	case errors.Is(err, predictions.ErrInvalid):
		return toolErr(codeInvalidArgument, strings.TrimPrefix(err.Error(), predictions.ErrInvalid.Error()+": "))
	default:
		return toolErr(codeStoreUnavailable, "the position store did not answer")
	}
}

type positionListIn struct {
	Symbol     string `json:"symbol,omitempty"`
	PositionID *int64 `json:"position_id,omitempty"`
	Limit      *int   `json:"limit,omitempty"`
}

type positionListOut struct {
	Count     int                  `json:"count"`
	Positions []positionsim.Result `json:"positions"`
	// FillsFrom says where the fills were decided from.
	FillsFrom string `json:"fills_from"`
}

func registerPositionList(s *gmcp.Server, store PositionStore, bars chartapi.Source) {
	no := false
	one := float64(1)
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "position_list",
		Description: "List the operator's virtual positions, newest first, each with its events, its fills, its ladder levels, stop and target, and its profit. " +
			"Read-only: positions are opened and acted on from the board chart. Events are append-only (open, stop_set, stop_moved, target_set, take_partial, stop_to_breakeven, cancel_unfilled, close), each with its actor, server receive time and chart market, symbol and tf. " +
			"Fills are not stored: they are decided now from stored 1m bars that open strictly after each event. Market = next 1m open; a limit fills only when a bar trades through its price (touching is not a fill); the stop fills at its price, or at the bar's open when the bar gaps through it; fees are 0.1% per fill and reported apart from the profit. " +
			"A fill marked ambiguous came from a 1m bar in which the order of a target and a stop (or a deeper entry) is unknown; it takes the branch worse for the operator. " +
			"Profit is given as amount in the quote currency, per unit, percent of the cost entered and R (profit over quantity entered times the distance from the average entry to the first stop). Prices are exact decimal strings (eight places at most).",
		InputSchema: closedObject(nil, map[string]*jsonschema.Schema{
			"symbol":      strProp("EXCHANGE:TICKER filter, UPBIT:BTCKRW or BINANCE:BTCUSDT."),
			"position_id": {Type: "integer", Minimum: &one, Description: "One position, by the id of its open event."},
			"limit":       intProp("Positions to return, 1 to 100. Default 20.", 1, predictions.MaxPositions),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in positionListIn) (*gmcp.CallToolResult, any, error) {
		f := predictions.PositionFilter{Symbol: in.Symbol}
		if in.PositionID != nil {
			f.PositionID = *in.PositionID
		}
		if in.Limit != nil {
			if *in.Limit < 1 {
				return nil, nil, toolErr(codeInvalidArgument, "limit is 1 to 100")
			}
			f.Limit = *in.Limit
		}
		rows, err := store.ListPositions(ctx, f)
		if err != nil {
			return nil, nil, positionStoreError(err)
		}
		out := positionListOut{Positions: []positionsim.Result{}, FillsFrom: "chart API 1m bars"}
		if bars == nil {
			out.FillsFrom = "none: the chart API is not configured, so no fill was decided"
		}
		now := time.Now()
		var group []predictions.PositionEventRow
		flush := func() {
			if len(group) == 0 {
				return
			}
			var in positionsim.Input
			if bars != nil {
				in = positionsim.ReadMinutes(ctx, bars, group, now)
			} else {
				in = positionsim.Input{Events: group, Through: group[0].CreatedAt, Stall: "1분봉 소스가 설정되지 않았습니다"}
			}
			out.Positions = append(out.Positions, positionsim.Replay(in))
			group = nil
		}
		for _, row := range rows {
			if len(group) > 0 && group[0].PositionID != row.PositionID {
				flush()
			}
			group = append(group, row)
		}
		flush()
		out.Count = len(out.Positions)
		return nil, out, nil
	})
}
