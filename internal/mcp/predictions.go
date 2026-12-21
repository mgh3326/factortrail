package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/chartseries"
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

func registerChartPredictionRecord(s *gmcp.Server, store PredictionStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_prediction_record",
		Description: "Append one chart prediction and return the stored row. The server clock sets created_at; a live prediction's cutoff_at is that same instant, so omit it. " +
			"A blind prediction (a replay of a past point) needs cutoff_at, the end of the data it saw, at or before target_bar_open_at. " +
			"level and probability are exact decimal strings. Rows are append-only: this server's database role can neither edit nor delete one.",
		InputSchema: closedObject(
			[]string{"mode", "author", "symbol", "tf", "target_bar_open_at", "kind", "level", "probability"},
			map[string]*jsonschema.Schema{
				"mode":               enumProp("live: made before the target bar closes. blind: a replay with a past cutoff.", "live", "blind"),
				"author":             {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxAuthor), Description: "Who predicts, for example claude."},
				"symbol":             strProp("EXCHANGE:TICKER, UPBIT:BTCKRW or BINANCE:BTCUSDT."),
				"tf":                 enumProp("Bar timeframe.", timeframes...),
				"cutoff_at":          rfc3339Prop("Blind only: the data the predictor saw ends here."),
				"target_bar_open_at": rfc3339Prop("Open time of the bar predicted, aligned to tf in UTC."),
				"kind":               enumProp("What is predicted about the target bar.", "close_above", "close_below", "touch_above", "touch_below"),
				"level":              {Type: "string", Pattern: decimalPattern, MaxLength: intPtr(40), Description: "Price level, exact decimal string."},
				"probability":        {Type: "string", Pattern: decimalPattern, MaxLength: intPtr(20), Description: "Probability the kind comes true, a decimal string from 0 to 1."},
				"invalidation":       {Type: "string", MaxLength: intPtr(predictions.MaxInvalidation), Description: "What would make the call wrong."},
				"rationale":          {Type: "string", MaxLength: intPtr(predictions.MaxRationale), Description: "Why."},
				"context":            {Type: "object", Description: "Optional JSON object, for example the pivot levels used. Write prices as strings: a JSON number may lose digits on the way in."},
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in predictionRecordIn) (*gmcp.CallToolResult, any, error) {
		if _, err := parseChartSymbol(in.Symbol); err != nil {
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
		row, err := store.Insert(ctx, p)
		if err != nil {
			return nil, nil, predictionStoreError(err)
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
		"symbol": strProp("EXCHANGE:TICKER filter."),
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
	Partial bool `json:"partial,omitempty"`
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

func registerChartBarsUntil(s *gmcp.Server, retro Retro, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles) {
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
func loadBarsUntil(ctx context.Context, retro Retro, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles, sym chartSymbol, tf string, step time.Duration, cutoff time.Time, count int, countOmitted bool) (source string, bars []chartBarOut, skipped int, note string, err error) {
	market, venue := stockRoute(sym.Exchange)
	switch {
	case market != "":
		bars, skipped, err = storedBarsUntil(ctx, stored, sym, market, venue, tf, cutoff, count)
		return "stored", bars, skipped, "", err
	case chart != nil:
		series, routeErr := chartapi.Route(sym.Exchange, sym.Ticker)
		if routeErr != nil {
			return "", nil, 0, "", toolErr(codeUnsupportedSymbol, "the chart API serves UPBIT:<BASE>KRW and BINANCE:<BASE>USDT")
		}
		bars, skipped, err = chartBarsUntil(ctx, chart, series, step, cutoff, count)
		if err != nil {
			return "", nil, 0, "", err
		}
		return "chart_api", bars, skipped, "", nil
	case sym.Exchange == "UPBIT":
		if retro == nil {
			return "", nil, 0, "", toolErr(codeNotConfigured, "the AT retro upstream is not configured")
		}
		bars, skipped, note, err = upbitBarsUntil(ctx, retro, upbit, sym.ATSymbol, tf, step, cutoff, count, countOmitted)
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
	rows, err := klines.ClosedUntil(ctx, ticker, tf, cutoff, count)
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

// chartBarsUntil reads the closed bars of series through the chart API, newest
// first from the cutoff, and returns them oldest first with the count of
// incomplete bars that were left out.
func chartBarsUntil(ctx context.Context, src chartapi.Source, series chartapi.Series, step time.Duration, cutoff time.Time, count int) ([]chartBarOut, int, error) {
	buckets, unknown, err := chartapi.Walk(ctx, src, series, step, cutoff, count)
	if err != nil {
		return nil, 0, toolErr(codeUpstream, "the chart API could not be read")
	}
	bars := make([]chartBarOut, 0, len(buckets))
	for _, b := range buckets {
		bars = append(bars, chartBarOut{OpenAt: b.OpenAt, CloseAt: b.CloseAt, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume})
	}
	return bars, unknown, nil
}

var kst = time.FixedZone("KST", 9*60*60)

const (
	barsWindowDays = 360 // under get_bars' 366-day range limit
	barsPageLimit  = 500
	barsMaxPages   = 8
	barsMaxWindows = 4
)

var errNoUpbitBars = toolErr(codeUpstream, "no closed Upbit bars could be read")

// upbitBarsUntil reads AT's stored crypto bars backwards from the cutoff's KST
// date, then fills missing slots in the requested window from Upbit.
func upbitBarsUntil(ctx context.Context, retro Retro, upbit *upbitCandles, atSymbol, tf string, step time.Duration, cutoff time.Time, count int, countOmitted bool) ([]chartBarOut, int, string, error) {
	cutoff = cutoff.UTC()
	if now := nowFunc().UTC(); now.Before(cutoff) {
		cutoff = now
	}
	found, missingOHLC, incomplete, err := storedUpbitBars(ctx, retro, atSymbol, tf, step, cutoff, count)
	if err != nil {
		return nil, 0, "", err
	}

	end := cutoff.Truncate(step)
	start := end.Add(-time.Duration(count) * step)
	coveredFrom, fillErr := upbit.fill(ctx, atSymbol, tf, step, start, end, count, found)
	bars := newestChartBars(found, count)
	if len(bars) == 0 {
		return nil, 0, "", errNoUpbitBars
	}

	note := ""
	if fillErr != nil {
		note = "Upbit public candles could not be read; some candle history may be missing"
		if coveredFrom.IsZero() {
			note = "Upbit public candles could not be read; only stored bars are available"
			unknown := 0
			counted := map[time.Time]bool{}
			for open := range missingOHLC {
				if _, known := found[open]; !known && !open.Before(bars[0].OpenAt) {
					unknown++
					counted[open] = true
				}
			}
			if incomplete {
				for open := start; open.Before(end); open = open.Add(step) {
					if _, known := found[open]; !known && !counted[open] {
						unknown++
					}
				}
			}
			return bars, unknown, note, nil
		}
	}

	// Chart bars report omitted slots in the requested window. Structure
	// rejects only slots whose absence the successful pages could not prove.
	unknown := 0
	for open := start; open.Before(end); open = open.Add(step) {
		if _, known := found[open]; !known && (incomplete || countOmitted || open.Before(coveredFrom)) {
			unknown++
		}
	}
	if fillErr != nil && !countOmitted {
		unknown = max(1, unknown)
	}
	return bars, unknown, note, nil
}

func storedUpbitBars(ctx context.Context, retro Retro, atSymbol, tf string, step time.Duration, cutoff time.Time, count int) (map[time.Time]chartBarOut, map[time.Time]bool, bool, error) {
	market := autotrader.GetBarsParamsMarket("crypto")
	toDay := kstDate(cutoff)
	found := map[time.Time]chartBarOut{}
	skipped := map[time.Time]bool{}
	incomplete := false
	for window := 0; window < barsMaxWindows && len(found) < count; window++ {
		// Read only the days the missing bars can span, plus margin; a gap in
		// the stored bars makes the next window reach further back.
		days := int(math.Ceil(float64(count-len(found))*step.Hours()/24)) + 2
		if days > barsWindowDays {
			days = barsWindowDays
		}
		fromDay := toDay.AddDate(0, 0, -(days - 1))
		var cursor *string
		for page := 0; page < barsMaxPages; page++ {
			limit := barsPageLimit
			res, err := retro.GetBars(ctx, &autotrader.GetBarsParams{
				Symbol: atSymbol, Market: &market, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
				From: openapi_types.Date{Time: fromDay}, To: openapi_types.Date{Time: toDay},
			})
			if err != nil {
				return nil, nil, false, toolErr(codeUpstream, "AT bars could not be read")
			}
			raw, err := json.Marshal(res)
			if err != nil {
				return nil, nil, false, toolErr(codeUpstream, "AT bars could not be read")
			}
			var decoded struct {
				Data       []autotrader.BarRow `json:"data"`
				NextCursor *string             `json:"next_cursor"`
				Unknowns   []struct {
					Field  string `json:"field"`
					Reason string `json:"reason"`
				} `json:"unknowns"`
			}
			if err := json.Unmarshal(raw, &decoded); err != nil {
				return nil, nil, false, toolErr(codeUpstream, "AT bars could not be read")
			}
			for _, unknown := range decoded.Unknowns {
				if unknown.Field == "data" && (unknown.Reason == "upstream_error" || unknown.Reason == "unavailable") {
					return nil, nil, false, toolErr(codeUpstream, "AT bars could not be read")
				}
				if (unknown.Field == "data" && unknown.Reason == "incomplete_evidence") ||
					(unknown.Field == "total" && unknown.Reason == "count_unavailable") {
					incomplete = true
				}
			}
			for _, row := range decoded.Data {
				if row.Venue != nil && !strings.EqualFold(*row.Venue, "upbit") {
					continue // another venue cannot stand in for a missing Upbit bar
				}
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
				found[open] = bar
			}
			if decoded.NextCursor == nil || *decoded.NextCursor == "" {
				break
			}
			cursor = decoded.NextCursor
			if page == barsMaxPages-1 {
				return nil, nil, false, toolErr(codeUpstream, "AT returned more pages than one read follows")
			}
		}
		toDay = fromDay.AddDate(0, 0, -1)
	}
	return found, skipped, incomplete, nil
}

func missingRequiredUpbitOpens(bars map[time.Time]chartBarOut, cutoff time.Time, step time.Duration, count int) bool {
	if count <= 0 {
		return false
	}
	last := cutoff.Add(-step).Truncate(step)
	for i := 0; i < count; i++ {
		if _, ok := bars[last.Add(-time.Duration(i)*step)]; !ok {
			return true
		}
	}
	return false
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

func registerChartPredictionScores(s *gmcp.Server, store PredictionStore, retro Retro, klines KlineReader, chart chartapi.Source) {
	yes := true
	var reader predictionscore.Reader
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
		source = "Bars come from the fillwire chart API (UPBIT:<BASE>KRW and BINANCE:<BASE>USDT symbols); other symbols are not scored."
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_prediction_scores",
		Description: "Score stored chart predictions against their target bar, computed now from bars; nothing is stored. " +
			"Filters and ordering are those of chart_prediction_list. result is hit, miss, pending (the target bar has not closed) or unknown (the bar is missing, stored without prices or only partly covered; never counted as a miss), each with a reason. " +
			"close_above hits when the target close is above level, close_below when it is below (equal is a miss); touch_above hits when the target high is at or above level, touch_below when the target low is at or below it. " +
			"aggregates are per (mode, symbol, tf, author) over the returned rows; live and blind are never summed. hit_rate is hits over hits plus misses; avg_probability is the mean over all rows of the group; brier is the mean of (probability - outcome)^2 over hit and miss rows. Both are null while nothing is scored. " + source,
		InputSchema: predictionListSchema(),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in predictionListIn) (*gmcp.CallToolResult, any, error) {
		f, err := in.filter()
		if err != nil {
			return nil, nil, err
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
