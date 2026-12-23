// Package zonev1 evaluates the fixed long hourly zone rule.
package zonev1

import (
	"fmt"
	"math/big"
)

const (
	Version = "zone-fvg-1h-long-v1"
	// LifeSeconds is how long a zone lives after its confirmation.
	LifeSeconds = life

	minute               = 60
	hour                 = 60 * minute
	life                 = 48 * hour
	pivotRadius          = 2
	anchorLookback       = 48
	quarter              = 4
	half                 = 2
	secondTargetMultiple = 2
	percent              = 100
)

// The thresholds and the fee a reader of the records shows.
const (
	// MinStopPercent and MinReward are the two conditions of eligibility: the
	// stop distance in percent of the average, and the reward-to-risk.
	MinStopPercent = 2
	MinReward      = 2
	// FeeDenominator gives the fee of one side: 1/1000 of what is traded.
	FeeDenominator = 1000
)

// Why a zone is not eligible.
const (
	ReasonStopTooSmall       = "stop_too_small"
	ReasonTargetNotAboveZone = "target_not_above_zone"
	ReasonRewardTooSmall     = "reward_too_small"
)

// Bar is a closed candle whose open time is in Unix seconds. Prices are
// treated as read-only. Callers may construct them with big.Rat.SetString.
type Bar struct {
	At                     int64
	Open, High, Low, Close *big.Rat
}

func validate(bars []Bar, step int64) error {
	for i, bar := range bars {
		if bar.At%step != 0 || i > 0 && bar.At <= bars[i-1].At {
			return fmt.Errorf("bar %d: unaligned or non-increasing open time", i)
		}
		for _, p := range []*big.Rat{bar.Open, bar.High, bar.Low, bar.Close} {
			if p == nil || p.Sign() <= 0 {
				return fmt.Errorf("bar %d: price must be positive", i)
			}
		}
		if bar.High.Cmp(bar.Low) < 0 {
			return fmt.Errorf("bar %d: high below low", i)
		}
	}
	return nil
}

// Plan contains the fixed prices and risk of a zone.
type Plan struct {
	FormedOpen, ConfirmedAt                            int64
	Top, Mid, Bottom, Stop, Average, Risk, StopPercent *big.Rat
}

// Zone is constructed by Detect. Its prices are independent of the input bars.
type Zone struct {
	plan          Plan
	formationHigh *big.Rat
}

// Plan returns a copy of the zone's fixed values.
func (z Zone) Plan() Plan {
	p := z.plan
	for _, price := range []**big.Rat{&p.Top, &p.Mid, &p.Bottom, &p.Stop, &p.Average, &p.Risk, &p.StopPercent} {
		*price = copyRat(*price)
	}
	return p
}

// Detect finds zones in a run of closed hourly bars, in formation order.
func Detect(hours []Bar) ([]Zone, error) {
	if err := validate(hours, hour); err != nil {
		return nil, err
	}
	var zones []Zone
	runStart := 0
	for i := 0; i+2 < len(hours); i++ {
		b1, b2, b3 := hours[i], hours[i+1], hours[i+2]
		if i > 0 && b1.At-hours[i-1].At != hour {
			runStart = i
		}
		if b2.At-b1.At != hour || b3.At-b2.At != hour || b1.High.Cmp(b3.Low) >= 0 {
			continue
		}
		anchor := i
		for j := i - 1; j >= max(runStart+pivotRadius, i-anchorLookback); j-- {
			if pivotLow(hours, j) {
				anchor = j
				break
			}
		}
		stop := hours[anchor].Low
		for _, bar := range hours[anchor+1 : i+3] {
			stop = minRat(stop, bar.Low)
		}
		zones = append(zones, newZone(b3.At, b3.Low, b1.High, stop, b3.High))
	}
	return zones, nil
}

// newZone derives a zone's prices from its two edges and its stop.
func newZone(formedOpen int64, top, bottom, stop, formationHigh *big.Rat) Zone {
	p := Plan{FormedOpen: formedOpen, ConfirmedAt: formedOpen + hour, Top: copyRat(top), Bottom: copyRat(bottom), Stop: copyRat(stop)}
	p.Mid = scale(add(p.Top, p.Bottom), 1, half)
	p.Average = add(scale(add(p.Top, p.Mid), 1, quarter), scale(p.Bottom, 1, half))
	p.Risk = sub(p.Average, p.Stop)
	p.StopPercent = quo(scale(p.Risk, percent, 1), p.Average)
	return Zone{plan: p, formationHigh: copyRat(formationHigh)}
}

// Restore rebuilds a zone that Detect found earlier, from the prices kept for it
// and the high of the hour that formed it (the bar that opens at formedOpen).
func Restore(formedOpen int64, top, bottom, stop, formationHigh *big.Rat) (Zone, error) {
	if formedOpen%hour != 0 {
		return Zone{}, fmt.Errorf("unaligned formation hour")
	}
	for _, p := range []*big.Rat{top, bottom, stop, formationHigh} {
		if p == nil || p.Sign() <= 0 {
			return Zone{}, fmt.Errorf("price must be positive")
		}
	}
	if top.Cmp(bottom) <= 0 || stop.Cmp(bottom) > 0 {
		return Zone{}, fmt.Errorf("prices are not those of a zone")
	}
	return newZone(formedOpen, top, bottom, stop, formationHigh), nil
}

func pivotLow(bars []Bar, i int) bool {
	for j := i - pivotRadius; j <= i+pivotRadius; j++ {
		if j != i && bars[i].Low.Cmp(bars[j].Low) >= 0 {
			return false
		}
	}
	return true
}

// Touch holds the running target and eligibility. With no TouchOpen, these
// are provisional estimates (including when the life has expired unfilled).
type Touch struct {
	TouchOpen  *int64
	T1, Reward *big.Rat
	Eligible   bool
	Reason     string
}

// Values evaluates the zone at the end of the supplied closed-hour prefix.
// Hours before confirmation and after the zone's life do not affect T1.
func (z Zone) Values(hours []Bar) (Touch, error) {
	if z.formationHigh == nil {
		return Touch{}, fmt.Errorf("zone must come from Detect")
	}
	if err := validate(hours, hour); err != nil {
		return Touch{}, err
	}
	t := Touch{T1: z.formationHigh}
	for _, bar := range hours {
		if bar.At < z.plan.ConfirmedAt {
			continue
		}
		if bar.At >= z.plan.ConfirmedAt+life {
			break
		}
		if bar.Low.Cmp(z.plan.Top) <= 0 {
			t.TouchOpen = new(int64)
			*t.TouchOpen = bar.At
			break
		}
		t.T1 = maxRat(t.T1, bar.High)
	}
	t.T1 = copyRat(t.T1)
	t.Reward = quo(sub(t.T1, z.plan.Average), z.plan.Risk)
	switch {
	case z.plan.StopPercent.Cmp(big.NewRat(MinStopPercent, 1)) < 0:
		t.Reason = ReasonStopTooSmall
	case t.T1.Cmp(z.plan.Top) <= 0:
		t.Reason = ReasonTargetNotAboveZone
	case t.Reward.Cmp(big.NewRat(MinReward, 1)) < 0:
		t.Reason = ReasonRewardTooSmall
	default:
		t.Eligible = true
	}
	return t, nil
}

func copyRat(r *big.Rat) *big.Rat               { return new(big.Rat).Set(r) }
func add(a, b *big.Rat) *big.Rat                { return new(big.Rat).Add(a, b) }
func sub(a, b *big.Rat) *big.Rat                { return new(big.Rat).Sub(a, b) }
func mul(a, b *big.Rat) *big.Rat                { return new(big.Rat).Mul(a, b) }
func quo(a, b *big.Rat) *big.Rat                { return new(big.Rat).Quo(a, b) }
func scale(a *big.Rat, num, den int64) *big.Rat { return mul(a, big.NewRat(num, den)) }

func minRat(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) <= 0 {
		return a
	}
	return b
}
func maxRat(a, b *big.Rat) *big.Rat {
	if a.Cmp(b) >= 0 {
		return a
	}
	return b
}
