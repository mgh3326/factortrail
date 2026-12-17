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
// child operation of a request or background trace: an auth check, one read of
// a data source, or the template render.
const (
	StageAuth          = "auth"
	StageScoringRuns   = "scoring.runs"
	StageScoringRun    = "scoring.run"
	StageScoringSymbol = "scoring.symbol"
	StageChartBars     = "chart.bars"
	StageChartPivots   = "chart.pivots"
	// The waits of one chart read beside and behind its bars (hk 9184).
	StageChartFillwire     = "chart.fillwire"
	StageChartStored       = "chart.stored"
	StageChartPredictions  = "chart.predictions"
	StageChartLines        = "chart.lines"
	StageChartPositions    = "chart.positions"
	StageChartCompute      = "chart.compute"
	StageChartPlans        = "chart.plans"
	StageRender            = "render"
	StageDBQuery           = "db.query"
	StageRedisRead         = "redis.read"
	BackgroundBoardRefresh = "board latest refresh"
)

var stageNames = map[string]bool{
	StageAuth: true, StageScoringRuns: true, StageScoringRun: true, StageScoringSymbol: true,
	StageChartBars: true, StageChartPivots: true, StageChartFillwire: true, StageChartStored: true,
	StageChartPredictions: true, StageChartLines: true, StageChartCompute: true, StageChartPositions: true, StageChartPlans: true,
	StageRender: true, StageDBQuery: true, StageRedisRead: true,
}

type traceKey struct{}
type stageKey struct{}

// requestTrace records one request or detached background operation: its id,
// metrics sink, Sentry transaction when tracing is on, and ended stages.
type requestTrace struct {
	id      string
	metrics *Metrics
	tx      *sentry.Span

	mu                      sync.Mutex
	done                    []stageRecord
	waiting                 int
	waitSince, cacheFetched time.Time
	waitTime                time.Duration
}

type stageRecord struct {
	name string
	dur  time.Duration
}

// Stage times one child operation of a request or background trace. A nil
// *Stage is valid and does nothing when the context has no trace.
type Stage struct {
	name    string
	start   time.Time
	span    *sentry.Span
	trace   *requestTrace
	queries int
	rows    int
	once    sync.Once
}

// Start opens a stage of the trace carried by ctx. The returned context
// carries the stage for StageFrom. With no trace in ctx it returns ctx and a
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

// StartBackground opens a detached trace for bounded work that continues
// after an HTTP response, such as the board's latest-run refresh. Its stages
// still feed stage-duration metrics and its Sentry spans belong to a separate
// transaction rather than a completed request transaction.
func StartBackground(ctx context.Context, metrics *Metrics, errs *Errors, name string) (context.Context, func()) {
	id, _ := ctx.Value(detachedIDKey{}).(string)
	tr := &requestTrace{metrics: metrics, id: requestID(id)}
	ctx = withATTrace(ctx, tr)
	if errs.tracing() {
		hub := sentry.NewHub(errs.client, sentry.NewScope())
		ctx = sentry.SetHubOnContext(ctx, hub)
		tr.tx = sentry.StartTransaction(ctx, name,
			sentry.WithOpName("task"),
			sentry.WithTransactionSource(sentry.SourceCustom),
		)
		ctx = tr.tx.Context()
	}
	ctx = context.WithValue(ctx, traceKey{}, tr)
	return ctx, func() {
		if tr.tx != nil {
			tr.tx.Finish()
		}
	}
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
