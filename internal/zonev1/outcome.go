package zonev1

import (
	"fmt"
	"math/big"
)

const (
	Waiting    = "waiting"
	Open       = "open"
	Closed     = "closed"
	Unfilled   = "unfilled"
	GapMinutes = "gap_minutes"
)

// How a closed position ended.
const (
	ExitStopped    = "stopped"
	ExitBreakeven  = "t1_be"
	ExitTarget2    = "t1_t2"
	ExitT1Expiry   = "t1_expiry"
	ExitExpiryOpen = "expiry_open"
)

// Why a fill or an exit happened.
const (
	ExecutionRung      = "rung"
	ExecutionTarget1   = "target1"
	ExecutionStop      = "stop"
	ExecutionBreakeven = "breakeven"
	ExecutionTarget2   = "target2"
	ExecutionExpiry    = "expiry"
)

// RungShares are the shares of the planned position bought at the top, the
// middle and the bottom of a zone.
func RungShares() [3]*big.Rat {
	return [3]*big.Rat{big.NewRat(1, quarter), big.NewRat(1, quarter), big.NewRat(1, half)}
}

// Execution records a fill or exit. At is the minute's open in Unix seconds.
// Weight is a fraction of the entire planned position.
type Execution struct {
	At            int64
	Price, Weight *big.Rat
	Reason        string
}

// Outcome is the position's state and executions as of a cutoff.
// GrossR and NetR are available for closed and unfilled outcomes.
type Outcome struct {
	State, Exit  string
	Fills, Exits []Execution
	GrossR, NetR *big.Rat
}

// Resolve replays closed minutes through asOf (Unix seconds). Supply the
// zone's touch values from the closed hours known at that cutoff. Eligibility
// is informational: the replay also describes trades that fail the filters.
func (z Zone) Resolve(t Touch, minutes []Bar, asOf int64) (Outcome, error) {
	if z.formationHigh == nil || t.T1 == nil || t.T1.Sign() <= 0 {
		return Outcome{}, fmt.Errorf("Resolve requires a zone and its target")
	}
	if err := validate(minutes, minute); err != nil {
		return Outcome{}, err
	}

	p := z.plan
	end := p.ConfirmedAt + life
	expected := p.ConfirmedAt
	levels := [...]*big.Rat{p.Top, p.Mid, p.Bottom}
	weights := RungShares()
	var filled [len(levels)]bool
	held, paid := new(big.Rat), new(big.Rat)
	var breakeven, target2 *big.Rat
	o := Outcome{State: Waiting}
	for _, bar := range minutes {
		if bar.At < p.ConfirmedAt {
			continue
		}
		if bar.At >= end || bar.At > asOf-minute {
			break
		}
		if bar.At != expected {
			o.State = GapMinutes
			return o, nil
		}
		expected += minute
		stopHit := bar.Low.Cmp(p.Stop) <= 0
		t1Now := breakeven == nil && held.Sign() > 0 && !stopHit && bar.High.Cmp(t.T1) >= 0
		switch {
		case t1Now:
			breakeven = quo(paid, held)
			target2 = add(breakeven, scale(sub(t.T1, breakeven), secondTargetMultiple, 1))
			held = scale(held, 1, half)
			o.recordExit(bar.At, maxRat(t.T1, bar.Open), held, ExecutionTarget1)
		case breakeven == nil:
			for i, level := range levels {
				if !filled[i] && bar.Low.Cmp(level) <= 0 {
					price := minRat(level, bar.Open)
					o.Fills = append(o.Fills, Execution{bar.At, copyRat(price), copyRat(weights[i]), ExecutionRung})
					held.Add(held, weights[i])
					paid.Add(paid, mul(price, weights[i]))
					filled[i] = true
				}
			}
			if stopHit {
				o.recordExit(bar.At, minRat(p.Stop, bar.Open), held, ExecutionStop)
				return o.finish(ExitStopped, paid, p.Risk), nil
			}
		}
		if breakeven != nil {
			switch {
			case bar.Low.Cmp(breakeven) <= 0:
				price := breakeven
				if !t1Now {
					price = minRat(price, bar.Open)
				}
				o.recordExit(bar.At, price, held, ExecutionBreakeven)
				return o.finish(ExitBreakeven, paid, p.Risk), nil
			case bar.High.Cmp(target2) >= 0:
				price := target2
				if !t1Now {
					price = maxRat(price, bar.Open)
				}
				o.recordExit(bar.At, price, held, ExecutionTarget2)
				return o.finish(ExitTarget2, paid, p.Risk), nil
			}
		}
		if expected == end {
			if held.Sign() == 0 {
				return Outcome{State: Unfilled, GrossR: new(big.Rat), NetR: new(big.Rat)}, nil
			}
			o.recordExit(bar.At, bar.Close, held, ExecutionExpiry)
			if breakeven != nil {
				return o.finish(ExitT1Expiry, paid, p.Risk), nil
			}
			return o.finish(ExitExpiryOpen, paid, p.Risk), nil
		}
	}
	switch {
	case expected <= asOf-minute:
		o.State = GapMinutes
	case held.Sign() > 0:
		o.State = Open
	}
	return o, nil
}

func (o *Outcome) recordExit(at int64, price, weight *big.Rat, reason string) {
	o.Exits = append(o.Exits, Execution{at, copyRat(price), copyRat(weight), reason})
}

func (o Outcome) finish(exit string, paid, risk *big.Rat) Outcome {
	received := new(big.Rat)
	for _, e := range o.Exits {
		received.Add(received, mul(e.Price, e.Weight))
	}
	gross := sub(received, paid)
	fees := scale(add(received, paid), 1, FeeDenominator)
	o.State, o.Exit = Closed, exit
	o.GrossR, o.NetR = quo(gross, risk), quo(sub(gross, fees), risk)
	return o
}
