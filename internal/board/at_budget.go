package board

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
)

// atPageBudget bounds how long one board page waits on AT in total (hk 9126).
// A read still running at the deadline finishes in the background and fills
// the memo for the next open; the page renders without waiting for it.
const atPageBudget = 3 * time.Second

// atReadLimit bounds a background read after its page has gone. The AT client
// has its own per-call timeout; this caps a read that makes several calls.
const atReadLimit = 15 * time.Second

// atMemoLimit caps the number of keys whose last good answer is kept.
const atMemoLimit = 256

// withATBudget gives a page its AT budget. Every budgeted read on the page
// shares the one deadline, so the page's AT waits end together.
func withATBudget(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, atPageBudget)
}

// atMemo keeps the last good answer of each budgeted AT read and runs at most
// one read per key at a time, so a slow AT does not pile up requests.
type atMemo struct {
	mu      sync.Mutex
	answers map[string]atAnswer
	flights map[string]*atFlight
}

type atAnswer struct {
	value any
	at    time.Time
}

type atFlight struct {
	done  chan struct{}
	value any
	err   error
	at    time.Time
}

func newATMemo() *atMemo {
	return &atMemo{answers: make(map[string]atAnswer), flights: make(map[string]*atFlight)}
}

// atRead is what a page gets from one budgeted read.
type atRead[T any] struct {
	// Value is this read's answer, or the last good answer when Stale.
	Value T
	// At is when Value was read from AT; zero when there is no Value.
	At time.Time
	// Stale is true when Value is an older answer for this key: this read
	// failed or ran past the page's budget.
	Stale bool
	// Delayed is true when the read was still running at the budget deadline.
	Delayed bool
	// Err is the read's error when it failed and there is no Value to show.
	Err error
}

// Usable reports whether the page has an answer to show, fresh or stale.
func (r atRead[T]) Usable() bool { return !r.At.IsZero() }

// budgetedRead returns fetch's answer for key if it arrives before ctx ends
// (the page's budget). Otherwise it returns the last good answer for key,
// marked stale and, when the deadline cut it short, delayed. The read itself
// is not cancelled by ctx: its answer, when it comes, replaces the memo.
func budgetedRead[T any](ctx context.Context, memo *atMemo, key string, fetch func(context.Context) (T, error)) atRead[T] {
	if memo == nil {
		value, err := fetch(ctx)
		read := atRead[T]{Value: value, Err: err}
		if err == nil {
			read.At = time.Now()
		}
		return read
	}
	flight := memo.start(ctx, key, func(c context.Context) (any, error) {
		value, err := fetch(c)
		return value, err
	})
	defer observe.ATWait(ctx)()
	select {
	case <-flight.done:
		if flight.err == nil {
			value, _ := flight.value.(T)
			return atRead[T]{Value: value, At: flight.at}
		}
		return atFallback[T](memo, key, flight.err, false)
	case <-ctx.Done():
		return atFallback[T](memo, key, ctx.Err(), true)
	}
}

// start returns the running read for key, or starts one. The read gets ctx's
// values (the request trace) without its cancellation.
func (m *atMemo) start(ctx context.Context, key string, fetch func(context.Context) (any, error)) *atFlight {
	m.mu.Lock()
	defer m.mu.Unlock()
	if flight := m.flights[key]; flight != nil {
		return flight
	}
	flight := &atFlight{done: make(chan struct{})}
	m.flights[key] = flight
	go func() {
		fctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), atReadLimit)
		defer cancel()
		value, err := runRecovered(fctx, fetch)
		m.mu.Lock()
		defer m.mu.Unlock()
		flight.value, flight.err, flight.at = value, err, time.Now()
		if err == nil {
			if len(m.answers) >= atMemoLimit {
				m.answers = make(map[string]atAnswer)
			}
			m.answers[key] = atAnswer{value: value, at: flight.at}
		}
		delete(m.flights, key)
		close(flight.done)
	}()
	return flight
}

// runRecovered runs fetch in a background goroutine. A panic there is not
// caught by the HTTP recovery of the request that started it, so it becomes
// the read's error instead of ending the process (hk 9126 review).
func runRecovered(ctx context.Context, fetch func(context.Context) (any, error)) (value any, err error) {
	defer func() {
		if r := recover(); r != nil {
			value, err = nil, fmt.Errorf("AT read panicked: %T", r)
		}
	}()
	return fetch(ctx)
}

// atFallback returns the last good answer for key, stale, or nothing usable.
func atFallback[T any](m *atMemo, key string, err error, delayed bool) atRead[T] {
	m.mu.Lock()
	answer, ok := m.answers[key]
	m.mu.Unlock()
	if !ok {
		return atRead[T]{Delayed: delayed, Err: err}
	}
	value, _ := answer.value.(T)
	return atRead[T]{Value: value, At: answer.at, Stale: true, Delayed: delayed, Err: err}
}

// krRead is budgetedRead for a page section that reports an error when it has
// no answer. A stored answer is returned without error and sets notice (the
// page's AT note) to its age.
func krRead[T any](ctx context.Context, memo *atMemo, notice *string, key string, fetch func(context.Context) (T, error)) (T, error) {
	read := budgetedRead(ctx, memo, key, fetch)
	if read.Stale && notice != nil && *notice == "" {
		*notice = atDelayReason(read.At)
	}
	if read.Usable() {
		return read.Value, nil
	}
	var zero T
	return zero, read.Err
}

// remember keeps value under key without a read. recall returns it, or nil.
func (m *atMemo) remember(key string, value any) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.answers) >= atMemoLimit {
		m.answers = make(map[string]atAnswer)
	}
	m.answers[key] = atAnswer{value: value, at: time.Now()}
}

func (m *atMemo) recall(key string) any {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.answers[key].value
}
