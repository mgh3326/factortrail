package mcp

import (
	"math/big"
	"testing"
	"time"
)

func barRow(o, h, l, c string) [4]string { return [4]string{o, h, l, c} }

func mustStructureBars(t *testing.T, start time.Time, step time.Duration, rows ...[4]string) []structureBar {
	t.Helper()
	raw := make([]chartBarOut, 0, len(rows))
	for i, r := range rows {
		open := start.Add(time.Duration(i) * step)
		raw = append(raw, chartBarOut{
			OpenAt: open, CloseAt: open.Add(step),
			Open: r[0], High: r[1], Low: r[2], Close: r[3],
		})
	}
	bars, err := structureBarsFrom(raw)
	if err != nil {
		t.Fatal(err)
	}
	return bars
}

func ratOf(t *testing.T, s string) *big.Rat {
	t.Helper()
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		t.Fatalf("bad decimal %q", s)
	}
	return r
}

var structStart = time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)

func TestStructurePivotConfirmationTiming(t *testing.T) {
	highRows := [][4]string{
		barRow("1", "2", "0", "1"),
		barRow("1", "3", "0.5", "2"),
		barRow("1", "10", "1", "2"),
		barRow("1", "4", "1", "3"),
		barRow("1", "2", "0.5", "2"),
	}
	start := structStart
	for _, tc := range []struct {
		name      string
		pivotLen  int
		count     int
		want      int
		confirmed time.Time
		pivotTime time.Time
	}{
		{"pivot_len 2 not confirmed one bar early", 2, 4, 0, time.Time{}, time.Time{}},
		{"pivot_len 2 confirmed at fifth close", 2, 5, 1, start.Add(5 * time.Hour), start.Add(2 * time.Hour)},
		{"pivot_len 1 confirmed at fourth close", 1, 5, 1, start.Add(4 * time.Hour), start.Add(2 * time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := mustStructureBars(t, start, time.Hour, highRows[:tc.count]...)
			levels, _ := computeLevelsAndFakeouts(bars, tc.pivotLen, 5)
			if len(levels.Resistance) != tc.want || len(levels.Support) != 0 {
				t.Fatalf("levels = %+v, want %d resistance and no support", levels, tc.want)
			}
			if tc.want == 0 {
				return
			}
			lv := levels.Resistance[0]
			if lv.Price != "10" || !lv.PivotTime.Equal(tc.pivotTime) || !lv.ConfirmedAt.Equal(tc.confirmed) || lv.Broken {
				t.Errorf("level = %+v", lv)
			}
		})
	}

	supportRows := [][4]string{
		barRow("5", "6", "4", "5"),
		barRow("5", "6", "3", "5"),
		barRow("5", "6", "1", "5"),
		barRow("5", "6", "2", "5"),
		barRow("5", "6", "2.5", "5"),
	}
	bars := mustStructureBars(t, start, time.Hour, supportRows[:4]...)
	if levels, _ := computeLevelsAndFakeouts(bars, 2, 5); len(levels.Support) != 0 {
		t.Fatalf("support confirmed before its right bars: %+v", levels.Support)
	}
	bars = mustStructureBars(t, start, time.Hour, supportRows...)
	levels, _ := computeLevelsAndFakeouts(bars, 2, 5)
	if len(levels.Support) != 1 || len(levels.Resistance) != 0 {
		t.Fatalf("support levels = %+v", levels)
	}
	lv := levels.Support[0]
	if lv.Price != "1" || !lv.PivotTime.Equal(start.Add(2*time.Hour)) || !lv.ConfirmedAt.Equal(start.Add(5*time.Hour)) || lv.Broken {
		t.Errorf("support level = %+v", lv)
	}
}

func TestStructureLevelsBrokenByLaterClose(t *testing.T) {
	base := [][4]string{
		barRow("1", "2", "0", "1"),
		barRow("1", "3", "0.5", "2"),
		barRow("1", "10.50", "1", "2"),
		barRow("1", "4", "1", "3"),
		barRow("1", "2", "0.5", "2"),
	}
	for _, tc := range []struct {
		name   string
		extra  [4]string
		broken bool
	}{
		{"close beyond resistance breaks it", barRow("9", "12", "8", "10.75"), true},
		{"wick beyond resistance does not break it", barRow("9.5", "12", "8", "9.75"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := append(append([][4]string{}, base...), tc.extra)
			bars := mustStructureBars(t, structStart, time.Hour, rows...)
			levels, _ := computeLevelsAndFakeouts(bars, 2, 5)
			if len(levels.Resistance) != 1 {
				t.Fatalf("resistance = %+v", levels.Resistance)
			}
			lv := levels.Resistance[0]
			if lv.Price != "10.50" || lv.Broken != tc.broken {
				t.Fatalf("level = %+v, want broken %v", lv, tc.broken)
			}
			if tc.broken {
				want := structStart.Add(6 * time.Hour)
				if lv.BrokenAt == nil || !lv.BrokenAt.Equal(want) {
					t.Errorf("broken_at = %v, want %v", lv.BrokenAt, want)
				}
			} else if lv.BrokenAt != nil {
				t.Errorf("unbroken has broken_at %v", lv.BrokenAt)
			}
		})
	}

	supportBase := [][4]string{
		barRow("5", "6", "4", "5"),
		barRow("5", "6", "3", "5"),
		barRow("5", "6", "1", "5"),
		barRow("5", "6", "2", "5"),
		barRow("5", "6", "2.5", "5"),
	}
	for _, tc := range []struct {
		name   string
		extra  [4]string
		broken bool
	}{
		{"close below support breaks it", barRow("1.5", "2", "0.5", "0.8"), true},
		{"wick below support does not break it", barRow("1.5", "2", "0.5", "1.2"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows := append(append([][4]string{}, supportBase...), tc.extra)
			bars := mustStructureBars(t, structStart, time.Hour, rows...)
			levels, _ := computeLevelsAndFakeouts(bars, 2, 5)
			if len(levels.Support) != 1 {
				t.Fatalf("support = %+v", levels.Support)
			}
			lv := levels.Support[0]
			if lv.Broken != tc.broken {
				t.Fatalf("support = %+v, want broken %v", lv, tc.broken)
			}
			if tc.broken && (lv.BrokenAt == nil || !lv.BrokenAt.Equal(structStart.Add(6*time.Hour))) {
				t.Errorf("broken_at = %v", lv.BrokenAt)
			}
			if !tc.broken && lv.BrokenAt != nil {
				t.Errorf("unbroken support has broken_at %v", lv.BrokenAt)
			}
		})
	}
}

func TestFakeoutConditionsMatchOverlay(t *testing.T) {
	table := []struct {
		name     string
		side     string
		prev     string
		high     string
		low      string
		closing  string
		level    string
		one, two bool
	}{
		{"resistance one bar", "resistance", "9", "11", "8", "9.5", "10", true, false},
		{"resistance one bar previous close equal", "resistance", "10", "11", "8", "9.5", "10", true, false},
		{"resistance one bar high equal fails", "resistance", "9", "10", "8", "9.5", "10", false, false},
		{"resistance one bar close equal fails", "resistance", "9", "11", "8", "10", "10", false, false},
		{"resistance two bar", "resistance", "10.5", "11", "9", "9.5", "10", false, true},
		{"resistance two bar close above fails", "resistance", "10.5", "11", "9", "10.5", "10", false, false},
		{"support one bar", "support", "6", "7", "4", "5.5", "5", true, false},
		{"support one bar previous close equal", "support", "5", "7", "4", "5.5", "5", true, false},
		{"support one bar low equal fails", "support", "6", "7", "5", "5.5", "5", false, false},
		{"support two bar", "support", "4.5", "6", "4", "5.5", "5", false, true},
		{"support two bar close below fails", "support", "4.5", "6", "4", "4.5", "5", false, false},
	}
	for _, tc := range table {
		t.Run(tc.name, func(t *testing.T) {
			one, two := fakeoutMatches(
				ratOf(t, tc.prev), ratOf(t, tc.high), ratOf(t, tc.low), ratOf(t, tc.closing),
				ratOf(t, tc.level), tc.side,
			)
			if one != tc.one || two != tc.two {
				t.Errorf("one=%v two=%v, want %v/%v", one, two, tc.one, tc.two)
			}
		})
	}
}

func TestFakeoutCollectionUsesActiveLevelsAndKeepsLast20(t *testing.T) {
	base := [][4]string{
		barRow("1", "2", "0", "1"),
		barRow("1", "3", "0.5", "2"),
		barRow("1", "10", "1", "2"),
		barRow("1", "4", "1", "3"),
		barRow("1", "2", "0.5", "2"),
	}
	rows := append(append([][4]string{}, base...), barRow("9", "11", "8", "9.5"))
	first := mustStructureBars(t, structStart, time.Hour, rows...)
	_, fakeouts := computeLevelsAndFakeouts(first, 2, 5)
	if len(fakeouts) != 1 {
		t.Fatalf("fakeouts = %+v, want 1", fakeouts)
	}
	ev := fakeouts[0]
	if !ev.BarTime.Equal(structStart.Add(5*time.Hour)) || ev.Level != "10" || ev.Side != "resistance" || ev.Kind != "one_bar" {
		t.Errorf("fakeout = %+v", ev)
	}

	rows = append([][4]string{}, base...)
	for range 24 {
		rows = append(rows, barRow("9.5", "11", "9", "9.5"))
	}
	bars := mustStructureBars(t, structStart, time.Hour, rows...)
	_, got := computeLevelsAndFakeouts(bars, 2, 5)
	if len(got) != 20 {
		t.Fatalf("got %d fakeouts, want last 20", len(got))
	}
	if !got[0].BarTime.Equal(structStart.Add(9*time.Hour)) || !got[19].BarTime.Equal(structStart.Add(28*time.Hour)) {
		t.Errorf("first/last fakeout times = %v / %v", got[0].BarTime, got[19].BarTime)
	}
}
