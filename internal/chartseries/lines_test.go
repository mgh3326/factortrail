package chartseries

import (
	"strconv"
	"testing"
	"time"
)

type linePivotSpec struct {
	kind, price       string
	slot, confirmSlot int
}

func linePivots(specs ...linePivotSpec) []Pivot {
	out := make([]Pivot, 0, len(specs))
	for _, s := range specs {
		out = append(out, patPiv(s.kind, s.slot, s.price, s.confirmSlot))
	}
	return out
}

func lineBaseBars(n int) []Bar {
	out := make([]Bar, 0, n)
	for i := range n {
		out = append(out, patCandleAt(i, patCandle{"101", "99", "100", "1"}))
	}
	return out
}

type lineCase struct {
	kind, bias, height, target, pivotStop, lineStop string
	upper, lower                                    [2][2]string // slot, price (as strings)
	apex                                            time.Time
	pivots                                          []Pivot
	lastAnchor                                      int
	breakUp                                         bool
	breakBar, pullbackBar, targetBar, stopBar       patCandle
}

func lineCases() []lineCase {
	return []lineCase{
		{
			kind: PatternAscendingTriangle, bias: "up", height: "13", target: "115",
			pivotStop: "90", lineStop: "92", breakUp: true,
			upper: [2][2]string{{"0", "100"}, {"4", "100"}},
			lower: [2][2]string{{"1", "88"}, {"3", "90"}},
			apex:  patT(13), lastAnchor: 4,
			pivots: linePivots(
				linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "88", 1, 1},
				linePivotSpec{"high", "100", 2, 2}, linePivotSpec{"low", "90", 3, 3},
				linePivotSpec{"high", "100", 4, 4},
			),
			breakBar:    patCandle{"103", "100", "102", "1"},
			pullbackBar: patCandle{"103", "99", "101", "1"},
			targetBar:   patCandle{"115", "100", "114", "1"},
			stopBar:     patCandle{"101", "91", "99", "1"},
		},
		{
			kind: PatternDescendingTriangle, bias: "down", height: "13", target: "75",
			pivotStop: "100", lineStop: "98", breakUp: false,
			upper: [2][2]string{{"1", "102"}, {"3", "100"}},
			lower: [2][2]string{{"0", "90"}, {"4", "90"}},
			apex:  patT(13), lastAnchor: 4,
			pivots: linePivots(
				linePivotSpec{"low", "90", 0, 0}, linePivotSpec{"high", "102", 1, 1},
				linePivotSpec{"low", "90", 2, 2}, linePivotSpec{"high", "100", 3, 3},
				linePivotSpec{"low", "90", 4, 4},
			),
			breakBar:    patCandle{"89", "87", "88", "1"},
			pullbackBar: patCandle{"91", "88", "89", "1"},
			targetBar:   patCandle{"88", "75", "76", "1"},
			stopBar:     patCandle{"99", "88", "97", "1"},
		},
		{
			kind: PatternSymmetricalTriangle, bias: "neutral", height: "21", target: "122",
			pivotStop: "86", lineStop: "88", breakUp: true,
			upper: [2][2]string{{"0", "104"}, {"4", "100"}},
			lower: [2][2]string{{"1", "84"}, {"3", "86"}},
			apex:  patT(10).Add(30 * time.Minute), lastAnchor: 4,
			pivots: linePivots(
				linePivotSpec{"high", "104", 0, 0}, linePivotSpec{"low", "84", 1, 1},
				linePivotSpec{"high", "102", 2, 2}, linePivotSpec{"low", "86", 3, 3},
				linePivotSpec{"high", "100", 4, 4},
			),
			breakBar:    patCandle{"102", "99", "101", "1"},
			pullbackBar: patCandle{"101", "97", "99", "1"},
			targetBar:   patCandle{"122", "98", "121", "1"},
			stopBar:     patCandle{"100", "87", "89", "1"},
		},
		{
			kind: PatternRisingWedge, bias: "down", height: "14", target: "80",
			pivotStop: "104", lineStop: "105", breakUp: false,
			upper: [2][2]string{{"4", "100"}, {"8", "104"}},
			lower: [2][2]string{{"5", "88"}, {"7", "92"}},
			apex:  patT(18), lastAnchor: 8,
			pivots: linePivots(
				linePivotSpec{"high", "80", 0, 0}, linePivotSpec{"low", "70", 1, 1},
				linePivotSpec{"high", "90", 2, 2}, linePivotSpec{"low", "80", 3, 3},
				linePivotSpec{"high", "100", 4, 4}, linePivotSpec{"low", "88", 5, 5},
				linePivotSpec{"high", "102", 6, 6}, linePivotSpec{"low", "92", 7, 7},
				linePivotSpec{"high", "104", 8, 8},
			),
			breakBar:    patCandle{"97", "93", "94", "1"},
			pullbackBar: patCandle{"99", "95", "96", "1"},
			targetBar:   patCandle{"95", "80", "81", "1"},
			stopBar:     patCandle{"105", "95", "103", "1"},
		},
		{
			kind: PatternFallingWedge, bias: "up", height: "13", target: "105",
			pivotStop: "84", lineStop: "82", breakUp: true,
			upper: [2][2]string{{"4", "100"}, {"8", "92"}},
			lower: [2][2]string{{"5", "86"}, {"7", "84"}},
			apex:  patT(17), lastAnchor: 8,
			pivots: linePivots(
				linePivotSpec{"high", "130", 0, 0}, linePivotSpec{"low", "120", 1, 1},
				linePivotSpec{"high", "120", 2, 2}, linePivotSpec{"low", "110", 3, 3},
				linePivotSpec{"high", "100", 4, 4}, linePivotSpec{"low", "86", 5, 5},
				linePivotSpec{"high", "96", 6, 6}, linePivotSpec{"low", "84", 7, 7},
				linePivotSpec{"high", "92", 8, 8},
			),
			breakBar:    patCandle{"93", "90", "92", "1"},
			pullbackBar: patCandle{"93", "87", "90", "1"},
			targetBar:   patCandle{"106", "89", "104", "1"},
			stopBar:     patCandle{"93", "83", "85", "1"},
		},
		{
			kind: PatternRectangle, bias: "neutral", height: "12", target: "114",
			pivotStop: "88", lineStop: "88", breakUp: true,
			upper: [2][2]string{{"0", "100"}, {"4", "100"}},
			lower: [2][2]string{{"1", "88"}, {"3", "88"}},
			apex:  time.Time{}, lastAnchor: 4,
			pivots: linePivots(
				linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "88", 1, 1},
				linePivotSpec{"high", "100", 2, 2}, linePivotSpec{"low", "88", 3, 3},
				linePivotSpec{"high", "100", 4, 4},
			),
			breakBar:    patCandle{"103", "99", "102", "1"},
			pullbackBar: patCandle{"102", "99", "101", "1"},
			targetBar:   patCandle{"114", "100", "112", "1"},
			stopBar:     patCandle{"101", "87", "90", "1"},
		},
	}
}

func lineOne(t *testing.T, pats []Pattern, kind string) Pattern {
	t.Helper()
	var got []Pattern
	for _, p := range pats {
		if p.Lines != nil {
			got = append(got, p)
		}
	}
	if len(got) != 1 || got[0].Kind != kind {
		t.Fatalf("line patterns = %+v, want exactly one %s", got, kind)
	}
	return got[0]
}

func wantLineAnchor(t *testing.T, name string, got DiamondPoint, want [2]string) {
	t.Helper()
	if got.At != patT(atoiSlot(t, want[0])) || got.Price.RatString() != want[1] {
		t.Errorf("%s = (%s, %v), want slot %s at %s", name, got.At, got.Price, want[0], want[1])
	}
}

func atoiSlot(t *testing.T, s string) int {
	t.Helper()
	slot, err := strconv.Atoi(s)
	if err != nil {
		t.Fatalf("unknown slot %q", s)
	}
	return slot
}

func TestLinePatternsFromSyntheticSwings(t *testing.T) {
	for _, tc := range lineCases() {
		t.Run(tc.kind, func(t *testing.T) {
			base := lineBaseBars(tc.lastAnchor + 1)
			pivots := tc.pivots

			p := lineOne(t, patRun(base, pivots), tc.kind)
			if p.State != PatForming || !p.BreakAt.IsZero() || !p.PullbackAt.IsZero() {
				t.Fatalf("forming state: %+v", p)
			}
			l := p.Lines
			if l.Bias != tc.bias || l.BreakWithBias {
				t.Errorf("bias %q with %v, want %q and false before breakout", l.Bias, l.BreakWithBias, tc.bias)
			}
			if l.Target != nil || l.PivotStop != nil || l.LineStop != nil {
				t.Errorf("levels before breakout = %+v, want nil target and stops", l)
			}
			if l.Upper[0].Price == nil || l.Lower[0].Price == nil {
				t.Fatal("missing boundary lines")
			}
			wantLineAnchor(t, "upper left", l.Upper[0], tc.upper[0])
			wantLineAnchor(t, "upper right", l.Upper[1], tc.upper[1])
			wantLineAnchor(t, "lower left", l.Lower[0], tc.lower[0])
			wantLineAnchor(t, "lower right", l.Lower[1], tc.lower[1])
			wantPatPrice(t, "height", l.Height, tc.height)
			if !l.Apex.Equal(tc.apex) {
				t.Errorf("apex = %s, want %s", l.Apex, tc.apex)
			}

			breakSlot := tc.lastAnchor + 1
			broken := patMore(base, tc.breakBar)
			p = lineOne(t, patRun(broken, pivots), tc.kind)
			if p.State != map[bool]string{true: PatBrokenUp, false: PatBrokenDown}[tc.breakUp] ||
				p.BreakUp != tc.breakUp || !p.BreakAt.Equal(patT(breakSlot)) ||
				!p.ConfirmedAt.Equal(patT(breakSlot+1)) || !p.PullbackAt.IsZero() {
				t.Fatalf("breakout: %+v", p)
			}
			l = p.Lines
			wantPatPrice(t, "target", l.Target, tc.target)
			wantPatPrice(t, "pivot stop", l.PivotStop, tc.pivotStop)
			wantPatPrice(t, "line stop", l.LineStop, tc.lineStop)
			wantWithBias := tc.bias != "neutral" && ((tc.bias == "up") == tc.breakUp)
			if l.BreakWithBias != wantWithBias {
				t.Errorf("break with bias = %v, want %v (bias %q, break up %v)", l.BreakWithBias, wantWithBias, l.Bias, tc.breakUp)
			}

			pulled := patMore(broken, tc.pullbackBar)
			p = lineOne(t, patRun(pulled, pivots), tc.kind)
			if p.State != map[bool]string{true: PatBrokenUp, false: PatBrokenDown}[tc.breakUp] ||
				!p.PullbackAt.Equal(patT(breakSlot+1)) {
				t.Fatalf("pullback: %+v", p)
			}

			reached := patMore(pulled, tc.targetBar)
			p = lineOne(t, patRun(reached, pivots), tc.kind)
			if p.State != PatTargetReached || !p.StateAt.Equal(patT(breakSlot+2)) {
				t.Fatalf("target: %+v", p)
			}

			stopped := patMore(broken, tc.stopBar)
			p = lineOne(t, patRun(stopped, pivots), tc.kind)
			if p.State != PatStopped || !p.StateAt.Equal(patT(breakSlot+1)) {
				t.Fatalf("stopped: %+v", p)
			}
		})
	}
}

func TestLinePatternLateBreakAndAgainstBias(t *testing.T) {
	tc := lineCases()[0] // ascending triangle, apex at slot 13, cutoff at 9.75
	inside := func(slot int) Bar {
		return patCandleAt(slot, patCandle{"99", "93", "96", "1"})
	}
	// A candle opening at slot 9 closes at slot 10, after the 9.75 cutoff.
	base := lineBaseBars(tc.lastAnchor + 1)
	for slot := tc.lastAnchor + 1; slot < 9; slot++ {
		base = append(base, inside(slot))
	}
	p := lineOne(t, patRun(patMore(base, patCandle{"103", "97", "102", "1"}), tc.pivots), tc.kind)
	if p.State != PatLate || !p.BreakAt.Equal(patT(9)) || !p.Lines.BreakWithBias {
		t.Fatalf("late break = %+v", p)
	}

	// The same close one candle earlier is within the 75% window.
	valid := lineBaseBars(tc.lastAnchor + 1)
	for slot := tc.lastAnchor + 1; slot < 8; slot++ {
		valid = append(valid, inside(slot))
	}
	p = lineOne(t, patRun(patMore(valid, patCandle{"103", "97", "102", "1"}), tc.pivots), tc.kind)
	if p.State != PatBrokenUp || !p.BreakAt.Equal(patT(8)) {
		t.Fatalf("valid break before cutoff = %+v", p)
	}

	// A downward break of an ascending triangle goes against its upward bias.
	bars := patMore(lineBaseBars(tc.lastAnchor+1), patCandle{"91", "89", "90", "1"})
	p = lineOne(t, patRun(bars, tc.pivots), tc.kind)
	if p.State != PatBrokenDown || p.BreakUp || p.Lines.BreakWithBias {
		t.Fatalf("against-bias break = %+v", p)
	}
	wantPatPrice(t, "against-bias target", p.Lines.Target, "77")
	wantPatPrice(t, "against-bias pivot stop", p.Lines.PivotStop, "100")
	wantPatPrice(t, "against-bias line stop", p.Lines.LineStop, "100")
}

func TestLinePatternRectangleWithSlopedEdges(t *testing.T) {
	pivots := linePivots(
		linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "90", 1, 1},
		linePivotSpec{"high", "100", 2, 2}, linePivotSpec{"low", "90.5", 3, 3},
		linePivotSpec{"high", "100", 4, 4},
	)
	bars := patMore(lineBaseBars(5), patCandle{"104", "101", "102", "1"})
	p := lineOne(t, patRun(bars, pivots), PatternRectangle)
	if p.State != PatBrokenUp || !p.BreakAt.Equal(patT(5)) ||
		!p.Lines.Apex.IsZero() {
		t.Fatalf("sloped rectangle breakout = %+v", p)
	}
	wantPatPrice(t, "height", p.Lines.Height, "41/4")
	wantPatPrice(t, "target", p.Lines.Target, "449/4")
	wantPatPrice(t, "pivot stop", p.Lines.PivotStop, "181/2")
	wantPatPrice(t, "line stop", p.Lines.LineStop, "91")
}

func TestLinePatternOverlapKeepsEarlierBreakout(t *testing.T) {
	pivots := linePivots(
		linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "90", 2, 2},
		linePivotSpec{"high", "100", 4, 4}, linePivotSpec{"low", "90", 6, 6},
		linePivotSpec{"high", "100", 8, 8}, linePivotSpec{"low", "90", 10, 12},
	)
	bars := lineBaseBars(9)
	bars = patMore(bars,
		patCandle{"100.5", "99", "99.5", "1"},   // slot 9
		patCandle{"100.5", "89.5", "99.5", "1"}, // slot 10: later pivot low
		patCandle{"101", "99.5", "100.2", "1"},  // slot 11: breakout
		patCandle{"102", "99", "101", "1"},      // slot 12
		patCandle{"102", "99", "101", "1"},      // slot 13
	)
	p := lineOne(t, patRun(bars, pivots), PatternRectangle)
	if p.State != PatBrokenUp || !p.BreakAt.Equal(patT(11)) {
		t.Fatalf("later-confirmed window replaced the breakout: %+v", p)
	}
	wantPatPrice(t, "target", p.Lines.Target, "551/5")
}

func TestLinePatternExpiresAfterApexWithoutBreakout(t *testing.T) {
	tc := lineCases()[0]
	bars := lineBaseBars(tc.lastAnchor + 1)
	for slot := tc.lastAnchor + 1; slot <= 12; slot++ {
		bars = append(bars, patCandleAt(slot, patCandle{"99.5", "98", "99", "1"}))
	}
	if p := lineOne(t, patRun(bars[:len(bars)-1], tc.pivots), tc.kind); p.State != PatForming {
		t.Fatalf("before the apex closed: %+v", p)
	}
	p := lineOne(t, patRun(bars, tc.pivots), tc.kind)
	if p.State != PatExpired || !p.StateAt.Equal(patT(12)) || !p.BreakAt.IsZero() || p.Lines.Target != nil {
		t.Fatalf("expired pattern = %+v", p)
	}
}

func TestLinePatternOverlapPrefersValidEntryOverLate(t *testing.T) {
	pivots := linePivots(
		linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "88", 1, 1},
		linePivotSpec{"high", "100", 2, 2}, linePivotSpec{"low", "90", 3, 3},
		linePivotSpec{"high", "100", 4, 4}, linePivotSpec{"low", "91", 5, 5},
		linePivotSpec{"high", "100", 6, 6}, linePivotSpec{"low", "92", 7, 7},
		linePivotSpec{"high", "100", 8, 8},
	)
	bars := lineBaseBars(9)
	for i := range bars {
		bars[i] = patCandleAt(i, patCandle{"100.5", "97", "99", "1"})
	}
	bars = patMore(bars, patCandle{"103", "99", "102", "1"}) // slot 9 closes at slot 10
	p := lineOne(t, patRun(bars, pivots), PatternAscendingTriangle)
	if p.State != PatBrokenUp || !p.BreakAt.Equal(patT(9)) {
		t.Fatalf("valid entry lost to an overlapping late window: %+v", p)
	}
}

func TestLinePatternOverlapPrefersFormingOverExpired(t *testing.T) {
	pivots := linePivots(
		linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "80", 1, 1},
		linePivotSpec{"high", "100", 2, 2}, linePivotSpec{"low", "90", 3, 3},
		linePivotSpec{"high", "100", 4, 4}, linePivotSpec{"low", "90.5", 5, 5},
		linePivotSpec{"high", "100", 6, 6},
	)
	bars := lineBaseBars(7)
	for i := range bars {
		bars[i] = patCandleAt(i, patCandle{"100", "97", "99", "1"})
	}
	p := lineOne(t, patRun(bars, pivots), PatternAscendingTriangle)
	if p.State != PatForming || p.SecondAt.Equal(patT(4)) {
		t.Fatalf("expired short window suppressed the forming expansion: %+v", p)
	}
	wantLineAnchor(t, "lower left", p.Lines.Lower[0], [2]string{"1", "80"})
	wantLineAnchor(t, "lower right", p.Lines.Lower[1], [2]string{"5", "181/2"})
}

func TestLinePatternRectangleExpiresWhenEdgesCross(t *testing.T) {
	pivots := linePivots(
		linePivotSpec{"high", "100", 0, 0}, linePivotSpec{"low", "99.5", 1, 1},
		linePivotSpec{"high", "100", 2, 2}, linePivotSpec{"low", "99.75", 3, 3},
		linePivotSpec{"high", "100", 4, 4},
	)
	bars := patMore(lineBaseBars(5),
		patCandle{"100.5", "99.5", "100", "1"},  // slot 5: edges meet
		patCandle{"101", "100.1", "100.2", "1"}, // slot 6: lower edge is above resistance
	)
	p := lineOne(t, patRun(bars, pivots), PatternRectangle)
	if p.State != PatExpired || !p.StateAt.Equal(patT(5)) || !p.BreakAt.IsZero() {
		t.Fatalf("crossed rectangle reported a fresh entry: %+v", p)
	}
}

func TestLinePatternNearMisses(t *testing.T) {
	for _, tc := range []struct {
		name  string
		n     int
		specs []linePivotSpec
	}{
		{"ascending with falling lower line", 5, []linePivotSpec{
			{"high", "100", 0, 0}, {"low", "90", 1, 1}, {"high", "100", 2, 2},
			{"low", "86", 3, 3}, {"high", "100", 4, 4},
		}},
		{"descending with rising upper line", 5, []linePivotSpec{
			{"low", "90", 0, 0}, {"high", "98", 1, 1}, {"low", "90", 2, 2},
			{"high", "102", 3, 3}, {"low", "90", 4, 4},
		}},
		{"symmetrical that expands", 5, []linePivotSpec{
			{"high", "100", 0, 0}, {"low", "90", 1, 1}, {"high", "102", 2, 2},
			{"low", "88", 3, 3}, {"high", "104", 4, 4},
		}},
		{"rising wedge without a prior trend", 5, []linePivotSpec{
			{"high", "100", 0, 0}, {"low", "88", 1, 1}, {"high", "102", 2, 2},
			{"low", "92", 3, 3}, {"high", "104", 4, 4},
		}},
		{"falling wedge without a prior trend", 5, []linePivotSpec{
			{"high", "100", 0, 0}, {"low", "86", 1, 1}, {"high", "96", 2, 2},
			{"low", "84", 3, 3}, {"high", "92", 4, 4},
		}},
		{"rectangle with rising parallel lines", 6, []linePivotSpec{
			{"high", "100", 0, 0}, {"low", "88", 1, 1}, {"high", "102", 2, 2},
			{"low", "90", 3, 3}, {"high", "104", 4, 4}, {"low", "92", 5, 5},
		}},
		{"simultaneous highs and lows on one candle", 5, []linePivotSpec{
			{"high", "100", 0, 0}, {"low", "90", 0, 0},
			{"high", "100.2", 2, 2}, {"low", "89.8", 2, 2},
			{"high", "100.4", 4, 4}, {"low", "89.6", 4, 4},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, p := range patRun(lineBaseBars(tc.n), linePivots(tc.specs...)) {
				if p.Lines != nil {
					t.Fatalf("near-miss detected %s: %+v", p.Kind, p)
				}
			}
		})
	}
}
