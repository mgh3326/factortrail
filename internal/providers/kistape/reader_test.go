package kistape

import (
	"context"
	"encoding/json"
	"strings"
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
		{"recent mock frame", "mock", 30 * time.Second, FreshnessFresh},
		{"quiet mock frame", "mock", 61 * time.Second, FreshnessStale},
		{"very quiet mock frame", "mock", 2 * time.Minute, FreshnessStale},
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

func tradeLineAt(t *testing.T, now time.Time, symbol string) []byte {
	t.Helper()
	var record lineRecord
	if err := json.Unmarshal([]byte(mirrorLines(t)[7]), &record); err != nil {
		t.Fatal(err)
	}
	record.Symbol = symbol
	record.Raw = strings.ReplaceAll(record.Raw, "000660", symbol)
	record.ReceivedAt = now
	line, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func bookLineAt(t *testing.T, now time.Time) []byte {
	t.Helper()
	return lineAt(t, "book", "live", now, krxBookRaw(t))
}

func TestReaderMergesBookAndTradeForOneSymbol(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-10*time.Second))}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: tradeLineAt(t, now.Add(-5*time.Second), "005930")}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok {
		t.Fatal("missing symbol")
	}
	if quote.BestAsk == nil || *quote.BestAsk != (Level{Price: 195000, Qty: 1184}) {
		t.Errorf("book levels lost: %+v", quote.BestAsk)
	}
	if quote.Price != 1274000 || quote.TradePrice != 1274000 || quote.TradeVolume != 30 {
		t.Errorf("merged price/trade = %d/%d/%d", quote.Price, quote.TradePrice, quote.TradeVolume)
	}
	// A returned level is a copy, not the reader's storage.
	quote.BestAsk.Price = 1
	again, _ := reader.Quote("005930")
	if again.BestAsk == nil || again.BestAsk.Price != 195000 {
		t.Fatalf("caller mutated stored level: %+v", again.BestAsk)
	}
}

func TestReaderOlderTradeKeepsNewerBookPrice(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-5*time.Second))}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: tradeLineAt(t, now.Add(-10*time.Second), "005930")}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, _ := reader.Quote("005930")
	if quote.Price != 195000 {
		t.Errorf("older trade replaced newer book price: %d", quote.Price)
	}
	if quote.TradeVolume != 30 || quote.TradePrice != 1274000 {
		t.Errorf("trade fields not applied: %+v", quote)
	}
}

func TestReaderResyncIgnoresOlderFrames(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	resync := lineAt(t, "resync", "live", now.Add(-10*time.Second), "")
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: resync}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: tradeLineAt(t, now.Add(-20*time.Second), "005930")}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok {
		t.Fatal("missing symbol")
	}
	if quote.Freshness != FreshnessStale {
		t.Errorf("pre-resync trade cleared the resync: %q", quote.Freshness)
	}
	if quote.TradeVolume != 0 {
		t.Errorf("pre-resync trade applied: %+v", quote)
	}
}

func TestReaderResyncOlderThanAppliedFrameStaysFresh(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-5*time.Second))}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: lineAt(t, "resync", "live", now.Add(-10*time.Second), "")}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, _ := reader.Quote("005930")
	if quote.Freshness != FreshnessFresh {
		t.Errorf("older resync marked a newer frame stale: %q", quote.Freshness)
	}
}

func TestReaderSkipsMalformedEntryAndAdvances(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr": streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-20*time.Second))}),
		},
		read: map[string][]any{
			"kis-book:kr": []any{[]any{
				[]byte("kis-book:kr"),
				[]any{
					// A malformed entry: fields without a record.
					[]any{[]byte("2-0"), []any{[]byte("other"), []byte("x")}},
					[]any{[]byte("2-1"), []any{[]byte("record"), tradeLineAt(t, now.Add(-5*time.Second), "005930")}},
				},
			}},
		},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The malformed entry has no record field; it must not abort the read.
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatalf("malformed entry aborted the read: %v", err)
	}
	if got := source.after["kis-book:kr"]; got != "1-0" {
		t.Errorf("first incremental cursor = %q, want 1-0", got)
	}
	if reader.Skipped() != 1 {
		t.Errorf("skipped = %d, want 1", reader.Skipped())
	}
	if quote, ok := reader.Quote("005930"); !ok || quote.TradeVolume != 30 {
		t.Errorf("entries after the malformed one were not applied: %+v", quote)
	}
	// The cursor advanced past the malformed entry, so the next read starts
	// after the entry that followed it.
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := source.after["kis-book:kr"]; got != "2-1" {
		t.Errorf("next cursor = %q, want 2-1", got)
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

type countSource struct {
	fakeSource
	reads int
}

func (s *countSource) XRead(ctx context.Context, stream, after string, count int) ([]any, error) {
	s.reads++
	return s.fakeSource.XRead(ctx, stream, after, count)
}

func (s *countSource) XRevRange(ctx context.Context, stream, start, end string, count int) ([]any, error) {
	s.reads++
	return s.fakeSource.XRevRange(ctx, stream, start, end, count)
}

// Run must not touch Redis while the session gate is closed, and must keep
// polling while it is open.
func TestRunPollsOnlyInsideSession(t *testing.T) {
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	run := func(open bool) int {
		t.Helper()
		source := &countSource{fakeSource: fakeSource{
			ranged: map[string][]any{"kis-trade:kr": {}},
			read:   map[string][]any{},
		}}
		reader, err := NewReader(source, ReaderConfig{
			Streams:      []string{"kis-trade:kr"},
			PollInterval: 5 * time.Millisecond,
			Now:          func() time.Time { return now },
			Session:      func(time.Time) bool { return open },
		})
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		reader.Run(ctx)
		return source.reads
	}
	if n := run(false); n != 0 {
		t.Fatalf("closed session polled Redis %d times", n)
	}
	if n := run(true); n == 0 {
		t.Fatal("open session never polled Redis")
	}
}

func resyncLineAt(t *testing.T, received time.Time, venue, session string) []byte {
	t.Helper()
	line, err := json.Marshal(lineRecord{
		Kind:       "resync",
		ReceivedAt: received,
		Session:    session,
		Market:     "kr",
		Venue:      venue,
		Symbol:     "005930",
	})
	if err != nil {
		t.Fatal(err)
	}
	return line
}

func TestReaderOlderResyncKeepsQuoteIdentity(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-5*time.Second))}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: resyncLineAt(t, now.Add(-10*time.Second), VenueNXT, "mock")}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok {
		t.Fatal("missing symbol")
	}
	if quote.Kind != KindBook || quote.Venue != VenueKRX || quote.Session != "live" || quote.Source != Source {
		t.Errorf("older resync overwrote identity: kind=%q venue=%q session=%q source=%q", quote.Kind, quote.Venue, quote.Session, quote.Source)
	}
	if quote.Price != 195000 || quote.Freshness != FreshnessFresh {
		t.Errorf("older resync changed the quote: price=%d freshness=%q", quote.Price, quote.Freshness)
	}
}

func TestReaderNewerResyncResetsQuote(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr":  streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-10*time.Second))}),
			"kis-trade:kr": streamReply(Entry{ID: "1-1", Record: resyncLineAt(t, now.Add(-5*time.Second), VenueNXT, "mock")}),
		},
		read: map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok {
		t.Fatal("missing symbol")
	}
	if quote.Kind != KindResync || quote.Venue != VenueNXT || quote.Session != "mock" {
		t.Errorf("newer resync did not apply identity: kind=%q venue=%q session=%q", quote.Kind, quote.Venue, quote.Session)
	}
	if quote.Freshness != FreshnessStale {
		t.Errorf("newer resync freshness = %q, want stale", quote.Freshness)
	}
}

func TestReaderResyncAtSameTimeChangesNothing(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	at := now.Add(-10 * time.Second)
	source := &fakeSource{
		ranged: map[string][]any{
			"kis-book:kr": streamReply(Entry{ID: "1-0", Record: resyncLineAt(t, at, VenueKRX, "live")}),
		},
		read: map[string][]any{
			"kis-book:kr": readReply("kis-book:kr", Entry{ID: "2-0", Record: resyncLineAt(t, at, VenueNXT, "mock")}),
		},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	quote, ok := reader.Quote("005930")
	if !ok {
		t.Fatal("missing symbol")
	}
	if quote.Venue != VenueKRX || quote.Session != "live" {
		t.Errorf("resync at the same time replaced identity: venue=%q session=%q", quote.Venue, quote.Session)
	}
}

func TestReaderFirstReadMalformedNewestEntryAdvancesCursor(t *testing.T) {
	now := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	// The newest entry of the reverse range has no record field; the others
	// are valid.
	malformed := []any{[]byte("2-0"), []any{[]byte("other"), []byte("x")}}
	reply := append([]any{malformed}, streamReply(Entry{ID: "1-0", Record: bookLineAt(t, now.Add(-20*time.Second))})...)
	source := &fakeSource{
		ranged: map[string][]any{"kis-book:kr": reply},
		read:   map[string][]any{},
	}
	reader := newTestReader(t, source, now)
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatalf("malformed newest entry aborted the first read: %v", err)
	}
	if reader.Skipped() != 1 {
		t.Errorf("skipped = %d, want 1", reader.Skipped())
	}
	if quote, ok := reader.Quote("005930"); !ok || quote.Price != 195000 {
		t.Errorf("entries after the malformed newest one were not applied: %+v", quote)
	}
	if err := reader.Poll(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := source.after["kis-book:kr"]; got != "2-0" {
		t.Errorf("next cursor = %q, want 2-0 (the malformed newest id)", got)
	}
}
