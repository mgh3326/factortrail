package collectionusage

import (
	"context"
	"errors"
	"testing"
	"time"
)

type fixtureStore struct {
	hits   []Hit
	events map[string]bool
	fail   bool
}

func (s *fixtureStore) Record(_ context.Context, hit Hit) error {
	if s.fail {
		return errors.New("offline")
	}
	if s.events == nil {
		s.events = map[string]bool{}
	}
	if s.events[hit.EventID] {
		return nil
	}
	s.events[hit.EventID] = true
	for i := range s.hits {
		if s.hits[i].Kind == hit.Kind && s.hits[i].Collection == hit.Collection {
			s.hits[i].Count++
			if hit.LastUsed.After(s.hits[i].LastUsed) {
				s.hits[i].LastUsed = hit.LastUsed
			}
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

func TestUsageRefreshReplacesPersistedSnapshotAndReconcilesPendingHit(t *testing.T) {
	when := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	store := &fixtureStore{hits: []Hit{{Kind: "mcp", Collection: "research.kr_candles_1m", LastUsed: when, Count: 10}}}
	reader := NewWithStore(store)
	store.fail = true
	reader.Record("mcp", "research.kr_candles_1m", when.Add(time.Second))
	if got := reader.Snapshot()[0].Count; got != 1 {
		t.Fatalf("during outage local count = %d, want 1", got)
	}
	store.fail = false
	reader.Refresh(context.Background())
	if got := reader.Snapshot()[0].Count; got != 11 {
		t.Fatalf("after recovery count = %d, want 11", got)
	}
	store.hits = nil
	reader.Refresh(context.Background())
	if got := reader.Snapshot(); len(got) != 0 {
		t.Fatalf("reset snapshot = %+v, want empty", got)
	}
}

func TestUsageRetriesPersistedEventWithoutDoubleCounting(t *testing.T) {
	store := &fixtureStore{fail: true}
	u := NewWithStore(store)
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	u.Record("board", "research.kr_candles_1m", at)
	store.fail = false
	u.Refresh(context.Background())
	if got := u.Snapshot(); len(got) != 1 || got[0].Count != 1 {
		t.Fatalf("reconciled hits = %+v", got)
	}
	// Simulate an ambiguous write result: replaying the same ID is idempotent.
	store.events = nil
	store.Record(context.Background(), Hit{Kind: "board", Collection: "research.kr_candles_1m", LastUsed: at, EventID: "duplicate", Count: 1})
	store.Record(context.Background(), Hit{Kind: "board", Collection: "research.kr_candles_1m", LastUsed: at, EventID: "duplicate", Count: 1})
	if got := store.hits[0].Count; got != 2 {
		t.Fatalf("idempotent replay count = %d, want 2 total", got)
	}
}
