package board

import (
	"context"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// latestRefreshTimeout bounds the background list+run read. Tests shorten it
// to drive the cold-cache fallback.
var latestRefreshTimeout = 3 * time.Second

const latestRefreshInterval = 10 * time.Second

type cachedRun struct {
	runs    []autotrader.ScoringRunSummary
	run     autotrader.ScoringRun
	fetched time.Time
	attempt time.Time
	refresh bool
	lastErr error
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
	entry.lastErr = nil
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
		entry.lastErr = err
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
	entry.lastErr = nil
}
