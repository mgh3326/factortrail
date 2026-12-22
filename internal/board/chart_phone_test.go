package board

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const phoneContextPath = "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h&panels=context"

// phoneContextUpstream counts market-context reads and the most that ran at
// once. Each read waits for gate, when one is given.
type phoneContextCounts struct{ reads, running, most atomic.Int32 }

func phoneContextHandler(t *testing.T, gate <-chan struct{}, funding at.MarketContextPart) (http.Handler, *phoneContextCounts) {
	t.Helper()
	upstream := newChartUpstream(t)
	bars := upstream.Override
	counts := &phoneContextCounts{}
	var mu sync.Mutex
	upstream.Override = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/trading/api/research-minutes/market-context" {
			bars(w, r)
			return
		}
		counts.reads.Add(1)
		mu.Lock()
		if n := counts.running.Add(1); n > counts.most.Load() {
			counts.most.Store(n)
		}
		mu.Unlock()
		defer counts.running.Add(-1)
		if gate != nil {
			<-gate
		} else {
			time.Sleep(2 * time.Millisecond)
		}
		_ = json.NewEncoder(w).Encode(at.MarketContext{Market: "crypto", FundingRate: funding, OpenInterest: at.MarketContextPart{Status: "ok"}})
	}
	client, err := at.NewMinuteRequests(upstream.URL, chartToken)
	if err != nil {
		t.Fatal(err)
	}
	return chartHandler(t, upstream, WithPriceMinutes(client, nil, nil)), counts
}

// loadedSlots is the number of bars the funding pane has an answer for.
func loadedSlots(t *testing.T, body string) int32 {
	t.Helper()
	var response chartContextResponse
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatal(err)
	}
	seen := map[int64]bool{}
	for _, status := range response.Panes[0].Statuses {
		seen[status.Time] = true
	}
	return int32(len(seen))
}

func TestChartContextAllLoadsEveryBarInOneRequest(t *testing.T) {
	h, counts := phoneContextHandler(t, nil, at.MarketContextPart{Status: "ok"})
	body := request(t, h, "GET", phoneContextPath+"&all=1", false, 200)
	slots := loadedSlots(t, body)
	if strings.Contains(body, `"pending":true`) || slots <= 2*chartContextParallel || counts.reads.Load() != slots {
		t.Fatalf("one request must load every slot: %d loaded, %d reads, %.200s", slots, counts.reads.Load(), body)
	}
	if counts.most.Load() > chartContextParallel {
		t.Fatalf("%d reads ran at once, the limit is %d", counts.most.Load(), chartContextParallel)
	}
}

func TestChartContextAllGoesOnAfterTheWait(t *testing.T) {
	wait := chartContextWait
	chartContextWait = 20 * time.Millisecond
	t.Cleanup(func() { chartContextWait = wait })
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	h, counts := phoneContextHandler(t, gate, at.MarketContextPart{Status: "ok"})
	// Registered after the upstream, so it runs first: a failed assertion must not
	// leave reads blocked while the server closes.
	t.Cleanup(release)
	body := request(t, h, "GET", phoneContextPath+"&all=1", false, 200)
	if !strings.Contains(body, `"pending":true`) || counts.reads.Load() > chartContextParallel {
		t.Fatalf("a slow load must answer pending with one batch in flight: %d reads, %.200s", counts.reads.Load(), body)
	}
	release()
	// No further request: the reads rise past the first batch and then settle.
	deadline, last := time.Now().Add(3*time.Second), int32(0)
	for last <= 2*chartContextParallel || last != counts.reads.Load() {
		if time.Now().After(deadline) {
			t.Fatalf("the load must go on without another request: %d reads", counts.reads.Load())
		}
		last = counts.reads.Load()
		time.Sleep(100 * time.Millisecond)
	}
	body = request(t, h, "GET", phoneContextPath, false, 200)
	if strings.Contains(body, `"pending":true`) || loadedSlots(t, body) != last || counts.reads.Load() != last {
		t.Fatalf("the background load must have read every slot once: %d reads, %.200s", counts.reads.Load(), body)
	}
}

func TestChartContextAllStopsWhenRateLimited(t *testing.T) {
	h, counts := phoneContextHandler(t, nil, at.MarketContextPart{Status: "not_available", Reason: "rate_limited"})
	_ = request(t, h, "GET", phoneContextPath+"&all=1", false, 200)
	time.Sleep(100 * time.Millisecond)
	// The load stops at the first limited answer; the plain read after it may
	// still schedule its own batch. The fixture has more than 2 batches.
	if n := counts.reads.Load(); n > 2*chartContextParallel {
		t.Fatalf("a rate-limited load must stop: %d reads", n)
	}
}

func TestPhoneChartMarkupAndStyles(t *testing.T) {
	read := func(name string) string {
		t.Helper()
		b, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	css := read("assets/app.css")
	_, phone, found := strings.Cut(css, "@media (max-width: 599.98px) {")
	if !found {
		t.Fatal("app.css has no phone chart block at the chart.js width")
	}
	phone, _, _ = strings.Cut(phone, "\n}\n")
	requireText(t, css,
		".chart-canvas { width: 100%; height: clamp(240px, 56vw, 380px); }",
		".chart-toggle { display: inline-flex; align-items: center; gap: .4rem; min-height: 44px; }",
		".chart-toggle.chart-zoom { display: none; }",
	)
	requireText(t, phone,
		".chart-toggle.chart-zoom { display: inline-flex; margin-right: .75rem; }",
		".chart-ohlc { height: 4.2em;",
		"white-space: pre-line;",
		".chart-toggle { min-width: 36px; }",
		`.chart label:not(.chart-toggle, [hidden]):has(> input[type="checkbox"]), .chart label:not(.chart-toggle, [hidden]):has(> input[type="radio"]) { display: inline-flex; align-items: center; gap: .4rem; min-height: 36px; min-width: 36px; }`,
	)
	requireText(t, read("assets/chart.js"), "const PHONE = '(max-width: 599.98px)';")

	// Every chart checkbox and radio sits in a label inside a .chart section,
	// which the rules above make at least 36px.
	input := regexp.MustCompile(`<input type="(checkbox|radio)"`)
	labelled := regexp.MustCompile(`<label[^>]*>(?:\{\{[^}]*\}\})?<input type="(checkbox|radio)"`)
	for _, name := range []string{"chart.html", "chart_practice.html", "chart_practice_topdown.html"} {
		page := read(name)
		if all, inLabel := len(input.FindAllString(page, -1)), len(labelled.FindAllString(page, -1)); all == 0 || all != inLabel {
			t.Errorf("%s: %d of %d checkboxes and radios are directly in a label", name, inLabel, all)
		}
		requireText(t, page, `class="panel chart`, `<input type="checkbox" class="chart-zoom-toggle"> 확대/이동</label>`)
	}
}

// contextReader counts slot reads for the chart context cache. Each read waits
// for gate, when one is given, and ends with ctx.
type contextReader struct {
	reads   atomic.Int32
	started chan struct{}
	gate    <-chan struct{}
}

func (r *contextReader) MarketContext(ctx context.Context, market, symbol string, asOf time.Time) (at.MarketContext, error) {
	r.reads.Add(1)
	if r.started != nil {
		select {
		case r.started <- struct{}{}:
		default:
		}
	}
	if r.gate != nil {
		select {
		case <-r.gate:
		case <-ctx.Done():
			return at.MarketContext{}, ctx.Err()
		}
	}
	return at.MarketContext{
		Market: market, FundingRate: at.MarketContextPart{Status: "ok"}, OpenInterest: at.MarketContextPart{Status: "ok"},
	}, nil
}

func testContextSlots(count int, now time.Time) []panelSlot {
	slots := make([]panelSlot, count)
	for i := range slots {
		slots[i] = panelSlot{at: now.Add(time.Duration(i) * time.Hour).Unix(), close: now.Add(time.Duration(i+1) * time.Hour)}
	}
	return slots
}

// Two all=1 requests for the same market, symbol and slot set both call loadAll.
// The second joins the first: one loader, one deadline.
func TestChartContextAllRequestsShareOneLoaderAndDeadline(t *testing.T) {
	cache := newChartContextCache()
	gate := make(chan struct{})
	reader := &contextReader{gate: gate, started: make(chan struct{}, chartContextParallel)}
	now := time.Unix(1700000000, 0)
	slots := testContextSlots(2*chartContextParallel, now)
	firstCtx, cancelFirst := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancelFirst()
	secondCtx, cancelSecond := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelSecond()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		cache.loadAll(firstCtx, reader, nil, "crypto", "KRW-BTC", slots, now)
	}()
	<-reader.started
	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		cache.loadAll(secondCtx, reader, nil, "crypto", "KRW-BTC", slots, now)
	}()
	<-firstCtx.Done()
	close(gate)
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the joined load did not end with the first loader")
	}
	if got := reader.reads.Load(); got != chartContextParallel {
		t.Fatalf("the joined load started %d reads, want the first batch of %d", got, chartContextParallel)
	}
}

func TestChartContextAllStartsNewLoaderAfterEndedMissing(t *testing.T) {
	cache := newChartContextCache()
	now := time.Unix(1700000000, 0)
	slots := testContextSlots(2*chartContextParallel, now)
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Millisecond)
	defer cancel()
	gate := make(chan struct{})
	first := &contextReader{gate: gate}
	cache.loadAll(ctx, first, nil, "crypto", "KRW-BTC", slots, now)
	close(gate)
	// The first loader ended at its deadline with every slot still missing. A
	// request after it starts one new loader that reads every slot.
	second := &contextReader{}
	cache.loadAll(context.Background(), second, nil, "crypto", "KRW-BTC", slots, now)
	if got := second.reads.Load(); got != int32(len(slots)) {
		t.Fatalf("the new loader read %d slots, want all %d", got, len(slots))
	}
}

func TestChartContextLoaderDeadlineSlotReadStoresNoEntry(t *testing.T) {
	cache := newChartContextCache()
	now := time.Unix(1700000000, 0)
	key := chartContextKey{market: "crypto", symbol: "KRW-BTC", slot: panelSlot{at: 1, close: now.Add(time.Hour)}}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	cache.inFlight[key] = true
	cache.load(ctx, &contextReader{gate: make(chan struct{})}, nil, key, now)
	if _, ok := cache.entries[key]; ok {
		t.Fatal("a slot read cut by the loader deadline must store no entry")
	}
	if cache.inFlight[key] {
		t.Fatal("the cut slot read must leave inFlight")
	}
}

func TestChartContextRateLimitedStartsNoReads(t *testing.T) {
	t.Run("plain read and all=1", func(t *testing.T) {
		for _, query := range []string{"", "&all=1"} {
			h, counts := phoneContextHandler(t, nil, at.MarketContextPart{Status: "ok"})
			cache := h.(boardHandler).board.chartContexts
			cache.mu.Lock()
			cache.limited = time.Now().Add(time.Minute)
			cache.mu.Unlock()
			body := request(t, h, "GET", phoneContextPath+query, false, 200)
			time.Sleep(20 * time.Millisecond)
			if counts.reads.Load() != 0 || !strings.Contains(body, `"pending":true`) {
				t.Fatalf("%q during the rate-limit wait: %d reads, %.200s", query, counts.reads.Load(), body)
			}
		}
	})
	t.Run("refreshBinance", func(t *testing.T) {
		cache := newChartContextCache()
		cache.limited = time.Now().Add(time.Minute)
		reader := &contextReader{}
		if cache.refreshBinance(context.Background(), reader, "KRW-BTC", time.Unix(1700000000, 0)) {
			t.Fatal("refreshBinance must start nothing during the rate-limit wait")
		}
		time.Sleep(20 * time.Millisecond)
		if reader.reads.Load() != 0 {
			t.Fatalf("refreshBinance started %d reads during the wait", reader.reads.Load())
		}
	})
}
