package mcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	openapi_types "github.com/oapi-codegen/runtime/types"

	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// Retro is the upstream the retro tools read from. *autotrader.Provider is
// the production implementation. Each tool calls exactly one of these
// methods, once; no tool argument selects the method, a URL or a path.
type Retro interface {
	RetroDay(context.Context, *autotrader.RetroDayParams) (autotrader.Result, error)
	RetroSymbol(context.Context, *autotrader.RetroSymbolParams) (autotrader.Result, error)
	RetroFunnel(context.Context, *autotrader.RetroFunnelParams) (autotrader.Result, error)
	RetroScoreboard(context.Context, *autotrader.RetroScoreboardParams) (autotrader.Result, error)
	RetroPositions(context.Context, *autotrader.RetroPositionsParams) (autotrader.Result, error)
	MockExperiments(context.Context, *autotrader.MockExperimentsParams) (autotrader.Result, error)
	MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error)
	GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)
	DataGaps(context.Context, *autotrader.DataGapsParams) (autotrader.Result, error)
	RetroTrades(context.Context, *autotrader.RetroTradesParams) (autotrader.Result, error)
	RetroDecisions(context.Context, *autotrader.RetroDecisionsParams) (autotrader.Result, error)
	RetroTimeline(context.Context, *autotrader.RetroTimelineParams) (autotrader.Result, error)
}

// MockRetro is the narrow source for mock_experiments and mock_round_trips.
// *autotrader.Provider and *boarddata.Postgres both implement it. The source
// is chosen at these two tools' registration; it does not make the general
// upstream configured.
type MockRetro interface {
	MockExperiments(context.Context, *autotrader.MockExperimentsParams) (autotrader.Result, error)
	MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error)
}

// errNoUpstream is what a retro tool answers when the process started without
// the upstream settings.
var errNoUpstream = errors.New("retro upstream is not configured")

// Tool inputs. Each field is one query parameter of the pinned contract, with
// the same name and constraints (see the schema helpers below); the schemas
// are written out, not inferred, so they match the contract exactly.

type retroDayIn struct {
	Market string  `json:"market"`
	Date   string  `json:"date"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type retroSymbolIn struct {
	Symbol string  `json:"symbol"`
	Market string  `json:"market"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type retroFunnelIn struct {
	Market string  `json:"market"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type retroScoreboardIn struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type retroPositionsIn struct {
	CutoffDate string  `json:"cutoff_date"`
	Limit      *int    `json:"limit,omitempty"`
	Cursor     *string `json:"cursor,omitempty"`
}

type mockExperimentsIn struct {
	StrategyID *string `json:"strategy_id,omitempty"`
	Limit      *int    `json:"limit,omitempty"`
	Cursor     *string `json:"cursor,omitempty"`
}

type mockRoundTripsIn struct {
	StrategyID *string                               `json:"strategy_id,omitempty"`
	Venue      *autotrader.MockRoundTripsParamsVenue `json:"venue,omitempty"`
	Limit      *int                                  `json:"limit,omitempty"`
	Cursor     *string                               `json:"cursor,omitempty"`
}

type getBarsIn struct {
	Symbol string  `json:"symbol"`
	Market string  `json:"market"`
	Tf     string  `json:"tf"`
	From   string  `json:"from"`
	To     string  `json:"to"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type retroTradesIn struct {
	From     string  `json:"from"`
	To       string  `json:"to"`
	Market   *string `json:"market,omitempty"`
	Strategy *string `json:"strategy,omitempty"`
	Limit    *int    `json:"limit,omitempty"`
	Cursor   *string `json:"cursor,omitempty"`
}

type retroDecisionsIn struct {
	From   string  `json:"from"`
	To     string  `json:"to"`
	Market *string `json:"market,omitempty"`
	Symbol *string `json:"symbol,omitempty"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type retroTimelineIn struct {
	Market string  `json:"market"`
	Date   string  `json:"date"`
	Symbol *string `json:"symbol,omitempty"`
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

type dataGapsIn struct {
	Limit  *int    `json:"limit,omitempty"`
	Cursor *string `json:"cursor,omitempty"`
}

// Schema helpers: the contract's parameter types.

func strProp(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Description: desc}
}

func dateProp(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Format: "date", Pattern: `^\d{4}-\d{2}-\d{2}$`, Description: desc}
}

func limitProp() *jsonschema.Schema {
	one, max := 1.0, 500.0
	return &jsonschema.Schema{Type: "integer", Minimum: &one, Maximum: &max,
		Description: "Rows per page, 1 to 500. The upstream default is 100."}
}

func cursorProp() *jsonschema.Schema {
	n := 128
	return &jsonschema.Schema{Type: "string", Pattern: `^[A-Za-z0-9_.:\-]+$`, MaxLength: &n,
		Description: "Opaque cursor from a previous response's next_cursor."}
}

// objectSchema builds the closed schema of a paged tool: props plus limit and
// cursor.
func objectSchema(required []string, props map[string]*jsonschema.Schema) *jsonschema.Schema {
	props["limit"] = limitProp()
	props["cursor"] = cursorProp()
	return closedSchema(required, props)
}

// closedSchema builds a closed object schema: unknown arguments are refused.
func closedSchema(required []string, props map[string]*jsonschema.Schema) *jsonschema.Schema {
	return &jsonschema.Schema{
		Type:                 "object",
		Properties:           props,
		Required:             required,
		AdditionalProperties: &jsonschema.Schema{Not: &jsonschema.Schema{}},
	}
}

func parseDate(field, v string) (openapi_types.Date, error) {
	t, err := time.Parse(time.DateOnly, v)
	if err != nil {
		return openapi_types.Date{}, fmt.Errorf("%s must be a date as YYYY-MM-DD", field)
	}
	return openapi_types.Date{Time: t}, nil
}

// addRetroTool registers one read-only tool. call runs the tool's one fixed
// operation; its result is returned as the structured content unchanged.
func addRetroTool[In any](s *gmcp.Server, b Retro, name, desc string, schema *jsonschema.Schema,
	call func(context.Context, Retro, In) (autotrader.Result, error)) {
	openWorld := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        name,
		Description: desc,
		InputSchema: schema,
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &openWorld},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in In) (*gmcp.CallToolResult, any, error) {
		if b == nil {
			return nil, nil, errNoUpstream
		}
		res, err := call(ctx, b, in)
		if err != nil {
			return nil, nil, err
		}
		return nil, res, nil
	})
}

const retroNote = " Read-only. Unknown values stay null with a reason; they are never zero."

const orderStatusNote = "Order status is filled, partially_filled, working, cancelled, expired, rejected or unresolved; unresolved is an order from an earlier day with no evidence of how it ended."

func registerRetroDay(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_day",
		"One trading day's chain from candidate to order, fill and holding for a market. "+orderStatusNote+retroNote,
		objectSchema([]string{"market", "date"}, map[string]*jsonschema.Schema{
			"market": strProp("Market code."),
			"date":   dateProp("Trading date, YYYY-MM-DD."),
		}),
		func(ctx context.Context, b Retro, in retroDayIn) (autotrader.Result, error) {
			d, err := parseDate("date", in.Date)
			if err != nil {
				return nil, err
			}
			return b.RetroDay(ctx, &autotrader.RetroDayParams{Market: in.Market, Date: d, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerRetroSymbol(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_symbol",
		"One symbol's entries, adds, partial sells and holdings over a date range of at most 366 days. "+orderStatusNote+retroNote,
		objectSchema([]string{"symbol", "market", "from", "to"}, map[string]*jsonschema.Schema{
			"symbol": strProp("Symbol."),
			"market": marketProp(),
			"from":   dateProp("First date, YYYY-MM-DD."),
			"to":     dateProp("Last date, YYYY-MM-DD, inclusive."),
		}),
		func(ctx context.Context, b Retro, in retroSymbolIn) (autotrader.Result, error) {
			from, err := parseDate("from", in.From)
			if err != nil {
				return nil, err
			}
			to, err := parseDate("to", in.To)
			if err != nil {
				return nil, err
			}
			market := autotrader.RetroSymbolParamsMarket(in.Market)
			return b.RetroSymbol(ctx, &autotrader.RetroSymbolParams{Symbol: in.Symbol, Market: &market, From: from, To: to, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerRetroFunnel(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_funnel",
		"Stage counts and fill rates for one cohort of a market over a date range of at most 366 days."+retroNote,
		objectSchema([]string{"market", "from", "to"}, map[string]*jsonschema.Schema{
			"market": strProp("Market code."),
			"from":   dateProp("First date, YYYY-MM-DD."),
			"to":     dateProp("Last date, YYYY-MM-DD, inclusive."),
		}),
		func(ctx context.Context, b Retro, in retroFunnelIn) (autotrader.Result, error) {
			from, err := parseDate("from", in.From)
			if err != nil {
				return nil, err
			}
			to, err := parseDate("to", in.To)
			if err != nil {
				return nil, err
			}
			return b.RetroFunnel(ctx, &autotrader.RetroFunnelParams{Market: in.Market, From: from, To: to, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerRetroScoreboard(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_scoreboard",
		"Account, market and sleeve performance over a date range of at most 366 days, with the basis of each figure: accounts use Modified Dietz, markets cover holdings only, and sleeves are attributed P&L over an unchanged budget."+retroNote,
		objectSchema([]string{"from", "to"}, map[string]*jsonschema.Schema{
			"from": dateProp("First date, YYYY-MM-DD."),
			"to":   dateProp("Last date, YYYY-MM-DD, inclusive."),
		}),
		func(ctx context.Context, b Retro, in retroScoreboardIn) (autotrader.Result, error) {
			from, err := parseDate("from", in.From)
			if err != nil {
				return nil, err
			}
			to, err := parseDate("to", in.To)
			if err != nil {
				return nil, err
			}
			return b.RetroScoreboard(ctx, &autotrader.RetroScoreboardParams{From: from, To: to, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerRetroPositions(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_positions",
		"Positions held at a cutoff date, with cost basis and lot state. Each row includes market and broker codes."+retroNote,
		objectSchema([]string{"cutoff_date"}, map[string]*jsonschema.Schema{
			"cutoff_date": dateProp("Cutoff date, YYYY-MM-DD."),
		}),
		func(ctx context.Context, b Retro, in retroPositionsIn) (autotrader.Result, error) {
			d, err := parseDate("cutoff_date", in.CutoffDate)
			if err != nil {
				return nil, err
			}
			return b.RetroPositions(ctx, &autotrader.RetroPositionsParams{CutoffDate: d, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerMockExperiments(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "mock_experiments",
		"Mock experiments and their planned, sent and filled counts."+retroNote,
		objectSchema(nil, map[string]*jsonschema.Schema{
			"strategy_id": strProp("Strategy identifier."),
		}),
		func(ctx context.Context, b Retro, in mockExperimentsIn) (autotrader.Result, error) {
			return b.MockExperiments(ctx, &autotrader.MockExperimentsParams{StrategyId: in.StrategyID, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerMockRoundTrips(s *gmcp.Server, b Retro) {
	venue := strProp("Paper or demo venue.")
	venue.Enum = []any{
		string(autotrader.MockRoundTripsParamsVenueAlpacaPaper),
		string(autotrader.MockRoundTripsParamsVenueAlpacaPaperCrypto),
		string(autotrader.MockRoundTripsParamsVenueBinanceSpotDemo),
		string(autotrader.MockRoundTripsParamsVenueBinanceFuturesDemo),
	}
	addRetroTool(s, b, "mock_round_trips",
		"Mock strategy round trips on paper or demo venues, with leg details."+retroNote,
		objectSchema(nil, map[string]*jsonschema.Schema{
			"strategy_id": strProp("Strategy identifier."),
			"venue":       venue,
		}),
		func(ctx context.Context, b Retro, in mockRoundTripsIn) (autotrader.Result, error) {
			return b.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{
				StrategyId: in.StrategyID, Venue: in.Venue, Limit: in.Limit, Cursor: in.Cursor,
			})
		})
}

func registerGetBars(s *gmcp.Server, b Retro) {
	tf := strProp("Bar timeframe.")
	tf.Enum = []any{"1m", "5m", "60m", "1d", "15m", "1h", "4h"}
	addRetroTool(s, b, "get_bars",
		"Price bars for a symbol over a date range of at most 366 days, with source, venue and adjustment basis."+retroNote,
		objectSchema([]string{"symbol", "market", "tf", "from", "to"}, map[string]*jsonschema.Schema{
			"symbol": strProp("Symbol."),
			"market": marketProp(),
			"tf":     tf,
			"from":   dateProp("First date, YYYY-MM-DD."),
			"to":     dateProp("Last date, YYYY-MM-DD, inclusive."),
		}),
		func(ctx context.Context, b Retro, in getBarsIn) (autotrader.Result, error) {
			from, err := parseDate("from", in.From)
			if err != nil {
				return nil, err
			}
			to, err := parseDate("to", in.To)
			if err != nil {
				return nil, err
			}
			market := autotrader.GetBarsParamsMarket(in.Market)
			return b.GetBars(ctx, &autotrader.GetBarsParams{Symbol: in.Symbol, Market: &market, Tf: autotrader.GetBarsParamsTf(in.Tf), From: from, To: to, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func marketProp() *jsonschema.Schema {
	s := strProp("Market code.")
	s.Enum = []any{"kr", "us", "crypto"}
	return s
}

func registerRetroTrades(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_trades",
		"Closed live trades over an inclusive date range of at most 366 days; return_rate is pnl_pct in percent. Dates are KST. entry_at is when the journal entry was created. Values are session-recorded inference."+retroNote,
		objectSchema([]string{"from", "to"}, map[string]*jsonschema.Schema{
			"from":     dateProp("First date, YYYY-MM-DD."),
			"to":       dateProp("Last date, YYYY-MM-DD, inclusive."),
			"market":   marketProp(),
			"strategy": &jsonschema.Schema{Type: "string", Pattern: `^[A-Za-z0-9_.:\-]+$`, MaxLength: intPtr(64), Description: "Strategy code."},
		}),
		func(ctx context.Context, b Retro, in retroTradesIn) (autotrader.Result, error) {
			from, err := parseDate("from", in.From)
			if err != nil {
				return nil, err
			}
			to, err := parseDate("to", in.To)
			if err != nil {
				return nil, err
			}
			var market *autotrader.RetroTradesParamsMarket
			if in.Market != nil {
				v := autotrader.RetroTradesParamsMarket(*in.Market)
				market = &v
			}
			return b.RetroTrades(ctx, &autotrader.RetroTradesParams{From: from, To: to, Market: market, Strategy: in.Strategy, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func intPtr(n int) *int { return &n }

func registerRetroDecisions(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_decisions",
		"One row per recorded trading decision whose decision date falls in the KST date window of at most 366 days, with its candidate, order, fill, costs, excursions and retrospective link. Each value is recorded or derived, and a missing one carries a reason."+retroNote,
		objectSchema([]string{"from", "to"}, map[string]*jsonschema.Schema{
			"from":   dateProp("First date of the KST window, YYYY-MM-DD."),
			"to":     dateProp("Last date of the KST window, YYYY-MM-DD."),
			"market": marketProp(),
			"symbol": &jsonschema.Schema{Type: "string", Pattern: `^[A-Za-z0-9_.:/\-]{1,32}$`, Description: "Symbol."},
		}),
		func(ctx context.Context, b Retro, in retroDecisionsIn) (autotrader.Result, error) {
			from, err := parseDate("from", in.From)
			if err != nil {
				return nil, err
			}
			to, err := parseDate("to", in.To)
			if err != nil {
				return nil, err
			}
			var market *autotrader.RetroDecisionsParamsMarket
			if in.Market != nil {
				v := autotrader.RetroDecisionsParamsMarket(*in.Market)
				market = &v
			}
			return b.RetroDecisions(ctx, &autotrader.RetroDecisionsParams{From: from, To: to, Market: market, Symbol: in.Symbol, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerRetroTimeline(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "retro_timeline",
		"Per-symbol evidence for one KST trading date and market: the observation, screener pick, decision, proposal, order and fill events behind each symbol's closed state, with the day's coverage. The state admitted_no_record means no decision was recorded, not a hold; a null state means a source could not be read. Rows and events are returned as the upstream gives them."+retroNote,
		objectSchema([]string{"market", "date"}, map[string]*jsonschema.Schema{
			"market": marketProp(),
			"date":   dateProp("KST trading date, YYYY-MM-DD."),
			"symbol": &jsonschema.Schema{Type: "string", Pattern: `^[A-Za-z0-9_.:/\-]{1,32}$`, Description: "Symbol."},
		}),
		func(ctx context.Context, b Retro, in retroTimelineIn) (autotrader.Result, error) {
			d, err := parseDate("date", in.Date)
			if err != nil {
				return nil, err
			}
			market := autotrader.RetroTimelineParamsMarket(in.Market)
			return b.RetroTimeline(ctx, &autotrader.RetroTimelineParams{Market: market, Date: d, Symbol: in.Symbol, Limit: in.Limit, Cursor: in.Cursor})
		})
}

func registerDataGaps(s *gmcp.Server, b Retro) {
	addRetroTool(s, b, "data_gaps",
		"Datasets with missing, stale or unsupported data, so a conclusion can be judged as unsafe."+retroNote,
		objectSchema(nil, map[string]*jsonschema.Schema{}),
		func(ctx context.Context, b Retro, in dataGapsIn) (autotrader.Result, error) {
			return b.DataGaps(ctx, &autotrader.DataGapsParams{Limit: in.Limit, Cursor: in.Cursor})
		})
}
