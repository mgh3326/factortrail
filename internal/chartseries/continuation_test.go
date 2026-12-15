package chartseries

import (
	"strconv"
	"testing"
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
