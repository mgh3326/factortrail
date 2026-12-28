package mcp

import (
	"context"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/plancontext"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/tradeplanscore"
)

// TradePlanStore is the Factortrail-owned trade plan record (hk 8845). The
// three trade_plan tools are listed only when Options.TradePlans is set.
type TradePlanStore interface {
	InsertPlan(context.Context, predictions.TradePlan) (predictions.PlanRow, error)
	ListPlans(context.Context, predictions.PlanFilter) ([]predictions.PlanRow, error)
}

// planBars reads closed bars with their volume for the context snapshot:
// UPBIT from stored bars, BINANCE from public klines, stocks from stored daily bars.
func planBars(retro GetBarsReader, klines KlineReader, stocks chartseries.Source) plancontext.Bars {
	return func(ctx context.Context, sym predictionscore.Symbol, tf string, cutoff time.Time, count int) ([]plancontext.Bar, error) {
		var rows []chartBarOut
		var source string
		var err error
		switch sym.Exchange {
		case "UPBIT":
			if retro == nil {
				return nil, toolErr(codeNotConfigured, "the AT retro upstream is not configured")
			}
			source = "auto_trader"
			closedThrough := cutoff
			if now := nowFunc(); now.Before(closedThrough) {
				closedThrough = now
			}
			// Public candles lack receipt evidence for the point-in-time snapshot.
			var stored map[time.Time]chartBarOut
			stored, _, err = storedUpbitBars(ctx, retro, sym.ATSymbol, tf, predictions.Timeframes[tf], closedThrough, count)
			rows = newestChartBars(stored, count)
		case "BINANCE":
			if klines == nil {
				return nil, toolErr(codeNotConfigured, "the Binance kline reader is not configured")
			}
			source = "binance_public"
			rows, err = binanceBarsUntil(ctx, klines, sym.Ticker, tf, cutoff, count)
		default:
			market, venue := chartseries.StockRoute(sym.Exchange)
			if market == "" {
				return nil, toolErr(codeUnsupportedSymbol, "no bar source for the symbol")
			}
			source = "stored"
			if now := nowFunc(); now.Before(cutoff) {
				cutoff = now
			}
			rows, _, err = storedBarsUntil(ctx, stocks, sym, market, venue, tf, time.Time{}, cutoff, count)
		}
		if err != nil {
			return nil, err
		}
		out := make([]plancontext.Bar, 0, len(rows))
		for _, r := range rows {
			out = append(out, plancontext.Bar{OpenAt: r.OpenAt, CloseAt: r.CloseAt, Volume: r.Volume, Partial: r.Partial, Source: source})
		}
		return out, nil
	}
}

type tradePlanRecordIn struct {
	AuthorKind  string   `json:"author_kind"`
	Author      string   `json:"author"`
	Symbol      string   `json:"symbol"`
	TF          string   `json:"tf"`
	Side        string   `json:"side"`
	PublishedAt string   `json:"published_at"`
	SourceRef   string   `json:"source_ref,omitempty"`
	EntryLow    string   `json:"entry_low"`
	EntryHigh   string   `json:"entry_high"`
	EntryRule   string   `json:"entry_rule"`
	Stop        string   `json:"stop"`
	Targets     []string `json:"targets"`
	Partial     string   `json:"partial,omitempty"`
	ExpiresAt   string   `json:"expires_at"`
	Rationale   string   `json:"rationale,omitempty"`
	// Ladder splits the entry into limit levels (hk 8863).
	Ladder []tradePlanLadderIn `json:"ladder,omitempty"`
}

type tradePlanLadderIn struct {
	Price  string `json:"price"`
	Weight string `json:"weight"`
}

func decimalProp(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Pattern: decimalPattern, MaxLength: intPtr(40), Description: desc}
}

// liveReserve is the part of the live window kept for the insert itself.
var liveReserve = 10 * time.Second

const stockPlanRules = "Stocks (KRX, NASDAQ, NYSE, AMEX) require 1d and 1 to 260 regular sessions opening at or after published_at and closing by expires_at. "

func registerTradePlanRecord(s *gmcp.Server, store TradePlanStore, builder plancontext.Builder) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "trade_plan_record",
		Description: stockPlanRules + "Append one virtual trade plan and return the stored row. A plan is a zone, a stop and one to three targets that an author made public at published_at. " +
			"The server clock sets created_at; record_mode is live when created_at is at most five minutes after published_at, otherwise retro, computed by the database, never supplied. " +
			"The server also stores a context snapshot of what was known at published_at (last closed bar's volume against its 20-bar average, funding rate and open interest from AT's market-context read), each value with its source, event time and first-received time, or the reason it is unavailable; a value first received after published_at is stored with backfilled=true. " +
			"Prices are exact decimal strings. A long's stop is below entry_low and its targets rise above entry_high; a short is the mirror. " +
			"An optional ladder splits the entry into limit levels, each {price, weight}: one to five distinct prices inside or at the entry zone and positive weights that sum to exactly 1 (for an order block, 0.25 at the top, 0.25 in the middle, 0.5 at the bottom). A ladder needs entry_rule touch. Rows are append-only.",
		InputSchema: closedObject(
			[]string{"author_kind", "author", "symbol", "tf", "side", "published_at", "entry_low", "entry_high", "entry_rule", "stop", "targets", "expires_at"},
			map[string]*jsonschema.Schema{
				"author_kind":  enumProp("Who made the plan.", predictions.AuthorOperator, predictions.AuthorClaude, predictions.AuthorAnalyst, predictions.AuthorRule),
				"author":       {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxAuthor), Description: "For example 쉽알남 or channel-v1."},
				"symbol":       strProp(predictionSymbols),
				"tf":           enumProp("Timeframe of the bars the plan is scored on. Stocks require 1d.", timeframes...),
				"side":         enumProp("long or short.", predictions.SideLong, predictions.SideShort),
				"published_at": rfc3339Prop("When the plan was made public or known; scoring uses only bars that open at or after it."),
				"source_ref":   {Type: "string", MaxLength: intPtr(predictions.MaxSourceRef), Description: "A URL or document key."},
				"entry_low":    decimalProp("Low edge of the entry zone."),
				"entry_high":   decimalProp("High edge of the entry zone. A long fills at entry_high, a short at entry_low."),
				"entry_rule": enumProp("touch: any bar trading into the zone fills. close_back: a bar touches the zone and that bar or a later one closes back beyond the zone edge on the favourable side (above entry_high for a long, below entry_low for a short).",
					predictions.RuleTouch, predictions.RuleCloseBack),
				"stop": decimalProp("Stop price."),
				"targets": {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(predictions.MaxTargets), Items: decimalProp("Target price."),
					Description: "One to three targets in the order they are reached: rising for a long, falling for a short."},
				"partial": enumProp("none (default): the whole position leaves at the last target. half_at_t1_then_stop_to_entry: half leaves at the first target and the stop of the rest moves to the entry price from the next bar on.",
					predictions.PartialNone, predictions.PartialHalf),
				"expires_at": rfc3339Prop("When the plan lapses; an open position is then marked to the last close."),
				"rationale":  {Type: "string", MaxLength: intPtr(predictions.MaxRationale), Description: "Why."},
				"ladder": {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(predictions.MaxLadderLevels),
					Description: "Optional entry levels. Each fills when price trades through it after published_at; unfilled levels count 0. Omit for the single zone.",
					Items: closedObject([]string{"price", "weight"}, map[string]*jsonschema.Schema{
						"price":  decimalProp("Limit price of the level, inside or at [entry_low, entry_high]."),
						"weight": decimalProp("Share of the position this level takes, above 0; all weights sum to 1."),
					})},
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in tradePlanRecordIn) (*gmcp.CallToolResult, any, error) {
		sym, err := predictionscore.ParsePredictionSymbol(in.Symbol)
		if err != nil {
			return nil, nil, toolErr(codeUnsupportedSymbol, predictionSymbols)
		}
		published, err := time.Parse(time.RFC3339, in.PublishedAt)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "published_at must be RFC3339")
		}
		expires, err := time.Parse(time.RFC3339, in.ExpiresAt)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "expires_at must be RFC3339")
		}
		p := predictions.TradePlan{
			AuthorKind: in.AuthorKind, Author: in.Author, Symbol: in.Symbol, TF: in.TF, Side: in.Side,
			PublishedAt: published.UTC(), SourceRef: in.SourceRef, EntryLow: in.EntryLow, EntryHigh: in.EntryHigh,
			EntryRule: in.EntryRule, Stop: in.Stop, Targets: in.Targets, Partial: in.Partial, ExpiresAt: expires.UTC(), Rationale: in.Rationale,
		}
		for _, l := range in.Ladder {
			p.Ladder = append(p.Ladder, predictions.LadderLevel{Price: l.Price, Weight: l.Weight})
		}
		if p.Partial == "" {
			p.Partial = predictions.PartialNone
		}
		if err := p.Validate(); err != nil {
			return nil, nil, predictionStoreError(err)
		}
		if market, _ := chartseries.StockRoute(sym.Exchange); market != "" {
			n := len(tradeplanscore.StockSessions(market, p.PublishedAt, p.ExpiresAt))
			switch {
			case n == 0:
				return nil, nil, toolErr(codeInvalidArgument, "a stock plan needs at least 1 whole regular session")
			case n > tradeplanscore.MaxStockSessions:
				return nil, nil, toolErr(codeInvalidArgument, "a stock plan allows at most 260 regular sessions")
			}
		}
		// record_mode is judged at the insert against published_at + LiveWindow, and the
		// row cannot be corrected afterwards: a slow context fetch must not turn a plan
		// recorded in the window into retro. While the window is open the build stops
		// liveReserve before it closes, or at once when less than that is left; parts
		// it did not finish are stored as unavailable.
		buildCtx := ctx
		now := time.Now()
		if closes := p.PublishedAt.Add(predictions.LiveWindow); now.Before(closes) {
			var cancel context.CancelFunc
			buildCtx, cancel = context.WithDeadline(ctx, closes.Add(-liveReserve))
			defer cancel()
		}
		snapshot, err := builder.Build(buildCtx, p)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "the context snapshot could not be built")
		}
		p.Context = snapshot
		row, err := store.InsertPlan(ctx, p)
		if err != nil {
			return nil, nil, writeUnsaved(predictionStoreError(err), "trade_plan_list")
		}
		return nil, row, nil
	})
}

type tradePlanListIn struct {
	Symbol     string  `json:"symbol,omitempty"`
	AuthorKind string  `json:"author_kind,omitempty"`
	Author     string  `json:"author,omitempty"`
	RecordMode string  `json:"record_mode,omitempty"`
	From       *string `json:"from,omitempty"`
	To         *string `json:"to,omitempty"`
	Limit      *int    `json:"limit,omitempty"`
}

func tradePlanListSchema() *jsonschema.Schema {
	return closedObject(nil, map[string]*jsonschema.Schema{
		"symbol":      strProp(predictionSymbols),
		"author_kind": enumProp("Author kind filter.", predictions.AuthorOperator, predictions.AuthorClaude, predictions.AuthorAnalyst, predictions.AuthorRule),
		"author":      {Type: "string", MaxLength: intPtr(predictions.MaxAuthor), Description: "Author filter."},
		"record_mode": enumProp("live or retro.", predictions.RecordLive, predictions.RecordRetro),
		"from":        rfc3339Prop("Earliest created_at, inclusive."),
		"to":          rfc3339Prop("Latest created_at, exclusive."),
		"limit":       intProp("Rows to return, 1 to 200. Default 50.", 1, predictions.MaxListLimit),
	})
}

func (in tradePlanListIn) filter() (predictions.PlanFilter, error) {
	if in.Symbol != "" {
		if err := validatePredictionSymbol(in.Symbol); err != nil {
			return predictions.PlanFilter{}, err
		}
	}
	base, err := predictionListIn{From: in.From, To: in.To, Limit: in.Limit}.filter()
	if err != nil {
		return predictions.PlanFilter{}, err
	}
	return predictions.PlanFilter{
		Symbol: in.Symbol, AuthorKind: in.AuthorKind, Author: in.Author, RecordMode: in.RecordMode,
		From: base.From, To: base.To, Limit: base.Limit,
	}, nil
}

type tradePlanListOut struct {
	Count int                   `json:"count"`
	Plans []predictions.PlanRow `json:"plans"`
}

func registerTradePlanList(s *gmcp.Server, store TradePlanStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "trade_plan_list",
		Description: stockPlanRules + "List stored trade plans, newest first by created_at, with their record_mode, context snapshot and, for a plan with an entry ladder, its levels (ladder: price and weight). from is inclusive and to exclusive, both on created_at. Decimals are strings.",
		InputSchema: tradePlanListSchema(),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in tradePlanListIn) (*gmcp.CallToolResult, any, error) {
		f, err := in.filter()
		if err != nil {
			return nil, nil, err
		}
		rows, err := store.ListPlans(ctx, f)
		if err != nil {
			return nil, nil, predictionStoreError(err)
		}
		return nil, tradePlanListOut{Count: len(rows), Plans: rows}, nil
	})
}

type tradePlanScoresOut struct {
	Count             int                        `json:"count"`
	ScoredAt          time.Time                  `json:"scored_at"`
	Plans             []tradeplanscore.Scored    `json:"plans"`
	Aggregates        []tradeplanscore.Aggregate `json:"aggregates"`
	ContextAggregates []tradeplanscore.Aggregate `json:"context_aggregates"`
}

func registerTradePlanScores(s *gmcp.Server, store TradePlanStore, retro GetBarsReader, klines KlineReader, stored chartseries.Source) {
	yes := true
	reader := predictionscore.Reader{Stored: stored}
	if retro != nil {
		reader.AT = retro
	}
	if klines != nil {
		reader.Klines = klines
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "trade_plan_scores",
		Description: "Score stored trade plans against bars, computed now; nothing is stored. Filters and ordering are those of trade_plan_list. " +
			stockPlanRules + "Stock bars are scored at the daily end (20:00 KST or US regular close). A missing bar waits up to 24 hours with target_bar_not_stored. " +
			"Only bars that open at or after published_at are used, up to expires_at or now. state is pending (not filled, not expired), not_triggered (expired without a fill, or voided), open, stopped, target_hit (targets_hit says how many), expired_open (marked to the last close), ambiguous (one bar reached the stop and a target; no R) or unknown (a bar needed before the outcome was decided is missing or only partly covered; never a loss). " +
			"With touch the entry price is the zone edge (a long's entry_high, a short's entry_low) and the first bar overlapping the zone fills; that bar decides only a stop (alone) or an ambiguity, a target in it is not credited. With close_back the entry price is the close of the first bar, at or after a touch, that closes beyond the zone edge (risk and R are measured from it; a close already at or beyond the first target is no trade), and judging starts with the next bar; reaching the stop after the touch and before that close voids the plan. " +
			"After the fill a bar that reaches the stop and the next target is ambiguous. R = (exit - entry) / (entry - stop), mirrored for a short; without a partial rule the whole position leaves at the last target, with half_at_t1_then_stop_to_entry half leaves at the first and the rest's stop is the entry price from the next bar on (R is the half-weighted sum). " +
			"A plan with an entry ladder (touch rule only) has limit levels instead of one fill: a level fills at its own price on the first bar that trades through it (a long's low at or below it, a short's high at or above it; the first fill also needs the bar to overlap the zone), a bar that fills a level decides only a stop or an ambiguity and credits no target, levels not reached count 0. ladder_fills lists every level with filled and fill_bar_open_at and filled_weight is the weight that filled (0 to 1). entry_price is then the weight-averaged price of the filled levels and R is measured from that average on the filled part (it is not scaled by filled_weight); half_at_t1_then_stop_to_entry moves the stop to the average filled at the first target. Plans without a ladder are scored as before. " +
			"aggregates are per (record_mode, author_kind, author, symbol): plans, entered, triggered_rate = entered / (entered + not_triggered), win_rate = wins (R above zero) / decided (stopped, target_hit, expired_open), avg_r, and the ambiguous, unknown, open and pending counts. " +
			"context_aggregates split the same counts by context bucket (funding lt0/ge0/na and volume below_avg/above_avg/na, from the snapshot stored with each plan) per (record_mode, author_kind, author); a backfilled value is na for a live plan and suffixed _backfilled for a retro one. Live and retro are never summed.",
		InputSchema: tradePlanListSchema(),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in tradePlanListIn) (*gmcp.CallToolResult, any, error) {
		f, err := in.filter()
		if err != nil {
			return nil, nil, err
		}
		rows, err := store.ListPlans(ctx, f)
		if err != nil {
			return nil, nil, predictionStoreError(err)
		}
		now := nowFunc().UTC()
		report := tradeplanscore.Score(ctx, reader, rows, now)
		return nil, tradePlanScoresOut{Count: len(rows), ScoredAt: now, Plans: report.Rows, Aggregates: report.Aggregates, ContextAggregates: report.BucketAggregates}, nil
	})
}

// marketContextOf returns the AT market-context reader of the process, or nil.
func marketContextOf(latest *autotrader.MinuteRequests) plancontext.MarketContext {
	if latest == nil {
		return nil
	}
	return latest
}
