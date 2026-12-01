package kistape

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

type fakeSource struct {
	ranged map[string][]any
	read   map[string][]any
	after  map[string]string
}

func (f *fakeSource) XRevRange(_ context.Context, stream, start, end string, count int) ([]any, error) {
	if start != "+" || end != "-" {
		panic("unexpected range")
	}
	return f.ranged[stream], nil
}

func (f *fakeSource) XRead(_ context.Context, stream, after string, count int) ([]any, error) {
	if f.after == nil {
		f.after = make(map[string]string)
	}
	f.after[stream] = after
	return f.read[stream], nil
}

func streamReply(entries ...Entry) []any {
	reply := make([]any, 0, len(entries))
	for _, entry := range entries {
		reply = append(reply, []any{[]byte(entry.ID), []any{[]byte("record"), entry.Record}})
	}
	return reply
}

func readReply(stream string, entries ...Entry) []any {
	return []any{[]any{[]byte(stream), streamReply(entries...)}}
}

func lineAt(t *testing.T, kind, session string, received time.Time, raw string) []byte {
	t.Helper()
	line, err := json.Marshal(lineRecord{
		Kind:       kind,
		ReceivedAt: received,
		Session:    session,
		Market:     "kr",
		Venue:      VenueKRX,
		TR:         TRKRXBook,
		Symbol:     "005930",
		Raw:        raw,
	})
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func krxBookRaw(t *testing.T) string {
	t.Helper()
	var record lineRecord
	if err := json.Unmarshal([]byte(mirrorLines(t)[0]), &record); err != nil {
		t.Fatal(err)
	}
	return record.Raw
}

func newTestReader(t *testing.T, source StreamSource, now time.Time) *Reader {
	t.Helper()
	reader, err := NewReader(source, ReaderConfig{
		Streams: []string{"kis-book:kr", "kis-trade:kr"},
		Now:     func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return reader
}

func TestReaderStaleness(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	raw := krxBookRaw(t)
	for _, test := range []struct {
		name      string
		session   string
		age       time.Duration
		freshness Freshness
	}{
		{"recent live frame", "live", 30 * time.Second, FreshnessFresh},
		{"quiet live frame", "live", 61 * time.Second, FreshnessStale},
		{"quiet mock frame", "mock", 2 * time.Minute, FreshnessStale},
		{"unknown session", "nightly", time.Second, FreshnessUnknown},
	} {
		t.Run(test.name, func(t *testing.T) {
			line := lineAt(t, "book", test.session, now.Add(-test.age), raw)
			source := &fakeSource{
				ranged: map[string][]any{"kis-book:kr": streamReply(Entry{ID: "1-0", Record: line})},
				read:   map[string][]any{},
			}
			reader := newTestReader(t, source, now)
			if err := reader.Poll(context.Background()); err != nil {
				t.Fatal(err)
			}
			quote, ok := reader.Quote("005930")
			if !ok {
				t.Fatal("symbol missing")
			}
			if quote.Freshness != test.freshness || quote.Stale != (test.freshness == FreshnessStale) {
				t.Fatalf("freshness = %q stale=%v, want %q", quote.Freshness, quote.Stale, test.freshness)
			}
			if test.freshness == FreshnessUnknown && quote.SessionLabel != LabelUnknown {
				t.Errorf("unknown session label = %q", quote.SessionLabel)
			}
			if quote.Price != 195000 || quote.BestAsk == nil || *quote.BestAsk != (Level{Price: 195000, Qty: 1184}) {
				t.Errorf("quote = %+v", quote)
			}
		})
	}
}

func TestReaderFollowsStreamFromLastID(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr": streamReply(
				Entry{ID: "10-1", Record: lineAt(t, "book", "live", now.Add(-20*time.Second), krxBookRaw(t))},
				Entry{ID: "10-0", Record: lineAt(t, "resync", "live", now.Add(-30*time.Second), "")},
			),
		},
		read: map[string][]any{
			"kis-book:kr": readReply("kis-book:kr",
				Entry{ID: "11-0", Record: lineAt(t, "book", "live", now.Add(-5*time.Second), krxBookRaw(t))}),
		},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The newest entry is 10-1; the reverse range's older resync is applied
	// first, then the newer book clears it.
	quote, _ := reader.Quote("005930")
	if quote.Freshness != FreshnessFresh {
		t.Fatalf("after initial state freshness = %q", quote.Freshness)
	}
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := source.after["kis-book:kr"]; got != "10-1" {
		t.Errorf("XREAD after = %q, want 10-1", got)
	}
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := source.after["kis-book:kr"]; got != "11-0" {
		t.Errorf("XREAD after = %q, want 11-0", got)
	}
}

func TestReaderResyncStaysStaleUntilNextFrame(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr": streamReply(
				Entry{ID: "1-0", Record: lineAt(t, "resync", "live", now.Add(-10*time.Second), "")},
			),
		},
		read: map[string][]any{
			"kis-book:kr": readReply("kis-book:kr",
				Entry{ID: "2-0", Record: lineAt(t, "book", "live", now.Add(-time.Second), krxBookRaw(t))}),
		},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok || quote.Freshness != FreshnessStale || quote.Price != 0 {
		t.Fatalf("after resync = %+v", quote)
	}
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, _ = reader.Quote("005930")
	if quote.Freshness != FreshnessFresh || quote.Price != 195000 {
		t.Fatalf("after next frame = %+v", quote)
	}
}

func TestReaderCountsSkippedEntries(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	lines := mirrorLines(t)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-trade:kr": streamReply(Entry{ID: "1-0", Record: []byte(lines[6])}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if reader.Skipped() != 1 {
		t.Errorf("skipped = %d, want 1", reader.Skipped())
	}
	if quotes := reader.Snapshot(); len(quotes) != 0 {
		t.Errorf("malformed frame produced %d quotes", len(quotes))
	}
}

func TestReaderMergesBookAndTrade(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	lines := mirrorLines(t)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: []byte(lines[0])}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: []byte(lines[7])}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok {
		t.Fatal("missing book symbol")
	}
	if quote.BestAsk == nil || quote.Price != 195000 {
		t.Fatalf("book quote lost: %+v", quote)
	}
	trade, ok := reader.Quote("000660")
	if !ok || trade.TradeVolume != 30 || trade.Price != 1274000 || trade.BestAsk != nil {
		t.Fatalf("trade quote = %+v", trade)
	}
}

func TestReaderSymbols(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	lines := mirrorLines(t)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr": streamReply(
				Entry{ID: "1-0", Record: []byte(lines[0])},
				Entry{ID: "1-1", Record: []byte(lines[2])},
			),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	symbols := reader.Symbols()
	if len(symbols) != 1 || !symbols["005930"] {
		t.Fatalf("symbols = %v", symbols)
	}
}

func TestReaderRefusesInvalidConfig(t *testing.T) {
	source := &fakeSource{}
	for name, cfg := range map[string]ReaderConfig{
		"no streams": {},
		"empty name": {Streams: []string{""}},
		"duplicate":  {Streams: []string{"a", "a"}},
		"bad count":  {Streams: []string{"a"}, Count: 1001},
		"negative":   {Streams: []string{"a"}, PollInterval: -time.Second},
		"staleAfter": {Streams: []string{"a"}, StaleAfter: -time.Second},
	} {
		if _, err := NewReader(source, cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, err := NewReader(nil, ReaderConfig{Streams: []string{"a"}}); err == nil {
		t.Error("nil source accepted")
	}
}
