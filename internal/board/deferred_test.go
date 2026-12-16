package board

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// pageKey marks a page request's context. A scoring call that carries it ran
// on the request path: a background refresh detaches from the request.
type pageKey struct{}

// gatedSource is speedSource behind a gate: every scoring call waits for it.
type gatedSource struct {
	*speedSource
	gmu     sync.Mutex
	gate    chan struct{}
	onPage  atomic.Int32
	entered atomic.Int32
}

func newGatedSource() *gatedSource {
	return &gatedSource{speedSource: newSpeedSource(), gate: make(chan struct{})}
}

func (s *gatedSource) release() {
	s.gmu.Lock()
	defer s.gmu.Unlock()
	select {
	case <-s.gate:
	default:
		close(s.gate)
	}
}

// hold closes the gate again for the reads that start from now on.
func (s *gatedSource) hold() {
	s.gmu.Lock()
	defer s.gmu.Unlock()
	s.gate = make(chan struct{})
}

func (s *gatedSource) wait(ctx context.Context) {
	if ctx.Value(pageKey{}) != nil {
		s.onPage.Add(1)
	}
	s.entered.Add(1)
	s.gmu.Lock()
	gate := s.gate
	s.gmu.Unlock()
	select {
	case <-gate:
	case <-ctx.Done():
	}
}

func (s *gatedSource) LatestRun(ctx context.Context, m string) ([]at.ScoringRunSummary, error) {
	s.wait(ctx)
	return s.speedSource.LatestRun(ctx, m)
}

func (s *gatedSource) Runs(ctx context.Context, m string) ([]at.ScoringRunSummary, error) {
	s.wait(ctx)
	return s.speedSource.Runs(ctx, m)
}

func (s *gatedSource) Run(ctx context.Context, m, id string) (at.ScoringRun, error) {
	s.wait(ctx)
	return s.speedSource.Run(ctx, m, id)
}

func (s *gatedSource) Symbol(ctx context.Context, m, id, symbol string) (at.ScoringRun, error) {
	s.wait(ctx)
	return s.speedSource.Symbol(ctx, m, id, symbol)
}

func newDeferred(t *testing.T, src Source, opts ...Option) http.Handler {
	t.Helper()
	h, err := New(src, append(opts, WithDeferredScoring())...)
	if err != nil {
		t.Fatal(err)
	}
	// Deferred calls, which open the gates, run before this.
	t.Cleanup(func() { joinRefreshes(t, h.(boardHandler).board.latest) })
	return h
}

// joinRefreshes waits for the background reads of the latest-run cache, which
// would otherwise run on into the next test and its clock.
func joinRefreshes(t *testing.T, c *latestRunCache) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		var busy chan struct{}
		c.mu.Lock()
		for _, entry := range c.markets {
			if entry.refresh != nil {
				busy = entry.refresh
			} else if entry.verifying != nil {
				busy = entry.verifying
			}
		}
		c.mu.Unlock()
		if busy == nil {
			return
		}
		select {
		case <-busy:
		case <-deadline:
			t.Error("a background scoring read never finished")
			return
		}
	}
}

// servePage serves a page request within a bound: a handler that waits on a
// closed gate fails instead of hanging the test.
func servePage(t *testing.T, h http.Handler, target string) *httptest.ResponseRecorder {
	t.Helper()
	ctx := context.WithValue(context.Background(), pageKey{}, true)
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", target, nil))
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatalf("GET %s waited on a scoring call", target)
	}
	return w
}

func TestDeferredSymbolPagesAnswerWithoutScoring(t *testing.T) {
	src := newGatedSource()
	defer src.release()
	h := newDeferred(t, src)
	id := src.runs[0].ID
	pinned := "/symbol?market=kr&run=" + id + "&symbol=SYN1"
	for target, slots := range map[string][]string{
		pinned:                                       {"/symbol/first-screen?", "/symbol/run?", "/symbol/evidence?"},
		pinned + "&detail=retro":                     {"/symbol/first-screen?", "/symbol/run?", "/symbol/evidence?", "/symbol/timeline?"},
		pinned + "&price_mode=retro":                 {"/symbol/first-screen?", "/symbol/timeline?"},
		"/symbol?market=kr&symbol=SYN1":              {"/symbol/first-screen?"},
		"/symbol?market=upbit&symbol=KRW-BTC":        {"/symbol/first-screen?"},
		"/symbol?market=kr&symbol=SYN1&detail=retro": {"/symbol/first-screen?"},
	} {
		w := servePage(t, h, target)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %.200s", target, w.Code, w.Body.String())
		}
		body := w.Body.String()
		for _, slot := range slots {
			if !strings.Contains(body, `hx-get="`+slot) {
				t.Errorf("GET %s has no slot for %s", target, slot)
			}
		}
		if strings.Contains(target, "detail=retro") == false && strings.Contains(target, "price_mode") == false && strings.Contains(body, "/symbol/timeline?") {
			t.Errorf("GET %s loads the timeline outside the detail view", target)
		}
		requireText(t, body, `data-fragment="loading"`)
	}
	if n := src.onPage.Load(); n != 0 {
		t.Errorf("symbol pages made %d scoring calls on the request path", n)
	}
}

func TestDeferredSearchAnswersWithoutScoring(t *testing.T) {
	src := newGatedSource()
	defer src.release()
	h := newDeferred(t, src)
	// Cold: nothing is cached and the refresh is stuck behind the gate.
	for _, target := range []string{
		"/symbol/search?market=kr&q=%EA%B0%80%EC%83%81", "/symbol/search?market=us&q=Acme",
		"/symbol/search?market=upbit&q=%EB%B9%84%ED%8A%B8",
	} {
		w := servePage(t, h, target)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s = %d: %.200s", target, w.Code, w.Body.String())
		}
		requireText(t, w.Body.String(), "점수 회차를 불러오는 중")
		rejectText(t, w.Body.String(), "일치하는 종목이 없습니다")
	}
	// A code still goes to its page; a word that only looks like one is offered
	// as a link, since it may be a name in the rows not read yet.
	if w := servePage(t, h, "/symbol/search?market=kr&q=005930"); w.Code != http.StatusSeeOther {
		t.Errorf("kr code search = %d, want a redirect", w.Code)
	}
	w := servePage(t, h, "/symbol/search?market=us&q=Apple")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "symbol=APPLE") {
		t.Errorf("us word search = %d, want the direct link: %.300s", w.Code, w.Body.String())
	}
	if n := src.onPage.Load(); n != 0 {
		t.Errorf("searches made %d scoring calls on the request path", n)
	}
}

func TestDeferredSearchUsesCachedRunWhileItRefreshes(t *testing.T) {
	src := newGatedSource()
	src.release()
	h := newDeferred(t, src)
	board := h.(boardHandler).board
	const target = "/symbol/search?market=kr&q=%EA%B0%80%EC%83%81"
	board.latest.refreshIfDue(context.Background(), "kr")
	joinRefreshes(t, board.latest)
	if board.latest.snapshot("kr").fetched.IsZero() {
		t.Fatal("the warm-up never filled the cache")
	}
	// Hold the next refresh and make it due: the request serves the old run.
	src.hold()
	defer src.release()
	src.entered.Store(0)
	board.latest.mu.Lock()
	board.latest.market("kr").attempt = time.Time{}
	board.latest.mu.Unlock()
	w := servePage(t, h, target)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "symbol=SYN1") {
		t.Fatalf("search over the cached run = %d %q", w.Code, w.Header().Get("Location"))
	}
	deadline := time.Now().Add(2 * time.Second)
	for src.entered.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no refresh was started behind the stale answer")
		}
		time.Sleep(time.Millisecond)
	}
	if n := src.onPage.Load(); n != 0 {
		t.Errorf("search made %d scoring calls on the request path", n)
	}
}

// TestDeferredFragmentsShareReads: the fragments of one page load at once and
// share each upstream read; a run payload is never read twice, the run list is
// read again after 60 s, and history costs no symbol read.
func TestDeferredFragmentsShareReads(t *testing.T) {
	clock := frozenClock(t)
	src := newGatedSource()
	h := newDeferred(t, src)
	// The clock moves only between background reads, which look at it.
	advance := func(d time.Duration) {
		joinRefreshes(t, h.(boardHandler).board.latest)
		clock(d)
	}
	query := "?market=kr&run=" + src.runs[0].ID + "&symbol=SYN1"
	released := false
	load := func() map[string]int {
		var wg sync.WaitGroup
		for _, path := range []string{"/symbol/first-screen", "/symbol/run", "/symbol/evidence"} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if w := serve(t, h, "GET", path+query); w.Code != http.StatusOK {
					t.Errorf("GET %s = %d: %.200s", path, w.Code, w.Body.String())
				}
			}()
		}
		if !released {
			released = true
			time.Sleep(100 * time.Millisecond) // let every fragment join the flight
			src.release()
		}
		wg.Wait()
		return src.take()
	}
	cold := load()
	if cold["Symbol"] != 1 || cold["Runs"] != 1 {
		t.Errorf("cold: %s, want one symbol read and one list read", describe(cold))
	}
	if cold["Run"] > 1+firstRunBatch {
		t.Errorf("cold: %s, want each run payload once", describe(cold))
	}
	if again := load(); total(again) != 0 {
		t.Errorf("same moment: %s, want no read", describe(again))
	}
	advance(symbolReadTTL + time.Second)
	if v := load(); v["Run"] != 0 || v["Runs"] != 0 || v["Symbol"] != 1 {
		t.Errorf("after 31 s: %s, want only the pinned symbol read", describe(v))
	}
	advance(deferredListTTL)
	if v := load(); v["Run"] != 0 || v["Runs"] != 1 {
		t.Errorf("after the list TTL: %s, want the list again and no run payload", describe(v))
	}
}

func TestDeferredFirstScreenSwapsSideSections(t *testing.T) {
	src := newSpeedSource()
	h := newDeferred(t, src)
	id := src.runs[0].ID
	body := serve(t, h, "GET", "/symbol/first-screen?market=kr&run="+id+"&symbol=SYN1").Body.String()
	requireText(t, body, `data-first-block="changed"`, `id="research-context"`, `hx-swap-oob="true"`)
	if strings.Count(body, `id="research-context"`) != 1 {
		t.Errorf("first fragment holds the research section %d times", strings.Count(body, `id="research-context"`))
	}
	latest := serve(t, h, "GET", "/symbol/first-screen?market=kr&symbol=SYN1").Body.String()
	requireText(t, latest, `data-first-block="now"`)
	rejectText(t, latest, `id="research-context"`, `id="symbol-prices"`)
	run := serve(t, h, "GET", "/symbol/run?market=kr&run="+id+"&symbol=SYN1").Body.String()
	requireText(t, run, `id="symbol-title" hx-swap-oob="true"`, "<h1>가상기업</h1>")
}

func TestDeferredFragmentsShowUnavailable(t *testing.T) {
	src := newSpeedSource()
	src.failAll = true
	h := newDeferred(t, src)
	id := src.runs[0].ID
	query := "?market=kr&run=" + id + "&symbol=SYN1&detail=retro"
	if w := serve(t, h, "GET", "/symbol"+query); w.Code != http.StatusOK {
		t.Fatalf("shell = %d while scoring is down", w.Code)
	}
	for _, path := range []string{"/symbol/first-screen", "/symbol/run", "/symbol/evidence", "/symbol/timeline"} {
		w := serve(t, h, "GET", path+query)
		if w.Code != http.StatusBadGateway {
			t.Errorf("GET %s = %d, want 502", path, w.Code)
		}
		requireText(t, w.Body.String(), `data-fragment="unavailable"`, "불러올 수 없음")
		rejectText(t, w.Body.String(), "불러오는 중")
	}
	// The sections the first screen fills leave their loading state too, and
	// nothing cut off at the unread run is offered.
	body := serve(t, h, "GET", "/symbol/first-screen"+query).Body.String()
	requireText(t, body, `id="research-context"`)
	rejectText(t, body, "/symbol/context?")

	joinRefreshes(t, h.(boardHandler).board.latest)
	src.failAll = false
	missing := serve(t, h, "GET", "/symbol/run?market=kr&run="+id+"&symbol=NOPE")
	if missing.Code != http.StatusNotFound {
		t.Errorf("symbol not on the board = %d, want 404", missing.Code)
	}
	requireText(t, missing.Body.String(), "판에 이 종목이 없습니다")
}

// TestPageTextReadsTheWholePage: the page text tool runs no scripts, so it
// gets the page with every section in it.
func TestPageTextReadsTheWholePage(t *testing.T) {
	src := newSpeedSource()
	h := newDeferred(t, src)
	page, err := NewPageReader(h).Read(context.Background(), "/symbol", "market=kr&run="+src.runs[0].ID+"&symbol=SYN1")
	if err != nil {
		t.Fatal(err)
	}
	requireText(t, page.Text, "가상기업", "데이터 사용")
	rejectText(t, page.Text, "저장 점수 불러오는 중", "요약 근거 불러오는 중")
}

// planSource answers a board where one row has a plan and another waits for
// one, then a newer build of both.
type planSource struct {
	*speedSource
	rebuilt atomic.Bool
}

func (s *planSource) Run(ctx context.Context, m, id string) (at.ScoringRun, error) {
	run, err := s.speedSource.Run(ctx, m, id)
	built := at.ScoringRow{Symbol: "SYN1", DerivedLevelPlan: &at.DerivedLevelPlan{Symbol: "SYN1", PlanVersion: 1}}
	other := at.ScoringRow{Symbol: "SYN2", DerivedLevelPlanReason: "no_plan_for_run"}
	if s.rebuilt.Load() {
		built.DerivedLevelPlan.PlanVersion = 2
		other = at.ScoringRow{Symbol: "SYN2", DerivedLevelPlan: &at.DerivedLevelPlan{Symbol: "SYN2", PlanVersion: 2}}
	}
	run.Boards = map[string][]at.ScoringRow{"buy": {built, other}}
	return run, err
}

func TestCachedRunPlansAreRefreshedBehind(t *testing.T) {
	advance := frozenClock(t)
	src := &planSource{speedSource: newSpeedSource()}
	h := newDeferred(t, src)
	s := h.(boardHandler).board
	ctx, id := context.Background(), src.runs[0].ID
	versions := func() [2]int {
		run, err := s.storedRun(ctx, "kr", id)
		if err != nil {
			t.Fatal(err)
		}
		var out [2]int
		for i, row := range run.Boards["buy"] {
			if row.DerivedLevelPlan != nil {
				out[i] = int(row.DerivedLevelPlan.PlanVersion)
			}
		}
		return out
	}
	if v := versions(); v != [2]int{1, 0} {
		t.Fatalf("first read: plan versions %v", v)
	}
	src.rebuilt.Store(true)
	advance(symbolReadTTL + time.Second)
	versions() // answers the held run and reads it again behind
	deadline := time.Now().Add(2 * time.Second)
	for versions() != [2]int{2, 2} {
		if time.Now().After(deadline) {
			t.Fatalf("plan versions stayed %v", versions())
		}
		time.Sleep(time.Millisecond)
	}
}

// A run AT withdraws leaves the run cache with the latest-run cache's snapshot.
func TestWithdrawnRunLeavesTheRunCache(t *testing.T) {
	src := newSpeedSource()
	h := newDeferred(t, src)
	s := h.(boardHandler).board
	newest, older := src.runs[0], src.runs[1]
	reads := func(id string) int {
		src.take()
		if _, err := s.storedRun(context.Background(), "kr", id); err != nil {
			t.Fatal(err)
		}
		return src.take()["Run"]
	}
	s.latest.store("kr", src.runs[:2], src.body(newest.ID))
	if n := reads(older.ID); n != 1 {
		t.Fatalf("older run: %d reads", n)
	}
	if n := reads(newest.ID); n != 0 {
		t.Fatalf("published run: %d reads", n)
	}
	s.latest.store("kr", src.runs[1:3], src.body(older.ID))
	if n := reads(older.ID); n != 0 {
		t.Errorf("run still listed: %d reads", n)
	}
	if n := reads(newest.ID); n != 1 {
		t.Errorf("withdrawn run: %d reads, want it gone from the cache", n)
	}
	s.latest.store("kr", nil, at.ScoringRun{})
	if n := reads(older.ID); n != 1 {
		t.Errorf("run of an emptied list: %d reads, want it gone from the cache", n)
	}
}

// The price and research refresh buttons compare against the first screen's
// baseline, so they cannot be pressed before it has arrived.
func TestDeferredShellHoldsRefreshUntilTheBaseline(t *testing.T) {
	client, err := at.NewMinuteRequests("http://127.0.0.1:1", "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	src := newSpeedSource()
	h := newDeferred(t, src, WithPriceMinutes(client, nil, nil))
	button := func(body, id string) string {
		tag := regexp.MustCompile(`<button type="button" id="` + id + `"[^>]*>`).FindString(body)
		if tag == "" {
			t.Fatalf("no button %s", id)
		}
		return tag
	}
	latest := "?market=kr&symbol=SYN1"
	pinned := "?market=kr&run=" + src.runs[0].ID + "&symbol=SYN1"
	for query, ids := range map[string][]string{
		latest: {"symbol-prices-refresh", "research-context-refresh"},
		pinned: {"symbol-prices-refresh"},
	} {
		shell := serve(t, h, "GET", "/symbol"+query).Body.String()
		first := serve(t, h, "GET", "/symbol/first-screen"+query).Body.String()
		for _, id := range ids {
			if tag := button(shell, id); !strings.Contains(tag, " disabled") {
				t.Errorf("%s: %s can be pressed before the baseline", query, id)
			}
			if tag := button(first, id); strings.Contains(tag, " disabled") || !strings.Contains(tag, "hx-swap-oob") {
				t.Errorf("%s: the first screen does not enable %s: %s", query, id, tag)
			}
		}
	}
}

// The chart asks for its fragment as soon as the page loads; the scoring
// sections ask a moment later, so the chart's request goes first.
func TestDeferredShellStartsTheChartFirst(t *testing.T) {
	src := newSpeedSource()
	h := newDeferred(t, src, WithChart(newChartUpstream(t)))
	body := serve(t, h, "GET", "/symbol?market=kr&run="+src.runs[0].ID+"&symbol=SYN1").Body.String()
	requireText(t, body, `hx-get="/symbol/chart?market=kr&amp;symbol=SYN1&amp;tf=1h" hx-trigger="load" hx-swap="outerHTML"`,
		`hx-trigger="load delay:10ms"`)
	rejectText(t, body, `/symbol/run?market=kr&amp;run=`+src.runs[0].ID+`&amp;symbol=SYN1" hx-trigger="load" `)
}
