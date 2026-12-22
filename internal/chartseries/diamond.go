package chartseries

import (
	"math/big"
	"sort"
	"time"
)

// DiamondPoint is a confirmed swing on the chart's time axis.
type DiamondPoint struct {
	At    time.Time
	Price *big.Rat
}

// DiamondLine contains two anchors in chronological order.
type DiamondLine [2]DiamondPoint

// PriceAt evaluates the line at a bar open, including beyond its anchors.
func (l DiamondLine) PriceAt(at time.Time) *big.Rat {
	fraction := big.NewRat(int64(at.Sub(l[0].At)), int64(l[1].At.Sub(l[0].At)))
	delta := new(big.Rat).Sub(l[1].Price, l[0].Price)
	return delta.Add(delta.Mul(delta, fraction), l[0].Price)
}

type DiamondPriceLevels struct {
	UpperLeft, UpperRight, LowerLeft, LowerRight DiamondLine
	Height, LongTarget, ShortTarget              *big.Rat
	LongApexStop, ShortApexStop                  *big.Rat
	LongSwingStop, ShortSwingStop                *big.Rat
}

// DiamondLevels takes three consecutive highs and lows in chronological order
// on each side. Targets are nil until a breakout close is supplied. The result
// owns its prices and can be used independently of the detector.
func DiamondLevels(highs, lows [3]DiamondPoint, breakout *big.Rat) (DiamondPriceLevels, bool) {
	for _, side := range [2][3]DiamondPoint{highs, lows} {
		for i, p := range side {
			if p.Price == nil || p.Price.Sign() <= 0 || p.At.IsZero() || (i > 0 && !p.At.After(side[i-1].At)) {
				return DiamondPriceLevels{}, false
			}
		}
	}
	// The two widening swings precede both apexes, which precede both
	// contracting swings, even when the upper and lower turns alternate.
	if !highs[0].At.Before(lows[1].At) || !lows[0].At.Before(highs[1].At) ||
		!highs[1].At.Before(lows[2].At) || !lows[1].At.Before(highs[2].At) {
		return DiamondPriceLevels{}, false
	}
	if highs[1].Price.Cmp(highs[0].Price) <= 0 || highs[1].Price.Cmp(highs[2].Price) <= 0 ||
		lows[1].Price.Cmp(lows[0].Price) >= 0 || lows[1].Price.Cmp(lows[2].Price) >= 0 ||
		highs[1].Price.Cmp(lows[1].Price) <= 0 {
		return DiamondPriceLevels{}, false
	}
	for i := range highs {
		highs[i].Price = new(big.Rat).Set(highs[i].Price)
		lows[i].Price = new(big.Rat).Set(lows[i].Price)
	}
	levels := DiamondPriceLevels{
		UpperLeft:    DiamondLine{highs[0], highs[1]},
		UpperRight:   DiamondLine{highs[1], highs[2]},
		LowerLeft:    DiamondLine{lows[0], lows[1]},
		LowerRight:   DiamondLine{lows[1], lows[2]},
		Height:       new(big.Rat).Sub(highs[1].Price, lows[1].Price),
		LongApexStop: new(big.Rat).Set(lows[1].Price), ShortApexStop: new(big.Rat).Set(highs[1].Price),
		LongSwingStop: new(big.Rat).Set(lows[2].Price), ShortSwingStop: new(big.Rat).Set(highs[2].Price),
	}
	levels.setTargets(breakout)
	return levels, true
}

func (l *DiamondPriceLevels) setTargets(breakout *big.Rat) {
	if breakout != nil {
		l.LongTarget = new(big.Rat).Add(breakout, l.Height)
		l.ShortTarget = new(big.Rat).Sub(breakout, l.Height)
	}
}

func diamondPatterns(bars []patBar, highs, lows []patPivot) []Pattern {
	type swing struct {
		patPivot
		high bool
	}
	swings := make([]swing, 0, len(highs)+len(lows))
	for _, p := range highs {
		swings = append(swings, swing{p, true})
	}
	for _, p := range lows {
		swings = append(swings, swing{p, false})
	}
	sort.SliceStable(swings, func(i, j int) bool { return swings[i].idx < swings[j].idx })

	var out []Pattern
	for i := 0; i+6 <= len(swings); i++ {
		window := swings[i : i+6]
		// Each phase starts only after both swings of the previous phase.
		var upper, lower [3]DiamondPoint
		var formed time.Time
		valid := true
		for phase := 0; phase < 3; phase++ {
			a, b := window[2*phase], window[2*phase+1]
			if a.high == b.high {
				valid = false
				break
			}
			formed = latestTime(formed, latestTime(a.confirmed, b.confirmed))
			if !a.high {
				a, b = b, a
			}
			upper[phase], lower[phase] = DiamondPoint{a.at, a.price}, DiamondPoint{b.at, b.price}
		}
		if !valid {
			continue
		}
		first, last := window[0], window[5]
		highTrend, highConfirmed := diamondTrend(highs, first.idx)
		lowTrend, lowConfirmed := diamondTrend(lows, first.idx)
		if highTrend == 0 || highTrend != lowTrend {
			continue
		}
		kind := PatternDiamondTop
		if highTrend < 0 {
			kind = PatternDiamondBottom
		}
		levels, ok := DiamondLevels(upper, lower, nil)
		if !ok {
			continue
		}
		p := Pattern{
			Kind: kind, Rule: PatternRule, Diamond: &levels,
			FirstAt: first.at, SecondAt: last.at,
			FormedAt: latestTime(formed, latestTime(highConfirmed, lowConfirmed)),
			State:    PatForming,
		}
		breakout := p.walkDiamond(bars[last.idx+1:])
		// Leave the original lines fixed while tracking subsequent inside
		// swings for the tighter stop. On entry only use swings known at
		// that bar's close.
		cutoff := p.ConfirmedAt
		if cutoff.IsZero() {
			cutoff = bars[len(bars)-1].end
		}
		for _, swing := range swings[i+6:] {
			if !p.BreakAt.IsZero() && !swing.at.Before(p.BreakAt) {
				break
			}
			if swing.confirmed.After(cutoff) {
				continue
			}
			levels.recordSwing(DiamondPoint{swing.at, swing.price}, swing.high)
		}
		p.DiamondVolume = DiamondVolumePending
		if breakout >= 0 {
			breakout += last.idx + 1
			p.DiamondVolume = diamondVolume(bars, first.idx, window[3].idx, breakout)
			p.DiamondEntry = bars[breakout].close
			apex, swing := levels.ShortApexStop, levels.ShortSwingStop
			if p.BreakUp {
				apex, swing = levels.LongApexStop, levels.LongSwingStop
			}
			p.DiamondTrades = &[2]DiamondTrade{
				NewDiamondTrade(p.DiamondEntry, apex, levels.Height, p.BreakUp),
				NewDiamondTrade(p.DiamondEntry, swing, levels.Height, p.BreakUp),
			}
			for _, bar := range bars[breakout+1:] {
				for i := range p.DiamondTrades {
					p.DiamondTrades[i].Observe(bar.at, bar.open, bar.high, bar.low, bar.close)
				}
				if p.DiamondTrades[0].Half.Done() && p.DiamondTrades[1].Half.Done() {
					break
				}
			}
		}
		out = append(out, p)
	}
	return out
}

// recordSwing makes the latest inner swing of each side the swing stop. Swings
// arrive in time order, so a later valid swing replaces the earlier one whether
// it is wider or tighter. A swing outside the right-hand lines is skipped.
func (l *DiamondPriceLevels) recordSwing(p DiamondPoint, high bool) {
	if p.Price.Cmp(l.UpperRight.PriceAt(p.At)) > 0 || p.Price.Cmp(l.LowerRight.PriceAt(p.At)) < 0 {
		return
	}
	if high {
		l.ShortSwingStop = new(big.Rat).Set(p.Price)
	} else {
		l.LongSwingStop = new(big.Rat).Set(p.Price)
	}
}

func latestTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func diamondTrend(pivots []patPivot, before int) (int, time.Time) {
	i := sort.Search(len(pivots), func(i int) bool { return pivots[i].idx >= before })
	if i < 2 {
		return 0, time.Time{}
	}
	a, b := pivots[i-2], pivots[i-1]
	return b.price.Cmp(a.price), latestTime(a.confirmed, b.confirmed)
}

func (p *Pattern) walkDiamond(bars []patBar) int {
	l := p.Diamond
	var boundary DiamondLine
	var stop, target *big.Rat
	long, breakout := false, -1
	for i, bar := range bars {
		if !bar.end.After(p.FormedAt) {
			continue
		}
		if p.BreakAt.IsZero() {
			upper, lower := l.UpperRight.PriceAt(bar.at), l.LowerRight.PriceAt(bar.at)
			up, down := bar.close.Cmp(upper) > 0, bar.close.Cmp(lower) < 0
			// After the lines intersect, a close beyond both sides cannot
			// identify a breakout direction.
			if up == down {
				continue
			}
			l.setTargets(bar.close)
			long, boundary, p.State = up, l.LowerRight, PatBrokenDown
			stop, target = l.ShortApexStop, l.ShortTarget
			if long {
				boundary, p.State = l.UpperRight, PatBrokenUp
				stop, target = l.LongApexStop, l.LongTarget
			}
			p.BreakAt, p.StateAt, p.ConfirmedAt, p.BreakUp = bar.at, bar.at, bar.end, long
			breakout = i
			continue // entry is at the close, after this bar's wicks
		}

		if p.PullbackAt.IsZero() {
			level := boundary.PriceAt(bar.at)
			if bar.low.Cmp(level) <= 0 && bar.high.Cmp(level) >= 0 {
				p.PullbackAt = bar.at
			}
		}
		if p.State == PatStopped || p.State == PatTargetReached {
			if !p.PullbackAt.IsZero() {
				return breakout
			}
			continue
		}
		// The reported outcome uses the opposite apex. If both levels are
		// touched in one bar, prefer the stop because the order is unknown.
		stopped, reached := bar.high.Cmp(stop) >= 0, bar.low.Cmp(target) <= 0
		if long {
			stopped, reached = bar.low.Cmp(stop) <= 0, bar.high.Cmp(target) >= 0
		}
		switch {
		case stopped:
			p.State, p.StateAt = PatStopped, bar.at
		case reached:
			p.State, p.StateAt = PatTargetReached, bar.at
		}
	}
	return breakout
}
