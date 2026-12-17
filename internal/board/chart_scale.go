package board

import (
	"math/big"
	"sort"
)

// Pivot scale and automatic Fibonacci levels (hk 8842, addendum 2). Pure.
//
// Scale. AT's confirmed pivots are 2/2 pivots; every one of them is "minor".
// A pivot is "major" when its bar is also the extreme of the larger 5/5
// window: no bar among the 5 slots before and the 5 after it has a higher
// high (for a pivot high) or a lower low (for a pivot low), and all 11 bars
// are known and closed. A window with an unknown or missing bar is not
// judged, so the pivot stays minor. A major pivot is usable only from the
// slot of its 5th following bar, so the classification never looks ahead.

const majorHalfWindow = 5

// slotBar is the high/low of one slot, for the 5/5 window. Known is false for
// a missing, priceless or only partly covered bar; Closed is false while the
// bar is still forming.
type slotBar struct {
	High, Low     *big.Rat
	Known, Closed bool
	GapBefore     bool // a scheduled bar is missing before this slot on a compact equity chart
}

// isMajor reports whether the pivot at slot idx is the extreme of its 5/5
// window over bars (indexed by slot).
func isMajor(bars []slotBar, idx int, high bool, price *big.Rat) bool {
	if idx-majorHalfWindow < 0 || idx+majorHalfWindow >= len(bars) {
		return false
	}
	for i := idx - majorHalfWindow; i <= idx+majorHalfWindow; i++ {
		b := bars[i]
		if !b.Known || !b.Closed {
			return false
		}
		if high && b.High.Cmp(price) > 0 {
			return false
		}
		if !high && b.Low.Cmp(price) < 0 {
			return false
		}
	}
	return true
}

// legPivot is a confirmed pivot with the first slot it may be used from.
type legPivot struct {
	Idx        int
	High       bool
	Price      *big.Rat
	ConfirmIdx int
}

// latestLeg is the latest confirmed leg: the last pivot by slot, paired with
// the latest earlier pivot of the other kind. Pivots that are not confirmed
// by slot lastSlot are ignored, so a leg exists only once both its ends are.
func latestLeg(pivots []legPivot, lastSlot int) (a, b legPivot, ok bool) {
	var usable []legPivot
	for _, p := range pivots {
		if p.Price != nil && p.ConfirmIdx <= lastSlot {
			usable = append(usable, p)
		}
	}
	sort.SliceStable(usable, func(i, j int) bool { return usable[i].Idx < usable[j].Idx })
	if len(usable) < 2 {
		return a, b, false
	}
	b = usable[len(usable)-1]
	for i := len(usable) - 2; i >= 0; i-- {
		if usable[i].High != b.High && usable[i].Idx < b.Idx {
			return usable[i], b, true
		}
	}
	return a, b, false
}

// legStart is the first slot the leg's levels may be drawn from.
func legStart(a, b legPivot) int { return max(a.ConfirmIdx, b.ConfirmIdx) }

// fibRatios: 0 is the leg's end (b), 1 its start (a), values above 1 run past
// the start; the 0.382-0.886 ratios are retracements and 1.13-1.618 are
// extensions (drawn dashed). price = b - ratio*(b-a).
var fibRatios = []struct {
	Ratio string
	Ext   bool
}{
	{"0", false}, {"0.382", false}, {"0.5", false}, {"0.618", false}, {"0.786", false}, {"0.886", false}, {"1", false},
	{"1.13", true}, {"1.272", true}, {"1.618", true},
}

type fibLevel struct {
	Ratio string
	Ext   bool
	Price *big.Rat
}

func fibLevels(a, b *big.Rat) []fibLevel {
	span := new(big.Rat).Sub(b, a)
	out := make([]fibLevel, 0, len(fibRatios))
	for _, r := range fibRatios {
		ratio, _ := exactPrice(r.Ratio)
		p := new(big.Rat).Mul(ratio, span)
		out = append(out, fibLevel{Ratio: r.Ratio, Ext: r.Ext, Price: p.Sub(b, p)})
	}
	return out
}
