package board

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type eventSourceFixture struct {
	fixture
	latest atomic.Pointer[at.ScoringRunSummary]
	calls  atomic.Int32
}

func (f *eventSourceFixture) LatestRun(_ context.Context, _ string) ([]at.ScoringRunSummary, error) {
	f.calls.Add(1)
	return []at.ScoringRunSummary{*f.latest.Load()}, nil
}

func TestEventStreamReconnect(t *testing.T) {
	const midID = "22222222-2222-4222-8222-222222222222"
	const newestID = "33333333-3333-4333-8333-333333333333"
	initial := testRun("kr").ScoringRunSummary
	mid, newest := initial, initial
	mid.ID, newest.ID = midID, newestID
	mid.StoredAt, newest.StoredAt = initial.StoredAt.Add(time.Second), initial.StoredAt.Add(2*time.Second)
	source := &eventSourceFixture{}
	source.latest.Store(&initial)
	handler, err := newHandler(source, 10*time.Millisecond, 80*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}

	// Cancel a real HTTP connection's server-side context as a board shutdown
	// would, then reconnect with the browser's Last-Event-ID.
	ctx, drain := context.WithCancel(context.Background())
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) == 1 {
			r = r.WithContext(ctx)
		}
		handler.ServeHTTP(w, r)
	}))
	defer func() {
		drain()
		server.Close()
	}()

	connect := func(last string) (*http.Response, *bufio.Reader) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, server.URL+"/events?market=kr", nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Last-Event-ID", last)
		client := &http.Client{Timeout: 3 * time.Second}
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
	checkNotice(t, stream, initial)
	if frame := readFrame(t, stream); frame != ": heartbeat\n\n" {
		t.Fatalf("expected heartbeat without duplicate run, got %q", frame)
	}
	if source.calls.Load() < 2 {
		t.Fatal("dedupe check did not observe a repeat poll")
	}
	drain()
	if _, err := stream.ReadByte(); err == nil {
		t.Fatal("drained stream remained open")
	}
	first.Body.Close()

	// Same market, session and cutoff, but two newly stored IDs.
	source.latest.Store(&mid)
	source.latest.Store(&newest)
	second, stream := connect(initial.ID)
	checkNotice(t, stream, newest)
	second.Body.Close()
	third, stream := connect(newest.ID)
	if frame := readFrame(t, stream); frame != ": heartbeat\n\n" {
		t.Fatalf("reconnect replayed the acknowledged ID: %q", frame)
	}
	third.Body.Close()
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

func checkNotice(t *testing.T, reader *bufio.Reader, run at.ScoringRunSummary) {
	t.Helper()
	frame := readFrame(t, reader)
	prefix := "id: " + run.ID + "\nevent: new_run\ndata: "
	data, ok := strings.CutPrefix(frame, prefix)
	if !ok {
		t.Fatalf("unexpected SSE frame %q", frame)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(data), &got); err != nil || len(got) != 4 ||
		got["market"] != run.Market || got["session"] != run.Session || got["run_id"] != run.ID ||
		got["stored_at"] != run.StoredAt.Format(time.RFC3339Nano) {
		t.Fatalf("notice = %v, error = %v", got, err)
	}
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

type blockingLatestSource struct {
	fixture
	started chan context.Context
	stopped chan struct{}
}

func (f *blockingLatestSource) LatestRun(ctx context.Context, _ string) ([]at.ScoringRunSummary, error) {
	f.started <- ctx
	<-ctx.Done()
	f.stopped <- struct{}{}
	return nil, ctx.Err()
}

func TestEventStreamSharesPollUntilLastSubscriberLeaves(t *testing.T) {
	source := &blockingLatestSource{
		started: make(chan context.Context, 2), stopped: make(chan struct{}, 2),
	}
	streams := &runStreams{
		source: source, interval: time.Minute, active: make(map[string]*marketStream),
	}
	_, firstLeaves := streams.subscribe("kr")
	defer firstLeaves()
	_, secondLeaves := streams.subscribe("kr")
	defer secondLeaves()
	_, otherLeaves := streams.subscribe("us")
	defer otherLeaves()

	streams.mu.Lock()
	count := len(streams.active["kr"].subscribers)
	streams.mu.Unlock()
	if count != 2 {
		t.Fatalf("market has %d subscribers, want 2", count)
	}
	for range 2 {
		select {
		case <-source.started:
		case <-time.After(time.Second):
			t.Fatal("a subscribed market did not start polling")
		}
	}

	firstLeaves()
	select {
	case <-source.stopped:
		t.Fatal("leaving one of two subscriptions stopped polling")
	default:
	}
	secondLeaves()
	select {
	case <-source.stopped:
	case <-time.After(time.Second):
		t.Fatal("the last subscription did not cancel its in-flight poll")
	}
	otherLeaves()
	select {
	case <-source.stopped:
	case <-time.After(time.Second):
		t.Fatal("the other market's poll did not stop")
	}
}

func TestEventStreamReplaysLatestToSubscriberJoiningActiveMarket(t *testing.T) {
	run := testRun("kr").ScoringRunSummary
	source := &eventSourceFixture{}
	source.latest.Store(&run)
	streams := &runStreams{
		source: source, interval: time.Minute, active: make(map[string]*marketStream),
	}
	waitFor := func(notices <-chan runNotice) {
		t.Helper()
		select {
		case got := <-notices:
			if got.ID != run.ID {
				t.Fatalf("notice ID = %q, want %q", got.ID, run.ID)
			}
		case <-time.After(time.Second):
			t.Fatal("subscriber did not receive the latest notice")
		}
	}
	first, firstLeaves := streams.subscribe("kr")
	defer firstLeaves()
	waitFor(first)

	rejoined, rejoinedLeaves := streams.subscribe("kr")
	defer rejoinedLeaves()
	waitFor(rejoined)
	if calls := source.calls.Load(); calls != 1 {
		t.Fatalf("latest polled %d times, want 1", calls)
	}
}
