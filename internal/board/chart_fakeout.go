package board

import (
	"context"
	"math"
	"math/big"
	"slices"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Automatic false-breakout candidates (hk 9145). Each completed bar is tested
// against every board structure that existed before the bar opened, with the
// practice confirmation rule (fakeoutSignal), and followed with the practice
// evaluator (observeFakeout). A structure exists for a bar when it was
// confirmed, formed or saved no later than the bar's open and had not ended by
// then, so no later bar changes what an earlier bar is tested against.

// Structure types of a candidate, in the order the filter lists them.
const (
	structPivot    = "pivot"
	structOB       = "order_block"
	structFVG      = "fvg"
	structNeckline = "neckline"
	structEdge     = "pattern_edge"
	structChannel  = "channel"
	structDrawn    = "drawn"
)

var structKinds = []struct{ Key, Label string }{
	{structPivot, "확정 피벗"}, {structOB, "오더블록"}, {structFVG, "FVG"},
	{structNeckline, "패턴 넥라인"}, {structEdge, "패턴 경계선"},
	{structChannel, "채널"}, {structDrawn, "그린 선"},
}

// structLevel is one structure price at one bar.
type structLevel struct {
	Kind, Name string
	Price      *big.Rat
	// longTarget and shortTarget say whether the level can be TP1 of a long or
	// a short: a level of the opposite side, never a box's far edge.
	longTarget, shortTarget bool
}

// chartSlots is what buildChartData already derived from the bars that the
// structure rules read.
type chartSlots struct {
	continuous bool
	slots      []int // slot of each input bar
	slotTime   func(int) time.Time
	ob         []obBar
	obPivots   []obPivot
	fvg        []fvgBar
	fvgPivots  []obPivot
}

// fakeoutCandidate is one completed bar that wicked past one structure and
// closed back.
type fakeoutCandidate struct {
	At        time.Time // open of the confirmation bar
	Direction string    // "bull" is a bear trap (long), "bear" a bull trap (short)
	Kind      string    // structure type
	Structure string
	Level     *big.Rat // structure price at the bar
	Close     *big.Rat
	Stop      *big.Rat // wick extreme and one tick
	// Target is TP1, the nearest opposite structure beyond the close; nil when
	// there is none, and the outcome is then not judged.
	Target     *big.Rat
	TargetName string
	// Outcome is the practice evaluator's answer; with no TP1 only Entry is set.
	Outcome fakeoutOutcome
}

// completedBar reports a bar a candidate can be confirmed on.
func completedBar(b chartBar, now time.Time) bool {
	return b.Known && !b.Partial && !b.End.IsZero() && !b.End.After(now)
}

type fakeoutScanner struct {
	in     chartInput
	market string
	slots  chartSlots
	blocks []orderBlock
	gaps   []fairValueGap
	series []chartseries.Bar
	swings []chartseries.Pivot
	// decimals[i] is the price precision known when bar i closed.
	decimals []int
}

func newFakeoutScanner(d *chartData, in chartInput) *fakeoutScanner {
	s := &fakeoutScanner{in: in, market: retroMarket(d.Market), slots: *d.slots, decimals: precisionByBar(in.bars)}
	s.blocks = orderBlocksV1(obInput{bars: s.slots.ob, pivots: s.slots.obPivots, times: s.slots.slotTime,
		step: in.step, maxKeep: math.MaxInt, tickAt: func(slot int) *big.Rat {
			return obTick(s.decimals[min(sort.SearchInts(s.slots.slots, slot), len(s.decimals)-1)])
		}})
	s.gaps = fairValueGapsV1(s.slots.fvg, s.slots.fvgPivots)
	s.series, s.swings = in.series, in.swings
	if s.series == nil { // an input built from bars alone
		q, series := practiceSeries(d.Market, in.tf, practiceSeriesSession(d.Market, in.tf, ""), in.bars)
		s.series, s.swings = series, chartseries.Detect(q, series).Pivots
	}
	return s
}

// precisionByBar is, for each bar, the most decimals quoted up to it, as a
// chart that ends on that bar reads its tick. A later bar quoted more finely
// changes neither a stop nor a block's tolerance before it.
func precisionByBar(bars []chartBar) []int {
	out := make([]int, len(bars))
	most := 0
	for i, b := range bars {
		if b.Known {
			most = max(most, min(fracDigits(b.OpenS, b.HighS, b.LowS, b.CloseS), 8))
		}
		out[i] = most
	}
	return out
}

// patterns detects pattern-v1 on the bars before bar i, as of its open. A
// later bar can change which patterns the whole series keeps, so the series is
// never read past the bar being tested.
func (s *fakeoutScanner) patterns(i int) []chartseries.Pattern {
	at := s.in.bars[i].At
	n := sort.Search(len(s.series), func(k int) bool { return !s.series[k].At.Before(at) })
	if n == 0 {
		return nil
	}
	q := chartseries.Request{Market: s.market, TF: s.in.tf, AsOf: at}
	return q.DetectPatterns(s.series[:n], s.swings)
}

// levels are the structures known at the open of bar i.
func (s *fakeoutScanner) levels(i int) []structLevel {
	at, slot := s.in.bars[i].At, s.slots.slots[i]
	var out []structLevel
	out = append(out, s.pivotLevels(at)...)
	out = append(out, s.blockLevels(at)...)
	out = append(out, s.gapLevels(at)...)
	out = append(out, patternStructLevels(s.patterns(i), at, s.in.tf)...)
	out = append(out, s.channelLevels(at, slot)...)
	out = append(out, s.drawnLevels(at, slot)...)
	return out
}

// confirmedPivot returns the price of a pivot known at at.
func confirmedPivot(p autotrader.PivotRow, at time.Time) (*big.Rat, bool) {
	if p.Price == nil || p.Provisional || p.ConfirmedAt == nil || p.ConfirmedAt.IsZero() || p.ConfirmedAt.After(at) {
		return nil, false
	}
	return exactPrice(*p.Price)
}

func (s *fakeoutScanner) pivotLevels(at time.Time) []structLevel {
	var out []structLevel
	for _, p := range s.in.pivots {
		price, ok := confirmedPivot(p, at)
		if !ok {
			continue
		}
		high := p.Kind == autotrader.PivotRowKind("high")
		name := "저점 피벗 "
		if high {
			name = "고점 피벗 "
		}
		out = append(out, structLevel{Kind: structPivot, Name: name + chartTime(p.BarTime, s.in.tf), Price: price,
			longTarget: high, shortTarget: !high})
	}
	return out
}

func (s *fakeoutScanner) blockLevels(at time.Time) []structLevel {
	var out []structLevel
	for _, ob := range s.blocks {
		if ob.FormedAt.After(at) || !ob.EndAt.IsZero() && ob.EndAt.Before(at) {
			continue
		}
		side := "하락 OB "
		if ob.Bull {
			side = "상승 OB "
		}
		name := side + chartTime(s.slots.slotTime(ob.Slot), s.in.tf)
		out = append(out,
			structLevel{Kind: structOB, Name: name + " 상단", Price: ob.Top, shortTarget: ob.Bull},
			structLevel{Kind: structOB, Name: name + " 하단", Price: ob.Bottom, longTarget: !ob.Bull})
	}
	return out
}

func (s *fakeoutScanner) gapLevels(at time.Time) []structLevel {
	var out []structLevel
	before := func(t time.Time) bool { return !t.IsZero() && t.Before(at) }
	for _, g := range s.gaps {
		// The box ends at its inverted retest.
		if g.Confirmed.After(at) || before(g.First[fvgInvertedRetest]) {
			continue
		}
		side := "하락 FVG "
		if g.Bull {
			side = "상승 FVG "
		}
		name := side + chartTime(g.From, s.in.tf)
		open := !before(g.First[fvgClosedThrough])
		out = append(out,
			structLevel{Kind: structFVG, Name: name + " 상단", Price: g.Top, shortTarget: g.Bull && open},
			structLevel{Kind: structFVG, Name: name + " 하단", Price: g.Bottom, longTarget: !g.Bull && open})
	}
	return out
}

// patternStructLevels are the necklines and boundary lines of the patterns that
// are still standing, priced at at. Triangle, wedge, rectangle, flag, pennant
// and diamond boundaries and the head and shoulders neckline end at their
// break, as the chart draws them.
func patternStructLevels(pats []chartseries.Pattern, at time.Time, tf string) []structLevel {
	var out []structLevel
	for _, p := range pats {
		if p.Rejected != "" || patTerminal[p.State] || p.FormedAt.After(at) {
			continue
		}
		name := patKindText[p.Kind] + " " + chartTime(p.FirstAt, tf)
		level := func(kind, suffix string, price *big.Rat) {
			if price != nil && price.Sign() > 0 {
				out = append(out, structLevel{Kind: kind, Name: name + " " + suffix, Price: price, longTarget: true, shortTarget: true})
			}
		}
		edges := func(upper, lower chartseries.DiamondLine) {
			if !p.BreakAt.IsZero() {
				return
			}
			u, l := upper.PriceAt(at), lower.PriceAt(at)
			// Past the point where the lines meet there is no shape left.
			if u == nil || l == nil || u.Cmp(l) <= 0 {
				return
			}
			level(structEdge, "상단", u)
			level(structEdge, "하단", l)
		}
		switch {
		case p.Lines != nil:
			if p.Lines.Apex.IsZero() || !at.After(p.Lines.Apex) {
				edges(p.Lines.Upper, p.Lines.Lower)
			}
		case p.Continuation != nil:
			edges(p.Continuation.Upper, p.Continuation.Lower)
		case p.Diamond != nil:
			edges(p.Diamond.UpperRight, p.Diamond.LowerRight)
		case p.HeadAndShoulders != nil:
			if p.BreakAt.IsZero() {
				level(structNeckline, "넥라인", p.HeadAndShoulders.Neckline.PriceAt(at))
			}
		default:
			level(structNeckline, "넥라인", p.Neckline)
		}
	}
	return out
}

// channelLevels is channel-v1 on the pivots confirmed by at, at this bar.
func (s *fakeoutScanner) channelLevels(at time.Time, slot int) []structLevel {
	var points []pivotPoint
	for _, p := range s.in.pivots {
		price, ok := confirmedPivot(p, at)
		if !ok {
			continue
		}
		// Only pivots inside the plotted window anchor the channel.
		i, found := slices.BinarySearchFunc(s.in.bars, p.BarTime, func(b chartBar, t time.Time) int { return b.At.Compare(t) })
		if found {
			points = append(points, pivotPoint{Idx: s.slots.slots[i], High: p.Kind == autotrader.PivotRowKind("high"), Price: price})
		}
	}
	ch, ok := channelV1(points)
	if !ok {
		return nil
	}
	return []structLevel{
		{Kind: structChannel, Name: "채널 상단", Price: ch.Upper.At(slot), longTarget: true, shortTarget: true},
		{Kind: structChannel, Name: "채널 하단", Price: ch.Lower.At(slot), longTarget: true, shortTarget: true},
	}
}

// drawnLevels are the saved lines that existed at at. A retired line is judged
// nowhere on the board, here included. They are placed only on a continuous
// chart.
func (s *fakeoutScanner) drawnLevels(at time.Time, slot int) []structLevel {
	if !s.slots.continuous {
		return nil
	}
	var out []structLevel
	for _, row := range s.in.lines {
		when := drawnAt(row)
		if row.PracticeCursorAt != nil {
			when = row.PracticeCursorAt.Add(s.in.step)
		}
		if when.IsZero() || when.After(at) || row.RetiredAt != nil {
			continue
		}
		shape, ok := placeDrawn(row, slotAxis{First: s.slots.slotTime(0), Step: s.in.step})
		if !ok {
			continue
		}
		for _, line := range shape.Lines {
			name := drawnTitle(row) + map[string]string{"upper": " 상단", "lower": " 하단"}[line.Role]
			out = append(out, structLevel{Kind: structDrawn, Name: name, Price: line.Line.At(slot), longTarget: true, shortTarget: true})
		}
	}
	return out
}

// nearestTarget is the closest level beyond ref in the profit direction.
func nearestTarget(levels []structLevel, direction string, ref *big.Rat) (*big.Rat, string) {
	var price *big.Rat
	name := ""
	for _, l := range levels {
		if direction == "bull" && !l.longTarget || direction == "bear" && !l.shortTarget {
			continue
		}
		if fakeoutCompare(direction, l.Price, ref) > 0 && (price == nil || fakeoutCompare(direction, l.Price, price) < 0) {
			price, name = l.Price, l.Name
		}
	}
	return price, name
}

// fakeoutBarTested sees each bar the per-bar test reads; tests count them.
var fakeoutBarTested = func(time.Time) {}

// candidates tests bar i against every structure known at its open, bulls then
// bears. A bar that is not completed gives none. market is the board market.
func (s *fakeoutScanner) candidates(market string, i int) []fakeoutCandidate {
	bar := s.in.bars[i]
	if !completedBar(bar, s.in.now) {
		return nil
	}
	fakeoutBarTested(bar.At)
	var out []fakeoutCandidate
	levels, tick := s.levels(i), obTick(s.decimals[i])
	for _, direction := range []string{"bull", "bear"} {
		seen := map[string]bool{}
		for _, level := range levels {
			closePrice, stop, ok := fakeoutSignal(bar, direction, level.Price, tick)
			key := level.Kind + " " + level.Price.RatString()
			if !ok || seen[key] {
				continue
			}
			seen[key] = true
			c := fakeoutCandidate{At: bar.At, Direction: direction, Kind: level.Kind, Structure: level.Name,
				Level: level.Price, Close: closePrice, Stop: stop}
			c.Target, c.TargetName = nearestTarget(levels, direction, closePrice)
			c.Outcome = followFakeout(market, s.in, i, c)
			out = append(out, c)
		}
	}
	return out
}

// detectFakeouts tests every completed bar from index from on, oldest first.
func detectFakeouts(d *chartData, in chartInput, from int) []fakeoutCandidate {
	if d == nil || d.slots == nil {
		return nil
	}
	s := newFakeoutScanner(d, in)
	var out []fakeoutCandidate
	for i := max(from, 0); i < len(in.bars); i++ {
		out = append(out, s.candidates(d.Market, i)...)
	}
	return out
}

// newestFakeouts are the candidates of the newest bar that has any, as
// detectFakeouts lists them last: it walks from the newest bar back and tests
// no bar older than that one, nor any once ctx is cancelled.
func newestFakeouts(ctx context.Context, d *chartData, in chartInput) []fakeoutCandidate {
	if d == nil || d.slots == nil {
		return nil
	}
	s := newFakeoutScanner(d, in)
	for i := len(in.bars) - 1; i >= 0 && ctx.Err() == nil; i-- {
		if out := s.candidates(d.Market, i); len(out) > 0 {
			return out
		}
	}
	return nil
}

// followFakeout reads the bars after the signal with the practice evaluator:
// entry at the next open, half out at TP1, no TP2. A saved practice record is
// graded over a fixed number of bars; a candidate is followed through every
// later bar there is.
func followFakeout(market string, in chartInput, signal int, c fakeoutCandidate) fakeoutOutcome {
	row := predictions.PracticeRow{Kind: predictions.PracticeFakeout, Market: market, TF: in.tf,
		CursorAt: c.At, Direction: c.Direction, Deadline: len(in.bars),
		Stop: exactDecimal(c.Stop), Target: exactDecimal(c.Target),
		Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: c.Level.RatString()}}}
	if c.Target != nil {
		return *observeFakeout(row, in.bars, in.now)
	}
	out := fakeoutOutcome{Event: practiceEvent{Key: "no_target"}}
	if next := signal + 1; next < len(in.bars) && completedBar(in.bars[next], in.now) &&
		practiceConsecutive(row, in.bars[signal], in.bars[next]) {
		out.Entry = in.bars[next].OpenS
	}
	return out
}

// fakeoutReward is the distance to TP1 in units of risk, from the entry and,
// while the entry is unknown, from the signal close (fromClose). ok is false
// without a TP1 or when either distance is not positive.
func fakeoutReward(c fakeoutCandidate) (r string, fromClose, ok bool) {
	entry, known := exactPrice(c.Outcome.Entry)
	if !known {
		entry, fromClose = c.Close, true
	}
	if c.Target == nil || entry == nil || c.Stop == nil {
		return "", fromClose, false
	}
	reward := new(big.Rat).Sub(c.Target, entry)
	risk := new(big.Rat).Sub(entry, c.Stop)
	if c.Direction == "bear" {
		reward.Neg(reward)
		risk.Neg(risk)
	}
	if reward.Sign() <= 0 || risk.Sign() <= 0 {
		return "", fromClose, false
	}
	return reward.Quo(reward, risk).FloatString(2), fromClose, true
}
