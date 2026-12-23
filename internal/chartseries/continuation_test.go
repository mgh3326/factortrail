package chartseries

import (
	"strconv"
	"testing"
	"time"
)

func continuationBars(kind string, up bool) []Bar {
	var bars []Bar
	add := func(high, low, close int) {
		if !up {
			high, low, close = 250-low, 250-high, 250-close
		}
		bars = append(bars, patCandleAt(len(bars), patCandle{
			strconv.Itoa(high), strconv.Itoa(low), strconv.Itoa(close), "1",
		}))
	}
	for i := 0; i <= 20; i++ {
		add(101, 99, 100)
	}
	for close := 105; close <= 130; close += 5 {
		add(close+1, close-1, close)
	}
	if kind == PatternFlag {
		add(129, 123, 127)
		add(127, 121, 125)
		add(134, 123, 132)
		add(134, 122, 133)
	} else {
		add(130, 118, 126)
		add(128, 120, 125)
		add(134, 123, 132)
		add(134, 124, 133)
	}
	add(162, 131, 160)
	return bars
}

func TestContinuationPatternLevelsAndState(t *testing.T) {
	for _, tc := range []struct {
		name, kind             string
		up                     bool
		upper, lower           [2]string
		stop, midpoint, target string
	}{
		{"up flag", PatternFlag, true, [2]string{"129", "127"}, [2]string{"123", "121"}, "119", "122", "162"},
		{"down flag", PatternFlag, false, [2]string{"127", "129"}, [2]string{"121", "123"}, "131", "128", "88"},
		{"up pennant", PatternPennant, true, [2]string{"130", "128"}, [2]string{"118", "120"}, "122", "124", "162"},
		{"down pennant", PatternPennant, false, [2]string{"132", "130"}, [2]string{"120", "122"}, "128", "126", "88"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := continuationBars(tc.kind, tc.up)
			formed := patOne(t, DetectPatterns(patT(29), bars, nil), tc.kind)
			if formed.State != PatForming || !formed.FormedAt.Equal(patT(29)) ||
				!formed.BreakAt.IsZero() || formed.Continuation.Target != nil {
				t.Fatalf("forming pattern = %+v", formed)
			}
			for i := range tc.upper {
				l := formed.Continuation
				if !l.Upper[i].At.Equal(patT(27+i)) || !l.Lower[i].At.Equal(patT(27+i)) {
					t.Fatalf("anchor times = %+v, %+v", l.Upper, l.Lower)
				}
				wantPatPrice(t, "upper", l.Upper[i].Price, tc.upper[i])
				wantPatPrice(t, "lower", l.Lower[i].Price, tc.lower[i])
			}
			broken := patOne(t, DetectPatterns(patT(30), bars, nil), tc.kind)
			state := PatBrokenDown
			if tc.up {
				state = PatBrokenUp
			}
			if broken.State != state || broken.BreakUp != tc.up || !broken.BreakAt.Equal(patT(29)) ||
				!broken.ConfirmedAt.Equal(patT(30)) || !broken.PullbackAt.IsZero() {
				t.Fatalf("breakout pattern = %+v", broken)
			}
			l := broken.Continuation
			wantPatPrice(t, "pole", l.PoleLength, "30")
			wantPatPrice(t, "target", l.Target, tc.target)
			wantPatPrice(t, "opposite boundary stop", l.BoundaryStop, tc.stop)
			wantPatPrice(t, "midpoint stop", l.MidpointStop, tc.midpoint)
			reached := patOne(t, patRun(bars, nil), tc.kind)
			if reached.State != PatTargetReached || !reached.PullbackAt.Equal(patT(30)) || !reached.StateAt.Equal(patT(31)) {
				t.Fatalf("outcome pattern = %+v", reached)
			}
			if tc.up {
				bars[30].Low = tc.stop
			} else {
				bars[30].High = tc.stop
			}
			stopped := patOne(t, patRun(bars, nil), tc.kind)
			if stopped.State != PatStopped || !stopped.StateAt.Equal(patT(30)) {
				t.Fatalf("stopped pattern = %+v", stopped)
			}
		})
	}
}

func TestContinuationPatternNearMisses(t *testing.T) {
	for _, tc := range []struct {
		kind  string
		alter func([]Bar)
	}{
		{PatternFlag, func(bars []Bar) {
			bars[27].Low, bars[28].Low = "116", "114" // parallel, but retraces more than half
		}},
		{PatternPennant, func(bars []Bar) {
			bars[28].Low = "121" // converges, but slopes are asymmetric
		}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			bars := continuationBars(tc.kind, true)
			tc.alter(bars)
			for _, p := range DetectPatterns(patT(30), bars, nil) {
				if p.Continuation != nil {
					t.Fatalf("near miss detected: %+v", p)
				}
			}
		})
	}
}

func TestContinuationTriesSmallerMoveWithLongerCorrection(t *testing.T) {
	bars := continuationBars(PatternFlag, true)[:21]
	for _, close := range []int{99, 97, 95, 100, 106, 112, 118, 124, 130} {
		bars = patMore(bars, patCandle{strconv.Itoa(close + 1), strconv.Itoa(close - 1), strconv.Itoa(close), "1"})
	}
	bars = patMore(bars, patCandle{"129", "123", "126", "1"},
		patCandle{"126", "122", "124", "1"}, patCandle{"125", "119", "123", "1"},
		patCandle{"134", "123", "132", "1"})
	var found []Pattern
	for _, p := range patRun(bars, nil) {
		if p.Continuation != nil && p.Continuation.Up && p.MiddleAt.Equal(patT(29)) {
			found = append(found, p)
		}
	}
	if len(found) != 1 || !found[0].FirstAt.Equal(patT(20)) || !found[0].BreakAt.Equal(patT(33)) {
		t.Fatalf("pole ending at slot 29: %+v, want the nine-bar pole and one break at slot 33", found)
	}
}

func TestContinuationStopsAtMissingOrIncompleteBars(t *testing.T) {
	for _, tc := range []struct {
		name       string
		slot       int
		incomplete bool
		state      string
	}{
		{"incomplete break", 29, true, PatForming},
		{"missing break", 29, false, PatForming},
		{"missing after break", 30, false, PatBrokenUp},
		{"incomplete after break", 30, true, PatBrokenUp},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := continuationBars(PatternFlag, true)
			if tc.incomplete {
				bars[tc.slot].Complete = false
			} else {
				bars = append(bars[:tc.slot], bars[tc.slot+1:]...)
			}
			p := patOne(t, DetectPatterns(patT(32), bars, nil), PatternFlag)
			if p.State != tc.state || !p.PullbackAt.IsZero() {
				t.Fatalf("state %s, break %s, pullback %s; want %s with no pullback", p.State, p.BreakAt, p.PullbackAt, tc.state)
			}
			if tc.state == PatForming && (!p.BreakAt.IsZero() || p.Continuation.Target != nil || !p.SecondAt.Equal(patT(28))) {
				t.Fatalf("forming evidence crossed the gap: %+v", p)
			}
			if tc.state == PatBrokenUp && (!p.BreakAt.Equal(patT(29)) || !p.StateAt.Equal(patT(29))) {
				t.Fatalf("break evidence changed after the gap: %+v", p)
			}
		})
	}
	t.Run("daily weekend", func(t *testing.T) {
		bars := continuationBars(PatternFlag, true)[:30]
		day := time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC) // breakout Monday
		for i := len(bars) - 1; i >= 0; i-- {
			for regularClose("us", day) == 0 {
				day = day.AddDate(0, 0, -1)
			}
			bars[i].At, bars[i].End = day, dailyEnd("us", day)
			bars[i].Venue, bars[i].Segment = "NYSE", "US_REGULAR"
			day = day.AddDate(0, 0, -1)
		}
		q := Request{Market: "us", TF: "1d", AsOf: bars[29].End}
		p := patOne(t, q.DetectPatterns(bars, nil), PatternFlag)
		if p.State != PatBrokenUp || !p.BreakAt.Equal(bars[29].At) {
			t.Fatalf("weekend ended the walk: %+v", p)
		}
	})

	t.Run("proven no-trade gap", func(t *testing.T) {
		bars := continuationBars(PatternFlag, true)
		bars = append(bars[:29], bars[30:]...)
		bars[29].NoTradeGap = true
		p := patOne(t, DetectPatterns(patT(32), bars, nil), PatternFlag)
		if !p.BreakAt.Equal(patT(30)) || p.State != PatBrokenUp {
			t.Fatalf("a proven no-trade gap ended the walk: %+v", p)
		}
	})

}

func TestContinuationDoesNotBreakWhereLinesMeet(t *testing.T) {
	bars := patMore(continuationBars(PatternPennant, true)[:27],
		patCandle{"130", "122", "128", "1"}, patCandle{"128", "124", "126", "1"},
		patCandle{"134", "125", "132", "1"})
	for _, p := range patRun(bars, nil) {
		if p.Continuation != nil && p.MiddleAt.Equal(patT(26)) && !p.BreakAt.IsZero() {
			t.Fatalf("break at zero width: %+v", p)
		}
	}
}
