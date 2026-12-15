package chartseries

import (
	"math/big"
	"testing"
)

func TestDoubleLevelsUnequalExtremes(t *testing.T) {
	for _, tt := range []struct {
		name, first, neck, second, min, max, stop string
		top                                       bool
	}{
		{"bottom", "88", "99", "87", "105", "111", "2172/25", false},
		{"top", "112", "101", "113", "95", "89", "2828/25", true},
		{"bottom with higher right low", "87", "99", "88", "105", "111", "2197/25", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			levels, ok := DoubleLevels(patRat(tt.first), patRat(tt.neck), patRat(tt.second), tt.top)
			if !ok {
				t.Fatal("valid anchors rejected")
			}
			for name, got := range map[string]string{
				"height": levels.Height.RatString(), "minimum": levels.MinTarget.RatString(),
				"maximum": levels.MaxTarget.RatString(), "stop": levels.Stop.RatString(),
			} {
				want := map[string]string{"height": "12", "minimum": tt.min, "maximum": tt.max, "stop": tt.stop}[name]
				if got != want {
					t.Errorf("%s = %s, want %s", name, got, want)
				}
			}
		})
	}
}

func TestDoubleSwingShapeThresholds(t *testing.T) {
	for _, tt := range []struct {
		near, width int
		want        string
	}{
		{3, 15, DoubleAdam}, {3, 14, DoubleAmbiguous}, {4, 20, DoubleAmbiguous},
		{7, 20, DoubleEve}, {7, 21, DoubleAmbiguous}, {5, 10, DoubleAmbiguous},
		{0, 0, DoubleAmbiguous},
	} {
		if got := doubleSwingShape(tt.near, tt.width); got != tt.want {
			t.Errorf("doubleSwingShape(%d, %d) = %s, want %s", tt.near, tt.width, got, tt.want)
		}
	}
}

func doubleFixture(top bool, firstNear, secondNear int) ([]Bar, []Pivot) {
	candles := make([]patCandle, 38)
	for i := range candles {
		candles[i] = patCandle{"98", "94", "96", "1"}
	}
	candles[0] = patCandle{"130", "120", "125", "1"}
	candles[1] = patCandle{"124", "110", "115", "1"}
	candles[4] = patCandle{"118", "105", "115", "1"}
	candles[5] = patCandle{"113", "101", "102", "1"}
	candles[21] = patCandle{"100", "95", "99", "1"}
	candles[37] = patCandle{"103", "98", "102", "1"}
	for _, leg := range []struct{ at, count int }{{13, firstNear}, {29, secondNear}} {
		for i := range leg.count {
			candles[leg.at-leg.count/2+i][1] = "91"
		}
		candles[leg.at][1] = "90"
	}
	pivots := []Pivot{
		patPiv("high", 0, "130", 2), patPiv("low", 1, "110", 3),
		patPiv("high", 4, "118", 6), patPiv("low", 5, "101", 7),
		patPiv("low", 13, "90", 15), patPiv("high", 21, "100", 23),
		patPiv("low", 29, "90", 31),
	}
	if top {
		mirror := func(s string) string {
			return new(big.Rat).Sub(big.NewRat(200, 1), patRat(s)).RatString()
		}
		for i, c := range candles {
			candles[i][0], candles[i][1], candles[i][2] = mirror(c[1]), mirror(c[0]), mirror(c[2])
		}
		for i := range pivots {
			p := &pivots[i]
			p.Price = mirror(p.Price)
			if p.Kind == "high" {
				p.Kind = "low"
			} else {
				p.Kind = "high"
			}
		}
	}
	return patBars(candles...), pivots
}

func TestDoubleCombinations(t *testing.T) {
	for _, direction := range []string{PatternDoubleBottom, PatternDoubleTop} {
		t.Run(direction, func(t *testing.T) {
			for _, tt := range []struct {
				first, second int
				want          string
			}{
				{1, 1, "adam_adam"}, {1, 6, "adam_eve"},
				{6, 1, "eve_adam"}, {6, 6, "eve_eve"}, {4, 6, DoubleAmbiguous},
			} {
				t.Run(tt.want, func(t *testing.T) {
					bars, pivots := doubleFixture(direction == PatternDoubleTop, tt.first, tt.second)
					p := patOne(t, patRun(bars[:37], pivots), direction)
					if p.State != PatForming || !p.ConfirmedAt.IsZero() {
						t.Fatalf("before breakout: %s %s", p.State, p.ConfirmedAt)
					}
					p = patOne(t, patRun(bars, pivots), direction)
					if p.Double.Combination != tt.want || !p.ConfirmedAt.Equal(patT(38)) {
						t.Fatalf("combination %s, confirmation %v", p.Double.Combination, p.ConfirmedAt)
					}
					wantPatPrice(t, "neckline", p.Neckline, "100")
				})
			}
		})
	}
}

func TestDoubleRejectsMissingTrend(t *testing.T) {
	bars, pivots := doubleFixture(false, 1, 6)
	pivots = pivots[4:]
	for _, p := range patRun(bars, pivots) {
		if p.Kind == PatternDoubleBottom {
			t.Fatal("pattern without prior decline")
		}
	}
	p := patOne(t, DetectPatternsIncludingRejected(patT(len(bars)), bars, pivots), PatternDoubleBottom)
	if p.Rejected != PatRejectedTrend || !p.ConfirmedAt.IsZero() {
		t.Fatalf("rejected candidate: %s, confirmation %v", p.Rejected, p.ConfirmedAt)
	}
}

func TestDoubleRetestWindow(t *testing.T) {
	bars, pivots := doubleFixture(false, 1, 6)
	for i := 0; i < DoubleRetestBars; i++ {
		bars = patMore(bars, patCandle{"104", "100", "103", "1"})
	}
	unfilled := patOne(t, patRun(bars, pivots), PatternDoubleBottom)
	if unfilled.Retest != "unfilled" || !unfilled.PullbackAt.IsZero() {
		t.Fatalf("touch-only retest: %s %v", unfilled.Retest, unfilled.PullbackAt)
	}
	late := patMore(bars, patCandle{"104", "99", "103", "1"})
	if p := patOne(t, patRun(late, pivots), PatternDoubleBottom); p.Retest != "unfilled" {
		t.Fatalf("late retest: %s", p.Retest)
	}
	bars[len(bars)-1].Low = "99"
	filled := patOne(t, patRun(bars, pivots), PatternDoubleBottom)
	if filled.Retest != "filled" || !filled.PullbackAt.Equal(patT(len(bars)-1)) {
		t.Fatalf("10th-bar retest: %s %v", filled.Retest, filled.PullbackAt)
	}
}

func TestDoubleUsesInterveningBarHighAndDeeperLow(t *testing.T) {
	bars, pivots := doubleFixture(false, 1, 6)
	bars[19].High = "101"
	bars[29].Low = "89"
	pivots[len(pivots)-1].Price = "89"
	p := patOne(t, patRun(bars, pivots), PatternDoubleBottom)
	if !p.MiddleAt.Equal(patT(19)) || !p.ConfirmedAt.Equal(patT(38)) {
		t.Fatalf("middle %v, confirmation %v", p.MiddleAt, p.ConfirmedAt)
	}
	wantPatPrice(t, "neckline", p.Neckline, "101")
	wantPatPrice(t, "minimum", p.MinTarget, "107")
	wantPatPrice(t, "maximum", p.MaxTarget, "113")
	wantPatPrice(t, "stop", p.Stop, "2222/25")
}

func TestDoubleInvalidationStopsRetestObservation(t *testing.T) {
	bars, pivots := doubleFixture(false, 1, 6)
	bars = patMore(bars, patCandle{"102", "88", "89", "1"}, patCandle{"104", "99", "103", "1"})
	p := patOne(t, patRun(bars, pivots), PatternDoubleBottom)
	if p.State != PatInvalid || !p.PullbackAt.IsZero() || !p.RetestAt.IsZero() {
		t.Fatalf("invalidation leaves retest evidence: %+v", p)
	}
}
