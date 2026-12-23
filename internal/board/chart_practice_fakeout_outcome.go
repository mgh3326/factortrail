package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type fakeoutOutcome struct {
	Event         practiceEvent
	Entry, R      string
	Ambiguous     bool
	TP1           bool // TP1 was taken
	First, Second practiceHalfExit
}

func observeFakeout(row predictions.PracticeRow, bars []chartBar, cutoff time.Time) *fakeoutOutcome {
	out := &fakeoutOutcome{Event: practiceEvent{Key: "pending"}, R: "0.00"}
	start := practiceIndex(bars, row.CursorAt)
	if !row.CursorAt.Before(cutoff) {
		return out
	}
	if start < 0 || !bars[start].At.Equal(row.CursorAt) {
		out.Event.Key, out.R = "unavailable", ""
		return out
	}
	if bars[start].End.After(cutoff) {
		return out
	}
	plan := row.Fakeout
	if plan == nil {
		out.Event.Key, out.R = "unavailable", ""
		return out
	}
	boundary, boundaryOK := new(big.Rat).SetString(plan.Boundary.Price)
	stop, stopOK := exactPrice(row.Stop)
	tp1, tp1OK := exactPrice(row.Target)
	tp2, tp2OK := exactPrice(plan.Target2)
	if !boundaryOK || !stopOK || !tp1OK || (plan.Target2 != "" && !tp2OK) {
		out.Event.Key, out.R = "unavailable", ""
		return out
	}
	cmp := func(price, level *big.Rat) int { return fakeoutCompare(row.Direction, price, level) }
	var entry, risk *big.Rat
	sweep := row.Kind == predictions.PracticeLiquiditySweep
	if sweep {
		var ok bool
		entry, ok = exactPrice(plan.Entry)
		if !completedBar(bars[start], cutoff) || !ok || stop.Sign() <= 0 || tp1.Sign() <= 0 ||
			cmp(entry, stop) <= 0 || cmp(tp1, entry) <= 0 || tp2 != nil || row.Deadline < 1 ||
			(row.Direction != "bull" && row.Direction != "bear") {
			out.Event.Key, out.R = "unavailable", ""
			return out
		}
		out.Entry = exactDecimal(entry)
		risk = new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
	}
	realized := new(big.Rat)
	firstTaken := false
	// The saved deadline also bounds practiceHistory after the signal ages out.
	for i := start + 1; i < len(bars) && i-start <= row.Deadline; i++ {
		bar := bars[i]
		if bar.End.After(cutoff) {
			break
		}
		open, openOK := exactPrice(bar.OpenS)
		high, highOK := exactPrice(bar.HighS)
		low, lowOK := exactPrice(bar.LowS)
		closePrice, closeOK := exactPrice(bar.CloseS)
		if !bar.Known || bar.Partial || bar.End.IsZero() || !practiceConsecutive(row, bars[i-1], bar) ||
			!openOK || !highOK || !lowOK || !closeOK {
			out.Event, out.R = practiceEvent{Key: "unavailable", At: bar.At}, ""
			return out
		}
		favorable, adverse := high, low
		if row.Direction == "bear" {
			favorable, adverse = low, high
		}
		atOpen := true
		if entry == nil {
			switch {
			case plan.RetestBars == 0 || cmp(open, boundary) <= 0:
				entry = open
			case cmp(adverse, boundary) <= 0:
				entry, atOpen = boundary, false
			case i-start >= plan.RetestBars || i-start == row.Deadline:
				out.Event = practiceEvent{Key: "not_entered", At: bar.At}
				if i-start == row.Deadline {
					// A plan that never entered has no realized R.
					out.R = ""
				}
				return out
			default:
				continue
			}
			out.Entry = exactDecimal(entry)
			if cmp(entry, stop) <= 0 {
				// A gap through the stop fills and immediately exits at the same open.
				out.Event = practiceEvent{Key: "stopped", At: bar.At}
				return out
			}
			risk = new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
		}
		multiple := func(exit *big.Rat) *big.Rat {
			r := new(big.Rat).Quo(new(big.Rat).Sub(exit, entry), risk)
			if row.Direction == "bear" {
				r.Neg(r)
			}
			return r
		}
		exitHalf := func(exit *big.Rat) practiceHalfExit {
			halfR := multiple(exit)
			halfR.Quo(halfR, big.NewRat(2, 1))
			return practiceHalfExit{Price: exactDecimal(exit), R: halfR.FloatString(2)}
		}
		// At the open, executable targets precede any subsequent wick. A
		// stop already breached at the open likewise has a known ordering.
		takeTargets := func(reached *big.Rat, atOpen bool) bool {
			if !firstTaken && cmp(reached, tp1) >= 0 {
				exit := tp1
				if atOpen {
					exit = reached
				}
				realized.Quo(multiple(exit), big.NewRat(2, 1))
				out.R = realized.FloatString(2)
				if sweep {
					out.First = exitHalf(exit)
				}
				firstTaken, out.TP1 = true, true
			}
			if firstTaken && tp2 != nil && cmp(reached, tp2) >= 0 {
				exit := tp2
				if atOpen {
					exit = reached
				}
				second := new(big.Rat).Quo(multiple(exit), big.NewRat(2, 1))
				out.Event = practiceEvent{Key: "tp1_then_tp2", At: bar.At}
				out.R = realized.Add(realized, second).FloatString(2)
				return true
			}
			return false
		}
		if atOpen && takeTargets(open, true) {
			return out
		}
		if sweep && firstTaken {
			stop = entry
		}
		target := tp1
		if firstTaken {
			target = tp2
		}
		targetTouched := target != nil && cmp(favorable, target) >= 0
		if cmp(adverse, stop) <= 0 {
			out.Event = practiceEvent{Key: "stopped", At: bar.At}
			out.Ambiguous = targetTouched
			exit := stop
			if atOpen && cmp(open, stop) <= 0 {
				exit = open
				out.Ambiguous = false
			}
			loss := multiple(exit)
			if firstTaken {
				out.Event.Key = "tp1_then_stop"
				loss.Quo(loss, big.NewRat(2, 1))
			}
			if sweep {
				out.Second = exitHalf(exit)
				if !firstTaken {
					out.First = out.Second
				}
			}
			out.R = realized.Add(realized, loss).FloatString(2)
			return out
		}
		// On an intrabar retest fill only the close can prove a favorable
		// move happened after entry.
		if !atOpen {
			favorable = closePrice
		}
		alreadyTaken := firstTaken
		if takeTargets(favorable, false) {
			return out
		}
		if sweep && !alreadyTaken && firstTaken {
			hit, uncertain := breakEvenOnTargetBar(row.Direction, entry, adverse, closePrice, false)
			switch {
			case hit:
				out.Second = exitHalf(entry)
				out.Event = practiceEvent{Key: "tp1_then_stop", At: bar.At}
				return out
			case uncertain:
				out.Event = practiceEvent{Key: "unresolved", At: bar.At}
				return out
			}
		}
		if i-start == row.Deadline {
			remaining := multiple(closePrice)
			if firstTaken {
				remaining.Quo(remaining, big.NewRat(2, 1))
			}
			if sweep {
				out.Second = exitHalf(closePrice)
				if !firstTaken {
					out.First = out.Second
				}
			}
			out.R = realized.Add(realized, remaining).FloatString(2)
			out.Event = practiceEvent{Key: "deadline_exit", At: bar.At}
			return out
		}
		// For legacy fakeout plans the original stop stays in effect until the TP1 bar closes.
		if firstTaken && (plan.BreakEven || sweep) {
			stop = entry
		}
	}
	if practiceDeadlineClosed(row, bars[start], cutoff) {
		out.Event.Key, out.R = "unavailable", ""
	}
	return out
}
