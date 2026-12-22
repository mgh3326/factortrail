package board

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestBudgetedReadReturnsFreshAnswer(t *testing.T) {
	read := budgetedRead(context.Background(), newATMemo(), "fresh", func(context.Context) (int, error) { return 7, nil })
	if !read.Usable() || read.Stale || read.Delayed || read.Value != 7 {
		t.Fatalf("read = %+v, want fresh 7", read)
	}
}

func TestBudgetedReadRendersLastGoodAnswerPastBudget(t *testing.T) {
	memo := newATMemo()
	if read := budgetedRead(context.Background(), memo, "run", func(context.Context) (int, error) { return 1, nil }); read.Value != 1 {
		t.Fatalf("seed read = %+v", read)
	}
	release := make(chan struct{})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	read := budgetedRead(ctx, memo, "run", func(context.Context) (int, error) {
		<-release
		return 2, nil
	})
	if !read.Usable() || !read.Stale || !read.Delayed || read.Value != 1 {
		t.Fatalf("past-budget read = %+v, want stale 1 marked delayed", read)
	}
	close(release)
	// The slow read still finishes and replaces the memo for the next open.
	deadline := time.Now().Add(2 * time.Second)
	for {
		if got, _ := memo.recall("run").(int); got == 2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("background read never replaced the last good answer")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestBudgetedReadWithoutAnswerReportsDelay(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	read := budgetedRead(ctx, newATMemo(), "cold", func(context.Context) (int, error) {
		<-release
		return 0, nil
	})
	if read.Usable() || !read.Delayed || !errors.Is(read.Err, context.DeadlineExceeded) {
		t.Fatalf("cold past-budget read = %+v, want unusable and delayed", read)
	}
}

func TestBudgetedReadFailureFallsBackToLastGoodAnswer(t *testing.T) {
	memo := newATMemo()
	budgetedRead(context.Background(), memo, "list", func(context.Context) ([]string, error) { return []string{"a"}, nil })
	boom := errors.New("upstream")
	read := budgetedRead(context.Background(), memo, "list", func(context.Context) ([]string, error) { return nil, boom })
	if !read.Usable() || !read.Stale || read.Delayed || read.Value[0] != "a" || !errors.Is(read.Err, boom) {
		t.Fatalf("failed read = %+v, want stale [a] with the error", read)
	}
	var notice string
	value, err := krRead(context.Background(), memo, &notice, "list", func(context.Context) ([]string, error) { return nil, boom })
	if err != nil || len(value) != 1 || notice == "" {
		t.Fatalf("krRead = %v, %v, notice %q; want stale value, no error, a notice", value, err, notice)
	}
}

func TestBudgetedReadSharesOneRunPerKey(t *testing.T) {
	memo := newATMemo()
	var calls atomic.Int32
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	fetch := func(context.Context) (int, error) {
		calls.Add(1)
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		return 1, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	budgetedRead(ctx, memo, "shared", fetch)
	memo.mu.Lock()
	flight := memo.flights["shared"]
	memo.mu.Unlock()
	if flight == nil {
		t.Fatal("read never started")
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("fetch never started")
	}
	for range 2 {
		budgetedRead(ctx, memo, "shared", fetch)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("fetch ran %d times while one read was pending, want 1", got)
	}
	memo.mu.Lock()
	currentFlight := memo.flights["shared"]
	memo.mu.Unlock()
	if currentFlight != flight {
		t.Fatal("same-key read started a new flight while the first read was pending")
	}
	close(release)
	select {
	case <-flight.done:
	case <-time.After(2 * time.Second):
		t.Fatal("pending read never finished")
	}
}

type krSessionCalendarStub struct {
	session bool
	err     error
	checked []string
}

func (c *krSessionCalendarStub) IsKRXSession(_ context.Context, date string) (bool, error) {
	c.checked = append(c.checked, date)
	return c.session, c.err
}

func TestLatestKRSessionAsksAATOnceAndKeepsTheAnswer(t *testing.T) {
	calendar := &krSessionCalendarStub{session: true}
	s := server{krSessionCalendar: calendar, atReads: newATMemo()}
	// 2026-12-15 is a Tuesday: the candidate is Monday 2026-12-14.
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, kst)
	for range 2 {
		day, note, err := s.latestKRSession(context.Background(), now)
		if err != nil || day != "2026-12-14" || note != "" {
			t.Fatalf("latestKRSession = %q, %q, %v; want 2026-12-14 with no note", day, note, err)
		}
	}
	if len(calendar.checked) != 1 {
		t.Fatalf("AT checked %v, want one call for the candidate day", calendar.checked)
	}
}

func TestLatestKRSessionFallsBackToLastGoodSession(t *testing.T) {
	s := server{krSessionCalendar: &krSessionCalendarStub{err: errors.New("timeout")}, atReads: newATMemo()}
	s.atReads.remember(krSessionLastKey, "2026-12-11")
	day, note, err := s.latestKRSession(context.Background(), time.Date(2026, 12, 15, 10, 0, 0, 0, kst))
	if err != nil || day != "2026-12-11" || note == "" {
		t.Fatalf("latestKRSession = %q, %q, %v; want the last good session with a note", day, note, err)
	}
}

func TestLatestKRSessionEstimatesWhenNothingIsKnown(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, kst)

	s := server{krSessionCalendar: &krSessionCalendarStub{err: errors.New("timeout")}, atReads: newATMemo()}
	day, note, err := s.latestKRSession(context.Background(), now)
	if err != nil || day != "2026-12-14" || note == "" {
		t.Fatalf("unverified estimate = %q, %q, %v; want 2026-12-14 with a note", day, note, err)
	}

	holiday := server{krSessionCalendar: &krSessionCalendarStub{session: false}, atReads: newATMemo()}
	day, note, err = holiday.latestKRSession(context.Background(), now)
	if err != nil || day != "2026-12-11" || note == "" {
		t.Fatalf("holiday estimate = %q, %q, %v; want the weekday before the holiday", day, note, err)
	}
}

func TestKRAnalysisPageRendersWhenSessionCalendarFails(t *testing.T) {
	h, err := New(&fixture{}, WithKRResearch(&krResearchFixture{}), WithKRSessionCalendar(&krSessionCalendarStub{err: errors.New("timeout")}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis", false, http.StatusOK)
	requireText(t, body, "kr-session-note", "추정")
}

// blockingLatestRunFixture answers the newest-run check only when released.
type blockingLatestRunFixture struct {
	fixture
	release chan struct{}
}

func (f *blockingLatestRunFixture) LatestRun(ctx context.Context, market string) ([]at.ScoringRunSummary, error) {
	select {
	case <-f.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	return f.fixture.LatestRun(ctx, market)
}

func TestBoardPageRendersWithinBudgetWhenNewestRunCheckHangs(t *testing.T) {
	src := &blockingLatestRunFixture{release: make(chan struct{})}
	defer close(src.release)
	h, err := New(src)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	request(t, h, http.MethodGet, "/", false, http.StatusOK)
	if took := time.Since(start); took > atPageBudget+2*time.Second {
		t.Fatalf("board page took %s with a hung AT check, want about the %s budget", took, atPageBudget)
	}
}

func TestBudgetedReadWithoutMemoReportsFailureAsUnusable(t *testing.T) {
	boom := errors.New("upstream")
	read := budgetedRead(context.Background(), nil, "none", func(context.Context) (int, error) { return 0, boom })
	if read.Usable() || !errors.Is(read.Err, boom) {
		t.Fatalf("read = %+v, want a failure with no answer", read)
	}
}

func TestBudgetedReadTurnsAPanicIntoAFailure(t *testing.T) {
	memo := newATMemo()
	read := budgetedRead(context.Background(), memo, "panics", func(context.Context) (int, error) { panic("provider parser") })
	if read.Usable() || read.Err == nil {
		t.Fatalf("read = %+v, want a failure with no answer", read)
	}
	// The flight is released, so the next read for the key runs again.
	next := budgetedRead(context.Background(), memo, "panics", func(context.Context) (int, error) { return 4, nil })
	if !next.Usable() || next.Value != 4 {
		t.Fatalf("next read = %+v, want the key to recover", next)
	}
}
