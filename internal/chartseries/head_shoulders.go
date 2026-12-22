package chartseries

import (
	"math/big"
	"sort"
)

// HeadAndShouldersLevels holds the sloped neckline and price levels for either
// direction. Target is measured from the breakout close and is nil before entry.
// Stops are expressed at the swing prices, like the diamond stops.
type HeadAndShouldersLevels struct {
	Neckline               DiamondLine
	Height, Target         *big.Rat
	ShoulderStop, HeadStop *big.Rat
}

var patShoulderTolerance = big.NewRat(15, 100)

func headAndShouldersPatterns(bars []patBar, extremes, troughs []patPivot, up bool) []Pattern {
	kind, trend := PatternHeadAndShoulders, 1
	if up {
		kind, trend = PatternInverseHeadAndShoulders, -1
	}
	var out []Pattern
	for i := 2; i+2 < len(extremes); i++ {
		left, head, right := extremes[i], extremes[i+1], extremes[i+2]
		if left.idx >= head.idx || head.idx >= right.idx ||
			head.price.Cmp(left.price) != trend || head.price.Cmp(right.price) != trend {
			continue
		}
		a, extremeConfirmed := diamondTrend(extremes, left.idx)
		b, troughConfirmed := diamondTrend(troughs, left.idx)
		if a != trend || b != trend {
			continue
		}
		start := sort.Search(len(troughs), func(i int) bool { return troughs[i].idx > left.idx })
		end := sort.Search(len(troughs), func(i int) bool { return troughs[i].idx >= right.idx })
		n1, ok1 := extremePivot(troughs[start:end], left.idx, head.idx, !up)
		n2, ok2 := extremePivot(troughs[start:end], head.idx, right.idx, !up)
		if !ok1 || !ok2 {
			continue
		}
		neck := DiamondLine{
			{n1.at, new(big.Rat).Set(n1.price)},
			{n2.at, new(big.Rat).Set(n2.price)},
		}
		// Both shoulders must be strictly on the head's side of the neckline
		// at their own times; a shoulder on or beyond the line is rejected.
		if left.price.Cmp(neck.PriceAt(left.at)) != trend || right.price.Cmp(neck.PriceAt(right.at)) != trend {
			continue
		}
		height := new(big.Rat).Sub(head.price, neck.PriceAt(head.at))
		if height.Sign() != trend {
			continue
		}
		height.Abs(height)
		gap := new(big.Rat).Sub(left.price, right.price)
		if gap.Abs(gap).Cmp(new(big.Rat).Mul(height, patShoulderTolerance)) > 0 {
			continue
		}
		formed := latestTime(extremeConfirmed, troughConfirmed)
		for _, pivot := range []patPivot{left, n1, head, n2, right} {
			formed = latestTime(formed, pivot.confirmed)
		}
		p := Pattern{
			Kind: kind, Rule: PatternRule, State: PatForming, FormedAt: formed,
			FirstAt: left.at, MiddleAt: head.at, SecondAt: right.at,
			First: left.price, Middle: head.price, Second: right.price,
			HeadAndShoulders: &HeadAndShouldersLevels{
				Neckline: neck, Height: height,
				ShoulderStop: new(big.Rat).Set(right.price), HeadStop: new(big.Rat).Set(head.price),
			},
		}
		p.walkHeadAndShoulders(bars[right.idx+1:], up)
		out = append(out, p)
	}
	return out
}

func (p *Pattern) walkHeadAndShoulders(bars []patBar, up bool) {
	l := p.HeadAndShoulders
	direction, broken := -1, PatBrokenDown
	if up {
		direction, broken = 1, PatBrokenUp
	}
	for _, bar := range bars {
		if bar.end.Before(p.FormedAt) {
			continue
		}
		neck := l.Neckline.PriceAt(bar.at)
		if p.BreakAt.IsZero() {
			if bar.close.Cmp(neck) != direction {
				continue
			}
			p.BreakAt, p.StateAt, p.ConfirmedAt = bar.at, bar.at, bar.end
			p.State, p.BreakUp = broken, up
			l.Target = new(big.Rat).Sub(bar.close, l.Height)
			if up {
				l.Target.Add(bar.close, l.Height)
			}
			continue // the breakout bar's wicks precede entry at the close
		}
		if p.PullbackAt.IsZero() && bar.low.Cmp(neck) <= 0 && bar.high.Cmp(neck) >= 0 {
			p.PullbackAt = bar.at
		}
		if p.State != broken {
			if !p.PullbackAt.IsZero() {
				return
			}
			continue
		}
		// Use the head stop for the outcome. If both levels are touched,
		// prefer the stop because the intrabar order is unknown.
		stopped, reached := bar.high.Cmp(l.HeadStop) >= 0, bar.low.Cmp(l.Target) <= 0
		if up {
			stopped, reached = bar.low.Cmp(l.HeadStop) <= 0, bar.high.Cmp(l.Target) >= 0
		}
		switch {
		case stopped:
			p.State, p.StateAt = PatStopped, bar.at
		case reached:
			p.State, p.StateAt = PatTargetReached, bar.at
		}
	}
}
