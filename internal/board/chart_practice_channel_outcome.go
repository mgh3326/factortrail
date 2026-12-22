package board

import (
	"math/big"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type practiceChannelOutcome struct {
	Event                  practiceEvent
	Entry, Risk, Target, R string
	First, Second          practiceHalfExit
	Ambiguous              bool
}

type practiceHalfExit struct {
	Price, R string
}

// channelBoundsReadable reports whether every boundary the plan still
// reads is a positive price. Until T1 fills, both setups read far. Until
// entry, a fourth touch also reads near. After T1 only the fixed stop remains.
func channelBoundsReadable(kind, direction string, upper, lower *big.Rat, entered, t1 bool) bool {
	if t1 {
		return true
	}
	near, far := lower, upper
	if direction == "bear" {
		near, far = upper, lower
	}
	return far.Sign() > 0 && (entered || kind == predictions.PracticeChannelRetest || near.Sign() > 0)
}

func observePracticeChannel(row predictions.PracticeRow, bars []chartBar, cutoff time.Time) *practiceChannelOutcome {
	out := &practiceChannelOutcome{Event: practiceEvent{Key: "pending"}}
	start := practiceIndex(bars, row.CursorAt)
	if !row.CursorAt.Before(cutoff) {
		return out
	}
	if start < 0 || !bars[start].At.Equal(row.CursorAt) {
		out.Event.Key = "unavailable"
		return out
	}
	if bars[start].End.After(cutoff) {
		return out
	}
	plan := row.Channel
	if plan == nil || !bars[start].Known || bars[start].Partial || bars[start].End.IsZero() {
		out.Event.Key = "unavailable"
		return out
	}
	upper, upperOK := new(big.Rat).SetString(plan.Upper)
	lower, lowerOK := new(big.Rat).SetString(plan.Lower)
	slope, slopeOK := new(big.Rat).SetString(plan.Slope)
	if !upperOK || !lowerOK || !slopeOK || upper.Cmp(lower) <= 0 ||
		(row.Direction != "bull" && row.Direction != "bear") ||
		!channelBoundsReadable(row.Kind, row.Direction, upper, lower, false, false) {
		out.Event.Key = "unavailable"
		return out
	}
	ret := row.Kind == predictions.PracticeChannelRetest
	cmp := func(a, b *big.Rat) int { return fakeoutCompare(row.Direction, a, b) }
	width := new(big.Rat).Sub(upper, lower)
	var liquidity []*big.Rat
	for _, raw := range plan.Liquidity {
		if level, ok := exactPrice(raw); ok && level.Sign() > 0 {
			liquidity = append(liquidity, level)
		}
	}

	var entry, risk, stop, target, touchExtreme *big.Rat
	realized := new(big.Rat)
	exitHalf := func(price *big.Rat) practiceHalfExit {
		move := new(big.Rat).Sub(price, entry)
		if row.Direction == "bear" {
			move.Neg(move)
		}
		halfR := move.Quo(move, new(big.Rat).Mul(risk, big.NewRat(2, 1)))
		realized.Add(realized, halfR)
		out.R = realized.FloatString(2)
		return practiceHalfExit{Price: exactDecimal(price), R: halfR.FloatString(2)}
	}
	broken := false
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
			out.Event = practiceEvent{Key: "unavailable", At: bar.At}
			return out
		}
		upper.Add(upper, slope)
		lower.Add(lower, slope)
		if !channelBoundsReadable(row.Kind, row.Direction, upper, lower, entry != nil, out.First.Price != "") {
			out.Event = practiceEvent{Key: "unavailable", At: bar.At}
			return out
		}
		favorable, adverse, near, far := high, low, lower, upper
		if row.Direction == "bear" {
			favorable, adverse, near, far = low, high, upper, lower
		}
		intrabarEntry := false
		if entry == nil {
			switch {
			case ret && !broken:
				// The breakout must close before a later candle can retest.
				broken = cmp(closePrice, far) > 0
			case ret && cmp(open, far) >= 0 && cmp(adverse, far) <= 0 && cmp(favorable, far) >= 0:
				entry, risk, intrabarEntry = new(big.Rat).Set(far), width, cmp(open, far) != 0
				// The open precedes the retest and can consume a level.
				for _, level := range liquidity {
					if cmp(level, open) > 0 && (target == nil || cmp(level, target) < 0) {
						target = level
					}
				}
				if target == nil {
					out.Event = practiceEvent{Key: "channel_no_target", At: bar.At}
					return out
				}
			case ret && cmp(open, far) < 0:
				// A gap to the inside did not trade the retest from outside.
				out.Event = practiceEvent{Key: "not_entered", At: bar.At}
				return out
			case !ret:
				if touchExtreme == nil && cmp(adverse, near) <= 0 && cmp(favorable, near) >= 0 {
					touchExtreme = adverse
				}
				if touchExtreme != nil && cmp(adverse, touchExtreme) < 0 {
					touchExtreme = adverse
				}
				if touchExtreme != nil && cmp(closePrice, touchExtreme) > 0 && cmp(closePrice, near) > 0 && cmp(closePrice, far) < 0 {
					entry, stop = closePrice, touchExtreme
					risk = new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
					// T1 follows the other boundary after entry, not the close of this bar.
				}
			}
			if entry == nil {
				if ret {
					liquidity = slices.DeleteFunc(liquidity, func(level *big.Rat) bool { return cmp(favorable, level) >= 0 })
				}
				if i-start == row.Deadline {
					out.Event = practiceEvent{Key: "not_entered", At: bar.At}
				}
				continue
			}
			out.Entry, out.Risk = exactDecimal(entry), exactDecimal(risk)
			if !ret {
				out.Target = exactDecimal(far)
				if i-start == row.Deadline {
					out.Event = practiceEvent{Key: "channel_hold", At: bar.At}
				}
				continue
			}
		}

		if !ret {
			target = far
		}
		// If the entry and target were both touched after the open, an
		// earlier target touch may already have consumed the level.
		if intrabarEntry && cmp(favorable, target) >= 0 {
			out.Event = practiceEvent{Key: "unresolved", At: bar.At}
			return out
		}
		if out.First.Price == "" {
			out.Target = exactDecimal(target)
		}
		targetAtOpen := cmp(open, target) >= 0
		targetTouched := out.First.Price == "" && cmp(favorable, target) >= 0
		if out.First.Price == "" && !ret && cmp(adverse, stop) <= 0 && (!targetAtOpen || cmp(open, stop) <= 0) {
			exit := stop
			if cmp(open, stop) <= 0 {
				exit = open
			}
			out.Ambiguous = targetTouched && cmp(open, stop) > 0
			out.First, out.Second = exitHalf(exit), exitHalf(exit)
			out.Event = practiceEvent{Key: "stopped", At: bar.At}
			return out
		}
		if out.First.Price != "" {
			if cmp(adverse, entry) <= 0 {
				exit := entry
				if cmp(open, entry) <= 0 {
					exit = open
				}
				out.Second = exitHalf(exit)
				out.Event = practiceEvent{Key: "tp1_then_stop", At: bar.At}
				return out
			}
		} else if targetTouched {
			exit := target
			if targetAtOpen {
				exit = open
			}
			out.First = exitHalf(exit)
			hit, uncertain := breakEvenOnTargetBar(row.Direction, entry, adverse, closePrice, targetAtOpen)
			switch {
			case cmp(exit, entry) <= 0:
				// A moving target can fill beyond the new stop at activation.
				out.Second = exitHalf(exit)
			case hit:
				out.Second = exitHalf(entry)
			case uncertain:
				out.Event = practiceEvent{Key: "unresolved", At: bar.At}
				return out
			}
			if out.Second.Price != "" {
				out.Event = practiceEvent{Key: "tp1_then_stop", At: bar.At}
				return out
			}
		} else if ret && cmp(closePrice, far) < 0 {
			out.First, out.Second = exitHalf(closePrice), exitHalf(closePrice)
			out.Event = practiceEvent{Key: "stopped", At: bar.At}
			return out
		}
		if i-start == row.Deadline {
			out.Event = practiceEvent{Key: "channel_hold", At: bar.At}
		}
	}
	if out.Event.Key == "pending" && practiceDeadlineClosed(row, bars[start], cutoff) {
		out.Event.Key = "unavailable"
	}
	return out
}

// breakEvenOnTargetBar uses the known opening and closing order before
// attributing an adverse wick to a stop that was activated during the bar.
func breakEvenOnTargetBar(direction string, entry, adverse, closePrice *big.Rat, targetAtOpen bool) (hit, uncertain bool) {
	touched := fakeoutCompare(direction, adverse, entry) <= 0
	hit = fakeoutCompare(direction, closePrice, entry) <= 0 || (targetAtOpen && touched)
	return hit, touched && !hit
}
