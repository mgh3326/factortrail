package collectionusage

import (
	"context"
	"testing"
	"time"
)

type fixtureStore struct{ hits []Hit }

func (s *fixtureStore) Record(_ context.Context, hit Hit) error {
	for i := range s.hits {
		if s.hits[i].Kind == hit.Kind && s.hits[i].Collection == hit.Collection {
			s.hits[i].Count++
			s.hits[i].LastUsed = hit.LastUsed
			return nil
		}
	}
	hit.Count = 1
	s.hits = append(s.hits, hit)
	return nil
}

func (s *fixtureStore) Snapshot(context.Context) ([]Hit, error) { return s.hits, nil }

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

func TestUsageSharesHitsThroughStore(t *testing.T) {
	store := &fixtureStore{}
	writer, reader := NewWithStore(store), NewWithStore(store)
	when := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	writer.Record("mcp", "research.kr_candles_1m", when)
	writer.Record("mcp", "research.kr_candles_1m", when.Add(time.Second))
	reader.Refresh(context.Background())
	hits := reader.Snapshot()
	if len(hits) != 1 || hits[0].Kind != "mcp" || hits[0].Count != 2 || !hits[0].LastUsed.Equal(when.Add(time.Second)) {
		t.Fatalf("shared hits = %+v", hits)
	}
}
