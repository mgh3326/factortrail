package observe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type firstEventKey struct{}
type detachedIDKey struct{}

// FirstEvent records the first successfully flushed application event.
func FirstEvent(ctx context.Context) {
	if sample, ok := ctx.Value(firstEventKey{}).(func()); ok {
		sample()
	}
}

// ATWait measures time blocked on AT, including a shared AT read.
func ATWait(ctx context.Context) func() {
	if tr, _ := ctx.Value(traceKey{}).(*requestTrace); tr != nil {
		return tr.startWait()
	}
	return func() {}
}

func (t *requestTrace) startWait() func() {
	t.mu.Lock()
	if t.waiting == 0 {
		t.waitSince = time.Now()
	}
	t.waiting++
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		t.waiting--
		if t.waiting == 0 {
			t.waitTime += time.Since(t.waitSince)
		}
		t.mu.Unlock()
	}
}

// CacheUsed records the oldest timestamp of any cache snapshot used.
func CacheUsed(ctx context.Context, fetched time.Time) {
	if tr, _ := ctx.Value(traceKey{}).(*requestTrace); tr != nil && !fetched.IsZero() {
		tr.mu.Lock()
		defer tr.mu.Unlock()
		if tr.cacheFetched.IsZero() || fetched.Before(tr.cacheFetched) {
			tr.cacheFetched = fetched
		}
	}
}

func (h *instrumented) boardSample(route string, sw *statusWriter, tr *requestTrace, start time.Time) {
	end := time.Now()
	total := end.Sub(start)
	tr.mu.Lock()
	wait := tr.waitTime
	if tr.waiting > 0 {
		wait += end.Sub(tr.waitSince)
	}
	fetched := tr.cacheFetched
	tr.mu.Unlock()
	wait = min(wait, total)
	local := total - wait
	h.metrics.boardLatency.WithLabelValues(route, "total").Observe(total.Seconds())
	h.metrics.boardLatency.WithLabelValues(route, "at_wait").Observe(wait.Seconds())
	h.metrics.boardLatency.WithLabelValues(route, "local").Observe(local.Seconds())
	tag := sha256.Sum256([]byte(tr.id))
	fields := []any{"request_id", tr.id, "db_tag", "at-" + hex.EncodeToString(tag[:16]), "route", route, "status", sw.status,
		"total_ms", millis(total), "at_wait_ms", millis(wait), "local_ms", millis(local)}
	if !fetched.IsZero() {
		age := max(end.Sub(fetched), 0)
		h.metrics.boardLatency.WithLabelValues(route, "cache_age").Observe(age.Seconds())
		fields = append(fields, "cache_age_ms", millis(age))
	}
	h.log.Info("board request", fields...)
}

func millis(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }

func withATTrace(ctx context.Context, tr *requestTrace) context.Context {
	return autotrader.WithRequestTrace(ctx, tr.id, tr.startWait)
}

// DetachAT preserves correlation for asynchronous writes without counting them
// as wait on the request that enqueued them.
func DetachAT(ctx context.Context) context.Context {
	detached := context.Background()
	if tr, _ := ctx.Value(traceKey{}).(*requestTrace); tr != nil {
		detached = context.WithValue(detached, detachedIDKey{}, tr.id)
		detached = autotrader.WithRequestTrace(detached, tr.id, func() func() { return func() {} })
	}
	return detached
}
