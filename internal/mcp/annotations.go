package mcp

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// chart_annotations returns what the board's detectors draw on the closed bars
// at a cutoff (hk 9225). The rules live in internal/board; this file only loads
// the bars, refuses an incomplete history and cuts the lists.
const (
	defaultAnnotationLimit = 20
	minAnnotationLimit     = 1
	maxAnnotationLimit     = 50
	annotationNote         = "Saved lines are not read: false breakouts of operator-drawn lines are not in false_breakouts."
	annotationMarginNote   = "The bars before the window could not be read; pivots and patterns at its left edge may differ from the chart."
)

type chartAnnotationsIn struct {
	Symbol string `json:"symbol"`
	TF     string `json:"tf"`
	Cutoff string `json:"cutoff"`
	Limit  *int   `json:"limit,omitempty"`
}

type chartAnnotationsOut struct {
	SealedWindow        bool                            `json:"sealed_window"`
	SealedWindowNote    string                          `json:"sealed_window_note,omitempty"`
	Symbol              string                          `json:"symbol"`
	TF                  string                          `json:"tf"`
	Cutoff              time.Time                       `json:"cutoff"`
	FirstBarTime        *board.AnnotationTime           `json:"first_bar_time,omitempty"`
	LastBarTime         *board.AnnotationTime           `json:"last_bar_time,omitempty"`
	BarsUsed            int                             `json:"bars_used"`
	Pivots              []board.AnnotationPivot         `json:"pivots"`
	PivotsTotal         int                             `json:"pivots_total"`
	OrderBlocks         []board.AnnotationOrderBlock    `json:"order_blocks"`
	OrderBlocksTotal    int                             `json:"order_blocks_total"`
	FairValueGaps       []board.AnnotationGap           `json:"fair_value_gaps"`
	FairValueGapsTotal  int                             `json:"fair_value_gaps_total"`
	Patterns            []board.AnnotationPattern       `json:"patterns"`
	PatternsTotal       int                             `json:"patterns_total"`
	FalseBreakouts      []board.AnnotationFalseBreakout `json:"false_breakouts"`
	FalseBreakoutsTotal int                             `json:"false_breakouts_total"`
	Channel             *board.AnnotationChannel        `json:"channel,omitempty"`
	Note                string                          `json:"note"`
	DataNote            string                          `json:"data_note,omitempty"`
}

func firstN[T any](list []T, n int) []T {
	return list[:min(len(list), n)]
}

func registerChartAnnotations(s *gmcp.Server, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles) {
	yes := true
	limitProp := &jsonschema.Schema{Type: "integer", Description: "Items kept in each list, newest first, 1 to 50. Default 20."}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_annotations",
		Description: "Read-only: what the board chart draws on the closed bars at cutoff, by the board's own rules: confirmed pivots, order blocks (ob-v1), " +
			"fair-value gaps (fvg-v1), chart patterns (pattern-v1), the channel (channel-v1) and false breakouts. " +
			"The bars are the board chart's window ending at cutoff; never a bar that closes after cutoff. " +
			"Lists are newest first, at most limit items each, with the total beside each. Prices are exact decimal strings. " +
			annotationNote + " cutoff is RFC3339 and must not be in the future. " + chartUntilSymbols,
		InputSchema: closedObject([]string{"symbol", "tf", "cutoff"}, map[string]*jsonschema.Schema{
			"symbol": strProp(chartUntilSymbols),
			"tf":     enumProp("Bar timeframe. 15m, 1h, 4h or 1d.", timeframes...),
			"cutoff": rfc3339Prop("Only bars closed at or before this instant are used; must not be in the future."),
			"limit":  limitProp,
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in chartAnnotationsIn) (*gmcp.CallToolResult, any, error) {
		sym, err := parseChartUntilSymbol(in.Symbol)
		if err != nil {
			return nil, nil, err
		}
		step, ok := predictions.Timeframes[in.TF]
		if !ok {
			return nil, nil, toolErr(codeInvalidArgument, "tf must be 15m, 1h, 4h or 1d")
		}
		cutoff, err := time.Parse(time.RFC3339, in.Cutoff)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "cutoff must be RFC3339")
		}
		cutoff = cutoff.UTC()
		if cutoff.After(nowFunc().UTC()) {
			return nil, nil, toolErr(codeInvalidArgument, "cutoff must not be in the future")
		}
		limit := defaultAnnotationLimit
		if in.Limit != nil {
			limit = *in.Limit
		}
		if limit < minAnnotationLimit || limit > maxAnnotationLimit {
			return nil, nil, toolErr(codeInvalidArgument, "limit is 1 to 50")
		}

		stock, _ := stockRoute(sym.Exchange)
		market := stock
		if market == "" {
			market = strings.ToLower(sym.Exchange)
		}
		_, count := board.AnnotationWindow(market, in.TF, cutoff)
		from := board.AnnotationFrom(market, in.TF, cutoff)
		_, loaded, skipped, dataNote, err := loadBarsSince(ctx, retro, klines, chart, stored, upbit, sym, in.TF, step, from, cutoff, count, false)
		if err != nil {
			return nil, nil, err
		}
		if skipped > 0 {
			return nil, nil, toolErr(codeIncompleteHistory, "the closed bar history is incomplete")
		}
		window, err := annotationWindowBars(stock, in.TF, step, from, cutoff, count, loaded)
		if err != nil {
			return nil, nil, err
		}
		read := window
		if margin := board.ChartMargin(market, in.TF); margin > 0 && len(window) > 0 {
			before, gap, marginNote, err := annotationNeighbours(ctx, retro, klines, chart, stored, upbit, sym, in.TF, step, from.Add(-margin), from, window[0])
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			if err != nil {
				marginNote = annotationMarginNote
			}
			dataNote = cmp.Or(dataNote, marginNote)
			first := window[0]
			first.noTradeGap = gap
			read = slices.Concat(before, []chartBarOut{first}, window[1:])
		}
		rows := make([]chartseries.Bar, len(read))
		for i, b := range read {
			rows[i] = chartseries.Bar{
				Row: chartseries.Row{At: b.OpenAt, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume},
				End: b.CloseAt, Complete: true, EndsSeries: b.endsSeries, NoTradeGap: b.noTradeGap,
			}
		}
		found := board.ChartAnnotations(market, sym.Ticker, in.TF, cutoff, rows)
		out := chartAnnotationsOut{
			Symbol: in.Symbol, TF: in.TF, Cutoff: cutoff,
			FirstBarTime: found.FirstBarTime, LastBarTime: found.LastBarTime, BarsUsed: found.BarsUsed,
			Pivots: firstN(found.Pivots, limit), PivotsTotal: len(found.Pivots),
			OrderBlocks: firstN(found.OrderBlocks, limit), OrderBlocksTotal: len(found.OrderBlocks),
			FairValueGaps: firstN(found.FairValueGaps, limit), FairValueGapsTotal: len(found.FairValueGaps),
			Patterns: firstN(found.Patterns, limit), PatternsTotal: len(found.Patterns),
			FalseBreakouts: firstN(found.FalseBreakouts, limit), FalseBreakoutsTotal: len(found.FalseBreakouts),
			Channel: found.Channel, Note: annotationNote, DataNote: dataNote,
		}
		if sealedBars(sym, cutoff, window) {
			out.SealedWindow, out.SealedWindowNote = true, sealedDateNote
		}
		return nil, out, nil
	})
}

// annotationNeighbours reads the bars that open in [since, from), the chart's
// margin before the window. The read ends with first, the window's first bar,
// so gap can say whether the reader proved the slots before it trade-free. A
// bar that is missing, partial or skipped is left out and never filled in; the
// caller refuses nothing for this read. A chart API read whose fill failed
// keeps the bars it got and returns annotationMarginNote as note.
func annotationNeighbours(ctx context.Context, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles, sym chartSymbol, tf string, step time.Duration, since, from time.Time, first chartBarOut) (before []chartBarOut, gap bool, note string, err error) {
	var loaded []chartBarOut
	if market, _ := stockRoute(sym.Exchange); market == "" && chart != nil {
		// A walk would refuse a margin bar whose fill failed. This keeps the
		// bars it got and says so in note, as a failed read is said.
		var fill error
		loaded, fill, err = chartRangeBars(ctx, chart, sym, step, since, first.CloseAt)
		if fill != nil {
			note = annotationMarginNote
		}
	} else {
		count := int(first.CloseAt.Sub(since)/step) + 1
		_, loaded, _, note, err = loadBarsSince(ctx, retro, klines, chart, stored, upbit, sym, tf, step, since, first.CloseAt, count, false)
	}
	if err != nil {
		return nil, false, "", err
	}
	left := false // a bar was left out before the next one
	for _, b := range loaded {
		switch {
		case b.OpenAt.Before(since):
		case b.Partial:
			left = true
		default:
			b.noTradeGap, left = b.noTradeGap && !left, false
			if b.OpenAt.Before(from) {
				before = append(before, b)
			} else if b.OpenAt.Equal(first.OpenAt) {
				gap = b.noTradeGap
			}
		}
	}
	return before, gap, note, nil
}

// chartRangeBars reads the chart API's bars that open in [since, until) in one
// request, or as much of the range from since as one request covers. fill is
// what the read's fill came to (chartapi.Range): non-nil when the fill failed
// and left a bar in the range incomplete, and the bars are still returned.
func chartRangeBars(ctx context.Context, src chartapi.Source, sym chartSymbol, step time.Duration, since, until time.Time) (bars []chartBarOut, fill error, err error) {
	series, err := chartapi.Route(sym.Exchange, sym.Ticker)
	if err != nil {
		return nil, nil, err
	}
	from := since.UTC().Truncate(step)
	if from.Before(since) {
		from = from.Add(step)
	}
	until = until.UTC()
	if span := chartapi.MaxSpan(series, step); until.Sub(from) > span {
		until = from.Add(span)
	}
	buckets, fill, err := chartapi.Range(ctx, src, series, step, from, until)
	if err != nil {
		return nil, nil, err
	}
	return chartBucketBars(series, step, buckets), fill, nil
}

// annotationWindowBars keeps the closed bars of the board's window out of what
// the loader returned and refuses them as chart_structure_until does when they
// are not a whole history. market is set for stocks only.
func annotationWindowBars(market, tf string, step time.Duration, from, cutoff time.Time, count int, loaded []chartBarOut) ([]chartBarOut, error) {
	// Board session bars may end before open plus the nominal duration.
	if market != "" {
		step = 0
	}
	window := make([]chartBarOut, 0, len(loaded))
	for _, b := range loaded {
		if b.OpenAt.Before(from) || b.CloseAt.After(cutoff) || b.OpenAt.Add(step).After(cutoff) {
			continue
		}
		window = append(window, b)
	}
	if len(window) > count {
		window = window[len(window)-count:]
	}
	bars, err := structureBarsFrom(window)
	if err != nil {
		return nil, err
	}
	if hasPartialBar(bars) {
		return nil, toolErr(codeIncompleteHistory, "a closed bar is partially covered")
	}
	if market != "" && !stockBarsConsecutive(market, tf, bars) {
		return nil, toolErr(codeIncompleteHistory, "a stock session bar is missing from the closed history")
	}
	return window, nil
}
