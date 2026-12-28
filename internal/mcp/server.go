// Package mcp serves the Factortrail MCP server: the SDK's stateless
// Streamable HTTP handler, a static profile table and the Host and Origin
// checks that belong to the transport. Authentication is not here; callers
// wrap the handler (see internal/auth) so a request is verified before the
// SDK sees it.
package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"time"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/plancontext"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// DisplayName is the server name MCP clients show.
const DisplayName = "Factortrail"

// maxRequestBody bounds one JSON-RPC request. Tool arguments are small.
const maxRequestBody = 1 << 20

// Options configures NewHandler.
type Options struct {
	// Profile names the tool profile to serve. It is required.
	Profile string
	// Version is the build revision reported to clients.
	Version string
	// PublicHost is the one trusted public Host header value (for example
	// "tools.example.com") when the server runs behind a reverse proxy on
	// loopback. Empty keeps the SDK's DNS-rebinding protection on.
	PublicHost string
	// Latest enables the symbol price tools.
	Latest *autotrader.MinuteRequests
	// Retro is the upstream of the retro tools. Nil leaves the tools listed;
	// each then answers that the upstream is not configured.
	Retro Retro
	// MockRetro optionally serves only mock_experiments and mock_round_trips
	// (for example from the DB reader through its two mock methods). It does
	// not make the upstream configured for retro_symbol_minutes or UPBIT bar
	// paths.
	MockRetro MockRetro
	// GetBars overrides the stored bar source for get_bars and Upbit bar consumers.
	GetBars GetBarsReader
	// Holdings supplies the retro profile’s live broker positions.
	Holdings autotrader.HoldingsReader
	// BracketPlans enables the operator bracket tools on the retro profile.
	BracketPlans BracketPlanStore
	// Board renders board pages for the board_page tool. It is set only by the
	// board process; the tool is listed only when it is non-nil.
	Board BoardPages
	// Predictions is the Factortrail-owned prediction record. The three chart
	// prediction tools are listed only when it is non-nil, so a process without
	// FACTORTRAIL_PREDICTIONS_POSTGRES_DSN does not offer them.
	Predictions PredictionStore
	Criteria    CriteriaStore
	// CriterionResults computes per-version criterion results (hk 9289).
	// criterion_results is listed only when it is non-nil and OperatorEmails
	// holds one address.
	CriterionResults CriterionResultsReader
	// Lines is the operator's saved chart lines (hk 8843). The three chart line
	// tools are listed only when it is non-nil.
	Lines LineStore
	// TradePlans is the Factortrail-owned trade plan record (hk 8845). The
	// three trade_plan tools are listed only when it is non-nil.
	TradePlans TradePlanStore
	// Positions is the Factortrail-owned virtual position record (hk 8872),
	// read only here. The position_list tool is listed only when it is non-nil.
	Positions PositionStore
	// Quiz is the Factortrail-owned chart quiz (hk 9182). The six quiz_ tools
	// are listed only when it is non-nil.
	Quiz QuizStore

	// Klines serves BINANCE symbols of chart_bars_until. Nil answers
	// not_configured for them; UPBIT symbols read Retro.
	Klines KlineReader
	// TopDown is the top-down practice record (hk 9272). Its three tools are
	// listed only when it is non-nil and OperatorEmails holds one address.
	TopDown TopDownStore
	// Journal is the trade journal (hk 9277). Its two tools are listed only
	// when it is non-nil and OperatorEmails holds one address.
	Journal JournalStore
	// OperatorEmails is the configured operator allowlist.
	OperatorEmails []string
	// Chart is the fillwire chart API. When set, the bars of chart_bars_until
	// and chart_prediction_scores come from it (UPBIT KRW and BINANCE USDT
	// symbols), and Retro and Klines are not read for them. Nil keeps the
	// readers above.
	Chart chartapi.Source
	// StoredChart supplies stored KR and US bars for charts, prediction scores and quiz validation.
	StoredChart chartseries.Source
	Logger      *slog.Logger
	upbit       *upbitCandles
	// OnToolCall, when set, is told about every call to a tool of the
	// profile: its name, duration and whether it failed (a protocol error or
	// a tool result with isError). Calls to any other name are not reported.
	OnToolCall func(tool string, d time.Duration, failed bool)
	// OnCollectionRead records an allowed tool call that reads AT data.
	OnCollectionRead func(tool string, arguments map[string]any)
}

var publicHostRE = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?(:[0-9]{1,5})?$`)

// NewHandler returns the /mcp handler for one profile.
//
// Host and Origin: the SDK refuses a request that reaches a loopback listener
// with a non-loopback Host (DNS rebinding protection). A reverse proxy on
// loopback forwards the public Host, so that guard would block it. The guard
// is therefore disabled only when PublicHost is set, and then this handler
// admits exactly that Host and refuses every other. Cross-origin browser
// requests are refused in both cases.
func NewHandler(o Options) (http.Handler, error) {
	if o.upbit == nil {
		o.upbit = publicUpbitCandles
	}
	tools, err := lookupProfile(o.Profile)
	if err != nil {
		return nil, err
	}
	if o.PublicHost != "" && !publicHostRE.MatchString(o.PublicHost) {
		return nil, fmt.Errorf("public host %q must be a bare host name with an optional port", o.PublicHost)
	}
	if o.Latest != nil || o.Retro != nil || o.Board != nil || o.Predictions != nil || o.Criteria != nil || o.CriterionResults != nil {
		tools = append([]tool(nil), tools...)
		if o.Latest != nil {
			tools = append(tools, tool{"latest_symbol", func(s *gmcp.Server, _ Retro) { registerLatestSymbol(s, o.Latest) }})
		}
		if o.Retro != nil {
			tools = append(tools, tool{"retro_symbol_minutes", registerRetrospectiveMinutes})
		}
		if o.Board != nil {
			tools = append(tools, tool{"board_page", func(s *gmcp.Server, _ Retro) { registerBoardPage(s, o.Board) }})
		}
	}
	if o.Profile == "retro" {
		tools = append(tools, tool{"holdings", func(s *gmcp.Server, _ Retro) { registerHoldings(s, o.Holdings) }})
		if o.BracketPlans != nil {
			tools = append(tools, bracketPlanTools(o.BracketPlans)...)
		}
	}
	bars := o.GetBars
	if bars == nil {
		bars = o.Retro
	}
	if o.Predictions != nil {
		tools = append(tools,
			tool{"chart_prediction_record", func(s *gmcp.Server, _ Retro) { registerChartPredictionRecord(s, o.Predictions) }},
			tool{"chart_prediction_list", func(s *gmcp.Server, _ Retro) { registerChartPredictionList(s, o.Predictions) }},
			tool{"chart_prediction_scores", func(s *gmcp.Server, _ Retro) {
				registerChartPredictionScores(s, o.Predictions, bars, o.Klines, o.Chart, o.StoredChart)
			}},
			tool{"chart_bars_until", func(s *gmcp.Server, _ Retro) {
				registerChartBarsUntil(s, bars, o.Klines, o.Chart, o.StoredChart, o.upbit)
			}},
			tool{"chart_structure_until", func(s *gmcp.Server, _ Retro) {
				registerChartStructureUntil(s, bars, o.Klines, o.Chart, o.StoredChart, o.upbit)
			}},
			tool{"chart_annotations", func(s *gmcp.Server, _ Retro) {
				registerChartAnnotations(s, bars, o.Klines, o.Chart, o.StoredChart, o.upbit)
			}},
		)
	}
	if o.TradePlans != nil {
		builder := plancontext.Builder{Bars: planBars(bars, o.Klines, o.StoredChart), Context: marketContextOf(o.Latest)}
		tools = append(tools,
			tool{"trade_plan_record", func(s *gmcp.Server, _ Retro) { registerTradePlanRecord(s, o.TradePlans, builder) }},
			tool{"trade_plan_list", func(s *gmcp.Server, _ Retro) { registerTradePlanList(s, o.TradePlans) }},
			tool{"trade_plan_scores", func(s *gmcp.Server, _ Retro) { registerTradePlanScores(s, o.TradePlans, bars, o.Klines, o.StoredChart) }},
		)
	}
	if o.Positions != nil {
		tools = append(tools, tool{"position_list", func(s *gmcp.Server, _ Retro) { registerPositionList(s, o.Positions, o.Chart) }})
	}
	if o.Lines != nil {
		tools = append(tools,
			tool{"chart_line_save", func(s *gmcp.Server, _ Retro) { registerChartLineSave(s, o.Lines) }},
			tool{"chart_line_list", func(s *gmcp.Server, _ Retro) { registerChartLineList(s, o.Lines) }},
			tool{"chart_line_retire", func(s *gmcp.Server, _ Retro) { registerChartLineRetire(s, o.Lines) }},
		)
	}
	if o.Criteria != nil {
		tools = append(tools, criteriaTools(o.Criteria)...)
	}
	if o.CriterionResults != nil {
		if owner, ok := soleOperator(o.OperatorEmails); ok {
			tools = append(tools, criterionResultsTool(o.CriterionResults, owner))
		} else if o.Logger != nil {
			o.Logger.Warn("criterion_results is not listed: it needs exactly one operator address")
		}
	}
	if o.Quiz != nil {
		tools = append(tools, quizTools(o.Quiz, bars, o.Chart, o.Klines, o.StoredChart)...)
	}
	if o.TopDown != nil {
		if owner, ok := soleOperator(o.OperatorEmails); ok {
			tools = append(tools, topDownTools(o.TopDown, o.Klines, owner)...)
		} else if o.Logger != nil {
			o.Logger.Warn("top-down practice tools are not listed: they need exactly one operator address")
		}
	}
	if o.Journal != nil {
		if owner, ok := soleOperator(o.OperatorEmails); ok {
			tools = append(tools, journalTools(o.Journal, owner)...)
		} else if o.Logger != nil {
			o.Logger.Warn("trade journal tools are not listed: they need exactly one operator address")
		}
	}
	if o.GetBars != nil {
		tools = slices.Clone(tools)
		bars := WithGetBars(o.Retro, o.GetBars)
		for i := range tools {
			if tools[i].name == "get_bars" {
				tools[i].register = func(s *gmcp.Server, _ Retro) { registerGetBars(s, bars) }
				break
			}
		}
	}
	mockRetro := o.MockRetro
	if mockRetro == nil {
		mockRetro = o.Retro
	}
	srv := newServerWithMock(o.Version, tools, o.Retro, mockRetro, o.OnToolCall, o.OnCollectionRead)
	writerSrv := srv
	if o.Quiz != nil {
		writerTools := slices.DeleteFunc(slices.Clone(tools), func(t tool) bool {
			switch t.name {
			case "quiz_archive", "quiz_question_save", "quiz_request_create", "quiz_request_list", "chart_bars_until", "chart_structure_until", "chart_annotations":
				return false
			default:
				return true
			}
		})
		writerSrv = newServerWithMock(o.Version, writerTools, o.Retro, mockRetro, o.OnToolCall, o.OnCollectionRead)
	}
	readerTools := slices.DeleteFunc(slices.Clone(tools), func(t tool) bool {
		return !slices.Contains(liveReaderTools, t.name)
	})
	// A reader sees all thirteen whatever is configured; these two answer that
	// their backend is not.
	if o.Latest == nil {
		readerTools = append(readerTools, tool{"latest_symbol", func(s *gmcp.Server, _ Retro) { registerLatestSymbol(s, nil) }})
	}
	if o.Retro == nil {
		readerTools = append(readerTools, tool{"retro_symbol_minutes", registerRetrospectiveMinutes})
	}
	readerSrv := newServerWithMock(o.Version, readerTools, o.Retro, mockRetro, o.OnToolCall, o.OnCollectionRead)
	var h http.Handler = gmcp.NewStreamableHTTPHandler(func(r *http.Request) *gmcp.Server {
		id, _ := auth.IdentityFrom(r.Context())
		if id.QuizWriter != "" {
			return writerSrv
		}
		if id.MCPReader != "" {
			return readerSrv
		}
		return srv
	}, &gmcp.StreamableHTTPOptions{
		Stateless:                  true,
		JSONResponse:               true,
		MaxRequestBodyBytes:        maxRequestBody,
		DisableLocalhostProtection: o.PublicHost != "",
		Logger:                     o.Logger,
	})
	h = http.NewCrossOriginProtection().Handler(h)
	if o.PublicHost != "" {
		h = exactHost(o.PublicHost, h)
	}
	return h, nil
}

func exactHost(public string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !equalASCIIFold(r.Host, public) {
			http.Error(w, "Forbidden: unexpected Host", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// equalASCIIFold compares a and b ignoring case for A-Z only.
// strings.EqualFold would also equate the Kelvin sign with "k".
func equalASCIIFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if 'A' <= x && x <= 'Z' {
			x += 'a' - 'A'
		}
		if 'A' <= y && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// newServer builds a server that serves exactly tools. The receiving
// middleware repeats the profile check at call time, so a handler that was
// registered on the server by mistake is neither listed nor callable.
func newServer(version string, tools []tool, retro Retro, onToolCall func(string, time.Duration, bool), readObservers ...func(string, map[string]any)) *gmcp.Server {
	return newServerWithMock(version, tools, retro, retro, onToolCall, readObservers...)
}

type mockBackend struct {
	Retro
	mock MockRetro
}

func (m mockBackend) MockExperiments(ctx context.Context, p *autotrader.MockExperimentsParams) (autotrader.Result, error) {
	return m.mock.MockExperiments(ctx, p)
}

func (m mockBackend) MockRoundTrips(ctx context.Context, p *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return m.mock.MockRoundTrips(ctx, p)
}

func newServerWithMock(version string, tools []tool, retro Retro, mockRetro MockRetro, onToolCall func(string, time.Duration, bool), readObservers ...func(string, map[string]any)) *gmcp.Server {
	s := gmcp.NewServer(&gmcp.Implementation{Name: DisplayName, Version: version}, &gmcp.ServerOptions{
		// Advertise tools even when a profile has none.
		Capabilities: &gmcp.ServerCapabilities{Tools: &gmcp.ToolCapabilities{}},
	})
	allowed := make(map[string]struct{}, len(tools))
	for _, t := range tools {
		backend := retro
		if (t.name == "mock_experiments" || t.name == "mock_round_trips") && mockRetro != nil {
			backend = mockBackend{Retro: retro, mock: mockRetro}
		}
		t.register(s, backend)
		allowed[t.name] = struct{}{}
	}
	s.AddReceivingMiddleware(profileGuard(allowed))
	var onCollectionRead func(string, map[string]any)
	if len(readObservers) > 0 {
		onCollectionRead = readObservers[0]
	}
	if onToolCall != nil || onCollectionRead != nil {
		s.AddReceivingMiddleware(toolObserver(allowed, onToolCall, onCollectionRead))
	}
	return s
}

// toolObserver reports each call to an allowed tool. Names outside the
// profile are skipped here; profileGuard refuses them anyway.
func toolObserver(allowed map[string]struct{}, onToolCall func(string, time.Duration, bool), onCollectionRead func(string, map[string]any)) gmcp.Middleware {
	return func(next gmcp.MethodHandler) gmcp.MethodHandler {
		return func(ctx context.Context, method string, req gmcp.Request) (gmcp.Result, error) {
			call, ok := req.(*gmcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil {
				return next(ctx, method, req)
			}
			name := call.Params.Name
			if _, known := allowed[name]; !known {
				return next(ctx, method, req)
			}
			start := time.Now()
			res, err := next(ctx, method, req)
			failed := err != nil
			if r, ok := res.(*gmcp.CallToolResult); ok && r.IsError {
				failed = true
			}
			if onCollectionRead != nil && !failed {
				args := map[string]any{}
				_ = json.Unmarshal(call.Params.Arguments, &args)
				onCollectionRead(name, args)
			}
			if onToolCall != nil {
				onToolCall(name, time.Since(start), failed)
			}
			return res, err
		}
	}
}

func profileGuard(allowed map[string]struct{}) gmcp.Middleware {
	return func(next gmcp.MethodHandler) gmcp.MethodHandler {
		return func(ctx context.Context, method string, req gmcp.Request) (gmcp.Result, error) {
			switch method {
			case "tools/call":
				call, ok := req.(*gmcp.CallToolRequest)
				if !ok || call.Params == nil {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: "invalid tool call"}
				}
				if _, ok := allowed[call.Params.Name]; !ok {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInvalidParams, Message: fmt.Sprintf("unknown tool %q", call.Params.Name)}
				}
			case "tools/list":
				res, err := next(ctx, method, req)
				if err != nil {
					return res, err
				}
				list, ok := res.(*gmcp.ListToolsResult)
				if !ok {
					return nil, &jsonrpc.Error{Code: jsonrpc.CodeInternalError, Message: "unexpected tools/list result"}
				}
				kept := make([]*gmcp.Tool, 0, len(list.Tools))
				for _, t := range list.Tools {
					if _, ok := allowed[t.Name]; ok {
						kept = append(kept, t)
					}
				}
				list.Tools = kept
				return list, nil
			}
			return next(ctx, method, req)
		}
	}
}
