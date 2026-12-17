package mcp

import (
	"testing"
	"time"
)

func TestAggregateWeeklyReportsUnestablishedLatestWeek(t *testing.T) {
	rows := [][4]string{}
	for range 13 {
		rows = append(rows, barRow("1", "2", "1", "1"))
	}
	cutoff := structStart.Add(14 * 24 * time.Hour)
	daily := mustStructureBars(t, structStart, 24*time.Hour, rows...)
	weekly, established := aggregateWeekly(daily, cutoff)
	if established {
		t.Fatalf("established = true, want false when the newest closed week is missing a day")
	}
	if len(weekly) != 1 {
		t.Fatalf("weekly bars = %d, want only the complete older week", len(weekly))
	}
}
