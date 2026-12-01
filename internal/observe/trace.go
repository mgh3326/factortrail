package observe

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
)

// Stage names. A name outside this set is recorded as "other". A stage is one
// child operation of a request: an auth check, one read of a data source, or
// the template render.
const (
	StageAuth          = "auth"
	StageScoringRuns   = "scoring.runs"
	StageScoringRun    = "scoring.run"
	StageScoringSymbol = "scoring.symbol"
	StageRender        = "render"
	StageDBQuery       = "db.query"
	StageRedisRead     = "redis.read"
)

var stageNames = map[string]bool{
	StageAuth: true, StageScoringRuns: true, StageScoringRun: true, StageScoringSymbol: true,
	StageRender: true, StageDBQuery: true, StageRedisRead: true,
}

type traceKey struct{}
type stageKey struct{}

// requestTrace is the record of one request: its id, its metrics sink, the
// Sentry transaction when tracing is on, and every stage that has ended.
type requestTrace struct {
	id      string
	metrics *Metrics
	tx      *sentry.Span

	mu   sync.Mutex
	done []stageRecord
}

type stageRecord struct {
	name string
	dur  time.Duration
}

// Stage times one child operation of a request. A nil *Stage is valid and does
// nothing: that is the state outside a request, such as the shared event
// poller.
type Stage struct {
	name    string
	start   time.Time
	span    *sentry.Span
	trace   *requestTrace
	queries int
	rows    int
	once    sync.Once
}

// Start opens a stage of the request carried by ctx. The returned context
// carries the stage for StageFrom. With no request in ctx it returns ctx and a
// nil stage.
func Start(ctx context.Context, name string) (context.Context, *Stage) {
	tr, _ := ctx.Value(traceKey{}).(*requestTrace)
	if tr == nil {
		return ctx, nil
	}
	st := &Stage{name: fixedOr(name, stageNames), start: time.Now(), trace: tr}
	if tr.tx != nil {
		// The parent is the request's transaction, so this is never a root.
		st.span = sentry.StartSpan(tr.tx.Context(), st.name, sentry.WithDescription(st.name))
	}
	return context.WithValue(ctx, stageKey{}, st), st
}

// StageFrom returns the stage most recently opened on ctx, or nil.
func StageFrom(ctx context.Context) *Stage {
	st, _ := ctx.Value(stageKey{}).(*Stage)
	return st
}

// Query counts one read made during the stage and the rows it returned. Call
// it once per read, with 0 rows when the read failed.
func (s *Stage) Query(rows int) {
	if s == nil {
		return
	}
	s.queries++
	s.rows += rows
}

// End closes the stage. It is idempotent, so a stage may be ended both where
// its work finishes and by a deferred call on an early return.
func (s *Stage) End() {
	if s == nil {
		return
	}
	s.once.Do(func() {
		dur := time.Since(s.start)
		if s.span != nil {
			s.span.SetData("queries", s.queries)
			s.span.SetData("rows", s.rows)
			s.span.Finish()
		}
		s.trace.record(s.name, dur)
		s.trace.metrics.observeStage(s.name, dur)
	})
}

func (t *requestTrace) record(name string, dur time.Duration) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.done = append(t.done, stageRecord{name: name, dur: dur})
}

// serverTiming renders the ended stages as a Server-Timing value, in the order
// they ended. It is empty when no stage has ended.
func (t *requestTrace) serverTiming() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	parts := make([]string, 0, len(t.done))
	for _, s := range t.done {
		parts = append(parts, fmt.Sprintf("%s;dur=%.3f", s.name, float64(s.dur)/float64(time.Millisecond)))
	}
	return strings.Join(parts, ", ")
}
