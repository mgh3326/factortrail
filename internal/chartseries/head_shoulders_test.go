package chartseries

import (
	"strconv"
	"testing"
)

func headShouldersBars(inverse bool, shoulder int) []Bar {
	return headShouldersBarsTurns(inverse, []int{84, 90, 80, 100, 85, 110, 96, 120, 100, shoulder})
}

// headShouldersBarsTurns builds the same swing sequence with explicit turn
// prices at slots 0, 2, 6, 10, 14, 18, 22, 26, 30 and 34.
func headShouldersBarsTurns(inverse bool, turns []int) []Bar {
	var bars []Bar
	add := func(high, low, close int) {
		if inverse {
			high, low, close = 210-low, 210-high, 210-close
		}
		bars = append(bars, patCandleAt(len(bars), patCandle{
			strconv.Itoa(high), strconv.Itoa(low), strconv.Itoa(close), "",
		}))
	}
	shoulder := turns[len(turns)-1]
	slots := []int{0, 2, 6, 10, 14, 18, 22, 26, 30, 34}
	for i := 0; i+1 < len(turns); i++ {
		for slot := slots[i]; slot < slots[i+1]; slot++ {
			price := turns[i] + (turns[i+1]-turns[i])*(slot-slots[i])/(slots[i+1]-slots[i])
			switch {
			case slot == slots[i] && i%2 == 1:
				add(price, price-2, price-1)
			case slot == slots[i] && i > 0:
				add(price+2, price, price+1)
			default:
				add(price+1, price-1, price)
			}
		}
	}
	add(shoulder, shoulder-2, shoulder-1)
	add(110, 108, 109)
	add(109, 106, 107)
	add(110, 102, 106) // wick crosses the neckline
	add(108, 102, 104) // close on the neckline
	add(106, 101, 103) // close beyond the neckline (104.5)
	add(106, 101, 102) // pullback
	add(102, 80, 84)   // target reached
	return bars
}

func TestHeadAndShouldersFromConfirmedSwings(t *testing.T) {
	for _, tc := range []struct {
		kind, broken, neck1, neck2, shoulder, head, target string
		inverse                                            bool
	}{
		{PatternHeadAndShoulders, PatBrokenDown, "96", "100", "112", "120", "81", false},
		{PatternInverseHeadAndShoulders, PatBrokenUp, "114", "110", "98", "90", "129", true},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			bars := headShouldersBars(tc.inverse, 112)
			at := func(end int) []Pattern {
				q := Request{From: patT(0), Until: patT(len(bars)), AsOf: patT(end), TF: "1h"}
				return DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots)
			}
			p := patOne(t, at(39), tc.kind)
			if p.State != PatForming || p.HeadAndShoulders.Target != nil || !p.BreakAt.IsZero() {
				t.Fatalf("expected forming through the neckline touch: %+v", p)
			}
			p = patOne(t, at(40), tc.kind)
			if p.State != tc.broken || p.BreakUp != tc.inverse || !p.BreakAt.Equal(patT(39)) ||
				!p.ConfirmedAt.Equal(patT(40)) || !p.PullbackAt.IsZero() {
				t.Fatalf("breakout: %+v", p)
			}
			p = patOne(t, at(42), tc.kind)
			if p.State != PatTargetReached || !p.PullbackAt.Equal(patT(40)) || !p.StateAt.Equal(patT(41)) {
				t.Fatalf("target and pullback: %+v", p)
			}
			l := p.HeadAndShoulders
			if !p.FirstAt.Equal(patT(18)) || !p.MiddleAt.Equal(patT(26)) || !p.SecondAt.Equal(patT(34)) ||
				!l.Neckline[0].At.Equal(patT(22)) || !l.Neckline[1].At.Equal(patT(30)) {
				t.Fatalf("unexpected pattern anchors: %+v, neckline %v", p, l.Neckline)
			}
			wantPatPrice(t, "left neckline anchor", l.Neckline[0].Price, tc.neck1)
			wantPatPrice(t, "right neckline anchor", l.Neckline[1].Price, tc.neck2)
			wantPatPrice(t, "height", l.Height, "22")
			wantPatPrice(t, "target", l.Target, tc.target)
			wantPatPrice(t, "right shoulder stop", l.ShoulderStop, tc.shoulder)
			wantPatPrice(t, "head stop", l.HeadStop, tc.head)

			bars[41] = patCandleAt(41, patCandle{"131", "79", "105", ""})
			if p := patOne(t, at(42), tc.kind); p.State != PatStopped || !p.StateAt.Equal(patT(41)) {
				t.Fatalf("expected stop when both levels are touched: %+v", p)
			}

			bars = headShouldersBars(tc.inverse, 114) // shoulder gap 4 exceeds 15% of 22
			for _, p := range at(42) {
				if p.Kind == tc.kind {
					t.Fatalf("unexpected pattern with unequal shoulders: %+v", p)
				}
			}
		})
	}
}

func TestHeadAndShouldersRejectsShoulderOnOrBeyondNeckline(t *testing.T) {
	for _, tc := range []struct {
		name  string
		turns []int
	}{
		// Neckline (22,100)→(30,50) extrapolates to 125 at the left shoulder
		// (slot 18, 110); at the head (26) and right shoulder (34) both are
		// still above the line.
		{"left shoulder beyond", []int{84, 90, 80, 100, 85, 110, 100, 120, 50, 112}},
		// Neckline (22,40)→(30,103) extrapolates to 134.5 at the right
		// shoulder (slot 34, 112); left (110) and head (120) remain above it.
		{"right shoulder beyond", []int{84, 90, 80, 100, 85, 110, 40, 120, 103, 112}},
		// Neckline (22,100)→(30,80) passes exactly through the left shoulder
		// (slot 18, 110); head and right shoulder remain above it.
		{"shoulder on line", []int{84, 90, 80, 100, 85, 110, 100, 120, 80, 112}},
	} {
		for _, inverse := range []bool{false, true} {
			kind := PatternHeadAndShoulders
			if inverse {
				kind = PatternInverseHeadAndShoulders
			}
			t.Run(tc.name+"/"+kind, func(t *testing.T) {
				bars := headShouldersBarsTurns(inverse, tc.turns)
				q := Request{From: patT(0), Until: patT(len(bars)), AsOf: patT(len(bars)), TF: "1h"}
				pats := DetectPatterns(q.AsOf, bars, Detect(q, bars).Pivots)
				for _, p := range pats {
					if p.Kind == kind {
						t.Fatalf("unexpected %s pattern: %+v", kind, p)
					}
				}
			})
		}
	}
}
