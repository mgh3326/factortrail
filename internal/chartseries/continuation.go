package chartseries

import (
	"math/big"
	"slices"
)

const (
	continuationATR = 20
	maxPoleBars     = 10
)

// ContinuationLevels describes a flag or pennant. Entry, Target and both
// stops are fixed when the first close breaks out in the pole direction.
type ContinuationLevels struct {
	Upper, Lower                              DiamondLine
	Up                                        bool
	PoleLength                                *big.Rat
	Entry, Target, BoundaryStop, MidpointStop *big.Rat
}

func (l ContinuationLevels) boundary() DiamondLine {
	if l.Up {
		return l.Upper
	}
	return l.Lower
}

func continuationPatterns(bars []patBar) []Pattern {
	// The ATR at a pole's starting close uses only the preceding ranges,
	// including that bar's, so the move itself cannot raise its threshold.
	ranges := make([]*big.Rat, len(bars))
	thresholds := make([]*big.Rat, len(bars))
	sum := new(big.Rat)
	for i := 1; i < len(bars); i++ {
		lo := minPatPrice(bars[i].low, bars[i-1].close)
		hi := maxPatPrice(bars[i].high, bars[i-1].close)
		ranges[i] = new(big.Rat).Sub(hi, lo)
		sum.Add(sum, ranges[i])
		if i > continuationATR {
			sum.Sub(sum, ranges[i-continuationATR])
		}
		if i >= continuationATR {
			thresholds[i] = new(big.Rat).Mul(sum, big.NewRat(3, continuationATR))
		}
	}

	var out []Pattern
	for end := continuationATR + 6; end+2 < len(bars); end++ {
		// A channel needs two bars to define its lines. Any eligible pole
		// must therefore span at least six close-to-close moves.
		for _, up := range []bool{true, false} {
			for _, pole := range continuationPoles(bars, thresholds, end, up) {
				if p, ok := continuationPattern(bars, pole.start, end, pole.length, up); ok {
					out = append(out, p)
					break
				}
			}
		}
	}
	return out
}

func minPatPrice(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) < 0 {
		return a
	}
	return b
}

func maxPatPrice(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) > 0 {
		return a
	}
	return b
}

type continuationPole struct {
	start  int
	length *big.Rat
}

// Try larger moves first, preferring the longer span on ties. The pole's
// ending close must be its directional extreme.
func continuationPoles(bars []patBar, thresholds []*big.Rat, end int, up bool) []continuationPole {
	var poles []continuationPole
	for start := end - 1; start >= max(continuationATR, end-maxPoleBars); start-- {
		if bars[start+1].gapBefore {
			break
		}
		move := new(big.Rat).Sub(bars[end].close, bars[start].close)
		if !up {
			move.Neg(move)
		}
		if move.Sign() < 0 {
			break
		}
		if end-start >= 6 && move.Sign() > 0 && move.Cmp(thresholds[start]) >= 0 {
			poles = append(poles, continuationPole{start, move})
		}
	}
	slices.SortFunc(poles, func(a, b continuationPole) int {
		if order := b.length.Cmp(a.length); order != 0 {
			return order
		}
		return a.start - b.start
	})
	return poles
}

func continuationPattern(bars []patBar, start, poleEnd int, length *big.Rat, up bool) (Pattern, bool) {
	first := poleEnd + 1
	limit := poleEnd + (poleEnd-start)/3
	half := new(big.Rat).Mul(length, patHalf)
	var p Pattern
	for i := first; i < len(bars) && i <= limit+1; i++ {
		bar := bars[i]
		if bar.gapBefore {
			return p, p.Continuation != nil
		}
		if l := p.Continuation; l != nil {
			upper, lower := l.Upper.PriceAt(bar.at), l.Lower.PriceAt(bar.at)
			if upper.Cmp(lower) > 0 {
				if (up && bar.close.Cmp(upper) > 0) || (!up && bar.close.Cmp(lower) < 0) {
					p.breakContinuation(bars[i:], upper, lower)
					return p, true
				}
				if bar.close.Cmp(upper) > 0 || bar.close.Cmp(lower) < 0 {
					return Pattern{}, false
				}
			}
		}
		if i > limit {
			break
		}
		retrace := new(big.Rat).Sub(bars[poleEnd].close, bar.low)
		if !up {
			retrace.Sub(bar.high, bars[poleEnd].close)
		}
		if retrace.Cmp(half) > 0 {
			return Pattern{}, false
		}
		if i == first {
			continue
		}
		kind, levels := continuationShape(bars[first:i+1], up)
		p = Pattern{}
		if kind != "" {
			levels.PoleLength = length
			p = Pattern{
				Kind: kind, Rule: PatternRule, State: PatForming, FormedAt: bar.end,
				FirstAt: bars[start].at, First: bars[start].close,
				MiddleAt: bars[poleEnd].at, Middle: bars[poleEnd].close,
				SecondAt: bar.at, Continuation: &levels,
			}
		}
		if i == len(bars)-1 {
			return p, p.Continuation != nil
		}
	}
	return Pattern{}, false
}

func continuationShape(bars []patBar, up bool) (string, ContinuationLevels) {
	a, b := bars[0], bars[len(bars)-1]
	l := ContinuationLevels{
		Upper: DiamondLine{{a.at, a.high}, {b.at, b.high}},
		Lower: DiamondLine{{a.at, a.low}, {b.at, b.low}},
		Up:    up,
	}
	if !a.at.Before(b.at) || a.high.Cmp(a.low) <= 0 || b.high.Cmp(b.low) <= 0 {
		return "", l
	}
	for _, bar := range bars[1 : len(bars)-1] {
		if bar.high.Cmp(l.Upper.PriceAt(bar.at)) > 0 || bar.low.Cmp(l.Lower.PriceAt(bar.at)) < 0 {
			return "", l
		}
	}
	upperMove := new(big.Rat).Sub(b.high, a.high)
	lowerMove := new(big.Rat).Sub(b.low, a.low)
	if upperMove.Cmp(lowerMove) == 0 && ((up && upperMove.Sign() < 0) || (!up && upperMove.Sign() > 0)) {
		return PatternFlag, l
	}
	if upperMove.Sign() < 0 && new(big.Rat).Add(upperMove, lowerMove).Sign() == 0 {
		return PatternPennant, l
	}
	return "", l
}

func (p *Pattern) breakContinuation(bars []patBar, upper, lower *big.Rat) {
	l, entry := p.Continuation, bars[0]
	p.BreakAt, p.StateAt, p.ConfirmedAt = entry.at, entry.at, entry.end
	p.BreakUp = l.Up
	l.Entry = entry.close
	l.MidpointStop = new(big.Rat).Mul(new(big.Rat).Add(upper, lower), patHalf)
	p.State, l.BoundaryStop = PatBrokenDown, upper
	l.Target = new(big.Rat).Sub(l.Entry, l.PoleLength)
	if l.Up {
		p.State, l.BoundaryStop = PatBrokenUp, lower
		l.Target.Add(l.Entry, l.PoleLength)
	}
	boundary := l.boundary()
	for _, bar := range bars[1:] {
		if bar.gapBefore {
			break
		}
		line := boundary.PriceAt(bar.at)
		if p.PullbackAt.IsZero() && bar.low.Cmp(line) <= 0 && bar.high.Cmp(line) >= 0 {
			p.PullbackAt = bar.at
		}
		if p.State == PatStopped || p.State == PatTargetReached {
			if !p.PullbackAt.IsZero() {
				break
			}
			continue
		}
		// Use the opposite boundary stop for the outcome; the midpoint
		// is an alternate stop. A simultaneous touch gives the stop priority.
		stopped, reached := bar.high.Cmp(l.BoundaryStop) >= 0, bar.low.Cmp(l.Target) <= 0
		if l.Up {
			stopped, reached = bar.low.Cmp(l.BoundaryStop) <= 0, bar.high.Cmp(l.Target) >= 0
		}
		switch {
		case stopped:
			p.State, p.StateAt = PatStopped, bar.at
		case reached:
			p.State, p.StateAt = PatTargetReached, bar.at
		}
	}
}
