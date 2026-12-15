// Package positionsim replays a virtual position (hk 8872) over stored 1m
// bars. Nothing is stored and nothing runs on a schedule: every call decides
// the fills again from the events and the bars it is given.
//
// Rules, in the order a bar is judged. A bar is a closed 1m bar with prices;
// a minute with no trade has no bar and decides nothing.
//
//   - An event takes effect from the first bar that opens strictly after the
//     event's server time. Earlier bars, and the bar the event arrived in, are
//     never used to decide anything the event caused.
//   - Market entry, market partial and close fill at the open of that first
//     bar, in the order the events were written. A close also cancels the
//     levels that did not fill.
//   - A limit level fills at its own price on a bar that trades THROUGH it: a
//     long's low strictly below it, a short's high strictly above it. Touching
//     the price is not a fill. A level the stop in force would reach first
//     (a long's price at or below the stop) does not fill.
//   - The stop triggers when the bar reaches it (a long's low at or below it).
//     It fills at the stop price, or at the bar's open when the bar opens
//     through it (a gap). It leaves the whole open quantity and ends the
//     position; the levels that did not fill are cancelled.
//   - A limit take_partial fills at its price on a bar that trades through it
//     (a long's high strictly above it), for its fraction of the open quantity
//     at that time. One that already lies beyond the bar's open fills at its
//     price at once.
//   - Inside one bar only the open and the close are known to come first and
//     last. A long that falls through a level is in the position before it can
//     reach a stop below that level, so entry and stop in one bar resolve
//     (stop after entry). A target that needs the price to rise and a stop or a
//     deeper entry that needs it to fall have no order: the bar is ambiguous.
//     The result then takes the branch that is worse for the operator (the
//     stop first, the target not credited in that bar), marks every fill of
//     that bar ambiguous and says so.
//   - Fees are 0.1% of price times quantity on every fill, entries and exits,
//     and are reported apart from the profit.
//   - A short is replayed in the mirror frame, every price negated, so the
//     rules above are written once for a long.
//
// Quantity: a position is sized by a base quantity or a notional. A level of
// weight w fills w times the base quantity, or w times the notional divided by
// the level's fill price. A partial takes its fraction of the quantity open
// when it fills.
//
// Profit uses the average entry price of every entry filled so far. R is the
// profit divided by the quantity entered times the distance from the average
// entry to the first stop set; without a stop there is no R.
package positionsim

import (
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// FeeRate is the fee of one fill as a share of its value: 0.1% per side.
var FeeRate = big.NewRat(1, 1000)

// Statuses of a position.
const (
	// StatusPending: no fill yet, and levels still wait.
	StatusPending = "pending"
	// StatusOpen: filled quantity is open.
	StatusOpen = "open"
	// StatusStopped: the stop filled and ended the position.
	StatusStopped = "stopped"
	// StatusClosed: a close event filled and ended the position.
	StatusClosed = "closed"
	// StatusCancelled: nothing ever filled and nothing waits any more.
	StatusCancelled = "cancelled"
)

// Fill kinds.
const (
	FillEntry   = "entry"
	FillStop    = "stop"
	FillPartial = "partial"
	FillClose   = "close"
)

// Minute is one closed 1m bar with prices.
type Minute struct {
	Open       time.Time
	O, H, L, C *big.Rat
}

// Input is one position and the bars to replay it over.
type Input struct {
	// Events of one position in the order they were written. The first is its
	// open event.
	Events []predictions.PositionEventRow
	// Minutes ascending by Open: the closed 1m bars that have prices. A minute
	// with no trade is simply absent.
	Minutes []Minute
	// Through is the end (exclusive) of the time the bars cover: every minute
	// before it is either in Minutes or had no trade. Stall says why it stops
	// before now, or is empty.
	Through time.Time
	Stall   string
}

// Fill is one decided fill. Prices are real prices (a short's are not
// negated); decimals are rounded to eight places.
type Fill struct {
	Seq int `json:"seq"`
	// At is the open of the 1m bar the fill happened in.
	At   time.Time `json:"at"`
	Kind string    `json:"kind"`
	// Buy is true when the fill adds to the position's side (an entry).
	Buy      bool   `json:"buy"`
	Price    string `json:"price"`
	Quantity string `json:"quantity"`
	Fee      string `json:"fee"`
	// Level is the ladder level of an entry, counted from 1 in the order the
	// operator gave them; 0 for a market entry or an exit.
	Level int `json:"level,omitempty"`
	// EventID is the event that caused the fill, 0 for a stop and a level.
	EventID int64 `json:"event_id,omitempty"`
	// Why is a short Korean reason shown beside the fill.
	Why       string `json:"why"`
	Ambiguous bool   `json:"ambiguous,omitempty"`
}

// Level is one entry level and what became of it.
type Level struct {
	Index  int    `json:"index"`
	Market bool   `json:"market,omitempty"`
	Price  string `json:"price,omitempty"`
	Weight string `json:"weight"`
	// State is waiting, filled or cancelled.
	State string    `json:"state"`
	At    time.Time `json:"at,omitzero"`
}

// PnL is a profit in four units. A field is empty when it cannot be stated.
type PnL struct {
	// Amount is in the quote currency, PerUnit in price units per unit of
	// quantity entered, Percent of the cost of what was entered and R in
	// multiples of the first stop's distance.
	Amount  string `json:"amount"`
	PerUnit string `json:"per_unit"`
	Percent string `json:"percent"`
	R       string `json:"r"`
}

// EventView is one event with what the replay did with it.
type EventView struct {
	predictions.PositionEventRow
	// Applied is false for an event no bar has opened after yet, and for one
	// that arrived after the position ended.
	Applied bool `json:"applied"`
	// Note says what the replay did when it is not the plain action.
	Note string `json:"note,omitempty"`
}

// Result is a replayed position. Prices are real prices.
type Result struct {
	PositionID int64  `json:"position_id"`
	Symbol     string `json:"symbol"`
	Side       string `json:"side"`
	EntryKind  string `json:"entry_kind"`
	Status     string `json:"status"`
	// Reason is a short Korean explanation of the status.
	Reason string `json:"reason"`

	Stop        string `json:"stop,omitempty"`
	InitialStop string `json:"initial_stop,omitempty"`
	Target      string `json:"target,omitempty"`

	Levels []Level     `json:"levels"`
	Fills  []Fill      `json:"fills"`
	Events []EventView `json:"events"`

	FilledQty string `json:"filled_qty"`
	OpenQty   string `json:"open_qty"`
	AvgEntry  string `json:"avg_entry,omitempty"`
	// Mark is the close of the last bar replayed, the price open profit uses.
	Mark   string    `json:"mark,omitempty"`
	MarkAt time.Time `json:"mark_at,omitzero"`

	Realised PnL `json:"realised"`
	// ExactRealisedR is the unrounded rational R value for exact aggregation.
	ExactRealisedR string `json:"-"`
	Open           PnL    `json:"open"`
	// Fees is the total of every fill's fee, apart from the profit; Net is the
	// realised plus open profit less the fees, in the quote currency.
	Fees string `json:"fees"`
	Net  string `json:"net"`

	// Ambiguous is true when any fill is marked ambiguous.
	Ambiguous bool `json:"ambiguous,omitempty"`
	// Through and Stall say how far the bars reached and why not further.
	Through time.Time `json:"through,omitzero"`
	Stall   string    `json:"stall,omitempty"`
}

type level struct {
	index    int
	price    *big.Rat // frame price; nil for the market level
	weight   *big.Rat
	market   bool
	state    string
	filledAt time.Time
}

type partialOrder struct {
	id       int64
	fraction *big.Rat
	price    *big.Rat // frame price
}

type marketOp struct {
	id       int64
	close    bool
	fraction *big.Rat
}

type sim struct {
	s    *big.Rat // +1 long, -1 short
	long bool

	notional bool
	base     *big.Rat

	levels   []*level
	stop     *big.Rat
	initStop *big.Rat
	target   *big.Rat
	partials []partialOrder
	ops      []marketOp

	done   bool
	status string

	qty       *big.Rat // open quantity
	entered   *big.Rat // quantity ever entered
	cost      *big.Rat // sum of quantity times frame price over entries
	realised  *big.Rat // frame profit of the exits
	fees      *big.Rat
	mark      *big.Rat
	markAt    time.Time
	fills     []Fill
	views     []EventView
	ambiguous bool
	// ambiguousBar marks the bar being judged as one whose order is unknown.
	ambiguousBar bool
}

// Replay decides the fills of one position.
func Replay(in Input) Result {
	res := Result{Levels: []Level{}, Fills: []Fill{}, Events: []EventView{}, FilledQty: "0", OpenQty: "0", Fees: "0", Net: "0", Through: in.Through, Stall: in.Stall}
	if len(in.Events) == 0 || in.Events[0].Type != predictions.EventOpen {
		res.Status, res.Reason = StatusCancelled, "시작 이벤트가 없습니다"
		return res
	}
	open := in.Events[0]
	m := newSim(open, in.Events)
	res.PositionID, res.Symbol, res.Side, res.EntryKind = open.PositionID, open.Symbol, open.Side, open.EntryKind

	events := append([]predictions.PositionEventRow(nil), in.Events...)
	next := 0 // first event not yet applied
	for _, mn := range in.Minutes {
		if m.done {
			break
		}
		// Events written strictly before this bar opened take effect now.
		for next < len(events) && events[next].CreatedAt.Before(mn.Open) {
			m.apply(events[next], &m.views[next])
			next++
		}
		if next == 0 {
			continue // before the position was opened
		}
		m.bar(mn)
	}
	// Events no bar opened after, or that came after the position ended.
	for ; next < len(events); next++ {
		if m.done {
			m.views[next].Note = "포지션이 끝난 뒤의 이벤트라 적용하지 않습니다"
		} else {
			m.views[next].Note = "이후 분봉이 열리면 적용됩니다"
		}
	}
	m.finish(&res)
	return res
}

func newSim(open predictions.PositionEventRow, rows []predictions.PositionEventRow) *sim {
	m := &sim{s: big.NewRat(1, 1), long: open.Side == predictions.SideLong,
		qty: new(big.Rat), entered: new(big.Rat), cost: new(big.Rat), realised: new(big.Rat), fees: new(big.Rat)}
	if !m.long {
		m.s = big.NewRat(-1, 1)
	}
	m.views = make([]EventView, len(rows))
	for i, r := range rows {
		m.views[i] = EventView{PositionEventRow: r}
	}
	if open.Quantity != "" {
		m.base = rat(open.Quantity)
	} else {
		m.base, m.notional = rat(open.Notional), true
	}
	if open.EntryKind == predictions.EntryMarket {
		m.levels = []*level{{index: 1, weight: big.NewRat(1, 1), market: true, state: "waiting"}}
	} else {
		// The ladder in the frame, in the order the operator gave it; the
		// order a bar crosses them in is decided per bar.
		for i, l := range open.Ladder {
			m.levels = append(m.levels, &level{index: i + 1, price: m.frame(rat(l.Price)), weight: rat(l.Weight), state: "waiting"})
		}
	}
	return m
}

// frame converts a real price to the long frame (negated for a short).
func (m *sim) frame(p *big.Rat) *big.Rat { return new(big.Rat).Mul(p, m.s) }

// apply takes one event into effect.
func (m *sim) apply(ev predictions.PositionEventRow, view *EventView) {
	view.Applied = true
	switch ev.Type {
	case predictions.EventOpen:
	case predictions.EventStopSet, predictions.EventStopMoved:
		m.stop = m.frame(rat(ev.Price))
		if m.initStop == nil {
			m.initStop = m.stop
		}
	case predictions.EventTargetSet:
		m.target = m.frame(rat(ev.Price))
	case predictions.EventTakePartial:
		if ev.Price != "" {
			m.partials = append(m.partials, partialOrder{id: ev.ID, fraction: rat(ev.Fraction), price: m.frame(rat(ev.Price))})
		} else {
			m.ops = append(m.ops, marketOp{id: ev.ID, fraction: rat(ev.Fraction)})
		}
	case predictions.EventStopToBreakeven:
		if m.entered.Sign() == 0 {
			view.Applied, view.Note = false, "체결된 수량이 없어 적용하지 않았습니다"
			return
		}
		m.stop = m.avg()
		if m.initStop == nil {
			m.initStop = m.stop
		}
	case predictions.EventCancelUnfilled:
		for _, l := range m.levels {
			if l.state == "waiting" {
				l.state = "cancelled"
			}
		}
	case predictions.EventClose:
		m.ops = append(m.ops, marketOp{id: ev.ID, close: true})
	}
}

// avg is the average entry price (frame) of everything entered.
func (m *sim) avg() *big.Rat {
	if m.entered.Sign() == 0 {
		return nil
	}
	return new(big.Rat).Quo(m.cost, m.entered)
}

// frameBar is a bar in the long frame.
type frameBar struct{ O, H, L, C *big.Rat }

func (m *sim) frameBar(mn Minute) frameBar {
	if m.long {
		return frameBar{mn.O, mn.H, mn.L, mn.C}
	}
	return frameBar{m.frame(mn.O), m.frame(mn.L), m.frame(mn.H), m.frame(mn.C)}
}

// bar judges one bar after the events before it took effect.
func (m *sim) bar(mn Minute) {
	b := m.frameBar(mn)
	m.mark, m.markAt = b.C, mn.Open
	first := len(m.fills)
	defer func() {
		if m.ambiguousBar {
			for i := first; i < len(m.fills); i++ {
				m.fills[i].Ambiguous = true
				m.ambiguous = true
			}
			m.ambiguousBar = false
		}
	}()
	at := mn.Open

	// 1. What fills at the bar's open: the market level, then market actions
	// in event order.
	for _, l := range m.levels {
		if l.market && l.state == "waiting" {
			m.enter(l, b.O, at, "시장가 진입")
		}
	}
	for _, op := range m.ops {
		if op.close {
			m.exit(m.qty, b.O, at, FillClose, op.id, "청산")
			m.cancelWaiting()
			m.end(StatusClosed)
			m.ops = nil
			return
		}
		if m.qty.Sign() > 0 {
			m.exit(new(big.Rat).Mul(m.qty, op.fraction), b.O, at, FillPartial, op.id, "시장가 일부 청산")
		}
	}
	m.ops = nil

	// 2. Levels the bar opens through fill at their price, before anything else.
	for _, l := range m.eligible() {
		if l.price.Cmp(b.O) > 0 {
			m.enter(l, l.price, at, "지정가 통과(갭)")
		}
	}
	// A bar that opens at or through the stop stops the position at the open.
	if m.stop != nil && m.qty.Sign() > 0 && b.O.Cmp(m.stop) <= 0 {
		m.stopOut(b.O, at, "갭으로 손절가를 지나 시가에 체결")
		return
	}
	// A limit partial that already lies below the open fills at its price.
	sort.SliceStable(m.partials, func(i, j int) bool { return m.partials[i].price.Cmp(m.partials[j].price) < 0 })
	var rest []partialOrder
	for _, p := range m.partials {
		if m.qty.Sign() > 0 && p.price.Cmp(b.O) < 0 {
			m.exit(new(big.Rat).Mul(m.qty, p.fraction), p.price, at, FillPartial, p.id, "지정가 일부 청산(시가가 이미 위)")
			continue
		}
		rest = append(rest, p)
	}
	m.partials = rest

	// 3. The rest of the bar: levels it falls through, the stop, and targets
	// it rises to.
	var descent []*level
	for _, l := range m.eligible() {
		if l.price.Cmp(b.O) <= 0 && l.price.Cmp(b.L) > 0 {
			descent = append(descent, l)
		}
	}
	sort.SliceStable(descent, func(i, j int) bool { return descent[i].price.Cmp(descent[j].price) > 0 })
	position := m.qty.Sign() > 0 || len(descent) > 0
	stopHit := m.stop != nil && position && b.L.Cmp(m.stop) <= 0
	var rise []partialOrder
	for _, p := range m.partials {
		if b.H.Cmp(p.price) > 0 {
			rise = append(rise, p)
		}
	}
	contested := len(rise) > 0 && (len(descent) > 0 || stopHit)
	if contested {
		m.ambiguousBar = true
	}
	for _, l := range descent {
		m.enter(l, l.price, at, "지정가 통과")
	}
	if stopHit {
		m.stopOut(m.stop, at, "손절가 도달")
		return
	}
	if contested || m.qty.Sign() == 0 {
		return // the targets of a contested bar are not credited; none without a position
	}
	for _, p := range rise {
		m.exit(new(big.Rat).Mul(m.qty, p.fraction), p.price, at, FillPartial, p.id, "지정가 일부 청산")
		m.dropPartial(p.id)
	}
}

// eligible are the waiting limit levels the stop in force would not reach first.
func (m *sim) eligible() []*level {
	var out []*level
	for _, l := range m.levels {
		if l.state == "waiting" && !l.market && (m.stop == nil || l.price.Cmp(m.stop) > 0) {
			out = append(out, l)
		}
	}
	return out
}

func (m *sim) dropPartial(id int64) {
	var rest []partialOrder
	for _, p := range m.partials {
		if p.id != id {
			rest = append(rest, p)
		}
	}
	m.partials = rest
}

func (m *sim) cancelWaiting() {
	for _, l := range m.levels {
		if l.state == "waiting" {
			l.state = "cancelled"
		}
	}
	m.partials = nil
}

func (m *sim) end(status string) {
	m.done, m.status = true, status
}

func (m *sim) stopOut(price *big.Rat, at time.Time, why string) {
	m.exit(m.qty, price, at, FillStop, 0, why)
	m.cancelWaiting()
	m.end(StatusStopped)
}

// enter fills a level at a frame price.
func (m *sim) enter(l *level, price *big.Rat, at time.Time, why string) {
	qty := new(big.Rat).Mul(l.weight, m.base)
	if m.notional {
		// price is a frame price, negated for a short: size by the real one.
		qty.Quo(qty, new(big.Rat).Abs(price))
	}
	l.state, l.filledAt = "filled", at
	m.qty.Add(m.qty, qty)
	m.entered.Add(m.entered, qty)
	m.cost.Add(m.cost, new(big.Rat).Mul(qty, price))
	lv := l.index
	if l.market {
		lv = 0
	}
	m.addFill(Fill{At: at, Kind: FillEntry, Buy: true, Level: lv, Why: why}, qty, price)
}

// exit sells qty at a frame price.
func (m *sim) exit(qty, price *big.Rat, at time.Time, kind string, eventID int64, why string) {
	if qty.Sign() <= 0 {
		return
	}
	qty = new(big.Rat).Set(qty)
	avg := m.avg()
	m.qty.Sub(m.qty, qty)
	m.realised.Add(m.realised, new(big.Rat).Mul(qty, new(big.Rat).Sub(price, avg)))
	m.addFill(Fill{At: at, Kind: kind, EventID: eventID, Why: why}, qty, price)
}

func (m *sim) addFill(f Fill, qty, framePrice *big.Rat) {
	price := new(big.Rat).Mul(framePrice, m.s)
	fee := new(big.Rat).Mul(FeeRate, new(big.Rat).Mul(qty, price))
	m.fees.Add(m.fees, fee)
	f.Seq = len(m.fills) + 1
	f.Price, f.Quantity, f.Fee = text(price, 8), text(qty, 8), text(fee, 8)
	m.fills = append(m.fills, f)
}

func (m *sim) finish(res *Result) {
	for _, l := range m.levels {
		lv := Level{Index: l.index, Market: l.market, Weight: text(l.weight, 8), State: l.state, At: l.filledAt}
		if l.price != nil {
			lv.Price = text(new(big.Rat).Mul(l.price, m.s), 8)
		}
		res.Levels = append(res.Levels, lv)
	}
	res.Fills = append(res.Fills, m.fills...)
	res.Events = m.views
	realOf := func(f *big.Rat) string {
		if f == nil {
			return ""
		}
		return text(new(big.Rat).Mul(f, m.s), 8)
	}
	res.Stop, res.InitialStop, res.Target = realOf(m.stop), realOf(m.initStop), realOf(m.target)
	res.FilledQty, res.OpenQty = text(m.entered, 8), text(m.qty, 8)
	res.AvgEntry = realOf(m.avg())
	res.Ambiguous = m.ambiguous
	res.Fees = text(m.fees, 8)

	// Status.
	switch {
	case m.done:
		res.Status = m.status
	case m.entered.Sign() > 0:
		res.Status = StatusOpen
	default:
		res.Status = StatusPending
		waiting := false
		for _, l := range m.levels {
			waiting = waiting || l.state == "waiting"
		}
		if !waiting {
			res.Status = StatusCancelled
		}
	}
	if res.Status == StatusClosed && m.entered.Sign() == 0 {
		res.Status = StatusCancelled
	}
	res.Reason = reason(res.Status)

	// Profit.
	var open *big.Rat
	if m.mark != nil {
		res.Mark, res.MarkAt = realOf(m.mark), m.markAt
		if m.qty.Sign() > 0 {
			open = new(big.Rat).Mul(m.qty, new(big.Rat).Sub(m.mark, m.avg()))
		}
	}
	if m.qty.Sign() == 0 {
		open = new(big.Rat)
	}
	res.Realised = m.pnl(m.realised)
	if m.entered.Sign() > 0 && m.initStop != nil {
		if risk := new(big.Rat).Abs(new(big.Rat).Sub(m.avg(), m.initStop)); risk.Sign() > 0 {
			res.ExactRealisedR = new(big.Rat).Quo(m.realised, new(big.Rat).Mul(m.entered, risk)).RatString()
		}
	}
	if open != nil {
		res.Open = m.pnl(open)
	}
	net := new(big.Rat).Set(m.realised)
	if open != nil {
		net.Add(net, open)
	}
	res.Net = text(net.Sub(net, m.fees), 8)
}

// pnl states a frame profit in four units.
func (m *sim) pnl(p *big.Rat) PnL {
	out := PnL{Amount: text(p, 8)}
	if m.entered.Sign() == 0 {
		return out
	}
	out.PerUnit = text(new(big.Rat).Quo(p, m.entered), 8)
	// A short's cost is negative in the frame; its size is what counts.
	if cost := new(big.Rat).Abs(m.cost); cost.Sign() > 0 {
		out.Percent = text(new(big.Rat).Mul(new(big.Rat).Quo(p, cost), big.NewRat(100, 1)), 4)
	}
	if m.initStop != nil {
		if risk := new(big.Rat).Abs(new(big.Rat).Sub(m.avg(), m.initStop)); risk.Sign() > 0 {
			out.R = text(new(big.Rat).Quo(p, new(big.Rat).Mul(m.entered, risk)), 4)
		}
	}
	return out
}

func reason(status string) string {
	switch status {
	case StatusPending:
		return "체결을 기다리는 중"
	case StatusOpen:
		return "보유 중"
	case StatusStopped:
		return "손절 체결로 종료"
	case StatusClosed:
		return "청산으로 종료"
	case StatusCancelled:
		return "체결 없이 취소됨"
	}
	return ""
}

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	if !ok {
		return new(big.Rat)
	}
	return r
}

// text prints r rounded to places decimals, without trailing zeros.
func text(r *big.Rat, places int) string {
	s := r.FloatString(places)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" || s == "" {
		return "0"
	}
	return s
}
