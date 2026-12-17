package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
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

// observeTopDown scores a stored plan with the rules the MCP list shares.
func observeTopDown(row predictions.TopDownPracticeRow, bars []chartBar, cutoff time.Time, onDemand bool) topDownOutcome {
	out := topdown.Observe(row, bars, cutoff)
	return topDownOutcome{
		Event: practiceEvent(out.Event), EntryFilled: out.EntryFilled, EntryPrice: out.EntryPrice, EntryAt: out.EntryAt,
		Target1Hit: out.Target1Hit, Target2Hit: out.Target2Hit, StopHit: out.StopHit, Ambiguous: out.Ambiguous,
		R: out.R, exactR: out.ExactR,
	}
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
