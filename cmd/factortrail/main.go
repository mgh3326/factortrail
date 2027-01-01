// Command factortrail is the Factortrail service.
//
//	factortrail serve    run the MCP or board server
//	factortrail version  print the build revision
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/mcp"
	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/barlab"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/kistape"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	openapi_types "github.com/oapi-codegen/runtime/types"
)

// revision is the source revision, set at build time with
// -ldflags "-X main.revision=<sha>". Without it, the VCS revision recorded by
// `go build` is used, and "unknown" when neither exists.
var revision string

const usage = `usage: factortrail <command>

commands:
  serve     run the MCP or board server (factortrail serve -h for flags)
  migrate   apply pending factortrail schema migrations (needs ` + config.EnvPredictionsPostgresDSN + `)
  zone-record
            record the zone rule's new candidates and outcomes once (--dry-run)
  quiz-prefill
            퀴즈 차트에 필요한 과거 봉을 채우고 결과를 출력 (--dry-run)
  preflight verify the runtime PostgreSQL login can read mock data
  version   print the build revision
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Getenv, os.Stdout, os.Stderr, nil)
	stop()
	os.Exit(code)
}

// run is main with its inputs passed in. It returns the process exit code:
// 0 on a clean stop, 1 on a runtime failure and 2 when the invocation or
// configuration is refused. listen opens the listener; nil means TCP.
func run(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, listen func(addr string) (net.Listener, error)) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "version":
		fmt.Fprintln(stdout, buildRevision())
		return 0
	case "serve":
		return serve(ctx, args[1:], getenv, stdout, stderr, listen)
	case "preflight":
		return preflight(ctx, args[1:], getenv, stdout, stderr)
	case "migrate":
		return migrate(ctx, args[1:], getenv, stdout, stderr)
	case "zone-record":
		return zoneRecord(ctx, args[1:], getenv, stdout, stderr)
	case "quiz-prefill":
		return quizPrefill(ctx, args[1:], getenv, stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	default:
		fmt.Fprintf(stderr, "factortrail: unknown command %q\n%s", args[0], usage)
		return 2
	}
}

func serve(ctx context.Context, args []string, getenv func(string) string, stdout, stderr io.Writer, listen func(addr string) (net.Listener, error)) int {
	refuse := func(err error) int {
		fmt.Fprintf(stderr, "factortrail: refusing to start: %v\n", err)
		return 2
	}
	cfg, err := config.Load(args, getenv)
	if errors.Is(err, flag.ErrHelp) {
		fmt.Fprint(stdout, config.Usage)
		return 0
	}
	if err != nil {
		return refuse(err)
	}
	// Logs are JSON on stdout. The attributes never carry a header, token,
	// email or JWT: see the call sites and the tests in this package.
	log := slog.New(slog.NewJSONHandler(stdout, nil))
	errs, err := observe.NewErrors(observe.SentryOptions{
		DSN:              cfg.Sentry.DSN,
		Environment:      cfg.Sentry.Environment,
		Release:          buildRevision(),
		Redact:           redactions(cfg),
		TracesSampleRate: tracesSampleRate(cfg.Profile),
	})
	if err != nil {
		return refuse(err)
	}
	defer errs.Flush(2 * time.Second)
	metrics := observe.NewMetrics()
	usage := collectionusage.New()
	if cfg.CollectionUsageRedisDSN != "" {
		store, err := collectionusage.NewRedis(cfg.CollectionUsageRedisDSN, "factortrail:collection_usage:")
		if err != nil {
			return refuse(err)
		}
		usage = collectionusage.NewWithStore(store)
	}
	boardHealth, closeReaders, boardRSI, err := openBoardReaders(ctx, cfg, log)
	if err != nil {
		return refuse(err)
	}
	retroDB, err := openRetroMockPostgres(ctx, cfg)
	if err != nil {
		closeReaders()
		return refuse(err)
	}
	if retroDB != nil {
		previousClose := closeReaders
		closeReaders = func() {
			retroDB.Close()
			previousClose()
		}
	}
	defer closeReaders()
	handler, err := newHandler(ctx, cfg, log, metrics, errs, boardHealth, boardRSI, retroDB, usage)
	if err != nil {
		return refuse(err)
	}
	if cfg.Profile == config.BoardProfile {
		handler = observe.InstrumentBoard(handler, metrics, errs, log)
	} else {
		handler = observe.Instrument(handler, metrics, errs, observe.MCPRoute)
	}

	if listen == nil {
		listen = func(addr string) (net.Listener, error) { return net.Listen("tcp", addr) }
	}
	ln, err := listen(cfg.Addr)
	if err != nil {
		fmt.Fprintf(stderr, "factortrail: listen: %v\n", err)
		return 1
	}
	servers := []*http.Server{newServer(handler)}
	if cfg.Profile == config.BoardProfile {
		// Closing the serve context ends active streams before Shutdown waits
		// for their handlers, allowing EventSource to reconnect to the new slot.
		servers[0].BaseContext = func(net.Listener) context.Context { return ctx }
	}
	lns := []net.Listener{ln}
	var metricsBound string
	if cfg.MetricsAddr != "" {
		// The metrics listener is loopback-only (config.Load) and serves
		// nothing but /metrics; the main listener has no metrics route.
		mln, err := listen(cfg.MetricsAddr)
		if err != nil {
			ln.Close()
			fmt.Fprintf(stderr, "factortrail: listen metrics: %v\n", err)
			return 1
		}
		servers = append(servers, newServer(metricsRoutes(metrics)))
		lns = append(lns, mln)
		metricsBound = mln.Addr().String()
	}
	log.Info("serve.start", "addr", ln.Addr().String(), "profile", cfg.Profile, "dev", cfg.Dev,
		"access", cfg.Access.Configured(), "upstream", cfg.Upstream.Configured(), "public_host_set", cfg.PublicHost != "",
		"metrics_addr", metricsBound, "sentry", cfg.Sentry.DSN != "", "predictions", cfg.PredictionsDSN != "", "revision", buildRevision())

	errc := make(chan error, len(servers))
	for i, srv := range servers {
		go func(srv *http.Server, ln net.Listener) { errc <- srv.Serve(ln) }(srv, lns[i])
	}
	select {
	case err := <-errc:
		fmt.Fprintf(stderr, "factortrail: serve: %v\n", err)
		return 1
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, srv := range servers {
		if err := srv.Shutdown(shutdownCtx); err != nil {
			fmt.Fprintf(stderr, "factortrail: shutdown: %v\n", err)
			return 1
		}
	}
	log.Info("serve.stop")
	return 0
}

// newServer sets the timeouts shared by both listeners.
func newServer(h http.Handler) *http.Server {
	return &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    1 << 16,
	}
}

// metricsRoutes is the whole metrics listener: GET /metrics, and 404 for any
// other path.
func metricsRoutes(m *observe.Metrics) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	return mux
}

// tracesSampleRate is the share of requests sent to Sentry as transactions.
// The board is an operator's page at low volume, so every request is traced;
// the MCP profile stays untraced, as before.
func tracesSampleRate(profile string) float64 {
	if profile == config.BoardProfile {
		return 1.0
	}
	return 0
}

// redactions lists the configured literals that must not appear in any
// error report.
func redactions(cfg config.Config) []string {
	out := []string{
		cfg.Upstream.TokenFile,
		cfg.Upstream.BaseURL,
		cfg.ScoringBaseURL,
		cfg.ScoringReadToken,
		cfg.BracketPlansToken,
		cfg.Strategies.BaseURL,
		cfg.Strategies.ReadToken,
		cfg.Strategies.ApprovalToken,
		cfg.BoardData.PostgresDSN,
		cfg.PredictionsDSN,
		cfg.StoredChartDSN,
		cfg.BoardData.RedisDSN,
		cfg.PublicHost,
		cfg.Access.TeamDomain,
		cfg.Access.AUD,
	}
	return append(out, cfg.Access.AllowedEmails...)
}

// storedChartPool is the retro profile's stored-chart pool: the chart tools'
// stored bars, the direct get_bars reads and their readiness check.
type storedChartPool interface {
	chartseries.Source
	getbars.Store
	CheckGetBarsReads(context.Context) error
	Close()
}

// openStoredChart opens the stored-chart pool. Tests replace it with a fake store.
var openStoredChart = func(ctx context.Context, dsn string) (storedChartPool, error) {
	return boarddata.OpenPostgres(ctx, dsn)
}

// newHandler builds the MCP handler and, unless dev mode runs without Access
// settings, the verifier that guards it. Tool calls and upstream calls are
// counted in m; provider failures are reported to e (nil reports nothing).
func newHandler(ctx context.Context, cfg config.Config, log *slog.Logger, m *observe.Metrics, e *observe.Errors, boardHealth http.HandlerFunc, boardRSI, retroMockDB *boarddata.Postgres, usages ...*collectionusage.Usage) (http.Handler, error) {
	usage := collectionusage.Default
	if len(usages) > 0 && usages[0] != nil {
		usage = usages[0]
	}
	var barlabReader *barlab.Reader
	if cfg.Profile == config.BoardProfile && cfg.AutoTraderReads == "db" {
		if cfg.BoardData.PostgresDSN == "" {
			return nil, errors.New(config.EnvBoardPostgresDSN + " is required when " + config.EnvAutoTraderReads + "=db")
		}
		if boardRSI == nil {
			return nil, errors.New("board PostgreSQL reader is unavailable when " + config.EnvAutoTraderReads + "=db")
		}
		barlabReader = barlab.NewReader(boardRSI.Pool())
		checkCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := barlabReader.Check(checkCtx)
		cancel()
		if err != nil {
			barlabReader.Close()
			return nil, err
		}
	}
	if cfg.Profile == config.BoardProfile {
		return newBoardHandler(ctx, cfg, log, m, e, boardHealth, boardRSI, barlabReader, usage)
	}
	var onCollectionRead func(string, map[string]any)
	if cfg.Upstream.Configured() || cfg.MinuteRequestToken != "" || cfg.AutoTraderReads == "db" {
		onCollectionRead = func(tool string, args map[string]any) {
			usage.Record("mcp", "endpoint:"+tool, time.Now())
			for _, table := range mcpReadCollections(tool, args) {
				usage.Record("mcp", table, time.Now())
			}
		}
	}
	opts := mcp.Options{
		Profile:          cfg.Profile,
		Version:          buildRevision(),
		PublicHost:       cfg.PublicHost,
		Logger:           log,
		OnToolCall:       m.ObserveTool,
		OnCollectionRead: onCollectionRead,
	}
	// mock is the AT upstream, for criterion results when the DB reader is not
	// selected. With neither, they show mock fills as unavailable.
	var mock criterionresults.MockSource
	if cfg.Upstream.Configured() {
		// New reads the token file once; its errors name the setting only.
		prov, err := autotrader.New(autotrader.Config{BaseURL: cfg.Upstream.BaseURL, TokenFile: cfg.Upstream.TokenFile})
		if err != nil {
			return nil, err
		}
		upstream := observe.NewObservedUpstream(prov, m, e)
		opts.Retro, mock = upstream, upstream
		if cfg.Access.Configured() {
			opts.Holdings = prov
		}
	} else {
		log.Warn("retro upstream is not configured; the retro tools answer that it is not")
	}
	var readChecks []func(context.Context) error
	opts.MockRetro = mockBackendFor(cfg, retroMockDB)
	if opts.MockRetro != nil {
		readChecks = append(readChecks, retroMockDB.CheckMockReads)
	}
	if cfg.MinuteRequestToken != "" {
		client, err := autotrader.NewMinuteRequests(cfg.ScoringBaseURL, cfg.MinuteRequestToken)
		if err != nil {
			return nil, err
		}
		opts.Latest = client
	}
	var bracketReader bracketPlanReader
	if cfg.PredictionsDSN != "" {
		store, err := predictions.Open(ctx, cfg.PredictionsDSN)
		if err != nil {
			return nil, err
		}
		go func() { <-ctx.Done(); store.Close() }()
		opts.Predictions = store
		opts.BracketPlans = store
		bracketReader = store
		opts.Criteria = store
		opts.Lines = store
		opts.TradePlans = store
		opts.Positions = store
		opts.Quiz = store
		opts.TopDown, opts.OperatorEmails = store, cfg.Access.AllowedEmails
		opts.Journal = store
		opts.Klines = binancepublic.New()
		opts.CriterionResults = criterionresults.Reader{Store: store, Klines: opts.Klines, Mock: criterionMock(cfg, retroMockDB, mock), MockReadLog: &criterionresults.MockReadLog{Logger: log}}
	}
	var stored storedChartPool
	if cfg.StoredChartDSN != "" {
		var err error
		stored, err = openStoredChart(ctx, cfg.StoredChartDSN)
		if err != nil {
			return nil, err
		}
		go func() { <-ctx.Done(); stored.Close() }()
		opts.StoredChart = stored
	}

	if cfg.ChartAPI.URL != "" {
		chart, err := chartapi.New(cfg.ChartAPI.URL, cfg.ChartAPI.Token)
		if err != nil {
			return nil, err
		}
		opts.Chart = chart
	}
	if cfg.AutoTraderReads == "db" {
		if stored == nil {
			return nil, errors.New(config.EnvAutoTraderReads + "=db requires " + config.EnvStoredChartPostgresDSN)
		}
		// The pool connects lazily: prove the get_bars reads before serving
		// (hk 9623). /healthz repeats the same check.
		if err := stored.CheckGetBarsReads(ctx); err != nil {
			return nil, fmt.Errorf("%s: %w", config.EnvStoredChartPostgresDSN, err)
		}
		readChecks = append(readChecks, stored.CheckGetBarsReads)
		opts.GetBars = getbars.Reader{Store: stored}
	}
	retroHealth := health
	if len(readChecks) > 0 {
		retroHealth = mockReadHealth(allReadChecks(readChecks))
	}
	mcpHandler, err := mcp.NewHandler(opts)
	if err != nil {
		return nil, err
	}
	if !cfg.Access.Configured() {
		// config.Load only lets this through in dev mode, on loopback.
		log.Warn("dev mode: Cloudflare Access is not configured; /mcp is unauthenticated and bound to loopback")
		return withBracketPlansAPI(assemble(mcpHandler, nil, retroHealth), cfg, bracketReader), nil
	}
	verifier, err := accessVerifier(cfg, log)
	if err != nil {
		return nil, err
	}
	// Prefetch the signing keys before serving: a slow first fetch must not
	// become a 401 storm. A failed prefetch is retried in the background.
	verifier.Start(ctx)
	if (opts.Quiz != nil && len(cfg.QuizWriterAUDs) > 0) || len(cfg.Access.MCPReaderClientIDs) > 0 {
		return withBracketPlansAPI(assemble(verifier.RequireMCP(mcpHandler), nil, retroHealth), cfg, bracketReader), nil
	}
	return withBracketPlansAPI(assemble(mcpHandler, verifier, retroHealth), cfg, bracketReader), nil
}

// mockBackendFor selects the PostgreSQL reader for mock round trips when the
// auto_trader reads switch selects db and a pool exists: the one selection of
// the two retro mock tools and of criterion_results in both profiles. HTTP
// rollback or no DSN returns nil so each falls back to the configured AT
// upstream.
func mockBackendFor(cfg config.Config, db *boarddata.Postgres) mcp.MockRetro {
	if cfg.AutoTraderReads == "db" && db != nil {
		return db
	}
	return nil
}

// openRetroMockPostgres opens the shared read-only pool for retro mock tools
// only when the profile resolves to db mode with a shared DSN. An unopened
// pool keeps the tools on AT HTTP.
func openRetroMockPostgres(ctx context.Context, cfg config.Config) (*boarddata.Postgres, error) {
	if cfg.Profile != "retro" || cfg.AutoTraderReads != "db" || cfg.BoardData.PostgresDSN == "" {
		return nil, nil
	}
	return boarddata.OpenPostgres(ctx, cfg.BoardData.PostgresDSN)
}

func mcpReadCollections(tool string, args map[string]any) []string {
	market, _ := args["market"].(string)
	switch tool {
	case "latest_symbol":
		if market != "kr" && market != "us" {
			return nil
		}
		return []string{"public." + market + "_candles_1m"}
	case "get_bars", "retro_symbol_minutes":
		if market != "kr" && market != "us" && market != "crypto" {
			return nil
		}
		if tool == "retro_symbol_minutes" && market == "crypto" {
			return nil
		}
		tf, _ := args["tf"].(string)
		if tool == "retro_symbol_minutes" {
			tf = "1m"
		}
		if tf == "1m" {
			return []string{"public." + market + "_candles_1m"}
		}
		if tf == "1d" {
			return []string{"public." + market + "_candles_1d"}
		}
		return nil
	default:
		return nil
	}
}

func accessVerifier(cfg config.Config, log *slog.Logger) (*auth.Verifier, error) {
	var writerAUDs map[string]string
	if cfg.Profile != config.BoardProfile && cfg.PredictionsDSN != "" {
		writerAUDs = cfg.QuizWriterAUDs
	}
	var mcpReaders []string
	if cfg.Profile != config.BoardProfile {
		mcpReaders = cfg.Access.MCPReaderClientIDs
	}
	return auth.NewVerifier(auth.Config{
		TeamDomain:      cfg.Access.TeamDomain,
		AUD:             cfg.Access.AUD,
		AllowedEmails:   cfg.Access.AllowedEmails,
		ReaderClientIDs: cfg.Access.BoardReaderClientIDs,
		QuizWriterAUDs:  writerAUDs,

		MCPReaderClientIDs: mcpReaders,

		Logger: log,
	})
}

// quizRevealOptions binds the board's reveal button to quiz_reveal's path.
// With no stored-bar reader it stays unbound: that path would leave first_hit
// parts ungraded for good, while the store alone refuses such a question.
func quizRevealOptions(store mcp.QuizRevealStore, retro mcp.GetBarsReader, chart chartapi.Source, klines mcp.KlineReader) []board.Option {
	if retro == nil && chart == nil && klines == nil {
		return nil
	}
	return []board.Option{board.WithQuizReveal(func(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
		return mcp.RevealQuiz(ctx, store, retro, chart, klines, id)
	})}
}

func newBoardHandler(ctx context.Context, cfg config.Config, log *slog.Logger, metrics *observe.Metrics, errs *observe.Errors, boardHealth http.HandlerFunc, boardRSI *boarddata.Postgres, barlabReader *barlab.Reader, usages ...*collectionusage.Usage) (http.Handler, error) {
	usage := collectionusage.Default
	if len(usages) > 0 && usages[0] != nil {
		usage = usages[0]
	}
	if cfg.AutoTraderReads == "db" {
		if cfg.BoardData.PostgresDSN == "" {
			return nil, errors.New(config.EnvBoardPostgresDSN + " is required when " + config.EnvAutoTraderReads + "=db")
		}
		if boardRSI == nil {
			return nil, errors.New("board PostgreSQL reader is unavailable when " + config.EnvAutoTraderReads + "=db")
		}
		// Report missing grants while keeping the board's existing readiness checks.
		if err := boardRSI.CheckMockReads(ctx); err != nil {
			log.WarnContext(ctx, "board mock read check failed", "error", err.Error())
			errs.CaptureError(nil, err, map[string]string{"component": "board_mock_read_startup"})
		}
	}
	if cfg.PublicHost != "" && !boardPublicHost.MatchString(cfg.PublicHost) {
		return nil, errors.New("FACTORTRAIL_PUBLIC_HOST must be a bare host name with an optional port")
	}
	verifier, err := accessVerifier(cfg, log)
	if err != nil {
		return nil, err
	}
	verifier.Start(ctx)
	httpScoring, err := autotrader.NewScoring(cfg.ScoringBaseURL, cfg.ScoringReadToken)
	if err != nil {
		return nil, err
	}
	source := scoringReads{http: httpScoring}
	if cfg.AutoTraderReads == "db" {
		source.db = boardRSI
	}
	refreshObserver := board.WithLatestRunRefreshObserver(func(ctx context.Context) (context.Context, func()) {
		return observe.StartBackground(ctx, metrics, errs, observe.BackgroundBoardRefresh)
	})
	var opts []board.Option
	opts = append(opts, refreshObserver)
	krResearch, err := autotrader.NewKRResearch(cfg.ScoringBaseURL, cfg.ScoringReadToken, cfg.MinuteRequestToken, cfg.BenchmarkCaptureToken)
	if err != nil {
		return nil, err
	}
	krResearchClient, resultSource := selectKRResultReaders(cfg.AutoTraderReads, krResearch, source, barlabReader)
	opts = append(opts, board.WithKRResearch(krResearchClient), board.WithUpbitResearch(krResearchClient))
	var collectionReader board.CollectionStatusReader
	if cfg.CollectionStatusToken != "" {
		collectionReader, err = autotrader.NewCollectionStatusReader(cfg.ScoringBaseURL, cfg.CollectionStatusToken)
		if err != nil {
			return nil, err
		}
	}
	opts = append(opts, board.WithCollectionStatus(collectionReader, usage))
	// Binance spot chart and the crypto symbol search's Binance pairs read the
	// public market data API only: no key, no account.
	binance := binancepublic.New()
	opts = append(opts, board.WithBinance(binance), board.WithBinanceUSDm(binancepublic.NewUSDm()))
	var chartClient chartapi.Source
	if cfg.ChartAPI.URL != "" {
		chartClient, err = chartapi.New(cfg.ChartAPI.URL, cfg.ChartAPI.Token)
		if err != nil {
			return nil, err
		}
	}
	chartReaders := chartseries.Readers{API: chartClient}
	if boardRSI != nil {
		chartReaders.Stored, chartReaders.Listing = boardRSI, boardRSI
		opts = append(opts, board.WithBinancePositioning(boardRSI), board.WithPatternUniverse(boardRSI), board.WithPatternStore(boardRSI))
	}
	if chartReaders.API != nil || chartReaders.Stored != nil {
		opts = append(opts, board.WithChart(chartReaders))
	}
	if chartClient != nil {
		opts = append(opts, board.WithQuizBars(chartClient))
	}
	var latest *autotrader.MinuteRequests
	var calendar, rsiCalendar board.MinuteSessionSource
	var stored autotrader.StoredBarReader
	if cfg.MinuteRequestToken != "" {
		latest, err = autotrader.NewMinuteRequests(cfg.ScoringBaseURL, cfg.MinuteRequestToken)
		if err != nil {
			return nil, err
		}
	}
	var chartStore *predictions.Store
	var criteriaStore mcp.CriteriaStore
	var mock criterionresults.MockSource
	var scoreBars, quizBars mcp.GetBarsReader
	if cfg.PredictionsDSN != "" {
		chartStore, err = predictions.Open(ctx, cfg.PredictionsDSN)
		if err != nil {
			return nil, err
		}
		go func() { <-ctx.Done(); chartStore.Close() }()
		criteriaStore = chartStore
		opts = append(opts, board.WithChartPractice(chartStore), board.WithCriteria(chartStore), board.WithTradeJournal(chartStore), board.WithTradeJournalAssessments(chartStore), board.WithQuiz(chartStore))
		// The bracket plan pages write plans and approvals through the same ft_serve grants as the MCP tools.
		opts = append(opts, board.WithBracketPlans(chartStore))
		opts = append(opts, board.WithZoneRecord(chartStore))
	}
	if cfg.Upstream.Configured() {
		provider, err := autotrader.New(autotrader.Config{BaseURL: cfg.Upstream.BaseURL, TokenFile: cfg.Upstream.TokenFile})
		if err != nil {
			return nil, err
		}
		calendar = minuteSessionAdapter{provider: provider, latest: true}
		rsiCalendar = minuteSessionAdapter{provider: provider}
		stored = provider
		upstream := observe.NewObservedUpstream(provider, metrics, errs)
		mock, quizBars, scoreBars = upstream, upstream, provider
		krxCalendar := newKRXSessionCalendar(provider)
		opts = append(opts, board.WithKRSessionCalendar(krxCalendar))
		opts = append(opts, board.WithOrderHistory(provider))
		opts = append(opts, board.WithLiveTrades(provider), board.WithHoldings(provider))
		opts = append(opts, board.WithChartContextCalendar(provider))
		if chartStore != nil {
			if chartClient != nil {
				// Virtual positions (hk 8872) decide their fills from the chart
				// API's 1m bars, so they need it as well as the store.
				opts = append(opts, board.WithPositions(chartStore, chartClient))
			}
			// Lines need SELECT, INSERT and UPDATE of retired_at only.
			opts = append(opts, board.WithChartLines(chartStore))
		}
		if boardRSI != nil {
			boardRSI.SetSessionCalendar(krxCalendar)
		}
	}
	if chartStore != nil {
		if cfg.AutoTraderReads == "db" && boardRSI != nil {
			direct := getbars.Reader{Store: boardRSI}
			scoreBars, quizBars = direct, direct
		}
		if scoreBars != nil {
			reader := predictionscore.Reader{AT: scoreBars, Klines: binance, Chart: chartClient, Stored: chartReaders.Stored}
			opts = append(opts, board.WithPredictions(chartStore, reader), board.WithTradePlans(chartStore, reader))
		}
		opts = append(opts, quizRevealOptions(chartStore, quizBars, chartClient, binance)...)
	}
	// The criterion page and criterion_results read through one reader.
	var criterionResults mcp.CriterionResultsReader
	if chartStore != nil {
		reader := criterionresults.Reader{Store: chartStore, Klines: binancepublic.New(), Mock: criterionMock(cfg, boardRSI, mock), MockReadLog: &criterionresults.MockReadLog{Logger: log}}
		criterionResults = reader
		opts = append(opts, board.WithCriterionResults(reader))
	}
	if latest != nil || stored != nil {
		opts = append(opts, board.WithPriceMinutes(latest, calendar, stored))
	}
	if cfg.Strategies.Enabled() {
		strategies, strategyErr := autotrader.NewStrategies(cfg.Strategies.BaseURL, cfg.Strategies.ReadToken, cfg.Strategies.ApprovalToken)
		if strategyErr != nil {
			return nil, strategyErr
		}
		var strategySource board.StrategySource = strategies
		if cfg.AutoTraderReads == "db" {
			strategySource = strategyReads{http: strategies, db: boardRSI}
		}
		opts = append(opts, board.WithStrategies(strategySource))
	}
	if cfg.OrderBoard.Enabled() {
		orders, orderErr := autotrader.NewOrderBoard(cfg.OrderBoard.BaseURL, cfg.OrderBoard.ApprovalToken, cfg.OrderBoard.LevelPlansToken)
		if orderErr != nil {
			return nil, orderErr
		}
		var orderSource board.OrderBoardSource = orders
		if cfg.AutoTraderReads == "db" {
			orderSource = orderBoardReads{http: orders, db: boardRSI}
		}
		opts = append(opts, board.WithOrderBoard(orderSource))
	}
	opts = append(opts, board.WithSwing(resultSource), board.WithSignals(resultSource), board.WithDeferredScoring())
	handler, err := newBoardView(observedScoring{next: source, usage: usage}, nil, boardRSI, opts...)
	if err != nil {
		return nil, err
	}
	if cfg.BoardData.Configured() && boardRSI != nil {
		streams, err := boarddata.NewRedis(cfg.BoardData.RedisDSN, cfg.BoardData.StreamPrefix, cfg.BoardData.KeyPrefix)
		if err != nil {
			return nil, err
		}
		opts = append(opts, board.WithMovers(boardRSI))
		opts = append(opts, board.WithIndustry(boardRSI))
		var tape *kistape.Reader
		tapeOn, tapeReason := tapeGate(cfg.BoardData)
		emitTapeState(log, tapeOn, tapeReason)
		if tapeOn {
			tape, err = kistape.NewReader(streams, kistape.ReaderConfig{
				Streams: []string{"kis-trade:kr"},
				Session: func(t time.Time) bool { return board.KRRegularSessionOpen(t) },
			})
			if err != nil {
				return nil, err
			}
			opts = append(opts, board.WithMoverTrades(tape))
		}
		handler, err = board.NewWithLiveRSIRequestCalendarAndDataUseReader(observedScoring{next: source, usage: usage}, streams, boardRSI, latest, rsiCalendar, boardRSI, opts...)
		if err != nil {
			return nil, err
		}
		if tape != nil {
			go tape.Run(ctx)
		}
	}
	// Read each market's newest run once in the background, so the first
	// symbol search has rows to search without waiting.
	if warm, ok := handler.(interface{ WarmScoring() }); ok {
		warm.WarmScoring()
	}
	mcpHandler, err := mcp.NewHandler(mcp.Options{
		Profile:    cfg.Profile,
		Version:    buildRevision(),
		PublicHost: cfg.PublicHost,
		Logger:     log,
		OnToolCall: metrics.ObserveTool,
		Board:      board.NewPageReader(handler),
		Criteria:   criteriaStore,

		CriterionResults: criterionResults,
		OperatorEmails:   cfg.Access.AllowedEmails,
	})
	if err != nil {
		return nil, err
	}
	var reader bracketPlanReader
	if chartStore != nil {
		reader = chartStore
	}
	routes := boardRoutes(handler, verifier, cfg.PublicHost, boardHealth)
	return withBracketPlansAPI(withBoardMCP(routes, mcpHandler, verifier), cfg, reader), nil
}

// krResearchWithDB keeps static catalogs, run requests and benchmark calls on
// their existing client while selecting stored-result reads by config.
type krResearchWithDB struct {
	*autotrader.KRResearch
	db barlabKRReads
}

type barlabKRReads interface {
	ScreenerRuns(context.Context, string, string) (autotrader.KRScreenerRuns, error)
	Grades(context.Context, string) (autotrader.KRGrades, error)
	MarketTemperatures(context.Context, string, string) (autotrader.KRMarketTemperatures, error)
	TechnicalRatings(context.Context, string) (autotrader.KRTechnicalRatings, error)
}

type barlabBoardResults interface {
	board.SignalsSource
	board.SwingSource
}

func selectKRResultReaders(mode string, httpClient *autotrader.KRResearch, fallback barlabBoardResults, db barlabKRReads) (*krResearchWithDB, barlabBoardResults) {
	client := &krResearchWithDB{KRResearch: httpClient}
	if mode == "db" && db != nil {
		client.db = db
		if results, ok := db.(barlabBoardResults); ok {
			return client, results
		}
	}
	return client, fallback
}

func (c *krResearchWithDB) ScreenerRuns(ctx context.Context, preset, day string) (autotrader.KRScreenerRuns, error) {
	if c.db != nil {
		out, err := c.db.ScreenerRuns(ctx, preset, day)
		if err != nil {
			return out, err
		}
		freshness, err := c.KRResearch.ScreenerRuns(ctx, preset, day)
		if err != nil {
			return autotrader.KRScreenerRuns{}, err
		}
		out.InputFreshness = freshness.InputFreshness
		return out, nil
	}
	return c.KRResearch.ScreenerRuns(ctx, preset, day)
}
func (c *krResearchWithDB) Grades(ctx context.Context, day string) (autotrader.KRGrades, error) {
	if c.db != nil {
		out, err := c.db.Grades(ctx, day)
		if err != nil {
			return out, err
		}
		freshness, err := c.KRResearch.Grades(ctx, day)
		if err != nil {
			return autotrader.KRGrades{}, err
		}
		out.InputFreshness = freshness.InputFreshness
		return out, nil
	}
	return c.KRResearch.Grades(ctx, day)
}
func (c *krResearchWithDB) MarketTemperatures(ctx context.Context, from, to string) (autotrader.KRMarketTemperatures, error) {
	if c.db != nil {
		return c.db.MarketTemperatures(ctx, from, to)
	}
	return c.KRResearch.MarketTemperatures(ctx, from, to)
}
func (c *krResearchWithDB) TechnicalRatings(ctx context.Context, day string) (autotrader.KRTechnicalRatings, error) {
	if c.db != nil {
		return c.db.TechnicalRatings(ctx, day)
	}
	return c.KRResearch.TechnicalRatings(ctx, day)
}

// tapeGate decides whether the live Fillwire trade tape runs. The explicit
// FACTORTRAIL_BOARD_LIVE_TAPE switch wins; unset keeps the historical kistape:
// stream-prefix gate.
func tapeGate(d config.BoardData) (bool, string) {
	if !d.LiveTapeEnabled() {
		if d.LiveTape == "" {
			return false, "stream prefix is not kistape:"
		}
		return false, "disabled by " + config.EnvBoardLiveTape
	}
	return true, "live tape on"
}

// emitTapeState logs the live-tape decision once at startup, so an
// off-or-unconfigured tape is visible instead of silently absent.
func emitTapeState(log *slog.Logger, on bool, reason string) {
	log.Info("board live tape", "enabled", on, "reason", reason)
}

type minuteSessionAdapter struct {
	provider *autotrader.Provider
	latest   bool
}

func (a minuteSessionAdapter) CurrentMinuteRequestSessions(ctx context.Context, market, symbol string, now time.Time) ([]board.MinuteSession, error) {
	read := a.provider.CurrentMinuteRequestSessions
	if a.latest {
		read = a.provider.CurrentLatestMinuteSessions
	}
	sessions, err := read(ctx, market, symbol, now)
	if err != nil {
		return nil, err
	}
	out := make([]board.MinuteSession, 0, len(sessions))
	for _, session := range sessions {
		out = append(out, board.MinuteSession{Venue: session.Key.Venue, Session: session.Key.Session, Start: session.Start, End: session.End})
	}
	return out, nil
}

// krxSessionCalendar answers boarddata.SessionCalendar from the AT exchange
// calendar (the retro session-observation endpoint): a date is an XKRX
// regular session unless every KRX_REGULAR row stands on not_trading_day.
// An empty or undecidable answer is an error so the board falls back to the
// stored session dates instead of pinning a wrong close.
// calendarQueryTimeout bounds one session-observation lookup: the answer for
// a past date is cached by the boarddata memo layer, so a slow calendar must
// fail fast into the stored-dates fallback instead of spending the movers
// read's shared deadline.
const calendarQueryTimeout = 3 * time.Second

type krxSessionCalendar struct {
	provider *autotrader.Provider
	// answers keeps each KST date's answer: whether a date is a session does
	// not change within the day, and one lookup ran 24.6 s of SQL upstream
	// (hk 8880). Nil asks AT every time.
	answers *memo.Cache[string, bool]
}

// calendarFailureTTL keeps a failed lookup from being retried by every request:
// callers fall back to stored dates meanwhile.
const calendarFailureTTL = time.Minute

func newKRXSessionCalendar(provider *autotrader.Provider) krxSessionCalendar {
	return krxSessionCalendar{provider: provider, answers: &memo.Cache[string, bool]{ErrTTL: calendarFailureTTL, Max: 64}}
}

func (c krxSessionCalendar) IsKRXSession(ctx context.Context, date string) (bool, error) {
	if _, err := time.Parse("2006-01-02", date); err != nil {
		return false, err
	}
	if c.answers == nil {
		return c.lookup(ctx, date)
	}
	return c.answers.Get(ctx, date, func(ctx context.Context) (bool, error) { return c.lookup(ctx, date) })
}

func (c krxSessionCalendar) lookup(ctx context.Context, date string) (bool, error) {
	day, _ := time.Parse("2006-01-02", date)
	ctx, cancel := context.WithTimeout(ctx, calendarQueryTimeout)
	defer cancel()
	year, month, d := day.Date()
	market := autotrader.SessionObservationParamsMarketKr
	result, err := c.provider.SessionObservation(ctx, &autotrader.SessionObservationParams{
		Date:   openapi_types.Date{Time: time.Date(year, month, d, 0, 0, 0, 0, time.UTC)},
		Market: &market,
	})
	if err != nil {
		return false, err
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return false, errors.New("session calendar response could not be decoded")
	}
	var response autotrader.SessionObservationResponse
	if err := json.Unmarshal(encoded, &response); err != nil {
		return false, errors.New("session calendar response could not be decoded")
	}
	rows := 0
	unknown := false
	for _, row := range response.Data {
		if row.Venue == nil || *row.Venue != "KRX" ||
			row.Session != autotrader.SessionObservationRowSessionKRXREGULAR {
			continue
		}
		rows++
		switch row.Phase {
		case autotrader.SessionObservationRowPhaseOpen,
			autotrader.SessionObservationRowPhaseEnded,
			autotrader.SessionObservationRowPhaseBeforeOpen:
			return true, nil
		case autotrader.SessionObservationRowPhaseNotTradingDay:
			// A market holiday: a decided non-session.
		case autotrader.SessionObservationRowPhaseUnknown:
			unknown = true
		default:
			// A new or misspelled phase decodes without error: fail closed
			// into the stored-dates fallback instead of asserting a holiday.
			unknown = true
		}
	}
	if rows == 0 || unknown {
		return false, errors.New("session calendar unknown for " + date)
	}
	return false, nil
}

func newBoardView(source board.Source, streams board.RunStreamSource, reader *boarddata.Postgres, opts ...board.Option) (http.Handler, error) {
	if reader == nil {
		if streams == nil {
			return board.New(source, opts...)
		}
		return board.NewWithRunStream(source, streams, opts...)
	}
	opts = append(opts, board.WithMovers(reader))
	opts = append(opts, board.WithIndustry(reader))
	if streams == nil {
		return board.NewWithDataUseReader(source, reader, opts...)
	}
	return board.NewWithLiveRSIAndDataUseReader(source, streams, reader, reader, opts...)
}

// assemble wires the routes. /mcp sits behind the verifier, which runs before
// the SDK handler sees a request; a nil verifier (dev mode only) leaves it
// open. /healthz is open and returns no content.
func assemble(mcpHandler http.Handler, v *auth.Verifier, health http.HandlerFunc) http.Handler {
	if v != nil {
		mcpHandler = v.Require(mcpHandler)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", health)
	mux.Handle("/mcp", mcpHandler)
	return mux
}

func buildRevision() string {
	if revision != "" {
		return revision
	}
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" && s.Value != "" {
				return s.Value
			}
		}
	}
	return "unknown"
}
