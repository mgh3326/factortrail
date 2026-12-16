package board

import (
	"testing"
	"time"
)

var fvgA = []obCandle{
	{"10", "11", "9", "10.5"},
	{"10.5", "14", "10.4", "13.8"},
	{"13.8", "15", "12", "14.5"},
}

func fvgBarsOf(t *testing.T, candles ...obCandle) []fvgBar {
	t.Helper()
	bars := make([]fvgBar, len(candles))
	for i, b := range obBarsOf(t, candles...) {
		bars[i] = fvgBar{b, obTime(i), obTime(i + 1), i > 0}
	}
	return bars
}

func TestFVGHandCases(t *testing.T) {
	t.Run("A bullish", func(t *testing.T) {
		gaps := fairValueGapsV1(fvgBarsOf(t, fvgA...), nil)
		if len(gaps) != 1 || !gaps[0].Bull {
			t.Fatalf("want one bullish gap, got %+v", gaps)
		}
		g := gaps[0]
		wantPrice(t, "bottom", g.Bottom, "11")
		wantPrice(t, "top", g.Top, "12")
		wantPrice(t, "mid", g.Mid, "11.5")
		wantPrice(t, "stop", g.Stop, "9")
		if g.WidthPct.RatString() != "2/23" || !g.Confirmed.Equal(obTime(3)) || g.State != fvgUntouched {
			t.Fatalf("width, confirmation or state: %+v", g)
		}
	})
	t.Run("B equal wicks", func(t *testing.T) {
		bars := fvgBarsOf(t, fvgA...)
		bars[2].Low = bars[0].High
		if gaps := fairValueGapsV1(bars, nil); len(gaps) != 0 {
			t.Fatalf("equal wicks made a gap: %+v", gaps)
		}
	})
	t.Run("C bearish", func(t *testing.T) {
		bars := fvgBarsOf(t, obCandle{"20", "21", "19", "19.5"},
			obCandle{"19.5", "19.6", "15", "15.2"}, obCandle{"15.2", "17", "14", "16"},
			obCandle{"16", "17", "15", "16"}, obCandle{"16", "18", "15", "17"},
			obCandle{"17", "21", "16", "20"}, obCandle{"20", "21", "19", "20"})
		gaps := fairValueGapsV1(bars, nil)
		if len(gaps) == 0 || gaps[0].Bull {
			t.Fatalf("want bearish gap, got %+v", gaps)
		}
		g := gaps[0]
		wantPrice(t, "bottom", g.Bottom, "17")
		wantPrice(t, "top", g.Top, "19")
		wantPrice(t, "stop", g.Stop, "21")
		wantFVGTimes(t, g, [fvgStateCount]int{3, 3, 4, 5, 5, 5, 6})
	})
	for _, cut := range []string{"D session boundary", "missing bar", "forming bar"} {
		t.Run(cut, func(t *testing.T) {
			bars := fvgBarsOf(t, fvgA...)
			switch cut {
			case "D session boundary":
				bars[2].Follows = false
			case "missing bar":
				bars[1].OK = false
			case "forming bar":
				bars[2].Closed = false
			}
			if gaps := fairValueGapsV1(bars, nil); len(gaps) != 0 {
				t.Fatalf("%s made a gap: %+v", cut, gaps)
			}
		})
	}
	t.Run("E contact history", func(t *testing.T) {
		bars := fvgBarsOf(t, append(append([]obCandle{}, fvgA...),
			obCandle{"14.5", "15", "11.6", "13"}, obCandle{"13", "14", "11.4", "13"},
			obCandle{"13", "14", "11", "11"}, obCandle{"11", "13", "10.7", "10.8"},
			obCandle{"10.8", "11.2", "10", "10.5"}, obCandle{"10.5", "11", "9", "10"})...)
		for i, state := range []fvgState{fvgUntouched, fvgTouchedTop, fvgTouchedMid,
			fvgTouchedBottom, fvgClosedThrough, fvgInvertedRetest, fvgInvertedRetest} {
			g := fairValueGapsV1(bars[:3+i], nil)[0]
			if g.State != state {
				t.Fatalf("after %d contacts, state = %s, want %s", i, fvgStateKeys[g.State], fvgStateKeys[state])
			}
		}
		wantFVGTimes(t, fairValueGapsV1(bars, nil)[0], [fvgStateCount]int{3, 3, 4, 5, 6, 8, 7})
		// E with its bottom touch and close-through on the same bar.
		bars[5].Close = rat(t, "10.8")
		bars[5].Low = rat(t, "10.8")
		bars[6].High = rat(t, "11.2")
		wantFVGTimes(t, fairValueGapsV1(bars, nil)[0], [fvgStateCount]int{3, 3, 4, 5, 5, 8, 6})
	})
}

func wantFVGTimes(t *testing.T, g fairValueGap, slots [fvgStateCount]int) {
	t.Helper()
	for state, slot := range slots {
		if got := g.First[state]; !got.Equal(obTime(slot)) {
			t.Errorf("%s at %s, want %s", fvgStateKeys[state], got, obTime(slot))
		}
	}
}

func TestFVGStopUsesLatestPriorConfirmedSwingIn48Bars(t *testing.T) {
	candles := make([]obCandle, 51)
	for i := range candles {
		candles[i] = obCandle{"10", "11", "8", "10"}
	}
	copy(candles[48:], fvgA)
	for slot, low := range map[int]string{0: "1", 43: "2", 45: "4", 46: "3"} {
		candles[slot][2] = low
	}
	bars := fvgBarsOf(t, candles...)
	// A swing confirmed at b3 close is unavailable under the strict cutoff.
	atB3 := obSwing(t, false, 48, "9")
	atB3.Confirmed = obTime(51)
	for _, tc := range []struct {
		name, stop string
		pivots     []obPivot
	}{
		{"before b1", "3", []obPivot{obSwing(t, false, 43, "2"), atB3, obSwing(t, false, 45, "4")}},
		{"48 bars back", "1", []obPivot{obSwing(t, false, 0, "1")}},
		{"no eligible swing", "9", []obPivot{atB3, obSwing(t, true, 45, "11")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gaps := fairValueGapsV1(bars, tc.pivots)
			wantPrice(t, "stop", gaps[len(gaps)-1].Stop, tc.stop)
		})
	}
	bars = append([]fvgBar{{OpenAt: obTime(-1), CloseAt: obTime(0), obBar: bars[0].obBar}}, bars...)
	gaps := fairValueGapsV1(bars, []obPivot{obSwing(t, false, 0, "1")})
	wantPrice(t, "49 bars back", gaps[len(gaps)-1].Stop, "9")

	bars = fvgBarsOf(t, fvgA...)
	bars[1].Low = rat(t, "7")
	bars[2].CloseAt = bars[2].OpenAt.Add(30 * time.Minute)
	g := fairValueGapsV1(bars, nil)[0]
	wantPrice(t, "leg reaches through b3", g.Stop, "7")
	if !g.Confirmed.Equal(bars[2].CloseAt) {
		t.Fatal("formation must use the actual final close")
	}
}

func TestFVGImpulseTarget(t *testing.T) {
	for _, tc := range []struct {
		name, target string
		candles      []obCandle
	}{
		{"bull extension before retest", "17", append(append([]obCandle{}, fvgA...),
			obCandle{"14.5", "17", "14", "16"}, obCandle{"16", "19", "12", "13"},
			obCandle{"13", "22", "13", "21"})},
		{"bull extension after equal high", "17", append(append([]obCandle{}, fvgA...),
			obCandle{"14.5", "15", "14", "14.8"}, obCandle{"14.8", "17", "14.7", "16"})},

		{"bull middle wick", "18", []obCandle{fvgA[0], {"10.5", "18", "10.4", "13.8"}, fvgA[2]}},
		{"bear extension before stall", "12", []obCandle{
			{"20", "21", "19", "19.5"}, {"19.5", "19.6", "15", "15.2"}, {"15.2", "17", "14", "16"},
			{"16", "16.5", "12", "13"}, {"13", "14", "12.5", "14"}, {"14", "16", "10", "11"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gap := fairValueGapsV1(fvgBarsOf(t, tc.candles...), nil)[0]
			wantPrice(t, "T1", gap.T1, tc.target)
		})
	}
}
