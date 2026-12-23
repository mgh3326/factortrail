package kistape

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"
)

// Defaults for the reader.
const (
	DefaultCount      = 1000
	DefaultStaleAfter = 60 * time.Second
	DefaultPoll       = 500 * time.Millisecond
)

// StreamSource is the board Redis reader's stream surface. boarddata.Redis
// implements it.
type StreamSource interface {
	XRead(ctx context.Context, stream, after string, count int) ([]any, error)
	XRevRange(ctx context.Context, stream, start, end string, count int) ([]any, error)
}

// Entry is one Redis stream entry.
type Entry struct {
	ID     string
	Record []byte
}

// ReaderConfig configures a Reader. Streams are the mirror stream names after
// the configured prefix, for example "kis-book:kr" and "kis-trade:kr".
type ReaderConfig struct {
	Streams      []string
	Count        int
	StaleAfter   time.Duration
	PollInterval time.Duration
	Now          func() time.Time
	// Session reports whether the tape is worth polling at the given time.
	// Run skips every read while it reports false; nil means always poll.
	Session func(time.Time) bool
}

// Reader keeps the last quote per symbol from the mirror streams. It starts
// each stream from XREVRANGE and then follows it with XREAD from the newest
// id. Poll does one round; Run polls until the context ends, skipping reads
// while the session gate is closed.
type Reader struct {
	source     StreamSource
	streams    []string
	count      int
	staleAfter time.Duration
	poll       time.Duration
	now        func() time.Time
	session    func(time.Time) bool

	mu      sync.RWMutex
	last    map[string]string
	symbols map[string]*symbolState
	skipped uint64
	lastErr error
}

type symbolState struct {
	quote         Quote
	bookAt        time.Time
	tradeAt       time.Time
	priceAt       time.Time
	resyncAt      time.Time
	firstReceived time.Time
}

// NewReader validates the configuration and returns an idle reader.
func NewReader(source StreamSource, cfg ReaderConfig) (*Reader, error) {
	if source == nil {
		return nil, errors.New("kistape: reader needs a stream source")
	}
	if len(cfg.Streams) == 0 {
		return nil, errors.New("kistape: reader needs at least one stream")
	}
	seen := make(map[string]bool, len(cfg.Streams))
	for _, stream := range cfg.Streams {
		if stream == "" || seen[stream] {
			return nil, fmt.Errorf("kistape: invalid or duplicate stream %q", stream)
		}
		seen[stream] = true
	}
	count := cfg.Count
	if count == 0 {
		count = DefaultCount
	}
	if count < 1 || count > 1000 {
		return nil, errors.New("kistape: reader count must be between 1 and 1000")
	}
	staleAfter := cfg.StaleAfter
	if staleAfter == 0 {
		staleAfter = DefaultStaleAfter
	}
	if staleAfter < 0 {
		return nil, errors.New("kistape: stale threshold must not be negative")
	}
	poll := cfg.PollInterval
	if poll == 0 {
		poll = DefaultPoll
	}
	if poll < 0 {
		return nil, errors.New("kistape: poll interval must not be negative")
	}
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	return &Reader{
		source:     source,
		streams:    append([]string(nil), cfg.Streams...),
		count:      count,
		staleAfter: staleAfter,
		poll:       poll,
		now:        now,
		session:    cfg.Session,
		last:       make(map[string]string, len(cfg.Streams)),
		symbols:    make(map[string]*symbolState),
	}, nil
}

// sessionOpen reports whether the tape is worth polling now. A nil gate
// keeps the historical behavior of polling on every tick.
func (r *Reader) sessionOpen() bool {
	if r.session == nil {
		return true
	}
	return r.session(r.now())
}

// Run polls until the context is cancelled. A failed round is retried on the
// next poll; its error stays available through LastError. While the session
// gate is closed Run skips every read, so no connection or command touches
// Redis outside the session.
func (r *Reader) Run(ctx context.Context) {
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if r.sessionOpen() {
			_ = r.Poll(ctx)
		}
		timer.Reset(r.poll)
	}
}

// Poll reads every stream once and applies the entries. The first round for a
// stream starts from its newest Count entries; later rounds read after the
// last id seen.
func (r *Reader) Poll(ctx context.Context) error {
	var errs []error
	for _, stream := range r.streams {
		entries, err := r.fetch(ctx, stream)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for i := range entries {
			r.apply(entries[i])
		}
	}
	err := errors.Join(errs...)
	r.mu.Lock()
	r.lastErr = err
	r.mu.Unlock()
	return err
}

func (r *Reader) fetch(ctx context.Context, stream string) ([]Entry, error) {
	r.mu.RLock()
	after, initialized := r.last[stream]
	r.mu.RUnlock()
	if !initialized {
		reply, err := r.source.XRevRange(ctx, stream, "+", "-", r.count)
		if err != nil {
			return nil, err
		}
		entries, newest, skipped, err := rangeEntries(reply)
		if err != nil {
			return nil, err
		}
		// XREVRANGE answers newest first; apply oldest first.
		for left, right := 0, len(entries)-1; left < right; left, right = left+1, right-1 {
			entries[left], entries[right] = entries[right], entries[left]
		}
		if newest == "" {
			newest = "0-0"
		}
		r.mu.Lock()
		r.last[stream] = newest
		r.skipped += skipped
		r.mu.Unlock()
		return entries, nil
	}
	reply, err := r.source.XRead(ctx, stream, after, r.count)
	if err != nil {
		return nil, err
	}
	entries, last, skipped, err := streamEntries(reply)
	if err != nil {
		return nil, err
	}
	r.mu.Lock()
	if last != "" {
		r.last[stream] = last
	}
	r.skipped += skipped
	r.mu.Unlock()
	return entries, nil
}

// apply decodes one entry and merges its quotes into the per-symbol view. An
// undecodable entry is counted and skipped.
func (r *Reader) apply(entry Entry) {
	quotes, err := Decode(entry.Record)
	if err != nil {
		r.mu.Lock()
		r.skipped++
		r.mu.Unlock()
		return
	}
	for _, quote := range quotes {
		r.applyQuote(quote)
	}
}

func (r *Reader) applyQuote(quote Quote) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.symbols[quote.Symbol]
	if state == nil {
		state = &symbolState{}
		r.symbols[quote.Symbol] = state
	}
	if quote.Kind == KindResync {
		// A resync moves the epoch and the identity only when it is newer than
		// the last resync and not older than the last applied frame. Streams
		// are read one after another, so an older resync can arrive late.
		if !quote.FirstReceivedAt.After(state.resyncAt) || quote.FirstReceivedAt.Before(state.lastData()) {
			return
		}
		state.resyncAt = quote.FirstReceivedAt
		state.firstReceived = time.Time{}
		state.quote.Symbol = quote.Symbol
		state.quote.Market = quote.Market
		state.quote.Venue = quote.Venue
		state.quote.Session = quote.Session
		state.quote.SessionLabel = quote.SessionLabel
		state.quote.Source = quote.Source
		state.quote.Kind = quote.Kind
		return
	}
	// A frame received before the newest resync belongs to the stream epoch
	// the resync reset; applying it would revive pre-reset state.
	if !state.resyncAt.IsZero() && !quote.FirstReceivedAt.After(state.resyncAt) {
		return
	}
	switch quote.Kind {
	case KindBook:
		if quote.FirstReceivedAt.Before(state.bookAt) {
			return
		}
		state.bookAt = quote.FirstReceivedAt
		state.quote.BestAsk = quote.BestAsk
		state.quote.BestBid = quote.BestBid
		// An older book still refreshes the levels but must not replace a
		// price a newer trade already established.
		if quote.Price > 0 && !quote.FirstReceivedAt.Before(state.priceAt) {
			state.priceAt = quote.FirstReceivedAt
			state.quote.Price = quote.Price
			state.quote.Change = quote.Change
			state.quote.ChangeSign = quote.ChangeSign
			state.quote.ChangePercent = quote.ChangePercent
		}
	case KindTrade:
		if quote.FirstReceivedAt.Before(state.tradeAt) {
			return
		}
		state.tradeAt = quote.FirstReceivedAt
		state.quote.TradePrice = quote.TradePrice
		state.quote.TradeVolume = quote.TradeVolume
		// The print keeps its own fields even when a newer book already set
		// the shared price.
		if !quote.FirstReceivedAt.Before(state.priceAt) {
			state.priceAt = quote.FirstReceivedAt
			state.quote.Price = quote.Price
			state.quote.Change = quote.Change
			state.quote.ChangeSign = quote.ChangeSign
			state.quote.ChangePercent = quote.ChangePercent
		}
	default:
		return
	}
	state.quote.Symbol = quote.Symbol
	state.quote.Kind = quote.Kind
	state.quote.Market = quote.Market
	state.quote.Venue = quote.Venue
	state.quote.Session = quote.Session
	state.quote.SessionLabel = quote.SessionLabel
	state.quote.Source = quote.Source
	state.quote.ProviderTime = quote.ProviderTime
	if state.firstReceived.IsZero() {
		state.firstReceived = quote.FirstReceivedAt
	}
}

// lastData is the receive time of the newest book or trade frame applied
// since the last resync.
func (s *symbolState) lastData() time.Time {
	if s.bookAt.After(s.tradeAt) {
		return s.bookAt
	}
	return s.tradeAt
}

// Snapshot returns the last quote per symbol, sorted by symbol, with its
// freshness at the reader's clock.
func (r *Reader) Snapshot() []Quote {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	quotes := make([]Quote, 0, len(r.symbols))
	for symbol, state := range r.symbols {
		quote := state.quote
		quote.Symbol = symbol
		quote.FirstReceivedAt = state.firstReceived
		quote.BestAsk = cloneLevel(quote.BestAsk)
		quote.BestBid = cloneLevel(quote.BestBid)
		quote.Freshness = r.freshness(state, now)
		quote.Stale = quote.Freshness == FreshnessStale
		if quote.Freshness == FreshnessUnknown {
			quote.SessionLabel = LabelUnknown
		}
		quotes = append(quotes, quote)
	}
	sort.Slice(quotes, func(i, j int) bool { return quotes[i].Symbol < quotes[j].Symbol })
	return quotes
}

// Quote returns the last quote for one symbol.
func (r *Reader) Quote(symbol string) (Quote, bool) {
	now := r.now()
	r.mu.RLock()
	defer r.mu.RUnlock()
	state, ok := r.symbols[symbol]
	if !ok {
		return Quote{}, false
	}
	quote := state.quote
	quote.Symbol = symbol
	quote.FirstReceivedAt = state.firstReceived
	quote.BestAsk = cloneLevel(quote.BestAsk)
	quote.BestBid = cloneLevel(quote.BestBid)
	quote.Freshness = r.freshness(state, now)
	quote.Stale = quote.Freshness == FreshnessStale
	if quote.Freshness == FreshnessUnknown {
		quote.SessionLabel = LabelUnknown
	}
	return quote, true
}

// Symbols returns the mirror's symbol set, which selection intersects with the
// buy board.
func (r *Reader) Symbols() map[string]bool {
	r.mu.RLock()
	defer r.mu.RUnlock()
	symbols := make(map[string]bool, len(r.symbols))
	for symbol := range r.symbols {
		symbols[symbol] = true
	}
	return symbols
}

// Skipped is the number of entries the reader could not decode.
func (r *Reader) Skipped() uint64 {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.skipped
}

// LastError is the error of the most recent round, nil when it succeeded.
func (r *Reader) LastError() error {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.lastErr
}

func (r *Reader) freshness(state *symbolState, now time.Time) Freshness {
	if !ExpectedFrames(state.quote.Session) {
		return FreshnessUnknown
	}
	last := state.lastData()
	// A resync newer than every frame applied since marks the quote stale
	// until a frame received after it arrives.
	if !state.resyncAt.IsZero() && state.resyncAt.After(last) {
		return FreshnessStale
	}
	if now.Sub(last) > r.staleAfter {
		return FreshnessStale
	}
	return FreshnessFresh
}

// rangeEntries reads the XRANGE/XREVRANGE reply shape. A malformed entry is
// counted and skipped; the cursor still moves to the newest id seen.
func rangeEntries(reply []any) (entries []Entry, newest string, skipped uint64, err error) {
	entries = make([]Entry, 0, len(reply))
	for _, item := range reply {
		id, ok := entryID(item)
		if !ok {
			return nil, "", skipped, errors.New("kistape: invalid stream entry")
		}
		if newest == "" {
			newest = id
		}
		entry, entryErr := streamEntry(item)
		if entryErr != nil {
			skipped++
			continue
		}
		entries = append(entries, entry)
	}
	return entries, newest, skipped, nil
}

// streamEntries reads the XREAD reply shape and flattens its streams. A
// malformed entry is counted and skipped, and the returned id still advances
// the stream's cursor past it.
func streamEntries(reply []any) (entries []Entry, last string, skipped uint64, err error) {
	for _, stream := range reply {
		pair, ok := stream.([]any)
		if !ok || len(pair) != 2 {
			return nil, "", skipped, errors.New("kistape: invalid stream read reply")
		}
		items, ok := pair[1].([]any)
		if !ok {
			return nil, "", skipped, errors.New("kistape: invalid stream read reply")
		}
		for _, item := range items {
			id, ok := entryID(item)
			if !ok {
				return nil, "", skipped, errors.New("kistape: invalid stream entry")
			}
			last = id
			entry, entryErr := streamEntry(item)
			if entryErr != nil {
				skipped++
				continue
			}
			entries = append(entries, entry)
		}
	}
	return entries, last, skipped, nil
}

// entryID reads the id of one stream entry, which is present even when the
// entry's fields do not parse.
func entryID(item any) (string, bool) {
	pair, ok := item.([]any)
	if !ok || len(pair) != 2 {
		return "", false
	}
	return streamText(pair[0])
}

// cloneLevel copies one best level so a caller cannot mutate the reader's
// stored quote through the returned pointer.
func cloneLevel(level *Level) *Level {
	if level == nil {
		return nil
	}
	copy := *level
	return &copy
}

func streamEntry(item any) (Entry, error) {
	pair, ok := item.([]any)
	if !ok || len(pair) != 2 {
		return Entry{}, errors.New("kistape: invalid stream entry")
	}
	id, ok := streamText(pair[0])
	if !ok {
		return Entry{}, errors.New("kistape: invalid stream entry id")
	}
	fields, ok := pair[1].([]any)
	if !ok || len(fields) < 2 {
		return Entry{}, errors.New("kistape: invalid stream entry fields")
	}
	for i := 0; i+1 < len(fields); i += 2 {
		name, ok := streamText(fields[i])
		if !ok {
			return Entry{}, errors.New("kistape: invalid stream entry field name")
		}
		if name != "record" {
			continue
		}
		value, ok := fields[i+1].([]byte)
		if !ok {
			text, ok := streamText(fields[i+1])
			if !ok {
				return Entry{}, errors.New("kistape: invalid stream record value")
			}
			value = []byte(text)
		}
		return Entry{ID: id, Record: value}, nil
	}
	return Entry{}, errors.New("kistape: stream entry has no record field")
}

func streamText(value any) (string, bool) {
	switch text := value.(type) {
	case []byte:
		return string(text), true
	case string:
		return text, true
	default:
		return "", false
	}
}
