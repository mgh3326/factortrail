package board

import (
	"math/big"
	"slices"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/topdown"
)

const (
	// Board defaults: use the last 120 bars, retaining up to 12 swings per
	// side. Equal swings span at most 0.1% of their lowest price.
	liquidityLookback   = 120
	liquiditySwingLimit = 12
)

type liquiditySwing struct {
	price     *big.Rat
	confirmed time.Time
	index     int
	breached  bool
	touched   bool
}

type liquidityLevel struct {
	price       *big.Rat
	from        time.Time
	high, equal bool
	touched     bool
}

func (l liquidityLevel) label() string {
	if l.high {
		if l.equal {
			return "동일 고점"
		}
		return "스윙 고점"
	}
	if l.equal {
		return "동일 저점"
	}
	return "스윙 저점"
}

type liquiditySweep struct {
	at                  time.Time
	level               liquidityLevel
	entry, stop, target *big.Rat
}

func (s liquiditySweep) direction() string {
	if s.level.high {
		return "bear"
	}
	return "bull"
}

type liquidityScan struct {
	levels []liquidityLevel
	sweeps []liquiditySweep
}

// liquidityLevels groups from the outermost swing inward, keeping the full
// price span within tolerance. A nearby, previously breached swing can count
// toward equality when a fresh outer swing confirms.
func liquidityLevels(swings []liquiditySwing, high bool) []liquidityLevel {
	if len(swings) == 0 {
		return nil
	}
	ordered := slices.Clone(swings)
	slices.SortStableFunc(ordered, func(a, b liquiditySwing) int {
		cmp := a.price.Cmp(b.price)
		if cmp == 0 {
			return b.confirmed.Compare(a.confirmed)
		}
		if high {
			return -cmp
		}
		return cmp
	})
	var levels []liquidityLevel
	for i := 0; i < len(ordered); {
		outer := ordered[i]
		i++
		if outer.breached {
			continue
		}
		level := liquidityLevel{price: outer.price, from: outer.confirmed, high: high, touched: outer.touched}
		for i < len(ordered) {
			inner := ordered[i]
			low, upper := outer.price, inner.price
			if high {
				low, upper = upper, low
			}
			span := new(big.Rat).Sub(upper, low)
			if span.Mul(span, big.NewRat(1000, 1)).Cmp(low) > 0 {
				break
			}
			level.equal = true
			if inner.confirmed.After(level.from) {
				level.from = inner.confirmed
			}
			i++
		}
		levels = append(levels, level)
	}
	return levels
}

// scanLiquidity uses pivots known at each candle's open. A breach retires a
// level even when the candle closes outside and no sweep is marked.
func scanLiquidity(market, tf string, bars []chartBar, pivots []chartseries.Pivot, now time.Time) liquidityScan {
	pivots = slices.Clone(pivots)
	slices.SortStableFunc(pivots, func(a, b chartseries.Pivot) int { return a.ConfirmedAt.Compare(b.ConfirmedAt) })
	var highs, lows []liquiditySwing
	firstCovered := 0
	advance := func(at time.Time, index int) {
		expired := func(s liquiditySwing) bool { return s.index < index-liquidityLookback }
		highs, lows = slices.DeleteFunc(highs, expired), slices.DeleteFunc(lows, expired)
		for len(pivots) > 0 && !pivots[0].ConfirmedAt.After(at) {
			p := pivots[0]
			pivots = pivots[1:]
			price, ok := exactPrice(p.Price)
			if !ok || price.Sign() <= 0 || p.ConfirmedAt.IsZero() {
				continue
			}
			pivotIndex := sort.Search(len(bars), func(i int) bool { return !bars[i].At.Before(p.At) })
			if pivotIndex == len(bars) || !bars[pivotIndex].At.Equal(p.At) || pivotIndex < max(firstCovered, index-liquidityLookback) {
				continue
			}
			swing := liquiditySwing{price: price, confirmed: p.ConfirmedAt, index: pivotIndex}
			switch p.Kind {
			case "high":
				highs = append(highs, swing)
				highs = highs[max(0, len(highs)-liquiditySwingLimit):]
			case "low":
				lows = append(lows, swing)
				lows = lows[max(0, len(lows)-liquiditySwingLimit):]
			}
		}
	}
	var out liquidityScan
	last := -1
	for i, bar := range bars {
		if bar.End.After(now) || !bar.At.Before(now) {
			break
		}
		last = i
		if i > 0 && !topdown.Consecutive(market, tf, bars[i-1], bar) && !bar.NoTradeGap {
			highs, lows, firstCovered = nil, nil, i
		}
		high, highOK := exactPrice(bar.HighS)
		low, lowOK := exactPrice(bar.LowS)
		closePrice, closeOK := exactPrice(bar.CloseS)
		if !completedBar(bar, now) || !highOK || !lowOK || !closeOK ||
			low.Sign() <= 0 || low.Cmp(closePrice) > 0 || high.Cmp(closePrice) < 0 {
			// A partial candle can prove a breach but cannot prove that
			// other levels survived. Restart from fully covered swings.
			highs, lows, firstCovered = nil, nil, i+1
			continue
		}
		advance(bar.At, i)
		upper, lower := liquidityLevels(highs, true), liquidityLevels(lows, false)
		if sweep, ok := liquidityReclaim(bar.At, lower, upper, low, high, closePrice, "bull"); ok {
			out.sweeps = append(out.sweeps, sweep)
		}
		if sweep, ok := liquidityReclaim(bar.At, upper, lower, high, low, closePrice, "bear"); ok {
			out.sweeps = append(out.sweeps, sweep)
		}
		for i := range highs {
			cmp := high.Cmp(highs[i].price)
			highs[i].breached = highs[i].breached || cmp > 0
			highs[i].touched = highs[i].touched || cmp >= 0
		}
		for i := range lows {
			cmp := low.Cmp(lows[i].price)
			lows[i].breached = lows[i].breached || cmp < 0
			lows[i].touched = lows[i].touched || cmp <= 0
		}
	}
	if last >= 0 {
		advance(bars[last].End, last+1)
		out.levels = append(liquidityLevels(highs, true), liquidityLevels(lows, false)...)
	}
	return out
}

// A candle can sweep several levels on one side. The outermost reclaimed
// level identifies the signal for that side. A target touched before entry
// (including on the signal candle) is skipped.
func liquidityReclaim(at time.Time, levels, opposite []liquidityLevel, wick, otherWick, closePrice *big.Rat, direction string) (liquiditySweep, bool) {
	cmp := func(a, b *big.Rat) int { return fakeoutCompare(direction, a, b) }
	for _, level := range levels {
		if cmp(wick, level.price) >= 0 || cmp(closePrice, level.price) <= 0 {
			continue
		}
		sweep := liquiditySweep{at: at, level: level, entry: closePrice, stop: wick}
		for _, target := range opposite {
			if !target.touched && cmp(target.price, otherWick) > 0 && (sweep.target == nil || cmp(target.price, sweep.target) < 0) {
				sweep.target = target.price
			}
		}
		return sweep, true
	}
	return liquiditySweep{}, false
}
