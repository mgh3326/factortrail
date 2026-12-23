package board

import (
	"context"
	"math/big"
	"time"
)

const fvgRule = "fvg-v1"

type fvgState int

const (
	fvgUntouched fvgState = iota
	fvgTouchedTop
	fvgTouchedMid
	fvgTouchedBottom
	fvgClosedThrough
	fvgStopped
	fvgInvertedRetest
	fvgStateCount
)

var fvgStateKeys = [fvgStateCount]string{
	"untouched", "touched_top", "touched_mid", "touched_bottom",
	"closed_through", "stopped", "inverted_retest",
}

// The detector orders touches by depth from the approach side. Convert that
// order to the price position used by the chart keys and labels.
func fvgPriceState(state fvgState, bull bool) fvgState {
	if !bull {
		switch state {
		case fvgTouchedTop:
			return fvgTouchedBottom
		case fvgTouchedBottom:
			return fvgTouchedTop
		}
	}
	return state
}

type fvgBar struct {
	obBar
	OpenAt, CloseAt time.Time
	Follows         bool // consecutive with the previous slot under the series rules
}

type fairValueGap struct {
	Bull                       bool
	From, Confirmed, StopAt    time.Time
	Bottom, Mid, Top, Stop, T1 *big.Rat
	WidthPct                   *big.Rat // fraction of mid
	State                      fvgState
	First                      [fvgStateCount]time.Time // contact times are bar opens
}

func fairValueGapsV1(bars []fvgBar, pivots []obPivot) []fairValueGap {
	return fairValueGapsV1Context(context.Background(), bars, pivots)
}

func fairValueGapsV1Context(ctx context.Context, bars []fvgBar, pivots []obPivot) []fairValueGap {
	var gaps []fairValueGap
	for i := 0; i+2 < len(bars); i++ {
		if ctx.Err() != nil {
			return nil
		}
		a, b, c := bars[i], bars[i+1], bars[i+2]
		if !a.OK || !b.OK || !c.OK || !a.Closed || !b.Closed || !c.Closed || !b.Follows || !c.Follows {
			continue
		}
		gap := fairValueGap{From: a.OpenAt, Confirmed: c.CloseAt}
		switch {
		case a.High.Cmp(c.Low) < 0:
			gap.Bull, gap.Bottom, gap.Top = true, a.High, c.Low
		case c.High.Cmp(a.Low) < 0:
			gap.Bottom, gap.Top = c.High, a.Low
		default:
			continue
		}
		gap.Mid = new(big.Rat).Add(gap.Bottom, gap.Top)
		gap.Mid.Quo(gap.Mid, big.NewRat(2, 1))
		if gap.Mid.Sign() != 0 {
			gap.WidthPct = new(big.Rat).Sub(gap.Top, gap.Bottom)
			gap.WidthPct.Quo(gap.WidthPct, gap.Mid)
		}
		gap.Stop, gap.StopAt = fvgStop(bars, pivots, i, gap)
		gap.T1 = fvgImpulseTarget(gap, bars[i:])
		gap.First[fvgUntouched] = gap.Confirmed
		gap.walk(ctx, bars[i+3:])
		if ctx.Err() != nil {
			return nil
		}
		gaps = append(gaps, gap)
	}
	return gaps
}

// fvgImpulseTarget uses the formation extreme and its consecutive extension
// before the first stall or retest. The replay chart supplies only visible bars.
func fvgImpulseTarget(g fairValueGap, bars []fvgBar) *big.Rat {
	extreme := func(b fvgBar) *big.Rat {
		if g.Bull {
			return b.High
		}
		return b.Low
	}
	target := extreme(bars[0])
	for _, bar := range bars[1:3] {
		if price := extreme(bar); g.compare(price, target) > 0 {
			target = price
		}
	}
	near := g.Top
	if !g.Bull {
		near = g.Bottom
	}
	previous := bars[2]
	for _, bar := range bars[3:] {
		if !bar.OK || !bar.Closed || !bar.Follows || g.compare(g.wick(bar), near) <= 0 {
			break
		}
		price := extreme(bar)
		switch g.compare(price, target) {
		case -1:
			return target
		case 0:
			// A flat extreme can still extend the impulse through improving range and close.
			if g.compare(g.wick(bar), g.wick(previous)) <= 0 || g.compare(bar.Close, previous.Close) <= 0 {
				return target
			}
		case 1:
			target = price
		}
		previous = bar
	}
	return target
}

// compare orders prices from the near edge toward the far edge in both directions.
func (g fairValueGap) compare(a, b *big.Rat) int {
	if g.Bull {
		return a.Cmp(b)
	}
	return b.Cmp(a)
}

func (g fairValueGap) wick(b fvgBar) *big.Rat {
	if g.Bull {
		return b.Low
	}
	return b.High
}

func fvgStop(bars []fvgBar, pivots []obPivot, slot int, gap fairValueGap) (*big.Rat, time.Time) {
	start := -1
	for _, p := range pivots {
		if p.High != gap.Bull && p.Idx >= max(0, slot-48) && p.Idx <= slot &&
			!p.Confirmed.IsZero() && p.Confirmed.Before(gap.Confirmed) {
			start = max(start, p.Idx)
		}
	}
	if start < 0 {
		start = slot
	}
	stop, at := gap.wick(bars[slot]), bars[slot].OpenAt
	for _, b := range bars[start : slot+3] {
		if wick := gap.wick(b); b.Closed && wick != nil && gap.compare(wick, stop) < 0 {
			stop, at = wick, b.OpenAt
		}
	}
	return stop, at
}

func (g *fairValueGap) walk(ctx context.Context, bars []fvgBar) {
	near, far := g.Top, g.Bottom
	if !g.Bull {
		near, far = g.Bottom, g.Top
	}
	for _, b := range bars {
		if ctx.Err() != nil {
			return
		}
		if !b.Closed || !b.OK || !b.CloseAt.After(g.Confirmed) {
			continue
		}
		reached := func(level *big.Rat) bool { return g.compare(g.wick(b), level) <= 0 }
		through := g.compare(b.Close, far) < 0
		// Check the previously recorded close before recording this bar's events.
		opposite := b.High
		if !g.Bull {
			opposite = b.Low
		}
		retest := through && !g.First[fvgClosedThrough].IsZero() && g.compare(opposite, far) >= 0
		events := [...]bool{false, reached(near), reached(g.Mid), reached(far), through, reached(g.Stop), retest}
		for state := fvgTouchedTop; state < fvgStateCount; state++ {
			if events[state] && g.First[state].IsZero() {
				g.First[state] = b.OpenAt
				g.State = max(g.State, state)
			}
		}
		if g.State == fvgInvertedRetest && !g.First[fvgStopped].IsZero() {
			break
		}
	}
}
