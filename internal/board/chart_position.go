package board

import (
	"context"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
	"golang.org/x/sync/singleflight"
)

// Virtual positions on the symbol chart (hk 8872). The operator opens a
// position, sets and moves its stop, takes half, moves the stop to the filled
// average and closes it, all as append-only events; the fills are decided
// from stored 1m bars each time the page is read (internal/positionsim).

// PositionSource is the virtual position event store.
type PositionSource interface {
	ListPositions(context.Context, predictions.PositionFilter) ([]predictions.PositionEventRow, error)
	AppendPositionEvents(context.Context, []predictions.PositionEvent) ([]predictions.PositionEventRow, error)
}

// WithPositions lets the operator run virtual positions on the symbol chart of
// the continuous (upbit and binance) markets. bars is the 1m bar source the
// fills are decided from. Without it the chart has no position panel.
func WithPositions(src PositionSource, bars chartapi.Source) Option {
	return func(s *server) {
		s.positions = &positionState{src: src, bars: bars, done: map[positionKey]positionsim.Result{}, live: map[positionKey]positionsim.Input{}}
	}
}

// positionState holds the source and two small caches. A stopped or closed
// position never changes, so its replay is kept (done). A position still
// waiting or open keeps the 1m bars it has read (live), so the next page or
// 30 s poll asks the chart API only for the minutes since, not for every day
// since the position began.
type positionState struct {
	src  PositionSource
	bars chartapi.Source
	mu   sync.Mutex
	// flights joins the reads of one position that run at the same time.
	flights singleflight.Group
	done    map[positionKey]positionsim.Result
	live    map[positionKey]positionsim.Input
}

type positionKey struct{ position, lastEvent int64 }

const (
	maxShownPositions = 10
	maxPositionCache  = 200
	// maxLivePositions bounds the unfinished positions whose bars are kept
	// (a fortnight of 1m bars is about twenty thousand rows each).
	maxLivePositions = 40
)

// positionSymbol is the position symbol of a board market and symbol; empty
// when positions are not offered for it.
func positionSymbol(market, symbol string) string {
	return predictionscore.BoardSymbol(market, symbol)
}

const positionBinanceUSDTOnly = "가상 포지션은 바이낸스 USDT 마켓에서만 쓸 수 있습니다."

func positionBinanceUnsupported(symbol string) bool {
	exchange, ticker, _ := strings.Cut(symbol, ":")
	if exchange != "BINANCE" {
		return false
	}
	_, err := chartapi.Route(exchange, ticker)
	return err != nil
}

func recentCloseWindow(now time.Time) (from, to time.Time) {
	to = now.UTC().Truncate(time.Minute)
	return to.Add(-time.Hour), to
}

// recentClose returns the newest confirmed close in the last 60 completed minutes.
func (p *positionState) recentClose(ctx context.Context, symbol string, now time.Time) *big.Rat {
	exchange, ticker, _ := strings.Cut(symbol, ":")
	series, err := chartapi.Route(exchange, ticker)
	if err != nil || p.bars == nil {
		return nil
	}
	from, to := recentCloseWindow(now)
	resp, err := p.bars.Bars(ctx, chartapi.Query{
		Market: series.Market, Venue: series.Venue, Symbol: series.Symbol,
		Interval: chartapi.Interval1m, From: from, To: to,
	})
	if err != nil {
		return nil
	}
	var newest chartapi.BarStatus
	for _, bar := range resp.Bars {
		if bar.Status == chartapi.StatusConfirmed && bar.Bar != nil &&
			!bar.Time.Before(from) && bar.Time.Before(to) && bar.Time.After(newest.Time) {
			newest = bar
		}
	}
	if newest.Bar != nil {
		if close, ok := decimalOf(newest.Bar.Close); ok {
			return close
		}
	}
	return nil
}

// replay decides one position's fills, reusing a finished replay.
func (p *positionState) replay(ctx context.Context, rows []predictions.PositionEventRow, now time.Time) positionsim.Result {
	key := positionKey{rows[0].ID, rows[len(rows)-1].ID}
	p.mu.Lock()
	cached, ok := p.done[key]
	p.mu.Unlock()
	if ok {
		return cached
	}
	p.mu.Lock()
	prev := p.live[key]
	p.mu.Unlock()
	in := positionsim.ResumeMinutes(ctx, p.bars, rows, now, prev)
	res := positionsim.Replay(in)
	p.mu.Lock()
	defer p.mu.Unlock()
	// An ended position (stopped, closed or cancelled) never changes unless a
	// new event is written, which changes the key.
	if res.Status != positionsim.StatusPending && res.Status != positionsim.StatusOpen {
		if len(p.done) >= maxPositionCache {
			p.done = map[positionKey]positionsim.Result{}
		}
		p.done[key] = res
		delete(p.live, key)
		return res
	}
	if _, kept := p.live[key]; !kept && len(p.live) >= maxLivePositions {
		p.live = map[positionKey]positionsim.Input{}
	}
	for k := range p.live { // a new event changed the key: forget the old reads
		if k.position == key.position && k != key {
			delete(p.live, k)
		}
	}
	p.live[key] = in
	return res
}

const (
	// replayParallel is how many positions of one chart read bars at once.
	replayParallel = 4
	// replayTimeout bounds one position's replay, however many days it reads.
	replayTimeout = 30 * time.Second
)

// replayAll decides the fills of every position, a few at a time. With a wait
// it returns what is decided by then and how many are still reading; those go
// on and fill the caches for the next read.
func (p *positionState) replayAll(ctx context.Context, groups [][]predictions.PositionEventRow, now time.Time, wait time.Duration) (results []positionsim.Result, pending int) {
	slots := make(chan struct{}, replayParallel)
	flights := make([]<-chan singleflight.Result, len(groups))
	for i, rows := range groups {
		key := strconv.FormatInt(rows[0].ID, 10) + "/" + strconv.FormatInt(rows[len(rows)-1].ID, 10)
		flights[i] = p.flights.DoChan(key, func() (value any, err error) {
			// DoChan re-panics where nothing recovers it.
			defer func() {
				if r := recover(); r != nil {
					err = fmt.Errorf("position replay panic: %v", r)
				}
			}()
			slots <- struct{}{}
			defer func() { <-slots }()
			bounded, cancel := context.WithTimeout(context.WithoutCancel(ctx), replayTimeout)
			defer cancel()
			return p.replay(bounded, rows, now), nil
		})
	}
	var expired <-chan time.Time
	if wait > 0 {
		timer := time.NewTimer(wait)
		defer timer.Stop()
		expired = timer.C
	}
	late := false
	for _, flight := range flights {
		var answer singleflight.Result
		ready := false
		if !late {
			select {
			case answer = <-flight:
				ready = true
			case <-expired:
				late = true
			}
		}
		if late && !ready {
			select {
			case answer = <-flight:
				ready = true
			default:
			}
		}
		switch {
		case !ready:
			pending++
		case answer.Err == nil:
			results = append(results, answer.Val.(positionsim.Result))
		}
	}
	return results, pending
}

// groupPositions splits rows (newest position first, each position's events in
// order) into one slice per position.
func groupPositions(rows []predictions.PositionEventRow) [][]predictions.PositionEventRow {
	var out [][]predictions.PositionEventRow
	for _, row := range rows {
		if n := len(out); n > 0 && out[n-1][0].PositionID == row.PositionID {
			out[n-1] = append(out[n-1], row)
			continue
		}
		out = append(out, []predictions.PositionEventRow{row})
	}
	return out
}

// planOption is a trade plan for the calculator and, for touch rules, the open form.
type planOption struct {
	ID       int64
	Label    string
	Levels   rrLevels
	Position bool
}

type posFact struct{ Label, Value string }

type posLevelView struct{ State, Text string }

type posFillView struct {
	Seq                       int
	At, Kind, Price, Qty, Fee string
	Why                       string
	Ambiguous                 bool
}

type posEventView struct {
	At, Actor, Text, State, Note string
	Applied                      bool
}

type posPnLRow struct{ Label, Amount, PerUnit, Percent, R string }

// chartPosition is one position as the panel shows it.
type chartPosition struct {
	ID        int64
	Title     string
	StatusKey string
	Status    string
	Reason    string
	Active    bool
	Ambiguous bool
	Facts     []posFact
	Levels    []posLevelView
	Fills     []posFillView
	Events    []posEventView
	PnL       []posPnLRow
	Fees, Net string
	Notes     []string
	// Action availability, from the replayed state.
	HasStop, CanBreakeven, CanCancel bool
}

// positionRows reads the newest positions of symbol with their events.
func (s server) positionRows(ctx context.Context, sym, owner string) ([]predictions.PositionEventRow, error) {
	return s.positions.src.ListPositions(ctx, predictions.PositionFilter{Symbol: sym, Actor: owner, Limit: maxShownPositions})
}

// loadPositions fills the panel of a chart and returns the replays for the
// chart overlay. It is a no-op when positions are off.
func (s server) loadPositions(ctx context.Context, v *chartView, market, symbol, owner string, now time.Time, wait chartWait) []positionsim.Result {
	if s.positions == nil {
		return nil
	}
	sym := positionSymbol(market, symbol)
	if sym == "" {
		v.PosHide = "가상 포지션은 업비트·바이낸스 차트에서만 쓸 수 있습니다. 이 시장은 1분봉 소스가 연결되어 있지 않아 버튼을 숨겼습니다."
		return nil
	}
	if positionBinanceUnsupported(sym) {
		v.PosHide = positionBinanceUSDTOnly
		return nil
	}
	v.PosOn, v.PosSym = true, sym
	if owner == "" {
		v.PosHide = "로그인해야 가상 포지션을 볼 수 있습니다."
		return nil
	}
	ctx, stage := observe.Start(ctx, observe.StageChartPositions)
	defer stage.End()
	rows, err := s.positionRows(ctx, sym, owner)
	if err != nil {
		v.Notes = append(v.Notes, "가상 포지션을 불러오지 못했습니다")
		v.PosOn = false
		v.PosHide = "가상 포지션을 불러오지 못해 버튼을 숨겼습니다. 잠시 후 다시 열어 주세요."
		return nil
	}
	results, pending := s.positions.replayAll(ctx, groupPositions(rows), now, wait.positions)
	v.PosPending = pending
	currency := lineCurrency(sym)
	for _, res := range results {
		v.Positions = append(v.Positions, buildChartPosition(res, currency))
	}
	return results
}

// planOptions lists the plans of a symbol and flags those that can start a position.
func (s server) planOptions(ctx context.Context, sym, currency string) []planOption {
	ctx, stage := observe.Start(ctx, observe.StageChartPlans)
	defer stage.End()
	plans, err := s.plans.ListPlans(ctx, predictions.PlanFilter{Symbol: sym, Limit: 20})
	if err != nil {
		return nil
	}
	var out []planOption
	for _, p := range plans {
		if len(p.Targets) == 0 {
			continue
		}
		side := "롱"
		if p.Side == predictions.SideShort {
			side = "숏"
		}
		label := "#" + strconv.FormatInt(p.ID, 10) + " " + p.Author + " · " + side + " · 구간 " +
			posPrice(p.EntryLow, currency) + "–" + posPrice(p.EntryHigh, currency) + " · 손절 " + posPrice(p.Stop, currency) + " · 1차 목표 " + posPrice(p.Targets[0], currency)
		if len(p.Ladder) > 0 {
			label += " · 사다리 " + strconv.Itoa(len(p.Ladder)) + "단"
		}
		var entries []*big.Rat
		for _, level := range planPositionLadder(p) {
			entry, ok := riskreward.PositiveDecimal(level.Price)
			if !ok {
				entries = nil
				break
			}
			entries = append(entries, entry)
		}
		levels := rrLevels{Side: p.Side, Stop: p.Stop, Target: p.Targets[0]}
		if lo, hi := minMax(entries); lo != nil {
			levels.Low, levels.High = exactDecimal(lo), exactDecimal(hi)
			levels.Entry = exactDecimal(adverseEntry(lo, hi, p.Side))
		}
		if len(p.Targets) > 1 {
			levels.Target2 = p.Targets[1]
		}
		out = append(out, planOption{ID: p.ID, Label: label, Levels: levels, Position: p.EntryRule == predictions.RuleTouch})
	}
	return out
}

func posPrice(s, currency string) string {
	if s == "" {
		return "—"
	}
	// Exact as stored: a fill price is never rounded for display.
	_ = currency
	return grouped(trimDecimal(s))
}

func posQty(s string) string {
	if s == "" {
		return "—"
	}
	return grouped(trimDecimal(s))
}

// posAmount prints an amount with at most two decimals.
func posAmount(s string) string {
	if s == "" {
		return "—"
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return s
	}
	out := r.FloatString(2)
	out = strings.TrimRight(strings.TrimRight(out, "0"), ".")
	if out == "" || out == "-0" {
		out = "0"
	}
	return grouped(out)
}

func posSigned(s, suffix string) string {
	if s == "" {
		return "—"
	}
	out := posAmount(s)
	if !strings.HasPrefix(out, "-") && out != "0" {
		out = "+" + out
	}
	return out + suffix
}

var statusText = map[string]string{
	positionsim.StatusPending:   "체결 대기",
	positionsim.StatusOpen:      "보유 중",
	positionsim.StatusStopped:   "손절로 종료",
	positionsim.StatusClosed:    "청산으로 종료",
	positionsim.StatusCancelled: "체결 없이 취소",
}

func posSide(side string) string {
	if side == predictions.SideShort {
		return "숏"
	}
	return "롱"
}

func kindText(kind string, level int) string {
	switch kind {
	case positionsim.FillEntry:
		if level > 0 {
			return "진입 " + strconv.Itoa(level) + "단"
		}
		return "진입(시장가)"
	case positionsim.FillStop:
		return "손절"
	case positionsim.FillPartial:
		return "일부 청산"
	case positionsim.FillClose:
		return "청산"
	}
	return kind
}

// eventText is the Korean one-line summary of an event.
func eventText(e predictions.PositionEventRow, currency string) string {
	switch e.Type {
	case predictions.EventOpen:
		size := "수량 " + posQty(e.Quantity)
		if e.Notional != "" {
			size = "금액 " + posAmount(e.Notional)
		}
		text := "포지션 시작 · " + posSide(e.Side) + " · " + size
		if e.EntryKind == predictions.EntryMarket {
			return text + " · 시장가 진입"
		}
		var levels []string
		for _, l := range e.Ladder {
			levels = append(levels, posPrice(l.Price, currency)+" "+percentText(l.Weight))
		}
		text += " · 지정가 " + strings.Join(levels, " / ")
		if e.PlanID != 0 {
			text += " · 매매 계획 #" + strconv.FormatInt(e.PlanID, 10)
		}
		return text
	case predictions.EventStopSet:
		return "손절가 설정 " + posPrice(e.Price, currency)
	case predictions.EventStopMoved:
		return "손절가 이동 → " + posPrice(e.Price, currency)
	case predictions.EventTargetSet:
		return "1차 목표 " + posPrice(e.Price, currency)
	case predictions.EventTakePartial:
		how := "시장가"
		if e.Price != "" {
			how = "지정가 " + posPrice(e.Price, currency)
		}
		return "일부 청산 " + percentText(e.Fraction) + " · " + how
	case predictions.EventStopToBreakeven:
		return "손절가를 체결 평균가로 이동"
	case predictions.EventCancelUnfilled:
		return "미체결 취소"
	case predictions.EventClose:
		return "청산(시장가)"
	}
	return e.Type
}

// percentText prints a fraction such as 0.25 as 25%.
func percentText(fraction string) string {
	r, ok := new(big.Rat).SetString(fraction)
	if !ok {
		return fraction
	}
	r.Mul(r, big.NewRat(100, 1))
	out := strings.TrimRight(strings.TrimRight(r.FloatString(4), "0"), ".")
	return out + "%"
}

// buildChartPosition turns a replay into the panel's view.
func buildChartPosition(res positionsim.Result, currency string) chartPosition {
	p := chartPosition{
		ID: res.PositionID, StatusKey: res.Status, Status: statusText[res.Status], Reason: res.Reason,
		Active:    res.Status == positionsim.StatusPending || res.Status == positionsim.StatusOpen,
		Ambiguous: res.Ambiguous, Fees: posAmount(res.Fees), Net: posSigned(res.Net, ""),
	}
	entry := "시장가"
	if res.EntryKind == predictions.EntryLimit {
		entry = "지정가 " + strconv.Itoa(len(res.Levels)) + "단"
	}
	p.Title = "#" + strconv.FormatInt(res.PositionID, 10) + " " + posSide(res.Side) + " · " + entry
	p.HasStop = res.Stop != ""
	p.CanBreakeven = p.Active && res.FilledQty != "0" && res.InitialStop != ""
	for _, l := range res.Levels {
		text := "시장가"
		if !l.Market {
			text = posPrice(l.Price, currency)
		}
		text += " " + percentText(l.Weight)
		switch l.State {
		case "filled":
			text += " 체결 " + chartTime(l.At, "1h")
		case "cancelled":
			text += " 취소"
		default:
			text += " 대기"
			p.CanCancel = p.CanCancel || p.Active
		}
		p.Levels = append(p.Levels, posLevelView{State: l.State, Text: text})
	}
	p.Facts = []posFact{
		{"체결 수량", posQty(res.FilledQty)}, {"보유 수량", posQty(res.OpenQty)}, {"평균 진입가", posPrice(res.AvgEntry, currency)},
		{"손절가", posPrice(res.Stop, currency)}, {"처음 손절가(R 기준)", posPrice(res.InitialStop, currency)}, {"1차 목표", posPrice(res.Target, currency)},
	}
	if res.Mark != "" {
		p.Facts = append(p.Facts, posFact{"마지막 종가(" + chartTime(res.MarkAt, "1h") + " 분봉)", posPrice(res.Mark, currency)})
	}
	for _, f := range res.Fills {
		fv := posFillView{Seq: f.Seq, At: chartTime(f.At, "1h"), Kind: kindText(f.Kind, f.Level), Price: posPrice(f.Price, currency),
			Qty: posQty(f.Quantity), Fee: posAmount(f.Fee), Why: f.Why, Ambiguous: f.Ambiguous}
		p.Fills = append(p.Fills, fv)
	}
	for _, e := range res.Events {
		ev := posEventView{At: e.CreatedAt.In(kst).Format("01-02 15:04:05"), Actor: e.Actor, Text: eventText(e.PositionEventRow, currency), Applied: e.Applied, Note: e.Note}
		ev.State = "적용"
		if !e.Applied {
			ev.State = "대기"
			if e.Note != "" && strings.Contains(e.Note, "않") {
				ev.State = "무시"
			}
		}
		p.Events = append(p.Events, ev)
	}
	p.PnL = []posPnLRow{
		{"실현", posSigned(res.Realised.Amount, ""), posSigned(res.Realised.PerUnit, ""), posSigned(res.Realised.Percent, "%"), posSigned(res.Realised.R, "R")},
		{"미실현(마지막 종가 기준)", posSigned(res.Open.Amount, ""), posSigned(res.Open.PerUnit, ""), posSigned(res.Open.Percent, "%"), posSigned(res.Open.R, "R")},
	}
	if res.Ambiguous {
		p.Notes = append(p.Notes, "같은 1분봉 안에서 순서를 알 수 없는 구간이 있어 불리한 쪽(손절 먼저, 목표 미인정)으로 계산했고 해당 체결에 ‘순서 불명’을 표시했습니다.")
	}
	if res.Stall != "" {
		p.Notes = append(p.Notes, "분봉을 "+chartTime(res.Through, "1h")+" KST 전까지만 읽었습니다 · "+res.Stall+" · 그 이후 체결은 판단하지 않았습니다.")
	}
	p.Notes = append(p.Notes, "체결은 이벤트 시각 이후에 열린 1분봉만으로 서버가 판단합니다(시장가=다음 분봉 시가, 지정가=가격을 지나야 체결·닿기만 하면 체결 아님). 수수료는 한 번 체결마다 0.1%이며 손익과 따로 표시합니다.")
	return p
}

// jPos is the position overlay of the chart.
type jPos struct {
	Lines []jPosLine `json:"lines"`
	Marks []jPosMark `json:"marks"`
}

type jPosLine struct {
	ID    int64   `json:"id"`
	Kind  string  `json:"kind"` // level | stop | target | avg
	Label string  `json:"label"`
	Y     float64 `json:"y"`
}

type jPosMark struct {
	ID        int64   `json:"id"`
	T         int64   `json:"t"`
	Y         float64 `json:"y"`
	Buy       bool    `json:"buy"`
	Kind      string  `json:"kind"`
	Text      string  `json:"text"`
	Ambiguous bool    `json:"ambiguous,omitempty"`
}

// addPositionOverlay puts the fills and the live levels of each position on
// the chart data: a marker on the bar of every fill, and lines for the open
// ladder levels, the stop, the first target and the average entry of a
// position that is still live.
func addPositionOverlay(d *chartData, results []positionsim.Result) {
	if d == nil || len(results) == 0 || d.StepSec <= 0 {
		return
	}
	out := &jPos{Lines: []jPosLine{}, Marks: []jPosMark{}}
	for _, res := range results {
		long := res.Side == predictions.SideLong
		for _, f := range res.Fills {
			price, ok := exactPrice(f.Price)
			if !ok {
				continue
			}
			t := f.At.Unix()
			if t < d.FirstT {
				continue
			}
			afterLast := t >= d.LastT+d.StepSec
			if t > d.LastT {
				t = d.LastT
			}
			t = d.FirstT + (t-d.FirstT)/d.StepSec*d.StepSec
			text := kindText(f.Kind, f.Level)
			if f.Ambiguous {
				text += " ?"
			}
			if afterLast {
				text += " (마지막 봉 이후)"
			}
			// A buy is an entry of a long or an exit of a short.
			out.Marks = append(out.Marks, jPosMark{ID: res.PositionID, T: t, Y: ratFloat(price), Buy: f.Buy == long, Kind: f.Kind, Text: text, Ambiguous: f.Ambiguous})
		}
		if res.Status != positionsim.StatusPending && res.Status != positionsim.StatusOpen {
			continue
		}
		id := "#" + strconv.FormatInt(res.PositionID, 10)
		add := func(kind, label, price string) {
			if p, ok := exactPrice(price); ok {
				out.Lines = append(out.Lines, jPosLine{ID: res.PositionID, Kind: kind, Label: id + " " + label, Y: ratFloat(p)})
			}
		}
		for _, l := range res.Levels {
			if l.State == "waiting" && l.Price != "" {
				add("level", "대기 "+strconv.Itoa(l.Index)+"단 "+percentText(l.Weight), l.Price)
			}
		}
		if res.Stop != "" {
			add("stop", "손절", res.Stop)
		}
		if res.Target != "" {
			add("target", "1차 목표", res.Target)
		}
		if res.AvgEntry != "" && res.OpenQty != "0" {
			add("avg", "평균 진입", res.AvgEntry)
		}
	}
	if len(out.Lines) > 0 || len(out.Marks) > 0 {
		d.Pos = out
	}
}
