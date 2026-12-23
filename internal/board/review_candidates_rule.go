package board

import (
	"math/big"
	"sort"
	"time"
)

const (
	reviewRule     = "review-v1"
	reviewSweepLag = 24 * time.Hour
)

type reviewWindow struct{ From, To time.Time }

func (w reviewWindow) contains(at time.Time) bool {
	return !at.IsZero() && !at.Before(w.From) && !at.After(w.To)
}

type reviewZone struct {
	Kind, State string
	Bull        bool
	Bottom, Top *big.Rat
	Touch       time.Time
}

type reviewCandidate struct {
	reviewZone
	Sweep liquiditySweep
}

// combineReviewCandidates pairs a detector's first zone touch with each
// qualifying sweep. The liquidity detector supplies sweeps in bar-open order.
func combineReviewCandidates(window reviewWindow, gaps []fairValueGap, blocks []orderBlock, sweeps []liquiditySweep) []reviewCandidate {
	var out []reviewCandidate
	match := func(zone reviewZone) {
		if !window.contains(zone.Touch) {
			return
		}
		height := new(big.Rat).Sub(zone.Top, zone.Bottom)
		bottom, top := zone.Bottom, zone.Top
		if zone.Bull {
			bottom = new(big.Rat).Sub(bottom, height)
		} else {
			top = new(big.Rat).Add(top, height)
		}
		end := zone.Touch.Add(reviewSweepLag)
		if window.To.Before(end) {
			end = window.To
		}
		start := sort.Search(len(sweeps), func(i int) bool { return !sweeps[i].at.Before(zone.Touch) })
		for _, sweep := range sweeps[start:] {
			if sweep.at.After(end) {
				break
			}
			if zone.Bull != sweep.level.high && sweep.stop.Cmp(bottom) >= 0 && sweep.stop.Cmp(top) <= 0 {
				out = append(out, reviewCandidate{zone, sweep})
			}
		}
	}
	for _, gap := range gaps {
		match(reviewZone{"fvg", fvgStateKeys[fvgPriceState(gap.State, gap.Bull)], gap.Bull, gap.Bottom, gap.Top, gap.First[fvgTouchedTop]})
	}
	for _, block := range blocks {
		var first time.Time
		for _, level := range block.Ladder {
			if at := level.TouchedAt; !at.IsZero() && (first.IsZero() || at.Before(first)) {
				first = at
			}
		}
		match(reviewZone{"ob", block.State, block.Bull, block.Bottom, block.Top, first})
	}
	return out
}
