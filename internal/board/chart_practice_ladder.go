package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceLadderFill struct {
	Level, Price string
	Percent      int
	At           time.Time
}

type practiceLadderLeg struct {
	Exit              practiceEvent
	Price, R, Percent string
}

type practiceLadderOutcome struct {
	Fills      []practiceLadderFill
	Legs       []practiceLadderLeg
	Result     practiceEvent
	Average, R string
}

func (f practiceLadderFill) Event() practiceEventView {
	return practiceEventText(practiceEvent{f.Level, f.At})
}

func (l practiceLadderLeg) Event() practiceEventView {
	return practiceEventText(l.Exit)
}

func (l practiceLadderOutcome) Event() practiceEventView {
	return practiceEventText(l.Result)
}

func practiceUsesLadder(kind string) bool {
	return kind == "order_block" || kind == "fvg"
}

func observePracticeLadder(row predictions.PracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) *practiceLadderOutcome {
	g, t1, valid := practiceLevels(row)
	if !valid || row.Deadline < 1 {
		return nil
	}
	start, n, event := practiceWindow(row, bars, cutoff, onDemand)
	if event.Key != "" || n == 0 {
		return nil
	}

	near, far := g.Top, g.Bottom
	nearKey, farKey := "touched_top", "touched_bottom"
	if !g.Bull {
		near, far = far, near
		nearKey, farKey = farKey, nearKey
	}
	levels := [...]struct {
		key     string
		price   *big.Rat
		percent int
	}{{nearKey, near, 25}, {"touched_mid", g.Mid, 25}, {farKey, far, 50}}
	t2, ok := exactPrice(row.RRTarget)
	if !ok || t2.Sign() <= 0 || g.compare(t2, t1) <= 0 {
		t2 = nil
	}

	out := &practiceLadderOutcome{Result: practiceEvent{Key: "pending"}}
	// Entry weights are whole percentages. Exit quantities use half-percent units
	// so taking half of a 25% fill keeps the exact 12.5% quantity.
	total, remaining := 0, 0
	cost, average, totalR := new(big.Rat), new(big.Rat), new(big.Rat)
	stop := g.Stop
	atT1 := false
	exit := func(key string, at time.Time, price *big.Rat, percent int) {
		out.Result = practiceEvent{key, at}
		if percent == 0 {
			return
		}
		reward := new(big.Rat).Sub(price, average)
		risk := new(big.Rat).Sub(average, g.Stop)
		// Signed reward and initial risk use the same direction. Each leg contributes
		// its share of the filled position's original risk to overall R.
		r := reward.Quo(reward, risk)
		r.Mul(r, big.NewRat(int64(percent), int64(total*2)))
		totalR.Add(totalR, r)
		out.R = exactDecimal(totalR)
		out.Legs = append(out.Legs, practiceLadderLeg{
			Exit: out.Result, Price: exactDecimal(price), R: exactDecimal(r),
			Percent: exactDecimal(big.NewRat(int64(percent), 2)),
		})
		remaining -= percent
	}

	for i := start + 1; i <= start+n; i++ {
		bar := bars[i]
		open, oOK := exactPrice(bar.OpenS)
		high, hOK := exactPrice(bar.HighS)
		low, lOK := exactPrice(bar.LowS)
		closePrice, cOK := exactPrice(bar.CloseS)
		if !practiceConsecutive(row, bars[i-1], bar) || !bar.Known || bar.Partial || !oOK || !hOK || !lOK || !cOK {
			out.Result = practiceEvent{"unavailable", bar.At}
			return out
		}
		adverse, favorable := low, high
		if !g.Bull {
			adverse, favorable = high, low
		}
		stopKey := "stopped"
		if atT1 {
			stopKey = "break_even"
		}
		// An open at or past the stop invalidates unfilled orders before any sweep.
		if g.compare(open, stop) <= 0 {
			exit(stopKey, bar.At, stop, remaining)
			return out
		}
		if !atT1 {
			for _, level := range levels[len(out.Fills):] {
				if g.compare(adverse, level.price) > 0 {
					break
				}
				out.Fills = append(out.Fills, practiceLadderFill{level.key, exactDecimal(level.price), level.percent, bar.At})
				total += level.percent
				cost.Add(cost, new(big.Rat).Mul(level.price, big.NewRat(int64(level.percent), 1)))
			}
			if total > 0 {
				average.Quo(cost, big.NewRat(int64(total), 1))
				out.Average = exactDecimal(average)
				remaining = total * 2
			}
		}
		// The adverse sweep takes priority over any target on the same bar.
		if g.compare(adverse, stop) <= 0 {
			exit(stopKey, bar.At, stop, remaining)
			return out
		}
		if !atT1 && g.compare(favorable, t1) >= 0 {
			if total == 0 {
				out.Result = practiceEvent{"target_first", bar.At}
				return out
			}
			exit("ladder_t1", bar.At, t1, total)
			atT1 = true
			stop = average // Active on the next bar; the adverse sweep already ran.
		}
		if atT1 && t2 != nil && g.compare(favorable, t2) >= 0 {
			exit("ladder_t2", bar.At, t2, remaining)
			return out
		}
		if i == start+row.Deadline {
			if remaining == 0 {
				out.Result = practiceEvent{"not_entered", bar.At}
			} else {
				exit("deadline_exit", bar.At, closePrice, remaining)
			}
			return out
		}
	}
	if atT1 {
		out.Result = practiceEvent{Key: "pending"}
	}
	return out
}
