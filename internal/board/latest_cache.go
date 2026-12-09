package board

import (
	"context"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// latestRefreshTimeout bounds the background list+run read. It is the budget of
// two provider reads (12 s each): a daytime KR run carries every intraday
// factor and is far larger than an after-hours run, and a 3 s budget made the
// refresh fail all day while the request path still read it (hk 8603). Tests
// shorten it to drive the cold-cache fallback.
var latestRefreshTimeout = 25 * time.Second

const latestRefreshInterval = 10 * time.Second

// verifyBudget bounds the shared newest-run check a default open waits for, so
// a down AT slows a default open by this much at most. verifyCooldown makes
// opens during that failure reuse it instead of each calling AT again.
const (
	verifyBudget   = 10 * time.Second
	verifyCooldown = 5 * time.Second
)

type cachedRun struct {
	runs    []autotrader.ScoringRunSummary
	run     autotrader.ScoringRun
	fetched time.Time
	attempt time.Time
	refresh bool
	lastErr error
	// errAt is when lastErr was recorded. lastErr stays set until a read
	// succeeds, so a retry that is still running does not hide the failure.
	errAt time.Time
	// verifying is non-nil while one newest-run check runs; concurrent opens
	// wait for it instead of starting their own reads.
	verifying chan struct{}
}

// latestRunCache keeps one last-successful board snapshot per market. The
// request path reads it under a short lock; AT I/O only runs in refresh.
type latestRunCache struct {
	mu      sync.Mutex
	markets map[string]*cachedRun
	source  Source
	observe func(context.Context) (context.Context, func())
}

func newLatestRunCache(source Source) *latestRunCache {
	return &latestRunCache{source: source, markets: make(map[string]*cachedRun)}
}

func (c *latestRunCache) market(market string) *cachedRun {
	entry := c.markets[market]
	if entry == nil {
		entry = &cachedRun{}
		c.markets[market] = entry
	}
	return entry
}

func (c *latestRunCache) snapshot(market string) cachedRun {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	return *entry
}

func (c *latestRunCache) refreshIfDue(market string) {
	c.mu.Lock()
	entry := c.market(market)
	now := time.Now()
	if entry.refresh || (!entry.attempt.IsZero() && now.Sub(entry.attempt) < latestRefreshInterval) {
		c.mu.Unlock()
		return
	}
	entry.refresh = true
	entry.attempt = now
	c.mu.Unlock()
	started := now

	go func() {
		ctx := context.Background()
		finish := func() {}
		if c.observe != nil {
			ctx, finish = c.observe(ctx)
		}
		ctx, cancel := context.WithTimeout(ctx, latestRefreshTimeout)
		defer cancel()
		defer finish()
		runs, err := c.source.Runs(ctx, market)
		runs = newestFirst(runs)
		if err == nil && len(runs) > 0 {
			var run autotrader.ScoringRun
			run, err = c.source.Run(ctx, market, runs[0].ID)
			if err == nil && run.ID == "" {
				run.ScoringRunSummary = runs[0]
			}
			if err == nil {
				c.store(market, runs, run)
			}
		} else if err == nil {
			c.store(market, nil, autotrader.ScoringRun{})
		}
		c.mu.Lock()
		entry := c.market(market)
		entry.refresh = false
		// A failure that finishes after a newer read succeeded is old news.
		if err != nil && !entry.fetched.After(started) {
			entry.lastErr, entry.errAt = err, time.Now()
		}
		c.mu.Unlock()
	}()
}

// store publishes a read run with its list. A result older than the run
// already cached is rejected whole (list and run together), so a slow read of
// run A cannot overwrite run B that a faster read stored meanwhile.
func (c *latestRunCache) store(market string, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if entry.run.ID != "" && olderRun(run.ScoringRunSummary, entry.run.ScoringRunSummary) {
		return false
	}
	entry.runs = append([]autotrader.ScoringRunSummary(nil), runs...)
	entry.run = run
	entry.fetched = time.Now()
	entry.lastErr, entry.errAt = nil, time.Time{}
	return true
}

// olderRun reports whether a was cut off or stored before b.
func olderRun(a, b autotrader.ScoringRunSummary) bool {
	if !a.CutoffAt.Equal(b.CutoffAt) {
		return a.CutoffAt.Before(b.CutoffAt)
	}
	return a.StoredAt.Before(b.StoredAt)
}

// verifyLatest makes the cached run the newest stored run before a default
// open renders. It asks AT for its newest run id (one stored read), reuses the
// cached run when the id matches and reads the run otherwise. One check runs
// per market at a time and concurrent opens share it; after a failure opens
// keep the cached run and its reason for verifyCooldown instead of retrying.
// The outcome is in the snapshot: a new run, or lastErr.
func (c *latestRunCache) verifyLatest(ctx context.Context, market string) {
	c.mu.Lock()
	entry := c.market(market)
	done := entry.verifying
	if done != nil {
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
		}
		return
	}
	if entry.lastErr != nil && time.Since(entry.errAt) < verifyCooldown {
		c.mu.Unlock()
		return
	}
	done = make(chan struct{})
	entry.verifying = done
	c.mu.Unlock()
	// The leader reads inside its own request, so the read is a stage of that
	// request's trace; waiters share the outcome.
	defer func() {
		c.mu.Lock()
		c.market(market).verifying = nil
		c.mu.Unlock()
		close(done)
	}()
	ctx, cancel := context.WithTimeout(ctx, verifyBudget)
	defer cancel()
	c.verify(ctx, market)
}

func (c *latestRunCache) verify(ctx context.Context, market string) {
	started := time.Now()
	runs, err := c.source.LatestRun(ctx, market)
	if err == nil && len(runs) == 0 {
		c.store(market, nil, autotrader.ScoringRun{})
		return
	}
	if err == nil {
		runs = newestFirst(runs)
		head := runs[0]
		c.mu.Lock()
		entry := c.market(market)
		if !entry.fetched.IsZero() && strings.EqualFold(entry.run.ID, head.ID) {
			entry.fetched, entry.lastErr, entry.errAt = time.Now(), nil, time.Time{}
			c.mu.Unlock()
			return
		}
		known := entry.runs
		c.mu.Unlock()
		var run autotrader.ScoringRun
		if run, err = c.source.Run(ctx, market, head.ID); err == nil {
			if run.ID == "" {
				run.ScoringRunSummary = head
			}
			c.store(market, mergeRuns(runs, known), run)
		}
	}
	// A client that left is not an AT failure.
	if err != nil && !errors.Is(err, context.Canceled) {
		c.mu.Lock()
		if entry := c.market(market); !entry.fetched.After(started) {
			entry.lastErr, entry.errAt = err, time.Now()
		}
		c.mu.Unlock()
	}
}

// newestFirst orders stored runs by cutoff, then stored time, then id, the
// order AT lists them in. The default run is the first of this list whatever
// the run's trigger (schedule or change) and whatever order the source used.
func newestFirst(runs []autotrader.ScoringRunSummary) []autotrader.ScoringRunSummary {
	out := append([]autotrader.ScoringRunSummary(nil), runs...)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.CutoffAt.Equal(b.CutoffAt) {
			return a.CutoffAt.After(b.CutoffAt)
		}
		if !a.StoredAt.Equal(b.StoredAt) {
			return a.StoredAt.After(b.StoredAt)
		}
		return a.ID > b.ID
	})
	return out
}

// mergeRuns puts head's runs first and keeps the rest of tail that head lacks,
// newest first.
func mergeRuns(head, tail []autotrader.ScoringRunSummary) []autotrader.ScoringRunSummary {
	seen := map[string]bool{}
	var out []autotrader.ScoringRunSummary
	for _, r := range append(append([]autotrader.ScoringRunSummary(nil), head...), tail...) {
		if key := strings.ToLower(r.ID); !seen[key] {
			seen[key] = true
			out = append(out, r)
		}
	}
	return newestFirst(out)
}
