package mcp

import (
	"slices"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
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

var (
	testHourly = structureSeries{"crypto", "1h"}
	testDaily  = structureSeries{"crypto", "1d"}
	testWeekly = structureSeries{"crypto", "1w"}
)

// testZones are the zones of closed Binance bars by price and forming close; the
// tool tests check the other times.
func testZones(series structureSeries, bars []structureBar) (blocks, gaps structureZonesOut) {
	ob, fvg := board.UntouchedZones("binance", series.tf, bars[len(bars)-1].closeAt, series.bars(bars))
	blocks, gaps = zonesOut(ob, structureZonesPerSide), zonesOut(fvg, structureZonesPerSide)
	for _, side := range [][]structureZoneOut{blocks.Bullish, blocks.Bearish, gaps.Bullish, gaps.Bearish} {
		for i, z := range side {
			side[i] = structureZoneOut{FormedAt: z.FormedAt, ZoneLo: z.ZoneLo, ZoneHi: z.ZoneHi}
		}
	}
	return blocks, gaps
}

func testBlocks(series structureSeries, bars []structureBar) structureZonesOut {
	blocks, _ := testZones(series, bars)
	return blocks
}

func testGaps(series structureSeries, bars []structureBar) structureZonesOut {
	_, gaps := testZones(series, bars)
	return gaps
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
			levels, _ := computeLevelsAndFakeouts(testHourly, bars, tc.pivotLen, 5)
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
	if levels, _ := computeLevelsAndFakeouts(testHourly, bars, 2, 5); len(levels.Support) != 0 {
		t.Fatalf("support confirmed before its right bars: %+v", levels.Support)
	}
	bars = mustStructureBars(t, start, time.Hour, supportRows...)
	levels, _ := computeLevelsAndFakeouts(testHourly, bars, 2, 5)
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
			levels, _ := computeLevelsAndFakeouts(testHourly, bars, 2, 5)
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
			levels, _ := computeLevelsAndFakeouts(testHourly, bars, 2, 5)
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

// A fakeout needs the board's signal: the wick beyond the level and the close
// back inside, both strictly. The kind says where the bar before it closed.
func TestFakeoutConditionsMatchTheBoard(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		side                     string
		prev, high, low, closing string
		want                     string
	}{
		{"resistance one bar", "resistance", "9", "11", "8", "9.5", "one_bar"},
		{"resistance previous close equal", "resistance", "10", "11", "8", "9.5", "one_bar"},
		{"resistance high equal fails", "resistance", "9", "10", "8", "9.5", ""},
		{"resistance close equal fails", "resistance", "9", "11", "8", "10", ""},
		{"resistance two bar", "resistance", "10.5", "11", "9", "9.5", "two_bar"},
		{"resistance close above fails", "resistance", "10.5", "11", "9", "10.5", ""},
		{"resistance opened back inside without a wick", "resistance", "10.5", "9.8", "9", "9.5", ""},
		{"support one bar", "support", "6", "7", "4", "5.5", "one_bar"},
		{"support previous close equal", "support", "5", "7", "4", "5.5", "one_bar"},
		{"support low equal fails", "support", "6", "7", "5", "5.5", ""},
		{"support two bar", "support", "4.5", "6", "4", "5.5", "two_bar"},
		{"support close below fails", "support", "4.5", "6", "4", "4.5", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// One pivot of the side on the second bar, confirmed by the third,
			// whose close is prev.
			rows := [][4]string{barRow("7", "8", "6", "7"), barRow("7", "10", "6", "7"), barRow("7", "8", "6", tc.prev)}
			if tc.side == "support" {
				rows = [][4]string{barRow("7", "8", "6", "7"), barRow("7", "8", "5", "7"), barRow("7", "8", "6", tc.prev)}
			}
			rows = append(rows, barRow(tc.closing, tc.high, tc.low, tc.closing))
			_, got := computeLevelsAndFakeouts(testHourly, mustStructureBars(t, structStart, time.Hour, rows...), 1, 5)
			got = slices.DeleteFunc(got, func(f structureFakeoutOut) bool { return f.Side != tc.side })
			if tc.want == "" && len(got) == 0 {
				return
			}
			if len(got) != 1 || got[0].Kind != tc.want || !got[0].BarTime.Equal(structStart.Add(3*time.Hour)) {
				t.Errorf("fakeouts = %+v, want %q", got, tc.want)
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
	_, fakeouts := computeLevelsAndFakeouts(testHourly, first, 2, 5)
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
	_, got := computeLevelsAndFakeouts(testHourly, bars, 2, 5)
	if len(got) != 20 {
		t.Fatalf("got %d fakeouts, want last 20", len(got))
	}
	if !got[0].BarTime.Equal(structStart.Add(9*time.Hour)) || !got[19].BarTime.Equal(structStart.Add(28*time.Hour)) {
		t.Errorf("first/last fakeout times = %v / %v", got[0].BarTime, got[19].BarTime)
	}
}
