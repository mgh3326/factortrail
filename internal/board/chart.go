package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// ChartSource is the stored-bar and pivot read of the AT retro/v1 API.
type ChartSource interface {
	GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)
	PivotLevels(context.Context, *autotrader.PivotLevelsParams) (autotrader.Result, error)
}

// WithChart enables the symbol chart: stored 1h or 1d bars with the
// confirmed pivot lines (hk 8831).
func WithChart(src ChartSource) Option {
	return func(s *server) { s.chart = src }
}

const chartMaxPage = 4

const chartMaxSlot = 1500

var chartTimeframes = []struct {
	TF, Label string
	Days      int
	Step      time.Duration
}{
	{"1h", "1h", 14, time.Hour},
	{"1d", "1d", 180, 24 * time.Hour},
}

type chartSwitch struct {
	Label, URL string
	Active     bool
}

type chartView struct {
	Market, Symbol, TF, Title string
	Switch                    []chartSwitch
	Err                       string
	// Data is what the browser draws; nil when no bar could be read.
	Data        *chartData
	DataURL     string
	Scores      []chartScoreRow
	Notes       []string
	ReadAt      string
	ChannelNote string
	StatusHead  string
	// Source names where the bars were read from, shown under the chart.
	Source     string
	StatusRows []chartStatusRow
	// StatusMore holds the levels beyond the nearest few, shown collapsed.
	StatusMore []chartStatusRow
	// OBRows lists the last five order block boxes under the status panel.
	OBRows []chartOBRow
	// LineSym is the saved-line symbol of this chart (UPBIT:BTCKRW); empty when
	// lines are off for it. CanDraw shows the drawing form, Lines the active
	// saved lines with their retire buttons, LineMsg and LineErr the answer to
	// the last save or retire.
	LineSym          string
	CanDraw          bool
	Lines            []chartLineItem
	LineMsg, LineErr string
	// Virtual positions (hk 8872): PosOn shows the panel and its forms for
	// PosSym; PosHide is why they are hidden when positions are configured but
	// not offered for this chart; PosPlans are the plans an open form can use.
	PosOn           bool
	PosSym, PosHide string
	Positions       []chartPosition
	PosPlans        []planOption
	PosMsg, PosErr  string
}

func (v chartView) HasPlot() bool { return v.Data != nil }

// LadderRows numbers the ladder inputs of the open form.
func (chartView) LadderRows() []int { return []int{1, 2, 3, 4, 5} }

// pivotChartURL is the lazy chart fragment of a symbol page; empty when the
// chart is off or the symbol cannot be read.
func (s server) pivotChartURL(market, symbol string) string {
	if !s.chartAvailable(market) || !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) {
		return ""
	}
	return chartLink(market, symbol, "1h")
}

func chartLink(market, symbol, tf string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}}
	return "/symbol/chart?" + q.Encode()
}

func chartDataLink(market, symbol, tf string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}}
	return "/symbol/chart/data?" + q.Encode()
}

// chartAvailable reports whether the chart of a board market can read bars:
// Binance reads its own public klines, every other market the AT bars.
func (s server) chartAvailable(market string) bool {
	if market == "binance" {
		return s.binance != nil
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
	ok = s.chartAvailable(market) && autotrader.ValidMarket(market) && autotrader.ValidSymbol(symbol) && chartStep(tf) != 0
	return
}

func (s server) symbolChart(w http.ResponseWriter, r *http.Request) {
	market, symbol, tf, ok := s.chartRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	// The drawing form posts plain when htmx is absent; under the board's
	// no-referrer policy that post would carry "Origin: null".
	w.Header().Set("Referrer-Policy", "same-origin")
	view := s.chartFor(r.Context(), market, symbol, tf, nowFunc())
	s.renderChart(w, r, view, http.StatusOK)
}

// renderChart answers with the chart panel for an htmx request and the whole
// page otherwise.
func (s server) renderChart(w http.ResponseWriter, r *http.Request, view chartView, status int) {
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
	if r.URL.Query().Get("panels") == "context" {
		view := s.chartForMode(r.Context(), market, symbol, tf, now, true)
		var response chartContextResponse
		if view.Data != nil {
			response = s.loadChartContext(r.Context(), view.Data, now)
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(response)
		return
	}
	view := s.chartFor(r.Context(), market, symbol, tf, now)
	out := chartPoll{Err: view.Err, Notes: view.Notes, ReadAt: view.ReadAt}
	if view.Data != nil {
		out.Data = view.Data
		var html bytes.Buffer
		if err := s.views.ExecuteTemplate(&html, "chart-status", view); err != nil {
			http.Error(w, "Internal Server Error", http.StatusInternalServerError)
			return
		}
		out.StatusHTML = html.String()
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
	// Positions is the live HTML of each position panel, by position id.
	Positions map[string]string `json:"positions,omitempty"`
}

func chartStep(tf string) time.Duration {
	for _, t := range chartTimeframes {
		if t.TF == tf {
			return t.Step
		}
	}
	return 0
}

type chartBar struct {
	At              time.Time
	End, Received   time.Time
	Volume          *float64
	Open, High      float64
	Low, Close      float64
	OpenS, HighS    string
	LowS, CloseS    string
	Known, Partial  bool
	UnknownReason   string
	CoverageMissing bool
}

type chartUnknown struct{ Field, Reason string }

func (s server) chartFor(ctx context.Context, market, symbol, tf string, now time.Time) chartView {
	return s.chartForMode(ctx, market, symbol, tf, now, false)
}

func (s server) chartForMode(ctx context.Context, market, symbol, tf string, now time.Time, panelsOnly bool) chartView {
	view := chartView{Market: market, Symbol: symbol, TF: tf, Title: symbol + " 차트", DataURL: chartDataLink(market, symbol, tf)}
	if cryptoMarket(market) {
		view.Title = symbol + " · " + venueLabel(market) + " 차트"
	}
	for _, t := range chartTimeframes {
		view.Switch = append(view.Switch, chartSwitch{Label: t.Label, URL: chartLink(market, symbol, t.TF), Active: t.TF == tf})
	}
	days := 14
	for _, t := range chartTimeframes {
		if t.TF == tf {
			days = t.Days
		}
	}
	today := now.In(kst)
	to := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, kst)
	from := to.AddDate(0, 0, -(days - 1))
	var in chartInput
	var unknowns []chartUnknown
	var ok bool
	if market == "binance" {
		in, ok = s.binanceBars(ctx, &view, symbol, tf, days, now)
	} else {
		in, unknowns, ok = s.atBars(ctx, &view, market, symbol, tf, from, to, panelsOnly)
	}
	if !ok {
		return view
	}
	in.step, in.tf, in.now = chartStep(tf), tf, now
	if panelsOnly {
		buildChartData(&view, in)
		return view
	}
	in.scored = s.scoredPredictions(ctx, &view, market, symbol, from, now)
	in.lines = s.activeLines(ctx, &view, market, symbol, tf)
	posResults := s.loadPositions(ctx, &view, market, symbol, now)
	buildChartData(&view, in)
	addPositionOverlay(view.Data, posResults)
	view.Notes = append(view.Notes, chartUnknownNotes(unknowns)...)
	view.ReadAt = now.In(kst).Format("01-02 15:04") + " KST 조회"
	return view
}

// atBars reads the AT stored bars and confirmed pivots of an upbit, kr or us
// chart. It reports false, with the reason on the view, when no bar could be
// read; a failed pivot read only drops the pivots.
func (s server) atBars(ctx context.Context, view *chartView, market, symbol, tf string, from, to time.Time, panelsOnly bool) (chartInput, []chartUnknown, bool) {
	mk := retroMarket(market)
	view.Source = "AT 저장 봉"
	bars, barUnknowns, err := readChartPages[autotrader.BarRow](func(cursor *string) (autotrader.Result, error) {
		m, limit := autotrader.GetBarsParamsMarket(mk), 500
		return s.chart.GetBars(ctx, &autotrader.GetBarsParams{
			Symbol: symbol, Market: &m, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
	})
	if err != nil {
		view.Err = "AT 저장 봉을 불러오지 못했습니다 · " + chartErrorText(err)
		return chartInput{}, nil, false
	}
	s.markCollectionRead("board", "research."+mk+"_candles_"+tf)
	in := chartInput{bars: toChartBars(bars), continuous: mk == "crypto"}
	if panelsOnly {
		return in, barUnknowns, true
	}
	pivots, pivotUnknowns, pivotErr := readChartPages[autotrader.PivotRow](func(cursor *string) (autotrader.Result, error) {
		m, limit, prov := autotrader.PivotLevelsParamsMarket(mk), 500, autotrader.PivotLevelsParamsIncludeProvisional("true")
		return s.chart.PivotLevels(ctx, &autotrader.PivotLevelsParams{
			Symbol: symbol, Market: &m, Tf: autotrader.PivotLevelsParamsTf(tf), Limit: &limit, Cursor: cursor, IncludeProvisional: &prov,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
	})
	if pivotErr != nil {
		view.Notes = append(view.Notes, "피벗 선을 불러오지 못했습니다 · "+chartErrorText(pivotErr))
		pivots = nil
	}
	in.pivots = pivots
	return in, append(barUnknowns, pivotUnknowns...), true
}

// chartKey names one stored-bar read: the day the window starts on moves the
// key at midnight KST.
type chartKey struct{ market, symbol, tf, from string }

// chartAT is what the AT bar and pivot reads of one chart answered. The bars
// are the read: without them there is no chart. A pivot failure is kept with
// the answer so the polls inside chartReadTTL do not retry it.
type chartAT struct {
	bars          []autotrader.BarRow
	barUnknowns   []chartUnknown
	pivots        []autotrader.PivotRow
	pivotUnknowns []chartUnknown
	pivotErr      error
}

// chartReadTTL is how long a chart's AT reads are shared. The browser polls
// every 30 s; each tab, and each chart switch, would otherwise repeat the
// reads (hk 8880). Saved lines and predictions are not part of it: they are
// read from the store on every view.
const chartReadTTL = 30 * time.Second

func (s server) chartReads(ctx context.Context, key chartKey, load func(context.Context) (chartAT, error)) (chartAT, error) {
	if s.reads == nil {
		return load(ctx)
	}
	return s.reads.charts.Get(ctx, key, load)
}

// readChartAT reads the bars and the pivots together: the pivot read does not
// depend on the bars, and the two together took the sum of their times.
func (s server) readChartAT(ctx context.Context, mk, symbol, tf string, from, to time.Time) (chartAT, error) {
	var out chartAT
	done := make(chan struct{})
	go func() {
		defer close(done)
		ctx, st := observe.Start(ctx, observe.StageChartPivots)
		defer st.End()
		out.pivots, out.pivotUnknowns, out.pivotErr = readChartPages[autotrader.PivotRow](func(cursor *string) (autotrader.Result, error) {
			m, limit, prov := autotrader.PivotLevelsParamsMarket(mk), 500, autotrader.PivotLevelsParamsIncludeProvisional("true")
			return s.chart.PivotLevels(ctx, &autotrader.PivotLevelsParams{
				Symbol: symbol, Market: &m, Tf: autotrader.PivotLevelsParamsTf(tf), Limit: &limit, Cursor: cursor, IncludeProvisional: &prov,
				From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
			})
		})
		st.Query(len(out.pivots))
		if out.pivotErr != nil {
			out.pivots = nil
		}
	}()
	barCtx, st := observe.Start(ctx, observe.StageChartBars)
	var err error
	out.bars, out.barUnknowns, err = readChartPages[autotrader.BarRow](func(cursor *string) (autotrader.Result, error) {
		m, limit := autotrader.GetBarsParamsMarket(mk), 500
		return s.chart.GetBars(barCtx, &autotrader.GetBarsParams{
			Symbol: symbol, Market: &m, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
	})
	st.Query(len(out.bars))
	st.End()
	<-done
	return out, err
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

func toChartBars(rows []autotrader.BarRow) []chartBar {
	bars := make([]chartBar, 0, len(rows))
	for _, row := range rows {
		bar := chartBar{At: row.Time, Volume: paneNumber(row.Quantity)}
		if row.MinutesExpected != nil && *row.MinutesExpected > 0 {
			bar.End = row.Time.Add(time.Duration(*row.MinutesExpected) * time.Minute)
		}
		if row.FirstReceivedAt != nil {
			bar.Received = *row.FirstReceivedAt
		}
		var okO, okH, okL, okC bool
		bar.Open, okO = parsePrice(row.OpenPrice)
		bar.High, okH = parsePrice(row.HighPrice)
		bar.Low, okL = parsePrice(row.LowPrice)
		bar.Close, okC = parsePrice(row.ClosePrice)
		bar.Known = okO && okH && okL && okC && row.MissingReason == nil
		if row.MissingReason != nil {
			bar.UnknownReason = string(*row.MissingReason)
		}
		if bar.Known {
			bar.OpenS, bar.HighS, bar.LowS, bar.CloseS = *row.OpenPrice, *row.HighPrice, *row.LowPrice, *row.ClosePrice
		}
		// Fewer stored minutes than the bucket holds, with no proof that the
		// exchange simply had no trades: part of the bar is unknown.
		if row.CoverageReason != nil && *row.CoverageReason == autotrader.CollectionUnproven {
			bar.Partial = true
		}
		bars = append(bars, bar)
	}
	sort.SliceStable(bars, func(i, j int) bool { return bars[i].At.Before(bars[j].At) })
	return bars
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
