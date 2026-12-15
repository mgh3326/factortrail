package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceDoubleResults struct {
	Break, Retest practiceDoubleTrade
}

type practiceDoubleTrade struct {
	Fill, Exit practiceEvent
	Entry, R   string
	minHit     bool
}

// observePracticeDouble compares the two entries independently using the same
// neckline, stop and targets. Manual anchors must precede the saved cursor.
func observePracticeDouble(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool, neck *big.Rat, levels chartseries.DoublePriceLevels) (practiceDoubleResults, practiceEvent) {
	var result practiceDoubleResults
	start, n, event := practiceWindow(row, bars, cutoff, onDemand)
	if event.Key != "" {
		return result, event
	}
	short := row.Direction == "bear"
	cmp := func(a, b *big.Rat) int {
		if short {
			return b.Cmp(a)
		}
		return a.Cmp(b)
	}
	breakout := -1
	var last chartBar
	for i := start + 1; i <= start+n; i++ {
		bar := bars[i]
		last = bar
		open, oOK := exactPrice(bar.OpenS)
		high, hOK := exactPrice(bar.HighS)
		low, lOK := exactPrice(bar.LowS)
		closePrice, cOK := exactPrice(bar.CloseS)
		if !bar.Known || bar.Partial || !practiceConsecutive(row, bars[i-1], bar) || !oOK || !hOK || !lOK || !cOK {
			return result, practiceEvent{"unavailable", bar.At}
		}
		if breakout < 0 {
			if cmp(closePrice, neck) > 0 {
				breakout = i
			}
			continue
		}

		favorable, adverse := high, low
		if short {
			favorable, adverse = low, high
		}
		if i == breakout+1 {
			result.Break.enter(bar.At, open)
		}
		limitBar := false
		if result.Retest.Fill.Key == "" {
			switch {
			case cmp(adverse, neck) < 0:
				result.Retest.enter(bar.At, neck)
				limitBar = cmp(open, neck) > 0
			case i == breakout+chartseries.DoubleRetestBars:
				result.Retest.Fill = practiceEvent{"retest_unfilled", bar.At}
			}
		}
		result.Break.walk(bar.At, open, favorable, adverse, closePrice, levels, cmp, false)
		result.Retest.walk(bar.At, open, favorable, adverse, closePrice, levels, cmp, limitBar)
		if result.Break.Exit.Key != "" && (result.Retest.Exit.Key != "" || result.Retest.Fill.Key == "retest_unfilled") {
			return result, practiceEvent{"evaluated", bar.At}
		}
	}
	if n == row.Deadline {
		closePrice, _ := exactPrice(last.CloseS)
		for _, trade := range []*practiceDoubleTrade{&result.Break, &result.Retest} {
			if trade.Fill.Key == "filled" && trade.Exit.Key == "" {
				trade.close("deadline_exit", last.At, closePrice, levels, cmp)
			}
		}
		if result.Break.Fill.Key == "" {
			result.Break.Fill = practiceEvent{"break_unfilled", last.At}
		}
		if result.Retest.Fill.Key == "" {
			result.Retest.Fill = practiceEvent{"retest_unfilled", last.At}
		}
		return result, practiceEvent{"deadline_exit", last.At}
	}
	return result, practiceEvent{Key: "pending"}
}

func (t *practiceDoubleTrade) enter(at time.Time, price *big.Rat) {
	t.Fill, t.Entry = practiceEvent{"filled", at}, exactDecimal(price)
}

func (t *practiceDoubleTrade) close(key string, at time.Time, price *big.Rat, levels chartseries.DoublePriceLevels, cmp func(*big.Rat, *big.Rat) int) {
	entry, _ := exactPrice(t.Entry)
	t.Exit = practiceEvent{key, at}
	if cmp(entry, levels.Stop) <= 0 {
		t.Exit.Key = "unresolved"
		return
	}
	risk := new(big.Rat).Sub(entry, levels.Stop)
	reward := new(big.Rat).Sub(price, entry)
	if t.minHit {
		reward.Add(reward, new(big.Rat).Sub(levels.MinTarget, entry))
		reward.Quo(reward, big.NewRat(2, 1))
	}
	t.R = exactDecimal(reward.Quo(reward, risk))
}

func (t *practiceDoubleTrade) walk(at time.Time, open, favorable, adverse, last *big.Rat, levels chartseries.DoublePriceLevels, cmp func(*big.Rat, *big.Rat) int, limitBar bool) {
	if t.Fill.Key != "filled" || t.Exit.Key != "" {
		return
	}
	entry, _ := exactPrice(t.Entry)
	walk := func(favorableFirst bool) practiceDoubleTrade {
		state := *t
		up := func(price *big.Rat) {
			if state.Exit.Key != "" {
				return
			}
			if cmp(price, levels.MinTarget) >= 0 {
				state.minHit = true
			}
			if cmp(price, levels.MaxTarget) >= 0 {
				state.close("max_target", at, levels.MaxTarget, levels, cmp)
			}
		}
		down := func(price *big.Rat, gap bool) {
			stop := levels.Stop
			key := "stopped"
			if state.minHit {
				stop, key = entry, "break_even"
			}
			if state.Exit.Key == "" && cmp(price, stop) <= 0 {
				if gap {
					stop = price
				}
				state.close(key, at, stop, levels, cmp)
			}
		}
		if limitBar {
			// When the favorable extreme came first the order was still
			// resting. After the adverse extreme only the close is known.
			if favorableFirst {
				down(adverse, false)
				up(last)
			} else {
				down(adverse, false)
				up(favorable)
				down(last, false)
			}
			return state
		}
		down(open, true)
		up(open)
		if favorableFirst {
			up(favorable)
			down(adverse, false)
		} else {
			down(adverse, false)
			up(favorable)
		}
		up(last)
		down(last, false)
		return state
	}
	a, b := walk(true), walk(false)
	if a != b {
		t.Exit = practiceEvent{"unresolved", at}
		return
	}
	*t = a
}
