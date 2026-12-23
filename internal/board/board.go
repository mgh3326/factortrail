// Package board renders the read-only candidate scoring pages.
package board

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const pageSize = 20
const maxFilterLength = 256

//go:embed *.html assets/app.css assets/htmx.min.js assets/run-notice.js assets/latest-refresh.js assets/kr-research.js assets/chart.js assets/list-risk-reward.js assets/journal.js assets/journal-calculator.js assets/quiz-chart.js assets/quiz-answer.js assets/quiz.css assets/lightweight-charts.standalone.production.js
var files embed.FS

type Source interface {
	LatestRun(context.Context, string) ([]autotrader.ScoringRunSummary, error)
	Runs(context.Context, string) ([]autotrader.ScoringRunSummary, error)
	Run(context.Context, string, string) (autotrader.ScoringRun, error)
	Symbol(context.Context, string, string, string) (autotrader.ScoringRun, error)
}

// DataUseReader exposes only reader-role storage timestamps. Missing keys mean
// the table was unavailable or the reader could not see it.
type DataUseReader interface {
	LatestStoredTimes(context.Context, string, string) map[string]time.Time
}

// WithLatestRunRefreshObserver attaches telemetry to the asynchronous latest
// run refresh without tying it to the request that serves the cached page.
func WithLatestRunRefreshObserver(start func(context.Context) (context.Context, func())) Option {
	return func(s *server) { s.latest.observe = start }
}

type server struct {
	// zoneRecord is nil unless WithZoneRecord enabled the rule record pages.
	zoneRecord ZoneRecordStore
	criteria   CriteriaStore
	// criterionResults is nil unless WithCriterionResults enabled the page of
	// per-version results.
	criterionResults CriterionResultsReader
	// deferred keeps scoring reads off page requests (WithDeferredScoring).
	deferred       bool
	source         Source
	dataUse        DataUseReader
	latestMinutes  *autotrader.MinuteRequests
	contextReader  LatestContextReader
	contextCache   *latestContextCache
	chartContexts  *chartContextCache
	latestCalendar MinuteSessionSource
	storedMinutes  autotrader.StoredBarReader
	// chart is nil unless WithChart enabled the symbol chart.
	chart         chartseries.Source
	chartCalendar chartSessionReader
	holdings      autotrader.HoldingsReader
	// predictions is nil unless WithPredictions put predictions on the chart.
	predictions PredictionSource
	// plans is nil unless WithTradePlans enabled the /plans page.
	plans PlanSource
	// bracket is nil unless WithBracketPlans enabled the bracket plan pages.
	bracket        BracketPlanStore
	planBars       predictionscore.BarReader
	predictionBars predictionscore.BarReader
	// binance is nil unless WithBinance enabled the Binance spot chart; catalog
	// is its daily spot pair list for the symbol search.
	binance            BinanceSource
	binanceUSDm        BinanceKlineSource
	binancePositioning BinancePositioningSource
	catalog            *binanceCatalog
	// lines is nil unless WithChartLines let the operator draw on the chart.
	lines    LineSource
	practice PracticeStore
	// journal is nil unless WithTradeJournal enabled the trade journal pages.
	journal TradeJournalStore
	quiz    QuizStore
	// quizBars is nil unless WithQuizBars gave the quiz page its chart.
	quizBars chartapi.Source
	// quizReveal is nil unless WithQuizReveal bound the reveal button.
	quizReveal      QuizRevealer
	quizOutcomeBars predictions.BarLookup
	// assessments is nil unless WithTradeJournalAssessments was given.
	assessments TradeJournalAssessmentReader
	// liveTrades is nil unless WithLiveTrades gave the pending queue AT's trades.
	liveTrades LiveTradeSource
	// positions is nil unless WithPositions enabled virtual positions.
	positions *positionState
	rsi       MinuteBarSource
	sessions  MinuteSessionSource
	requests  *minuteRequestCoordinator
	views     *template.Template
	runs      *runFeed
	movers    MoverSource
	// industry is nil unless WithIndustry enabled the KR industry tab.
	industry      IndustrySource
	industryCache *industryCache
	moverTrades   MoverTradeSource
	moverSnapshot *moverSnapshot
	// swingSource is nil unless WithSwing enabled the kr swing marker.
	swingSource SwingSource
	// zones is the zone list's cache.
	zones   *zoneState
	reviews *reviewState
	// patterns is the pattern list's cache; patternUniverse is nil unless
	// WithPatternUniverse enabled the KR/US daily universes.
	patterns        *patternState
	patternUniverse PatternUniverseReader
	// fakeouts is nil on a server copy that scans charts for something else;
	// fakeoutWindow bounds detection to the last completed bars (0 is all).
	fakeouts      *fakeoutState
	fakeoutWindow int
	// patternStore is nil unless WithPatternStore enabled the stored preset
	// screener; without it /patterns keeps the live pattern-v1 scan.
	patternStore PatternStoreReader
	// strategies is nil unless WithStrategies enabled the page.
	strategies StrategySource
	// orders is nil unless WithOrderBoard enabled the order approval pages.
	orders            OrderBoardSource
	orderHistory      OrderHistorySource
	signals           SignalsSource
	collectionStatus  CollectionStatusReader
	collectionUsage   *collectionusage.Usage
	krResearch        KRResearchClient
	krSessionCalendar KRSessionCalendar
	upbitResearch     UpbitResearchClient
	latest            *latestRunCache
	// atReads keeps each budgeted AT read's last good answer (at_budget.go).
	atReads *atMemo
	// reads keeps the AT reads of stored runs, which never change (hk 8880).
	reads *runReads
}

// New renders the board with live updates disabled: the board still serves
// and /events reports the feed as unavailable.
func New(source Source, opts ...Option) (http.Handler, error) {
	return newHandlerWithDataUseAndRSI(source, nil, nil, nil, 30*time.Second, 20*time.Second, opts...)
}

// NewWithRunStream renders the board with stored-run SSE fed by the
// scoring:runs:<market> Redis streams.
func NewWithRunStream(source Source, streams RunStreamSource, opts ...Option) (http.Handler, error) {
	return newHandlerWithDataUseAndRSI(source, streams, nil, nil, 30*time.Second, 20*time.Second, opts...)
}

// NewWithLiveRSI adds the read-only stored-candle projection to the symbol page.
func NewWithLiveRSI(source Source, streams RunStreamSource, rsi MinuteBarSource) (http.Handler, error) {
	return NewWithLiveRSIRequests(source, streams, rsi, nil)
}

// NewWithLiveRSIRequests adds on-demand AT collection for a stale live RSI.
func NewWithLiveRSIRequests(source Source, streams RunStreamSource, rsi MinuteBarSource, requests *autotrader.MinuteRequests) (http.Handler, error) {
	return newHandlerWithCalendar(source, streams, rsi, requests, nil, 30*time.Second, 20*time.Second)
}

func NewWithLiveRSIRequestCalendar(source Source, streams RunStreamSource, rsi MinuteBarSource, requests *autotrader.MinuteRequests, sessions MinuteSessionSource) (http.Handler, error) {
	return newHandlerWithCalendarAndDataUse(source, streams, nil, rsi, requests, sessions, 30*time.Second, 20*time.Second)
}

func NewWithLiveRSIRequestCalendarAndDataUseReader(source Source, streams RunStreamSource, rsi MinuteBarSource, requests *autotrader.MinuteRequests, sessions MinuteSessionSource, reader DataUseReader, opts ...Option) (http.Handler, error) {
	return newHandlerWithCalendarAndDataUse(source, streams, reader, rsi, requests, sessions, 30*time.Second, 20*time.Second, opts...)
}

// NewWithDataUseReader renders data-use evidence from the read-only database role.
func NewWithDataUseReader(source Source, reader DataUseReader, opts ...Option) (http.Handler, error) {
	return newHandlerWithDataUseAndRSI(source, nil, reader, nil, 30*time.Second, 20*time.Second, opts...)
}

// NewWithRunStreamAndDataUseReader combines live run notices with reader-role
// timestamps for the symbol data-use panel.
func NewWithRunStreamAndDataUseReader(source Source, streams RunStreamSource, reader DataUseReader) (http.Handler, error) {
	return newHandlerWithDataUseAndRSI(source, streams, reader, nil, 30*time.Second, 20*time.Second)
}

// NewWithLiveRSIAndDataUseReader combines read-only minute bars with the
// symbol page's reader-visible data-use evidence.
func NewWithLiveRSIAndDataUseReader(source Source, streams RunStreamSource, rsi MinuteBarSource, reader DataUseReader, opts ...Option) (http.Handler, error) {
	return newHandlerWithDataUseAndRSI(source, streams, reader, rsi, 30*time.Second, 20*time.Second, opts...)
}

func newHandler(source Source, streams RunStreamSource, block, heartbeat time.Duration) (http.Handler, error) {
	return newHandlerWithDataUseAndRSI(source, streams, nil, nil, block, heartbeat)
}

// newHandlerWithRSI retains the live-RSI constructor used by the board's
// existing handler tests.
func newHandlerWithRSI(source Source, streams RunStreamSource, rsi MinuteBarSource, block, heartbeat time.Duration) (http.Handler, error) {
	return newHandlerWithRequests(source, streams, rsi, nil, block, heartbeat)
}

func newHandlerWithRequests(source Source, streams RunStreamSource, rsi MinuteBarSource, requests *autotrader.MinuteRequests, block, heartbeat time.Duration) (http.Handler, error) {
	return newHandlerWithCalendar(source, streams, rsi, requests, nil, block, heartbeat)
}

func newHandlerWithCalendar(source Source, streams RunStreamSource, rsi MinuteBarSource, requests *autotrader.MinuteRequests, sessions MinuteSessionSource, block, heartbeat time.Duration) (http.Handler, error) {
	return newHandlerWithCalendarAndDataUse(source, streams, nil, rsi, requests, sessions, block, heartbeat)
}

func newHandlerWithDataUseAndRSI(source Source, streams RunStreamSource, reader DataUseReader, rsi MinuteBarSource, block, heartbeat time.Duration, opts ...Option) (http.Handler, error) {
	return newHandlerWithCalendarAndDataUse(source, streams, reader, rsi, nil, nil, block, heartbeat, opts...)
}

func newHandlerWithCalendarAndDataUse(source Source, streams RunStreamSource, reader DataUseReader, rsi MinuteBarSource, requests *autotrader.MinuteRequests, sessions MinuteSessionSource, block, heartbeat time.Duration, opts ...Option) (http.Handler, error) {
	s := server{source: source, dataUse: reader, rsi: rsi, sessions: sessions, requests: newMinuteRequestCoordinator(requests), runs: newRunFeed(streams, block, heartbeat), latest: newLatestRunCache(source), atReads: newATMemo(), reads: newRunReads(), contextCache: newLatestContextCache(nil), chartContexts: newChartContextCache(), zones: newZoneState(), reviews: newReviewState(), patterns: newPatternState(), fakeouts: newFakeoutState()}
	for _, opt := range opts {
		opt(&s)
	}
	if s.deferred {
		s.reads.shareRuns()
		s.latest.committed = s.reads.commit
	}
	views, err := template.New("").Funcs(template.FuncMap{
		"hasStrategies":         func() bool { return s.strategies != nil },
		"hasZoneRecord":         func() bool { return s.zoneRecord != nil },
		"hasCriteria":           func() bool { return s.criteria != nil },
		"hasCriterionResults":   func() bool { return s.criteria != nil && s.criterionResults != nil },
		"practiceCriterionURL":  practiceCriterionURL,
		"splitCriterionOptions": strings.Fields,
		"hasPlans":              func() bool { return s.plans != nil },
		"hasBracketPlans":       func() bool { return s.bracket != nil },
		"hasRRRecords":          func() bool { _, ok := s.practice.(rrRecordStore); return ok },
		"hasQuiz":               func() bool { return s.quiz != nil },
		"hasTradeJournal":       func() bool { return s.journal != nil },
		"pivotChartURL":         s.pivotChartURL,
		"asset":                 assetURL,
		"drawnRule":             func() string { return drawnRule },
		"hasOrderBoard":         func() bool { return s.orders != nil },
		"levelPlansEnabled":     func() bool { return s.orders != nil && s.orders.LevelPlansEnabled() },
		"orderPlansURL":         orderPlansURL,
		"priceTime":             priceTime, "rawPrice": rawPrice,
		"displayPlanPrice": displayPlanPrice, "displayPlanPriceForMarket": displayPlanPriceForMarket, "displayPlanQuantity": displayPlanQuantity,
		"displayPlanAmount": displayPlanAmount, "displayPlanAmountForMarket": displayPlanAmountForMarket,
		"displayRawPrice": displayRawPrice, "displayStoredPrice": displayStoredPrice, "displayNumber": displayNumber,
		"storedBar": storedBar, "pointBasis": pointBasis,
		"label": label, "date": date, "priceBasis": priceBasis, "priceBasisValue": priceBasisValue, "age": age,
		"rowKindLabel":  rowKindLabel,
		"addOnEvidence": addOnEvidence,
		"score":         score, "scoreTitle": scoreTitle, "percent": percent, "readiness": readiness,
		"readinessTitle": readinessTitle, "unknown": unknown, "rowReason": rowReason, "usageLabel": usageLabel,
		"recordedUsage": recordedUsage,
		"shortID":       shortID, "coverage": coverage, "factorGroups": factorGroups,
		"stateLabel": stateLabel, "sessionHeading": sessionHeading, "scoreTone": scoreTone,
		"planReason": planReason, "present": present, "chartURL": chartURL,
		"planView": func(row autotrader.ScoringRow, market, board, session, venue, runID string) planView {
			return newPlanView(row, market, board, session, venue, runID, nowFunc(), planEvidence{})
		},
		"pointPlanLinked": func(board, rowKind string) bool {
			// The point-in-time plan carries no row kind or side: only the
			// new-entry row can claim it (hk 8589).
			return board == "buy" && effectiveRowKind(rowKind) == "new_entry"
		},
		"derivedPlanReason":  derivedPlanReason,
		"derivedWatchReason": derivedWatchReason, "planValidDate": planValidDate,
		"historicalPlanState": historicalPlanState, "planExpiry": planExpiry, "planRationale": planRationale,
		"observationText": observationText, "observationTitle": observationTitle,
		"currentSession": currentSession, "storedSession": storedSession, "storedLabel": storedLabel,
		"cutoffHM": cutoffHM, "scoreExcluded": scoreExcluded, "formatRSI": formatRSI, "formatRSITime": formatRSITime,
		"formatLatestRSITime": formatLatestRSITime,
		"liveRSIURL":          liveRSIURL,
		"liveRSIRequestURL":   liveRSIRequestURL,
		"signalLabel":         signalLabel, "signalValue": signalValue,
		"symbolURL":             symbolURL,
		"formatRSILastReceived": formatRSILastReceived,
		"candidateView":         func(row candidate, board, runID string) candidateView { return candidateView{row, board, runID} },
		"nextLimit":             func(limit int) int { return limit + pageSize },
		"screenerStatus":        screenerStatus,
	}).ParseFS(files, "*.html")
	if err != nil {
		return nil, err
	}
	s.views = views
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.trackRoute("root", s.board))
	mux.HandleFunc("GET /symbol", s.trackRoute("symbol", s.symbol))
	mux.HandleFunc("GET /symbol/chart", s.trackRoute("symbol.chart", s.symbolChart))
	mux.HandleFunc("GET /symbol/chart/data", s.trackRoute("symbol.chart.data", s.symbolChartData))
	mux.HandleFunc("GET /symbol/chart/holdings", s.trackRoute("symbol.chart.holdings", s.symbolChartHoldings))
	mux.HandleFunc("POST /symbol/chart/risk-reward", s.trackRoute("symbol.chart.risk_reward", s.chartRiskReward))
	if s.criteria != nil {
		mux.HandleFunc("GET /criteria", s.trackRoute("criteria", s.criteriaPage))
		mux.HandleFunc("GET /criteria/new", s.trackRoute("criteria.new", s.criterionForm))
		mux.HandleFunc("POST /criteria/new", s.trackRoute("criteria.save", s.criterionForm))
		if s.criterionResults != nil {
			mux.HandleFunc("GET /criteria/{key}/results", s.trackRoute("criteria.results", s.criterionResultsPage))
			mux.HandleFunc("GET /criteria/{key}", s.trackRoute("criteria.results_redirect", s.criterionResultsRedirect))
		}
	}
	mux.HandleFunc("GET /risk-reward-record", s.trackRoute("risk_reward_record", s.rrRecords))
	mux.HandleFunc("POST /risk-reward-record", s.trackRoute("risk_reward_record.save", s.rrRecords))
	if s.quiz != nil {
		s.quizRoutes(mux)
	}
	if s.journal != nil {
		mux.HandleFunc("GET /journal", s.trackRoute("journal", s.journalList))
		mux.HandleFunc("GET /journal/dashboard", s.trackRoute("journal.dashboard", s.journalDashboardPage))
		mux.HandleFunc("GET /journal/analysis", s.trackRoute("journal.analysis", s.journalAnalysisPage))
		mux.HandleFunc("POST /journal/analysis/cycle", s.trackRoute("journal.analysis.cycle", s.journalCycleAct))
		mux.HandleFunc("GET /journal/calculator", s.trackRoute("journal.calculator", s.journalCalculatorPage))
		mux.HandleFunc("POST /journal/calculator", s.trackRoute("journal.calculator.calculate", s.journalCalculatorPage))
		mux.HandleFunc("POST /journal/tags", s.trackRoute("journal.tags.add", s.journalTagAdd))
		mux.HandleFunc("POST /journal/tags/retire", s.trackRoute("journal.tags.retire", s.journalTagRetire))
		mux.HandleFunc("GET /journal/new", s.trackRoute("journal.new", s.journalNew))
		mux.HandleFunc("POST /journal/new", s.trackRoute("journal.new.save", s.journalNew))
		mux.HandleFunc("POST /journal/chart-preview", s.trackRoute("journal.chart_preview", s.journalChartPreview))
		mux.HandleFunc("POST /journal/risk-preview", s.trackRoute("journal.risk_preview", s.journalRiskPreview))
		mux.HandleFunc("GET /journal/{id}", s.trackRoute("journal.detail", s.journalDetail))
		mux.HandleFunc("POST /journal/{id}", s.trackRoute("journal.detail.save", s.journalDetail))
		mux.HandleFunc("POST /journal/{id}/review", s.trackRoute("journal.detail.review", s.journalReview))
		if _, ok := s.journal.(journalNonEntryStore); ok {
			mux.HandleFunc("GET /journal/non-entry", s.trackRoute("journal.non_entry", s.journalNonEntry))
			mux.HandleFunc("POST /journal/non-entry", s.trackRoute("journal.non_entry.save", s.journalNonEntry))
		}
		if _, ok := s.journal.(journalPendingStore); ok {
			mux.HandleFunc("GET /journal/pending", s.trackRoute("journal.pending", s.journalPending))
			mux.HandleFunc("POST /journal/pending/act", s.trackRoute("journal.pending.act", s.journalPendingAct))
		}
	}
	mux.HandleFunc("POST /symbol/chart/practice", s.trackRoute("symbol.chart.practice", s.chartPractice))
	mux.HandleFunc("POST /symbol/chart/lines", s.trackRoute("symbol.chart.lines", s.chartLineSave))
	mux.HandleFunc("POST /symbol/chart/lines/retire", s.trackRoute("symbol.chart.lines.retire", s.chartLineRetire))
	mux.HandleFunc("POST /symbol/chart/positions", s.trackRoute("symbol.chart.positions", s.chartPositionAct))
	mux.HandleFunc("GET /symbol/first-screen", s.trackRoute("symbol.first_screen", s.symbolFirstScreen))
	mux.HandleFunc("GET /symbol/run", s.trackRoute("symbol.run", s.symbolSummaryFragment))
	mux.HandleFunc("GET /symbol/evidence", s.trackRoute("symbol.evidence", s.symbolEvidenceFragment))
	mux.HandleFunc("GET /symbol/timeline", s.trackRoute("symbol.timeline", s.symbolTimelineFragment))
	mux.HandleFunc("GET /symbol/search", s.trackRoute("symbol.search", s.searchSymbol))
	mux.HandleFunc("POST /symbol/prices", s.trackRoute("symbol.prices", s.latestSymbolPrices))
	mux.HandleFunc("POST /symbol/context", s.trackRoute("symbol.context", s.latestSymbolContext))
	mux.HandleFunc("GET /run-notice", s.trackRoute("run-notice", s.runNotice))
	mux.HandleFunc("GET /latest-status", s.trackRoute("latest-status", s.latestStatus))
	mux.HandleFunc("GET /live-rsi", s.trackRoute("live-rsi", s.liveRSIFragment))
	mux.HandleFunc("POST /live-rsi/request", s.trackRoute("live-rsi.request", s.requestLiveRSI))
	mux.HandleFunc("GET /movers", s.trackRoute("movers", s.moversPage))
	mux.HandleFunc("POST /movers/market-snapshot", s.trackRoute("movers.market-snapshot", s.marketSnapshot))
	mux.HandleFunc("POST /movers/upbit-snapshot", s.trackRoute("movers.upbit-snapshot", s.upbitSnapshot))
	mux.HandleFunc("GET /kr-analysis", s.trackRoute("kr-analysis", s.krAnalysisPage))
	mux.HandleFunc("POST /kr-analysis/run", s.trackRoute("kr-analysis.run", s.krAnalysisRun))
	mux.HandleFunc("POST /kr-analysis/benchmark", s.trackRoute("kr-analysis.benchmark", s.krAnalysisBenchmark))
	mux.HandleFunc("GET /kr-analysis/status", s.trackRoute("kr-analysis.status", s.krAnalysisStatus))
	if s.plans != nil {
		mux.HandleFunc("GET /plans", s.trackRoute("plans", s.plansPage))
		mux.HandleFunc("POST /plans", s.plansPage)
	}
	if s.bracket != nil {
		mux.HandleFunc("GET /bracket-plans", s.trackRoute("bracket-plans", s.bracketPlansPage))
		mux.HandleFunc("GET /bracket-plans/new", s.trackRoute("bracket-plans.new", s.bracketPlanForm))
		mux.HandleFunc("POST /bracket-plans/new", s.trackRoute("bracket-plans.create", s.bracketPlanCreate))
		mux.HandleFunc("GET /bracket-plans/{id}", s.trackRoute("bracket-plans.detail", s.bracketPlanDetailPage))
		mux.HandleFunc("POST /bracket-plans/{id}/approve", s.trackRoute("bracket-plans.approve", s.bracketPlanApprove))
		mux.HandleFunc("POST /bracket-plans/{id}/cancel", s.trackRoute("bracket-plans.cancel", s.bracketPlanCancel))
	}
	if s.zoneRecord != nil {
		mux.HandleFunc("GET /zone-record", s.trackRoute("zone-record", s.zoneRecordList))
		mux.HandleFunc("GET /zone-record/{symbol}/{formed}", s.trackRoute("zone-record.zone", s.zoneRecordDetail))
	}
	mux.HandleFunc("GET /signals", s.trackRoute("signals", s.signalsPage))
	mux.HandleFunc("GET /zones", s.trackRoute("zones", s.zonesPage))
	mux.HandleFunc("GET /review-candidates", s.trackRoute("review-candidates", s.reviewCandidatesPage))
	mux.HandleFunc("GET /fakeouts", s.trackRoute("fakeouts", s.fakeoutsPage))
	mux.HandleFunc("GET /patterns", s.patternsPage)
	mux.HandleFunc("POST /patterns", s.patternsPage)
	mux.HandleFunc("POST /zones", s.zonesPage)
	mux.HandleFunc("GET /industry", s.trackRoute("industry", s.industryPage))
	mux.HandleFunc("GET /events", s.trackRoute("events", s.runs.serve))
	mux.HandleFunc("GET /strategies", s.trackRoute("strategies", s.strategiesPage))
	mux.HandleFunc("GET /orders", s.trackRoute("orders", s.ordersPage))
	mux.HandleFunc("GET /collection-status", s.trackRoute("collection-status", s.collectionStatusPage))
	mux.HandleFunc("GET /strategies/confirm", s.trackRoute("strategies.confirm", s.strategyConfirm))
	mux.HandleFunc("POST /strategies/approve", s.trackRoute("strategies.approve", s.strategyAct(actionApprove)))
	mux.HandleFunc("POST /strategies/pause", s.trackRoute("strategies.pause", s.strategyAct(actionPause)))
	mux.HandleFunc("GET /order-approvals", s.trackRoute("order-approvals", s.approvalInbox))
	mux.HandleFunc("GET /order-approvals/proposal", s.trackRoute("order-approvals.proposal", s.approvalDetail))
	mux.HandleFunc("GET /order-approvals/confirm", s.trackRoute("order-approvals.confirm", s.approvalConfirm))
	for _, action := range []string{autotrader.ApprovalApprove, autotrader.ApprovalDeny, autotrader.ApprovalLossCutConfirm} {
		mux.HandleFunc("POST /order-approvals/"+action, s.trackRoute("order-approvals."+action, s.approvalAct(action)))
	}
	mux.HandleFunc("POST /order-approvals/loss-cut-review", s.trackRoute("order-approvals.loss-cut-review", s.lossCutReview))
	mux.HandleFunc("GET /order-requests/plans", s.trackRoute("order-requests.plans", s.orderPlans))
	mux.HandleFunc("GET /order-requests/preview", s.trackRoute("order-requests.preview", s.orderPreview))
	mux.HandleFunc("GET /order-requests/confirm", s.trackRoute("order-requests.confirm", s.orderConfirm))
	mux.HandleFunc("POST /order-requests", s.trackRoute("order-requests.create", s.orderCreate))
	if err := mountAssets(mux); err != nil {
		return nil, err
	}
	return boardHandler{board: s, HandlerFunc: func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if r.Method == http.MethodHead && headIsHeaderOnly(mux, r) {
			// A liveness probe asks HEAD of the pages every 30 s; running the
			// page would read AT for a body that is thrown away (hk 8880).
			w.WriteHeader(http.StatusOK)
			return
		}
		mux.ServeHTTP(w, r)
	}}, nil
}

// headIsHeaderOnly reports whether a HEAD request is answered with 200 and no
// work: it matched a GET page route of the board. /events is a stream and the
// assets are static, so both keep their own handlers; an unknown path keeps
// the mux's 404.
func headIsHeaderOnly(mux *http.ServeMux, r *http.Request) bool {
	_, pattern := mux.Handler(r)
	return strings.HasPrefix(pattern, "GET /") && pattern != "GET /events" && !strings.HasPrefix(pattern, "GET /assets/")
}

func (s server) trackRoute(name string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.markCollectionRead("board", "endpoint:"+name)
		next(w, r)
	}
}

type selection struct {
	Market, RunID, Board, Filter, RowKind string
	Limit                                 int
}

func parseSelection(q url.Values) (selection, bool) {
	s := selection{Market: q.Get("market"), RunID: q.Get("run"), Board: q.Get("board"), Filter: q.Get("q"), RowKind: q.Get("row_kind"), Limit: pageSize}
	if s.Market == "" {
		s.Market = "kr"
	}
	if s.Board == "" {
		s.Board = "buy"
	}
	if raw := q.Get("limit"); raw != "" {
		limit, err := strconv.Atoi(raw)
		if err != nil || limit < pageSize || limit%pageSize != 0 {
			return s, false
		}
		s.Limit = limit
	}
	return s, autotrader.ValidMarket(s.Market) && (s.RunID == "" || autotrader.ValidRunID(s.RunID)) &&
		boardLabels[s.Board] != "" && filterLength(s.Filter) <= maxFilterLength && validRowKind(s.RowKind)
}

func validRowKind(kind string) bool {
	return kind == "" || kind == "new_entry" || kind == "add_on"
}

func effectiveRowKind(kind string) string {
	if kind == "" {
		return "new_entry"
	}
	return kind
}

func rowKindLabel(kind string) string {
	if effectiveRowKind(kind) == "add_on" {
		return "추가 매수"
	}
	return "신규 진입"
}

func filterLength(value string) int {
	length := 0
	for _, r := range value {
		length += utf16.RuneLen(r)
	}
	return length
}

func (s selection) url(path string, symbol string) string {
	q := url.Values{"market": {s.Market}, "board": {s.Board}}
	if s.RunID != "" {
		q.Set("run", s.RunID)
	}
	if s.Filter != "" {
		q.Set("q", s.Filter)
	}
	if s.Limit > pageSize {
		q.Set("limit", strconv.Itoa(s.Limit))
	}
	if symbol != "" {
		q.Set("symbol", symbol)
		if s.RowKind != "" {
			q.Set("row_kind", s.RowKind)
		}
	}
	return path + "?" + q.Encode()
}

type link struct {
	Name, URL     string
	Current, Sell bool
}

type candidate struct {
	autotrader.ScoringRow
	Market string
	// Session and Venue come from the run and label the row's plan.
	Session, Venue string
	URL            string
	// Delta is the rank movement against the prev_run comparison run:
	// ▲n, ▼n, 신규 or 유지. Empty when there is no comparison run or the
	// row left the ranking.
	Delta string
}

type candidateView struct {
	candidate
	Board string
	RunID string
}

// symbolChoice is one search result. Label, Pair and Market are set for a
// crypto result: Market is the venue (upbit or binance) the URL opens.
type symbolChoice struct{ Symbol, Name, URL, Label, Pair, Market string }

type symbolSearchPage struct {
	Market, Query string
	Choices       []symbolChoice
	// Notice says why the run rows were not searched; Direct then links to the
	// page of a term that looks like a code.
	Notice string
	Direct *link
}

type boardPage struct {
	selection
	Markets, Boards, Screens []link
	Summary                  []boardSummary
	Runs                     []autotrader.ScoringRunSummary
	Run                      *autotrader.ScoringRun
	Ranked, Excluded         []candidate
	PlanCount                int
	State, Reason            string
	More                     bool
	HasRows                  bool
	FetchedAt                time.Time
	Loading                  bool
	RefreshError             bool
	LatestListReady          bool
	// Freshness is the run's three times and, for a stale value, its reason.
	Freshness freshnessView
	// Rev is the cache revision the default page was rendered at; the tab
	// reloads when the cache moves to another run after it.
	Rev             uint64
	CacheGeneration string
}

// moversPage is the standalone 오늘 움직임 screen. It carries only the
// market/run selectors needed for shared navigation; it never reads the
// candidate-run source, so a candidate failure cannot break it.
type moversPage struct {
	Market  string
	RunID   string
	Markets []link
	Screens []link
	Movers  *moverSection
	// NoSource marks a board with no movers source wired: the page explains
	// instead of 404ing so the shared tab never dead-links.
	NoSource bool
	// MissingSource names the source a market's movers lack (upbit).
	MissingSource string
	HasKRResearch bool
	// Coin is the Upbit tab's analysis block, set only when the coin reads are wired.
	Coin *coinPanel
}

func screenLinks(market, runID, current string, query url.Values) []link {
	links := []link{
		{Name: "후보 점수표", URL: candidateScreenURL(market, runID), Current: current == "board"},
		{Name: "오늘 움직임", URL: moversScreenURL(market, runID), Current: current == "movers"},
		{Name: "산업", URL: industryMarketURL(market), Current: current == "industry"},
		{Name: "신호", URL: signalsURL(market, runID, "", "", 0), Current: current == "signals"},
	}
	for i := range links {
		u, _ := url.Parse(links[i].URL)
		q := u.Query()
		for _, key := range []string{"signal_date", "signal"} {
			if value := query.Get(key); value != "" {
				q.Set(key, value)
			}
		}
		u.RawQuery = q.Encode()
		links[i].URL = u.String()
	}
	return links
}

func candidateScreenURL(market, runID string) string {
	q := url.Values{"market": {market}, "board": {"buy"}}
	if runID != "" {
		q.Set("run", runID)
	}
	return "/?" + q.Encode()
}

func moversScreenURL(market, runID string) string {
	q := url.Values{"market": {market}}
	if runID != "" {
		q.Set("run", runID)
	}
	return "/movers?" + q.Encode()
}

type boardSummary struct {
	Name, State, Reason, Observed string
}

func (s server) board(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Vary", "HX-Request")
	query, err := url.ParseQuery(r.URL.RawQuery)
	selected, ok := parseSelection(query)
	if err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	partial := r.Header.Get("HX-Request") == "true" && selected.RunID != ""
	page := boardPage{selection: selected}
	id := selected.RunID
	// Every AT read of this page shares one budget (hk 9126): a read past it
	// renders the last good answer or a delay notice instead of holding the page.
	ctx, cancel := withATBudget(r.Context())
	defer cancel()
	if !partial {
		page.Screens = screenLinks(selected.Market, selected.RunID, "board", query)
		for _, market := range markets {
			page.Markets = append(page.Markets, link{
				Name: label(market), URL: (selection{Market: market, Board: "buy"}).url("/", ""),
				Current: market == selected.Market,
			})
		}
		if id == "" {
			// The default is the newest stored run. The cache is checked
			// against AT's newest run id on every open, not trusted for its
			// age: a change run stored seconds after the last read must show.
			s.latest.refreshIfDue(r.Context(), selected.Market)
			s.latest.verifyLatest(ctx, selected.Market)
			cached := s.latest.snapshot(selected.Market)
			observe.CacheUsed(r.Context(), cached.fetched)
			page.Runs, page.FetchedAt, page.Rev = cached.runs, cached.fetched, cached.rev
			page.CacheGeneration = s.latest.generation
			page.LatestListReady = !cached.fetched.IsZero()
			page.RefreshError = cached.lastErr != nil
			page.Freshness.Reason = latestStaleReason(cached)
			if s.latest.checking(selected.Market) {
				page.Freshness.Reason = atDelayReason(cached.fetched)
			}
			if cached.fetched.IsZero() || len(cached.runs) == 0 {
				s.render(w, r, "board", page, http.StatusOK)
				return
			}
			id = cached.run.ID
			page.Run = &cached.run
		} else {
			s.latest.refreshIfDue(r.Context(), selected.Market)
			cached := s.latest.snapshot(selected.Market)
			observe.CacheUsed(r.Context(), cached.fetched)
			page.Runs, page.FetchedAt = cached.runs, cached.fetched
			page.LatestListReady = !cached.fetched.IsZero()
			page.RefreshError = cached.lastErr != nil
		}
	}
	if id == "" {
		s.render(w, r, "board", page, http.StatusOK)
		return
	}
	var run autotrader.ScoringRun
	if page.Run != nil {
		run = *page.Run
	} else {
		read := budgetedRead(ctx, s.atReads, "run:"+selected.Market+":"+id, func(c context.Context) (autotrader.ScoringRun, error) {
			return s.source.Run(c, selected.Market, id)
		})
		if !read.Usable() {
			message := "점수 회차를 불러올 수 없습니다."
			if read.Delayed {
				message = "AT 응답 지연으로 점수 회차를 아직 불러오지 못했습니다. 잠시 후 다시 시도해 주세요."
			}
			s.upstreamError(w, r, read.Err, message)
			return
		}
		run = read.Value
		if read.Stale {
			page.FetchedAt = read.At
			page.Freshness.Reason = atDelayReason(read.At)
		}
	}
	page.Run = &run
	if !partial {
		found := false
		for _, summary := range page.Runs {
			found = found || strings.EqualFold(summary.ID, run.ID)
		}
		if selected.RunID != "" {
			page.RunID = run.ID
		}
		if !found {
			page.Runs = append(page.Runs, run.ScoringRunSummary)
		}
	}
	if !partial {
		if selected.RunID != "" {
			page.FetchedAt = time.Now() // a pinned run was read from AT just now
		}
		page.Freshness = buildFreshness(run, page.FetchedAt, page.Freshness.Reason)
	}
	page.fillRows(run)
	s.annotateDeltas(ctx, &page, run, query.Get("prev_run"))
	view := "board"
	if partial {
		view = "rows"
	}
	s.render(w, r, view, page, http.StatusOK)
}

func (s server) latestStatus(w http.ResponseWriter, r *http.Request) {
	market := r.URL.Query().Get("market")
	if !autotrader.ValidMarket(market) {
		http.NotFound(w, r)
		return
	}
	s.latest.refreshIfDue(r.Context(), market)
	state := s.latest.snapshot(market)
	observe.CacheUsed(r.Context(), state.fetched)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(struct {
		FetchedAt int64  `json:"fetched_at"`
		AttemptAt int64  `json:"attempt_at"`
		Loading   bool   `json:"loading"`
		Failed    bool   `json:"failed"`
		RunID     string `json:"run_id"`
		// Rev advances when the cached run changes to another run (or none).
		// A tab rendered at an older Rev whose run differs reloads: that is
		// how a rollback or a cleared market reaches an open page, while a
		// cache that is merely behind a live-swapped run (same Rev) is ignored.
		Rev             uint64 `json:"rev"`
		CacheGeneration string `json:"cache_generation"`
		// StaleReason is why the cached run may be old; empty when current.
		StaleReason string `json:"stale_reason"`
	}{FetchedAt: state.fetched.UnixMilli(), AttemptAt: state.attempt.UnixMilli(), Loading: state.refresh != nil || state.fetched.IsZero(), Failed: state.lastErr != nil, RunID: state.run.ID, Rev: state.rev, CacheGeneration: s.latest.generation, StaleReason: latestStaleReason(state)})
}

// annotateDeltas marks each visible row with its rank movement against the
// prev_run comparison run. A missing, identical or failed comparison run
// leaves every row without a span; the board still renders.
func (s server) annotateDeltas(ctx context.Context, page *boardPage, run autotrader.ScoringRun, prevID string) {
	prev, ok := s.prevRanks(ctx, page.Market, page.Board, run.ID, prevID)
	if !ok {
		return
	}
	for i := range page.Ranked {
		page.Ranked[i].Delta = rankDelta(prev[rankKey(page.Ranked[i].ScoringRow, page.Board)], page.Ranked[i].Rank)
	}
	for i := range page.Excluded {
		page.Excluded[i].Delta = rankDelta(prev[rankKey(page.Excluded[i].ScoringRow, page.Board)], page.Excluded[i].Rank)
	}
}

func rankKey(row autotrader.ScoringRow, board string) string {
	if board == "buy" {
		return row.Symbol + "\x00" + effectiveRowKind(row.RowKind)
	}
	return row.Symbol
}

// prevRanks maps each symbol of the comparison run's board to its rank. A nil
// rank means the symbol was present but unranked; an absent symbol reads as a
// nil lookup. The second result is false when there is no usable comparison.
func (s server) prevRanks(ctx context.Context, market, board, curID, prevID string) (map[string]*int, bool) {
	if prevID == "" || strings.EqualFold(prevID, curID) || !autotrader.ValidRunID(prevID) {
		return nil, false
	}
	prev := budgetedRead(ctx, s.atReads, "run:"+market+":"+prevID, func(c context.Context) (autotrader.ScoringRun, error) {
		return s.source.Run(c, market, prevID)
	})
	if !prev.Usable() {
		return nil, false
	}
	rows, ok := prev.Value.Boards[board]
	if !ok {
		return nil, false
	}
	ranks := make(map[string]*int, len(rows))
	for _, row := range rows {
		key := rankKey(row, board)
		if _, dup := ranks[key]; dup {
			continue
		}
		if row.Rank == nil {
			ranks[key] = nil
			continue
		}
		rank := *row.Rank
		ranks[key] = &rank
	}
	return ranks, true
}

func (p *boardPage) fillRows(run autotrader.ScoringRun) {
	summaryBoards := []string{"sell", "cash_raising"}
	if run.Market == "binance" {
		summaryBoards = append(summaryBoards, "futures_close", "futures_short")
	}
	for _, name := range summaryBoards {
		if run.Boards[name] == nil {
			continue
		}
		state := run.States[name]
		if state.State == "not_applicable" {
			continue
		}
		reason := ""
		if state.Reason != "" {
			reason = label(state.Reason)
		}
		item := boardSummary{Name: label(name), State: stateLabel(state.State), Reason: reason}
		if state.State == "held" && state.Reason == "holdings_snapshot_stale" {
			item.Observed = holdingsObservation(run.Boards[name], run.CutoffAt)
		}
		p.Summary = append(p.Summary, item)
	}
	var available []string
	for _, name := range boards {
		if applies(run, name) {
			available = append(available, name)
		}
	}
	if len(available) == 0 {
		p.Reason = "이 회차에 적용되는 후보 보드가 없습니다."
		return
	}
	if !applies(run, p.Board) {
		p.Board = available[0]
	}
	for _, name := range available {
		tab := selection{Market: p.Market, RunID: p.RunID, Board: name}
		p.Boards = append(p.Boards, link{label(name), tab.url("/", ""), name == p.Board, name == "sell"})
	}
	state := run.States[p.Board]
	p.State, p.Reason = state.State, label(state.Reason)
	if p.Reason == "" && (p.State == "held" || p.State == "unavailable") {
		p.Reason = "사유 미확인"
	}
	rows := run.Boards[p.Board]
	p.HasRows = len(rows) > 0 && state.State != "unavailable"
	if !p.HasRows {
		if p.Reason == "" {
			p.Reason = "선택한 회차에 이 보드의 후보 데이터가 저장되지 않았습니다."
		}
		return
	}
	filter := strings.ToLower(strings.TrimSpace(p.Filter))
	var visible []autotrader.ScoringRow
	for _, row := range rows {
		if strings.Contains(strings.ToLower(row.Name+" "+row.Symbol), filter) {
			visible = append(visible, row)
		}
	}
	sort.SliceStable(visible, func(i, j int) bool {
		a, b := visible[i], visible[j]
		if excluded(a) != excluded(b) {
			return !excluded(a)
		}
		return a.Rank != nil && (b.Rank == nil || *a.Rank < *b.Rank)
	})
	pinned := p.selection
	pinned.RunID = run.ID
	if len(visible) > p.Limit {
		p.More = true
		visible = visible[:p.Limit]
	}
	// Each row keeps its own plan: the same symbol on two boards or two buy
	// row kinds never shares one plan (hk 8542).
	countedPlans := make(map[string]struct{})
	for _, row := range visible {
		link := pinned
		link.RowKind = effectiveRowKind(row.RowKind)
		entry := candidate{ScoringRow: row, Market: p.Market, Session: run.Session, Venue: run.Venue, URL: link.url("/symbol", row.Symbol)}
		if p.Board == "buy" {
			if plan, _ := attachPlan(row, p.Board, run.ID); plan != nil {
				if _, counted := countedPlans[row.Symbol]; !counted {
					countedPlans[row.Symbol] = struct{}{}
					p.PlanCount++
				}
			}
		}
		if excluded(row) {
			p.Excluded = append(p.Excluded, entry)
		} else {
			p.Ranked = append(p.Ranked, entry)
		}
	}
}

func holdingsObservation(rows []autotrader.ScoringRow, cutoff time.Time) string {
	var oldest *time.Time
	if len(rows) == 0 {
		return "보유 관찰 시각 미확인"
	}
	for _, row := range rows {
		observed := row.HoldingsOldestObservedAt
		if observed == nil || observed.IsZero() {
			return "보유 관찰 시각 미확인"
		}
		if oldest == nil || observed.Before(*oldest) {
			oldest = observed
		}
	}
	if oldest == nil {
		return "보유 관찰 시각 미확인"
	}
	return "보유 관찰 시각 " + date(*oldest) + " · 컷오프 기준 " + ageAt(*oldest, cutoff)
}

func applies(run autotrader.ScoringRun, board string) bool {
	return run.Boards[board] != nil && run.States[board].State != "not_applicable"
}

func excluded(row autotrader.ScoringRow) bool {
	reason := rowReason(row)
	return row.ExclusionReason != "" || strings.HasPrefix(reason, "required_factor_missing:") ||
		(row.Rank == nil && reason != "" && reason != "not_recorded" && reason != "readiness_unknown")
}

func (s server) symbol(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if _, ok := parseSelection(query); err != nil || !ok || query.Get("market") == "" {
		http.NotFound(w, r)
		return
	}
	if query.Get("symbol") == "" && query.Get("q") != "" {
		s.searchSymbol(w, r)
		return
	}
	req, ok := parseSymbolRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if s.defers(r.Context()) {
		s.symbolShell(w, r, req)
		return
	}
	selected, symbol, detail, detailURL := req.selected, req.symbol, req.detail, req.detailURL
	if selected.RunID == "" {
		view := s.latestPrices(req)
		research := s.latestContextFor(r.Context(), selected.Market, symbol, time.Time{}, false)
		research.ShouldRead = detail && research.ShouldRead
		first := s.firstScreenFor(r.Context(), selected.Market, symbol, nil, research, view, detail, false)
		view.ReadURL = withSince(view.ReadURL, first.since)
		research.ReadURL, research.RefreshURL = withSince(research.ReadURL, first.since), withSince(research.RefreshURL, first.since)
		s.render(w, r, "symbol-latest", symbolPageData{
			selection: selected, Symbol: symbol, Name: query.Get("name"), Back: selected.url("/", ""), DetailURL: detailURL,
			First: first, Prices: view, Context: research,
		}, http.StatusOK)
		return
	}
	run, err := s.symbolRun(r.Context(), selected.Market, selected.RunID, symbol)
	if err != nil {
		s.upstreamError(w, r, err, "종목 상세를 불러올 수 없습니다.")
		return
	}
	if len(run.FactorValidation) == 0 {
		// The v1 symbol projection keeps factor validation_state but omits the
		// run-level source provenance. Read that evidence from the stored run
		// endpoint and leave it unknown if the projection is unavailable.
		if factors, readErr := s.factorValidation(r.Context(), selected.Market, selected.RunID); readErr == nil {
			run.FactorValidation = factors
		}
	}
	selected.RowKind = effectiveRowKind(selected.RowKind)
	row, ok := selectRow(run, selected.Board, symbol, selected.RowKind, req.rowKindExplicit)
	if !ok {
		http.NotFound(w, r)
		return
	}
	selected.RowKind = effectiveRowKind(row.RowKind)
	name := run.Name
	if name == "" {
		name = row.Name
	}
	var prices *priceMinutes
	var rsi []liveRSIValue
	var rsiErr string
	var request bool
	retro := req.retro()
	if s.latestMinutes != nil || s.storedMinutes != nil || retro {
		prices = s.symbolPrices(r.Context(), selected, run, symbol, query)
	}
	if !retro && (prices == nil || s.rsi != nil) {
		rsi, _, rsiErr = s.liveRSIData(r.Context(), selected.Market, symbol, nowFunc())
		request = detail && s.requests.client != nil && s.sessions != nil && rsiErr == ""
	}
	poll := detail && (liveRSIPoll(rsi) || request)
	research := s.latestContextFor(r.Context(), selected.Market, symbol, run.CutoffAt, retro)
	research.ShouldRead = detail && research.ShouldRead
	first := s.firstScreenFor(r.Context(), selected.Market, symbol, &symbolRun{run: run, board: selected.Board, row: row}, research, prices, detail, retro)
	if prices != nil && !prices.Retro {
		prices.AutoRead = detail
		prices.ReadURL = withSince(prices.ReadURL, first.since)
	}
	research.ReadURL, research.RefreshURL = withSince(research.ReadURL, first.since), withSince(research.RefreshURL, first.since)
	var swing *swingSection
	var timeline *timelineSection
	if detail {
		swing = s.swing(r.Context(), selected.Market, symbol, run.CutoffAt)
		timeline = withSwingEntries(s.timeline(r.Context(), selected.Market, symbol, run.ScoringRunSummary), swing)
	}
	s.render(w, r, "symbol", symbolPageData{
		selection: selected, Run: &run, Row: row, Factors: factorGroups(row.Factors),
		DataUse: buildDataUse(run, row, s.latestStoredTimes(r.Context(), run.Market, symbol)),
		RSI:     rsi, RSIError: rsiErr, Poll: poll, Request: request, Symbol: symbol, Name: name,
		Back: selected.url("/", ""), DetailURL: detailURL, Detail: detail, Timeline: timeline,
		Prices: prices, Swing: swing, Context: research, First: first,
		LiveRSI: prices == nil || !prices.Retro && (len(rsi) != 0 || rsiErr != ""),
	}, http.StatusOK)
}

func symbolURL(market, symbol, name string) string {
	u, _ := url.Parse((selection{Market: market, Board: "buy"}).url("/symbol", symbol))
	q := u.Query()
	if name != "" {
		q.Set("name", name)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func (s server) latestStoredTimes(ctx context.Context, market, symbol string) map[string]time.Time {
	if s.dataUse == nil {
		return nil
	}
	return s.dataUse.LatestStoredTimes(ctx, market, symbol)
}

func (s server) liveRSI(ctx context.Context, market, symbol string, now time.Time, startRequest bool) ([]liveRSIValue, string) {
	values, bars, errText := s.liveRSIData(ctx, market, symbol, now)
	if errText != "" {
		return values, errText
	}
	return s.requestMissingRSI(ctx, market, symbol, bars, values, now, startRequest), ""
}

func (s server) liveRSIData(ctx context.Context, market, symbol string, now time.Time) ([]liveRSIValue, []MinuteBar, string) {
	if market != "kr" && market != "us" {
		return []liveRSIValue{{Venue: "-", Reason: "미지원"}}, nil, ""
	}
	if s.rsi == nil {
		return nil, nil, "분봉 자료 연결 없음"
	}
	bars, err := s.rsi.ReadSessionMinutes(ctx, market, symbol, now)
	if err != nil {
		return nil, nil, "실시간 RSI 자료를 불러올 수 없습니다"
	}
	s.markCollectionRead("board", "public."+market+"_candles_1m")
	values := calculateLiveRSI(market, bars, now)
	return values, bars, ""
}

func (s server) liveRSIFragment(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	market, symbol := query.Get("market"), query.Get("symbol")
	if err != nil || !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) {
		http.NotFound(w, r)
		return
	}
	values, readErr := s.liveRSI(r.Context(), market, symbol, nowFunc(), false)
	s.render(w, r, "live-rsi", struct {
		Market   string
		Symbol   string
		RunID    string
		Board    string
		RSI      []liveRSIValue
		RSIError string
		Poll     bool
		Request  bool
	}{market, symbol, "", "", values, readErr, liveRSIPoll(values), false}, http.StatusOK)
}

func (s server) requestLiveRSI(w http.ResponseWriter, r *http.Request) {
	if s.requests.client == nil || s.sessions == nil || !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	market, runID, boardName, symbol := query.Get("market"), query.Get("run"), query.Get("board"), query.Get("symbol")
	if err != nil || !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) || !validBoardName(boardName) || !autotrader.ValidRunID(runID) {
		http.NotFound(w, r)
		return
	}
	run, err := s.symbolRows(r.Context(), market, runID, symbol)
	if err != nil || !applies(run, boardName) {
		http.NotFound(w, r)
		return
	}
	for _, row := range run.Boards[boardName] {
		if row.Symbol == symbol {
			_, _ = s.liveRSI(r.Context(), market, symbol, nowFunc(), true)
			w.WriteHeader(http.StatusNoContent)
			return
		}
	}
	http.NotFound(w, r)
}

func sameOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return false
	}
	u, err := url.Parse(origin)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host == r.Host && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == ""
}

func liveRSIPoll(values []liveRSIValue) bool {
	for _, value := range values {
		if value.RequestState == "queued" || value.RequestState == "collecting" || value.RequestState == "filled" || value.RequestState == "unavailable" {
			return true
		}
	}
	return false
}

func liveRSIURL(market, symbol string) string {
	return "/live-rsi?" + url.Values{"market": {market}, "symbol": {symbol}}.Encode()
}

func liveRSIRequestURL(market, runID, boardName, symbol string) string {
	return "/live-rsi/request?" + url.Values{"market": {market}, "run": {runID}, "board": {boardName}, "symbol": {symbol}}.Encode()
}

func formatRSILastReceived(received time.Time, barAt *time.Time) string {
	if !received.IsZero() {
		return date(received)
	}
	return "-"
}

func validBoardName(board string) bool { return boardLabels[board] != "" }

func (s server) upstreamError(w http.ResponseWriter, r *http.Request, err error, message string) {
	status := http.StatusBadGateway
	var call *autotrader.CallError
	if errors.As(err, &call) {
		switch {
		case call.Status == http.StatusNotFound:
			status, message = http.StatusNotFound, "저장된 데이터를 찾을 수 없습니다."
		case call.Code == autotrader.ErrorCodeTimeout:
			status, message = http.StatusGatewayTimeout, "점수 데이터 응답 시간이 초과되었습니다."
		}
	}
	if r.Header.Get("HX-Request") == "true" {
		s.render(w, r, "rows-error", message, status)
		return
	}
	s.render(w, r, "error", message, status)
}

// render executes the named template into a buffer, then writes it. The
// template run is the request's render stage, which ends before any byte is
// written so Server-Timing can list it.
func (s server) render(w http.ResponseWriter, r *http.Request, name string, data any, status int) {
	var body bytes.Buffer
	_, stage := observe.Start(r.Context(), observe.StageRender)
	err := s.views.ExecuteTemplate(&body, name, data)
	stage.End()
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write(body.Bytes())
}
