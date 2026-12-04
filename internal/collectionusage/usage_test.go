package collectionusage

import (
	"testing"
	"time"
)

func TestUsageCountsHitsAndKeepsMostRecentTime(t *testing.T) {
	u := New()
	first := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	last := first.Add(time.Minute)
	u.Record("board", "research.kr_candles_1m", last)
	u.Record("board", "research.kr_candles_1m", first)
	hits := u.Snapshot()
	if len(hits) != 1 || hits[0].Count != 2 || !hits[0].LastUsed.Equal(last) {
		t.Fatalf("hits = %+v, want 2 hits and latest time %s", hits, last)
	}
}
