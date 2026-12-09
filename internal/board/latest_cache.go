package board

import (
	"context"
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

// latestStaleAfter is how old the cached snapshot may be before a default-run
// open reads the stored run list itself instead of trusting the snapshot.
const latestStaleAfter = 2 * time.Minute

// catchUpBudget bounds that request-path read, so a down AT slows a default
// open by this much at most.
const catchUpBudget = 10 * time.Second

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
		if err != nil {
			entry.lastErr, entry.errAt = err, time.Now()
		}
		c.mu.Unlock()
	}()
}

func (c *latestRunCache) store(market string, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	entry.runs = append([]autotrader.ScoringRunSummary(nil), runs...)
	entry.run = run
	entry.fetched = time.Now()
	entry.lastErr, entry.errAt = nil, time.Time{}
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
