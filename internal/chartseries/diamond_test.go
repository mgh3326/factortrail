package chartseries

import (
	"math/big"
	"strconv"
	"testing"
)

func diamondBars(mirror bool) []Bar {
	type turn struct{ slot, price int }
	turns := []turn{{0, 84}, {2, 90}, {6, 80}, {10, 100}, {14, 85},
		{18, 110}, {22, 100}, {26, 120}, {30, 90}, {34, 116}, {38, 96}}
	var bars []Bar
	add := func(high, low, close int) {
		if mirror {
			high, low, close = 210-low, 210-high, 210-close
		}
		bars = append(bars, patCandleAt(len(bars), patCandle{
			strconv.Itoa(high), strconv.Itoa(low), strconv.Itoa(close), "",
		}))
	}
	for i := 1; i < len(turns); i++ {
		a, b := turns[i-1], turns[i]
		for slot := a.slot; slot < b.slot; slot++ {
			price := a.price + (b.price-a.price)*(slot-a.slot)/(b.slot-a.slot)
			switch {
			case slot == a.slot && i%2 == 0:
				add(price, price-2, price-1)
			case slot == a.slot && i > 1:
				add(price+2, price, price+1)
			default:
				add(price+1, price-1, price)
			}
		}
	}
	add(98, 96, 97)
	add(102, 99, 100)
	add(107, 104, 106) // confirms the last low
	add(114, 97, 110)  // a wick crosses each boundary, close stays inside
	add(107, 96, 98)   // closes below lower right (99)
	add(101, 95, 97)   // touches the broken boundary (99.75)
	add(96, 67, 70)    // reaches the short target (68)
	return bars
}

func TestDiamondDetectedFromConfirmedSwings(t *testing.T) {
	for _, tc := range []struct {
		kind, broken, longTarget, shortTarget string
		upper, lower                          [3]DiamondPoint
		mirror                                bool
	}{
		{kind: PatternDiamondTop, broken: PatBrokenDown, longTarget: "128", shortTarget: "68",
			upper: [3]DiamondPoint{{patT(18), patRat("110")}, {patT(26), patRat("120")}, {patT(34), patRat("116")}},
			lower: [3]DiamondPoint{{patT(22), patRat("100")}, {patT(30), patRat("90")}, {patT(38), patRat("96")}}},
		{kind: PatternDiamondBottom, broken: PatBrokenUp, longTarget: "142", shortTarget: "82", mirror: true,
			upper: [3]DiamondPoint{{patT(22), patRat("110")}, {patT(30), patRat("120")}, {patT(38), patRat("114")}},
			lower: [3]DiamondPoint{{patT(18), patRat("100")}, {patT(26), patRat("90")}, {patT(34), patRat("94")}}},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			bars := diamondBars(tc.mirror)
			at := func(end int) []Pattern {
				q := Request{From: patT(0), Until: patT(45), AsOf: patT(end), TF: "1h"}
				return DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots)
			}
			for _, p := range at(40) {
				if p.Diamond != nil {
					t.Fatalf("diamond before last swing confirmation: %+v", p)
				}
			}
			p := patOne(t, at(42), tc.kind)
			if p.State != PatForming || !p.FormedAt.Equal(patT(41)) || !p.BreakAt.IsZero() || p.Diamond.LongTarget != nil {
				t.Fatalf("forming after wick: %+v", p)
			}
			p = patOne(t, at(43), tc.kind)
			if p.State != tc.broken || p.BreakUp != tc.mirror || !p.BreakAt.Equal(patT(42)) || !p.PullbackAt.IsZero() {
				t.Fatalf("breakout: %+v", p)
			}
			p = patOne(t, at(44), tc.kind)
			if p.State != tc.broken || !p.PullbackAt.Equal(patT(43)) {
				t.Fatalf("pullback: %+v", p)
			}
			p = patOne(t, at(45), tc.kind)
			if p.State != PatTargetReached || !p.StateAt.Equal(patT(44)) || !p.PullbackAt.Equal(patT(43)) {
				t.Fatalf("target: %+v", p)
			}
			l := p.Diamond
			for _, line := range []struct{ got, want DiamondLine }{
				{l.UpperLeft, DiamondLine{tc.upper[0], tc.upper[1]}},
				{l.UpperRight, DiamondLine{tc.upper[1], tc.upper[2]}},
				{l.LowerLeft, DiamondLine{tc.lower[0], tc.lower[1]}},
				{l.LowerRight, DiamondLine{tc.lower[1], tc.lower[2]}},
			} {
				for i, got := range line.got {
					if want := line.want[i]; !got.At.Equal(want.At) || got.Price.Cmp(want.Price) != 0 {
						t.Errorf("line %v, want %v", line.got, line.want)
					}
				}
			}
			wantPatPrice(t, "height", l.Height, "30")
			wantPatPrice(t, "long target", l.LongTarget, tc.longTarget)
			wantPatPrice(t, "short target", l.ShortTarget, tc.shortTarget)
			wantPatPrice(t, "long apex stop", l.LongApexStop, "90")
			wantPatPrice(t, "short apex stop", l.ShortApexStop, "120")
			wantPatPrice(t, "long swing stop", l.LongSwingStop, tc.lower[2].Price.RatString())
			wantPatPrice(t, "short swing stop", l.ShortSwingStop, tc.upper[2].Price.RatString())

			bars[44] = patCandleAt(44, patCandle{"125", "85", "106", ""})
			p = patOne(t, at(45), tc.kind)
			if p.State != PatStopped || !p.StateAt.Equal(patT(44)) {
				t.Fatalf("stop at opposite apex: %+v", p)
			}
		})
	}
}

func TestDiamondRequiresPriorTrendAndContraction(t *testing.T) {
	for _, tc := range []struct {
		name      string
		from, end int
	}{
		{"broadening only without trend", 18, 33},
		{"contracting swings without trend", 18, 42},
		{"broadening only after a trend", 0, 33},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := diamondBars(false)
			q := Request{From: patT(tc.from), Until: patT(45), AsOf: patT(tc.end), TF: "1h"}
			for _, p := range DetectPatterns(q.AsOf, bars[tc.from:], Detect(q, bars).Pivots) {
				if p.Diamond != nil {
					t.Fatalf("unexpected diamond %+v", p)
				}
			}
		})
	}
}

func TestDiamondSwingStopUsesLatestInsideSwingKnownAtBreakout(t *testing.T) {
	bars := diamondBars(false)
	bars[40] = patCandleAt(40, patCandle{"112", "104", "106", ""})
	bars[41] = patCandleAt(41, patCandle{"111", "97", "110", ""})
	q := Request{From: patT(0), Until: patT(45), AsOf: patT(43), TF: "1h"}
	p := patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), PatternDiamondTop)
	if p.State != PatBrokenDown {
		t.Fatalf("expected bearish breakout, got %+v", p)
	}
	wantPatPrice(t, "latest lower swing stop", p.Diamond.ShortSwingStop, "112")
	wantPatPrice(t, "original right anchor", p.Diamond.UpperRight[1].Price, "116")
}

func TestDiamondVolumeLabelsOnBreakout(t *testing.T) {
	for _, tc := range []struct {
		name, expansion, contraction, breakout, want string
	}{
		{"sequence", "30", "10", "25", DiamondVolumeSequence},
		{"no spike on tie", "30", "10", "10", DiamondVolumeHeavy},
		{"spike alone", "10", "10", "25", DiamondVolumeSpike},
		{"neither", "10", "20", "19", DiamondVolumeOther},
		{"missing expansion", "", "10", "25", DiamondVolumeUnknown},
		{"missing contraction", "30", "", "25", DiamondVolumeUnknown},
		{"missing breakout", "30", "10", "", DiamondVolumeUnknown},
		{"zero is observed", "30", "0", "25", DiamondVolumeSequence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := diamondBars(false)
			for i := 18; i < 42; i++ {
				bars[i].Volume = tc.expansion
				if i > 30 {
					bars[i].Volume = tc.contraction
				}
			}
			bars[42].Volume = tc.breakout
			q := Request{From: patT(0), Until: patT(45), AsOf: patT(43), TF: "1h"}
			p := patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), PatternDiamondTop)
			if p.DiamondVolume != tc.want || p.State != PatBrokenDown {
				t.Fatalf("volume = %s, state = %s, want %s and unchanged breakout", p.DiamondVolume, p.State, tc.want)
			}
			q.AsOf = patT(42)
			p = patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), PatternDiamondTop)
			if p.DiamondVolume != DiamondVolumePending {
				t.Fatalf("used future breakout volume: %s", p.DiamondVolume)
			}
		})
	}
}

func TestDiamondDetectionComparesExitsForBothStops(t *testing.T) {
	bars := diamondBars(false)
	bars[42].Open = "107" // neither wick of the entry bar is a post-entry exit
	bars[43].Open = "98"
	bars[44].Open = "96"
	bars = patMore(bars, patCandle{"72", "33", "38", ""})
	bars[45].Open = "70"
	q := Request{From: patT(0), Until: patT(46), AsOf: patT(45), TF: "1h"}
	p := patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), PatternDiamondTop)
	for i, want := range []string{"15/11", "5/3"} {
		trade := p.DiamondTrades[i]
		if trade.Full.State != PatTargetReached || trade.Half.State != DiamondExitHalfOpen {
			t.Fatalf("after T1, trade %d = %+v", i, trade)
		}
		wantPatPrice(t, "full exit", trade.Full.R, want)
		wantPatPrice(t, "realized half while open", trade.Half.R, []string{"15/22", "5/6"}[i])
	}

	q.AsOf = patT(46)
	p = patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), PatternDiamondTop)
	for i, want := range []string{"45/22", "5/2"} {
		trade := p.DiamondTrades[i]
		if trade.Half.State != DiamondExitTargetTwo {
			t.Fatalf("after T2, trade %d = %+v", i, trade)
		}
		wantPatPrice(t, "both halves", trade.Half.R, want)
	}
}

func TestDiamondExitOrderAndBreakeven(t *testing.T) {
	for _, tc := range []struct {
		name               string
		bars               [][4]string
		full, half, fR, hR string
	}{
		{"original stop", [][4]string{{"100", "105", "90", "95"}}, PatStopped, PatStopped, "-1", "-1"},
		{"original stop tie", [][4]string{{"100", "120", "90", "100"}}, PatAmbiguous, PatAmbiguous, "", ""},
		{"breakeven", [][4]string{{"105", "120", "104", "110"}, {"110", "118", "98", "100"}}, PatTargetReached, DiamondExitAtEntry, "2", "1"},
		{"gap through breakeven", [][4]string{{"105", "120", "104", "110"}, {"95", "144", "94", "142"}}, PatTargetReached, DiamondExitAtEntry, "2", "3/4"},
		{"breakeven and T2 tie", [][4]string{{"103", "120", "102", "110"}, {"111", "141", "99", "120"}}, PatTargetReached, PatAmbiguous, "2", "1"},
		{"new stop can follow T1", [][4]string{{"105", "120", "95", "100"}}, PatTargetReached, DiamondExitAtEntry, "2", "1"},
		{"new stop order unclear", [][4]string{{"105", "120", "95", "110"}}, PatTargetReached, PatAmbiguous, "2", "1"},
		{"both targets at open", [][4]string{{"145", "146", "89", "92"}}, PatTargetReached, DiamondExitTargetTwo, "9/2", "9/2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, long := range []bool{true, false} {
				price := func(raw string) *big.Rat {
					p := patRat(raw)
					if !long {
						p.Sub(big.NewRat(200, 1), p)
					}
					return p
				}
				trade := NewDiamondTrade(price("100"), price("90"), patRat("20"), long)
				for i, bar := range tc.bars {
					o, h, l, c := price(bar[0]), price(bar[1]), price(bar[2]), price(bar[3])
					if !long {
						h, l = l, h
					}
					trade.Observe(patT(i), o, h, l, c)
				}
				for _, want := range []struct {
					got    DiamondExit
					key, r string
				}{{trade.Full, tc.full, tc.fR}, {trade.Half, tc.half, tc.hR}} {
					if want.got.State != want.key {
						t.Fatalf("long=%v exit %+v, want %s", long, want.got, want.key)
					}
					if want.r != "" {
						wantPatPrice(t, "R", want.got.R, want.r)
					} else if want.got.R != nil {
						t.Fatalf("ambiguous outcome has R %v", want.got.R)
					}
				}
			}
		})
	}
}

func TestDiamondDetectionDoesNotStopOnSwingBeyondEntry(t *testing.T) {
	bars := diamondBars(false)[:39]
	bars = patMore(bars,
		patCandle{"99", "97", "98", ""},
		patCandle{"101", "97", "99", ""}, // confirmed inner high below the later short entry
		patCandle{"100", "98", "99", ""},
		patCandle{"100", "99", "99.5", ""},
		patCandle{"102", "100", "101", ""},
		patCandle{"103", "101", "102", ""},
		patCandle{"104", "102", "103", ""},
		patCandle{"104", "100", "101.5", ""}, // breaks below the lower boundary
		patCandle{"103", "70", "72", ""},
	)
	bars[47].Open = "101.5"
	q := Request{From: patT(0), Until: patT(48), AsOf: patT(48), TF: "1h"}
	p := patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), PatternDiamondTop)
	if !p.BreakAt.Equal(patT(46)) || p.BreakUp || p.DiamondTrades == nil {
		t.Fatalf("expected short breakout at bar 46, got %+v", p)
	}
	wantPatPrice(t, "short entry", p.DiamondEntry, "203/2")
	wantPatPrice(t, "inner swing", p.Diamond.ShortSwingStop, "101")
	if p.DiamondTrades[0].Full.State != PatTargetReached {
		t.Fatalf("valid apex trade = %+v", p.DiamondTrades[0])
	}
	for _, exit := range []DiamondExit{p.DiamondTrades[1].Full, p.DiamondTrades[1].Half} {
		if exit.State != "invalid_risk" || exit.R != nil || !exit.At.IsZero() {
			t.Fatalf("expected unevaluable inner swing trade, got %+v", exit)
		}
	}
}

// diamondTailBars keeps the shared prefix (slots 0-38) and appends candles
// given as high, low, close. A mirror flips them the way diamondBars does.
func diamondTailBars(mirror bool, candles [][3]string) []Bar {
	bars := diamondBars(mirror)[:39]
	for _, c := range candles {
		high, low, close := c[0], c[1], c[2]
		if mirror {
			high, low, close = diamondMirror(c[1]), diamondMirror(c[0]), diamondMirror(c[2])
		}
		bars = patMore(bars, patCandle{high, low, close, ""})
	}
	return bars
}

func diamondMirror(price string) string {
	r, ok := new(big.Rat).SetString(price)
	if !ok {
		panic("bad price " + price)
	}
	return new(big.Rat).Sub(big.NewRat(210, 1), r).RatString()
}

func directionName(mirror bool) string {
	if mirror {
		return "upward"
	}
	return "downward"
}

// diamondTailCase detects the diamond on the prefix plus candles and checks the
// swing stop that the trade uses: the short stop, or the long stop when mirrored.
func diamondTailCase(t *testing.T, mirror bool, candles [][3]string, breakAt int, want string) Pattern {
	t.Helper()
	bars := diamondTailBars(mirror, candles)
	q := Request{From: patT(0), Until: patT(len(bars)), AsOf: patT(len(bars)), TF: "1h"}
	kind, state := PatternDiamondTop, PatBrokenDown
	if mirror {
		kind, state = PatternDiamondBottom, PatBrokenUp
	}
	p := patOne(t, DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots), kind)
	if p.State != state || !p.BreakAt.Equal(patT(breakAt)) {
		t.Fatalf("breakout: %+v, want %s at slot %d", p, state, breakAt)
	}
	got := p.Diamond.ShortSwingStop
	if mirror {
		got, want = p.Diamond.LongSwingStop, diamondMirror(want)
	}
	wantPatPrice(t, "swing stop", got, want)
	return p
}

// Inner highs 108 (slot 41) and 110 (slot 45) are both confirmed before the
// downward breakout at slot 48. The later swing is the stop, although 108 is
// tighter than the pattern's own 116. The mirror checks the lows.
func TestDiamondSwingStopTakesLatestInnerSwing(t *testing.T) {
	candles := [][3]string{
		{"102", "99", "100"}, {"104", "100", "103"}, {"108", "103", "106"},
		{"105", "101", "102"}, {"103", "100", "100.5"}, {"106", "102", "104"},
		{"110", "104", "108"}, {"107", "103", "105"}, {"106", "104", "105"},
		{"106", "70", "102"},
	}
	for _, mirror := range []bool{false, true} {
		t.Run(directionName(mirror), func(t *testing.T) {
			diamondTailCase(t, mirror, candles, 48, "110")
		})
	}
}

// Same shape as above with the two inner highs swapped: the later swing is
// tighter, and it replaces the earlier wider one.
func TestDiamondSwingStopLaterTighterSwingReplaces(t *testing.T) {
	candles := [][3]string{
		{"102", "99", "100"}, {"104", "100", "103"}, {"110", "103", "106"},
		{"105", "101", "102"}, {"103", "100", "100.5"}, {"106", "102", "104"},
		{"108", "104", "108"}, {"107", "103", "105"}, {"106", "104", "105"},
		{"106", "70", "102"},
	}
	for _, mirror := range []bool{false, true} {
		t.Run(directionName(mirror), func(t *testing.T) {
			diamondTailCase(t, mirror, candles, 48, "108")
		})
	}
}

// The inner high 110 at slot 45 is confirmed at the close of slot 47, after
// the breakout bar at slot 46 closes. It is ignored, so 108 stays.
func TestDiamondSwingStopSkipsSwingConfirmedAfterBreakout(t *testing.T) {
	candles := [][3]string{
		{"102", "99", "100"}, {"104", "100", "103"}, {"108", "103", "106"},
		{"105", "101", "102"}, {"103", "100", "100.5"}, {"106", "102", "104"},
		{"110", "104", "108"},
		{"107", "100", "101"}, // closes below the lower line (102): breakout
		{"106", "95", "96"},
	}
	for _, mirror := range []bool{false, true} {
		t.Run(directionName(mirror), func(t *testing.T) {
			diamondTailCase(t, mirror, candles, 46, "108")
		})
	}
}

// The high 112 at slot 45 is above the upper right line (110.5) there, so it
// is outside the lines and skipped. It does not reset the stop, which stays 108.
func TestDiamondSwingStopSkipsSwingOutsideLines(t *testing.T) {
	candles := [][3]string{
		{"102", "99", "100"}, {"104", "100", "103"}, {"108", "103", "106"},
		{"105", "101", "102"}, {"103", "100", "100.5"}, {"106", "102", "104"},
		{"112", "104", "108"},
		{"107", "103", "105"}, {"106", "104", "105"},
		{"106", "70", "102"},
	}
	for _, mirror := range []bool{false, true} {
		t.Run(directionName(mirror), func(t *testing.T) {
			diamondTailCase(t, mirror, candles, 48, "108")
		})
	}
}

// The latest inner high is 102 at slot 46, on the lower line (102 at that
// slot, inclusive). It is below the entry at 103, so the stop has no positive
// risk. There is no fallback to the older 108 at slot 41, which would be valid.
func TestDiamondSwingStopLatestOnWrongSideIsInvalidRisk(t *testing.T) {
	candles := [][3]string{
		{"102", "99", "100"}, {"104", "100", "103"}, {"108", "103", "106"},
		{"105", "101", "102"}, {"103", "100", "100.5"}, {"101", "100.5", "101"},
		{"101.5", "101", "101.5"}, {"102", "101.5", "102.5"},
		{"101.8", "102", "103"}, {"101.9", "102.5", "103.8"},
		{"103", "101", "103"}, // closes below the lower line (104.25): breakout
	}
	for _, mirror := range []bool{false, true} {
		t.Run(directionName(mirror), func(t *testing.T) {
			p := diamondTailCase(t, mirror, candles, 49, "102")
			if p.DiamondTrades == nil {
				t.Fatalf("no trades: %+v", p)
			}
			if exit := p.DiamondTrades[1].Full; exit.State != DiamondExitInvalidRisk || exit.R != nil {
				t.Fatalf("latest swing trade = %+v, want %s", exit, DiamondExitInvalidRisk)
			}
		})
	}
}
