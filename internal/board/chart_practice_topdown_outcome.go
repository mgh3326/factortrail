package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type topDownOutcome struct {
	Event                  practiceEvent
	EntryFilled            bool
	EntryPrice             string
	EntryAt                time.Time
	Target1Hit, Target2Hit bool
	StopHit, Ambiguous     bool
	R                      string
	exactR                 *big.Rat
}

func observeTopDown(row predictions.TopDownPracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) topDownOutcome {
	out := topDownOutcome{Event: practiceEvent{Key: "pending"}, R: "0.00"}
	start := practiceIndex(bars, row.TriggerAt)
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
	entryPlan, entryOK := exactPrice(row.Entry)
	stopPlan, stopOK := exactPrice(row.Stop)
	tp1, tp1OK := exactPrice(row.Target)
	tp2, tp2OK := exactPrice(row.Target2)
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
	continuation := predictions.PracticeRow{Market: row.Market, TF: row.TriggerTF}
	var entry, risk *big.Rat
	realized := new(big.Rat)
	firstTaken := false
	setR := func() {
		out.exactR = new(big.Rat).Set(realized)
		out.R = realized.FloatString(2)
	}
	for i := start + 1; i < len(bars) && i-start <= row.Deadline; i++ {
		bar := bars[i]
		if bar.End.After(cutoff) {
			break
		}
		open, openOK := exactPrice(bar.OpenS)
		high, highOK := exactPrice(bar.HighS)
		low, lowOK := exactPrice(bar.LowS)
		closePrice, closeOK := exactPrice(bar.CloseS)
		if !bar.Known || bar.Partial || bar.End.IsZero() || !practiceConsecutive(continuation, bars[i-1], bar) ||
			!openOK || !highOK || !lowOK || !closeOK {
			out.Event, out.R = practiceEvent{Key: "unavailable", At: bar.At}, ""
			out.exactR = nil
			return out
		}
		favorable, adverse := high, low
		if row.Direction == "bear" {
			favorable, adverse = low, high
		}
		atOpen := true
		if entry == nil {
			switch {
			case cmp(open, stopPlan) <= 0:
				// The stop invalidates the resting entry before the opening fill.
				out.Event, out.StopHit = practiceEvent{Key: "stopped", At: bar.At}, true
				setR()
				return out
			case cmp(open, entryPlan) <= 0:
				entry = open
			case cmp(adverse, entryPlan) <= 0:
				entry, atOpen = entryPlan, false
			default:
				if i-start == row.Deadline {
					out.Event = practiceEvent{Key: "not_entered", At: bar.At}
					setR()
					return out
				}
				continue
			}
			out.EntryFilled, out.EntryPrice, out.EntryAt = true, exactDecimal(entry), bar.At
			risk = new(big.Rat).Abs(new(big.Rat).Sub(entry, stopPlan))
			if risk.Sign() == 0 {
				out.Event, out.R = practiceEvent{Key: "unavailable", At: bar.At}, ""
				out.exactR = nil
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
				out.Event = practiceEvent{Key: "tp1_then_tp2", At: bar.At}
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
			out.Event = practiceEvent{Key: "stopped", At: bar.At}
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
				out.Event = practiceEvent{Key: "not_entered", At: bar.At}
			} else {
				remaining := multiple(closePrice)
				if firstTaken {
					remaining = half(remaining)
				}
				realized.Add(realized, remaining)
				out.Event = practiceEvent{Key: "deadline_exit", At: bar.At}
			}
			setR()
			return out
		}
	}
	return out
}

// topDownTrendState uses the newest two confirmed high and low pivots at the
// cutoff. Strictly higher highs and lows are up, strictly lower highs and lows
// are down, and ties, mixed structure or missing evidence are range.
func topDownTrendState(pivots []chartseries.Pivot, cutoff time.Time) string {
	highs := confirmedPivotPrices(pivots, "high", cutoff)
	lows := confirmedPivotPrices(pivots, "low", cutoff)
	if len(highs) < 2 || len(lows) < 2 {
		return "range"
	}
	highCmp, lowCmp := highs[0].Cmp(highs[1]), lows[0].Cmp(lows[1])
	if highCmp > 0 && lowCmp > 0 {
		return "up"
	}
	if highCmp < 0 && lowCmp < 0 {
		return "down"
	}
	return "range"
}

func confirmedPivotPrices(pivots []chartseries.Pivot, kind string, cutoff time.Time) []*big.Rat {
	var out []*big.Rat
	for i := len(pivots) - 1; i >= 0 && len(out) < 2; i-- {
		p := pivots[i]
		if p.Kind != kind || p.ConfirmedAt.IsZero() || p.ConfirmedAt.After(cutoff) || p.At.After(cutoff) {
			continue
		}
		price, ok := exactPrice(p.Price)
		if !ok {
			continue
		}
		out = append(out, price)
	}
	return out
}
