package topdown

import (
	"context"
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The round trip cost taken off every filled practice, as a share of the entry
// notional.
var roundTripCost = big.NewRat(1, 400)

// Evaluation is what a stored plan came to as of now. It is computed when read
// and never stored.
type Evaluation struct {
	// Outcome is what the bars did. It is zero when they could not be read or
	// the stored prices cannot be scored.
	Outcome Outcome
	// Event is pending, not_entered, stopped, tp1_then_stop, tp1_then_tp2,
	// deadline_exit or unknown, and Reason says why it is unknown.
	Event, Reason string
	// NetR is the realized multiple after the round trip cost, set only for a
	// plan that filled and has exited. RAfterCost writes it, or 0.00 for a plan
	// that ended without a fill, and is empty otherwise.
	NetR       *big.Rat
	RAfterCost string
}

// Evaluate reads a plan's bars, scores it with the board's rules and takes the
// round trip cost off a filled plan that has ended. Only Binance has bars.
func Evaluate(ctx context.Context, klines Klines, row predictions.TopDownPracticeRow, now time.Time) Evaluation {
	unknown := func(reason string) Evaluation { return Evaluation{Event: "unknown", Reason: reason} }
	if row.Market != "binance" {
		return unknown("no bar source for this market")
	}
	if klines == nil {
		return unknown("the Binance kline reader is not configured")
	}
	bars, err := Observation(ctx, klines, row, now)
	if err != nil {
		return unknown("Binance klines could not be read")
	}
	o := Observe(row, bars, now)
	out := Evaluation{Outcome: o, Event: o.Event.Key}
	switch o.Event.Key {
	case "unavailable":
		out.Event, out.Reason = "unknown", "a bar in the observation window is missing or incomplete"
		if o.Event.At.IsZero() {
			out.Reason = "the trigger bar is missing from the exchange's bars"
		} else if len(bars) > 0 && !o.Event.At.Before(bars[len(bars)-1].End) {
			out.Reason = "bars of the observation window are missing"
		}
	case "pending":
		if !ObservationEnd(row).After(now) {
			out.Event, out.Reason = "unknown", "bars of the observation window are missing"
		}
	case "not_entered", "stopped", "tp1_then_stop", "tp1_then_tp2", "deadline_exit":
		if !o.EntryFilled {
			out.RAfterCost = "0.00"
			break
		}
		entry, entryOK := ExactPrice(o.EntryPrice)
		stop, stopOK := ExactPrice(row.Stop)
		if !entryOK || !stopOK || o.ExactR == nil || entry.Cmp(stop) == 0 {
			return unknown("the stored prices cannot be scored")
		}
		risk := new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
		cost := new(big.Rat).Quo(new(big.Rat).Mul(entry, roundTripCost), risk)
		out.NetR = new(big.Rat).Sub(o.ExactR, cost)
		out.RAfterCost = out.NetR.FloatString(2)
	}
	return out
}
