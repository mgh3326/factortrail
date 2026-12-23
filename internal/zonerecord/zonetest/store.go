package zonetest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/zonerecord"
)

type key struct {
	rule, symbol string
	formed       int64
}

// Store keeps zone records in memory with the unique keys and the foreign key
// of the tables: a second write of a key is dropped.
type Store struct {
	// Err, when set, is returned by every read and write.
	Err error
	// Taken are the symbols whose lock another process holds.
	Taken map[string]bool

	mu         sync.Mutex
	scans      map[string]map[string][]time.Time // rule, symbol
	candidates map[key]zonerecord.Candidate
	outcomes   map[key]zonerecord.Outcome
	writeCalls int
}

// NewStore returns an empty store.
func NewStore() *Store {
	return &Store{
		scans:      map[string]map[string][]time.Time{},
		candidates: map[key]zonerecord.Candidate{},
		outcomes:   map[key]zonerecord.Outcome{},
	}
}

// Close satisfies the command's store.
func (s *Store) Close() {}

// WriteCalls counts the calls of RecordZones.
func (s *Store) WriteCalls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.writeCalls
}

// Rows counts the stored rows of all three kinds.
func (s *Store) Rows() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.candidates) + len(s.outcomes)
	for _, bySymbol := range s.scans {
		for _, through := range bySymbol {
			n += len(through)
		}
	}
	return n
}

// HoursThrough returns the latest scan of a symbol, zero without one.
func (s *Store) HoursThrough(symbol string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.through(zonerecord.Rule, symbol)
}

func (s *Store) through(rule, symbol string) time.Time {
	var latest time.Time
	for _, t := range s.scans[rule][symbol] {
		if t.After(latest) {
			latest = t
		}
	}
	return latest
}

// Records returns every candidate with its outcome, ordered by symbol and
// formation.
func (s *Store) Records() []zonerecord.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []zonerecord.Record
	for k, c := range s.candidates {
		record := zonerecord.Record{Candidate: c}
		if o, ok := s.outcomes[k]; ok {
			record.Outcome = &o
		}
		out = append(out, record)
	}
	Sort(out)
	return out
}

// Sort orders records by symbol and formation.
func Sort(records []zonerecord.Record) {
	slices.SortFunc(records, func(a, b zonerecord.Record) int {
		if a.Symbol != b.Symbol {
			if a.Symbol < b.Symbol {
				return -1
			}
			return 1
		}
		return a.FormedOpen.Compare(b.FormedOpen)
	})
}

// Comparable clears the fields that depend on when a run happened.
func Comparable(records []zonerecord.Record) []zonerecord.Record {
	out := slices.Clone(records)
	for i := range out {
		out[i].FirstSeenAt, out[i].Backfilled = time.Time{}, false
		if o := out[i].Outcome; o != nil {
			c := *o
			c.RecordedAt = time.Time{}
			out[i].Outcome = &c
		}
	}
	return out
}

// ZoneState implements zonerecord.Store.
func (s *Store) ZoneState(_ context.Context, rule, symbol string) (zonerecord.SymbolState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.Err != nil {
		return zonerecord.SymbolState{}, s.Err
	}
	return s.state(rule, symbol), nil
}

func (s *Store) state(rule, symbol string) zonerecord.SymbolState {
	state := zonerecord.SymbolState{HoursThrough: s.through(rule, symbol)}
	for k, c := range s.candidates {
		if _, done := s.outcomes[k]; !done && k.rule == rule && k.symbol == symbol {
			state.Unresolved = append(state.Unresolved, c)
		}
	}
	slices.SortFunc(state.Unresolved, func(a, b zonerecord.Candidate) int { return a.FormedOpen.Compare(b.FormedOpen) })
	return state
}

// RecordZones implements zonerecord.Store.
func (s *Store) RecordZones(ctx context.Context, rule, symbol string, plan func(context.Context, zonerecord.SymbolState) (zonerecord.Batch, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writeCalls++
	if s.Err != nil {
		return s.Err
	}
	if s.Taken[symbol] {
		return zonerecord.ErrLocked
	}
	batch, err := plan(ctx, s.state(rule, symbol))
	if err != nil {
		return err
	}
	for _, c := range batch.Candidates {
		k := key{c.Rule, c.Symbol, c.FormedOpen.Unix()}
		if _, ok := s.candidates[k]; !ok {
			s.candidates[k] = c
		}
	}
	for _, o := range batch.Outcomes {
		k := key{o.Rule, o.Symbol, o.FormedOpen.Unix()}
		if _, ok := s.candidates[k]; !ok {
			return fmt.Errorf("outcome without a candidate: %+v", k)
		}
		if _, ok := s.outcomes[k]; !ok {
			s.outcomes[k] = o
		}
	}
	if !slices.ContainsFunc(s.scans[rule][symbol], batch.HoursThrough.Equal) {
		if s.scans[rule] == nil {
			s.scans[rule] = map[string][]time.Time{}
		}
		s.scans[rule][symbol] = append(s.scans[rule][symbol], batch.HoursThrough)
	}
	return nil
}
