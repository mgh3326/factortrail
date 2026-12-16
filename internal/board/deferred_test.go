package board

import (
	"context"
	"net/http"
	"net/http/httptest"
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
	gate    chan struct{}
	open    sync.Once
	onPage  atomic.Int32
	entered atomic.Int32
}

func newGatedSource() *gatedSource {
	return &gatedSource{speedSource: newSpeedSource(), gate: make(chan struct{})}
}

func (s *gatedSource) release() { s.open.Do(func() { close(s.gate) }) }

func (s *gatedSource) wait(ctx context.Context) {
	if ctx.Value(pageKey{}) != nil {
		s.onPage.Add(1)
	}
	s.entered.Add(1)
	select {
	case <-s.gate:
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
	return h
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
	h.(boardHandler).WarmScoring()
	const target = "/symbol/search?market=kr&q=%EA%B0%80%EC%83%81"
	deadline := time.Now().Add(2 * time.Second)
	for board.latest.snapshot("kr").fetched.IsZero() {
		if time.Now().After(deadline) {
			t.Fatal("the warm-up never filled the cache")
		}
		time.Sleep(time.Millisecond)
	}
	// Hold the next refresh and make it due: the request serves the old run.
	blocked := newGatedSource()
	defer blocked.release()
	board.latest.mu.Lock()
	board.latest.source = blocked
	board.latest.market("kr").attempt = time.Time{}
	board.latest.mu.Unlock()
	w := servePage(t, h, target)
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "symbol=SYN1") {
		t.Fatalf("search over the cached run = %d %q", w.Code, w.Header().Get("Location"))
	}
	for blocked.entered.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("no refresh was started behind the stale answer")
		}
		time.Sleep(time.Millisecond)
	}
	if n := blocked.onPage.Load() + src.onPage.Load(); n != 0 {
		t.Errorf("search made %d scoring calls on the request path", n)
	}
}

// TestDeferredFragmentsShareReads: the fragments of one page load at once and
// share each upstream read; a run payload is never read twice, the run list is
// read again after 60 s, and history costs no symbol read.
func TestDeferredFragmentsShareReads(t *testing.T) {
	advance := frozenClock(t)
	src := newGatedSource()
	h := newDeferred(t, src)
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

// planSource answers a run whose rows have no level plan yet, then one built.
type planSource struct {
	*speedSource
	built atomic.Bool
}

func (s *planSource) Run(ctx context.Context, m, id string) (at.ScoringRun, error) {
	run, err := s.speedSource.Run(ctx, m, id)
	for i := range run.Boards["buy"] {
		row := &run.Boards["buy"][i]
		if s.built.Load() {
			row.DerivedLevelPlan = &at.DerivedLevelPlan{Symbol: row.Symbol, PlanVersion: 1}
		} else {
			row.DerivedLevelPlanReason = "no_plan_for_run"
		}
	}
	return run, err
}

func TestCachedRunAwaitingPlansIsReadAgainBehind(t *testing.T) {
	advance := frozenClock(t)
	src := &planSource{speedSource: newSpeedSource()}
	h := newDeferred(t, src)
	s := h.(boardHandler).board
	ctx, id := context.Background(), src.runs[0].ID
	read := func() bool {
		run, err := s.storedRun(ctx, "kr", id)
		if err != nil {
			t.Fatal(err)
		}
		return run.Boards["buy"][0].DerivedLevelPlan != nil
	}
	if read() {
		t.Fatal("no plan is built yet")
	}
	src.built.Store(true)
	advance(symbolReadTTL + time.Second)
	read() // answers the held run and reads it again behind
	deadline := time.Now().Add(2 * time.Second)
	for !read() {
		if time.Now().After(deadline) {
			t.Fatal("the plan built later never reached the cached run")
		}
		time.Sleep(time.Millisecond)
	}
	src.take()
	advance(24 * time.Hour)
	read()
	time.Sleep(20 * time.Millisecond)
	if v := src.take(); total(v) != 0 {
		t.Errorf("a run with its plans was read again: %s", describe(v))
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
