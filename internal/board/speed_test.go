package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// speedSource is a fake AT scoring client that counts every call per page
// view. A run answers 404 for a symbol it does not hold, as AT does.
type speedSource struct {
	mu      sync.Mutex
	calls   map[string]int
	runs    []at.ScoringRunSummary // newest first
	held    map[string]bool        // run id -> holds the symbol
	factors map[string]at.FactorValidation
	failAll bool
	// plan is attached to the symbol row at read time, as AT does.
	plan *at.DerivedLevelPlan
}

func (s *speedSource) count(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.calls == nil {
		s.calls = map[string]int{}
	}
	s.calls[name]++
}

// take returns the calls made since the last take.
func (s *speedSource) take() map[string]int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.calls
	s.calls = map[string]int{}
	return out
}

func total(calls map[string]int) int {
	n := 0
	for _, c := range calls {
		n += c
	}
	return n
}

func describe(calls map[string]int) string {
	var parts []string
	for name, n := range calls {
		parts = append(parts, fmt.Sprintf("%s=%d", name, n))
	}
	sort.Strings(parts)
	return strings.Join(parts, " ") + fmt.Sprintf(" (total %d)", total(calls))
}

func (s *speedSource) summary(id string) at.ScoringRunSummary {
	for _, r := range s.runs {
		if r.ID == id {
			return r
		}
	}
	return at.ScoringRunSummary{}
}

func (s *speedSource) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	s.count("LatestRun")
	if s.failAll {
		return nil, &at.CallError{Code: at.ErrorCodeValidationError}
	}
	return s.runs[:1], nil
}

func (s *speedSource) Runs(context.Context, string) ([]at.ScoringRunSummary, error) {
	s.count("Runs")
	if s.failAll {
		return nil, &at.CallError{Code: at.ErrorCodeValidationError}
	}
	return s.runs, nil
}

func (s *speedSource) body(id string) at.ScoringRun {
	run := testRun("kr")
	run.ScoringRunSummary = s.summary(id)
	run.Boards = map[string][]at.ScoringRow{"buy": {{Symbol: "SYN1", Name: "가상기업", BuyStrength: "377/500"}}, "sell": {}}
	return run
}

func (s *speedSource) Run(_ context.Context, _, id string) (at.ScoringRun, error) {
	s.count("Run")
	if s.failAll {
		return at.ScoringRun{}, &at.CallError{Code: at.ErrorCodeValidationError}
	}
	run := s.body(id)
	run.FactorValidation = s.factors
	return run, nil
}

func (s *speedSource) Symbol(_ context.Context, _, id, _ string) (at.ScoringRun, error) {
	s.count("Symbol")
	if s.failAll {
		return at.ScoringRun{}, &at.CallError{Code: at.ErrorCodeValidationError}
	}
	if !s.held[id] {
		return at.ScoringRun{}, &at.CallError{Code: at.ErrorCodeUpstreamUnavailable, Status: http.StatusNotFound}
	}
	run := s.body(id)
	for name, rows := range run.Boards {
		for i := range rows {
			rows[i].DerivedLevelPlan = s.plan
		}
		run.Boards[name] = rows
	}
	return run, nil
}

func speedRuns(n int) []at.ScoringRunSummary {
	base := time.Date(2026, 12, 11, 5, 0, 0, 0, time.UTC)
	var runs []at.ScoringRunSummary
	for i := 0; i < n; i++ {
		cutoff := base.Add(-time.Duration(i) * 30 * time.Minute)
		runs = append(runs, at.ScoringRunSummary{
			ID: fmt.Sprintf("%08x-1111-4111-8111-111111111111", 0xaaaa0000+i), Market: "kr", Session: "regular", CutoffAt: cutoff, StoredAt: cutoff,
		})
	}
	return runs
}

func newSpeedSource() *speedSource {
	runs := speedRuns(30)
	return &speedSource{
		runs:    runs,
		held:    map[string]bool{runs[0].ID: true}, // only the newest run holds SYN1
		factors: map[string]at.FactorValidation{"momentum": {ValidationState: "validated", Source: "synthetic"}},
	}
}

func serve(t *testing.T, h http.Handler, method, target string) *httptest.ResponseRecorder {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(method, target, nil))
	return w
}

// frozenClock pins nowFunc and returns a function that moves it.
func frozenClock(t *testing.T) func(time.Duration) {
	t.Helper()
	now := time.Date(2026, 12, 11, 6, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	return func(d time.Duration) { now = now.Add(d) }
}

// TestSymbolPageReadsAtMostOncePerRun counts the AT calls of a symbol detail
// page opened cold: the first view reads what it needs, the views after it
// read nothing, because a stored run never changes.
func TestSymbolPageReadsAtMostOncePerRun(t *testing.T) {
	advance := frozenClock(t)
	src := newSpeedSource()
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	newest := src.runs[0].ID
	target := "/symbol?market=kr&run=" + newest + "&symbol=SYN1"
	var views []map[string]int
	for range 3 {
		if w := serve(t, h, "GET", target); w.Code != 200 {
			t.Fatalf("GET %s = %d: %.200s", target, w.Code, w.Body.String())
		}
		views = append(views, src.take())
	}
	for i, v := range views {
		t.Logf("view %d: %s", i+1, describe(v))
	}
	if v := views[0]; v["Symbol"] > 1+firstMissStreak {
		t.Errorf("first view read %d symbol projections; the pinned run plus a 404 streak of %d is the bound", v["Symbol"], firstMissStreak)
	}
	if v := views[0]; v["Run"] > 1 || v["Runs"] > 1 {
		t.Errorf("first view read the run payload %d times and the run list %d times, want one each at most", v["Run"], v["Runs"])
	}
	for i, v := range views[1:] {
		if total(v) != 0 {
			t.Errorf("view %d made AT calls: %s", i+2, describe(v))
		}
	}
	// What AT attaches at read time (the run list, a row's level plan) is
	// shared for 30 s, then read again; the run-level factor read is not.
	advance(symbolReadTTL + time.Second)
	serve(t, h, "GET", target)
	if v := src.take(); v["Runs"] != 1 || v["Symbol"] != 1+firstMissStreak || v["Run"] != 0 {
		t.Errorf("after 31 s: %s, want Runs 1, Symbol %d and no Run call", describe(v), 1+firstMissStreak)
	}
}

// TestSymbolHistoryStopsAfterAStreakOfMisses: a symbol that is in the newest
// run only costs the pinned read plus the streak, not every run to the bound.
func TestSymbolHistoryStopsAfterAStreakOfMisses(t *testing.T) {
	frozenClock(t)
	src := newSpeedSource()
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, h, "GET", "/symbol?market=kr&run="+src.runs[0].ID+"&symbol=SYN1")
	got := src.take()
	if got["Symbol"] != 1+firstMissStreak {
		t.Fatalf("symbol reads = %d, want %d (pinned + %d misses): %s", got["Symbol"], 1+firstMissStreak, firstMissStreak, describe(got))
	}
}

// TestSymbolHistoryKeepsLookingPastAHit: the streak counts consecutive 404s.
func TestSymbolHistoryKeepsLookingPastAHit(t *testing.T) {
	frozenClock(t)
	src := newSpeedSource()
	// runs[1..] are older. Hold the symbol in runs[1] (previous run) so the search ends there.
	src.held[src.runs[1].ID] = true
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, h, "GET", "/symbol?market=kr&run="+src.runs[0].ID+"&symbol=SYN1")
	got := src.take()
	if got["Symbol"] > 1+firstRunBatch {
		t.Fatalf("symbol reads = %d: the previous run is in the first batch, so one batch is enough: %s", got["Symbol"], describe(got))
	}
}

// TestSymbolPageFactorValidationIsReadOncePerRun: the symbol projection omits
// the run-level factor provenance, so the stored run is read once per run id,
// and not at all when the cached newest run is the page's run.
func TestSymbolPageFactorValidationIsReadOncePerRun(t *testing.T) {
	frozenClock(t)
	src := newSpeedSource()
	old := src.runs[5]
	src.held[old.ID] = true
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	target := "/symbol?market=kr&run=" + old.ID + "&symbol=SYN1"
	for range 3 {
		serve(t, h, "GET", target)
	}
	got := src.take()
	if got["Run"] > 1 {
		t.Fatalf("stored run read %d times over 3 views, want 1: %s", got["Run"], describe(got))
	}
	// The newest run, already in the latest-run cache, needs no read at all.
	run := src.body(src.runs[0].ID)
	run.FactorValidation = src.factors
	h2, err := New(src, withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	src.take()
	serve(t, h2, "GET", "/symbol?market=kr&run="+src.runs[0].ID+"&symbol=SYN1")
	if got := src.take(); got["Run"] != 0 {
		t.Fatalf("the cached newest run was read again: %s", describe(got))
	}
}

// TestFactorValidationEmptyAnswerIsKeptForSymbolReadTTL: an empty factor
// validation is kept for symbolReadTTL, then the next view reads the run again
// once and keeps a filled answer for good (hk 8894).
func TestFactorValidationEmptyAnswerIsKeptForSymbolReadTTL(t *testing.T) {
	advance := frozenClock(t)
	src := newSpeedSource()
	src.factors = nil
	s := server{source: src, reads: newRunReads()}
	ctx, id := context.Background(), src.runs[5].ID
	factors, err := s.factorValidation(ctx, "kr", id)
	if err != nil || len(factors) != 0 {
		t.Fatalf("first read = %v, %v; want an empty answer without error", factors, err)
	}
	if got := src.take(); got["Run"] != 1 {
		t.Fatalf("first read: %s, want one Run", describe(got))
	}
	src.factors = map[string]at.FactorValidation{"momentum": {ValidationState: "validated", Source: "synthetic"}}
	advance(symbolReadTTL - time.Second)
	if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) != 0 {
		t.Fatalf("before the TTL = %v, %v; want the held empty answer", factors, err)
	}
	if got := src.take(); total(got) != 0 {
		t.Fatalf("before the TTL made AT calls: %s", describe(got))
	}
	advance(2 * time.Second)
	factors, err = s.factorValidation(ctx, "kr", id)
	if err != nil || len(factors) == 0 {
		t.Fatalf("after the TTL = %v, %v; want the filled answer", factors, err)
	}
	if got := src.take(); got["Run"] != 1 {
		t.Fatalf("after the TTL: %s, want one Run", describe(got))
	}
	advance(time.Hour)
	for range 3 {
		if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) == 0 {
			t.Fatalf("kept answer = %v, %v", factors, err)
		}
	}
	if got := src.take(); total(got) != 0 {
		t.Fatalf("the filled answer was read again: %s", describe(got))
	}
}

// TestStoredRunEmptyFactorValidationRevalidatesAfterTTL: on the shared-run
// path the held empty run keeps answering while one background reload runs
// after symbolReadTTL, and the filled answer is then kept (hk 8894).
func TestStoredRunEmptyFactorValidationRevalidatesAfterTTL(t *testing.T) {
	advance := frozenClock(t)
	src := newSpeedSource()
	src.factors = nil
	reads := newRunReads()
	reads.shareRuns()
	s := server{source: src, reads: reads}
	ctx, id := context.Background(), src.runs[5].ID
	factors, err := s.factorValidation(ctx, "kr", id)
	if err != nil || len(factors) != 0 {
		t.Fatalf("first read = %v, %v; want an empty answer without error", factors, err)
	}
	if got := src.take(); got["Run"] != 1 {
		t.Fatalf("first read: %s, want one Run", describe(got))
	}
	src.factors = map[string]at.FactorValidation{"momentum": {ValidationState: "validated", Source: "synthetic"}}
	advance(symbolReadTTL - time.Second)
	if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) != 0 {
		t.Fatalf("before the TTL = %v, %v; want the held empty answer", factors, err)
	}
	if got := src.take(); total(got) != 0 {
		t.Fatalf("before the TTL made AT calls: %s", describe(got))
	}
	advance(2 * time.Second)
	if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) != 0 {
		t.Fatalf("the view starting the reload = %v, %v; want the held run", factors, err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for len(factors) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the background reload never filled the factor validation")
		}
		time.Sleep(time.Millisecond)
		if factors, err = s.factorValidation(ctx, "kr", id); err != nil {
			t.Fatalf("while waiting = %v", err)
		}
	}
	if got := src.take(); got["Run"] != 1 {
		t.Fatalf("the reload: %s, want one Run", describe(got))
	}
	advance(time.Hour)
	for range 3 {
		if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) == 0 {
			t.Fatalf("kept answer = %v, %v", factors, err)
		}
	}
	if got := src.take(); total(got) != 0 {
		t.Fatalf("the filled answer was read again: %s", describe(got))
	}
}

// TestFactorValidationFilledAnswerIsReadOnceOverAnHour: a run carrying factor
// validation entries is read once on both paths, with a plan-free run on the
// stored-run path (hk 8894).
func TestFactorValidationFilledAnswerIsReadOnceOverAnHour(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name   string
		shared bool
	}{
		{"factors cache", false},
		{"storedRun", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			advance := frozenClock(t)
			src := newSpeedSource()
			reads := newRunReads()
			if tc.shared {
				reads.shareRuns()
			}
			s := server{source: src, reads: reads}
			id := src.runs[5].ID
			if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) == 0 {
				t.Fatalf("first read = %v, %v; want a filled answer", factors, err)
			}
			if got := src.take(); got["Run"] != 1 {
				t.Fatalf("first read: %s, want one Run", describe(got))
			}
			for i := range 12 {
				advance(5 * time.Minute)
				if factors, err := s.factorValidation(ctx, "kr", id); err != nil || len(factors) == 0 {
					t.Fatalf("read %d = %v, %v; want the kept filled answer", i, factors, err)
				}
			}
			if got := src.take(); total(got) != 0 {
				t.Fatalf("the filled answer was read again over an hour: %s", describe(got))
			}
		})
	}
}

// TestSearchUsesTheCachedNewestRun: a symbol search no longer reads the newest
// run list and the full run before every query.
func TestSearchUsesTheCachedNewestRun(t *testing.T) {
	frozenClock(t)
	src := newSpeedSource()
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	var views []map[string]int
	for range 3 {
		w := serve(t, h, "GET", "/symbol/search?market=kr&q=%EA%B0%80%EC%83%81")
		if w.Code != 200 && w.Code != http.StatusSeeOther {
			t.Fatalf("search = %d: %.200s", w.Code, w.Body.String())
		}
		views = append(views, src.take())
	}
	for i, v := range views {
		t.Logf("query %d: %s", i+1, describe(v))
	}
	if v := views[0]; v["Run"] > 1 || v["LatestRun"] > 1 {
		t.Errorf("first query: %s, want at most one newest-run check and one run read", describe(v))
	}
	for i, v := range views[1:] {
		if total(v) != 0 {
			t.Errorf("query %d made AT calls: %s", i+2, describe(v))
		}
	}
}

// TestHeadOfBoardPagesCallsNoAT: a HEAD probe is answered without running the
// page. A HEAD of an unknown path keeps its 404.
func TestHeadOfBoardPagesCallsNoAT(t *testing.T) {
	src := newSpeedSource()
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/", "/symbol", "/symbol?market=kr&run=" + src.runs[0].ID + "&symbol=SYN1", "/industry", "/movers", "/signals"} {
		w := serve(t, h, "HEAD", target)
		if w.Code != http.StatusOK {
			t.Errorf("HEAD %s = %d, want 200", target, w.Code)
		}
		if w.Body.Len() != 0 {
			t.Errorf("HEAD %s wrote a body", target)
		}
		if w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("HEAD %s lost the board's security headers", target)
		}
	}
	if got := src.take(); total(got) != 0 {
		t.Fatalf("HEAD made AT calls: %s", describe(got))
	}
	if w := serve(t, h, "HEAD", "/no-such-page"); w.Code != http.StatusNotFound {
		t.Errorf("HEAD /no-such-page = %d, want 404", w.Code)
	}
	// GET still runs the page.
	if w := serve(t, h, "GET", "/symbol?market=kr&run="+src.runs[0].ID+"&symbol=SYN1"); w.Code != 200 || total(src.take()) == 0 {
		t.Errorf("GET of the same page did not run it")
	}
}

// TestSymbolHistoryReusesTheLatestRunList: with the latest-run cache holding
// the run list, the symbol page does not ask AT for the list (limit 100).
func TestSymbolHistoryReusesTheLatestRunList(t *testing.T) {
	src := newSpeedSource()
	newest := src.body(src.runs[0].ID)
	h, err := New(src, func(s *server) { s.latest.store("kr", src.runs, newest) })
	if err != nil {
		t.Fatal(err)
	}
	serve(t, h, "GET", "/symbol?market=kr&run="+newest.ID+"&symbol=SYN1")
	if got := src.take(); got["Runs"] != 0 || got["Symbol"] == 0 {
		t.Fatalf("calls = %s, want no Runs call and the symbol reads", describe(got))
	}
}

func newCountingChart(t *testing.T) (*chartUpstream, http.Handler, func(time.Duration)) {
	t.Helper()
	chart := newChartUpstream(t)
	now := time.Date(2026, 1, 2, 21, 30, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(chart))
	if err != nil {
		t.Fatal(err)
	}
	return chart, h, func(d time.Duration) { now = now.Add(d) }
}

func TestChartReadsAreSharedForThirtySeconds(t *testing.T) {
	chart, h, advance := newCountingChart(t)
	const data = "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h"
	for _, target := range []string{chartPath + "1h", data, data + "&panels=context"} {
		if w := serve(t, h, "GET", target); w.Code != 200 {
			t.Fatalf("GET %s = %d", target, w.Code)
		}
	}
	q, atCalls := chart.seen()
	if chart.reads != 1 || atCalls != 0 {
		t.Fatalf("three views: reads=%d AT=%d", chart.reads, atCalls)
	}
	advance(29 * time.Second)
	serve(t, h, "GET", chartPath+"1h")
	if got, _ := chart.seen(); got.AsOf != q.AsOf || chart.reads != 1 {
		t.Fatalf("29 s later the chart read again")
	}
	advance(2 * time.Second)
	serve(t, h, "GET", chartPath+"1h")
	if got, _ := chart.seen(); got.AsOf == q.AsOf || chart.reads != 2 {
		t.Fatalf("31 s later the chart did not read again")
	}
	serve(t, h, "GET", chartPath+"1d")
	if got, calls := chart.seen(); got.TF != "1d" || calls != 0 || chart.reads != 3 {
		t.Fatalf("daily chart request=%+v reads=%d AT=%d", got, chart.reads, calls)
	}
}

func TestChartBarFailureIsNotShared(t *testing.T) {
	chart, h, _ := newCountingChart(t)
	chart.err = context.DeadlineExceeded
	if body := serve(t, h, "GET", chartPath+"1h").Body.String(); !strings.Contains(body, "차트 봉을 불러오지 못했습니다") {
		t.Fatalf("a failed bar read did not show its error: %.300s", body)
	}
	chart.err = nil
	if body := serve(t, h, "GET", chartPath+"1h").Body.String(); strings.Contains(body, "차트 봉을 불러오지 못했습니다") {
		t.Fatalf("the failure was kept: %.300s", body)
	}
}

// TestSymbolReadSeesAPlanAttachedAfterTheFirstView: AT attaches the level plan
// to a stored run's symbol row when it is read, so a view made before the plan
// build must not keep showing "no plan" (or a superseded plan) for good.
func TestSymbolReadSeesAPlanAttachedAfterTheFirstView(t *testing.T) {
	advance := frozenClock(t)
	src := newSpeedSource()
	s := server{source: src, reads: newRunReads()}
	id := src.runs[0].ID
	first, err := s.symbolRun(context.Background(), "kr", id, "SYN1")
	if err != nil || first.Boards["buy"][0].DerivedLevelPlan != nil {
		t.Fatalf("first read = %v, plan %v", err, first.Boards["buy"][0].DerivedLevelPlan)
	}
	src.plan = &at.DerivedLevelPlan{State: "active", BuyLimitPrice: stringPtr("100")}
	if again, _ := s.symbolRun(context.Background(), "kr", id, "SYN1"); again.Boards["buy"][0].DerivedLevelPlan != nil {
		t.Fatal("a read inside the TTL asked AT again")
	}
	advance(symbolReadTTL + time.Second)
	later, err := s.symbolRun(context.Background(), "kr", id, "SYN1")
	if err != nil || later.Boards["buy"][0].DerivedLevelPlan == nil {
		t.Fatalf("the plan attached after the first view is not shown after the TTL: %v", err)
	}
	src.plan = &at.DerivedLevelPlan{State: "active", BuyLimitPrice: stringPtr("90")}
	advance(symbolReadTTL + time.Second)
	if replaced, _ := s.symbolRun(context.Background(), "kr", id, "SYN1"); *replaced.Boards["buy"][0].DerivedLevelPlan.BuyLimitPrice != "90" {
		t.Fatal("a replaced plan is not shown after the TTL")
	}
}

// TestSymbolMissIsNotKeptForLong: a 404 can be an AT outage or a flag that is
// off, so the next read after the TTL asks again.
func TestSymbolMissIsNotKeptForLong(t *testing.T) {
	advance := frozenClock(t)
	src := newSpeedSource()
	s := server{source: src, reads: newRunReads()}
	id := src.runs[3].ID
	if _, err := s.symbolRun(context.Background(), "kr", id, "SYN1"); err == nil {
		t.Fatal("run 3 holds no SYN1 yet")
	}
	src.held[id] = true
	if _, err := s.symbolRun(context.Background(), "kr", id, "SYN1"); err == nil {
		t.Fatal("a miss inside the TTL asked AT again")
	}
	advance(symbolReadTTL + time.Second)
	if _, err := s.symbolRun(context.Background(), "kr", id, "SYN1"); err != nil {
		t.Fatalf("a miss outlived the TTL: %v", err)
	}
}

// TestSymbolHistoryNeedsMoreThanTheNewestRunInTheCachedList: the foreground
// newest-run check leaves a one-run list in the latest-run cache; that is not
// a history, so the shared list read is used.
func TestSymbolHistoryNeedsMoreThanTheNewestRunInTheCachedList(t *testing.T) {
	frozenClock(t)
	src := newSpeedSource()
	newest := src.body(src.runs[0].ID)
	h, err := New(src, func(s *server) { s.latest.store("kr", src.runs[:1], newest) })
	if err != nil {
		t.Fatal(err)
	}
	serve(t, h, "GET", "/symbol?market=kr&run="+newest.ID+"&symbol=SYN1")
	if got := src.take(); got["Runs"] != 1 {
		t.Fatalf("calls = %s, want one Runs call", describe(got))
	}
}

func TestPanelsOnlyChartReadSkipsThePivots(t *testing.T) {
	chart, _, _ := newCountingChart(t)
	s := server{chart: chart, reads: newRunReads()}
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, kst)
	until := from.AddDate(0, 0, 2)
	var view chartView
	panels, _, ok := s.marketBars(context.Background(), &view, "upbit", "KRW-BTC", "1h", from, until, nowFunc(), true)
	if !ok || len(panels.pivots) != 0 {
		t.Fatalf("panels-only read = %+v, %v", panels, ok)
	}
	full, _, ok := s.marketBars(context.Background(), &view, "upbit", "KRW-BTC", "1h", from, until, nowFunc(), false)
	if !ok || len(full.pivots) == 0 || chart.reads != 1 {
		t.Fatalf("full pivots = %+v, reads = %d, ok = %v", full.pivots, chart.reads, ok)
	}
}
