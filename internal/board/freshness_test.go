package board

import (
	"context"
	"strings"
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
	h, err := New(source, agedLatest(schedule, time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/?market=kr", false, 200)
	requireText(t, body, `id="freshness-reason"`, "오래된 값일 수 있음", "마지막 정상 수신 후 60분", "AT 응답 시간 초과",
		"회차 생성 <span data-generated>2026-12-08 19:55 KST")
}

func TestRefreshFailureStaysVisibleWhileARetryRuns(t *testing.T) {
	schedule, _ := dayRuns()
	c := newLatestRunCache(&fixture{err: &at.CallError{Code: at.ErrorCodeTimeout}})
	c.store("kr", []at.ScoringRunSummary{schedule.ScoringRunSummary}, schedule)
	c.market("kr").lastErr, c.market("kr").errAt = &at.CallError{Code: at.ErrorCodeTimeout}, time.Now()
	c.refreshIfDue("kr") // starts a retry; the failure must still be reported
	if c.snapshot("kr").lastErr == nil {
		t.Fatal("starting a retry cleared the failure the page must show")
	}
}

func moverFreshnessAt(readAgo, receivedAgo time.Duration, stale map[string]time.Time, gaps map[string]string) freshnessView {
	now := kstAt(14, 22, 0)
	bar := MoverBar{At: kstAt(13, 40, 0), ReceivedAt: now.Add(-receivedAgo)}
	d := MoverData{Bars: map[string][]MoverBar{"267260": {bar}}, ReadAt: now.Add(-readAgo), Stale: stale, Gaps: gaps}
	return buildMovers(d, now).Freshness
}

func TestMoverThreeTimesAndStaleReason(t *testing.T) {
	// Current read of old stored minutes: AT's collector is behind.
	v := moverFreshnessAt(5*time.Second, 40*time.Minute, nil, nil)
	if v.Generated != "2026-12-03 14:21 KST" || v.Basis != "저장 분봉 2026-12-03 13:40 KST" || v.Receipt != "2026-12-03 13:42 KST" {
		t.Fatalf("three times = %+v", v)
	}
	if !strings.Contains(v.Reason, "수집 지연") || !strings.Contains(v.Reason, "읽기는 정상") {
		t.Fatalf("collection delay reason = %q", v.Reason)
	}
	// Current minutes read long ago: the board did not renew its read.
	if v := moverFreshnessAt(10*time.Minute, time.Minute, nil, nil); !strings.Contains(v.Reason, "읽기 지연") || !strings.Contains(v.Reason, "10분") {
		t.Fatalf("stale read reason = %q", v.Reason)
	}
	// A failed bar read keeps the older values and names when they were read.
	kept := kstAt(13, 41, 0)
	v = moverFreshnessAt(5*time.Second, time.Minute, map[string]time.Time{"분봉": kept}, map[string]string{"분봉": "읽을 수 없음"})
	if !strings.Contains(v.Reason, "분봉 읽기 실패") || !strings.Contains(v.Reason, "2026-12-03 13:41 KST") {
		t.Fatalf("failed read reason = %q", v.Reason)
	}
	// Fresh read, fresh receipt: no reason.
	if v := moverFreshnessAt(5*time.Second, time.Minute, nil, nil); v.Reason != "" {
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
