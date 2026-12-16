package chartseries

import (
	"math/big"
	"time"
)

const (
	DiamondExitOpen        = "open"
	DiamondExitHalfOpen    = "half_open"
	DiamondExitAtEntry     = "runner_stopped"
	DiamondExitTargetTwo   = "second_target"
	DiamondExitInvalidRisk = "invalid_risk"
)

// DiamondExit reports realized R against the full initial risk. An open
// runner contributes no unrealized P/L. An ambiguous exit retains only fills
// known to have occurred.
type DiamondExit struct {
	State string
	At    time.Time
	R     *big.Rat
}

func (e DiamondExit) Done() bool {
	return e.State != DiamondExitOpen && e.State != DiamondExitHalfOpen
}

// DiamondTrade compares two exits for the same breakout and original stop.
type DiamondTrade struct {
	Full, Half                 DiamondExit
	entry, stop, first, second *big.Rat
	risk                       *big.Rat
	long                       bool
}

func NewDiamondTrade(entry, stop, height *big.Rat, long bool) DiamondTrade {
	first, second := DiamondTargets(entry, height, long)
	trade := DiamondTrade{entry: entry, stop: stop, first: first, second: second, long: long}
	trade.risk = trade.move(stop)
	trade.risk.Neg(trade.risk)
	state := DiamondExitOpen
	if trade.risk.Sign() <= 0 {
		state = DiamondExitInvalidRisk
	}
	trade.Full.State, trade.Half.State = state, state
	return trade
}

func DiamondTargets(entry, height *big.Rat, long bool) (first, second *big.Rat) {
	delta := new(big.Rat).Set(height)
	if !long {
		delta.Neg(delta)
	}
	first = new(big.Rat).Add(entry, delta)
	return first, new(big.Rat).Add(first, delta)
}

func (t *DiamondTrade) move(price *big.Rat) *big.Rat {
	move := new(big.Rat).Sub(price, t.entry)
	if !t.long {
		move.Neg(move)
	}
	return move
}

func (t *DiamondTrade) r(price *big.Rat, half bool) *big.Rat {
	r := t.move(price)
	if half {
		r.Mul(r, patHalf)
	}
	return r.Quo(r, t.risk)
}

// Observe consumes one closed bar strictly after entry, in chronological order.
func (t *DiamondTrade) Observe(at time.Time, open, high, low, close *big.Rat) {
	if t.Half.Done() {
		return
	}
	compare := func(a, b *big.Rat) int {
		if t.long {
			return a.Cmp(b)
		}
		return b.Cmp(a)
	}
	favorable, adverse := high, low
	if !t.long {
		favorable, adverse = low, high
	}
	hitSecond := compare(favorable, t.second) >= 0
	hitEntry := compare(adverse, t.entry) <= 0
	startsWithRunner := t.Half.State == DiamondExitHalfOpen
	if !startsWithRunner {
		switch {
		case open != nil && compare(open, t.stop) <= 0:
			t.Full = DiamondExit{PatStopped, at, t.r(open, false)}
			t.Half = t.Full
			return
		case open != nil && compare(open, t.first) >= 0:
			t.Full = DiamondExit{PatTargetReached, at, t.r(open, false)}
			t.Half = DiamondExit{DiamondExitHalfOpen, at, t.r(open, true)}
			startsWithRunner = true
		default:
			stopped := compare(adverse, t.stop) <= 0
			reached := compare(favorable, t.first) >= 0
			switch {
			case stopped && reached:
				t.Full = DiamondExit{State: PatAmbiguous, At: at}
				t.Half = t.Full
				return
			case stopped:
				t.Full = DiamondExit{PatStopped, at, t.r(t.stop, false)}
				t.Half = t.Full
				return
			case reached:
				t.Full = DiamondExit{PatTargetReached, at, t.r(t.first, false)}
				t.Half = DiamondExit{DiamondExitHalfOpen, at, t.r(t.first, true)}
			default:
				return
			}
		}
	}
	finish := func(state string, price *big.Rat) {
		t.Half.State, t.Half.At = state, at
		t.Half.R = new(big.Rat).Add(t.Half.R, t.r(price, true))
	}
	switch {
	case startsWithRunner && open != nil && compare(open, t.entry) <= 0:
		finish(DiamondExitAtEntry, open)
	case startsWithRunner && open != nil && compare(open, t.second) >= 0:
		finish(DiamondExitTargetTwo, open)
	case hitEntry && hitSecond:
		t.Half.State, t.Half.At = PatAmbiguous, at
	case hitSecond:
		finish(DiamondExitTargetTwo, t.second)
	case hitEntry:
		// If T1 was hit inside the bar, the adverse wick might precede
		// activation. A close through entry proves a subsequent crossing.
		if startsWithRunner || compare(close, t.entry) <= 0 {
			finish(DiamondExitAtEntry, t.entry)
		} else {
			t.Half.State, t.Half.At = PatAmbiguous, at
		}
	}
}

const (
	DiamondVolumeSequence = "expansion_heavy_contraction_dry_breakout_spike"
	DiamondVolumeHeavy    = "expansion_heavy_no_breakout_spike"
	DiamondVolumeSpike    = "breakout_spike_without_contraction_dry"
	DiamondVolumeOther    = "no_contraction_dry_or_breakout_spike"
	DiamondVolumeUnknown  = "volume_unknown"
	DiamondVolumePending  = "volume_pending_breakout"
)

// The later apex ends expansion. Post-apex bars through the bar before
// breakout form the contraction sample. The breakout has its own sample.
func diamondVolume(bars []patBar, first, apex, breakout int) string {
	for _, bar := range bars[first : breakout+1] {
		if bar.vol == nil {
			return DiamondVolumeUnknown
		}
	}
	mean := func(sample []patBar) *big.Rat {
		total := new(big.Rat)
		for _, bar := range sample {
			total.Add(total, bar.vol)
		}
		return total.Quo(total, big.NewRat(int64(len(sample)), 1))
	}
	return DiamondVolumeLabel(mean(bars[first:apex+1]), mean(bars[apex+1:breakout]), bars[breakout].vol)
}

// DiamondVolumeLabel classifies the two phase means and the breakout volume.
func DiamondVolumeLabel(expansion, contraction, breakout *big.Rat) string {
	if expansion == nil || contraction == nil || breakout == nil {
		return DiamondVolumeUnknown
	}
	heavy, spike := expansion.Cmp(contraction) > 0, breakout.Cmp(contraction) > 0
	switch {
	case heavy && spike:
		return DiamondVolumeSequence
	case heavy:
		return DiamondVolumeHeavy
	case spike:
		return DiamondVolumeSpike
	default:
		return DiamondVolumeOther
	}
}
