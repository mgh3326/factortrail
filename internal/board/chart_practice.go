package board

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
	"github.com/mgh3326/factortrail/internal/topdown"
)

type PracticeStore interface {
	InsertPractice(context.Context, predictions.PracticeRow) error
	ListPractice(context.Context, string, string, string) ([]predictions.PracticeRow, error)
}

func WithChartPractice(store PracticeStore) Option {
	return func(s *server) { s.practice = store }
}

const practiceDateTime = "2006-01-02T15:04"

const practiceReloadCandle = "저장할 거래소의 마감 봉을 확인할 수 없습니다. 연습 차트를 다시 여세요."

// maxPracticeForm bounds the whole encoded practice form: 500 Korean
// syllables alone take 4.5 KiB after URL encoding, and the plan form also
// carries anchors, prices and notes.
const maxPracticeForm = 16 << 10

type practiceView struct {
	HTF                                       practiceHTF
	ApplyFields                               url.Values
	Exit, Save, Previous, Next, NextFive, End string
	Structure, Venue                          string
	Cursor, CursorText                        string
	CanSave, CanDraw                          bool
	Message, LineErr                          string
	Lines                                     []chartLineItem
	Form                                      predictions.PracticeRow
	// cutoff is the replay window end this page was read at, carried through
	// its links, forms and redirects (keptURL).
	cutoff                               time.Time
	CupPreview                           *practiceCupPreview
	DiamondPreview                       *practiceDiamondPreview
	Fakeout                              fakeoutView
	ChannelChoices                       practiceChannelChoices
	LiquidityChoices                     []liquidityPracticeChoice
	liquiditySweeps                      []liquiditySweep
	Rows                                 []practiceRecord
	Count, Graded                        int
	ReachedRate, StoppedRate, TargetRate string
}

type practiceCupPreview struct {
	Neckline, Depth, Stop, MinTarget, MaxTarget string
	Confirmation                                string
}

type practiceRecord struct {
	Provisional bool
	predictions.PracticeRow
	CursorText, SavedText, KindText, DirectionText string
	Outcome                                        practiceEventView
	CupHalves                                      []practiceCupHalfView
	Ladder                                         *practiceLadderProgress
	DiamondResult                                  *practiceDiamondOutcome
	DoubleAnswer, DoubleGuess                      string
	DoubleTrades                                   []practiceCupHalfView
	FakeoutResult                                  *fakeoutOutcome
	ChannelResult                                  *practiceChannelOutcome
	Contacts                                       []practiceEventView
	Evaluate                                       string
}

type practiceBoxPrices struct {
	Top    string `json:"top"`
	Bottom string `json:"bottom"`
	Stop   string `json:"stop"`
	Target string `json:"target"`
}

type practiceCupHalfView struct {
	Name, EntryPrice, ExitPrice, R string
	Fill, Exit                     practiceEventView
}

type practiceEventView struct {
	Key, Label, At string
}

var practiceLabels = map[string]string{
	"order_block": "오더블록", "fvg": "FVG", "other": "기타", "cup_handle": "컵앤핸들", "bull": "상승", "bear": "하락",
	"diamond": "다이아몬드", "evaluation_complete": "평가 완료", "fakeout": "거짓 돌파",
	predictions.PracticeLiquiditySweep: "유동성 스윕",
	predictions.PracticeChannelTouch:   "채널 네 번째 접점",
	predictions.PracticeChannelRetest:  "채널 돌파 리테스트",
	"channel_hold":                     "관찰 종료 · 잔량 보유", "channel_no_target": "확인된 목표 없음",
	"not_entered": "미진입", "tp1_then_stop": "1차 익절 후 손절", "tp1_then_tp2": "1·2차 익절",
	"double_bottom": "이중 바닥", "double_top": "이중 천장", "evaluated": "평가 완료", "break_even": "본전 손절",
	"pending": "관찰 중", "unavailable": "봉 자료 부족", "not_reached": "미접촉",
	"touched_top": "상단 접촉", "touched_mid": "중간 접촉", "touched_bottom": "하단 접촉",
	"stopped": "손절", "target_first": "목표 먼저 도달", "closed_through": "종가 이탈",
	"unresolved": "같은 봉에서 순서 불명", "invalid_risk": "평가 불가 (손절이 손실 방향에 없음)",
	"filled": "체결", "break_unfilled": "돌파 미체결", "retest_unfilled": "리테스트 미체결",
	"ladder_t1": "1차 익절", "ladder_t2": "2차 익절",
	"min_target": "최소 목표", "max_target": "최대 목표", "deadline_exit": "관찰 기한 종료",
}

func practiceURL(market, symbol, tf, cursor string, evaluate int64) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}, "practice": {"1"}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	if evaluate > 0 {
		q.Set("evaluate", strconv.FormatInt(evaluate, 10))
	}
	return "/symbol/chart?" + q.Encode()
}

// practiceWindowURL is practiceURL carrying the replay window end cutoff, when
// the page is read inside a historical window.
func practiceWindowURL(market, symbol, tf, cursor string, evaluate int64, cutoff time.Time) string {
	link := practiceURL(market, symbol, tf, cursor, evaluate)
	if !cutoff.IsZero() {
		link += "&cutoff=" + strconv.FormatInt(cutoff.Unix(), 10)
	}
	return link
}

// practiceJumpURL links to a replay cursor bar. Its close is the cutoff, so
// the target page reads the window ending at that close and selects the bar
// itself; a bar-open cursor alone would lose a historical window.
func practiceJumpURL(market, symbol, tf string, bar chartBar) string {
	return practiceWindowURL(market, symbol, tf, practiceBarTime(bar), 0, bar.End)
}

func practiceVenueURL(link, venue string) string {
	if venue != "" {
		link += "&venue=" + url.QueryEscape(venue)
	}
	return link
}

// keptURL selects the bar at cursor inside the page's replay window. keep_cursor
// stops the cutoff from moving the selection to the last closed bar, which only
// a timeframe switch wants (practiceTimeframeURL).
func (p *practiceView) keptURL(market, symbol, tf, cursor string, evaluate int64) string {
	return practiceVenueURL(practiceWindowURL(market, symbol, tf, cursor, evaluate, p.cutoff)+"&keep_cursor=1", p.Venue)
}

// replayURL builds every same-timeframe link, form action and redirect that
// stays on the shown bar; new actions use it too.
func (p *practiceView) replayURL(market, symbol, tf, cursor string, evaluate int64) string {
	return p.HTF.carry(p.keptURL(market, symbol, tf, cursor, evaluate))
}

func practiceIndex(bars []chartBar, at time.Time) int { return topdown.BarIndex(bars, at) }

// practiceDefaultLookback is how many bars before the end of the available
// data the default practice cursor starts, so a beginner sees enough history.
const practiceDefaultLookback = 60

// practiceSnapIndex is the nearest closed bar at or before at, or the first
// bar when every bar opens after at.
func practiceSnapIndex(bars []chartBar, at time.Time) int {
	return max(0, practiceIndex(bars, at))
}

// practiceStartIndex is the default cursor index: the end of the available
// data minus practiceDefaultLookback bars, clamped to the first bar.
func practiceStartIndex(count int) int {
	return max(0, count-1-practiceDefaultLookback)
}

// practiceCutoffIndex is the newest closed bar whose End is at or before
// cutoff, or -1 when every bar closes after it.
func practiceCutoffIndex(bars []chartBar, cutoff time.Time) int {
	for i := len(bars) - 1; i >= 0; i-- {
		if !bars[i].End.After(cutoff) {
			return i
		}
	}
	return -1
}

// practiceTimeframeURL links to tf at the same cursor, carrying the source
// candle's close as the replay cutoff so the target never shows later prices.
func practiceTimeframeURL(market, symbol, tf string, cursor, cutoff time.Time) string {
	link := practiceURL(market, symbol, tf, strconv.FormatInt(cursor.Unix(), 10), 0)
	if !cutoff.IsZero() {
		link += "&cutoff=" + strconv.FormatInt(cutoff.Unix(), 10)
	}
	return link
}

func practiceStep(index, count, delta int) int {
	return min(index+delta, count-1)
}

func practiceBarTime(bar chartBar) string {
	return strconv.FormatInt(bar.At.Unix(), 10)
}

func (s server) practiceInput(ctx context.Context, v *chartView, now time.Time) chartInput {
	return s.practiceInputUntil(ctx, v, now, time.Time{})
}

// practiceInputUntil reads the practice window ending at until when it is set
// (a timeframe link's replay cutoff), otherwise the window ending now.
func (s server) practiceInputUntil(ctx context.Context, v *chartView, now, until time.Time) chartInput {
	days := topdown.MarketDays(v.Market, v.TF)
	readUntil := now
	if !until.IsZero() {
		readUntil = until
	}
	var in chartInput
	if v.Market == "binance" {
		in, _ = s.binanceBars(ctx, v, v.Symbol, v.TF, days, readUntil, false)
	} else {
		from, to := chartDateWindow(readUntil, days)
		if !until.IsZero() {
			to = until
		}
		in, _, _ = s.marketBars(ctx, v, v.Market, v.Symbol, v.TF, from, to, now, true)
	}
	in.step, in.tf = chartMarketStep(v.Market, v.TF), v.TF
	in.bars = closedPracticeBars(in.bars, now)
	return in
}

// practiceInputRange reads practice bars opening in [from, until) for replay
// navigation beyond a cutoff. Binance reads the standard window ending at
// until and trims it to from; the window is sized by the caller so the read
// stays within the stored reader's range limits.
func (s server) practiceInputRange(ctx context.Context, v *chartView, from, until, now time.Time) chartInput {
	days := topdown.MarketDays(v.Market, v.TF)
	var in chartInput
	if v.Market == "binance" {
		in, _ = s.binanceBars(ctx, v, v.Symbol, v.TF, days, until, false)
		kept := in.bars[:0]
		for _, b := range in.bars {
			if !b.At.Before(from) {
				kept = append(kept, b)
			}
		}
		in.bars = kept
	} else {
		in, _, _ = s.marketBars(ctx, v, v.Market, v.Symbol, v.TF, from, until, now, true)
	}
	in.step, in.tf = chartMarketStep(v.Market, v.TF), v.TF
	in.bars = closedPracticeBars(in.bars, now)
	return in
}

const practiceBackwardReadLimit = 12

// practiceBackward searches disjoint display windows before the one already read.
func (s server) practiceBackward(ctx context.Context, v chartView, now, readUntil, firstOpen time.Time) (bar chartBar, venue, readErr string) {
	if readUntil.IsZero() {
		readUntil = now
	}
	days := topdown.MarketDays(v.Market, v.TF)
	span := time.Duration(days) * 24 * time.Hour
	before, _ := chartDateWindow(readUntil, days)
	if v.Market == "binance" {
		step := chartMarketStep(v.Market, v.TF)
		count := binanceDisplayCount(v.TF, days)
		span = time.Duration(count) * step
		before = readUntil.UTC().Truncate(step).Add(-span)
		if !firstOpen.IsZero() && firstOpen.Before(before) {
			before = firstOpen
		}
	}
	v.practiceSearch = true
	asOf := practiceEarlier(now, readUntil)
	for range practiceBackwardReadLimit {
		from := before.Add(-span)
		in := s.practiceInputRange(ctx, &v, from, before, asOf)
		if v.Err != "" {
			return chartBar{}, "", v.Err
		}
		if len(in.bars) > 0 {
			return in.bars[len(in.bars)-1], in.venue, ""
		}
		before = from
	}
	return chartBar{}, "", ""
}

func closedPracticeBars(bars []chartBar, now time.Time) []chartBar {
	closed := make([]chartBar, 0, len(bars))
	for _, b := range bars {
		if !b.End.IsZero() && !b.End.After(now) {
			closed = append(closed, b)
		}
	}
	return closed
}

// buildPracticeChart cuts off the input before any pattern or pane calculation.
func buildPracticeChart(v *chartView, in chartInput, index int) []chartseries.Pivot {
	bars := in.bars[:index+1]
	v.Practice.Fakeout.cutoff = bars[index].End
	in = chartInput{bars: bars, step: in.step, tf: in.tf, now: bars[index].End,
		continuous: in.continuous, currency: in.currency, pivotNote: in.pivotNote, lines: in.lines}
	detection, patterns := practicePatterns(v.Market, in.tf, practiceSeriesSession(v.Market, in.tf, v.Session), bars)
	in.swings = detection.Pivots
	for _, pattern := range patterns {
		if pattern.Kind != chartseries.PatternDoubleBottom && pattern.Kind != chartseries.PatternDoubleTop {
			in.patterns = append(in.patterns, pattern)
		}
	}
	for _, p := range detection.Pivots {
		row := autotrader.PivotRow{Kind: autotrader.PivotRowKind(p.Kind), Price: &p.Price, BarTime: p.At,
			Currency: in.currency, Provisional: p.ConfirmedAt.IsZero()}
		if !row.Provisional {
			row.ConfirmedAt = &p.ConfirmedAt
		}
		in.pivots = append(in.pivots, row)
	}
	buildChartData(v, in)
	if v.Data != nil {
		v.Data.Panes = v.Data.Panes[:1]
		fakeout := &v.Practice.Fakeout
		for i, ob := range v.Data.OB {
			fakeout.addBox("order_block", "오더블록", ob.T, ob.FormedT, v.Data.obEdges[i], bars[index])
		}
		for i, fvg := range v.Data.FVG {
			fakeout.addBox("fvg", "FVG", fvg.T, fvg.ConfirmedT, v.Data.fvgEdges[i], bars[index])
		}
	}
	return detection.Pivots
}

// addPracticeFakeouts marks the false-breakout candidates of the bars up to
// the replay cursor; the practice page draws them when its toggle is on.
func (s server) addPracticeFakeouts(ctx context.Context, v *chartView, in chartInput, index int, pivots []chartseries.Pivot) {
	if v.Data == nil || v.Practice == nil {
		return
	}
	cut := chartInput{
		bars: in.bars[:index+1], step: in.step, tf: in.tf, now: in.bars[index].End,
		continuous: in.continuous, currency: in.currency, pivotNote: in.pivotNote, lines: in.lines,
	}
	for _, p := range pivots {
		row := autotrader.PivotRow{Kind: autotrader.PivotRowKind(p.Kind), Price: &p.Price, BarTime: p.At,
			Currency: v.Data.Currency, Provisional: p.ConfirmedAt.IsZero()}
		if !row.Provisional {
			row.ConfirmedAt = &p.ConfirmedAt
		}
		cut.pivots = append(cut.pivots, row)
	}
	var candidates []fakeoutCandidate
	if s.fakeouts != nil {
		key := fakeoutKey{market: v.Market, symbol: v.Symbol, tf: v.TF, inputs: fakeoutInputs(v.Data, cut)}
		var err error
		candidates, err = s.fakeouts.cache.Get(ctx, key, func(context.Context) ([]fakeoutCandidate, error) {
			return detectFakeouts(v.Data, cut, 0), nil
		})
		if err != nil {
			return
		}
	} else {
		candidates = detectFakeouts(v.Data, cut, 0)
	}
	rows := fakeoutRows(candidates, v.Data.Currency, v.TF)
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		v.Data.Fakeouts = append(v.Data.Fakeouts, jFakeout{T: row.At.Unix(), Bull: row.DirectionKey == "bull"})
	}
}

// practiceSeriesSession is the stored session segment the loader selects for
// board market and timeframe under viewSession. Continuous markets and daily
// bars have none.
func practiceSeriesSession(market, tf, viewSession string) string {
	_, segment := chartPlotSelection(chartseries.Request{Market: retroMarket(market), TF: tf, Session: viewSession}, nil, false, "")
	return segment
}

func practicePatterns(market, tf, session string, bars []chartBar) (chartseries.Detection, []chartseries.Pattern) {
	q, series := practiceSeries(market, tf, session, bars)
	detection := chartseries.Detect(q, series)
	return detection, q.DetectPatterns(series, detection.Pivots)
}

// practiceSeries is the detector input for chart bars, read as of their last
// close. session is the stored session segment of those bars (empty for
// continuous markets and daily bars), so session rollovers are not gaps.
func practiceSeries(market, tf, session string, bars []chartBar) (chartseries.Request, []chartseries.Bar) {
	end := bars[len(bars)-1].End
	series := make([]chartseries.Bar, len(bars))
	for i, b := range bars {
		series[i] = chartseries.Bar{
			Row: chartseries.Row{At: b.At, Segment: session, Open: b.OpenS, High: b.HighS, Low: b.LowS, Close: b.CloseS, Volume: b.VolumeS},
			End: b.End, Complete: b.Known && !b.Partial, NoTradeGap: b.NoTradeGap,
			EndsSeries: b.EndsSeries || i+1 < len(bars) && !bars[i+1].Follows,
		}
	}
	return chartseries.Request{Market: retroMarket(market), TF: tf, Session: session, From: bars[0].At, Until: end, AsOf: end}, series
}

func (s server) chartPractice(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Has("td") {
		s.chartTopDown(w, r)
		return
	}
	market, symbol, tf, ok := s.chartRequest(r)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Referrer-Policy", "same-origin")
	w.Header().Set("Cache-Control", "no-store")
	save := r.Method == http.MethodPost
	if save && !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	if save {
		r.Body = http.MaxBytesReader(w, r.Body, maxPracticeForm)
		if err := r.ParseForm(); err != nil {
			http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
			return
		}
	}
	drawing := save && (form(r, "draw") == "line" || form(r, "draw") == "retire")
	if save && drawing && s.lines == nil {
		http.NotFound(w, r)
		return
	}
	if save && !drawing && s.practice == nil {
		http.NotFound(w, r)
		return
	}

	now := nowFunc()
	ctx := r.Context()
	q := r.URL.Query()
	if q.Get("structure") == "1" {
		s.chartStructurePractice(w, r, market, symbol, tf)
		return
	}
	var readUntil time.Time
	// The cutoff bounds the read; start can then select a bar in that window.
	if cutoff := q.Get("cutoff"); cutoff != "" {
		if seconds, err := strconv.ParseInt(cutoff, 10, 64); err == nil {
			readUntil = time.Unix(seconds, 0)
		}
	}
	jump := !save && q.Get("jump") != ""
	var jumpErr string
	if jump {
		at, err := time.ParseInLocation(practiceDateTime, q.Get("jump"), kst)
		if err != nil {
			jumpErr = "이동할 시각을 입력하세요."
		} else {
			readUntil = practiceEarlier(at, now)
		}
	}
	p := &practiceView{Exit: chartProductLink(market, q.Get("product"), symbol, tf), cutoff: readUntil, Message: jumpErr,
		HTF: practiceHigherTimeframe(market, tf, q)}
	v := chartView{Market: market, Symbol: symbol, TF: tf, Title: symbol + " 차트 연습", Practice: p,
		freshChart: save && form(r, "kind") == predictions.PracticeLiquiditySweep}
	p.Venue = q.Get("venue")
	in := s.practiceInputUntil(ctx, &v, now, readUntil)
	pinnedSave := save && market == "us" && p.Venue != ""
	if pinnedSave && v.Err == "" && (p.Venue != in.venue || len(in.bars) == 0) {
		http.Error(w, practiceReloadCandle, http.StatusConflict)
		return
	}
	jumpURL := func(bar chartBar, venue string) string {
		return p.HTF.carry(practiceVenueURL(practiceJumpURL(market, symbol, tf, bar), venue))
	}
	if jump && jumpErr == "" && v.Err == "" {
		var bar chartBar
		venue := in.venue
		if i := practiceCutoffIndex(in.bars, readUntil); i >= 0 {
			bar = in.bars[i]
		} else {
			bar, venue, v.Err = s.practiceBackward(ctx, v, now, readUntil, time.Time{})
		}
		if !bar.At.IsZero() {
			http.Redirect(w, r, jumpURL(bar, venue), http.StatusSeeOther)
			return
		}
	}
	p.Venue = in.venue
	if len(in.bars) == 0 || v.Err != "" {
		if v.Err == "" {
			if !readUntil.IsZero() {
				p.Message = "이 시간단위에는 선택한 시점 이전에 마감한 봉이 없습니다."
			} else {
				v.Err = "연습할 마감 봉이 없습니다."
			}
		}
		status := http.StatusOK
		if save {
			status = http.StatusServiceUnavailable
		}
		s.renderChart(w, r, v, status)
		return
	}
	first, last := in.bars[0], in.bars[len(in.bars)-1]
	index := practiceStartIndex(len(in.bars))
	unavailable := false
	switch {
	case jump && jumpErr == "":
		unavailable = true
	case q.Get("start") != "":
		start, err := time.ParseInLocation(practiceDateTime, q.Get("start"), kst)
		if err != nil || start.Before(first.At) || start.After(last.At) {
			p.Message = "차트 구간 안의 시작 시각을 입력하세요."
		} else {
			index = practiceSnapIndex(in.bars, start)
		}
	// Same-timeframe actions keep the selected open. Timeframe switches
	// still snap to the last candle closed by the replay cutoff.
	case q.Get("cursor") != "" && (q.Get("keep_cursor") == "1" || q.Get("cutoff") == ""):
		if seconds, err := strconv.ParseInt(q.Get("cursor"), 10, 64); err == nil {
			index = practiceSnapIndex(in.bars, time.Unix(seconds, 0))
			if !readUntil.IsZero() && in.bars[index].End.After(readUntil) {
				index = practiceCutoffIndex(in.bars, readUntil)
				unavailable = index < 0
			}
		}
	case q.Get("cutoff") != "":
		cutoff, err := strconv.ParseInt(q.Get("cutoff"), 10, 64)
		if err != nil {
			unavailable = true
		} else if i := practiceCutoffIndex(in.bars, time.Unix(cutoff, 0)); i >= 0 {
			index = i
		} else {
			unavailable = true
		}
	}
	if pinnedSave && (unavailable || practiceBarTime(in.bars[index]) != q.Get("cursor")) {
		http.Error(w, practiceReloadCandle, http.StatusConflict)
		return
	}
	if unavailable {
		p.Message = "이 시간단위에는 선택한 시점 이전에 마감한 봉이 없습니다."
		s.renderChart(w, r, v, http.StatusOK)
		return
	}
	cursor := in.bars[index]
	p.Cursor, p.CursorText = practiceBarTime(cursor), cursor.End.In(kst).Format(practiceDateTime)
	if index > 0 {
		p.Previous = jumpURL(in.bars[index-1], p.Venue)
	} else if previous, venue, readErr := s.practiceBackward(ctx, v, now, readUntil, cursor.At); readErr != "" {
		v.Err = readErr
	} else if !previous.At.IsZero() {
		p.Previous = jumpURL(previous, venue)
	}
	linkCutoff := cursor.End
	if q.Get("cutoff") != "" {
		if seconds, err := strconv.ParseInt(q.Get("cutoff"), 10, 64); err == nil {
			linkCutoff = time.Unix(seconds, 0)
		}
	}
	for _, t := range chartTimeframes {
		if chartMarketStep(market, t.TF) == 0 {
			continue
		}
		v.Switch = append(v.Switch, chartSwitch{Label: t.Label, URL: p.HTF.carry(practiceVenueURL(practiceTimeframeURL(market, symbol, t.TF, cursor.At, linkCutoff), p.Venue)), Active: t.TF == tf})
	}
	if _, ok := s.practice.(structurePracticeStore); ok {
		p.Structure = practiceVenueURL(structureURL(market, symbol, tf, p.Cursor, p.Cursor), p.Venue)
	}
	p.Save = strings.Replace(p.replayURL(market, symbol, tf, p.Cursor, 0), "/symbol/chart?", "/symbol/chart/practice?", 1)
	// The higher-timeframe form is a GET of this bar; its own controls supply htf.
	if apply, err := url.Parse(p.keptURL(market, symbol, tf, p.Cursor, 0)); err == nil {
		p.ApplyFields = apply.Query()
	}
	p.CanSave = s.practice != nil && cursor.Known && !cursor.Partial
	p.CanDraw = s.lines != nil && chartLineSymbol(market, symbol) != "" && cursor.Known && !cursor.Partial

	// Navigation may step past the replay cutoff. Keep the cutoff for candle
	// selection and rendering, and read a separate forward window for the
	// next, next-five and end targets so the replay does not stop at the
	// cutoff just because later candles closed long ago.
	navBars, endBars := in.bars, in.bars
	if !readUntil.IsZero() {
		span := time.Duration(topdown.MarketDays(market, tf)) * 24 * time.Hour
		navUntil := cursor.At.Add(span)
		if navUntil.After(now) {
			navUntil = now
		}
		navView := v
		navBars = s.practiceInputRange(ctx, &navView, cursor.At, navUntil, now).bars
		if navUntil.Before(now) {
			endView := v
			endBars = s.practiceInputUntil(ctx, &endView, now, time.Time{}).bars
		} else {
			endBars = navBars
		}
	}
	if i := practiceIndex(navBars, cursor.At); i >= 0 && i < len(navBars) && navBars[i].At.Equal(cursor.At) {
		if i+1 < len(navBars) {
			p.Next = jumpURL(navBars[i+1], p.Venue)
		}
		if i < len(navBars)-1 {
			p.NextFive = jumpURL(navBars[min(i+5, len(navBars)-1)], p.Venue)
		}
	}
	if len(endBars) > 0 {
		if last := endBars[len(endBars)-1]; last.At.After(cursor.At) {
			p.End = jumpURL(last, p.Venue)
		}
	}

	// Saved lines can be listed now, but only lines that already existed
	// at the replay cursor can enter its chart or be selected as a boundary.
	in.lines = s.practiceLines(ctx, &v, cursor)
	p.Lines = practiceLineItems(in.lines, tf)
	pivots := buildPracticeChart(&v, in, index)
	s.addPracticeFakeouts(ctx, &v, in, index, pivots)
	liquidityPivots := pivots
	if len(in.series) > 0 {
		// Retain the same left-hand pivot neighbors used by the stored
		// chart. Detect ignores any candle that closes after the cursor.
		// A replay bounded by readUntil reads the window ending there, not
		// today's.
		windowEnd := now
		if !readUntil.IsZero() {
			windowEnd = readUntil
		}
		from, until := chartDateWindow(windowEnd, topdown.MarketDays(market, tf))
		q := chartseries.Request{Market: retroMarket(market), TF: tf, From: from, Until: until, AsOf: cursor.End}
		liquidityPivots = chartseries.Detect(q, in.series).Pivots
	}
	liquidity := scanLiquidity(market, tf, in.bars[:index+1], liquidityPivots, cursor.End)
	addLiquidity(v.Data, in.bars[:index+1], liquidity)
	for _, sweep := range liquidity.sweeps {
		if sweep.at.Equal(cursor.At) {
			p.liquiditySweeps = append(p.liquiditySweeps, sweep)
			p.LiquidityChoices = append(p.LiquidityChoices, sweep.choice(p.Cursor))
		}
	}
	p.ChannelChoices = channelPracticeChoices(v.Data, pivots, cursor.End)
	status := http.StatusOK
	if drawing {
		status = s.practiceDraw(w, r, &v, cursor)
		if status == http.StatusSeeOther {
			return
		}
	}
	kind := form(r, "kind")
	if drawing {
		// The practice line answer is already on the view.
	} else if save && (kind == predictions.PracticeChannelTouch || kind == predictions.PracticeChannelRetest) {
		status = s.savePracticeChannel(w, r, &v, cursor)
		if status == http.StatusSeeOther || status == http.StatusUnauthorized {
			return
		}
	} else if save && kind == predictions.PracticeLiquiditySweep {
		status = s.saveLiquidityPractice(w, r, &v, cursor)
		if status == http.StatusSeeOther || status == http.StatusUnauthorized {
			return
		}
	} else if save && kind == predictions.PracticeFakeout {
		status = s.saveFakeout(w, r, &v, cursor, pivots)
		if status == http.StatusSeeOther || status == http.StatusUnauthorized {
			return
		}
	} else if save {
		var diamond *practiceDiamondPreview
		p.Form, diamond, ok = practiceForm(r, market, symbol, tf, cursor.At, in.bars[:index+1])
		p.Form.RRSide = "long"
		if p.Form.Direction == "bear" {
			p.Form.RRSide = "short"
		}
		p.Form.RREntry, p.Form.RRStop, p.Form.RRTarget = form(r, "rr_entry"), form(r, "rr_stop"), form(r, "rr_target")
		if p.Form.Double != nil {
			// The neckline is the planned reference until the actual next open is visible.
			p.Form.RREntry, p.Form.RRStop, p.Form.RRTarget = p.Form.Double.Neck.Price, p.Form.Stop, p.Form.Target
		}
		if _, reason := riskreward.Calculate(riskreward.Input{Market: market, Side: p.Form.RRSide, Entry: p.Form.RREntry,
			Stop: p.Form.RRStop, Targets: []string{p.Form.RRTarget}}); reason != "" {
			ok = false
		}
		preview := practiceCupPreviewOf(p.Form)
		switch {
		case !p.CanSave || p.Cursor != q.Get("cursor") || !ok:
			p.Message, status = "마감 봉과 방향, 가격 관계, 관찰 기한을 확인하세요.", http.StatusUnprocessableEntity
			if p.Form.Kind == predictions.PracticeDiamond {
				p.Message = "다이아몬드의 선행 추세, 다섯 마감 봉, 방향과 관찰 기한을 확인하세요."
			}
		case preview != nil && r.PostFormValue("cup_confirm") != preview.Confirmation:
			p.CupPreview = preview
		case diamond != nil && r.PostFormValue("diamond_confirm") != diamond.Confirmation:
			p.DiamondPreview = diamond
		case !practiceOwner(r, &p.Form):
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		case s.practice.InsertPractice(ctx, p.Form) != nil:
			p.Message, status = "연습 기록을 저장하지 못했습니다.", http.StatusServiceUnavailable
		default:
			http.Redirect(w, r, p.replayURL(market, symbol, tf, p.Cursor, 0), http.StatusSeeOther)
			return
		}
	}

	evaluate, _ := strconv.ParseInt(q.Get("evaluate"), 10, 64)
	s.loadPracticeRecords(ctx, &v, in, cursor.End, now, evaluate)
	s.addPracticeHTF(ctx, &v, cursor.End)
	s.renderChart(w, r, v, status)
}

func practiceOwner(r *http.Request, row *predictions.PracticeRow) bool {
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		return false
	}
	row.OwnerEmail = auth.PrincipalKey(identity.Email)
	return true
}

// practiceCupAnchorLevels derives the cup levels and checks the long stop.
func practiceCupAnchorLevels(cup *predictions.PracticeCupAnchors) (chartseries.CupLevels, *big.Rat, *big.Rat, bool) {
	var levels chartseries.CupLevels
	if cup == nil {
		return levels, nil, nil, false
	}
	left, ok := exactPrice(cup.Left)
	if !ok {
		return levels, nil, nil, false
	}
	bottom, ok := exactPrice(cup.Bottom)
	if !ok {
		return levels, nil, nil, false
	}
	right, ok := exactPrice(cup.Right)
	if !ok {
		return levels, nil, nil, false
	}
	handle, ok := exactPrice(cup.Handle)
	if !ok {
		return levels, nil, nil, false
	}
	levels, ok = chartseries.CupHandleLevels(left, right, bottom)
	if !ok || handle.Sign() <= 0 || handle.Cmp(levels.Neckline) >= 0 {
		return levels, nil, nil, false
	}
	return levels, bottom, handle, true
}

func practiceCupForm(r *http.Request, bars []chartBar) (*predictions.PracticeCupAnchors, chartseries.CupLevels, *big.Rat, *big.Rat, bool) {
	var cup predictions.PracticeCupAnchors
	points := []struct {
		name  string
		at    *time.Time
		price *string
		high  bool
	}{
		{"cup_left_t", &cup.LeftAt, &cup.Left, true},
		{"cup_bottom_t", &cup.BottomAt, &cup.Bottom, false},
		{"cup_right_t", &cup.RightAt, &cup.Right, true},
		{"cup_handle_t", &cup.HandleAt, &cup.Handle, false},
	}
	previous := -1
	for _, point := range points {
		seconds, err := strconv.ParseInt(r.PostFormValue(point.name), 10, 64)
		if err != nil {
			return nil, chartseries.CupLevels{}, nil, nil, false
		}
		at := time.Unix(seconds, 0).UTC()
		i := practiceIndex(bars, at)
		if i <= previous || !bars[i].At.Equal(at) || !bars[i].Known || bars[i].Partial {
			return nil, chartseries.CupLevels{}, nil, nil, false
		}
		bar := bars[i]
		*point.at, *point.price = bar.At, bar.LowS
		if point.high {
			*point.price = bar.HighS
		}
		previous = i
	}
	levels, bottom, handle, ok := practiceCupAnchorLevels(&cup)
	return &cup, levels, bottom, handle, ok
}

func practiceCupPreviewOf(row predictions.PracticeRow) *practiceCupPreview {
	levels, _, handle, ok := practiceCupAnchorLevels(row.Cup)
	if !ok {
		return nil
	}
	preview := &practiceCupPreview{
		Neckline: exactDecimal(levels.Neckline), Depth: exactDecimal(levels.Depth),
		Stop: exactDecimal(handle), MinTarget: exactDecimal(levels.MinTarget), MaxTarget: exactDecimal(levels.MaxTarget),
	}
	cup := row.Cup
	// Compare the current plan with the preview without keeping server-side form state.
	fields := []string{
		row.Market, row.Symbol, row.TF, practiceTime(row.CursorAt),
		practiceTime(cup.LeftAt), cup.Left, practiceTime(cup.BottomAt), cup.Bottom,
		practiceTime(cup.RightAt), cup.Right, practiceTime(cup.HandleAt), cup.Handle,
		preview.Neckline, preview.Depth, preview.Stop, preview.MinTarget, preview.MaxTarget,
	}
	preview.Confirmation = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprintf("%q", fields))))
	return preview
}

func practiceForm(r *http.Request, market, symbol, tf string, at time.Time, bars []chartBar) (predictions.PracticeRow, *practiceDiamondPreview, bool) {
	value := func(name string) string { return strings.TrimSpace(r.PostFormValue(name)) }
	deadline, _ := strconv.Atoi(value("deadline"))
	row := predictions.PracticeRow{
		Market: market, Symbol: symbol, TF: tf, CursorAt: at,
		Kind: value("kind"), Direction: value("direction"),
		Top: value("top"), Bottom: value("bottom"), Stop: value("stop"), Target: value("target"),
		Deadline: deadline, Note: value("note"),
	}
	valid := false
	var diamond *practiceDiamondPreview
	switch row.Kind {
	case chartseries.PatternCup:
		cup, levels, bottom, handle, ok := practiceCupForm(r, bars)
		if ok {
			row.Direction = "bull" // a cup & handle practice is inherently long
			row.Cup = cup
			row.Top = exactDecimal(levels.Neckline)
			row.Bottom = exactDecimal(bottom)
			row.Stop = exactDecimal(handle)
			row.Target = exactDecimal(levels.MaxTarget)
			valid = true
		}
	case chartseries.PatternDoubleBottom, chartseries.PatternDoubleTop:
		valid = practiceDoubleForm(r, &row, bars)
	case predictions.PracticeDiamond:
		diamond = practiceDiamondForm(r, &row, bars)
		valid = diamond != nil
	default:
		for _, price := range []string{row.Top, row.Bottom, row.Stop, row.Target} {
			if len(price) > 64 || strings.Trim(price, "0123456789.") != "" {
				return row, nil, false
			}
		}
		gap, t1, levelsValid := practiceLevels(row)
		valid = levelsValid
		if practiceUsesLadder(row.Kind) {
			row.LadderTarget2 = value("ladder_target2")
			if raw := row.LadderTarget2; raw != "" {
				t2, ok := exactPrice(raw)
				valid = valid && len(raw) <= 64 && strings.Trim(raw, "0123456789.") == "" && ok && t2.Sign() > 0 && gap.compare(t2, t1) > 0
			}
		}
		valid = valid && (row.Kind == "order_block" || row.Kind == "fvg" || row.Kind == "other")
	}
	return row, diamond, valid && row.Deadline >= 1 && row.Deadline <= predictions.PracticeMaxDeadline &&
		utf8.ValidString(row.Note) && utf8.RuneCountInString(row.Note) <= 500
}

func (s server) loadPracticeRecords(ctx context.Context, v *chartView, in chartInput, cutoff, now time.Time, evaluate int64) {
	p := v.Practice
	if s.practice == nil {
		return
	}
	identity, ok := auth.IdentityFrom(ctx)
	if !ok || strings.TrimSpace(identity.Email) == "" {
		return
	}
	rows, err := s.practice.ListPractice(ctx, auth.PrincipalKey(identity.Email), v.Market, v.Symbol)
	if err != nil {
		v.Notes = append(v.Notes, "연습 기록을 불러오지 못했습니다.")
		return
	}
	series := map[string][]chartBar{v.TF: in.bars}
	histories := make(map[practiceHistoryWindow][]chartBar)
	reached, stopped, target := 0, 0, 0
	for _, row := range rows {
		if !row.CursorAt.Before(cutoff) {
			continue
		}
		bars, ok := series[row.TF]
		if !ok {
			other := chartView{Market: v.Market, Symbol: v.Symbol, TF: row.TF, Practice: p}
			bars = s.practiceInput(ctx, &other, now).bars
			series[row.TF] = bars
		}
		start := practiceIndex(bars, row.CursorAt)
		anchorPresent := start >= 0 && bars[start].At.Equal(row.CursorAt)
		anchorEnd := row.CursorAt.Add(chartStep(row.TF))
		if anchorPresent {
			anchorEnd = bars[start].End
		}
		if anchorEnd.After(cutoff) {
			continue
		}
		onDemand := row.ID == evaluate
		ladder := practiceUsesLadder(row.Kind)
		if !anchorPresent && (onDemand || ladder) {
			if history := s.cachedPracticeHistory(ctx, row, cutoff, histories); len(history) > 0 {
				bars = history
			}
		}
		record := practiceRecord{PracticeRow: row,
			CursorText: practiceTime(row.CursorAt), SavedText: practiceTime(row.SavedAt),
			KindText: practiceLabels[row.Kind], DirectionText: practiceLabels[row.Direction],
			Evaluate: p.replayURL(v.Market, v.Symbol, v.TF, p.Cursor, row.ID),
		}
		if row.Channel != nil {
			record.ChannelResult = observePracticeChannel(row, bars, cutoff)
			record.Outcome = practiceEventText(record.ChannelResult.Event)
			p.Rows = append(p.Rows, record)
			continue
		}
		if row.Fakeout != nil {
			record.FakeoutResult = observeFakeout(row, bars, cutoff)
			record.Outcome = practiceEventText(record.FakeoutResult.Event)
			record.DirectionText = "하락 함정 · 롱"
			if row.Direction == "bear" {
				record.DirectionText = "상승 함정 · 숏"
			}
			if row.Kind == predictions.PracticeLiquiditySweep {
				record.DirectionText = "롱"
				if row.Direction == "bear" {
					record.DirectionText = "숏"
				}
			}
			p.Rows = append(p.Rows, record)
			continue
		}
		if row.Double != nil {
			fillPracticeDoubleRecord(&record, bars, cutoff, onDemand)
			p.Rows = append(p.Rows, record)
			continue
		}
		outcome := observePracticeContacts(row, bars, cutoff, onDemand)
		record.Outcome = practiceEventText(outcome.Result)
		if ladder {
			record.Ladder = observePracticeLadderProgress(row, bars, cutoff)
			if v.Data != nil && record.Ladder != nil {
				v.Data.addPracticeLadder(record)
			}
		}
		record.Provisional, record.DiamondResult = outcome.Provisional, outcome.Diamond
		for _, event := range outcome.Touches {
			record.Contacts = append(record.Contacts, practiceEventText(event))
		}
		if outcome.Cup != nil {
			for _, item := range []struct {
				name string
				half practiceCupHalf
			}{{"돌파 절반", outcome.Cup.Break}, {"리테스트 절반", outcome.Cup.Retest}} {
				record.CupHalves = append(record.CupHalves, practiceCupHalfView{
					Name: item.name, Fill: practiceEventText(item.half.Fill), Exit: practiceEventText(item.half.Exit),
					EntryPrice: item.half.EntryPrice, ExitPrice: item.half.ExitPrice, R: item.half.R,
				})
			}
		}
		p.Rows = append(p.Rows, record)
		// The summary rates describe box contacts and target-first outcomes.
		if row.Kind == chartseries.PatternCup || row.Kind == predictions.PracticeDiamond {
			continue
		}
		if outcome.Provisional {
			continue
		}
		switch outcome.Result.Key {
		case "pending", "unavailable", "unresolved", "invalid_risk":
			continue
		case "stopped":
			stopped++
		case "target_first":
			target++
		}
		if len(outcome.Touches) != 0 {
			reached++
		}
		p.Graded++
	}
	p.Count = len(p.Rows)
	p.ReachedRate, p.StoppedRate, p.TargetRate = practiceRate(reached, p.Graded), practiceRate(stopped, p.Graded), practiceRate(target, p.Graded)
}

type practiceHistoryWindow struct {
	market, symbol, tf string
	anchor, end        time.Time
}

func (s server) practiceHistory(ctx context.Context, row predictions.PracticeRow, now time.Time) []chartBar {
	return s.cachedPracticeHistory(ctx, row, now, nil)
}

func (s server) cachedPracticeHistory(ctx context.Context, row predictions.PracticeRow, now time.Time, histories map[practiceHistoryWindow][]chartBar) []chartBar {
	step := chartMarketStep(row.Market, row.TF)
	if step <= 0 {
		return nil
	}
	anchor := row.CursorAt
	deadline := row.Deadline
	if row.Double != nil {
		deadline += chartseries.DoubleRetestBars
	}
	until := practiceEarlier(anchor.AddDate(0, 0, practiceHistoryDays(row.Market, row.TF, deadline)), now)
	switch row.Market {
	case "binance":
		until = practiceEarlier(anchor.Add(time.Duration(deadline+1)*step), until)
	case "kr", "us":
		// A stock deadline counts actual exchange slots, so extend the
		// initial day range when it ends too early.
		if end, _ := practiceEquityDeadlineEnd(row.Market, anchor, now, step, deadline); end.After(until) {
			until = end
		}
	}
	key := practiceHistoryWindow{row.Market, row.Symbol, row.TF, anchor.UTC(), until.UTC()}
	if bars, ok := histories[key]; ok {
		return bars
	}
	bars := s.readPracticeHistory(ctx, key, now, deadline)
	if histories != nil {
		histories[key] = bars
	}
	return bars
}

func (s server) readPracticeHistory(ctx context.Context, window practiceHistoryWindow, now time.Time, deadline int) []chartBar {
	market, symbol, tf := window.market, window.symbol, window.tf
	if market == "binance" {
		klines, err := s.binance.ClosedUntil(ctx, symbol, tf, window.end, min(deadline+1, binancepublic.MaxCount))
		if err != nil {
			return nil
		}
		return closedPracticeBars(binanceChartBars(klines), now)
	}
	// The chart cache is keyed by chart window start, while this read has a
	// row-specific end. Keep these reads out of the live chart cache.
	s.reads = nil
	v := chartView{Market: market, Symbol: symbol, TF: tf, Practice: &practiceView{}}
	in, _, _ := s.marketBars(ctx, &v, market, symbol, tf, window.anchor, window.end, now, true)
	return closedPracticeBars(in.bars, now)
}

func practiceHistoryDays(market, tf string, deadline int) int {
	const minutesPerDay = 24 * 60
	minutes := deadline * int(chartMarketStep(market, tf)/time.Minute)
	return (minutes+minutesPerDay-1)/minutesPerDay + 2
}

// practiceEquityDeadlineEnd includes the anchor slot and the deadline slots
// after it. If the deadline is still open it returns now and false.
func practiceEquityDeadlineEnd(market string, anchor, now time.Time, step time.Duration, deadline int) (time.Time, bool) {
	remaining := deadline + 1
	lastDate := chartseries.EquityChartDate(market, now)
	for day := anchor; chartseries.EquityChartDate(market, day) <= lastDate; day = day.AddDate(0, 0, 1) {
		for _, slot := range chartseries.EquityChartSlots(market, journalRegularSegment(market), step, day) {
			if slot.From.Before(anchor) {
				continue
			}
			if slot.Until.After(now) {
				return now, false
			}
			remaining--
			if remaining == 0 {
				return slot.Until, true
			}
		}
	}
	return now, false
}

func practiceEarlier(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func practiceTime(at time.Time) string {
	return at.In(kst).Format("2006-01-02 15:04") + " KST"
}

func practiceEventText(event practiceEvent) practiceEventView {
	view := practiceEventView{Key: event.Key, Label: practiceLabels[event.Key]}
	if !event.At.IsZero() {
		view.At = practiceTime(event.At)
	}
	return view
}

func practiceRate(count, total int) string {
	if total == 0 {
		return "—"
	}
	return strconv.FormatFloat(100*float64(count)/float64(total), 'f', 1, 64) + "%"
}
