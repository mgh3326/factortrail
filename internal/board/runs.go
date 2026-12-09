package board

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/mgh3326/factortrail/internal/observe"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// RunEvent is one stored-run notification from the scoring:runs:<market>
// Redis stream. The follower publishes one entry per stored run; the database
// stays authoritative and the board never writes to Redis.
type RunEvent struct {
	Market      string `json:"market"`
	RunID       string `json:"run_id"`
	CutoffAt    string `json:"cutoff_at"`
	TriggerKind string `json:"trigger_kind"`
}

// runStreamKey is the logical name of one market's stored-run stream.
// boarddata.Redis prepends the configured stream prefix to it.
func runStreamKey(market string) string {
	return "scoring:runs:" + market
}

// RunStreamSource tails one board Redis stream. boarddata.Redis implements it.
// XRevRange pins the tail cursor once at startup so entries published during
// a BLOCK gap or an error backoff are read by the next XREAD instead of lost.
type RunStreamSource interface {
	XReadBlock(ctx context.Context, stream, after string, count int, block time.Duration) ([]any, error)
	XRevRange(ctx context.Context, stream, start, end string, count int) ([]any, error)
}

// parseRunEntries reads one XREAD reply for a single run stream. A nil reply
// means the BLOCK wait ended with no entries. Malformed entries are skipped,
// but the returned cursor still advances past them so the tail never replays
// a poisoned entry.
func parseRunEntries(reply []any) (events []RunEvent, last string) {
	for _, stream := range reply {
		pair, ok := stream.([]any)
		if !ok || len(pair) != 2 {
			continue
		}
		items, ok := pair[1].([]any)
		if !ok {
			continue
		}
		for _, item := range items {
			entry, ok := item.([]any)
			if !ok || len(entry) != 2 {
				continue
			}
			id, ok := streamText(entry[0])
			if !ok {
				continue
			}
			last = id
			fields, ok := entry[1].([]any)
			if !ok || len(fields)%2 != 0 {
				continue
			}
			values := make(map[string]string, len(fields)/2)
			for i := 0; i < len(fields); i += 2 {
				name, ok := streamText(fields[i])
				if !ok {
					continue
				}
				value, ok := streamText(fields[i+1])
				if !ok {
					continue
				}
				values[name] = value
			}
			event := RunEvent{
				Market:      values["market"],
				RunID:       values["run_id"],
				CutoffAt:    values["cutoff_at"],
				TriggerKind: values["trigger_kind"],
			}
			if !autotrader.ValidRunID(event.RunID) || !autotrader.ValidMarket(event.Market) ||
				event.CutoffAt == "" || event.TriggerKind == "" {
				continue
			}
			events = append(events, event)
		}
	}
	return events, last
}

// streamText reads one Redis stream field or value, which redigo decodes as
// []byte or string depending on the reply path.
func streamText(value any) (string, bool) {
	switch text := value.(type) {
	case string:
		return text, true
	case []byte:
		return string(text), true
	}
	return "", false
}

// rangeLastID reads the newest entry id from an XRANGE/XREVRANGE reply. The id
// is present even when the entry's fields do not parse, which is exactly what
// a startup cursor pin needs.
func rangeLastID(reply []any) string {
	var last string
	for _, item := range reply {
		entry, ok := item.([]any)
		if !ok || len(entry) != 2 {
			continue
		}
		if id, ok := streamText(entry[0]); ok {
			last = id
		}
	}
	return last
}

// triggerLabel renders a stored-run trigger kind in Korean. Unknown kinds pass
// through so a future follower trigger stays visible instead of blank.
func triggerLabel(kind string) string {
	switch kind {
	case "change":
		return "변경"
	case "schedule":
		return "정기"
	default:
		return kind
	}
}

// rankDelta reports a symbol's rank movement between the previously shown run
// and the current one. A nil cur means the row left the ranking (or was never
// ranked) and carries no span. A nil prev with a ranked cur means the symbol
// entered the ranking: it reads 신규 whether the symbol is new or was
// previously unranked, because prevRanks stores both cases as a nil lookup.
func rankDelta(prev, cur *int) string {
	if cur == nil {
		return ""
	}
	if prev == nil {
		return "신규"
	}
	switch {
	case *cur < *prev:
		return "▲" + strconv.Itoa(*prev-*cur)
	case *cur > *prev:
		return "▼" + strconv.Itoa(*cur-*prev)
	default:
		return "유지"
	}
}

// runFeed tails one Redis stream per market with XREAD BLOCK and pushes each
// stored run to that market's SSE subscribers. The last id is kept in memory
// and starts from $ on boot, so a restart replays nothing. A failed round
// backs off and retries; the database behind the board stays authoritative.
type runFeed struct {
	source           RunStreamSource
	block, heartbeat time.Duration
	mu               sync.Mutex
	active           map[string]*runMarketStream
	initialBackoff   time.Duration
	maxBackoff       time.Duration
}

// runMarketStream fans one market's tail out to its browsers. Each subscriber
// retains at most the newest pending event, so slow clients never stall Redis.
type runMarketStream struct {
	cancel      context.CancelFunc
	subscribers map[chan RunEvent]struct{}
	latest      RunEvent
}

func newRunFeed(source RunStreamSource, block, heartbeat time.Duration) *runFeed {
	return &runFeed{
		source: source, block: block, heartbeat: heartbeat,
		active:         make(map[string]*runMarketStream),
		initialBackoff: time.Second, maxBackoff: 30 * time.Second,
	}
}

func (f *runFeed) subscribe(market string) (<-chan RunEvent, func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	stream := f.active[market]
	if stream == nil {
		ctx, cancel := context.WithCancel(context.Background())
		stream = &runMarketStream{cancel: cancel, subscribers: make(map[chan RunEvent]struct{})}
		f.active[market] = stream
		go f.tail(ctx, market, stream)
	}
	out := make(chan RunEvent, 1)
	stream.subscribers[out] = struct{}{}
	if stream.latest.RunID != "" {
		out <- stream.latest
	}
	return out, func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		if _, subscribed := stream.subscribers[out]; !subscribed {
			return
		}
		delete(stream.subscribers, out)
		if len(stream.subscribers) == 0 {
			delete(f.active, market)
			stream.cancel()
		}
	}
}

func (f *runFeed) tail(ctx context.Context, market string, stream *runMarketStream) {
	after := "$"
	backoff := f.initialBackoff
	for ctx.Err() == nil {
		// Pin "$" to a concrete id once: every later XREAD passes the pinned
		// id, so entries published during a BLOCK gap or an error backoff are
		// returned by the next call instead of skipped. A failed pin retries
		// on the next round; a pinned cursor survives errors.
		if after == "$" {
			if reply, err := f.source.XRevRange(ctx, runStreamKey(market), "+", "-", 1); err == nil {
				if id := rangeLastID(reply); id != "" {
					after = id
				}
			}
		}
		reply, err := f.source.XReadBlock(ctx, runStreamKey(market), after, 100, f.block)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			select {
			case <-ctx.Done():
				return
			case <-time.After(backoff):
			}
			backoff *= 2
			if backoff > f.maxBackoff {
				backoff = f.maxBackoff
			}
			continue
		}
		backoff = f.initialBackoff
		events, last := parseRunEntries(reply)
		if last != "" {
			after = last
		}
		if len(events) == 0 {
			continue
		}
		f.mu.Lock()
		for _, event := range events {
			stream.latest = event
			for out := range stream.subscribers {
				select {
				case <-out:
				default:
				}
				out <- event
			}
		}
		f.mu.Unlock()
	}
}

func (f *runFeed) serve(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	market := query.Get("market")
	if err != nil || !autotrader.ValidMarket(market) {
		http.NotFound(w, r)
		return
	}
	if f == nil || f.source == nil {
		http.Error(w, "live updates disabled", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store, no-transform")
	w.Header().Set("X-Accel-Buffering", "no")
	if r.Method == http.MethodHead {
		return
	}
	response := http.NewResponseController(w)
	ctx := r.Context()
	send := func(frame string) bool {
		// Bound writes to a stalled socket without imposing a lifetime on
		// healthy streams. Unwrap lets this reach the underlying connection.
		if ctx.Err() != nil {
			return false
		}
		deadline := time.Now().Add(5 * time.Second)
		if expires, ok := ctx.Deadline(); ok && expires.Before(deadline) {
			if !time.Now().Before(expires) {
				return false
			}
			deadline = expires
		}
		_ = response.SetWriteDeadline(deadline)
		_, err := fmt.Fprint(w, frame)
		return err == nil && response.Flush() == nil
	}
	if !send(": connected\n\n") {
		return
	}

	notices, unsubscribe := f.subscribe(market)
	defer unsubscribe()
	tick := time.NewTicker(f.heartbeat)
	defer tick.Stop()
	lastID := r.Header.Get("Last-Event-ID")
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !send(": heartbeat\n\n") {
				return
			}
		case event := <-notices:
			if strings.EqualFold(event.RunID, lastID) {
				continue
			}
			data, err := json.Marshal(event)
			if err != nil || !send(fmt.Sprintf("id: %s\nevent: run\ndata: %s\n\n", event.RunID, data)) {
				return
			}
			observe.FirstEvent(ctx)
			lastID = event.RunID
		}
	}
}
