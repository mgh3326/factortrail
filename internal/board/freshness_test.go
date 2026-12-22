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

const (
	scheduleRunID = "19550000-0000-4000-8000-000000000001"
	changeRunID   = "13280000-0000-4000-8000-000000000002"
)

// dayRuns is the 12-09 situation of hk 8603: yesterday's 19:55 after-hours
// schedule run and today's 13:28 follower change run.
func dayRuns() (schedule, change at.ScoringRun) {
	kstDay := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, kst) }
	schedule = testRun("kr")
	schedule.ID, schedule.Session = scheduleRunID, "after_hours"
	schedule.CutoffAt, schedule.StoredAt = kstDay(8, 19, 55), kstDay(8, 19, 55)
	basis := kstDay(8, 19, 55)
	schedule.PriceBasisAt = &basis
	change = testRun("kr")
	change.ID, change.Session = changeRunID, "regular"
	change.CutoffAt, change.StoredAt = kstDay(9, 13, 28), kstDay(9, 13, 28)
	prev := kstDay(8, 20, 0)
	change.PriceBasisAt = &prev
	return schedule, change
}

// ordered serves AT's newest-first latest run, and the full list oldest first,
// so a default taken from the list head would be the wrong run.
type ordered struct {
	*fixture
	newest at.ScoringRunSummary
}

func (o ordered) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	return []at.ScoringRunSummary{o.newest}, o.err
}

type panicOnceLatestSource struct {
	*fixture
	head  at.ScoringRunSummary
	calls atomic.Int32
}

func (s *panicOnceLatestSource) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	if s.calls.Add(1) == 1 {
		panic("fixture panic")
	}
	return []at.ScoringRunSummary{s.head}, nil
}

func TestPanickingNewestRunCheckStaysVisibleUntilSuccess(t *testing.T) {
	schedule, _ := dayRuns()
	source := &panicOnceLatestSource{fixture: &fixture{run: schedule}, head: schedule.ScoringRunSummary}
	cache := newLatestRunCache(source)
	cache.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)

	cache.verifyLatest(context.Background(), "kr")
	if got := cache.snapshot("kr"); got.lastErr == nil {
		t.Fatal("panicking newest-run check was not recorded in the snapshot")
	}

	state := verifyState{}
	cache.verify(context.Background(), "kr", &state)
	if got := cache.snapshot("kr"); got.lastErr != nil {
		t.Fatalf("successful newest-run check did not clear the failure: %v", got.lastErr)
	}
}

type staleVerifyPanicSource struct {
	*fixture
	newer   at.ScoringRun
	older   at.ScoringRun
	started chan struct{}
	release chan struct{}
}

func (s *staleVerifyPanicSource) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	return []at.ScoringRunSummary{s.older.ScoringRunSummary}, nil
}

func (s *staleVerifyPanicSource) Runs(context.Context, string) ([]at.ScoringRunSummary, error) {
	return []at.ScoringRunSummary{s.newer.ScoringRunSummary, s.older.ScoringRunSummary}, nil
}

func (s *staleVerifyPanicSource) Run(_ context.Context, _ string, id string) (at.ScoringRun, error) {
	if id == s.older.ID {
		close(s.started)
		<-s.release
		panic("older detail panic")
	}
	return s.newer, nil
}

func TestStaleVerificationPanicDoesNotFailNewerCachedRun(t *testing.T) {
	cached, older := dayRuns()
	newer := older
	newer.ID = "99990000-0000-4000-8000-000000000003"
	newer.CutoffAt = older.CutoffAt.Add(time.Minute)
	source := &staleVerifyPanicSource{
		fixture: &fixture{}, newer: newer, older: older,
		started: make(chan struct{}), release: make(chan struct{}),
	}
	cache := newLatestRunCache(source)
	cache.store("kr", []at.ScoringRunSummary{cached.ScoringRunSummary}, cached)

	checkDone := make(chan struct{})
	go func() {
		defer close(checkDone)
		cache.verifyLatest(context.Background(), "kr")
	}()
	select {
	case <-source.started:
	case <-time.After(time.Second):
		t.Fatal("foreground detail read did not start")
	}

	cache.refreshIfDue(context.Background(), "kr")
	deadline := time.Now().Add(time.Second)
	for cache.snapshot("kr").run.ID != newer.ID && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := cache.snapshot("kr"); got.run.ID != newer.ID {
		t.Fatalf("background refresh did not commit newer run: %s", got.run.ID)
	}
	close(source.release)
	select {
	case <-checkDone:
	case <-time.After(time.Second):
		t.Fatal("foreground verification did not finish after panic")
	}
	got := cache.snapshot("kr")
	if got.lastErr != nil || !got.verifyFailAt.IsZero() {
		t.Fatalf("stale panic affected newer run: error=%v cooldown=%v", got.lastErr, got.verifyFailAt)
	}
}

// noBackground keeps the background refresh quiet for a market, so a test
// drives the open's own check alone.
func noBackground(market string) Option {
	return func(s *server) { s.latest.market(market).attempt = time.Now().Add(time.Hour) }
}

// agedLatestAt primes the cache with run read at the given time.
func agedLatestAt(run at.ScoringRun, when time.Time) Option {
	return func(s *server) {
		s.latest.store(run.Market, []at.ScoringRunSummary{run.ScoringRunSummary}, run)
		s.latest.market(run.Market).fetched = when
	}
}

// agedLatest primes the latest-run cache with run, as if it was read age ago.
func agedLatest(run at.ScoringRun, age time.Duration) Option {
	return func(s *server) {
		s.latest.store(run.Market, []at.ScoringRunSummary{run.ScoringRunSummary}, run)
		s.latest.market(run.Market).fetched = time.Now().Add(-age)
	}
}

func TestDefaultRunIsNewestStoredRunIncludingChangeRun(t *testing.T) {
	schedule, change := dayRuns()
	source := ordered{
		fixture: &fixture{
			run:  change,
			runs: []at.ScoringRunSummary{schedule.ScoringRunSummary, change.ScoringRunSummary},
			byID: map[string]at.ScoringRun{scheduleRunID: schedule, changeRunID: change},
		},
		newest: change.ScoringRunSummary,
	}
	// The snapshot still holds yesterday's 19:55 run and is old: the default
	// open must show the newer change run, not the cached one.
	h, err := New(source, agedLatest(schedule, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, "회차 "+shortID(changeRunID), "2026-12-09 13:28 KST")
	rejectText(t, body, "회차 "+shortID(scheduleRunID), "오래된 값일 수 있음")
	if got := request(t, h, "GET", "/latest-status?market=kr", false, 200); !strings.Contains(got, changeRunID) {
		t.Fatalf("cache was not renewed with the newest run: %s", got)
	}
}

func TestNewestFirstOrdersByCutoffWhateverTheSourceOrderOrTrigger(t *testing.T) {
	schedule, change := dayRuns()
	for _, in := range [][]at.ScoringRunSummary{
		{schedule.ScoringRunSummary, change.ScoringRunSummary},
		{change.ScoringRunSummary, schedule.ScoringRunSummary},
	} {
		if got := newestFirst(in); got[0].ID != changeRunID || got[1].ID != scheduleRunID {
			t.Fatalf("newestFirst(%v) = %v, want change run first", in, got)
		}
	}
	tie := change.ScoringRunSummary
	tie.ID, tie.StoredAt = "99990000-0000-4000-8000-000000000003", tie.StoredAt.Add(time.Second)
	if got := newestFirst([]at.ScoringRunSummary{change.ScoringRunSummary, tie}); got[0].ID != tie.ID {
		t.Fatalf("same cutoff must order by stored time, got %v", got)
	}
}

func TestDefaultPageShowsThreeTimesSeparately(t *testing.T) {
	_, change := dayRuns()
	source := &fixture{run: change, runs: []at.ScoringRunSummary{change.ScoringRunSummary}}
	h, err := New(source, agedLatest(change, 30*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	// generated 13:28 today, basis yesterday 20:00, receipt = the cached read.
	requireText(t, body,
		`회차 생성 <span data-generated>2026-12-09 13:28 KST</span>`,
		`입력 기준 <span data-basis>2026-12-08 20:00 KST</span>`,
		`마지막 정상 수신 <span data-receipt>`,
		"회차 생성일보다 이전 거래일의 입력입니다")
	rejectText(t, body, `id="freshness-reason"`)
	if strings.Contains(body, `data-receipt>2026-12-09 13:28`) {
		t.Fatal("receipt time must not be the run time")
	}
}

func TestStaleDefaultRunSaysWhy(t *testing.T) {
	schedule, _ := dayRuns()
	source := &fixture{
		run: schedule, runs: []at.ScoringRunSummary{schedule.ScoringRunSummary},
		err: &at.CallError{Code: at.ErrorCodeTimeout},
	}
	read := time.Now().Add(-time.Hour) // fixed once: no minute boundary between setup and assertion
	h, err := New(source, agedLatestAt(schedule, read))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, `id="freshness-reason"`, "오래된 값일 수 있음", "새 회차 조회 실패 · AT 응답 시간 초과", "마지막 정상 수신 "+date(read),
		"회차 생성 <span data-generated>2026-12-08 19:55 KST")
	// An open tab learns the same reason from the status endpoint.
	if status := request(t, h, "GET", "/latest-status?market=kr", false, 200); !strings.Contains(status, "AT 응답 시간 초과") {
		t.Fatalf("status lacks the stale reason: %s", status)
	}
}

func TestRefreshFailureStaysVisibleWhileARetryRuns(t *testing.T) {
	schedule, _ := dayRuns()
	c := newLatestRunCache(&fixture{err: &at.CallError{Code: at.ErrorCodeTimeout}})
	c.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	c.market("kr").lastErr, c.market("kr").errAt = &at.CallError{Code: at.ErrorCodeTimeout}, time.Now()
	c.refreshIfDue(context.Background(), "kr") // starts a retry; the failure must still be reported
	if c.snapshot("kr").lastErr == nil {
		t.Fatal("starting a retry cleared the failure the page must show")
	}
}

func moverFreshnessAt(readAgo, receivedAgo time.Duration, stale map[string]time.Time, gaps map[string]string) freshnessView {
	return moverFreshnessBasis(kstAt(13, 40, 0), readAgo, receivedAgo, stale, gaps)
}

func moverFreshnessBasis(basis time.Time, readAgo, receivedAgo time.Duration, stale map[string]time.Time, gaps map[string]string) freshnessView {
	now := kstAt(14, 22, 0)
	bar := MoverBar{At: basis, ReceivedAt: now.Add(-receivedAgo)}
	d := MoverData{Bars: map[string][]MoverBar{"267260": {bar}}, ReadAt: now.Add(-readAgo), Stale: stale, Gaps: gaps}
	return buildMovers(d, now).Freshness
}

func TestMoverThreeTimesAndStaleReason(t *testing.T) {
	// A backfill delivered the old 13:40 minute a minute ago: the receipt is
	// recent, but the newest stored minute still trails the clock by 42 min.
	if v := moverFreshnessAt(5*time.Second, time.Minute, nil, nil); !strings.Contains(v.Reason, "수집 지연") ||
		!strings.Contains(v.Reason, "현재보다 42분 뒤처져") || v.Receipt != "2026-12-03 14:21 KST" {
		t.Fatalf("backfilled old minute = %+v", v)
	}
	// Current read of old stored minutes: AT's collector is behind.
	v := moverFreshnessAt(5*time.Second, 40*time.Minute, nil, nil)
	if v.Generated != "2026-12-03 14:21:55 KST" || v.Basis != "저장 분봉 2026-12-03 13:40 KST" || v.Receipt != "2026-12-03 13:42 KST" {
		t.Fatalf("three times = %+v", v)
	}
	if !strings.Contains(v.Reason, "수집 지연") || !strings.Contains(v.Reason, "읽기는 정상") {
		t.Fatalf("collection delay reason = %q", v.Reason)
	}
	// Current minutes read long ago: the board did not renew its read.
	if v := moverFreshnessBasis(kstAt(14, 19, 0), 10*time.Minute, time.Minute, nil, nil); !strings.Contains(v.Reason, "읽기 지연") || !strings.Contains(v.Reason, "10분") {
		t.Fatalf("stale read reason = %q", v.Reason)
	}
	// A failed bar read keeps the older values and names when they were read.
	kept := kstAt(13, 41, 0)
	v = moverFreshnessBasis(kstAt(14, 19, 0), 5*time.Second, time.Minute, map[string]time.Time{"분봉": kept}, map[string]string{"분봉": "읽을 수 없음"})
	if !strings.Contains(v.Reason, "분봉 읽기 실패") || !strings.Contains(v.Reason, "2026-12-03 13:41 KST") {
		t.Fatalf("failed read reason = %q", v.Reason)
	}
	// Fresh read, fresh receipt: no reason.
	if v := moverFreshnessBasis(kstAt(14, 19, 0), 5*time.Second, time.Minute, nil, nil); v.Reason != "" {
		t.Fatalf("fresh value carries a reason: %q", v.Reason)
	}
}

func TestMoversPageRendersThreeTimesAndReason(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	data.Stale = map[string]time.Time{"분봉": now.Add(-20 * time.Minute)}
	data.Gaps = map[string]string{"분봉": "읽을 수 없음"}
	run := testRun("kr")
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(f, nil, WithMovers(moverFake{data: data}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, `id="movers-freshness"`, "읽은 시각 ", "입력 기준 저장 분봉 ", "마지막 정상 수신 ", `id="movers-freshness-reason"`, "분봉 읽기 실패")
}

func TestDefaultOpenSeesNewRunStoredSecondsAfterTheLastRead(t *testing.T) {
	schedule, change := dayRuns()
	source := ordered{
		fixture: &fixture{run: change, runs: []at.ScoringRunSummary{change.ScoringRunSummary, schedule.ScoringRunSummary},
			byID: map[string]at.ScoringRun{scheduleRunID: schedule, changeRunID: change}},
		newest: change.ScoringRunSummary,
	}
	// The cached run was read five seconds ago; AT stored a newer run since.
	h, err := New(source, agedLatest(schedule, 5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, "회차 "+shortID(changeRunID))
	rejectText(t, body, "회차 "+shortID(scheduleRunID))
}

// racingSource holds the background read of run A until released, while AT's
// newest run is B.
type racingSource struct {
	*fixture
	a, b       at.ScoringRun
	releaseA   chan struct{}
	startedA   chan struct{}
	failA      bool
	latestCall atomic.Int32
	runBCall   atomic.Int32
	runBDelay  time.Duration
	startedB   chan struct{}
	releaseB   chan struct{}
	latestWait time.Duration
	gateRuns   chan struct{}
	runsCall   atomic.Int32
	gateLatest chan struct{}
	latestErr  error
	runsErr    error
}

func (s *racingSource) Runs(ctx context.Context, _ string) ([]at.ScoringRunSummary, error) {
	s.runsCall.Add(1)
	if s.gateRuns != nil {
		select {
		case <-s.gateRuns:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.runsErr != nil {
		return nil, s.runsErr
	}
	if s.latestErr != nil {
		return nil, s.latestErr
	}
	return []at.ScoringRunSummary{s.a.ScoringRunSummary}, nil
}

func (s *racingSource) LatestRun(ctx context.Context, _ string) ([]at.ScoringRunSummary, error) {
	s.latestCall.Add(1)
	if s.latestWait > 0 {
		time.Sleep(s.latestWait)
	}
	if s.gateLatest != nil {
		select {
		case <-s.gateLatest:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if s.latestErr != nil {
		return nil, s.latestErr
	}
	return []at.ScoringRunSummary{s.b.ScoringRunSummary}, nil
}

func (s *racingSource) Run(ctx context.Context, _ string, id string) (at.ScoringRun, error) {
	if id == s.a.ID {
		select {
		case s.startedA <- struct{}{}:
		default:
		}
		<-s.releaseA
		if s.failA {
			return at.ScoringRun{}, &at.CallError{Code: at.ErrorCodeTimeout}
		}
		return s.a, nil
	}
	s.runBCall.Add(1)
	if s.releaseB != nil {
		close(s.startedB)
		select {
		case <-s.releaseB:
		case <-ctx.Done():
			return at.ScoringRun{}, ctx.Err()
		}
	}
	if s.runBDelay > 0 {
		select {
		case <-time.After(s.runBDelay):
		case <-ctx.Done():
			return at.ScoringRun{}, ctx.Err()
		}
	}
	return s.b, nil
}

func waitRefreshDone(t *testing.T, h interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
}) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if body := request(t, h, "GET", "/latest-status?market=kr", false, 200); strings.Contains(body, `"loading":false`) {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatal("background refresh did not finish")
}

func TestSlowBackgroundReadOfOlderRunCannotOverwriteNewerRun(t *testing.T) {
	for _, failA := range []bool{false, true} {
		schedule, change := dayRuns()
		src := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), failA: failA}
		var cache *latestRunCache
		h, err := New(src, func(s *server) { cache = s.latest })
		if err != nil {
			t.Fatal(err)
		}
		// The background refresh lists A and holds its detail read; then an
		// open lists B and publishes it.
		cache.refreshIfDue(context.Background(), "kr")
		<-src.startedA
		body := request(t, h, "GET", "/?market=kr", false, 200)
		requireText(t, body, "회차 "+shortID(changeRunID))
		close(src.releaseA) // A's slow detail finishes last
		time.Sleep(20 * time.Millisecond)
		status := request(t, h, "GET", "/latest-status?market=kr", false, 200)
		if !strings.Contains(status, `"run_id":"`+changeRunID+`"`) || strings.Contains(status, `"failed":true`) {
			t.Fatalf("failA=%v: late result of run A changed the cache: %s", failA, status)
		}
		requireText(t, request(t, h, "GET", "/?market=kr", false, 200), "회차 "+shortID(changeRunID))
	}
}

func TestConcurrentDefaultOpensShareOneCheckAndFailureCoolsDown(t *testing.T) {
	schedule, change := dayRuns()
	src := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), gateLatest: make(chan struct{})}
	close(src.releaseA)
	h, err := New(src, noBackground("kr"))
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() { defer wg.Done(); request(t, h, "GET", "/?market=kr", false, 200) }()
	}
	time.Sleep(50 * time.Millisecond)
	close(src.gateLatest)
	wg.Wait()
	if got := src.latestCall.Load(); got != 1 {
		t.Fatalf("latest run read %d times for 6 concurrent opens, want 1", got)
	}
	if got := src.runBCall.Load(); got != 1 {
		t.Fatalf("run B read %d times, want 1", got)
	}
	// After a failed check, opens inside the cooldown keep the cached run and
	// its reason without calling AT again.
	src2 := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), latestErr: &at.CallError{Code: at.ErrorCodeTimeout}}
	close(src2.releaseA)
	h2, err := New(src2, agedLatest(schedule, time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		body := request(t, h2, "GET", "/?market=kr", false, 200)
		requireText(t, body, "새 회차 조회 실패 · AT 응답 시간 초과", "회차 "+shortID(scheduleRunID))
	}
	if got := src2.latestCall.Load(); got != 1 {
		t.Fatalf("failed check repeated %d times inside the cooldown, want 1", got)
	}
}

func TestLateSuccessOfOlderRunCannotHideFailureToLoadNewerRun(t *testing.T) {
	schedule, change := dayRuns()
	c := newLatestRunCache(&fixture{})
	background := c.observed("kr", &schedule.ScoringRunSummary) // lists A
	verify := c.observed("kr", &change.ScoringRunSummary)       // lists B and starts its detail read
	// B's detail fails; then A's detail, read under the older lookup, arrives.
	c.failed("kr", verify, change.ScoringRunSummary, &at.CallError{Code: at.ErrorCodeTimeout})
	if c.publish("kr", background, []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule) {
		t.Fatal("the older lookup's run was published over the newer head")
	}
	if c.snapshot("kr").lastErr == nil {
		t.Fatal("the failure to load run B was hidden by a late read of run A")
	}
	// Run B itself clears it.
	c.publish("kr", verify, []at.ScoringRunSummary{change.ScoringRunSummary, schedule.ScoringRunSummary}, change)
	if got := c.snapshot("kr"); got.lastErr != nil || got.run.ID != changeRunID {
		t.Fatalf("after run B: err=%v run=%s", got.lastErr, got.run.ID)
	}
}

func TestStoreRejectsOlderRunTogetherWithItsList(t *testing.T) {
	schedule, change := dayRuns()
	c := newLatestRunCache(&fixture{})
	t1, t2 := c.observed("kr", &schedule.ScoringRunSummary), c.observed("kr", &change.ScoringRunSummary)
	c.publish("kr", t2, []at.ScoringRunSummary{change.ScoringRunSummary, schedule.ScoringRunSummary}, change)
	if c.publish("kr", t1, []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule) {
		t.Fatal("older run published over a newer one")
	}
	if got := c.snapshot("kr"); got.run.ID != changeRunID || got.runs[0].ID != changeRunID || len(got.runs) != 2 {
		t.Fatalf("picker list and shown run diverged: run=%s runs=%v", got.run.ID, got.runs)
	}
}

func TestEmptyLatestAnswerClearsAStaleRunOnlyWhenItIsNewer(t *testing.T) {
	schedule, _ := dayRuns()
	c := newLatestRunCache(&fixture{})
	older := c.observed("kr", &schedule.ScoringRunSummary)
	c.publish("kr", older, []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	newer := c.observed("kr", nil)
	if !c.publish("kr", newer, nil, at.ScoringRun{}) {
		t.Fatal("a newer empty answer was refused")
	}
	got := c.snapshot("kr")
	if got.run.ID != "" || len(got.runs) != 0 || got.fetched.IsZero() || got.rev != 2 {
		t.Fatalf("removed run still cached: %+v", got)
	}
	if c.publish("kr", older, []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule) {
		t.Fatal("an older lookup brought a removed run back")
	}
	// An empty answer from a lookup older than the snapshot is refused.
	c2 := newLatestRunCache(&fixture{})
	o := c2.observed("kr", nil)
	n := c2.observed("kr", &schedule.ScoringRunSummary)
	c2.publish("kr", n, []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	if c2.publish("kr", o, nil, at.ScoringRun{}) || c2.snapshot("kr").run.ID == "" {
		t.Fatal("an older empty answer replaced a newer snapshot")
	}
}

func TestVerifyDetailReadHasItsOwnBudget(t *testing.T) {
	prevList, prevDetail := verifyListBudget, verifyDetailBudget
	verifyListBudget, verifyDetailBudget = 80*time.Millisecond, 2*time.Second
	t.Cleanup(func() { verifyListBudget, verifyDetailBudget = prevList, prevDetail })
	schedule, change := dayRuns()
	// The list read takes most of its budget and the detail read takes longer
	// than the whole list budget: one shared deadline would cut it short.
	src := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), latestWait: 60 * time.Millisecond, runBDelay: 300 * time.Millisecond}
	close(src.releaseA)
	h, err := New(src, noBackground("kr"))
	if err != nil {
		t.Fatal(err)
	}
	requireText(t, request(t, h, "GET", "/?market=kr", false, 200), "회차 "+shortID(changeRunID))
}

func TestWaiterSurvivesTheLeaderDisconnecting(t *testing.T) {
	schedule, change := dayRuns()
	src := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), gateLatest: make(chan struct{})}
	close(src.releaseA)
	h, err := New(src, agedLatest(schedule, 5*time.Second), noBackground("kr"))
	if err != nil {
		t.Fatal(err)
	}
	leaderCtx, leave := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/?market=kr", nil).WithContext(leaderCtx))
	}()
	for src.latestCall.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	waiter := make(chan string, 1)
	go func() { waiter <- request(t, h, "GET", "/?market=kr", false, 200) }()
	time.Sleep(30 * time.Millisecond)
	leave() // the leader's client goes away mid-read
	close(src.gateLatest)
	wg.Wait()
	requireText(t, <-waiter, "회차 "+shortID(changeRunID))
}

func TestMoverStaleReadIsNotBlamedOnCollection(t *testing.T) {
	// Read at 14:17 with a 14:06 minute received 14:15; reads then failed.
	now := kstAt(14, 22, 0)
	bar := MoverBar{At: kstAt(14, 6, 0), ReceivedAt: kstAt(14, 15, 0)}
	d := MoverData{Bars: map[string][]MoverBar{"267260": {bar}}, ReadAt: kstAt(14, 17, 0)}
	v := buildMovers(d, now).Freshness
	if !strings.Contains(v.Reason, "읽기 지연") || strings.Contains(v.Reason, "읽기는 정상") || strings.Contains(v.Reason, "수집 지연 · 최신") {
		t.Fatalf("an old read was attributed to collection: %q", v.Reason)
	}
	// A read that was already behind when it was taken says so.
	d.ReadAt = kstAt(14, 22, 0).Add(-3 * time.Minute)
	d.Bars["267260"][0].At = kstAt(13, 40, 0)
	if v := buildMovers(d, now).Freshness; !strings.Contains(v.Reason, "읽기 지연") || !strings.Contains(v.Reason, "읽은 시점에도") {
		t.Fatalf("lag at read time missing: %q", v.Reason)
	}
}

func TestRolledBackLatestRunReplacesTheWithdrawnOne(t *testing.T) {
	schedule, change := dayRuns()
	// AT withdrew run B (the change run); its newest run is A again.
	src := ordered{
		fixture: &fixture{run: schedule, runs: []at.ScoringRunSummary{schedule.ScoringRunSummary},
			byID: map[string]at.ScoringRun{scheduleRunID: schedule}},
		newest: schedule.ScoringRunSummary,
	}
	h, err := New(src, agedLatest(change, 5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, "회차 "+shortID(scheduleRunID))
	rejectText(t, body, "회차 "+shortID(changeRunID))
	if got := request(t, h, "GET", "/latest-status?market=kr", false, 200); strings.Contains(got, changeRunID) {
		t.Fatalf("withdrawn run still cached: %s", got)
	}
}

func TestBackgroundFailureDoesNotSkipTheFirstForegroundCheck(t *testing.T) {
	schedule, change := dayRuns()
	src := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1),
		runsErr: &at.CallError{Code: at.ErrorCodeTimeout}}
	close(src.releaseA)
	var cache *latestRunCache
	h, err := New(src, agedLatest(schedule, 5*time.Second), func(s *server) { cache = s.latest })
	if err != nil {
		t.Fatal(err)
	}
	// The background list (limit 100) fails first; the one-run lookup works.
	cache.refreshIfDue(context.Background(), "kr")
	for deadline := time.Now().Add(time.Second); cache.snapshot("kr").lastErr == nil; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("background failure was not recorded")
		}
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, "회차 "+shortID(changeRunID))
	if src.latestCall.Load() != 1 {
		t.Fatalf("foreground lookup calls = %d, want 1", src.latestCall.Load())
	}
}

// foregroundTicket takes the lookup ticket a newest-run check takes when its
// list read starts. The list has resolved by the time the tests below record
// the background answer, the order the lock allows.
func foregroundTicket(c *latestRunCache, market string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	entry.seq++
	return entry.seq
}

func TestForegroundFailureArmsCooldownAfterNewerBackgroundListFailure(t *testing.T) {
	schedule, _ := dayRuns()
	timeout := &at.CallError{Code: at.ErrorCodeTimeout}
	src := &racingSource{fixture: &fixture{}, a: schedule, b: schedule, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), latestErr: timeout}
	var cache *latestRunCache
	h, err := New(src, noBackground("kr"), agedLatest(schedule, time.Minute), func(s *server) { cache = s.latest })
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	fg := foregroundTicket(cache, "kr")
	version, _ := cache.backgroundListVersion(ctx, "kr")
	bg, accepted := cache.recordBackgroundList(ctx, "kr", version, nil, timeout)
	if !accepted {
		t.Fatal("background list failure was not accepted")
	}
	cache.failed("kr", bg, at.ScoringRunSummary{}, timeout)
	cache.verifyFailed("kr", fg, at.ScoringRunSummary{}, timeout)
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, "새 회차 조회 실패 · AT 응답 시간 초과", "회차 "+shortID(scheduleRunID))
	if got := src.latestCall.Load(); got != 0 {
		t.Fatalf("newest-run check ran %d times inside the cooldown, want 0", got)
	}
}

func TestLateForegroundFailureSupersededByNewerHeadDoesNotArmCooldown(t *testing.T) {
	_, change := dayRuns()
	c := newLatestRunCache(&fixture{})
	ctx := context.Background()
	fg := foregroundTicket(c, "kr")
	version, _ := c.backgroundListVersion(ctx, "kr")
	runs := []at.ScoringRunSummary{change.ScoringRunSummary}
	bg, accepted := c.recordBackgroundList(ctx, "kr", version, runs, nil)
	if !accepted {
		t.Fatal("background list was not accepted")
	}
	if !c.publish("kr", bg, runs, change) {
		t.Fatal("background head was refused")
	}
	c.verifyFailed("kr", fg, at.ScoringRunSummary{}, &at.CallError{Code: at.ErrorCodeTimeout})
	got := c.snapshot("kr")
	if got.lastErr != nil {
		t.Fatalf("late foreground failure was shown over a newer head: %v", got.lastErr)
	}
	if !got.verifyFailAt.IsZero() {
		t.Fatal("late foreground failure armed the cooldown after a newer head was committed")
	}
	if got.run.ID != changeRunID {
		t.Fatalf("shown run = %s, want %s", got.run.ID, changeRunID)
	}
}

func TestForegroundDetailFailureSupersededByNewerPayloadDoesNotArmCooldown(t *testing.T) {
	schedule, _ := dayRuns()
	c := newLatestRunCache(&fixture{})
	head := []at.ScoringRunSummary{schedule.ScoringRunSummary}
	fg := c.observed("kr", &schedule.ScoringRunSummary)
	newer := c.observed("kr", &schedule.ScoringRunSummary)
	if !c.publish("kr", newer, head, schedule) {
		t.Fatal("newer payload of the same run was refused")
	}
	c.verifyFailed("kr", fg, schedule.ScoringRunSummary, &at.CallError{Code: at.ErrorCodeTimeout})
	got := c.snapshot("kr")
	if got.lastErr != nil {
		t.Fatalf("detail failure refused by a newer payload was shown: %v", got.lastErr)
	}
	if !got.verifyFailAt.IsZero() {
		t.Fatal("detail failure refused by a newer payload armed the cooldown")
	}
}

func TestSameIDCheckDoesNotAdvanceTheDetailReceipt(t *testing.T) {
	schedule, _ := dayRuns()
	old := time.Now().Add(-10 * time.Minute)
	c := newLatestRunCache(ordered{fixture: &fixture{run: schedule, runs: []at.ScoringRunSummary{schedule.ScoringRunSummary}}, newest: schedule.ScoringRunSummary})
	c.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	c.market("kr").fetched = old
	// The detail refresh of A failed earlier.
	failed := c.observed("kr", &schedule.ScoringRunSummary)
	c.failed("kr", failed, schedule.ScoringRunSummary, &at.CallError{Code: at.ErrorCodeTimeout})
	c.verifyLatest(context.Background(), "kr")
	got := c.snapshot("kr")
	if !got.fetched.Equal(old) {
		t.Fatalf("a list check advanced the payload receipt to %v", got.fetched)
	}
	if got.lastErr == nil {
		t.Fatal("a list check hid the failed detail refresh")
	}
}

func TestConfirmedHeadRejectsAPreRollbackPublish(t *testing.T) {
	schedule, change := dayRuns()
	c := newLatestRunCache(&fixture{})
	c.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	// The background lookup lists B and is still reading its detail; B is
	// withdrawn; the foreground check lists A again and confirms it.
	background := c.observed("kr", &change.ScoringRunSummary)
	foreground := c.observed("kr", &schedule.ScoringRunSummary)
	c.confirm("kr", foreground)
	if c.publish("kr", background, []at.ScoringRunSummary{change.ScoringRunSummary, schedule.ScoringRunSummary}, change) {
		t.Fatal("a detail read before the rollback replaced the confirmed head")
	}
	if got := c.snapshot("kr"); got.run.ID != scheduleRunID {
		t.Fatalf("shown run = %s, want the confirmed head", got.run.ID)
	}
	// A same-run detail refresh from the older lookup is still accepted.
	if !c.publish("kr", background, []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule) {
		t.Fatal("a detail refresh of the confirmed head was refused")
	}
}

// rollbackSource answers AT's newest run as A (B was withdrawn) and fails to
// read A's detail.
type rollbackSource struct {
	*fixture
	a at.ScoringRun
}

func (s rollbackSource) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	return []at.ScoringRunSummary{s.a.ScoringRunSummary}, nil
}
func (s rollbackSource) Runs(ctx context.Context, m string) ([]at.ScoringRunSummary, error) {
	return s.LatestRun(ctx, m)
}
func (s rollbackSource) Run(context.Context, string, string) (at.ScoringRun, error) {
	return at.ScoringRun{}, &at.CallError{Code: at.ErrorCodeTimeout}
}

func TestFailureToLoadTheRolledBackHeadIsShown(t *testing.T) {
	schedule, change := dayRuns()
	h, err := New(rollbackSource{fixture: &fixture{}, a: schedule}, agedLatest(change, 5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	// The withdrawn run stays on screen, but not as current: the reason says so.
	requireText(t, body, `id="freshness-reason"`, "새 회차 조회 실패 · AT 응답 시간 초과", "회차 "+shortID(changeRunID))
	if status := request(t, h, "GET", "/latest-status?market=kr", false, 200); !strings.Contains(status, `"failed":true`) {
		t.Fatalf("status hides the failure: %s", status)
	}
}

func TestDelayedListAnswerCannotRollBackAFreshOpen(t *testing.T) {
	schedule, change := dayRuns()
	gate := make(chan struct{})
	src := &racingSource{fixture: &fixture{}, a: schedule, b: change, releaseA: make(chan struct{}), startedA: make(chan struct{}, 1), gateRuns: gate}
	close(src.releaseA)
	var cache *latestRunCache
	h, err := New(src, func(s *server) { cache = s.latest })
	if err != nil {
		t.Fatal(err)
	}
	// The background list (limit 100) read A before B was stored, and its
	// answer is still on the way when an open checks for the newest run.
	cache.refreshIfDue(context.Background(), "kr")
	var release sync.Once
	defer release.Do(func() { close(gate) })
	for deadline := time.Now().Add(time.Second); src.runsCall.Load() == 0; time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("background list did not start")
		}
	}
	done := make(chan string, 1)
	go func() { done <- request(t, h, "GET", "/?market=kr", false, 200) }()
	select {
	case body := <-done:
		requireText(t, body, "회차 "+shortID(changeRunID))
	case <-time.After(time.Second):
		t.Error("cold default open waited for the background list")
		release.Do(func() { close(gate) })
		<-done
	}
	release.Do(func() { close(gate) })
	waitRefreshDone(t, h)
	if got := cache.snapshot("kr"); got.run.ID != changeRunID {
		t.Fatalf("a delayed list answer rolled the cache back to %s", got.run.ID)
	}
}

func TestOverlappingBackgroundListRetainsAvailableRuns(t *testing.T) {
	history, newest := dayRuns()
	for _, failForeground := range []bool{true, false} {
		name, cached := "same foreground head", newest
		if failForeground {
			name, cached = "foreground timeout", history
		}
		t.Run(name, func(t *testing.T) {
			release := make(chan struct{})
			source := &blockingRunsSource{
				fixture: &fixture{
					run: newest, runs: []at.ScoringRunSummary{newest.ScoringRunSummary, history.ScoringRunSummary},
				},
				started: make(chan struct{}, 1), release: release,
			}
			var cache *latestRunCache
			overlap := &overlappingListSource{blockingRunsSource: source, failForeground: failForeground}
			h, err := New(overlap, agedLatest(cached, time.Second), func(s *server) { cache = s.latest })
			if err != nil {
				t.Fatal(err)
			}
			cache.refreshIfDue(context.Background(), "kr")
			var once sync.Once
			defer once.Do(func() { close(release) })
			select {
			case <-source.started:
			case <-time.After(time.Second):
				t.Fatal("background list did not start")
			}
			request(t, h, "GET", "/?market=kr", false, 200)
			once.Do(func() { close(release) })
			waitRefreshDone(t, h)
			got := cache.snapshot("kr")
			if !overlap.detailHadOwnBudget {
				t.Error("detail read reused the list and arbitration context")
			}
			if got.run.ID != newest.ID || len(got.runs) != 2 || got.runs[1].ID != history.ID || got.lastErr != nil {
				t.Fatalf("head = %s, picker entries = %d, stale error = %v", got.run.ID, len(got.runs), got.lastErr)
			}
		})
	}
}

type overlappingListSource struct {
	*blockingRunsSource
	failForeground     bool
	listCtx            context.Context
	detailHadOwnBudget bool
}

func (s *overlappingListSource) Runs(ctx context.Context, market string) ([]at.ScoringRunSummary, error) {
	s.listCtx = ctx
	return s.blockingRunsSource.Runs(ctx, market)
}

func (s *overlappingListSource) Run(ctx context.Context, market, id string) (at.ScoringRun, error) {
	deadline, bounded := ctx.Deadline()
	s.detailHadOwnBudget = s.listCtx.Err() == context.Canceled && ctx.Err() == nil &&
		bounded && time.Until(deadline) <= backgroundDetailBudget
	return s.fixture.Run(ctx, market, id)
}

func (s *overlappingListSource) LatestRun(ctx context.Context, market string) ([]at.ScoringRunSummary, error) {
	if s.failForeground {
		return nil, &at.CallError{Code: at.ErrorCodeTimeout}
	}
	return s.fixture.LatestRun(ctx, market)
}

func TestSupersededDefaultReadReportsThePendingHead(t *testing.T) {
	cached, newest := dayRuns()
	middle := newest
	middle.ID = "12340000-0000-4000-8000-000000000003"
	middle.CutoffAt = newest.CutoffAt.Add(-time.Minute)
	src := &racingSource{
		fixture: &fixture{}, a: newest, b: middle,
		startedA: make(chan struct{}, 1), releaseA: make(chan struct{}),
		startedB: make(chan struct{}), releaseB: make(chan struct{}),
	}
	var releaseA, releaseB sync.Once
	defer releaseA.Do(func() { close(src.releaseA) })
	defer releaseB.Do(func() { close(src.releaseB) })
	var cache *latestRunCache
	h, err := New(src, agedLatest(cached, time.Second), func(s *server) { cache = s.latest })
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		cache.verifyLatest(context.Background(), "kr")
	}()
	select {
	case <-src.startedB:
	case <-time.After(time.Second):
		t.Fatal("foreground detail did not start")
	}
	cache.refreshIfDue(context.Background(), "kr")
	select {
	case <-src.startedA:
	case <-time.After(time.Second):
		t.Fatal("background detail did not start")
	}
	releaseB.Do(func() { close(src.releaseB) })
	status := request(t, h, "GET", "/latest-status?market=kr", false, 200)
	requireText(t, status, `"run_id":"`+scheduleRunID+`"`, "최신 회차 확인 중")
	releaseA.Do(func() { close(src.releaseA) })
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("foreground verification did not finish")
	}
	waitRefreshDone(t, h)
	status = request(t, h, "GET", "/latest-status?market=kr", false, 200)
	requireText(t, status, `"run_id":"`+changeRunID+`"`, `"stale_reason":""`)
}

func TestStatusRevisionAdvancesOnlyWhenTheRunChanges(t *testing.T) {
	schedule, change := dayRuns()
	c := newLatestRunCache(&fixture{})
	c.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	c.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule) // same-run refresh
	if got := c.snapshot("kr").rev; got != 1 {
		t.Fatalf("rev after a same-run refresh = %d, want 1", got)
	}
	c.store("kr", []at.ScoringRunSummary{change.ScoringRunSummary}, change)
	if got := c.snapshot("kr").rev; got != 2 {
		t.Fatalf("rev after another run = %d, want 2", got)
	}
}
