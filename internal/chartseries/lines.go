package chartseries

import (
	"math/big"
	"sort"
	"time"
)

// LinePatternLevels holds the two boundary lines and the levels of a
// triangle, wedge or rectangle. Target, PivotStop and LineStop are nil until a
// breakout close sets the entry direction.
type LinePatternLevels struct {
	Upper, Lower  DiamondLine
	Height        *big.Rat
	Target        *big.Rat
	PivotStop     *big.Rat  // last opposite pivot inside the pattern
	LineStop      *big.Rat  // opposite boundary line at the breakout bar
	Apex          time.Time // zero for a rectangle
	Bias          string    // "up", "down" or "neutral"
	BreakWithBias bool
}

var patFlatTolerance = big.NewRat(1, 100) // flat boundary: pivots within 1%

type lineSwing struct {
	patPivot
	high bool
}

type lineCandidate struct {
	first, last int // bar index range of the window
	pivots      int
	p           Pattern
	lastHigh    *big.Rat
	lastLow     *big.Rat
	lastIdx     int
}

// linePatterns finds triangles, wedges and rectangles on five or more
// alternating confirmed pivots: both boundary lines use at least two pivots,
// with the upper line through the highs and the lower through the lows.
func linePatterns(bars []patBar, highs, lows []patPivot) []Pattern {
	swings := make([]lineSwing, 0, len(highs)+len(lows))
	for _, p := range highs {
		swings = append(swings, lineSwing{p, true})
	}
	for _, p := range lows {
		swings = append(swings, lineSwing{p, false})
	}
	sort.SliceStable(swings, func(i, j int) bool { return swings[i].idx < swings[j].idx })

	var candidates []lineCandidate
	for start := 0; start < len(swings); {
		end := start + 1
		for end < len(swings) && swings[end].high != swings[end-1].high {
			end++
		}
		run := swings[start:end]
		for i := 0; i+4 < len(run); i++ {
			for j := len(run) - 1; j >= i+4; j-- {
				if c, ok := lineWindow(highs, lows, run[i:j+1]); ok {
					candidates = append(candidates, c)
				}
			}
		}
		start = end
	}
	// Resolve overlapping windows by evidence, not only length: a window
	// that already broke cannot be replaced by a later-confirmed expansion
	// whose later FormedAt would hide that breakout.
	for i := range candidates {
		c := &candidates[i]
		c.p.walkLine(bars[c.lastIdx+1:], c.lastHigh, c.lastLow)
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		ar, br := lineCandidateRank(a.p), lineCandidateRank(b.p)
		if ar != br {
			return ar > br
		}
		if !a.p.BreakAt.Equal(b.p.BreakAt) {
			return a.p.BreakAt.Before(b.p.BreakAt)
		}
		if !a.p.FormedAt.Equal(b.p.FormedAt) {
			return a.p.FormedAt.Before(b.p.FormedAt)
		}
		if a.pivots != b.pivots {
			return a.pivots > b.pivots
		}
		if a.first != b.first {
			return a.first < b.first
		}
		return a.p.Kind < b.p.Kind
	})
	var chosen []lineCandidate
	for _, c := range candidates {
		overlaps := false
		for _, k := range chosen {
			if c.first <= k.last && k.first <= c.last {
				overlaps = true
				break
			}
		}
		if !overlaps {
			chosen = append(chosen, c)
		}
	}
	out := make([]Pattern, 0, len(chosen))
	for _, c := range chosen {
		out = append(out, c.p)
	}
	return out
}

// lineCandidateRank orders overlapping windows by the strongest evidence:
// an actual entry beats a rejected late breakout, and a still-forming window
// beats one whose apex already expired.
func lineCandidateRank(p Pattern) int {
	switch p.State {
	case PatBrokenUp, PatBrokenDown, PatTargetReached, PatStopped:
		return 3
	case PatForming:
		return 2
	case PatLate:
		return 1
	default:
		return 0
	}
}

func lineSlope(l DiamondLine) *big.Rat {
	dt := big.NewRat(int64(l[1].At.Sub(l[0].At)), 1)
	dy := new(big.Rat).Sub(l[1].Price, l[0].Price)
	return dy.Quo(dy, dt)
}

func flatPatternPivots(pivots []patPivot) bool {
	if len(pivots) < 2 {
		return false
	}
	lo, hi := pivots[0].price, pivots[0].price
	for _, p := range pivots[1:] {
		if p.price.Cmp(lo) < 0 {
			lo = p.price
		}
		if p.price.Cmp(hi) > 0 {
			hi = p.price
		}
	}
	diff := new(big.Rat).Sub(hi, lo)
	return diff.Cmp(new(big.Rat).Mul(lo, patFlatTolerance)) <= 0
}

// lineIntersection returns the ns offset of the boundary intersection from
// start, when the upper line rises slower than the lower line.
func lineIntersection(upper, lower DiamondLine, start time.Time) (*big.Rat, bool) {
	su, sl := lineSlope(upper), lineSlope(lower)
	denom := new(big.Rat).Sub(su, sl)
	if denom.Sign() >= 0 {
		return nil, false
	}
	offset := func(t time.Time) *big.Rat {
		return big.NewRat(int64(t.Sub(start)), 1)
	}
	u0, l0 := upper[0].Price, lower[0].Price
	rhs := new(big.Rat).Sub(l0, new(big.Rat).Mul(sl, offset(lower[0].At)))
	rhs.Sub(rhs, new(big.Rat).Sub(u0, new(big.Rat).Mul(su, offset(upper[0].At))))
	x := new(big.Rat).Quo(rhs, denom)
	if x.Sign() <= 0 {
		return nil, false
	}
	return x, true
}

func lineWindow(highs, lows []patPivot, window []lineSwing) (lineCandidate, bool) {
	for i := 1; i < len(window); i++ {
		if !window[i].at.After(window[i-1].at) {
			return lineCandidate{}, false // one candle cannot supply two swings
		}
	}
	var hp, lp []patPivot
	for _, s := range window {
		if s.high {
			hp = append(hp, s.patPivot)
		} else {
			lp = append(lp, s.patPivot)
		}
	}
	if len(hp) < 2 || len(lp) < 2 {
		return lineCandidate{}, false
	}
	upper := DiamondLine{
		{hp[0].at, new(big.Rat).Set(hp[0].price)},
		{hp[len(hp)-1].at, new(big.Rat).Set(hp[len(hp)-1].price)},
	}
	lower := DiamondLine{
		{lp[0].at, new(big.Rat).Set(lp[0].price)},
		{lp[len(lp)-1].at, new(big.Rat).Set(lp[len(lp)-1].price)},
	}
	start := window[0].at
	height := new(big.Rat).Sub(upper.PriceAt(start), lower.PriceAt(start))
	if height.Sign() <= 0 {
		return lineCandidate{}, false
	}
	upperFlat, lowerFlat := flatPatternPivots(hp), flatPatternPivots(lp)
	upperRise := hp[len(hp)-1].price.Cmp(hp[0].price)
	lowerRise := lp[len(lp)-1].price.Cmp(lp[0].price)
	su, sl := lineSlope(upper), lineSlope(lower)

	var kind, bias string
	switch {
	case upperFlat && lowerFlat:
		kind, bias = PatternRectangle, "neutral"
	case upperFlat && lowerRise > 0 && su.Cmp(sl) < 0:
		kind, bias = PatternAscendingTriangle, "up"
	case lowerFlat && upperRise < 0 && su.Cmp(sl) < 0:
		kind, bias = PatternDescendingTriangle, "down"
	case upperRise < 0 && lowerRise > 0:
		kind, bias = PatternSymmetricalTriangle, "neutral"
	case upperRise > 0 && lowerRise > 0 && su.Cmp(sl) < 0:
		kind, bias = PatternRisingWedge, "down"
	case upperRise < 0 && lowerRise < 0 && su.Cmp(sl) < 0:
		kind, bias = PatternFallingWedge, "up"
	default:
		return lineCandidate{}, false
	}

	var formed time.Time
	for _, s := range window {
		formed = latestTime(formed, s.confirmed)
	}
	if kind == PatternRisingWedge || kind == PatternFallingWedge {
		want := 1
		if kind == PatternFallingWedge {
			want = -1
		}
		ht, hc := diamondTrend(highs, window[0].idx)
		lt, lc := diamondTrend(lows, window[0].idx)
		if ht != want || lt != want {
			return lineCandidate{}, false
		}
		formed = latestTime(formed, latestTime(hc, lc))
	}

	lastIdx := window[len(window)-1].idx
	var apex time.Time
	if kind != PatternRectangle {
		offset, ok := lineIntersection(upper, lower, start)
		if !ok {
			return lineCandidate{}, false
		}
		lastOffset := big.NewRat(int64(window[len(window)-1].at.Sub(start)), 1)
		if offset.Cmp(lastOffset) <= 0 {
			return lineCandidate{}, false
		}
		ns := new(big.Int).Quo(offset.Num(), offset.Denom())
		apex = start.Add(time.Duration(ns.Int64()))
	}
	// All pivots lie between the boundaries and the boundaries stay ordered.
	for _, s := range window {
		u, l := upper.PriceAt(s.at), lower.PriceAt(s.at)
		if u.Cmp(l) <= 0 {
			return lineCandidate{}, false
		}
		if s.high {
			if s.price.Cmp(l) < 0 || (!upperFlat && s.price.Cmp(u) > 0) {
				return lineCandidate{}, false
			}
		} else if s.price.Cmp(u) > 0 || (!lowerFlat && s.price.Cmp(l) < 0) {
			return lineCandidate{}, false
		}
	}

	lastHigh, lastLow := hp[len(hp)-1].price, lp[len(lp)-1].price
	p := Pattern{
		Kind: kind, Rule: PatternRule, State: PatForming, FormedAt: formed,
		FirstAt: window[0].at, SecondAt: window[len(window)-1].at,
		First: new(big.Rat).Set(window[0].price), Second: new(big.Rat).Set(window[len(window)-1].price),
		Lines: &LinePatternLevels{
			Upper: upper, Lower: lower, Height: height, Apex: apex, Bias: bias,
		},
	}
	return lineCandidate{
		first: window[0].idx, last: lastIdx, pivots: len(window),
		p: p, lastHigh: lastHigh, lastLow: lastLow, lastIdx: lastIdx,
	}, true
}

// The state walk uses the tighter of the two stop variants; a bar touching
// both the stop and the target is reported as stopped (order unknown).
func (p *Pattern) walkLine(bars []patBar, lastHigh, lastLow *big.Rat) {
	l := p.Lines
	hasApex := !l.Apex.IsZero()
	var apexOffset *big.Rat
	if hasApex {
		var ok bool
		apexOffset, ok = lineIntersection(l.Upper, l.Lower, p.FirstAt)
		hasApex = ok
	}
	var boundary DiamondLine
	var stop, target *big.Rat
	long := false
	for _, bar := range bars {
		if !bar.end.After(p.FormedAt) {
			continue
		}
		if p.BreakAt.IsZero() {
			if hasApex && !bar.end.Before(l.Apex) {
				p.State, p.StateAt = PatExpired, bar.at
				return // the lines met without a breakout
			}
			upper, lower := l.Upper.PriceAt(bar.at), l.Lower.PriceAt(bar.at)
			if upper.Cmp(lower) <= 0 {
				p.State, p.StateAt = PatExpired, bar.at
				return // projected boundaries met or crossed
			}
			up, down := bar.close.Cmp(upper) > 0, bar.close.Cmp(lower) < 0
			if up == down {
				continue
			}
			long = up
			p.BreakAt, p.StateAt, p.ConfirmedAt, p.BreakUp = bar.at, bar.at, bar.end, long
			if long {
				boundary = l.Upper
				l.PivotStop = new(big.Rat).Set(lastLow)
				l.LineStop = new(big.Rat).Set(lower)
				l.Target = new(big.Rat).Add(bar.close, l.Height)
				p.State = PatBrokenUp
				if l.PivotStop.Cmp(l.LineStop) >= 0 {
					stop = l.PivotStop
				} else {
					stop = l.LineStop
				}
			} else {
				boundary = l.Lower
				l.PivotStop = new(big.Rat).Set(lastHigh)
				l.LineStop = new(big.Rat).Set(upper)
				l.Target = new(big.Rat).Sub(bar.close, l.Height)
				p.State = PatBrokenDown
				if l.PivotStop.Cmp(l.LineStop) <= 0 {
					stop = l.PivotStop
				} else {
					stop = l.LineStop
				}
			}
			l.BreakWithBias = (l.Bias == "up" && long) || (l.Bias == "down" && !long)
			target = l.Target
			if hasApex {
				breakOffset := big.NewRat(int64(bar.end.Sub(p.FirstAt)), 1)
				if new(big.Rat).Mul(breakOffset, big.NewRat(4, 1)).Cmp(new(big.Rat).Mul(apexOffset, big.NewRat(3, 1))) > 0 {
					p.State = PatLate
					return
				}
			}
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
				return
			}
			continue
		}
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
}
