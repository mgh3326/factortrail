package chartseries

import (
	"math/big"
	"testing"
	"time"
)

var patBase = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func patT(slot int) time.Time { return patBase.Add(time.Duration(slot) * time.Hour) }

// patCandle is high, low, close, volume. The open is not read by pattern-v1.
type patCandle [4]string

// patCandleAt builds one closed, covered bar at slot.
func patCandleAt(slot int, c patCandle) Bar {
	return Bar{
		Row:      Row{At: patT(slot), Open: "1", High: c[0], Low: c[1], Close: c[2], Volume: c[3], Venue: "upbit"},
		End:      patT(slot + 1),
		Complete: true,
	}
}

func patBars(candles ...patCandle) []Bar {
	return patMore(nil, candles...)
}

// patMore appends candles continuing the slot numbering of bars.
func patMore(bars []Bar, candles ...patCandle) []Bar {
	out := append([]Bar{}, bars...)
	for _, c := range candles {
		out = append(out, patCandleAt(len(out), c))
	}
	return out
}

// patPiv is a pivot of kind at slot, confirmed at the close of bar confirm.
func patPiv(kind string, slot int, price string, confirm int) Pivot {
	return Pivot{Kind: kind, Price: price, Venue: "upbit", At: patT(slot), ConfirmedAt: patT(confirm + 1)}
}

func patRun(bars []Bar, pivots []Pivot) []Pattern {
	return DetectPatterns(patT(len(bars)), bars, pivots)
}

func patOne(t *testing.T, pats []Pattern, kind string) Pattern {
	t.Helper()
	var got []Pattern
	for _, p := range pats {
		if p.Kind == kind {
			got = append(got, p)
		}
	}
	if len(got) != 1 {
		t.Fatalf("%s patterns = %+v, want exactly one", kind, pats)
	}
	return got[0]
}

func wantPatPrice(t *testing.T, name string, got *big.Rat, want string) {
	t.Helper()
	if got == nil || got.RatString() != want {
		t.Errorf("%s = %v, want %s", name, got, want)
	}
}

// doubleTopBars: H1 100 at slot 2, neckline pivot low 88 at slot 5,
// H2 101 at slot 8 (confirmed at the close of slot 10). |100−101| = 1 ≤
// 0.2·(min(100,101)−88) = 2.4, neckline 88, invalidation over max = 101.
func doubleTopBars() []Bar {
	return patBars(
		patCandle{"90", "88", "89", "1"},
		patCandle{"95", "89", "94", "1"},
		patCandle{"100", "94", "99", "1"}, // H1
		patCandle{"97", "91", "95", "1"},
		patCandle{"94", "89", "92", "1"},
		patCandle{"92", "88", "90", "1"}, // neckline pivot low 88
		patCandle{"96", "90", "95", "1"},
		patCandle{"99", "94", "98", "1"},
		patCandle{"101", "96", "100", "1"}, // H2
		patCandle{"100", "95", "98", "1"},
		patCandle{"99", "93", "96", "1"},
	)
}

func doubleTopPivots() []Pivot {
	return []Pivot{
		patPiv("high", 2, "100", 4),
		patPiv("low", 5, "88", 7),
		patPiv("high", 8, "101", 10),
	}
}

// Prepend the two rising highs and lows required for the existing top
// state fixtures. Negative slots keep their event times and assertions intact.
func patRunWithDoubleTrend(bars []Bar, pivots []Pivot) []Pattern {
	return patRunWithPriorTrend(bars, pivots, false)
}

func patRunWithDoubleTrendBottom(bars []Bar, pivots []Pivot) []Pattern {
	return patRunWithPriorTrend(bars, pivots, true)
}

func patRunWithPriorTrend(bars []Bar, pivots []Pivot, mirror bool) []Pattern {
	prefix := []patCandle{
		{"70", "66", "69", "1"}, {"68", "60", "63", "1"},
		{"80", "76", "79", "1"}, {"79", "75", "76", "1"},
	}
	kinds := []string{"high", "low", "high", "low"}
	if mirror {
		for i, candle := range prefix {
			price := func(raw string) string {
				return new(big.Rat).Sub(big.NewRat(200, 1), patRat(raw)).RatString()
			}
			prefix[i][0], prefix[i][1], prefix[i][2] = price(candle[1]), price(candle[0]), price(candle[2])
		}
		kinds = []string{"low", "high", "low", "high"}
	}
	var lead []Bar
	var swings []Pivot
	for i, candle := range prefix {
		slot := i - len(prefix)
		lead = append(lead, patCandleAt(slot, candle))
		price := candle[0]
		if kinds[i] == "low" {
			price = candle[1]
		}
		swings = append(swings, patPiv(kinds[i], slot, price, slot+2))
	}
	out := DetectPatterns(patT(len(bars)), append(lead, bars...), append(swings, pivots...))
	// Assertions in these fixtures refer to the original pair.
	var original []Pattern
	for _, p := range out {
		if !p.FirstAt.Before(patT(0)) {
			original = append(original, p)
		}
	}
	return original
}

func TestOriginalDoubleTopWithoutPriorTrend(t *testing.T) {
	for _, p := range patRun(doubleTopBars(), doubleTopPivots()) {
		if p.Kind == PatternDoubleTop {
			t.Fatalf("double top with missing trend: %+v", p)
		}
	}
}

func TestDoubleTopStates(t *testing.T) {
	pivots := doubleTopPivots()
	t.Run("forming", func(t *testing.T) {
		p := patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(), patCandle{"98", "91", "95", "1"}), pivots), PatternDoubleTop)
		if p.State != PatForming || p.Neckline.RatString() != "88" || !p.FormedAt.Equal(patT(11)) {
			t.Fatalf("state %s, neckline %v, formed %s", p.State, p.Neckline, p.FormedAt)
		}
	})
	t.Run("touch but close above", func(t *testing.T) {
		// A wick to the neckline that closes above it is a touch, not a confirmation.
		p := patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(), patCandle{"98", "88", "92", "1"}), pivots), PatternDoubleTop)
		if p.State != PatTouched || !p.TouchedAt.Equal(patT(11)) {
			t.Fatalf("state %s touched %s, want touched at slot 11", p.State, p.TouchedAt)
		}
		p = patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(), patCandle{"98", "87", "90", "1"}), pivots), PatternDoubleTop)
		if p.State != PatTouched {
			t.Fatalf("low through the neckline with close above: state %s, want touched", p.State)
		}
	})
	t.Run("confirmed at the bar's close", func(t *testing.T) {
		p := patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(), patCandle{"92", "87", "86", "1"}), pivots), PatternDoubleTop)
		if p.State != PatConfirmed || !p.ConfirmedAt.Equal(patT(12)) {
			t.Fatalf("state %s confirmed %s, want confirmed at close of slot 11 (%s)", p.State, p.ConfirmedAt, patT(12))
		}
	})
	t.Run("held", func(t *testing.T) {
		p := patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(),
			patCandle{"92", "87", "86", "1"}, patCandle{"90", "84", "85", "1"}), pivots), PatternDoubleTop)
		if p.State != PatHeld || !p.StateAt.Equal(patT(12)) {
			t.Fatalf("state %s at %s, want held at slot 12", p.State, p.StateAt)
		}
	})
	t.Run("reclaimed", func(t *testing.T) {
		p := patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(),
			patCandle{"92", "87", "86", "1"}, patCandle{"90", "85", "91", "1"}), pivots), PatternDoubleTop)
		if p.State != PatReclaimed {
			t.Fatalf("state %s, want reclaimed (close back at or above the neckline)", p.State)
		}
	})
	t.Run("invalid on a close above the tops", func(t *testing.T) {
		p := patOne(t, patRunWithDoubleTrend(patMore(doubleTopBars(), patCandle{"104", "98", "103", "1"}), pivots), PatternDoubleTop)
		if p.State != PatInvalid || !p.StateAt.Equal(patT(11)) {
			t.Fatalf("state %s at %s, want invalid at slot 11", p.State, p.StateAt)
		}
	})
	t.Run("invalid by a close between the tops", func(t *testing.T) {
		bars := doubleTopBars()
		bars[5].Row.High, bars[5].Row.Close = "103", "102" // L keeps its low, but the close beat both tops
		p := patOne(t, patRunWithDoubleTrend(bars, pivots), PatternDoubleTop)
		if p.State != PatInvalid || !p.StateAt.Equal(patT(5)) {
			t.Fatalf("state %s at %s, want invalid at slot 5", p.State, p.StateAt)
		}
	})
}

func TestDoubleTopShapeGate(t *testing.T) {
	pivots := doubleTopPivots()
	t.Run("rim tolerance edge", func(t *testing.T) {
		// |H1−H2| = 0.2 × depth exactly is still a double top.
		pivots[2].Price = "102.4" // depth 12, tolerance 2.4
		p := patOne(t, patRunWithDoubleTrend(doubleTopBars(), pivots), PatternDoubleTop)
		if p.State != PatForming {
			t.Fatalf("state %s at the tolerance edge, want forming", p.State)
		}
		pivots[2].Price = "102.41"
		if n := len(patRunWithDoubleTrend(doubleTopBars(), pivots)); n != 0 {
			t.Fatalf("%d patterns past the tolerance, want none", n)
		}
		pivots[2].Price = "101"
	})
	t.Run("the lowest confirmed low is the neckline", func(t *testing.T) {
		more := append([]Pivot{}, pivots...)
		more[1] = patPiv("low", 4, "92", 7)
		more = append(more, patPiv("low", 5, "88", 7))
		p := patOne(t, patRunWithDoubleTrend(doubleTopBars(), more), PatternDoubleTop)
		if p.Neckline.RatString() != "88" || !p.MiddleAt.Equal(patT(5)) {
			t.Fatalf("neckline %v at %s, want 88 at slot 5", p.Neckline, p.MiddleAt)
		}
	})
	t.Run("no confirmed low between", func(t *testing.T) {
		for _, p := range patRunWithDoubleTrend(doubleTopBars(), []Pivot{pivots[0], pivots[2]}) {
			if p.Kind == PatternDoubleTop {
				t.Fatalf("double_top %v emitted without a middle low", p)
			}
		}
	})
}

func TestDoubleBottomMirror(t *testing.T) {
	bars := patBars(
		patCandle{"100", "90", "95", "1"},
		patCandle{"98", "91", "93", "1"},
		patCandle{"96", "88", "90", "1"}, // L1 88
		patCandle{"95", "90", "93", "1"},
		patCandle{"97", "92", "95", "1"},
		patCandle{"99", "94", "97", "1"}, // middle pivot high 99 (neckline)
		patCandle{"96", "93", "95", "1"},
		patCandle{"94", "90", "92", "1"},
		patCandle{"95", "87", "90", "1"}, // L2 87
		patCandle{"96", "91", "93", "1"},
		patCandle{"97", "93", "95", "1"},
	)
	pivots := []Pivot{
		patPiv("low", 2, "88", 4),
		patPiv("high", 5, "99", 7),
		patPiv("low", 8, "87", 10),
	}
	p := patOne(t, patRunWithDoubleTrendBottom(bars, pivots), PatternDoubleBottom)
	if p.State != PatForming || p.Neckline.RatString() != "99" {
		t.Fatalf("state %s, neckline %v, want forming at 99", p.State, p.Neckline)
	}
	// Mirror states: touch from above, confirm on a close above the neckline.
	up := patMore(bars, patCandle{"100", "94", "98", "1"})
	p = patOne(t, patRunWithDoubleTrendBottom(up, pivots), PatternDoubleBottom)
	if p.State != PatTouched {
		t.Fatalf("high at the neckline with a close below: state %s, want touched", p.State)
	}
	up[len(up)-1] = patCandleAt(len(up)-1, patCandle{"100", "94", "100", "1"}) // close > 99 confirms
	p = patOne(t, patRunWithDoubleTrendBottom(up, pivots), PatternDoubleBottom)
	if p.State != PatConfirmed || !p.ConfirmedAt.Equal(patT(12)) {
		t.Fatalf("state %s confirmed %s", p.State, p.ConfirmedAt)
	}
	up = patMore(up, patCandle{"101", "99", "100", "1"})
	p = patOne(t, patRunWithDoubleTrendBottom(up, pivots), PatternDoubleBottom)
	if p.State != PatHeld {
		t.Fatalf("state %s, want held (next close still above)", p.State)
	}
	up[len(up)-1] = patCandleAt(len(up)-1, patCandle{"101", "97", "99", "1"})
	p = patOne(t, patRunWithDoubleTrendBottom(up, pivots), PatternDoubleBottom)
	if p.State != PatReclaimed {
		t.Fatalf("state %s, want reclaimed (close back at or below)", p.State)
	}
	up[len(up)-1] = patCandleAt(len(up)-1, patCandle{"95", "85", "86", "1"}) // close below min(L1,L2) = 87
	p = patOne(t, patRunWithDoubleTrendBottom(up, pivots), PatternDoubleBottom)
	if p.State != PatInvalid {
		t.Fatalf("state %s, want invalid on a close below both bottoms", p.State)
	}
}

func TestPatternsArePointInTime(t *testing.T) {
	pivots := doubleTopPivots()
	pivots[2].ConfirmedAt = patT(20) // H2 confirms only after the evaluation
	if n := len(patRunWithDoubleTrend(doubleTopBars(), pivots)); n != 0 {
		t.Fatalf("%d patterns before H2's confirmation, want none", n)
	}
	pivots[2].ConfirmedAt = time.Time{} // provisional pivots never anchor
	if n := len(patRunWithDoubleTrend(doubleTopBars(), pivots)); n != 0 {
		t.Fatalf("%d patterns from a provisional pivot, want none", n)
	}
	pivots[2] = patPiv("high", 8, "101", 10)
	// Bars closing at or before the second extreme's confirmation — slots 9
	// and 10 here — never decide a state: the pattern does not exist yet.
	preConf := doubleTopBars()
	preConf[9] = patCandleAt(9, patCandle{"100", "86", "87", "1"}) // closes below the neckline
	p := patOne(t, patRunWithDoubleTrend(patMore(preConf, patCandle{"98", "91", "95", "1"}), pivots), PatternDoubleTop)
	if p.State != PatForming || !p.ConfirmedAt.IsZero() || !p.TouchedAt.IsZero() {
		t.Fatalf("state %s confirmed %s touched %s, decided by bars closed at or before FormedAt", p.State, p.ConfirmedAt, p.TouchedAt)
	}
	// A bar still forming, and one without proven coverage, do not decide states.
	bars := patMore(doubleTopBars(), patCandle{"92", "87", "86", "1"})
	bars[len(bars)-1].End = patT(20) // open beyond the evaluation: not closed
	p = patOne(t, patRunWithDoubleTrend(bars, pivots), PatternDoubleTop)
	if p.State != PatForming {
		t.Fatalf("an open bar decided %s, want forming", p.State)
	}
	bars[len(bars)-1].End, bars[len(bars)-1].Complete = patT(12), false
	p = patOne(t, patRunWithDoubleTrend(bars, pivots), PatternDoubleTop)
	if p.State != PatForming {
		t.Fatalf("a partly covered bar decided %s, want forming", p.State)
	}
}

// cupBars: R1 100 at slot 2, bottom 80 at slot 7, R2 101 at slot 12
// (confirmed at slot 14's close), handle pivot low 96 at slot 13 (confirmed
// at slot 15's close). Depth = min(100,101)−80 = 20, targets 110 and 120,
// handle ratio 0.25.
func cupBars() []Bar {
	return patBars(
		patCandle{"90", "85", "88", "1"},
		patCandle{"95", "88", "93", "1"},
		patCandle{"100", "92", "98", "1"}, // R1
		patCandle{"97", "90", "94", "10"},
		patCandle{"92", "86", "89", "10"},
		patCandle{"88", "84", "86", "10"},
		patCandle{"85", "82", "83", "10"},
		patCandle{"83", "80", "81", "10"}, // B
		patCandle{"84", "82", "83", "20"},
		patCandle{"88", "84", "87", "20"},
		patCandle{"94", "90", "92", "20"},
		patCandle{"99", "96.5", "98", "20"},
		patCandle{"101", "97", "100", "20"}, // R2
		patCandle{"100", "96", "98", "5"},   // handle low 96
		patCandle{"99", "97", "98", "1"},
		patCandle{"100", "97", "99", "1"},
	)
}

func cupPivots() []Pivot {
	return []Pivot{
		patPiv("high", 2, "100", 4),
		patPiv("high", 12, "101", 14),
		patPiv("low", 13, "96", 15),
	}
}

func TestCupLevelsAndVolume(t *testing.T) {
	p := patOne(t, patRun(cupBars(), cupPivots()), PatternCup)
	if p.State != PatWaitingBreakout {
		t.Fatalf("state %s, want waiting_breakout", p.State)
	}
	for _, level := range []struct {
		name string
		got  *big.Rat
		want string
	}{
		{"neckline", p.Neckline, "101"}, {"stop", p.Stop, "96"},
		{"min target", p.MinTarget, "110"}, {"max target", p.MaxTarget, "120"},
		{"handle ratio", p.HandleRatio, "1/4"},
		{"R1", p.First, "100"}, {"B", p.Middle, "80"}, {"R2", p.Second, "101"}, {"H", p.Handle, "96"},
	} {
		wantPatPrice(t, level.name, level.got, level.want)
	}
	if !p.MiddleAt.Equal(patT(7)) || !p.HandleAt.Equal(patT(13)) || !p.FormedAt.Equal(patT(16)) {
		t.Errorf("anchors: bottom %s, handle %s, formed %s", p.MiddleAt, p.HandleAt, p.FormedAt)
	}
	for i, want := range []string{"10", "20", "5"} {
		if p.Vol[i] == nil || p.Vol[i].RatString() != want {
			t.Errorf("volume mean %d = %v, want %s", i, p.Vol[i], want)
		}
	}
	if p.Vol[3] != nil || p.VolSeqOK || p.VolUnknown {
		t.Errorf("no breakout yet: breakout mean %v, seq ok %v, unknown %v", p.Vol[3], p.VolSeqOK, p.VolUnknown)
	}
}

func TestCupHandleLevelsFromAnchors(t *testing.T) {
	r1, _ := new(big.Rat).SetString("100")
	r2, _ := new(big.Rat).SetString("101")
	bottom, _ := new(big.Rat).SetString("80")
	levels, ok := CupHandleLevels(r1, r2, bottom)
	if !ok {
		t.Fatal("valid cup anchors rejected")
	}
	for _, level := range []struct {
		name string
		got  *big.Rat
		want string
	}{
		{"neckline", levels.Neckline, "101"}, {"depth", levels.Depth, "20"},
		{"min target", levels.MinTarget, "111"}, {"max target", levels.MaxTarget, "121"},
	} {
		wantPatPrice(t, level.name, level.got, level.want)
	}
	if _, ok := CupHandleLevels(r1, r2, r2); ok {
		t.Error("a bottom at the rim gave a positive-depth cup")
	}
}

func TestCupStates(t *testing.T) {
	pivots := cupPivots()
	run := func(tail ...patCandle) Pattern {
		return patOne(t, patRun(patMore(cupBars(), tail...), pivots), PatternCup)
	}
	t.Run("break_touch then break_close", func(t *testing.T) {
		p := run(patCandle{"102", "98", "100", "30"})
		if p.State != PatBreakTouch || !p.BreakAt.Equal(patT(16)) || p.Vol[3] == nil || p.Vol[3].RatString() != "30" {
			t.Fatalf("state %s break %s vol %v", p.State, p.BreakAt, p.Vol[3])
		}
		p = run(patCandle{"102", "98", "103", "30"})
		if p.State != PatBreakClose || !p.BreakAt.Equal(patT(16)) || !p.VolSeqOK {
			t.Fatalf("state %s seq %v, want break_close and vol_sequence_ok", p.State, p.VolSeqOK)
		}
	})
	t.Run("retest_filled", func(t *testing.T) {
		p := run(patCandle{"102", "98", "100", "30"}, patCandle{"100", "97", "98", "2"})
		if p.State != PatRetestFilled || p.Retest != "filled" || !p.RetestAt.Equal(patT(17)) {
			t.Fatalf("state %s retest %s at %s, want retest_filled at slot 17", p.State, p.Retest, p.RetestAt)
		}
	})
	t.Run("retest_unfilled at the window end", func(t *testing.T) {
		p := run(patCandle{"103", "101.5", "102", "30"}, patCandle{"104", "102", "103", "2"})
		if p.State != PatRetestUnfilled || p.Retest != "unfilled" {
			t.Fatalf("state %s retest %s, want retest_unfilled", p.State, p.Retest)
		}
	})
	t.Run("retest_unfilled when the target came first", func(t *testing.T) {
		p := run(patCandle{"112", "98", "110", "30"})
		if p.State != PatMinHit || p.Retest != "unfilled" {
			t.Fatalf("state %s retest %s, want min_hit with the retest unfilled", p.State, p.Retest)
		}
	})
	t.Run("invalidated on a low below the handle before the break", func(t *testing.T) {
		p := run(patCandle{"99", "95", "97", "1"})
		if p.State != PatInvalidated || !p.StateAt.Equal(patT(16)) {
			t.Fatalf("state %s at %s, want invalidated at slot 16", p.State, p.StateAt)
		}
	})
	t.Run("stopped after the entry", func(t *testing.T) {
		p := run(patCandle{"102", "98", "100", "30"}, patCandle{"100", "95", "97", "2"})
		if p.State != PatStopped || p.Retest != "filled" {
			t.Fatalf("state %s retest %s, want stopped with the retest filled on the way", p.State, p.Retest)
		}
	})
	t.Run("min and max hit", func(t *testing.T) {
		p := run(patCandle{"102", "98", "100", "30"}, patCandle{"111", "100", "109", "2"})
		if p.State != PatMinHit {
			t.Fatalf("state %s, want min_hit", p.State)
		}
		p = run(patCandle{"102", "98", "100", "30"}, patCandle{"121", "100", "118", "2"})
		if p.State != PatMaxHit {
			t.Fatalf("state %s, want max_hit", p.State)
		}
	})
	t.Run("ambiguous on one bar reaching stop and target", func(t *testing.T) {
		p := run(patCandle{"102", "98", "100", "30"}, patCandle{"112", "95", "108", "2"})
		if p.State != PatAmbiguous {
			t.Fatalf("state %s, want ambiguous (same-bar stop and target)", p.State)
		}
	})
	t.Run("no break before the anchors confirm", func(t *testing.T) {
		// Slot 14 closes before the handle's confirmation (slot 15's close):
		// its high above the rim cannot start the break.
		bars := cupBars()
		bars[14] = patCandleAt(14, patCandle{"103", "97", "102", "1"})
		p := patOne(t, patRun(bars, cupPivots()), PatternCup)
		if p.State != PatWaitingBreakout || !p.BreakAt.IsZero() {
			t.Fatalf("state %s break %s, decided by a bar closed at or before FormedAt", p.State, p.BreakAt)
		}
		// Without a handle the right rim's confirmation is the boundary.
		bars[13] = patCandleAt(13, patCandle{"103", "96", "102", "5"})
		p = patOne(t, patRun(bars, cupPivots()[:2]), PatternCup)
		if p.State != PatWaitingBreakout || !p.BreakAt.IsZero() {
			t.Fatalf("state %s break %s, decided before the rim confirmed", p.State, p.BreakAt)
		}
	})
	t.Run("break and handle breach on the same bar are ambiguous", func(t *testing.T) {
		p := run(patCandle{"102", "95", "97", "30"})
		if p.State != PatAmbiguous {
			t.Fatalf("state %s, want ambiguous (same-bar break and stop)", p.State)
		}
	})
}

func TestCupRejections(t *testing.T) {
	pivots := cupPivots()
	t.Run("v_shape: legs too short", func(t *testing.T) {
		bars := cupBars()
		bars[4] = patCandleAt(4, patCandle{"92", "75", "89", "10"}) // new bottom at slot 4: descent is 2 bars
		p := patOne(t, patRun(bars, pivots), PatternCup)
		if p.Rejected != PatRejectedV || p.State != PatRejectedV {
			t.Fatalf("state %s rejected %q, want rejected_v_shape", p.State, p.Rejected)
		}
	})
	t.Run("v_shape: fewer than three bars in the bottom quarter", func(t *testing.T) {
		bars := cupBars()
		for _, i := range []int{5, 6, 8, 9} { // only the bottom bar stays under B+D/4
			bars[i].Row.Low = "86"
		}
		p := patOne(t, patRun(bars, pivots), PatternCup)
		if p.Rejected != PatRejectedV {
			t.Fatalf("rejected %q, want rejected_v_shape", p.Rejected)
		}
	})
	t.Run("rims too far apart are not a cup", func(t *testing.T) {
		far := append([]Pivot{}, pivots...)
		far[1].Price = "106" // |100−106| = 6 > 0.2·(100−80)
		if n := len(patRun(cupBars(), far)); n != 0 {
			t.Fatalf("%d patterns with mismatched rims, want none", n)
		}
	})
	t.Run("handle too deep rejected, boundary allowed", func(t *testing.T) {
		deep := append([]Pivot{}, pivots...)
		deep[2].Price = "90" // ratio (101−90)/20 = 0.55
		p := patOne(t, patRun(cupBars(), deep), PatternCup)
		if p.Rejected != PatRejectedHandle {
			t.Fatalf("rejected %q, want rejected_handle_too_deep", p.Rejected)
		}
		deep[2].Price = "91" // ratio 0.5 is still allowed
		p = patOne(t, patRun(cupBars(), deep), PatternCup)
		if p.Rejected != "" || p.State == PatRejectedHandle {
			t.Fatalf("ratio 0.5 rejected %q, want the pattern live", p.Rejected)
		}
	})
	t.Run("handle fixed at the first pivot low", func(t *testing.T) {
		// A deeper low after the handle does not deepen it — it invalidates.
		two := append(cupPivots(), patPiv("low", 16, "94", 18))
		bars := patMore(cupBars(),
			patCandle{"97", "94", "95", "1"}, // slot 16: a second, lower pivot low
			patCandle{"96", "95", "96", "1"}, patCandle{"97", "95", "96", "1"})
		p := patOne(t, patRun(bars, two), PatternCup)
		if p.State != PatInvalidated || !p.StateAt.Equal(patT(16)) {
			t.Fatalf("state %s at %s, want invalidated at slot 16", p.State, p.StateAt)
		}
		if p.Handle == nil || p.Handle.RatString() != "96" || !p.HandleAt.Equal(patT(13)) {
			t.Fatalf("handle %v at %s, want it fixed at 96 (slot 13)", p.Handle, p.HandleAt)
		}
	})
	t.Run("cup absent before the right rim is confirmed", func(t *testing.T) {
		unconfirmed := append([]Pivot{}, cupPivots()...)
		unconfirmed[1].ConfirmedAt = patT(30)
		if n := len(patRun(cupBars(), unconfirmed)); n != 0 {
			t.Fatalf("%d patterns before R2's confirmation, want none", n)
		}
	})
}

func TestCupVolumeLabels(t *testing.T) {
	pivots := cupPivots()
	t.Run("vol_sequence_ok", func(t *testing.T) {
		p := patOne(t, patRun(patMore(cupBars(), patCandle{"102", "98", "103", "30"}), pivots), PatternCup)
		if !p.VolSeqOK || p.Vol[3] == nil || p.Vol[3].RatString() != "30" {
			t.Fatalf("seq %v breakout mean %v, want vol_sequence_ok at 30", p.VolSeqOK, p.Vol[3])
		}
	})
	t.Run("sequence not ok", func(t *testing.T) {
		p := patOne(t, patRun(patMore(cupBars(), patCandle{"102", "98", "103", "3"}), pivots), PatternCup)
		if p.VolSeqOK {
			t.Fatal("breakout volume below the handle still gave vol_sequence_ok")
		}
	})
	t.Run("volume_unknown", func(t *testing.T) {
		bars := cupBars()
		bars[8].Row.Volume = ""
		p := patOne(t, patRun(bars, pivots), PatternCup)
		if !p.VolUnknown || p.Vol[1] == nil || p.Vol[1].RatString() != "20" {
			t.Fatalf("unknown %v recovery mean %v, want volume_unknown and a mean over the rest", p.VolUnknown, p.Vol[1])
		}
	})
	t.Run("no handle keeps the pattern waiting", func(t *testing.T) {
		p := patOne(t, patRun(cupBars(), cupPivots()[:2]), PatternCup)
		if p.Handle != nil || p.State != PatWaitingBreakout || p.Stop != nil {
			t.Fatalf("handle %v stop %v state %s, want a handle-less cup waiting", p.Handle, p.Stop, p.State)
		}
	})
	t.Run("break without a handle has no stop", func(t *testing.T) {
		p := patOne(t, patRun(patMore(cupBars(), patCandle{"102", "95", "103", "30"}), cupPivots()[:2]), PatternCup)
		if p.State != PatBreakClose || p.Stop != nil {
			t.Fatalf("state %s stop %v, want break_close without a stop", p.State, p.Stop)
		}
	})
}

func TestInvalidDoubleEndsPendingRetestAndPreservesFilledRetest(t *testing.T) {
	for _, tc := range []struct {
		name, high, close, want string
		at                      time.Time
	}{
		{"pending", "87", "86", "unfilled", time.Time{}},
		{"filled", "90", "89", "filled", patT(12)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := patMore(doubleTopBars(), patCandle{"92", "85", "86", "1"},
				patCandle{tc.high, "84", tc.close, "1"}, patCandle{"104", "86", "103", "1"})
			p := patOne(t, patRunWithDoubleTrend(bars, doubleTopPivots()), PatternDoubleTop)
			if p.State != PatInvalid || p.Retest != tc.want || !p.RetestAt.Equal(tc.at) {
				t.Fatalf("state %s, retest %s at %s; want invalid, %s at %s", p.State, p.Retest, p.RetestAt, tc.want, tc.at)
			}
		})
	}
}
