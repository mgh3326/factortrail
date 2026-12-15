package chartseries

import (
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
