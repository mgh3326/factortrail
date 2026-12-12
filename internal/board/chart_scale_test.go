package board

import (
	"math/big"
	"testing"
)

// hl builds slot bars from high/low pairs; "" high marks an unknown bar.
func hl(t *testing.T, pairs ...[2]string) []slotBar {
	var out []slotBar
	for _, p := range pairs {
		if p[0] == "" {
			out = append(out, slotBar{Closed: true})
			continue
		}
		out = append(out, slotBar{High: rat(t, p[0]), Low: rat(t, p[1]), Known: true, Closed: true})
	}
	return out
}

func rampBars(t *testing.T, n int) []slotBar {
	pairs := make([][2]string, n)
	for i := range pairs {
		pairs[i] = [2]string{"100", "90"}
	}
	return hl(t, pairs...)
}

func TestIsMajorNeedsTheExtremeOfTheFiveFiveWindow(t *testing.T) {
	bars := rampBars(t, 15)
	bars[7] = slotBar{High: rat(t, "120"), Low: rat(t, "95"), Known: true, Closed: true}
	if !isMajor(bars, 7, true, rat(t, "120")) {
		t.Error("highest high of slots 2..12 must be major")
	}
	// A higher high 4 slots later takes the title away; 6 slots later does not.
	bars[11].High = rat(t, "121")
	if isMajor(bars, 7, true, rat(t, "120")) {
		t.Error("a higher high within 5 slots must keep it minor")
	}
	bars[11].High = rat(t, "100")
	bars[13].High = rat(t, "121") // outside the window of slot 7 (2..12)
	if !isMajor(bars, 7, true, rat(t, "120")) {
		t.Error("a higher high 6 slots away must not matter")
	}
	// Equal highs do not demote it.
	bars[9].High = rat(t, "120")
	if !isMajor(bars, 7, true, rat(t, "120")) {
		t.Error("an equal high must not demote")
	}
}

func TestIsMajorLowMirrorsAndNeedsAFullKnownClosedWindow(t *testing.T) {
	bars := rampBars(t, 15)
	bars[7] = slotBar{High: rat(t, "95"), Low: rat(t, "70"), Known: true, Closed: true}
	if !isMajor(bars, 7, false, rat(t, "70")) {
		t.Error("lowest low of the window must be major")
	}
	bars[3].Low = rat(t, "69")
	if isMajor(bars, 7, false, rat(t, "70")) {
		t.Error("a lower low within 5 slots must keep it minor")
	}
	bars[3].Low = rat(t, "90")
	bars[9] = slotBar{Closed: true} // unknown bar in the window
	if isMajor(bars, 7, false, rat(t, "70")) {
		t.Error("a window with an unknown bar is not judged: minor")
	}
	bars[9] = slotBar{High: rat(t, "100"), Low: rat(t, "90"), Known: true, Closed: false}
	if isMajor(bars, 7, false, rat(t, "70")) {
		t.Error("a forming bar in the window means the 5th following bar is not closed yet: minor")
	}
	bars[9].Closed = true
	if isMajor(bars, 3, false, rat(t, "70")) || isMajor(bars, 12, false, rat(t, "70")) {
		t.Error("a pivot without 5 slots on both sides is minor")
	}
}

func lp(t *testing.T, idx int, high bool, price string, confirm int) legPivot {
	return legPivot{Idx: idx, High: high, Price: rat(t, price), ConfirmIdx: confirm}
}

func TestLatestLegPairsTheLastPivotWithTheLatestOppositeOne(t *testing.T) {
	a, b, ok := latestLeg([]legPivot{
		lp(t, 2, true, "100", 5), lp(t, 6, false, "80", 9), lp(t, 9, true, "95", 12), lp(t, 11, true, "97", 14),
	}, 20)
	if !ok || a.Idx != 6 || b.Idx != 11 || a.High || !b.High {
		t.Fatalf("leg = %+v -> %+v ok=%v, want low@6 -> high@11", a, b, ok)
	}
	if got := legStart(a, b); got != 14 {
		t.Errorf("legStart = %d, want the later confirmation 14", got)
	}
	if _, _, ok := latestLeg([]legPivot{lp(t, 2, true, "100", 5), lp(t, 4, true, "99", 7)}, 20); ok {
		t.Error("two highs make no leg")
	}
}

func TestLatestLegIgnoresPivotsNotConfirmedYet(t *testing.T) {
	pivots := []legPivot{lp(t, 2, true, "100", 5), lp(t, 6, false, "80", 9), lp(t, 10, true, "95", 13)}
	a, b, ok := latestLeg(pivots, 12) // the high at slot 10 is confirmed from slot 13
	if !ok || a.Idx != 2 || b.Idx != 6 {
		t.Fatalf("leg = %+v -> %+v ok=%v, want the earlier pair high@2 -> low@6", a, b, ok)
	}
	// The latest leg moves on only when the newer pivots are confirmed.
	pivots = []legPivot{lp(t, 2, true, "100", 5), lp(t, 6, false, "80", 9), lp(t, 10, true, "95", 13), lp(t, 12, false, "85", 15)}
	a, b, ok = latestLeg(pivots, 14)
	if !ok || a.Idx != 6 || b.Idx != 10 {
		t.Fatalf("leg = %+v -> %+v ok=%v, want low@6 -> high@10 while the slot-12 pivot is unconfirmed", a, b, ok)
	}
	a, b, ok = latestLeg(pivots, 15)
	if !ok || a.Idx != 10 || b.Idx != 12 {
		t.Fatalf("leg = %+v -> %+v ok=%v, want high@10 -> low@12 once confirmed", a, b, ok)
	}
}

func TestFibLevelsAreExactAndRunFromTheLegEnd(t *testing.T) {
	// Up leg: low 100 -> high 200. 0 is the high, 1 the low.
	got := map[string]*big.Rat{}
	for _, l := range fibLevels(rat(t, "100"), rat(t, "200")) {
		got[l.Ratio] = l.Price
	}
	want := map[string]string{
		"0": "200", "0.382": "161.8", "0.5": "150", "0.618": "138.2", "0.786": "121.4", "0.886": "111.4",
		"1": "100", "1.13": "87", "1.272": "72.8", "1.618": "38.2",
	}
	for ratio, price := range want {
		wantPrice(t, "level "+ratio, got[ratio], price)
	}
	// Down leg: high 200 -> low 100 mirrors it.
	for _, l := range fibLevels(rat(t, "200"), rat(t, "100")) {
		if l.Ratio == "0.618" {
			wantPrice(t, "down leg 0.618", l.Price, "161.8")
		}
		if l.Ratio == "1.618" && !l.Ext {
			t.Error("1.618 must be an extension")
		}
	}
}
