package board

import (
	"fmt"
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

type practiceLadderProgress struct {
	practiceLadderOutcome
	Unfilled         []practiceLadderFill
	Cancelled        []practiceLadderFill
	FilledPercent    int
	RemainingPercent string
	LiveStop         string
	TookHalf         bool
	Final            bool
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
	start, n, event := practiceWindow(row, bars, cutoff, onDemand)
	if event.Key != "" || n == 0 && !practiceDeadlineClosed(row, bars[start], cutoff) {
		return nil
	}
	progress := observePracticeLadderProgress(row, bars, cutoff)
	if progress == nil {
		return nil
	}
	return &progress.practiceLadderOutcome
}

// observePracticeLadderProgress scores only candles closed by cutoff, even
// when bars includes a later replay window.
func observePracticeLadderProgress(row predictions.PracticeRow, bars []chartBar, cutoff time.Time) *practiceLadderProgress {
	g, t1, valid := practiceLevels(row)
	if !valid || row.Deadline < 1 {
		return nil
	}
	start, n, event := practiceWindow(row, bars, cutoff, true)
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
	t2, ok := exactPrice(row.LadderTarget2)
	if !ok || t2.Sign() <= 0 || g.compare(t2, t1) <= 0 {
		t2 = nil
	}

	out := &practiceLadderProgress{}
	out.Result = practiceEvent{Key: "pending"}
	// Entry weights are whole percentages. Exit quantities use half-percent units
	// so taking half of a 25% fill keeps the exact 12.5% quantity.
	total, remaining := 0, 0
	cost, average, totalR := new(big.Rat), new(big.Rat), new(big.Rat)
	stop := g.Stop
	atT1 := false
	defer func() {
		out.FilledPercent = total
		out.RemainingPercent = exactDecimal(big.NewRat(int64(remaining), 2))
		out.TookHalf = atT1
		out.Final = out.Result.Key != "pending" && out.Result.Key != "unavailable"
		if !out.Final {
			out.LiveStop = exactDecimal(stop)
		}
		openLevels := &out.Unfilled
		if out.TookHalf || out.Final {
			openLevels = &out.Cancelled
		}
		for _, level := range levels[len(out.Fills):] {
			*openLevels = append(*openLevels, practiceLadderFill{Level: level.key, Price: exactDecimal(level.price), Percent: level.percent})
		}
	}()
	if event.Key != "" {
		out.Result = event
		return out
	}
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

	applyTargets := func(price *big.Rat, at time.Time) bool {
		if !atT1 && g.compare(price, t1) >= 0 {
			if total == 0 {
				out.Result = practiceEvent{"target_first", at}
				return true
			}
			exit("ladder_t1", at, t1, total)
			atT1 = true
			stop = average
		}
		if atT1 && t2 != nil && g.compare(price, t2) >= 0 {
			exit("ladder_t2", at, t2, remaining)
			return true
		}
		return false
	}

	for i := start + 1; i <= start+n; i++ {
		bar := bars[i]
		open, oOK := new(big.Rat).SetString(bar.OpenS)
		high, hOK := new(big.Rat).SetString(bar.HighS)
		low, lOK := new(big.Rat).SetString(bar.LowS)
		closePrice, cOK := new(big.Rat).SetString(bar.CloseS)
		if !practiceConsecutive(row, bars[i-1], bar) || !bar.Known || bar.Partial || !oOK || !hOK || !lOK || !cOK {
			out.Result = practiceEvent{"unavailable", bar.At}
			return out
		}
		adverse, favorable := low, high
		if !g.Bull {
			adverse, favorable = high, low
		}
		// The open has a known position before either wick. A gapped stop
		// exits held quantity at the open and invalidates unfilled orders.
		if g.compare(open, stop) <= 0 {
			stopKey := "stopped"
			if atT1 && open.Cmp(stop) == 0 {
				stopKey = "break_even"
			}
			exit(stopKey, bar.At, open, remaining)
			return out
		}
		if applyTargets(open, bar.At) {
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
		// Once the open is handled, the adverse sweep wins against targets
		// whose order within the candle is unknown.
		if g.compare(adverse, stop) <= 0 {
			stopKey := "stopped"
			if atT1 {
				stopKey = "break_even"
			}
			exit(stopKey, bar.At, stop, remaining)
			return out
		}
		wasAtT1 := atT1
		if applyTargets(favorable, bar.At) {
			return out
		}
		// A favorable wick that reaches T1 moves the stop to the average. The
		// close is the last event, so a close at or beyond the average exits
		// the rest at break even in this candle. T2 wins when the wick reaches it.
		if !wasAtT1 && atT1 && g.compare(closePrice, average) <= 0 {
			exit("break_even", bar.At, average, remaining)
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
	out.Result = practiceEvent{Key: "pending"}
	if practiceDeadlineClosed(row, bars[start], cutoff) {
		out.Result.Key = "unavailable"
	}
	return out
}

type jPracticeLadderLevel struct {
	Price  string `json:"price"`
	Label  string `json:"label"`
	Filled bool   `json:"filled"`
}

func (d *chartData) addPracticeLadder(record practiceRecord) {
	add := func(levels []practiceLadderFill, filled bool) {
		for _, level := range levels {
			label := fmt.Sprintf("%s #%d · %d%%", record.KindText, record.ID, level.Percent)
			if filled {
				label += " 체결"
			}
			d.PracticeLadder = append(d.PracticeLadder, jPracticeLadderLevel{
				Price: level.Price, Label: label, Filled: filled,
			})
		}
	}
	add(record.Ladder.Fills, true)
	add(record.Ladder.Unfilled, false)
}
