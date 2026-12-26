package mcp

import (
	"testing"
	"time"
)

func TestHTFTrendLabels(t *testing.T) {
	up := [][4]string{
		barRow("1", "2", "1", "2"),
		barRow("0", "10", "0", "10"),
		barRow("1", "2", "1", "2"),
		barRow("0.5", "20", "0.5", "20"),
		barRow("1", "2", "1", "2"),
	}
	down := [][4]string{
		barRow("7", "10", "7", "10"),
		barRow("5", "20", "5", "20"),
		barRow("6", "8", "6", "8"),
		barRow("0", "10", "0", "10"),
		barRow("2", "7", "2", "7"),
	}
	divergent := [][4]string{
		barRow("1", "2", "1", "2"),
		barRow("0.5", "10", "0.5", "10"),
		barRow("0.8", "2", "0.8", "2"),
		barRow("0.2", "20", "0.2", "20"),
		barRow("0.7", "2", "0.7", "2"),
	}
	for _, tc := range []struct {
		name string
		rows [][4]string
		end  int
		want string
	}{
		{"higher highs and higher lows is up", up, 4, "up"},
		{"one right bar short stays range", up, 3, "range"},
		{"lower highs and lower lows is down", down, 4, "down"},
		{"divergent swings stay range", divergent, 4, "range"},
		{"too few bars is range", up[:3], 2, "range"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := mustStructureBars(t, structStart, 24*time.Hour, tc.rows...)
			if got := htfTrendLabel(testDaily, bars[:tc.end+1], 1); got != tc.want {
				t.Errorf("trend = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestHTFTrendSelectsLastClosedBarAcrossPartialBar(t *testing.T) {
	rows := [][4]string{
		barRow("1", "2", "1", "2"),
		barRow("0", "10", "0", "10"),
		barRow("1", "2", "1", "2"),
		barRow("0.5", "20", "0.5", "20"),
		barRow("1", "2", "1", "2"),
	}
	bars := mustStructureBars(t, structStart, 24*time.Hour, rows...)
	partial := structStart.Add(4*24*time.Hour + 12*time.Hour)
	out := htfTrendAtCutoff(testDaily, bars, partial, 1)
	if out.Trend != "range" || out.CloseAt == nil || !out.CloseAt.Equal(structStart.Add(4*24*time.Hour)) {
		t.Errorf("before last bar closes: %+v, want range closed at day 4", out)
	}
	after := structStart.Add(5 * 24 * time.Hour)
	out = htfTrendAtCutoff(testDaily, bars, after, 1)
	if out.Trend != "up" || out.CloseAt == nil || !out.CloseAt.Equal(after) {
		t.Errorf("after last bar closes: %+v, want up closed at day 5", out)
	}
}

func TestAggregateWeeklyBuildsOnlyCompleteWeeks(t *testing.T) {
	rows := [][4]string{
		barRow("1", "5", "1", "4"),
		barRow("4", "6", "2", "5"),
		barRow("5", "10", "3", "9"),
		barRow("9", "8", "4", "7"),
		barRow("7", "7", "2", "6"),
		barRow("6", "6", "5", "6"),
		barRow("6", "9", "0.5", "8"),
		barRow("8", "12", "6", "10"),
		barRow("10", "11", "7", "9"),
		barRow("9", "13", "8", "11"),
	}
	cutoff := structStart.Add(9 * 24 * time.Hour)
	daily := mustStructureBars(t, structStart, 24*time.Hour, rows[:9]...)
	weekly, established := aggregateWeekly(daily, cutoff)
	if !established {
		t.Fatal("last closed week was not established")
	}
	if len(weekly) != 1 {
		t.Fatalf("weekly bars = %d, want only the complete first week", len(weekly))
	}
	w := weekly[0]
	if !w.openAt.Equal(structStart) || !w.closeAt.Equal(structStart.Add(7*24*time.Hour)) {
		t.Errorf("week times = %v/%v", w.openAt, w.closeAt)
	}
	if w.openText != "1" || w.highText != "10" || w.lowText != "0.5" || w.closeText != "8" {
		t.Errorf("week OHLC = %s/%s/%s/%s, want 1/10/0.5/8", w.openText, w.highText, w.lowText, w.closeText)
	}
	trend := htfTrendAtCutoff(testWeekly, weekly, cutoff, 1)
	if trend.Trend != "range" || trend.CloseAt == nil || !trend.CloseAt.Equal(structStart.Add(7*24*time.Hour)) {
		t.Errorf("weekly trend = %+v", trend)
	}
}
