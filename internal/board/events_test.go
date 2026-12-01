package board

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// fakeRunStream replays first and second on the first two tail calls, then
// blocks until the tail stops. When gate is set, the second call waits for
// the test to receive the first event, so successive broadcasts stay ordered.
type fakeRunStream struct {
	first, second []any
	gate          chan struct{}
	calls         atomic.Int32
}

func (f *fakeRunStream) XReadBlock(ctx context.Context, stream, after string, count int, block time.Duration) ([]any, error) {
	switch f.calls.Add(1) {
	case 1:
		return f.first, nil
	case 2:
		if f.gate != nil {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-f.gate:
			}
		}
		return f.second, nil
	default:
		<-ctx.Done()
		return nil, ctx.Err()
	}
}

func (f *fakeRunStream) XRevRange(ctx context.Context, stream, start, end string, count int) ([]any, error) {
	return nil, nil
}

// pinCursorStream answers the startup cursor pin and records every XREAD
// cursor, then blocks until the tail stops.
type pinCursorStream struct {
	revReply []any
	mu       sync.Mutex
	streams  []string
	afters   []string
}

func (f *pinCursorStream) XRevRange(ctx context.Context, stream, start, end string, count int) ([]any, error) {
	f.mu.Lock()
	f.streams = append(f.streams, stream)
	f.mu.Unlock()
	return f.revReply, nil
}

func (f *pinCursorStream) XReadBlock(ctx context.Context, stream, after string, count int, block time.Duration) ([]any, error) {
	f.mu.Lock()
	f.streams = append(f.streams, stream)
	f.afters = append(f.afters, after)
	f.mu.Unlock()
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestTailPinsCursorFromRevRange(t *testing.T) {
	streams := &pinCursorStream{revReply: []any{
		[]any{"1700000000005-0", []any{"run_id", runID}},
	}}
	feed := newRunFeed(streams, time.Second, time.Minute)
	_, leave := feed.subscribe("kr")
	defer leave()
	deadline := time.Now().Add(2 * time.Second)
	for {
		streams.mu.Lock()
		got := append([]string(nil), streams.afters...)
		names := append([]string(nil), streams.streams...)
		streams.mu.Unlock()
		if len(got) > 0 {
			if got[0] != "1700000000005-0" {
				t.Fatalf("first XREAD after = %q, want the pinned id", got[0])
			}
			for _, name := range names {
				if name != "scoring:runs:kr" {
					t.Fatalf("stream read %q, want the documented scoring:runs:kr", name)
				}
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("tail did not issue its first XREAD")
		}
		time.Sleep(time.Millisecond)
	}
}

func runStreamEntry(id, runID, market, cutoff, kind string, raw bool) []any {
	field := func(value string) any {
		if raw {
			return []byte(value)
		}
		return value
	}
	return []any{id, []any{
		field("run_id"), field(runID),
		field("market"), field(market),
		field("cutoff_at"), field(cutoff),
		field("trigger_kind"), field(kind),
	}}
}

func runStreamReply(entries ...[]any) []any {
	items := make([]any, 0, len(entries))
	for _, entry := range entries {
		items = append(items, entry)
	}
	return []any{[]any{"scoring:runs:kr", items}}
}

func readFrame(t *testing.T, reader *bufio.Reader) string {
	t.Helper()
	var frame strings.Builder
	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("read SSE frame: %v", err)
		}
		frame.WriteString(line)
		if line == "\n" {
			return frame.String()
		}
	}
}

func checkRunEvent(t *testing.T, reader *bufio.Reader, runID, market, cutoff, kind string) {
	t.Helper()
	frame := readFrame(t, reader)
	prefix := fmt.Sprintf("id: %s\nevent: run\ndata: ", runID)
	data, ok := strings.CutPrefix(frame, prefix)
	if !ok {
		t.Fatalf("unexpected SSE frame %q", frame)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(data), &got); err != nil || len(got) != 4 ||
		got["market"] != market || got["run_id"] != runID ||
		got["cutoff_at"] != cutoff || got["trigger_kind"] != kind {
		t.Fatalf("run event = %v, error = %v", got, err)
	}
}

func TestRunStreamEvent(t *testing.T) {
	const newestID = "33333333-3333-4333-8333-333333333333"
	const cutoff = "2026-12-01T09:00:00+09:00"
	gate := make(chan struct{})
	streams := &fakeRunStream{
		first:  runStreamReply(runStreamEntry("1700000000000-0", runID, "kr", cutoff, "schedule", false)),
		second: runStreamReply(runStreamEntry("1700000000001-0", newestID, "kr", cutoff, "change", true)),
		gate:   gate,
	}
	source := &fixture{run: testRun("kr"), runs: []at.ScoringRunSummary{testRun("kr").ScoringRunSummary}}
	handler, err := newHandler(source, streams, time.Second, 300*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()

	connect := func(last string) (*http.Response, *bufio.Reader) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/events?market=kr", nil)
		if err != nil {
			t.Fatal(err)
		}
		if last != "" {
			req.Header.Set("Last-Event-ID", last)
		}
		client := &http.Client{Timeout: 5 * time.Second}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { res.Body.Close() })
		if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" ||
			res.Header.Get("X-Accel-Buffering") != "no" {
			t.Fatalf("stream response: %s %v", res.Status, res.Header)
		}
		reader := bufio.NewReader(res.Body)
		if frame := readFrame(t, reader); frame != ": connected\n\n" {
			t.Fatalf("connected frame = %q", frame)
		}
		return res, reader
	}

	first, stream := connect("")
	checkRunEvent(t, stream, runID, "kr", cutoff, "schedule")
	close(gate)
	checkRunEvent(t, stream, newestID, "kr", cutoff, "change")
	first.Body.Close()

	// Reconnecting with the newest id acknowledged replays nothing.
	second, stream := connect(newestID)
	if frame := readFrame(t, stream); frame != ": heartbeat\n\n" {
		t.Fatalf("reconnect replayed the acknowledged ID: %q", frame)
	}
	second.Body.Close()
}

func TestParseRunEntriesSkipsMalformed(t *testing.T) {
	const goodID = "33333333-3333-4333-8333-333333333333"
	reply := runStreamReply(
		runStreamEntry("1700000000000-0", runID, "kr", "2026-12-01T09:00:00+09:00", "", false),
		[]any{"1700000000001-0", []any{"run_id", "not-a-run"}},
		runStreamEntry("1700000000002-0", goodID, "kr", "2026-12-01T09:00:00+09:00", "change", true),
	)
	events, last := parseRunEntries(reply)
	if last != "1700000000002-0" {
		t.Fatalf("cursor = %q, want the newest entry id", last)
	}
	if len(events) != 1 || events[0].RunID != goodID || events[0].TriggerKind != "change" {
		t.Fatalf("events = %+v", events)
	}
	if events, last := parseRunEntries(nil); len(events) != 0 || last != "" {
		t.Fatalf("nil reply = %+v, %q", events, last)
	}
}

func TestRankDelta(t *testing.T) {
	rank := func(value int) *int { return &value }
	for _, tc := range []struct {
		name      string
		prev, cur *int
		want      string
	}{
		{"up", rank(5), rank(2), "▲3"},
		{"down", rank(2), rank(5), "▼3"},
		{"unchanged", rank(3), rank(3), "유지"},
		{"entered ranking", nil, rank(1), "신규"},
		{"unranked both sides", nil, nil, ""},
		{"left ranking", rank(1), nil, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rankDelta(tc.prev, tc.cur); got != tc.want {
				t.Fatalf("rankDelta = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTriggerLabel(t *testing.T) {
	if got := triggerLabel("change"); got != "변경" {
		t.Fatalf("change label = %q", got)
	}
	if got := triggerLabel("schedule"); got != "정기" {
		t.Fatalf("schedule label = %q", got)
	}
	if got := triggerLabel("backfill"); got != "backfill" {
		t.Fatalf("unknown kind label = %q", got)
	}
}

func TestEventsDisabledWithoutStream(t *testing.T) {
	run := testRun("kr")
	source := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	handler := handlerFor(t, source)
	request(t, handler, "GET", "/", false, 200)
	request(t, handler, "GET", "/events?market=kr", false, 503)
	request(t, handler, "GET", "/events?market=other", false, 404)
	request(t, handler, "POST", "/events?market=kr", false, 405)
}

func TestLatestRunNoticeFragment(t *testing.T) {
	run := testRun("kr")
	source := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	handler := handlerFor(t, source)
	page := request(t, handler, "GET", "/", false, 200)
	requireText(t, page, `data-displayed-run="`+run.ID+`"`, `id="new-run"`, `href=""`)
	fragment := request(t, handler, "GET", "/run-notice?market=kr", false, 200)
	requireText(t, fragment, `data-latest-run="`+run.ID+`"`)
	rejectText(t, fragment, "<html", "board-rows", "후보")
	request(t, handler, "GET", "/run-notice?market=other", false, 404)
	request(t, handler, "GET", "/events?market=other", false, 404)
	request(t, handler, "POST", "/events?market=kr", false, 405)
}

func TestEventStreamSharesTailUntilLastSubscriberLeaves(t *testing.T) {
	streams := &fakeRunStream{}
	feed := newRunFeed(streams, time.Second, time.Minute)
	_, firstLeaves := feed.subscribe("kr")
	defer firstLeaves()
	_, secondLeaves := feed.subscribe("kr")
	defer secondLeaves()
	_, otherLeaves := feed.subscribe("us")
	defer otherLeaves()
	deadline := time.Now().Add(2 * time.Second)
	for streams.calls.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("tails started = %d, want one per market", streams.calls.Load())
		}
		time.Sleep(time.Millisecond)
	}
	feed.mu.Lock()
	count := len(feed.active["kr"].subscribers)
	feed.mu.Unlock()
	if count != 2 {
		t.Fatalf("market has %d subscribers, want 2", count)
	}

	firstLeaves()
	feed.mu.Lock()
	_, kept := feed.active["kr"]
	feed.mu.Unlock()
	if !kept {
		t.Fatal("leaving one of two subscriptions stopped the tail")
	}
	secondLeaves()
	stop := time.Now().Add(time.Second)
	for {
		feed.mu.Lock()
		_, kept := feed.active["kr"]
		feed.mu.Unlock()
		if !kept {
			break
		}
		if time.Now().After(stop) {
			t.Fatal("the last subscription did not cancel its tail")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestEventStreamReplaysLatestToSubscriberJoiningActiveMarket(t *testing.T) {
	streams := &fakeRunStream{first: runStreamReply(
		runStreamEntry("1700000000000-0", runID, "kr", "2026-12-01T09:00:00+09:00", "change", false),
	)}
	feed := newRunFeed(streams, time.Second, time.Minute)
	first, firstLeaves := feed.subscribe("kr")
	defer firstLeaves()
	select {
	case got := <-first:
		if got.RunID != runID {
			t.Fatalf("notice ID = %q, want %q", got.RunID, runID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("subscriber did not receive the run event")
	}
	rejoined, rejoinedLeaves := feed.subscribe("kr")
	defer rejoinedLeaves()
	select {
	case got := <-rejoined:
		if got.RunID != runID {
			t.Fatalf("replay ID = %q, want %q", got.RunID, runID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("joining subscriber did not receive the latest run")
	}
}
