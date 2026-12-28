package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/markettime"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// PredictionStore is the Factortrail-owned prediction record. The tools below
// are listed only when Options.Predictions is set, which happens only when
// FACTORTRAIL_PREDICTIONS_POSTGRES_DSN is.
type PredictionStore interface {
	Insert(context.Context, predictions.Prediction) (predictions.Row, error)
	List(context.Context, predictions.Filter) ([]predictions.Row, error)
}

// KlineReader reads closed Binance spot klines.
type KlineReader interface {
	ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error)
}

// Closed error codes of the prediction tools. A tool error reads
// "<code> · <short reason>"; the reason never carries upstream text.
const (
	codeInvalidArgument   = "invalid_argument"
	codeUnsupportedSymbol = "unsupported_symbol"
	codeNotConfigured     = "not_configured"
	codeUpstream          = "upstream_unavailable"
	codeRejected          = "rejected"
	codeStoreUnavailable  = "store_unavailable"
	codeIncompleteHistory = "incomplete_history"
)

func toolErr(code, reason string) error { return errors.New(code + " · " + reason) }

// chartSymbol is a symbol of a supported exchange, split for the reader that
// serves it.
type chartSymbol = predictionscore.Symbol

func parseChartSymbol(s string) (chartSymbol, error) {
	sym, err := predictionscore.ParseSymbol(s)
	if err != nil {
		return chartSymbol{}, toolErr(codeUnsupportedSymbol, "symbols are UPBIT:<BASE><KRW|BTC|USDT> or BINANCE:<spot symbol>")
	}
	return sym, nil
}

const decimalPattern = `^[0-9]+(\.[0-9]+)?$`

func enumProp(desc string, values ...string) *jsonschema.Schema {
	s := strProp(desc)
	for _, v := range values {
		s.Enum = append(s.Enum, v)
	}
	return s
}

func rfc3339Prop(desc string) *jsonschema.Schema {
	s := strProp(desc + " RFC3339.")
	s.Format = "date-time"
	return s
}

func intProp(desc string, min, max float64) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "integer", Minimum: &min, Maximum: &max, Description: desc}
}

// closedObject is an object schema that refuses unknown arguments.
func closedObject(required []string, props map[string]*jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type: "object", Properties: props, Required: required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

var timeframes = []string{"15m", "1h", "4h", "1d"}

type predictionRecordIn struct {
	Mode            string          `json:"mode"`
	Author          string          `json:"author"`
	Symbol          string          `json:"symbol"`
	TF              string          `json:"tf"`
	CutoffAt        *string         `json:"cutoff_at,omitempty"`
	TargetBarOpenAt string          `json:"target_bar_open_at"`
	Kind            string          `json:"kind"`
	Level           string          `json:"level"`
	Probability     string          `json:"probability"`
	Invalidation    string          `json:"invalidation,omitempty"`
	Rationale       string          `json:"rationale,omitempty"`
	Context         json.RawMessage `json:"context,omitempty"`
}

const predictionSymbols = "UPBIT:<BASE><KRW|BTC|USDT>, BINANCE:<spot symbol>, KRX:<6 uppercase letters or digits>, " +
	"NASDAQ:<symbol>, NYSE:<symbol> or AMEX:<symbol> (e.g. NYSE:BRK.B)."

func validatePredictionSymbol(value string) error {
	if _, err := predictionscore.ParsePredictionSymbol(value); err != nil {
		return toolErr(codeUnsupportedSymbol, predictionSymbols)
	}
	return nil
}

func registerChartPredictionRecord(s *gmcp.Server, store PredictionStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_prediction_record",
		Description: "Append one crypto or daily stock prediction (live stock predictions must precede the regular session close, including early closes) and return the stored row. The server clock sets created_at; a live prediction's cutoff_at is that same instant, so omit it. " +
			"A blind prediction (a replay of a past point) needs cutoff_at, the end of the data it saw, at or before target_bar_open_at. " +
			"level and probability are exact decimal strings. Rows are append-only: this server's database role can neither edit nor delete one.",
		InputSchema: closedObject(
			[]string{"mode", "author", "symbol", "tf", "target_bar_open_at", "kind", "level", "probability"},
			map[string]*jsonschema.Schema{
				"mode":               enumProp("live: made before the target bar closes. blind: a replay with a past cutoff.", "live", "blind"),
				"author":             {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxAuthor), Description: "Who predicts, for example claude."},
				"symbol":             strProp(predictionSymbols),
				"tf":                 enumProp("Bar timeframe. Stocks require 1d.", timeframes...),
				"cutoff_at":          rfc3339Prop("Blind only: the data the predictor saw ends here."),
				"target_bar_open_at": rfc3339Prop("Open time of the bar predicted, aligned to tf in UTC. For stocks use the trading date at 00:00:00Z."),
				"kind":               enumProp("What is predicted about the target bar.", "close_above", "close_below", "touch_above", "touch_below"),
				"level":              {Type: "string", Pattern: decimalPattern, MaxLength: intPtr(40), Description: "Price level, exact decimal string."},
				"probability":        {Type: "string", Pattern: decimalPattern, MaxLength: intPtr(20), Description: "Probability the kind comes true, a decimal string from 0 to 1."},
				"invalidation":       {Type: "string", MaxLength: intPtr(predictions.MaxInvalidation), Description: "What would make the call wrong."},
				"rationale":          {Type: "string", MaxLength: intPtr(predictions.MaxRationale), Description: "Why."},
				"context":            {Type: "object", Description: "Optional JSON object, for example the pivot levels used. Write prices as strings: a JSON number may lose digits on the way in."},
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in predictionRecordIn) (*gmcp.CallToolResult, any, error) {
		if err := validatePredictionSymbol(in.Symbol); err != nil {
			return nil, nil, err
		}
		target, err := time.Parse(time.RFC3339, in.TargetBarOpenAt)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "target_bar_open_at must be RFC3339")
		}
		p := predictions.Prediction{
			Mode: in.Mode, Author: in.Author, Symbol: in.Symbol, TF: in.TF, TargetBarOpenAt: target.UTC(),
			Kind: in.Kind, Level: in.Level, Probability: in.Probability,
			Invalidation: in.Invalidation, Rationale: in.Rationale, Context: in.Context,
		}
		if in.CutoffAt != nil {
			cutoff, err := time.Parse(time.RFC3339, *in.CutoffAt)
			if err != nil {
				return nil, nil, toolErr(codeInvalidArgument, "cutoff_at must be RFC3339")
			}
			p.CutoffAt = cutoff.UTC()
		}
		if predictions.IsQuizStock(p.Symbol) {
			if err := p.Validate(); err != nil {
				return nil, nil, predictionStoreError(err)
			}
		}
		row, err := store.Insert(ctx, p)
		if err != nil {
			return nil, nil, writeUnsaved(predictionStoreError(err), "chart_prediction_list")
		}
		return nil, row, nil
	})
}

func predictionStoreError(err error) error {
	var rejected *predictions.Rejected
	switch {
	case errors.As(err, &rejected):
		return toolErr(codeRejected, strings.TrimPrefix(strings.TrimPrefix(rejected.Constraint, "chart_predictions_"), "trade_plans_"))
	case errors.Is(err, predictions.ErrInvalid):
		return toolErr(codeInvalidArgument, strings.TrimPrefix(err.Error(), predictions.ErrInvalid.Error()+": "))
	default:
		return toolErr(codeStoreUnavailable, "the prediction store did not answer")
	}
}

// writeUnsaved adds to a store_unavailable error of a writing tool what the
// caller needs before it repeats the write: the commit may have landed before
// the connection broke, and a repeated write stores a second row. readTool names
// the read tool that shows the row, or "" when none does. Other errors pass
// through unchanged, and so does the code.
func writeUnsaved(err error, readTool string) error {
	const prefix = codeStoreUnavailable + " · "
	if err == nil || !strings.HasPrefix(err.Error(), prefix) {
		return err
	}
	return toolErr(codeStoreUnavailable, strings.TrimPrefix(err.Error(), prefix)+"; "+writeNote(readTool))
}

// writeNote is the sentence a writing tool adds after its store_unavailable
// message; readTool is as in writeUnsaved.
func writeNote(readTool string) string {
	if readTool == "" {
		return "the write may have been saved; do not retry blindly"
	}
	return "the write may have been saved; check with " + readTool + " before retrying"
}

type predictionListIn struct {
	Symbol string  `json:"symbol,omitempty"`
	Mode   string  `json:"mode,omitempty"`
	Author string  `json:"author,omitempty"`
	From   *string `json:"from,omitempty"`
	To     *string `json:"to,omitempty"`
	Limit  *int    `json:"limit,omitempty"`
}

func predictionListSchema() *jsonschema.Schema {
	return closedObject(nil, map[string]*jsonschema.Schema{
		"symbol": strProp("EXCHANGE:TICKER filter. " + predictionSymbols),
		"mode":   enumProp("Mode filter.", "live", "blind"),
		"author": {Type: "string", MaxLength: intPtr(predictions.MaxAuthor), Description: "Author filter."},
		"from":   rfc3339Prop("Earliest created_at, inclusive."),
		"to":     rfc3339Prop("Latest created_at, exclusive."),
		"limit":  intProp("Rows to return, 1 to 200. Default 50.", 1, predictions.MaxListLimit),
	})
}

// filter is the store filter of a list or scores call.
func (in predictionListIn) filter() (predictions.Filter, error) {
	f := predictions.Filter{Symbol: in.Symbol, Mode: in.Mode, Author: in.Author}
	if in.Limit != nil {
		if *in.Limit < 1 {
			return predictions.Filter{}, toolErr(codeInvalidArgument, "limit is 1 to 200")
		}
		f.Limit = *in.Limit
	}
	for _, p := range []struct {
		name string
		in   *string
		out  **time.Time
	}{{"from", in.From, &f.From}, {"to", in.To, &f.To}} {
		if p.in == nil {
			continue
		}
		t, err := time.Parse(time.RFC3339, *p.in)
		if err != nil {
			return predictions.Filter{}, toolErr(codeInvalidArgument, p.name+" must be RFC3339")
		}
		t = t.UTC()
		*p.out = &t
	}
	return f, nil
}

type predictionListOut struct {
	Count       int               `json:"count"`
	Predictions []predictions.Row `json:"predictions"`
}

func registerChartPredictionList(s *gmcp.Server, store PredictionStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "chart_prediction_list",
		Description: "List stored chart predictions, newest first by created_at. from is inclusive and to exclusive, both on created_at. Decimals are strings.",
		InputSchema: predictionListSchema(),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in predictionListIn) (*gmcp.CallToolResult, any, error) {
		f, err := in.filter()
		if err != nil {
			return nil, nil, err
		}
		rows, err := store.List(ctx, f)
		if err != nil {
			return nil, nil, predictionStoreError(err)
		}
		return nil, predictionListOut{Count: len(rows), Predictions: rows}, nil
	})
}

type barsUntilIn struct {
	Symbol string `json:"symbol"`
	TF     string `json:"tf"`
	Cutoff string `json:"cutoff"`
	Count  *int   `json:"count,omitempty"`
}

// chartBarOut is one closed bar. Prices are exact decimal strings.
type chartBarOut struct {
	OpenAt        time.Time `json:"open_at"`
	CloseAt       time.Time `json:"close_at"`
	OpenAtKST     string    `json:"open_at_kst"`
	CloseAtKST    string    `json:"close_at_kst"`
	Open          string    `json:"open"`
	High          string    `json:"high"`
	Low           string    `json:"low"`
	Close         string    `json:"close"`
	Volume        string    `json:"volume,omitempty"`
	Source        string    `json:"source,omitempty"`
	MissingReason string    `json:"missing_reason,omitempty"`
	// Partial is set on a bar AT aggregated from fewer stored minutes than the
	// bucket holds, without proof that the exchange simply had no trades.
	Partial            bool `json:"partial,omitempty"`
	coverageReadFailed bool
	// endsSeries is the stored reader's session-end flag (chartseries.Bar).
	endsSeries bool
	// noTradeGap says the reader proved that every slot between the previous
	// bar and this one had no trade (chartseries.Bar). Only chart_annotations
	// reads it.
	noTradeGap bool
}

type barsUntilOut struct {
	SealedWindow     bool      `json:"sealed_window"`
	SealedWindowNote string    `json:"sealed_window_note,omitempty"`
	Symbol           string    `json:"symbol"`
	TF               string    `json:"tf"`
	Cutoff           time.Time `json:"cutoff"`
	Source           string    `json:"source"`
	// SkippedUnknown counts unresolved slots after Upbit read-through, or
	// known incomplete bars when the upstream cannot establish coverage.
	SkippedUnknown int           `json:"skipped_unknown"`
	Note           string        `json:"note,omitempty"`
	Bars           []chartBarOut `json:"bars"`
}

const (
	defaultBarsUntil = 100
	maxBarsUntil     = 500
)

func registerChartBarsUntil(s *gmcp.Server, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles) {
	yes := true
	source := "UPBIT symbols read AT's stored bars and fill gaps from Upbit public candles; BINANCE spot symbols read Binance's public klines."
	if chart != nil {
		source = "Crypto bars come from the fillwire chart API, and source is chart_api."
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_bars_until",
		Description: "The last count closed bars of a symbol whose close time is at or before cutoff, oldest first, for blind replays: no bar that closes after cutoff is ever returned. " +
			source + " " + chartUntilSymbols + " Prices are exact decimal strings.",
		InputSchema: closedObject([]string{"symbol", "tf", "cutoff"}, map[string]*jsonschema.Schema{
			"symbol": strProp(chartUntilSymbols),
			"tf":     enumProp("Bar timeframe.", timeframes...),
			"cutoff": rfc3339Prop("Only bars closed at or before this instant."),
			"count":  intProp("Closed bars to return, 1 to 500. Default 100.", 1, maxBarsUntil),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in barsUntilIn) (*gmcp.CallToolResult, any, error) {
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
		count := defaultBarsUntil
		if in.Count != nil {
			count = *in.Count
		}
		if count < 1 || count > maxBarsUntil {
			return nil, nil, toolErr(codeInvalidArgument, "count is 1 to 500")
		}
		out := barsUntilOut{Symbol: in.Symbol, TF: in.TF, Cutoff: cutoff, Bars: []chartBarOut{}}
		out.Source, out.Bars, out.SkippedUnknown, out.Note, err = loadBarsUntil(ctx, retro, klines, chart, stored, upbit, sym, in.TF, step, cutoff, count, true)
		if err != nil {
			return nil, nil, err
		}
		for i := range out.Bars {
			b := &out.Bars[i]
			b.OpenAtKST, b.CloseAtKST = kstTime(b.OpenAt), kstTime(b.CloseAt)
		}
		if sealedBars(sym, cutoff, out.Bars) {
			out.SealedWindow, out.SealedWindowNote = true, sealedDateNote
		}
		return nil, out, nil
	})
}

// loadBarsUntil is the single closed-bar loader behind chart_bars_until and
// chart_structure_until. It picks the configured reader for the symbol and
// returns closed bars whose close time is at or before cutoff.
func loadBarsUntil(ctx context.Context, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles, sym chartSymbol, tf string, step time.Duration, cutoff time.Time, count int, countOmitted bool) (source string, bars []chartBarOut, skipped int, note string, err error) {
	return loadBarsSince(ctx, retro, klines, chart, stored, upbit, sym, tf, step, time.Time{}, cutoff, count, countOmitted)
}

// loadBarsSince is loadBarsUntil for a window that starts at since: a bar that
// opens earlier is never counted as skipped. A zero since bounds nothing. The
// Upbit AT reader counts its count slots before cutoff, so its caller passes
// the window's slot count, and may return older bars for the caller to drop.
func loadBarsSince(ctx context.Context, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles, sym chartSymbol, tf string, step time.Duration, since, cutoff time.Time, count int, countOmitted bool) (source string, bars []chartBarOut, skipped int, note string, err error) {
	if now := nowFunc().UTC(); now.Before(cutoff) {
		cutoff = now
	}
	market, venue := stockRoute(sym.Exchange)
	switch {
	case market != "":
		bars, skipped, err = storedBarsUntil(ctx, stored, sym, market, venue, tf, since, cutoff, count)
		return "stored", bars, skipped, "", err
	case chart != nil:
		series, routeErr := chartapi.Route(sym.Exchange, sym.Ticker)
		if routeErr != nil {
			return "", nil, 0, "", toolErr(codeUnsupportedSymbol, "the chart API serves UPBIT:<BASE>KRW and BINANCE:<BASE>USDT")
		}
		bars, skipped, err = chartBarsUntil(ctx, chart, series, step, since, cutoff, count)
		if err != nil {
			return "", nil, 0, "", err
		}
		return "chart_api", bars, skipped, "", nil
	case sym.Exchange == "UPBIT":
		if retro == nil {
			return "", nil, 0, "", toolErr(codeNotConfigured, "the AT retro upstream is not configured")
		}
		bars, skipped, note, err = upbitBarsUntil(ctx, retro, upbit, sym.ATSymbol, tf, step, since, cutoff, count, countOmitted)
		if err != nil {
			return "", nil, 0, "", err
		}
		return "auto_trader", bars, skipped, note, nil
	case sym.Exchange == "BINANCE":
		if klines == nil {
			return "", nil, 0, "", toolErr(codeNotConfigured, "the Binance kline reader is not configured")
		}
		bars, err = binanceBarsUntil(ctx, klines, sym.Ticker, tf, cutoff, count)
		if err != nil {
			return "", nil, 0, "", err
		}
		return "binance_public", bars, 0, "", nil
	default:
		return "", nil, 0, "", toolErr(codeUnsupportedSymbol, "symbols are UPBIT:<BASE><KRW|BTC|USDT> or BINANCE:<spot symbol>")
	}
}

func binanceBarsUntil(ctx context.Context, klines KlineReader, ticker, tf string, cutoff time.Time, count int) ([]chartBarOut, error) {
	rows, err := binanceKlinesUntil(ctx, klines, ticker, tf, cutoff, count)
	if err != nil {
		return nil, toolErr(codeUpstream, "Binance klines could not be read")
	}
	bars := make([]chartBarOut, 0, len(rows))
	for _, k := range rows {
		// The reader already drops later bars; the tool states the rule once more
		// because it is the one that blind replays depend on.
		if k.Close.After(cutoff) {
			continue
		}
		bars = append(bars, chartBarOut{OpenAt: k.Open, CloseAt: k.Close, Open: k.O, High: k.H, Low: k.L, Close: k.C, Volume: k.BaseVolume})
	}
	return bars, nil
}

// binanceKlinesUntil reads the newest count closed klines at cutoff, oldest
// first, in as many reads as the reader's page size needs.
func binanceKlinesUntil(ctx context.Context, klines KlineReader, ticker, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	var rows []binancepublic.Kline
	for {
		size := min(count-len(rows), binancepublic.MaxCount)
		page, err := klines.ClosedUntil(ctx, ticker, tf, cutoff, size)
		if err != nil {
			return nil, err
		}
		rows = slices.Concat(page, rows)
		if len(page) < size || len(rows) >= count {
			return rows, nil
		}
		cutoff = page[0].Open
	}
}

// chartBarsUntil reads the closed bars of series through the chart API, newest
// first from the cutoff, and returns them oldest first with the count of
// incomplete bars that were left out.
func chartBarsUntil(ctx context.Context, src chartapi.Source, series chartapi.Series, step time.Duration, since, cutoff time.Time, count int) ([]chartBarOut, int, error) {
	buckets, unknown, err := chartapi.WalkSince(ctx, src, series, step, since, cutoff, count)
	if err != nil {
		var fillErr *chartapi.FillError
		if errors.As(err, &fillErr) {
			return nil, 0, toolErr(codeUpstream, "the missing bars could not be filled (state "+string(fillErr.State)+"); a later try can succeed")
		}
		return nil, 0, toolErr(codeUpstream, "the chart API could not be read")
	}
	return chartBucketBars(series, step, buckets), unknown, nil
}

// chartBucketBars are the chart API's buckets as bars. The board flags a
// trade-free gap only on Upbit's intraday bars.
func chartBucketBars(series chartapi.Series, step time.Duration, buckets []chartapi.Bucket) []chartBarOut {
	flagged := series.Venue == "upbit" && step < 24*time.Hour
	bars := make([]chartBarOut, 0, len(buckets))
	for _, b := range buckets {
		bars = append(bars, chartBarOut{OpenAt: b.OpenAt, CloseAt: b.CloseAt, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume,
			noTradeGap: flagged && b.NoTradeGap})
	}
	return bars
}

var kst = markettime.KST

const barsMaxWindows = 4

var errNoUpbitBars = toolErr(codeUpstream, "no closed Upbit bars could be read")

// upbitBarsUntil reads AT's stored crypto bars backwards from the cutoff's KST
// date, then fills missing slots in the requested window from Upbit.
func upbitBarsUntil(ctx context.Context, retro GetBarsReader, upbit *upbitCandles, atSymbol, tf string, step time.Duration, since, cutoff time.Time, count int, countOmitted bool) ([]chartBarOut, int, string, error) {
	cutoff = cutoff.UTC()
	if now := nowFunc().UTC(); now.Before(cutoff) {
		cutoff = now
	}
	found, missingOHLC, unattributed, err := readStoredUpbitBars(ctx, retro, atSymbol, tf, step, cutoff, count)
	if err != nil {
		return nil, 0, "", err
	}

	end := cutoff.Truncate(step)
	start := end.Add(-time.Duration(count) * step)
	coveredFrom, fillErr := upbit.fill(ctx, atSymbol, tf, step, start, end, count, found)
	// An unattributed open stays unresolved unless the public read supplied its
	// candle or covered it without one.
	unresolved := 0
	for open := range unattributed {
		if _, known := found[open]; !known && (coveredFrom.IsZero() || open.Before(coveredFrom)) {
			unresolved++
		}
	}
	bars := newestChartBars(found, count)
	// Upbit sends no candle for a slot without a trade, so from coveredFrom on
	// an absent slot is a proven one. The board flags no daily bar.
	if step < 24*time.Hour && !coveredFrom.IsZero() {
		for i := 1; i < len(bars); i++ {
			previous := bars[i-1].CloseAt
			bars[i].noTradeGap = bars[i].OpenAt.After(previous) && !previous.Before(coveredFrom)
		}
	}
	if len(bars) == 0 {
		if unresolved > 0 {
			// Not errNoUpbitBars: chart_structure_until goes on without a daily
			// series that has no bars.
			return nil, 0, "", toolErr(codeUpstream, "AT bars could not be read")
		}
		return nil, 0, "", errNoUpbitBars
	}

	note := ""
	if fillErr != nil {
		note = "Upbit public candles could not be read; some candle history may be missing"
		if coveredFrom.IsZero() {
			note = "Upbit public candles could not be read; only stored bars are available"
			unknown := unresolved
			for open := range missingOHLC {
				if _, known := found[open]; !known && !open.Before(bars[0].OpenAt) && !open.Before(since) {
					unknown++
				}
			}
			return bars, unknown, note, nil
		}
	}

	// Chart bars report omitted slots in the requested window. Structure
	// rejects only slots whose absence the successful pages could not prove.
	unknown := 0
	for open := start; open.Before(end); open = open.Add(step) {
		if _, known := found[open]; !known && (countOmitted || open.Before(coveredFrom)) {
			unknown++
		}
	}
	if fillErr != nil && !countOmitted {
		unknown = max(1, unknown)
	}
	return bars, unknown, note, nil
}

// storedUpbitBars is readStoredUpbitBars for a caller with no second source:
// an unattributed open in the requested window fails the read.
func storedUpbitBars(ctx context.Context, retro GetBarsReader, atSymbol, tf string, step time.Duration, cutoff time.Time, count int) (map[time.Time]chartBarOut, map[time.Time]bool, error) {
	found, skipped, unattributed, err := readStoredUpbitBars(ctx, retro, atSymbol, tf, step, cutoff, count)
	if err != nil {
		return nil, nil, err
	}
	if len(unattributed) > 0 {
		return nil, nil, toolErr(codeUpstream, "AT bars could not be read")
	}
	return found, skipped, nil
}

// readStoredUpbitBars returns the stored Upbit bars closed at cutoff by open,
// the opens stored without prices, and the unattributed opens (see
// getbars.ReadUpbit) among the requested count slots.
func readStoredUpbitBars(ctx context.Context, retro GetBarsReader, atSymbol, tf string, step time.Duration, cutoff time.Time, count int) (found map[time.Time]chartBarOut, skipped, unattributed map[time.Time]bool, err error) {
	toDay := kstDate(cutoff)
	end := cutoff.Truncate(step)
	start := end.Add(-time.Duration(count) * step)
	found = map[time.Time]chartBarOut{}
	skipped, unattributed = map[time.Time]bool{}, map[time.Time]bool{}
	for window := 0; window < barsMaxWindows && len(found) < count; window++ {
		// Preserve the existing search budget, splitting each range into
		// requests that fit under the source row cap.
		days := int(math.Ceil(float64(count-len(found))*step.Hours()/24)) + 2
		days = min(days, getbars.WindowDays("1d"))
		for days > 0 && len(found) < count {
			span := min(days, getbars.WindowDays(tf))
			fromDay := toDay.AddDate(0, 0, -(span - 1))
			rows, unnamed, err := getbars.ReadUpbit(ctx, retro, atSymbol, tf, fromDay, toDay)
			if errors.Is(err, getbars.ErrPageLimit) {
				return nil, nil, nil, toolErr(codeUpstream, "AT returned more pages than one read follows")
			}
			if err != nil {
				return nil, nil, nil, toolErr(codeUpstream, "AT bars could not be read")
			}
			for open := range unnamed {
				if !open.Before(start) && open.Before(end) {
					unattributed[open] = true
				}
			}
			for _, row := range rows {
				open := row.Time.UTC()
				if open.Add(step).After(cutoff) {
					continue // not closed at cutoff
				}
				if row.OpenPrice == nil || row.HighPrice == nil || row.LowPrice == nil || row.ClosePrice == nil {
					skipped[open] = true
					continue
				}
				bar := chartBarOut{OpenAt: open, CloseAt: open.Add(step), Open: *row.OpenPrice, High: *row.HighPrice, Low: *row.LowPrice, Close: *row.ClosePrice}
				if row.MissingReason != nil {
					bar.MissingReason = string(*row.MissingReason)
				}
				if row.Quantity != nil {
					bar.Volume = *row.Quantity
				}
				bar.Partial = row.CoverageReason != nil && *row.CoverageReason == autotrader.CollectionUnproven
				bar.coverageReadFailed = row.CoverageReadFailed
				found[open] = bar
			}
			toDay = fromDay.AddDate(0, 0, -1)
			days -= span
		}
	}
	return found, skipped, unattributed, nil
}

func newestChartBars(found map[time.Time]chartBarOut, count int) []chartBarOut {
	bars := make([]chartBarOut, 0, len(found))
	for _, bar := range found {
		bars = append(bars, bar)
	}
	sort.Slice(bars, func(i, j int) bool { return bars[i].OpenAt.Before(bars[j].OpenAt) })
	if len(bars) > count {
		bars = bars[len(bars)-count:]
	}
	return bars
}

// kstDate is t's KST calendar date as a UTC-midnight time, the form the
// date parameters take.
func kstDate(t time.Time) time.Time {
	y, m, d := t.In(kst).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// nowFunc is the clock of the scores tool; tests replace it.
var nowFunc = time.Now

type predictionScoresOut struct {
	Count       int                         `json:"count"`
	ScoredAt    time.Time                   `json:"scored_at"`
	Predictions []predictionscore.Scored    `json:"predictions"`
	Aggregates  []predictionscore.Aggregate `json:"aggregates"`
}

func registerChartPredictionScores(s *gmcp.Server, store PredictionStore, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source) {
	yes := true
	reader := predictionscore.Reader{Stored: stored}
	if retro != nil {
		reader.AT = retro
	}
	if klines != nil {
		reader.Klines = klines
	}
	if chart != nil {
		reader.Chart = chart
	}
	source := "UPBIT bars come from AT, BINANCE bars from Binance's public klines."
	if chart != nil {
		source = "Crypto bars come from the fillwire chart API (UPBIT:<BASE>KRW and BINANCE:<BASE>USDT symbols); other crypto symbols are not scored."
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_prediction_scores",
		Description: "Score stored crypto and stock predictions against their target bar. " +
			"Stocks use stored 1d bars only (KRX 20:00 KST, US regular close including half days). " +
			"A missing stock bar stays pending (target_bar_not_stored) for 24 hours after the daily close, then unknown (bar_missing). " +
			"Missing sources (source_not_configured), read errors (source_unavailable) and incomplete or duplicate bars (coverage_unknown) are unknown. " +
			"Filters and ordering are those of chart_prediction_list. result is hit, miss, pending (target_bar_open or target_bar_not_stored) or unknown (never counted as a miss), each with a reason. " +
			"close_above hits when the target close is above level, close_below when it is below (equal is a miss); touch_above hits when the target high is at or above level, touch_below when the target low is at or below it. " +
			"aggregates are per (mode, symbol, tf, author) over the returned rows; live and blind are never summed. hit_rate is hits over hits plus misses; avg_probability is the mean over all rows of the group; brier is the mean of (probability - outcome)^2 over hit and miss rows. Both are null while nothing is scored. " + source,
		InputSchema: predictionListSchema(),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in predictionListIn) (*gmcp.CallToolResult, any, error) {
		f, err := in.filter()
		if err != nil {
			return nil, nil, err
		}
		if f.Symbol != "" {
			if err := validatePredictionSymbol(f.Symbol); err != nil {
				return nil, nil, err
			}
		}
		rows, err := store.List(ctx, f)
		if err != nil {
			return nil, nil, predictionStoreError(err)
		}
		now := nowFunc().UTC()
		report := predictionscore.Score(ctx, reader, rows, now)
		return nil, predictionScoresOut{Count: len(rows), ScoredAt: now, Predictions: report.Rows, Aggregates: report.Aggregates}, nil
	})
}
