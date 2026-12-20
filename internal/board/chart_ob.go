package board

import (
	"context"
	"math/big"
	"time"
)

// Order block candidates, rule ob-v1 (hk 8861). Pure:
// prices are exact decimals and bars are addressed by slot index.
//
// A bullish order block is a bearish candle (close < open) whose body is
// engulfed by the next bullish candle. The engulf is judged by the close
// (amendment of 2026-12-13): a 24-hour market opens each bar at about the
// previous close, so the engulfing open is not required to lie beyond the other
// body: bull close > bear open and bull open <= bear close + tol, with tol =
// max(2 price ticks, 0.05% of the bear close). The bearish block mirrors it
// (bear close < bull open and bear open >= bull close - tol). The box is the bearish candle's body [close, open]; the stop is
// that candle's low (the wick end); the entry ladder on touch is the box top
// 25%, middle 25% and bottom 50%; the first target T1 is the most recent
// confirmed swing high before the box formed. The bearish block is the mirror:
// a bullish candle engulfed by the next bearish candle, box [open, close],
// stop at its high, ladder bottom 25% / middle 25% / top 50%, T1 the most
// recent confirmed swing low.
//
// The box is fixed when the engulfing candle closes (FormedAt) and never
// redrawn: everything but the state is a function of bars up to and including
// the engulfing candle and of pivots confirmed by FormedAt. Only closed bars
// with exact prices count; a missing, priceless or partly covered bar is
// skipped, and two candles that are not adjacent slots form no pair.
const obRule = "ob-v1"

// obExpireBars is how many bars after formation a box stays live.
const obExpireBars = 48

// obMaxBoxes is how many of the latest boxes one chart keeps.
const obMaxBoxes = 20

// Box states. For a bullish block the touched levels are reached from above
// (low <= level) and for a bearish block from below (high >= level); the name
// is the price position in the box. The deepest level is the box bottom for a
// bullish block and the box top for a bearish one.
const (
	obUntouched   = "untouched"
	obTouchedTop  = "touched_top"
	obTouchedMid  = "touched_mid"
	obTouchedBot  = "touched_bottom"
	obStopped     = "stopped"
	obInvalidated = "invalidated"
	obExpired     = "expired"
)

// obBar is one slot. Closed says the bar has ended (it may still be unknown);
// OK says its four prices are exact and fully covered.
type obBar struct {
	Open, High, Low, Close *big.Rat
	Closed, OK             bool
	End                    time.Time // replay uses the actual close of a shortened session bar
}

// obPivot is a pivot row as the order block rule reads it. Confirmed is the
// zero time while its confirmation time is unknown; such a pivot, and a
// provisional one, is never used.
type obPivot struct {
	High    bool
	Price   *big.Rat
	BarTime time.Time
	// Confirmed is when the pivot became usable.
	Confirmed time.Time
	// Idx is the pivot's slot, or -1 when it lies outside the window.
	Idx int
}

type obInput struct {
	bars   []obBar // by slot
	pivots []obPivot
	times  func(slot int) time.Time // open time of a slot
	step   time.Duration
	tick   *big.Rat // one price tick of the chart; zero or nil adds no tick floor
	// tickAt, when set, replaces tick with the one known when the block whose
	// engulfing bar is at that slot formed.
	tickAt  func(slot int) *big.Rat
	expiry  int // bars; obExpireBars when 0
	maxKeep int // boxes; obMaxBoxes when 0
}

// obLevel is one rung of the entry ladder.
type obLevel struct {
	Name    string // top | mid | bottom
	Price   *big.Rat
	Percent int
	// TouchedAt is the open time of the first candle that reached the level;
	// zero while untouched.
	TouchedAt time.Time
}

type orderBlock struct {
	Bull     bool
	Slot     int // the box candle
	Engulf   int // the engulfing candle
	Top      *big.Rat
	Bottom   *big.Rat
	Stop     *big.Rat
	T1       *big.Rat // nil without a confirmed swing before the box
	FormedAt time.Time
	Ladder   [3]obLevel // top, mid, bottom
	// Swept: the box candle's wick went past the latest confirmed swing on its
	// side and the engulfing candle closed back inside it.
	Swept bool
	// AtChannel: the box overlaps the channel-v1 line on its side at the
	// engulfing bar, the channel known at FormedAt.
	AtChannel bool
	State     string
	// EndAt is the open time of the candle that ended the box (stopped,
	// invalidated or expired); zero while live.
	EndAt time.Time
}

// orderBlocksV1 returns the latest boxes in formation order.
func orderBlocksV1(in obInput) []orderBlock {
	return orderBlocksV1Context(context.Background(), in)
}

func orderBlocksV1Context(ctx context.Context, in obInput) []orderBlock {
	var out []orderBlock
	for i := 0; i+1 < len(in.bars); i++ {
		if ctx.Err() != nil {
			return nil
		}
		a, b := in.bars[i], in.bars[i+1]
		if !a.OK || !b.OK || !a.Closed || !b.Closed {
			continue
		}
		tick := in.tick
		if in.tickAt != nil {
			tick = in.tickAt(i + 1)
		}
		bull, ok := engulfs(a, b, tick)
		if !ok {
			continue
		}
		out = append(out, newOrderBlock(in, i, bull))
	}
	keep := in.maxKeep
	if keep == 0 {
		keep = obMaxBoxes
	}
	if len(out) > keep {
		out = out[len(out)-keep:]
	}
	return out
}

// obTolerance is the slack on the engulfing candle's open: the larger of two
// price ticks and 0.05% of price.
func obTolerance(price, tick *big.Rat) *big.Rat {
	tol := new(big.Rat).Mul(price, big.NewRat(5, 10000))
	if tick != nil {
		if two := new(big.Rat).Mul(tick, big.NewRat(2, 1)); two.Cmp(tol) > 0 {
			tol = two
		}
	}
	return tol.Abs(tol)
}

// engulfs says whether b engulfs the body of a, and which block that makes.
func engulfs(a, b obBar, tick *big.Rat) (bull, ok bool) {
	tol := obTolerance(a.Close, tick)
	switch {
	case a.Close.Cmp(a.Open) < 0 && b.Close.Cmp(b.Open) > 0 && b.Close.Cmp(a.Open) > 0 &&
		b.Open.Cmp(new(big.Rat).Add(a.Close, tol)) <= 0:
		return true, true
	case a.Close.Cmp(a.Open) > 0 && b.Close.Cmp(b.Open) < 0 && b.Close.Cmp(a.Open) < 0 &&
		b.Open.Cmp(new(big.Rat).Sub(a.Close, tol)) >= 0:
		return false, true
	}
	return false, false
}

func newOrderBlock(in obInput, slot int, bull bool) orderBlock {
	a, b := in.bars[slot], in.bars[slot+1]
	ob := orderBlock{Bull: bull, Slot: slot, Engulf: slot + 1, FormedAt: in.times(slot + 1).Add(in.step)}
	if !b.End.IsZero() {
		ob.FormedAt = b.End
	}
	if bull {
		ob.Top, ob.Bottom, ob.Stop = a.Open, a.Close, a.Low
	} else {
		ob.Top, ob.Bottom, ob.Stop = a.Close, a.Open, a.High
	}
	mid := new(big.Rat).Add(ob.Top, ob.Bottom)
	mid.Quo(mid, big.NewRat(2, 1))
	if bull {
		ob.Ladder = [3]obLevel{{"top", ob.Top, 25, time.Time{}}, {"mid", mid, 25, time.Time{}}, {"bottom", ob.Bottom, 50, time.Time{}}}
	} else {
		ob.Ladder = [3]obLevel{{"top", ob.Top, 50, time.Time{}}, {"mid", mid, 25, time.Time{}}, {"bottom", ob.Bottom, 25, time.Time{}}}
	}

	// T1 and the swept flag read the latest swing known at FormedAt, on the
	// target side (highs for a bullish block) and the sweep side (lows).
	boxAt := in.times(slot)
	if t1, ok := latestSwing(in.pivots, bull, ob.FormedAt, boxAt); ok {
		ob.T1 = t1.Price
	}
	if sw, ok := latestSwing(in.pivots, !bull, ob.FormedAt, boxAt); ok {
		if bull {
			ob.Swept = a.Low.Cmp(sw.Price) < 0 && b.Close.Cmp(sw.Price) > 0
		} else {
			ob.Swept = a.High.Cmp(sw.Price) > 0 && b.Close.Cmp(sw.Price) < 0
		}
	}
	ob.AtChannel = atChannel(in.pivots, ob)

	ob.State = obUntouched
	walkOrderBlock(in, &ob)
	return ob
}

// latestSwing is the most recent confirmed, non-provisional pivot of the given
// side (high when high is true) that was usable at formedAt and lies before the
// box candle.
func latestSwing(pivots []obPivot, high bool, formedAt, boxAt time.Time) (obPivot, bool) {
	var best obPivot
	found := false
	for _, p := range pivots {
		if p.High != high || p.Price == nil || p.Confirmed.IsZero() || p.Confirmed.After(formedAt) || !p.BarTime.Before(boxAt) {
			continue
		}
		if !found || p.BarTime.After(best.BarTime) {
			best, found = p, true
		}
	}
	return best, found
}

// atChannel reports whether the box overlaps the channel-v1 line on its side
// (the lower line for a bullish block) at the engulfing bar, using only the
// pivots usable at FormedAt.
func atChannel(pivots []obPivot, ob orderBlock) bool {
	var points []pivotPoint
	for _, p := range pivots {
		if p.Idx < 0 || p.Price == nil || p.Confirmed.IsZero() || p.Confirmed.After(ob.FormedAt) {
			continue
		}
		points = append(points, pivotPoint{Idx: p.Idx, High: p.High, Price: p.Price})
	}
	ch, ok := channelV1(points)
	if !ok {
		return false
	}
	line := ch.Upper
	if ob.Bull {
		line = ch.Lower
	}
	at := line.At(ob.Engulf)
	return ob.Bottom.Cmp(at) <= 0 && at.Cmp(ob.Top) <= 0
}

// walkOrderBlock applies the closed candles after formation, in order, and
// stops at the first terminal state. Candles that are still forming end the
// walk; unknown candles are skipped.
//
//   - touch: bullish low <= level, bearish high >= level; the deepest touched
//     level is the state.
//   - invalidated: a candle closes beyond the box's far side (bullish: below
//     the bottom; bearish: above the top) while no earlier candle touched the
//     box. The box was never entered, so no touch is recorded for that candle.
//   - stopped: a candle reaches the stop (bullish low <= stop, bearish high >=
//     stop) and is not an invalidating candle.
//   - expired: the candle expiry bars after the engulfing candle has closed
//     without either.
func walkOrderBlock(in obInput, ob *orderBlock) {
	expiry := in.expiry
	if expiry == 0 {
		expiry = obExpireBars
	}
	last := min(ob.Engulf+expiry, len(in.bars)-1)
	for k := ob.Engulf + 1; k <= last; k++ {
		bar := in.bars[k]
		if !bar.Closed {
			return
		}
		if !bar.OK {
			continue
		}
		at := in.times(k)
		reach := func(level *big.Rat) bool {
			if ob.Bull {
				return bar.Low.Cmp(level) <= 0
			}
			return bar.High.Cmp(level) >= 0
		}
		closedBeyond := bar.Close.Cmp(ob.Bottom) < 0
		if !ob.Bull {
			closedBeyond = bar.Close.Cmp(ob.Top) > 0
		}
		// A close beyond the far side reaches the box on the way, so the first
		// such close with no earlier touch is the whole test.
		if ob.State == obUntouched && closedBeyond {
			ob.State, ob.EndAt = obInvalidated, at
			return
		}
		for j := range ob.Ladder {
			if ob.Ladder[j].TouchedAt.IsZero() && reach(ob.Ladder[j].Price) {
				ob.Ladder[j].TouchedAt = at
			}
		}
		ob.State = touchState(*ob)
		if reach(ob.Stop) {
			ob.State, ob.EndAt = obStopped, at
			return
		}
	}
	if ob.Engulf+expiry <= len(in.bars)-1 && in.bars[ob.Engulf+expiry].Closed {
		ob.State, ob.EndAt = obExpired, in.times(ob.Engulf+expiry)
	}
}

// touchState is the deepest touched ladder level: the bottom for a bullish
// block, the top for a bearish one.
func touchState(ob orderBlock) string {
	order := []int{2, 1, 0}
	if !ob.Bull {
		order = []int{0, 1, 2}
	}
	for _, j := range order {
		if !ob.Ladder[j].TouchedAt.IsZero() {
			return [3]string{obTouchedTop, obTouchedMid, obTouchedBot}[j]
		}
	}
	return obUntouched
}
