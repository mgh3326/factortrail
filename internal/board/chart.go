package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// WithChart enables charts from fillwire or stored PostgreSQL bars.
func WithChart(src chartseries.Source) Option {
	return func(s *server) { s.chart = src }
}

const chartMaxPage = 4

const chartMaxSlot = 1500

var chartTimeframes = topdown.Timeframes

type chartSwitch struct {
	Label, URL string
	Active     bool
}

type chartView struct {
	Market, Symbol, TF, Title string
	Product                   string
	Switch                    []chartSwitch
	// Session is the US intraday chart session segment, the query value and
	// its chips. SessionNote names the day-market source when one is shown.
	Session       string
	SessionParam  string
	SessionSwitch []chartSwitch
	SessionNote   string
	Err           string
	// Backward navigation only needs the displayed bars, without indicator history.
	practiceSearch bool
	// freshChart bypasses the shared chart cache for a practice submission that
	// must recompute its plan from current bars.
	freshChart bool
	// Data is what the browser draws; nil when no bar could be read.
	Data         *chartData
	DataURL      string
	HoldingsURL  string
	Scores       []chartScoreRow
	ScoresFailed bool
	Notes        []string
	ReadAt       string
	ChannelNote  string
	StatusHead   string
	// Source names where the bars were read from, shown under the chart.
	Source     string
	StatusRows []chartStatusRow
	// StatusMore holds the levels beyond the nearest few, shown collapsed.
	StatusMore []chartStatusRow
	// OBRows lists the last five order block boxes under the status panel.
	OBRows      []chartOBRow
	FVGRows     []chartFVGRow
	FVGWideRows []chartFVGRow
	// PatternRows lists every pattern-v1 candidate, newest first.
	PatternRows []chartPatternRow
	// FakeoutOn says the chart takes false-breakout signals, found or not.
	FakeoutOn bool
	// FakeoutRows are the false-breakout signals, newest first.
	FakeoutRows []fakeoutRow
	// FakeoutErr says why the signals could not be computed.
	FakeoutErr   string
	Practice     *practiceView
	Structure    *structureView
	PracticeURL  string
	SpotOnlyNote string
	SpotChartURL string
	TopDown      *topDownView
	TopDownURL   string
	// LineSym is the saved-line symbol of this chart (UPBIT:BTCKRW); empty when
	// lines are off for it. CanDraw shows the drawing form, Lines the active
	// live saved lines with their retire buttons, ReplayLines the replay lines
	// in their own section, LineMsg and LineErr the answer to the last save or
	// retire.
	LineSym          string
	CanDraw          bool
	Lines            []chartLineItem
	ReplayLines      []chartLineItem
	LineMsg, LineErr string
	// Virtual positions (hk 8872): PosOn shows the panel and its forms for
	// PosSym; PosHide is why they are hidden when positions are configured but
	// not offered for this chart; PosPlans are the plans an open form can use.
	PosOn           bool
	PosSym, PosHide string
	Positions       []chartPosition
	PosPlans        []planOption
	// PosPending counts the positions still replaying when the panel was drawn;
	// PosRetry reads the panel again once they are done.
	PosPending int
	PosRetry   string
	// plans are the calculator's plans when they were read beside the bars.
	// patience is how long this read waits for the chart API; zero waits.
	patience       time.Duration
	plans          []planOption
	plansRead      bool
	RiskReward     *rrChartView
	PosMsg, PosErr string
}

func (v chartView) FilterFVG() bool { return v.Market == "binance" && v.Practice == nil }

func (v chartView) HasPlot() bool { return v.Data != nil }

// LadderRows numbers the ladder inputs of the open form.
func (chartView) LadderRows() []int { return []int{1, 2, 3, 4, 5} }

// pivotChartURL is the lazy chart fragment of a symbol page; empty when the
// chart is off or the symbol cannot be read.
func (s server) pivotChartURL(market, board, symbol string) string {
	if !s.chartAvailable(market) || !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) {
		return ""
	}
	return chartProductLink(market, chartProductForBoard(market, board), symbol, "1h")
}

func chartProductForBoard(market, board string) string {
	if market == "binance" && (board == "futures_close" || board == "futures_short") {
		return "futures"
	}
	return ""
}

func chartProductLink(market, product, symbol, tf string, sessions ...string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}}
	if normalizeChartProduct(market, product) != "" {
		q.Set("product", "futures")
	}
	if len(sessions) > 0 {
		if session := chartSessionQueryValue(market, tf, sessions[0]); session != "" {
			q.Set("session", session)
		}
	}
	return "/symbol/chart?" + q.Encode()
}

// chartSessionSegment normalizes the chart's session parameter to the stored
// segment of a US intraday chart. Missing, unknown and regular all mean
// US_REGULAR; other markets and US daily have no session.
func chartSessionSegment(market, tf, raw string) string {
	if market != "us" || tf == "1d" {
		return ""
	}
	switch raw {
	case "pre", "US_PRE":
		return "US_PRE"
	case "post", "US_POST":
		return "US_POST"
	case "day", "US_DAY":
		return "US_DAY"
	default:
		return "US_REGULAR"
	}
}

// chartSessionQueryValue is the URL value of a session segment. Regular is
// the default and leaves the parameter out. It keeps a chosen session even on
// a link whose target timeframe is US 1d; that chart ignores the value.
func chartSessionQueryValue(market, tf, session string) string {
	if market != "us" {
		return ""
	}
	switch session {
	case "US_PRE", "pre":
		return "pre"
	case "US_POST", "post":
		return "post"
	case "US_DAY", "day":
		return "day"
	default:
		return ""
	}
}

func chartSessionChips(market, product, symbol, tf, session string) []chartSwitch {
	if market != "us" || tf == "1d" {
		return nil
	}
	var chips []chartSwitch
	for _, opt := range []struct {
		segment, label, param string
	}{
		{"US_REGULAR", "정규장", ""},
		{"US_PRE", "프리장", "pre"},
		{"US_POST", "애프터장", "post"},
		{"US_DAY", "주간장", "day"},
	} {
		chips = append(chips, chartSwitch{
			Label:  opt.label,
			URL:    chartProductLink(market, product, symbol, tf, opt.param),
			Active: session == opt.segment,
		})
	}
	return chips
}

func addChartProduct(raw, market, product string) string {
	product = normalizeChartProduct(market, product)
	if product == "" || raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	query := u.Query()
	query.Set("product", product)
	u.RawQuery = query.Encode()
	return u.String()
}

func chartLink(market, symbol, tf string, sessions ...string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}}
	if len(sessions) > 0 {
		if session := chartSessionQueryValue(market, tf, sessions[0]); session != "" {
			q.Set("session", session)
		}
	}
	return "/symbol/chart?" + q.Encode()
}

func chartDataLink(market, symbol, tf string, products ...string) string {
	product := ""
	if len(products) > 0 {
		product = products[0]
	}
	return chartDataLinkSession(market, symbol, tf, "", product)
}

func chartDataLinkSession(market, symbol, tf, session, product string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}}
	if product = normalizeChartProduct(market, product); product != "" {
		q.Set("product", product)
	}
	if session = chartSessionQueryValue(market, tf, session); session != "" {
		q.Set("session", session)
	}
	return "/symbol/chart/data?" + q.Encode()
}

// chartAvailable reports whether the chart of a board market can read bars:
// Binance reads its own public klines, other markets read fillwire or the database.
func (s server) chartAvailable(market string) bool {
	if market == "binance" {
		return s.binance != nil || s.binanceUSDm != nil
	}
	return s.chart != nil
}

// retroMarket is the retro/v1 market of a board market.
func retroMarket(market string) string {
	switch market {
	case "upbit", "binance":
		return "crypto"
	}
	return market
}

// chartRequest validates the query of the chart endpoints.
func (s server) chartRequest(r *http.Request) (market, symbol, tf string, ok bool) {
	query := r.URL.Query()
	market, symbol, tf = query.Get("market"), query.Get("symbol"), query.Get("tf")
	if tf == "" {
		tf = "1h"
	}
	ok = s.chartAvailable(market) && autotrader.ValidMarket(market) && autotrader.ValidSymbol(symbol) && chartMarketStep(market, tf) != 0
	return
}

func (s server) symbolChart(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("td") || r.URL.Query().Get("practice") == "1" {
		s.chartPractice(w, r)
		return
	}
	market, symbol, tf, ok := s.chartRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// The drawing form posts plain when htmx is absent; under the board's
	// no-referrer policy that post would carry "Origin: null".
	w.Header().Set("Referrer-Policy", "same-origin")
	// The first paint of the panel waits only so long for what is drawn beside
	// the bars; a plain page has no script to fill it in later.
	var wait chartWait
	if r.Header.Get("HX-Request") == "true" {
		if r.URL.Query().Get("positions") == "wait" {
			s.chartPositionList(w, r, market, symbol, tf)
			return
		}
		wait = chartPaintWait
	}
	view := s.readChartProduct(r.Context(), market, symbol, tf, chartSessionSegment(market, tf, r.URL.Query().Get("session")), r.URL.Query().Get("product"), nowFunc(), false, wait)
	if view.PosPending > 0 {
		query := r.URL.Query()
		query.Set("positions", "wait")
		view.PosRetry = "/symbol/chart?" + query.Encode()
	}
	s.renderChart(w, r, view, http.StatusOK)
}

// chartPositionList answers the panel's re-read after a slow replay. It swaps
// the list alone, so the forms the operator may be typing in stay.
func (s server) chartPositionList(w http.ResponseWriter, r *http.Request, market, symbol, tf string) {
	view := chartView{Market: market, Symbol: symbol, TF: tf}
	owner := ""
	if identity, ok := auth.IdentityFrom(r.Context()); ok {
		owner = auth.PrincipalKey(identity.Email)
	}
	s.loadPositions(r.Context(), &view, market, symbol, owner, nowFunc(), chartWait{})
	s.render(w, r, "chart-pos-list", view, http.StatusOK)
}

// renderChart answers with the chart panel for an htmx request and the whole
// page otherwise.
func (s server) renderChart(w http.ResponseWriter, r *http.Request, view chartView, status int) {
	if view.Product != "futures" {
		s.prepareRiskReward(r, &view)
	}
	if r.Header.Get("HX-Request") == "true" {
		s.render(w, r, "chart-panel", view, status)
		return
	}
	s.render(w, r, "symbol-chart", view, status)
}

// symbolChartData is the JSON the browser draws and polls: everything is
// computed here, the browser only draws. StatusHTML is the server-rendered
// status panel, swapped in as is.
func (s server) symbolChartData(w http.ResponseWriter, r *http.Request) {
	market, symbol, tf, ok := s.chartRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	now := nowFunc()
	session := chartSessionSegment(market, tf, r.URL.Query().Get("session"))
	if r.URL.Query().Get("panels") == "context" {
		view := s.readChartProduct(r.Context(), market, symbol, tf, session, r.URL.Query().Get("product"), now, true, chartWait{})
		var response chartContextResponse
		if view.Data != nil {
			if r.URL.Query().Get("all") == "1" {
				s.loadAllChartContext(r.Context(), view.Data, now)
			}
			response = s.loadChartContext(r.Context(), view.Data, now)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(response)
		return
	}
	view := s.chartForProductSession(r.Context(), market, symbol, tf, session, r.URL.Query().Get("product"), now)
	out := chartPoll{Err: view.Err, Notes: view.Notes, ReadAt: view.ReadAt}
	if view.Data != nil {
		out.Data = view.Data
		var html bytes.Buffer
		if err := s.views.ExecuteTemplate(&html, "chart-status", view); err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		out.StatusHTML = html.String()
		var scores bytes.Buffer
		if err := s.views.ExecuteTemplate(&scores, "chart-prediction-scores", view); err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		out.ScoresHTML = scores.String()
		// Only the live part of each position is refreshed: its forms stay as
		// they are, so a poll never wipes what the operator is typing.
		for _, pos := range view.Positions {
			var live bytes.Buffer
			if err := s.views.ExecuteTemplate(&live, "chart-pos-live", pos); err != nil {
				http.Error(w, "Internal Server Error", http.StatusInternalServerError)
				return
			}
			if out.Positions == nil {
				out.Positions = map[string]string{}
			}
			out.Positions[strconv.FormatInt(pos.ID, 10)] = live.String()
		}
	}
	body, err := json.Marshal(out)
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_, _ = w.Write(body)
}

type chartPoll struct {
	Err        string     `json:"err,omitempty"`
	Notes      []string   `json:"notes,omitempty"`
	ReadAt     string     `json:"read_at"`
	Data       *chartData `json:"data,omitempty"`
	StatusHTML string     `json:"status_html,omitempty"`
	ScoresHTML string     `json:"scores_html"`
	// Positions is the live HTML of each position panel, by position id.
	Positions map[string]string `json:"positions,omitempty"`
}

func chartMarketStep(market, tf string) time.Duration { return topdown.Step(market, tf) }

func chartStep(tf string) time.Duration {
	for _, t := range chartTimeframes {
		if t.TF == tf {
			return t.Step
		}
	}
	return 0
}

type chartBar = topdown.Bar

// ChartMargin is how far outside its window the chart of a board market reads
// bars of tf, to read a bucket that straddles an end of the window in full and
// to confirm the pivots at its edges: at least one whole bar. The Binance chart
// has no margin.
func ChartMargin(market, tf string) time.Duration {
	switch {
	case market == "binance":
		return 0
	case tf == "1d":
		return 14 * 24 * time.Hour
	}
	return max(2*time.Hour, chartStep(tf))
}

type chartUnknown struct{ Field, Reason string }

func (s server) chartFor(ctx context.Context, market, symbol, tf string, now time.Time) chartView {
	return s.chartForMode(ctx, market, symbol, tf, now, false)
}

func (s server) chartForProduct(ctx context.Context, market, symbol, tf, product string, now time.Time) chartView {
	return s.chartForProductSession(ctx, market, symbol, tf, "", product, now)
}

func (s server) chartForProductSession(ctx context.Context, market, symbol, tf, session, product string, now time.Time) chartView {
	return s.readChartProduct(ctx, market, symbol, tf, session, product, now, false, chartWait{})
}

func (s server) chartForMode(ctx context.Context, market, symbol, tf string, now time.Time, panelsOnly bool) chartView {
	return s.readChart(ctx, market, symbol, tf, now, panelsOnly, chartWait{})
}

// readChart reads one chart. What is drawn beside the bars is read at the same
// time as they are.
func (s server) readChart(ctx context.Context, market, symbol, tf string, now time.Time, panelsOnly bool, wait chartWait) chartView {
	return s.readChartProduct(ctx, market, symbol, tf, "", "", now, panelsOnly, wait)
}

func (s server) readChartProduct(ctx context.Context, market, symbol, tf, session, product string, now time.Time, panelsOnly bool, wait chartWait) chartView {
	product = normalizeChartProduct(market, product)
	session = chartSessionSegment(market, tf, session)
	view := chartView{Market: market, Symbol: symbol, TF: tf, Product: product, Title: symbol + " 차트",
		Session: session, SessionParam: chartSessionQueryValue(market, tf, session),
		DataURL: chartDataLinkSession(market, symbol, tf, session, product)}
	view.SessionSwitch = chartSessionChips(market, product, symbol, tf, session)
	if !panelsOnly && chartHoldingsMarket(market, product) != "" && s.holdings != nil && holdingsOperator(ctx) {
		view.HoldingsURL = chartHoldingsURL(market, product, symbol, session)
	}
	if product == "futures" {
		view.SpotOnlyNote = "연습·가상 포지션·예측은 현물 차트에서만 지원합니다."
		view.SpotChartURL = chartProductLink(market, "", symbol, tf, session)
	} else {
		view.TopDownURL = s.topDownEntry(market, symbol, tf)
		view.PracticeURL = practiceURL(market, symbol, tf, "", 0)
	}
	if cryptoMarket(market) {
		view.Title = symbol + " · " + venueLabel(market) + " 차트"
	}
	for _, t := range chartTimeframes {
		if chartMarketStep(market, t.TF) == 0 {
			continue
		}
		view.Switch = append(view.Switch, chartSwitch{Label: t.Label, URL: chartProductLink(market, product, symbol, t.TF, session), Active: t.TF == tf})
	}
	from, until := chartMarketWindow(now, market, tf)
	var extras *chartExtras
	if !panelsOnly && product != "futures" {
		extras = s.startChartExtras(ctx, market, symbol, tf, now, wait)
		defer extras.close()
	}
	view.patience = wait.bars
	var in chartInput
	var unknowns []chartUnknown
	var ok bool
	if market == "binance" {
		var reader BinanceKlineSource = s.binance
		if product == "futures" {
			reader = s.binanceUSDm
		}
		in, ok = s.binanceProductBars(ctx, &view, reader, product, symbol, tf, topdown.MarketDays(market, tf), now, !panelsOnly)
	} else {
		in, unknowns, ok = s.marketBars(ctx, &view, market, symbol, tf, from, until, now, panelsOnly)
	}
	if !ok {
		return view
	}
	in.step, in.tf, in.now = chartMarketStep(market, tf), tf, now
	view.Notes = append(view.Notes, chartUnknownNotes(unknowns)...)
	if panelsOnly {
		buildChartData(&view, in)
		return view
	}
	if extras == nil {
		_, compute := observe.Start(ctx, observe.StageChartCompute)
		defer compute.End()
		buildChartData(&view, in)
		addLiquidity(view.Data, in.bars, scanLiquidity(market, tf, in.bars, in.swings, in.now))
		s.addFakeouts(ctx, &view, in)
		view.ReadAt = now.In(kst).Format("01-02 15:04") + " KST 조회"
		return view
	}
	extras.group.Wait()
	view.Notes = append(view.Notes, extras.predictions.Notes...)
	view.ScoresFailed = view.ScoresFailed || extras.predictions.ScoresFailed
	scoreCtx, cancel := within(ctx, wait.predictions)
	defer cancel()
	in.scored = s.scorePredictions(scoreCtx, &view, market, symbol, extras.rows, in.bars, from, now)
	in.lines = extras.lines
	posResults := extras.addTo(&view)
	_, compute := observe.Start(ctx, observe.StageChartCompute)
	defer compute.End()
	buildChartData(&view, in)
	addLiquidity(view.Data, in.bars, scanLiquidity(market, tf, in.bars, in.swings, in.now))
	s.addFakeouts(ctx, &view, in)
	addPositionOverlay(view.Data, posResults)
	view.ReadAt = now.In(kst).Format("01-02 15:04") + " KST 조회"
	return view
}

func chartDays(tf string) int { return topdown.Days(tf) }

func chartMarketWindow(now time.Time, market, tf string) (time.Time, time.Time) {
	return chartDateWindow(now, topdown.MarketDays(market, tf))
}

// Edge pivots need neighbours outside the displayed window on both sides.
func chartDetectionWindow(q chartseries.Request) (time.Time, time.Time) {
	margin := ChartMargin(q.Market, q.TF)
	return q.From.Add(-margin), q.Until.Add(margin)
}

func chartDateWindow(now time.Time, days int) (time.Time, time.Time) {
	today := now.In(kst)
	to := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, kst)
	return to.AddDate(0, 0, -(days - 1)), to.AddDate(0, 0, 1)
}

// chartReadTTL shares a series across the HTML, JSON and context views.
const chartReadTTL = 30 * time.Second

// Indicator warmup reads are bounded in time and split so the stored reader's
// per-query row limit cannot drop the newest warmup bars.
const (
	indicatorWarmupChunk = 30 * 24 * time.Hour
	indicatorWarmupWait  = 3 * time.Second
)

type chartKey struct {
	market, symbol, tf, session string
	from, until                 time.Time
}

type chartWarmupKey struct {
	market, symbol, tf, session string
	from                        time.Time
	span                        time.Duration
	venue, segment              string
	displayFirst                int64
}

type indicatorWarmup struct {
	bars     []chartseries.Bar
	complete bool
}

type storedChartReader interface {
	ReadStoredChart(context.Context, chartseries.Request) (chartseries.Result, error)
}

func historyChartReaders(src chartseries.Source) (stored, fallback func(context.Context, chartseries.Request) (chartseries.Result, error)) {
	switch r := src.(type) {
	case chartseries.Readers:
		if r.Stored != nil {
			return r.ReadStoredChart, r.ReadChart
		}
	case *chartseries.Readers:
		if r != nil && r.Stored != nil {
			return r.ReadStoredChart, r.ReadChart
		}
	case storedChartReader:
		return r.ReadStoredChart, src.ReadChart
	}
	return nil, src.ReadChart
}

func readWarmupRange(ctx context.Context, read func(context.Context, chartseries.Request) (chartseries.Result, error), q chartseries.Request, from time.Time, span time.Duration, venue, segment string) ([]chartseries.Bar, bool, error) {
	step := chartStep(q.TF)
	chunk := min(span, indicatorWarmupChunk)
	if q.TF == "1d" {
		chunk = span
	}
	floor := from.Add(-span)
	var out []chartseries.Bar
	complete := true
	for end := from; end.After(floor); {
		start := end.Add(-chunk)
		if start.Before(floor) {
			start = floor
		}
		piece := q
		// Boundary padding completes buckets that straddle a chunk edge.
		piece.From, piece.Until, piece.Patience = start.Add(-step), end.Add(step), 0
		result, err := read(ctx, piece)
		if err != nil {
			if len(out) == 0 {
				return nil, false, err
			}
			complete = false
			break
		}
		for _, b := range result.Bars {
			if b.At.Before(start) || !b.At.Before(end) || b.Venue != venue || b.Segment != segment {
				continue
			}
			out = append(out, b)
		}
		end = start
	}
	slices.SortStableFunc(out, func(a, b chartseries.Bar) int { return a.At.Compare(b.At) })
	return out, complete, nil
}

func warmupBarUsable(b chartseries.Bar) bool {
	return b.HasPrices() && !(b.Expected > 0 && !b.Complete)
}

func warmupLeadingRun(q chartseries.Request, bars []chartseries.Bar, displayFirst *chartseries.Bar) int {
	run := 0
	next := displayFirst
	for i := len(bars) - 1; i >= 0; i-- {
		b := bars[i]
		if !warmupBarUsable(b) {
			break
		}
		if next != nil {
			prevBar := chartBarFromSeries(q, nil, b)
			curBar := chartBarFromSeries(q, &b, *next)
			if !topdown.Consecutive(q.Market, q.TF, prevBar, curBar) {
				break
			}
		}
		run++
		next = &bars[i]
	}
	return run
}

func mergeWarmupBars(preferred, fallback []chartseries.Bar) []chartseries.Bar {
	if len(fallback) == 0 {
		return preferred
	}
	if len(preferred) == 0 {
		return fallback
	}
	merged := append(append([]chartseries.Bar(nil), preferred...), fallback...)
	slices.SortStableFunc(merged, func(a, b chartseries.Bar) int { return a.At.Compare(b.At) })
	out := merged[:0]
	for _, b := range merged {
		if len(out) > 0 && out[len(out)-1].At.Equal(b.At) {
			last := &out[len(out)-1]
			if warmupBarUsable(b) && !warmupBarUsable(*last) {
				*last = b // a complete Fillwire copy repairs a partial stored bucket
			}
			continue // otherwise the stored-first copy wins at an overlap
		}
		out = append(out, b)
	}
	return out
}

// readIndicatorWarmup reads bars older than the displayed window, newest
// chunks first. Stored history is tried first; when the selected venue and
// segment do not have a contiguous usable run leading into the display, a
// bounded Fillwire read fills or repairs it.
func (s server) readIndicatorWarmup(ctx context.Context, q chartseries.Request, from time.Time, span time.Duration, venue, segment string, firstArgs ...*chartseries.Bar) ([]chartseries.Bar, bool, error) {
	return s.readIndicatorWarmupFrom(ctx, q, from, span, venue, segment, false, firstArgs...)
}

// readIndicatorWarmupFrom reads indicator history. storedOnly keeps a TOSS
// integrated day-market chart off the chart API even when stored history is
// short.
func (s server) readIndicatorWarmupFrom(ctx context.Context, q chartseries.Request, from time.Time, span time.Duration, venue, segment string, storedOnly bool, firstArgs ...*chartseries.Bar) ([]chartseries.Bar, bool, error) {
	if span <= 0 {
		return nil, true, nil
	}
	var displayFirst *chartseries.Bar
	if len(firstArgs) > 0 {
		displayFirst = firstArgs[0]
	}
	ctx, cancel := within(ctx, indicatorWarmupWait)
	defer cancel()
	stored, fallback := historyChartReaders(s.chart)
	if stored == nil {
		return readWarmupRange(ctx, fallback, q, from, span, venue, segment)
	}
	if storedOnly {
		return readWarmupRange(ctx, stored, q, from, span, venue, segment)
	}
	need := indicatorMaxMAPeriod - 1
	bars, complete, err := readWarmupRange(ctx, stored, q, from, span, venue, segment)
	if err == nil && complete && warmupLeadingRun(q, bars, displayFirst) >= need {
		return bars, true, nil
	}
	fbBars, fbComplete, fbErr := readWarmupRange(ctx, fallback, q, from, span, venue, segment)
	if fbErr == nil && len(fbBars) > 0 {
		merged := mergeWarmupBars(bars, fbBars)
		if warmupLeadingRun(q, merged, displayFirst) >= need {
			return merged, fbComplete, nil
		}
		return merged, false, nil
	}
	if err == nil && len(bars) > 0 {
		return bars, false, nil
	}
	if fbErr == nil && len(fbBars) > 0 {
		return fbBars, fbComplete, nil
	}
	if err != nil {
		return bars, false, err
	}
	if fbErr != nil {
		return nil, false, fbErr
	}
	return bars, false, nil
}

func (s server) indicatorWarmupBars(ctx context.Context, q chartseries.Request, from time.Time, span time.Duration, venue, segment string, firstArgs ...*chartseries.Bar) []chartseries.Bar {
	return s.indicatorWarmupBarsFrom(ctx, q, from, span, venue, segment, false, firstArgs...)
}

func (s server) indicatorWarmupBarsFrom(ctx context.Context, q chartseries.Request, from time.Time, span time.Duration, venue, segment string, storedOnly bool, firstArgs ...*chartseries.Bar) []chartseries.Bar {
	if span <= 0 {
		return nil
	}
	var displayFirst *chartseries.Bar
	if len(firstArgs) > 0 {
		displayFirst = firstArgs[0]
	}
	load := func(ctx context.Context) (indicatorWarmup, error) {
		bars, complete, err := s.readIndicatorWarmupFrom(ctx, q, from, span, venue, segment, storedOnly, displayFirst)
		if err != nil && len(bars) == 0 {
			return indicatorWarmup{}, err
		}
		return indicatorWarmup{bars: bars, complete: complete}, nil
	}
	if s.reads == nil {
		value, err := load(ctx)
		if err != nil {
			return nil
		}
		return value.bars
	}
	key := chartWarmupKey{q.Market, q.Symbol, q.TF, q.Session, from, span, venue, segment, displayFirstUnix(displayFirst)}
	value, err := s.reads.warmups.Get(ctx, key, load)
	if err != nil {
		return nil
	}
	if !value.complete {
		s.reads.warmups.DeleteFunc(func(k chartWarmupKey, v indicatorWarmup) bool {
			return k == key && !v.complete
		})
	}
	return value.bars
}

func displayFirstUnix(b *chartseries.Bar) int64 {
	if b == nil {
		return 0
	}
	return b.At.Unix()
}

func chartBarFromSeries(q chartseries.Request, previous *chartseries.Bar, b chartseries.Bar) chartBar {
	bar := chartBar{At: b.At, End: b.End, Received: b.Received,
		Known: b.HasPrices(), Partial: b.Expected > 0 && !b.Complete,
		OpenS: b.Open, HighS: b.High, LowS: b.Low, CloseS: b.Close, VolumeS: b.Volume,
		NoTradeGap: b.NoTradeGap, EndsSeries: b.EndsSeries,
		Follows: previous != nil && chartseries.Consecutive(q, *previous, b)}
	if !bar.Known {
		bar.UnknownReason = "missing_data"
	}
	bar.Open, _ = parsePrice(&b.Open)
	bar.High, _ = parsePrice(&b.High)
	bar.Low, _ = parsePrice(&b.Low)
	bar.Close, _ = parsePrice(&b.Close)
	if b.Volume != "" {
		bar.Volume = paneNumber(&b.Volume)
	}
	return bar
}

func (s server) marketBars(ctx context.Context, view *chartView, market, symbol, tf string, from, until, now time.Time, panelsOnly bool) (chartInput, []chartUnknown, bool) {
	mk := retroMarket(market)
	currency := "KRW"
	symbol = strings.ToUpper(strings.TrimSpace(symbol))
	switch mk {
	case "crypto":
		if !strings.Contains(symbol, "-") {
			symbol = "KRW-" + symbol
		}
		currency, _, _ = strings.Cut(symbol, "-")
	case "us":
		symbol = strings.NewReplacer("-", ".", "/", ".").Replace(symbol)
		currency = "USD"
	}
	q := chartseries.Request{Market: mk, Symbol: symbol, TF: tf, Session: view.Session, From: from, Until: until, AsOf: now, CompleteOnly: tf == "15m", Patience: view.patience}
	if q.Patience > 0 {
		// Stored bars are drawn early only if the chart would plot one of them.
		shown := q
		plottable := func(r chartseries.Result) bool {
			return slices.ContainsFunc(chartPlotBars(shown, r.Bars, false), func(b chartseries.Bar) bool {
				return !b.At.Before(from) && b.At.Before(until) && b.HasPrices()
			})
		}
		q.Usable = &plottable
	}
	continuous := mk == "crypto"
	warmupSpan := indicatorWarmupSpan(market, tf)
	detectFrom, detectUntil := chartDetectionWindow(q)
	span := time.Duration(0)
	if continuous && !view.practiceSearch {
		span = indicatorWarmupSpan(market, tf)
	}
	read := q
	read.From, read.Until = detectFrom.Add(-span), detectUntil
	storedReader, _ := historyChartReaders(s.chart)
	load := func(ctx context.Context) (chartRead, error) {
		ctx, stage := observe.Start(ctx, observe.StageChartBars)
		defer stage.End()
		useStoredOnly := false
		if q.Session == "US_DAY" && storedReader != nil {
			if probe, probeErr := storedReader(ctx, q); probeErr == nil && hasTossDayBar(q, probe.Bars) {
				useStoredOnly = true
			}
		}
		var result chartseries.Result
		var err error
		if useStoredOnly {
			result, err = storedReader(ctx, read)
		} else {
			result, err = s.readChartSpan(ctx, read)
		}
		if span > 0 {
			hasDisplay := func(r chartseries.Result) bool {
				return slices.ContainsFunc(chartPlotBars(q, r.Bars, false), func(b chartseries.Bar) bool {
					return !b.At.Before(from) && b.At.Before(until) && b.HasPrices()
				})
			}
			if err != nil || !hasDisplay(result) {
				// Indicator history is optional: keep the displayed-window read
				// when the combined range failed or lost the displayed candles.
				displayRead := q
				displayRead.From, displayRead.Until = detectFrom, detectUntil
				displayResult, displayErr := s.readChartSpan(ctx, displayRead)
				if displayErr == nil {
					result, err = displayResult, nil
				} else if err != nil {
					result, err = displayResult, displayErr
				}
			}
		}
		out := chartRead{result: result}
		if result.Later != nil {
			out.late, out.result.Later = followLate(result.Later), nil
		}
		stage.Query(len(result.Bars))
		return out, err
	}
	var held chartRead
	var err error
	if s.reads == nil || view.practiceSearch || view.freshChart {
		held, err = load(ctx)
	} else {
		key := chartKey{mk, symbol, tf, q.Session, from, until}
		if q.Patience > 0 {
			// A patient read that joins one already running answers with the
			// stored bars it can plot if the shared read outlasts its patience;
			// the shared read keeps running and owns what the cache holds.
			early := func(readCtx context.Context) (chartRead, error, bool) {
				if storedReader == nil {
					return chartRead{}, nil, false
				}
				stored, storedErr := storedReader(readCtx, read)
				if storedErr != nil || len(stored.Bars) == 0 {
					return chartRead{}, nil, false
				}
				if q.Usable != nil && !(*q.Usable)(stored) {
					return chartRead{}, nil, false
				}
				stored.Later = nil
				return chartRead{result: stored}, nil, true
			}
			held, err = s.reads.charts.GetWithin(ctx, key, q.Patience, load, early)
		} else {
			held, err = s.reads.charts.Get(ctx, key, load)
		}
	}
	result := held.series(ctx, q.Patience > 0)
	if err != nil {
		view.Err = "차트 봉을 불러오지 못했습니다 · " + chartErrorText(err)
		return chartInput{}, nil, false
	}
	view.Source = result.Source
	if result.Source == chartseries.Database && len(result.Bars) != 0 {
		step := tf
		if step != "1d" {
			step = "1m" // every intraday bar is built from stored minutes
		}
		s.markCollectionRead("board", "public."+mk+"_candles_"+step)
	}
	plotQuery := q
	var preferredVenue string
	if view.Practice != nil {
		if !view.practiceSearch {
			plotQuery.AsOf = practiceEarlier(q.AsOf, q.Until)
		}
		preferredVenue = view.Practice.Venue
	}
	plotVenue, plotSegment := chartPlotSelection(plotQuery, result.Bars, view.Practice != nil, preferredVenue)
	allBars := chartBarsAtVenue(result.Bars, plotVenue, plotSegment)
	var bars []chartseries.Bar
	for _, b := range allBars {
		if b.At.Before(detectFrom) || !b.At.Before(detectUntil) {
			continue
		}
		bars = append(bars, b)
	}
	in := chartInput{continuous: mk == "crypto", currency: currency}
	if tf == "4h" && mk != "crypto" {
		in.pivotNote = sessionFourHourNote
	}
	var unknowns []chartUnknown
	for _, reason := range result.Reasons {
		unknowns = append(unknowns, chartUnknown{"data", reason})
	}
	if view.Practice != nil && mk == "us" && plotSegment != "US_DAY" {
		in.venue = plotVenue
	}
	var displayFirst *chartseries.Bar
	for i := range allBars {
		if !allBars[i].At.Before(from) && allBars[i].At.Before(until) {
			displayFirst = &allBars[i]
			break
		}
	}
	var uniq []chartseries.Bar
	if q.Session == "US_DAY" {
		if plotVenue == "TOSS_INTEGRATED" {
			view.SessionNote = "주간장 · 통합"
		} else {
			view.SessionNote = "주간장 · 블루오션 한 곳"
		}
	}
	if !panelsOnly && warmupSpan > 0 {
		var raw []chartseries.Bar
		if !continuous && displayFirst != nil {
			storedOnly := q.Session == "US_DAY" && plotVenue == "TOSS_INTEGRATED"
			for _, b := range s.indicatorWarmupBarsFrom(ctx, q, from, warmupSpan, plotVenue, plotSegment, storedOnly, displayFirst) {
				if b.Venue == plotVenue && b.Segment == plotSegment {
					raw = append(raw, b)
				}
			}
		}
		// Continuous markets already carry their warmup in the bounded read;
		// compact markets keep the margin bars from the display read here.
		for _, b := range allBars {
			if b.At.Before(from) {
				raw = append(raw, b)
			}
		}
		slices.SortStableFunc(raw, func(a, b chartseries.Bar) int { return a.At.Compare(b.At) })
		uniq = raw[:0]
		for _, b := range raw {
			if len(uniq) > 0 && uniq[len(uniq)-1].At.Equal(b.At) {
				// A usable display-margin copy wins over history.
				if warmupBarUsable(b) || !warmupBarUsable(uniq[len(uniq)-1]) {
					uniq[len(uniq)-1] = b
				}
				continue
			}
			uniq = append(uniq, b)
		}
		var prev *chartseries.Bar
		for i := range uniq {
			in.warmup = append(in.warmup, chartBarFromSeries(q, prev, uniq[i]))
			prev = &uniq[i]
		}
	}
	var prevSelected *chartseries.Bar
	if len(uniq) > 0 {
		prevSelected = &uniq[len(uniq)-1]
	} else {
		for i := range allBars {
			if allBars[i].At.Before(from) {
				prevSelected = &allBars[i]
			}
		}
	}
	for i := range allBars {
		b := allBars[i]
		if b.At.Before(from) || !b.At.Before(until) {
			continue
		}
		in.bars = append(in.bars, chartBarFromSeries(q, prevSelected, b))
		prevSelected = &allBars[i]
	}
	if panelsOnly {
		if view.Practice != nil {
			in.series = bars
		}
		return in, unknowns, true
	}
	_, stage := observe.Start(ctx, observe.StageChartPivots)
	defer stage.End()
	detection := chartseries.Detect(q, bars)
	in.pivots = chartPivotRows(detection.Pivots, currency)
	in.patterns = q.DetectPatterns(bars, detection.Pivots)
	in.series, in.swings = bars, detection.Pivots
	if detection.Incomplete {
		unknowns = append(unknowns, chartUnknown{"data", "incomplete_evidence"})
	}
	if detection.Missing {
		unknowns = append(unknowns, chartUnknown{"data", "missing_data"})
	}
	if detection.CalendarUnknown {
		unknowns = append(unknowns, chartUnknown{"calendar", "unavailable"})
	}
	return in, unknowns, true
}

// chartSpanPiece is how far a long 4h or 12h read advances per call. A call
// covers at most a day more, which stays under the stored reader's
// 60,000-minute limit.
const chartSpanPiece = 40 * 24 * time.Hour

// readChartSpan reads q. A 4h or 12h span longer than a chart window, such as
// an old practice plan's observation, is read in pieces and joined.
func (s server) readChartSpan(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	if step := chartStep(q.TF); step != 4*time.Hour && step != 12*time.Hour || q.Until.Sub(q.From) <= chartSpanPiece+24*time.Hour {
		return s.chart.ReadChart(ctx, q)
	}
	var out chartseries.Result
	for from := q.From; from.Before(q.Until); from = from.Add(chartSpanPiece) {
		piece, next := q, from.Add(chartSpanPiece)
		piece.From = from
		// A day past the next piece's start completes a bucket that straddles
		// it; only bars that open before that start are kept from this piece.
		// The end is on the 4h grid, so no 4h slot is cut short and read from
		// its minutes, and every 4h or 12h bar opening before next is complete.
		if end := next.Add(24 * time.Hour).UTC().Truncate(4 * time.Hour); end.Before(q.Until) {
			piece.Until = end
		}
		read, err := s.chart.ReadChart(ctx, piece)
		if err != nil {
			return chartseries.Result{}, err
		}
		for _, b := range read.Bars {
			if b.At.Before(next) || !next.Before(q.Until) {
				out.Bars = append(out.Bars, b)
			}
		}
		out.Source = read.Source
		for _, reason := range read.Reasons {
			if !slices.Contains(out.Reasons, reason) {
				out.Reasons = append(out.Reasons, reason)
			}
		}
	}
	return out, nil
}

// chartRead is one cached series. late is set when stored bars were answered
// before the chart API had finished.
type chartRead struct {
	result chartseries.Result
	late   *lateSeries
}

// lateSeries is what the chart API goes on to serve: once done is closed, result
// holds it if ok.
type lateSeries struct {
	done   chan struct{}
	result chartseries.Result
	ok     bool
}

func followLate(later <-chan chartseries.Result) *lateSeries {
	late := &lateSeries{done: make(chan struct{})}
	take := func(result chartseries.Result, ok bool) {
		late.result, late.ok = result, ok
		close(late.done)
	}
	select {
	case result, ok := <-later:
		take(result, ok)
	default:
		go func() {
			result, ok := <-later
			take(result, ok)
		}()
	}
	return late
}

// series is the chart API's answer once it has one. Until then a patient first
// paint takes the stored bars, and every other reader waits for the API.
func (r chartRead) series(ctx context.Context, patient bool) chartseries.Result {
	if r.late == nil {
		return r.result
	}
	if !patient {
		select {
		case <-r.late.done:
		default:
			_, waiting := observe.Start(ctx, observe.StageChartFillwire)
			defer waiting.End()
			select {
			case <-r.late.done:
			case <-ctx.Done():
			}
		}
	}
	select {
	case <-r.late.done:
		if r.late.ok {
			return r.late.result
		}
	default:
	}
	return r.result
}

func chartPivotRows(pivots []chartseries.Pivot, currency string) []autotrader.PivotRow {
	var rows []autotrader.PivotRow
	for _, pivot := range pivots {
		row := autotrader.PivotRow{Kind: autotrader.PivotRowKind(pivot.Kind), Price: &pivot.Price, BarTime: pivot.At,
			Currency: currency, Provisional: pivot.ConfirmedAt.IsZero()}
		if !row.Provisional {
			row.ConfirmedAt = &pivot.ConfirmedAt
		}
		rows = append(rows, row)
	}
	return rows
}

// chartPlotBars selects the same series for candles and pivots. Keep the
// margin bars here for pivot detection, then trim the candles for display.
func chartPlotSelection(q chartseries.Request, bars []chartseries.Bar, practice bool, preferredVenue string) (venue, segment string) {
	switch q.Market {
	case "crypto":
		venue = "upbit"
	case "binance":
		venue = "binance"
	case "kr":
		venue = "KRX"
		if q.TF != "1d" {
			segment = "KRX_REGULAR"
		}
	case "us":
		if q.TF != "1d" {
			segment = "US_REGULAR"
			if q.Session != "" {
				segment = q.Session
			}
		}
		if segment == "US_DAY" {
			return chartDayPlotSelection(q, bars)
		}
		// Stored evidence may have multiple venue codes. Choose one even
		// when the listing universe does not resolve the stock.
		if practice {
			// Pin the venue at the first closed slot in the replay window.
			// Later candles cannot change which series is being replayed.
			var first time.Time
			for _, b := range bars {
				if b.Segment != segment || b.At.Before(q.From) || !b.At.Before(q.Until) ||
					b.End.IsZero() || b.End.After(q.AsOf) {
					continue
				}
				if preferredVenue != "" && b.Venue == preferredVenue {
					return preferredVenue, segment
				}
				if first.IsZero() || b.At.Before(first) || b.At.Equal(first) && b.Venue < venue {
					first, venue = b.At, b.Venue
				}
			}
		} else {
			coverage := make(map[string]int)
			for _, b := range bars {
				if b.Segment == segment && !b.At.Before(q.From) && b.At.Before(q.Until) {
					coverage[b.Venue]++
				}
			}
			for candidate, count := range coverage {
				if count > coverage[venue] || count == coverage[venue] && candidate < venue {
					venue = candidate
				}
			}
		}
	}
	return venue, segment
}

// hasTossDayBar reports whether the displayed window holds a priced
// TOSS_INTEGRATED US_DAY bar: the integrated day source is used alone.
func hasTossDayBar(q chartseries.Request, bars []chartseries.Bar) bool {
	for _, b := range bars {
		if b.Segment == "US_DAY" && b.Venue == "TOSS_INTEGRATED" && b.HasPrices() &&
			!b.At.Before(q.From) && b.At.Before(q.Until) {
			return true
		}
	}
	return false
}

// chartDayPlotSelection chooses one day-market source, never a mix: stored
// TOSS_INTEGRATED when the displayed window has a priced bar of it, otherwise
// the chart API's day code (stored KIS_DAY when the API has none).
func chartDayPlotSelection(q chartseries.Request, bars []chartseries.Bar) (string, string) {
	if hasTossDayBar(q, bars) {
		return "TOSS_INTEGRATED", "US_DAY"
	}
	coverage := make(map[string]int)
	for _, b := range bars {
		if b.Segment == "US_DAY" && !b.At.Before(q.From) && b.At.Before(q.Until) && chartseries.IsKISDayVenue(b.Venue) {
			coverage[b.Venue]++
		}
	}
	best := ""
	consider := func(venue string) {
		count := coverage[venue]
		if count == 0 {
			return
		}
		if best == "" || count > coverage[best] || count == coverage[best] && venue < best {
			best = venue
		}
	}
	consider("BAQ")
	consider("BAA")
	consider("BAY")
	if best == "" {
		consider("KIS_DAY")
	}
	if best == "" {
		best = "KIS_DAY"
	}
	return best, "US_DAY"
}

func chartPlotBars(q chartseries.Request, bars []chartseries.Bar, practice bool) []chartseries.Bar {
	venue, segment := chartPlotSelection(q, bars, practice, "")
	return chartBarsAtVenue(bars, venue, segment)
}

func chartBarsAtVenue(bars []chartseries.Bar, venue, segment string) []chartseries.Bar {
	var plot []chartseries.Bar
	for _, b := range bars {
		if b.Venue == venue && b.Segment == segment {
			plot = append(plot, b)
		}
	}
	slices.SortStableFunc(plot, func(a, b chartseries.Bar) int { return a.At.Compare(b.At) })
	return slices.CompactFunc(plot, func(a, b chartseries.Bar) bool { return a.At.Equal(b.At) })
}

// rowUnknown is a per-row unknown of the retro/v1 envelope: data.N.<field>.
var rowUnknown = regexp.MustCompile(`^data\.\d+\.`)

// rowNotApplicable is the marker AT adds to every complete row
// (data.N.missing_reason, data.N.reason). It says nothing is missing, so it is
// not an unknown.
var rowNotApplicable = regexp.MustCompile(`^data\.\d+\.(missing_reason|reason)$`)

// chartUnknownNotes turns the unknowns of the stored reads into the chart's
// notes: not_applicable row markers are dropped, the other per-row unknowns are
// counted once per reason (in order of first appearance), and every other
// unknown keeps its own line.
func chartUnknownNotes(unknowns []chartUnknown) []string {
	var notes []string
	counts := map[string]int{}
	var reasons []string
	for _, u := range unknowns {
		if u.Reason == "not_applicable" && rowNotApplicable.MatchString(u.Field) {
			continue
		}
		if rowUnknown.MatchString(u.Field) {
			if counts[u.Reason] == 0 {
				reasons = append(reasons, u.Reason)
			}
			counts[u.Reason]++
			continue
		}
		notes = append(notes, "미수집/불명 · "+u.Field+" · "+chartReason(u.Reason))
	}
	for _, reason := range reasons {
		notes = append(notes, "미수집/불명 · 행 "+strconv.Itoa(counts[reason])+"개 · "+chartReason(reason))
	}
	return notes
}

func chartErrorText(err error) string {
	var call *autotrader.CallError
	if errors.As(err, &call) {
		return string(call.Code)
	}
	return "읽기 실패"
}

func chartReason(reason string) string {
	switch reason {
	case "revisions_unavailable":
		return "경매 정정 자료 확인 불가"
	case "stored_unavailable":
		return "저장 봉 자료 확인 불가"
	case "coverage_unavailable":
		return "업비트 분봉 수집 범위 확인 불가"
	case "daily_unavailable":
		return "업비트 일봉 자료 없음"
	case "missing_data":
		return "봉 누락"
	case "incomplete_evidence":
		return "미완성 봉이 있어 피벗 판단 불가"
	case "unavailable":
		return "조회 불가"
	case "not_read":
		return "읽지 않음"
	case "stale":
		return "오래됨"
	case "count_unavailable":
		return "개수 미확인"
	}
	return label(reason)
}

// readChartPages follows next_cursor for a few pages.
func readChartPages[T any](fetch func(cursor *string) (autotrader.Result, error)) ([]T, []chartUnknown, error) {
	var rows []T
	var unknowns []chartUnknown
	var cursor *string
	for page := 0; page < chartMaxPage; page++ {
		result, err := fetch(cursor)
		if err != nil {
			return nil, nil, err
		}
		body, err := json.Marshal(result)
		if err != nil {
			return nil, nil, err
		}
		var decoded struct {
			Data       []T            `json:"data"`
			NextCursor *string        `json:"next_cursor"`
			Unknowns   []chartUnknown `json:"unknowns"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			return nil, nil, err
		}
		rows = append(rows, decoded.Data...)
		for _, u := range decoded.Unknowns {
			if u.Field != "total" {
				unknowns = append(unknowns, u)
			}
		}
		if decoded.NextCursor == nil || *decoded.NextCursor == "" {
			return rows, unknowns, nil
		}
		cursor = decoded.NextCursor
	}
	return rows, append(unknowns, chartUnknown{Field: "data", Reason: "stale"}), nil
}

func parsePrice(p *string) (float64, bool) {
	if p == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(*p, 64)
	return n, err == nil
}

func chartTime(t time.Time, tf string) string {
	if tf == "1d" {
		return t.In(kst).Format("2006-01-02")
	}
	return t.In(kst).Format("01-02 15:04")
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + chartReason(reason) + ")"
}

func partialSuffix(partial bool) string {
	if partial {
		return " · 분봉 수집 범위 미확인"
	}
	return ""
}
