package mcp

import (
	"testing"
	"time"
)

func TestPivotTieRuleAllowsOlderEqualityRejectsNewer(t *testing.T) {
	tieHigh := [][4]string{
		barRow("1", "8", "1", "6"),
		barRow("1.2", "10", "1.2", "8"),
		barRow("1.3", "10", "1.3", "8"),
		barRow("1.4", "8", "1.4", "6"),
	}
	highsRightEqual := [][4]string{
		barRow("1", "8", "1", "6"),
		barRow("1.2", "10", "1.2", "8"),
		barRow("1.3", "10", "1.3", "8"),
		barRow("1.4", "10", "1.4", "8"),
	}
	supportPlateau := [][4]string{
		barRow("2", "3", "2", "3"),
		barRow("1", "4", "1", "4"),
		barRow("1", "5", "1", "5"),
		barRow("2", "6", "2", "6"),
	}
	supportRightEqual := [][4]string{
		barRow("2", "3", "2", "3"),
		barRow("1", "4", "1", "4"),
		barRow("1", "5", "1", "5"),
		barRow("1", "6", "1", "6"),
	}
	for _, tc := range []struct {
		name      string
		rows      [][4]string
		side      string
		want      int
		price     string
		confirmed time.Time
	}{
		{"high plateau second ten confirms at final close", tieHigh, "resistance", 1, "10", structStart.Add(4 * time.Hour)},
		{"high right equality rejects pivot", highsRightEqual, "resistance", 0, "", time.Time{}},
		{"low plateau second one confirms at final close", supportPlateau, "support", 1, "1", structStart.Add(4 * time.Hour)},
		{"low right equality rejects pivot", supportRightEqual, "support", 0, "", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := mustStructureBars(t, structStart, time.Hour, tc.rows...)
			levels, _ := computeLevelsAndFakeouts(bars, 1, 5)
			var got []structureLevelOut
			if tc.side == "resistance" {
				got = levels.Resistance
			} else {
				got = levels.Support
			}
			if len(got) != tc.want {
				t.Fatalf("%s = %+v, want %d", tc.side, got, tc.want)
			}
			if tc.want > 0 && (got[0].Price != tc.price || !got[0].ConfirmedAt.Equal(tc.confirmed)) {
				t.Errorf("level = %+v", got[0])
			}
		})
	}
}

func TestFakeoutDeduplicatesEqualPriceLevelsBeforeTheCap(t *testing.T) {
	rows := [][4]string{
		barRow("8", "9", "7", "8"),
		barRow("8", "10", "7", "8"),
		barRow("8", "9", "7", "8"),
		barRow("8", "10", "7", "8"),
		barRow("8", "9", "7", "8"),
		barRow("8", "11", "7", "8"),
	}
	bars := mustStructureBars(t, structStart, time.Hour, rows...)
	levels, fakeouts := computeLevelsAndFakeouts(bars, 1, 5)
	if len(levels.Resistance) != 2 || levels.Resistance[0].Price != "10" || levels.Resistance[1].Price != "10" {
		t.Fatalf("levels = %+v", levels.Resistance)
	}
	if len(fakeouts) != 1 {
		t.Fatalf("fakeouts = %+v, want one deduplicated event", fakeouts)
	}
	ev := fakeouts[0]
	if ev.Level != "10" || ev.Side != "resistance" || ev.Kind != "one_bar" || !ev.BarTime.Equal(structStart.Add(5*time.Hour)) {
		t.Errorf("fakeout = %+v", ev)
	}
}
