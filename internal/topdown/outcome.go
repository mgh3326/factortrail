package topdown

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Event is one observation and the open time of the bar it happened on. At is
// zero when no bar is involved.
type Event struct {
	Key string
	At  time.Time
}

// Outcome is what the bars after the trigger did to a stored plan. It is read
// at view time and never stored. R is the realized multiple of the initial
// risk before costs; ExactR is its exact value once any part has exited.
type Outcome struct {
	Event                  Event
	EntryFilled            bool
	EntryPrice             string
	EntryAt                time.Time
	Target1Hit, Target2Hit bool
	StopHit, Ambiguous     bool
	R                      string
	ExactR                 *big.Rat
}

// Observe scores row over bars as of cutoff. Event.Key is pending, not_entered,
// stopped, tp1_then_stop, tp1_then_tp2, deadline_exit or unavailable.
func Observe(row predictions.TopDownPracticeRow, bars []Bar, cutoff time.Time) Outcome {
	out := Outcome{Event: Event{Key: "pending"}, R: "0.00"}
	start := BarIndex(bars, row.TriggerAt)
	if !row.TriggerAt.Before(cutoff) {
		return out
	}
	if start < 0 || !bars[start].At.Equal(row.TriggerAt) {
		out.Event.Key, out.R = "unavailable", ""
		return out
	}
	if bars[start].End.After(cutoff) {
		return out
	}
	entryPlan, entryOK := ExactPrice(row.Entry)
	stopPlan, stopOK := ExactPrice(row.Stop)
	tp1, tp1OK := ExactPrice(row.Target)
	tp2, tp2OK := ExactPrice(row.Target2)
	if row.Direction != "bull" && row.Direction != "bear" || row.Deadline < 1 ||
		!entryOK || !stopOK || !tp1OK || (row.Target2 != "" && !tp2OK) {
		out.Event.Key, out.R = "unavailable", ""
		return out
	}
	cmp := func(price, ref *big.Rat) int {
		if row.Direction == "bear" {
			return ref.Cmp(price)
		}
		return price.Cmp(ref)
	}
	var entry, risk *big.Rat
	realized := new(big.Rat)
	firstTaken := false
	setR := func() {
		out.ExactR = new(big.Rat).Set(realized)
		out.R = realized.FloatString(2)
	}
	next := bars[start].End
	for i := start + 1; i < len(bars) && i-start <= row.Deadline; i++ {
		bar := bars[i]
		if bar.End.After(cutoff) {
			break
		}
		open, openOK := ExactPrice(bar.OpenS)
		high, highOK := ExactPrice(bar.HighS)
		low, lowOK := ExactPrice(bar.LowS)
		closePrice, closeOK := ExactPrice(bar.CloseS)
		if !bar.Known || bar.Partial || bar.End.IsZero() || !Consecutive(row.Market, row.TriggerTF, bars[i-1], bar) ||
			!openOK || !highOK || !lowOK || !closeOK {
			out.Event, out.R = Event{Key: "unavailable", At: bar.At}, ""
			out.ExactR = nil
			return out
		}
		next = bar.End
		favorable, adverse := high, low
		if row.Direction == "bear" {
			favorable, adverse = low, high
		}
		atOpen := true
		if entry == nil {
			switch {
			case cmp(open, stopPlan) <= 0:
				// The stop invalidates the resting entry before the opening fill.
				out.Event, out.StopHit = Event{Key: "stopped", At: bar.At}, true
				setR()
				return out
			case cmp(open, entryPlan) <= 0:
				entry = open
			case cmp(adverse, entryPlan) <= 0:
				entry, atOpen = entryPlan, false
			default:
				if i-start == row.Deadline {
					out.Event = Event{Key: "not_entered", At: bar.At}
					setR()
					return out
				}
				continue
			}
			out.EntryFilled, out.EntryPrice, out.EntryAt = true, ExactDecimal(entry), bar.At
			risk = new(big.Rat).Abs(new(big.Rat).Sub(entry, stopPlan))
			if risk.Sign() == 0 {
				out.Event, out.R = Event{Key: "unavailable", At: bar.At}, ""
				out.ExactR = nil
				return out
			}
		}
		multiple := func(exit *big.Rat) *big.Rat {
			r := new(big.Rat).Quo(new(big.Rat).Sub(exit, entry), risk)
			if row.Direction == "bear" {
				r.Neg(r)
			}
			return r
		}
		half := func(r *big.Rat) *big.Rat { return new(big.Rat).Quo(r, big.NewRat(2, 1)) }
		// At an open beyond a resting target, the executable price is the open.
		// Inside a bar the resting limit price is the conservative fill.
		takeTargets := func(reached *big.Rat, atOpen bool) bool {
			if !firstTaken && cmp(reached, tp1) >= 0 {
				exit := tp1
				if atOpen {
					exit = reached
				}
				realized.Add(realized, half(multiple(exit)))
				firstTaken, out.Target1Hit = true, true
				setR()
			}
			if firstTaken && tp2 != nil && cmp(reached, tp2) >= 0 {
				exit := tp2
				if atOpen {
					exit = reached
				}
				realized.Add(realized, half(multiple(exit)))
				out.Target2Hit = true
				out.Event = Event{Key: "tp1_then_tp2", At: bar.At}
				setR()
				return true
			}
			return false
		}
		if atOpen && takeTargets(open, true) {
			return out
		}
		activeTarget := tp1
		if firstTaken {
			activeTarget = tp2
		}
		targetTouched := activeTarget != nil && cmp(favorable, activeTarget) >= 0
		stop := stopPlan
		if firstTaken {
			stop = entry
		}
		if cmp(adverse, stop) <= 0 {
			out.Event = Event{Key: "stopped", At: bar.At}
			out.StopHit = true
			out.Ambiguous = targetTouched
			exit := stop
			if atOpen && cmp(open, stop) <= 0 {
				exit = open
				out.Ambiguous = false
			}
			loss := multiple(exit)
			if firstTaken {
				out.Event.Key = "tp1_then_stop"
				loss = half(loss)
			}
			realized.Add(realized, loss)
			setR()
			return out
		}
		// On an intrabar limit fill, only the close proves favorable movement
		// after entry; a wick may have happened before the fill.
		if !atOpen {
			favorable = closePrice
		}
		if takeTargets(favorable, false) {
			return out
		}
		if i-start == row.Deadline {
			if entry == nil {
				out.Event = Event{Key: "not_entered", At: bar.At}
			} else {
				remaining := multiple(closePrice)
				if firstTaken {
					remaining = half(remaining)
				}
				realized.Add(realized, remaining)
				out.Event = Event{Key: "deadline_exit", At: bar.At}
			}
			setR()
			return out
		}
	}
	if step := Step(row.Market, row.TriggerTF); step > 0 && !ObservationEnd(row).After(cutoff) {
		out.Event, out.R, out.ExactR = Event{Key: "unavailable", At: next}, "", nil
	}
	return out
}
