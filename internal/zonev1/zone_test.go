package zonev1

import (
	"math/big"
	"testing"
)

func rat(s string) *big.Rat {
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return r
}

func candle(at int64, prices ...string) Bar {
	return Bar{at, rat(prices[0]), rat(prices[1]), rat(prices[2]), rat(prices[3])}
}

func detect(t *testing.T, bars []Bar) []Zone {
	t.Helper()
	z, err := Detect(bars)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

func values(t *testing.T, z Zone, hours []Bar) Touch {
	t.Helper()
	v, err := z.Values(hours)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func resolve(t *testing.T, z Zone, v Touch, minutes []Bar, cutoff int64) Outcome {
	t.Helper()
	o, err := z.Resolve(v, minutes, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	return o
}

func formation() []Bar {
	// Top 105, mid 103, bottom 101, average 102.5, stop 100.45.
	return []Bar{
		candle(0, "101", "101", "100.45", "101"),
		candle(hour, "101", "106", "101", "105"),
		candle(2*hour, "105", "106.6", "105", "106"),
	}
}

func oneZone(t *testing.T, bars []Bar) Zone {
	t.Helper()
	z := detect(t, bars)
	if len(z) != 1 {
		t.Fatalf("got %d zones, want 1", len(z))
	}
	return z[0]
}

func TestTouchBoundaries(t *testing.T) {
	for _, tc := range []struct {
		name, stop, b3High, reason string
	}{
		{"exact stop percent and reward", "100.45", "106.6", ""},
		{"stop reason first", "100.46", "105", "stop_too_small"},
		{"target reason second", "100.45", "105", "target_not_above_zone"},
		{"reward reason third", "100.45", "106.59", "reward_too_small"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := formation()
			bars[0].Low, bars[2].High = rat(tc.stop), rat(tc.b3High)
			bars[2].Close = bars[2].Open
			z := oneZone(t, bars)
			provisional := values(t, z, bars)
			if provisional.TouchOpen != nil {
				t.Fatal("formation has a touch")
			}
			p := z.Plan()
			bars = append(bars, candle(p.ConfirmedAt, "106", "999", "105", "106"))
			got := values(t, z, bars)
			if got.TouchOpen == nil || *got.TouchOpen != p.ConfirmedAt || got.T1.Cmp(rat(tc.b3High)) != 0 {
				t.Fatalf("touch did not exclude touching high: %+v", got)
			}
			if got.Reason != tc.reason || got.Eligible != (tc.reason == "") {
				t.Fatalf("eligibility = %v/%s", got.Eligible, got.Reason)
			}
			if tc.reason == "" && (p.StopPercent.Cmp(rat("2")) != 0 || got.Reward.Cmp(rat("2")) != 0) {
				t.Fatalf("thresholds = %s and %s, want exactly 2", p.StopPercent, got.Reward)
			}
		})
	}
}

func TestMissingFormationHour(t *testing.T) {
	for _, missing := range []int{1, 2} {
		bars := formation()
		for i := missing; i < len(bars); i++ {
			bars[i].At += hour
		}
		if got := detect(t, bars); len(got) != 0 {
			t.Errorf("missing hour before bar %d detected %d zones", missing, len(got))
		}
	}
}

func TestAnchorBoundary(t *testing.T) {
	for _, tc := range []struct {
		distance int
		want     string
	}{
		{48, "95"}, {49, "100.45"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			const b1 = 52
			bars := make([]Bar, 0, b1+3)
			for i := 0; i < b1; i++ {
				bar := candle(int64(i)*hour, "105", "106", "101", "105")
				if i == b1-tc.distance {
					bar.Low = rat("95")
				}
				bars = append(bars, bar)
			}
			for _, bar := range formation() {
				bar.At += b1 * hour
				bars = append(bars, bar)
			}
			z := oneZone(t, bars)
			if got := z.Plan().Stop; got.Cmp(rat(tc.want)) != 0 {
				t.Fatalf("distance %d: stop = %s, want %s", tc.distance, got, tc.want)
			}
		})
	}
}

func TestInvalidBars(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func([]Bar)
	}{
		{"out of order", func(b []Bar) { b[0], b[1] = b[1], b[0] }},
		{"duplicate", func(b []Bar) { b[1].At = b[0].At }},
		{"unaligned", func(b []Bar) { b[0].At++ }},
		{"zero open", func(b []Bar) { b[0].Open = rat("0") }},
		{"negative low", func(b []Bar) { b[0].Low = rat("-1") }},
		{"zero high", func(b []Bar) { b[0].High = rat("0") }},
		{"negative close", func(b []Bar) { b[0].Close = rat("-1") }},
		{"missing price", func(b []Bar) { b[0].Low = nil }},
		{"inverted range", func(b []Bar) { b[0].High = rat("1") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hours := formation()
			z := oneZone(t, hours)
			tv := values(t, z, hours)
			tc.change(hours)
			if got, err := Detect(hours); err == nil || got != nil {
				t.Fatalf("Detect got %v, %v", got, err)
			}
			if got, err := z.Values(hours); err == nil || got != (Touch{}) {
				t.Fatalf("Values got %v, %v", got, err)
			}
			start := z.Plan().ConfirmedAt
			minutes := []Bar{candle(start, "106", "107", "106", "106"), candle(start+minute, "106", "107", "106", "106")}
			tc.change(minutes)
			if got, err := z.Resolve(tv, minutes, start+2*minute); err == nil || got.State != "" {
				t.Fatalf("Resolve got %v, %v", got, err)
			}
		})
	}
}

func TestMinuteOrdering(t *testing.T) {
	for _, tc := range []struct {
		name                    string
		minutes                 [][]string
		state, exit             string
		fills                   int
		exitReasons, exitPrices []string
	}{
		{
			name:    "T1 in first fill minute is ignored",
			minutes: [][]string{{"106", "108", "104", "106"}},
			state:   Open, fills: 1,
		},
		{
			name:    "initial stop wins against T1",
			minutes: [][]string{{"106", "106", "104", "106"}, {"106", "108", "100", "102"}},
			state:   Closed, exit: "stopped", fills: 3,
			exitReasons: []string{"stop"}, exitPrices: []string{"100.45"},
		},
		{
			name:    "T1 minute returns to average paid even when T2 is reached",
			minutes: [][]string{{"106", "106", "104", "106"}, {"104", "109", "104", "106"}},
			state:   Closed, exit: "t1_be", fills: 1,
			exitReasons: []string{"target1", "breakeven"}, exitPrices: []string{"106.6", "105"},
		},
		{
			name:    "open below stop prices fills and stop at open",
			minutes: [][]string{{"99", "102", "98", "101"}},
			state:   Closed, exit: "stopped", fills: 3,
			exitReasons: []string{"stop"}, exitPrices: []string{"99"},
		},
		{
			name:    "rung first reached in T1 minute is cancelled",
			minutes: [][]string{{"103.5", "104", "103.25", "103.5"}, {"106", "108", "102.5", "106"}},
			state:   Closed, exit: "t1_be", fills: 1,
			exitReasons: []string{"target1", "breakeven"}, exitPrices: []string{"106.6", "103.5"},
		},
		{
			name:    "T1 minute prices T2 at its level even with a higher open",
			minutes: [][]string{{"106", "106", "104", "106"}, {"109", "110", "106", "109"}},
			state:   Closed, exit: "t1_t2", fills: 1,
			exitReasons: []string{"target1", "target2"}, exitPrices: []string{"109", "108.2"},
		},
		{
			name:    "later breakeven uses lower open and wins against T2",
			minutes: [][]string{{"106", "106", "104", "106"}, {"106", "107", "106", "106"}, {"104", "109", "104", "108"}},
			state:   Closed, exit: "t1_be", fills: 1,
			exitReasons: []string{"target1", "breakeven"}, exitPrices: []string{"106.6", "104"},
		},
		{
			name:    "later T2 uses higher open",
			minutes: [][]string{{"106", "106", "104", "106"}, {"106", "107", "106", "106"}, {"109", "110", "106", "109"}},
			state:   Closed, exit: "t1_t2", fills: 1,
			exitReasons: []string{"target1", "target2"}, exitPrices: []string{"106.6", "109"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			hours := formation()
			z := oneZone(t, hours)
			start := z.Plan().ConfirmedAt
			bars := make([]Bar, len(tc.minutes))
			for i, prices := range tc.minutes {
				bars[i] = candle(start+int64(i)*minute, prices...)
			}
			got := resolve(t, z, values(t, z, hours), bars, start+int64(len(bars))*minute)
			if got.State != tc.state || got.Exit != tc.exit || len(got.Fills) != tc.fills || len(got.Exits) != len(tc.exitReasons) {
				t.Fatalf("got %+v", got)
			}
			weights := []string{"1/4", "1/4", "1/2"}
			for i, fill := range got.Fills {
				if fill.Reason != "rung" || fill.Weight.Cmp(rat(weights[i])) != 0 {
					t.Errorf("fill %d = %+v", i, fill)
				}
				if tc.exitPrices != nil && tc.exitPrices[0] == "99" && fill.Price.Cmp(rat("99")) != 0 {
					t.Errorf("fill %d price = %v, want 99", i, fill.Price)
				}
			}
			for i, e := range got.Exits {
				if e.Reason != tc.exitReasons[i] || e.Price.Cmp(rat(tc.exitPrices[i])) != 0 {
					t.Errorf("exit %d = %+v, want %s at %s", i, e, tc.exitReasons[i], tc.exitPrices[i])
				}
			}
		})
	}
}

func TestMinuteGaps(t *testing.T) {
	hours := formation()
	z := oneZone(t, hours)
	tv := values(t, z, hours)
	start := z.Plan().ConfirmedAt
	fill := candle(start, "106", "106", "104", "106")
	stop := candle(start+minute, "104", "104", "100", "101")
	later := candle(start+3*minute, "101", "103", "101", "102")
	for _, tc := range []struct {
		name   string
		bars   []Bar
		cutoff int64
		state  string
	}{
		{"unknown next minute", []Bar{fill}, start + minute, Open},
		{"before exit", []Bar{fill, later}, start + 4*minute, GapMinutes},
		{"missing at cutoff", []Bar{fill}, start + 2*minute, GapMinutes},
		{"after final exit", []Bar{fill, stop, later}, start + 4*minute, Closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := resolve(t, z, tv, tc.bars, tc.cutoff)
			if got.State != tc.state {
				t.Fatalf("state = %s, want %s", got.State, tc.state)
			}
			if tc.state == Closed {
				if got.Exit != "stopped" || got.GrossR.Cmp(rat("-1")) != 0 {
					t.Fatalf("terminal result %+v", got)
				}
			} else if got.GrossR != nil || got.NetR != nil {
				t.Fatalf("state %s has returns", got.State)
			}
		})
	}
}

func TestRestoreRebuildsTheDetectedZone(t *testing.T) {
	bars := formation()
	z := oneZone(t, bars)
	p := z.Plan()
	restored, err := Restore(p.FormedOpen, p.Top, p.Bottom, p.Stop, bars[2].High)
	if err != nil {
		t.Fatal(err)
	}
	got := restored.Plan()
	if got.FormedOpen != p.FormedOpen || got.ConfirmedAt != p.ConfirmedAt {
		t.Fatalf("times %+v, want %+v", got, p)
	}
	for i, price := range []*big.Rat{got.Top, got.Mid, got.Bottom, got.Stop, got.Average, got.Risk, got.StopPercent} {
		want := []*big.Rat{p.Top, p.Mid, p.Bottom, p.Stop, p.Average, p.Risk, p.StopPercent}[i]
		if price.Cmp(want) != 0 {
			t.Fatalf("price %d = %s, want %s", i, price, want)
		}
	}
	bars = append(bars, candle(p.ConfirmedAt, "106", "999", "105", "106"))
	a, b := values(t, z, bars), values(t, restored, bars)
	if a.T1.Cmp(b.T1) != 0 || a.Reward.Cmp(b.Reward) != 0 || a.Reason != b.Reason || *a.TouchOpen != *b.TouchOpen {
		t.Fatalf("values %+v, want %+v", b, a)
	}
}

func TestRestoreRefusesPricesThatAreNotAZone(t *testing.T) {
	for name, c := range map[string][]string{
		"unaligned":      {"1", "105", "101", "100", "106"},
		"missing price":  {"0", "105", "101", "", "106"},
		"zero stop":      {"0", "105", "101", "0", "106"},
		"inverted edges": {"0", "101", "105", "100", "106"},
		"stop above":     {"0", "105", "101", "102", "106"},
	} {
		price := func(s string) *big.Rat {
			if s == "" {
				return nil
			}
			return rat(s)
		}
		at := int64(0)
		if c[0] == "1" {
			at = 1
		}
		if _, err := Restore(at, price(c[1]), price(c[2]), price(c[3]), price(c[4])); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
