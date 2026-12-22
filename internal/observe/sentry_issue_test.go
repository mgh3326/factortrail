package observe

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

// Synthetic DSN for the fake transport. Nothing is sent over the network.
const issueTestDSN = "https://synthetic-public-key@sentry.example.invalid/1234"

// sink is a Sentry transport that keeps the events it is given.
type sink struct {
	mu     sync.Mutex
	events []*sentry.Event
}

func (s *sink) Flush(time.Duration) bool       { return true }
func (s *sink) Configure(sentry.ClientOptions) {}
func (s *sink) Close()                         {}

func (s *sink) SendEvent(ev *sentry.Event) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, ev)
}

func (s *sink) sent() []*sentry.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*sentry.Event(nil), s.events...)
}

// fakeClock is the reporter's clock. Tests move it by hand.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time { return c.t }

func newIssueTestReporter(t *testing.T) (*Errors, *sink, *fakeClock) {
	t.Helper()
	s := &sink{}
	clk := &fakeClock{t: time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)}
	e, err := newErrors(SentryOptions{DSN: issueTestDSN, Transport: s}, clk.now)
	if err != nil || e == nil {
		t.Fatalf("newErrors = %v, %v; want a reporter", e, err)
	}
	return e, s, clk
}

var (
	healthzFailure = fmt.Errorf("HTTP 503 serving /healthz")
	healthzTags    = map[string]string{"route": "healthz", "class": "5xx"}
)

func TestRepeatedFailureSendsOnlyTheBoundAndTheFirstIsSent(t *testing.T) {
	e, s, _ := newIssueTestReporter(t)
	for range 100 {
		e.CaptureError(nil, healthzFailure, healthzTags)
	}
	e.Flush(time.Second)
	events := s.sent()
	if len(events) != issueBound {
		t.Fatalf("sent %d events for 100 identical failures, want the bound %d", len(events), issueBound)
	}
	if got := events[0].Exception[0].Value; got != healthzFailure.Error() {
		t.Fatalf("first event exception = %q, want the first failure %q", got, healthzFailure.Error())
	}
	if _, ok := events[0].Tags["suppressed_since_last"]; ok {
		t.Fatalf("first event carries a suppressed count, want none")
	}
}

func TestHeldBackCountIsReportedOnTheNextSentEvent(t *testing.T) {
	e, s, clk := newIssueTestReporter(t)
	for range issueBound + 3 {
		e.CaptureError(nil, healthzFailure, healthzTags)
	}
	clk.t = clk.t.Add(issueWindow)
	e.CaptureError(nil, healthzFailure, healthzTags)
	e.Flush(time.Second)
	events := s.sent()
	if len(events) != issueBound+1 {
		t.Fatalf("sent %d events, want %d", len(events), issueBound+1)
	}
	for i, ev := range events[:issueBound] {
		if _, ok := ev.Tags["suppressed_since_last"]; ok {
			t.Fatalf("event %d carries a suppressed count before the window rolled over", i)
		}
	}
	if got := events[issueBound].Tags["suppressed_since_last"]; got != "3" {
		t.Fatalf("suppressed_since_last on the next sent event = %q, want %q", got, "3")
	}
}

func TestWindowRolloverAllowsSendingAgainExactlyAtTheWindowEnd(t *testing.T) {
	e, s, clk := newIssueTestReporter(t)
	for range issueBound {
		e.CaptureError(nil, healthzFailure, healthzTags)
	}
	e.CaptureError(nil, healthzFailure, healthzTags)
	clk.t = clk.t.Add(issueWindow - time.Nanosecond)
	e.CaptureError(nil, healthzFailure, healthzTags)
	e.Flush(time.Second)
	if got := len(s.sent()); got != issueBound {
		t.Fatalf("sent %d events one nanosecond before the window ends, want %d", got, issueBound)
	}
	clk.t = clk.t.Add(time.Nanosecond)
	e.CaptureError(nil, healthzFailure, healthzTags)
	e.Flush(time.Second)
	if got := len(s.sent()); got != issueBound+1 {
		t.Fatalf("sent %d events at the window end, want %d", got, issueBound+1)
	}
}

func TestDifferentKeysAreIndependent(t *testing.T) {
	e, s, _ := newIssueTestReporter(t)
	for range 20 {
		e.CaptureError(nil, healthzFailure, healthzTags)
	}
	// Same text, different class: a different key, sent in full.
	e.CaptureError(nil, healthzFailure, map[string]string{"route": "healthz", "class": "other"})
	// Same tags, different text: a different key.
	e.CaptureError(nil, fmt.Errorf("HTTP 500 serving /healthz"), healthzTags)
	e.Flush(time.Second)
	events := s.sent()
	if len(events) != issueBound+2 {
		t.Fatalf("sent %d events, want %d (the bound for one key, then one for each other key)", len(events), issueBound+2)
	}
	for _, ev := range events[issueBound:] {
		if _, ok := ev.Tags["suppressed_since_last"]; ok {
			t.Fatalf("a first failure of a new key carries a suppressed count")
		}
	}
}

func TestConcurrentFailuresStillMeetTheBound(t *testing.T) {
	e, s, _ := newIssueTestReporter(t)
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				e.CaptureError(nil, healthzFailure, healthzTags)
			}
		}()
	}
	wg.Wait()
	e.Flush(time.Second)
	if got := len(s.sent()); got != issueBound {
		t.Fatalf("sent %d events for 400 concurrent identical failures, want %d", got, issueBound)
	}
}

func TestTrackedKeysAreBoundedAndTheLeastRecentlySeenIsEvicted(t *testing.T) {
	e, s, _ := newIssueTestReporter(t)
	for i := range maxIssues + 50 {
		e.CaptureError(nil, fmt.Errorf("distinct failure %d", i), nil)
	}
	if got := e.issues.order.Len(); got != maxIssues {
		t.Fatalf("tracked keys = %d, want the cap %d", got, maxIssues)
	}
	if got := len(e.issues.byKey); got != maxIssues {
		t.Fatalf("key index size = %d, want the cap %d", got, maxIssues)
	}
	before := len(s.sent())
	// Key 0 was evicted, so its next failure is treated as a first failure.
	e.CaptureError(nil, fmt.Errorf("distinct failure 0"), nil)
	e.Flush(time.Second)
	if got := len(s.sent()); got != before+1 {
		t.Fatalf("evicted key sent %d new events, want 1", got-before)
	}
}

func TestTrackedKeysEvictByLastUseNotAge(t *testing.T) {
	e, s, _ := newIssueTestReporter(t)
	first := fmt.Errorf("first failure")
	other := func(i int) error { return fmt.Errorf("distinct failure %d", i) }
	for range issueBound {
		e.CaptureError(nil, first, nil)
	}
	for range issueBound {
		e.CaptureError(nil, other(1), nil)
	}
	for i := 2; i < maxIssues; i++ {
		e.CaptureError(nil, other(i), nil)
	}
	e.Flush(time.Second)
	before := len(s.sent())

	// Touching the first key keeps it; the new key evicts the second one.
	e.CaptureError(nil, first, nil)
	e.CaptureError(nil, other(maxIssues), nil)
	// The first key is still tracked and its bound still holds.
	e.CaptureError(nil, first, nil)
	e.Flush(time.Second)
	if got := len(s.sent()); got != before+1 {
		t.Fatalf("sent %d events after touching the first key, want %d", got, before+1)
	}
	// The second key was evicted, so its next failure is a first one. Its
	// bound was full before the eviction, so a tracked key would suppress it.
	e.CaptureError(nil, other(1), nil)
	e.Flush(time.Second)
	if got := len(s.sent()); got != before+2 {
		t.Fatalf("sent %d events after the second key's failure, want %d (it was evicted)", got, before+2)
	}
}

func TestWindowIsARollingHour(t *testing.T) {
	e, s, clk := newIssueTestReporter(t)
	e.CaptureError(nil, healthzFailure, healthzTags)
	clk.t = clk.t.Add(59 * time.Minute)
	for range issueBound - 1 {
		e.CaptureError(nil, healthzFailure, healthzTags)
	}
	clk.t = clk.t.Add(time.Minute)
	for range issueBound + 3 {
		e.CaptureError(nil, healthzFailure, healthzTags)
	}
	e.Flush(time.Second)
	if got := len(s.sent()); got != issueBound+1 {
		t.Fatalf("sent %d events, want %d (one more once the oldest leaves the hour)", got, issueBound+1)
	}
}
