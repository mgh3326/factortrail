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

// The shared newest-run check a default open waits for reads the run list and,
// when the newest run is not the cached one, the run itself. Each read has its
// own budget (the detail one is above the provider's 12 s per-call limit), so a
// slow detail read that the provider accepts is not cut short here. A down AT
// slows a default open by the list budget at most, and verifyCooldown makes
// the opens after that failure reuse it instead of each calling AT again.
var (
	verifyListBudget   = 10 * time.Second
	verifyDetailBudget = 15 * time.Second
)

const verifyCooldown = 5 * time.Second

type cachedRun struct {
	runs    []autotrader.ScoringRunSummary
	run     autotrader.ScoringRun
	fetched time.Time
	attempt time.Time
	refresh bool
	lastErr error
	// errAt is when lastErr was recorded. lastErr stays set until a read
	// that observed AT after the failure, or a run at least as new as the one
	// that failed to load, succeeds: a retry that is still running, or a read
	// that started earlier, does not hide the failure.
	errAt time.Time
	// seq numbers lookups in the order AT answered them. snapTicket is the lookup
	// the cached content came from, okTicket the newest lookup that succeeded,
	// errTicket and errRun the lookup that failed and the run it was loading
	// (zero when the list itself failed).
	seq, snapTicket, okTicket, errTicket uint64
	// verifyFailAt is when the newest-run check itself last failed; it, not
	// lastErr, arms verifyCooldown, so a background failure never skips the
	// first foreground check.
	verifyFailAt time.Time
	errRun       autotrader.ScoringRunSummary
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

	go func() {
		ctx := context.Background()
		finish := func() {}
		if c.observe != nil {
			ctx, finish = c.observe(ctx)
		}
		ctx, cancel := context.WithTimeout(ctx, latestRefreshTimeout)
		defer cancel()
		defer finish()
		var loading autotrader.ScoringRunSummary
		runs, err := c.source.Runs(ctx, market)
		runs = newestFirst(runs)
		ticket := c.begin(market) // the order AT answered the list in
		if err == nil && len(runs) > 0 {
			loading = runs[0]
			var run autotrader.ScoringRun
			run, err = c.source.Run(ctx, market, runs[0].ID)
			if err == nil && run.ID == "" {
				run.ScoringRunSummary = runs[0]
			}
			if err == nil {
				c.publish(market, ticket, runs, run)
			}
		} else if err == nil {
			c.publish(market, ticket, nil, autotrader.ScoringRun{})
		}
		if err != nil {
			c.failed(market, ticket, loading, err)
		}
		c.mu.Lock()
		c.market(market).refresh = false
		c.mu.Unlock()
	}()
}

// begin numbers a lookup of the newest run. Call it when the lookup's run list
// came back (or failed): results and failures are ordered by when AT answered,
// not by when the request started.
func (c *latestRunCache) begin(market string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	entry.seq++
	return entry.seq
}

// store publishes a run read now. Tests and callers that did not number their
// lookup use it.
func (c *latestRunCache) store(market string, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) bool {
	return c.publish(market, c.begin(market), runs, run)
}

// publish stores the outcome of lookup ticket: its run list (newest first) and
// the newest run read. AT's answer is authoritative, so a later lookup replaces
// the cache whatever it holds: a run AT no longer lists (a rollback) and an
// empty list ("AT has no run") both replace the cached run. A result of an
// earlier lookup than the one the cache came from is rejected whole (list and
// run together), so a slow read of run A cannot overwrite run B. A failure is
// cleared by a later lookup, or by a run at least as new as the one that
// failed to load.
func (c *latestRunCache) publish(market string, ticket uint64, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if ticket < entry.snapTicket {
		return false // AT answered a newer lookup than this one before
	}
	if len(runs) == 0 {
		entry.runs, entry.run = nil, autotrader.ScoringRun{}
	} else {
		entry.runs = append([]autotrader.ScoringRunSummary(nil), runs...)
		entry.run = run
	}
	c.succeeded(entry, ticket, run.ScoringRunSummary, true)
	return true
}

// succeeded records a good lookup of run by ticket. payload says the run's
// detail was read too (its receipt advances); a same-id check only confirms the
// id, so the shown receipt stays the detail's and a failed detail refresh
// stays visible. The caller holds mu.
func (c *latestRunCache) succeeded(entry *cachedRun, ticket uint64, run autotrader.ScoringRunSummary, payload bool) {
	if payload {
		entry.fetched = time.Now()
		entry.snapTicket = max(entry.snapTicket, ticket)
	}
	entry.okTicket = max(entry.okTicket, ticket)
	entry.verifyFailAt = time.Time{}
	if entry.lastErr == nil {
		return
	}
	later := ticket > entry.errTicket
	detailFailure := !entry.errRun.CutoffAt.IsZero()
	if (payload && (later || (detailFailure && !olderRun(run, entry.errRun)))) || (!payload && later && !detailFailure) {
		entry.lastErr, entry.errAt, entry.errRun = nil, time.Time{}, autotrader.ScoringRunSummary{}
	}
}

// failed records that lookup ticket could not read AT, or could not read run
// loading (zero when the list failed). A failure is old news when a lookup
// that started after it has succeeded, or when the cache already holds a run
// newer than the one that failed to load.
func (c *latestRunCache) failed(market string, ticket uint64, loading autotrader.ScoringRunSummary, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if entry.okTicket > ticket {
		return
	}
	if !loading.CutoffAt.IsZero() && entry.run.ID != "" && olderRun(loading, entry.run.ScoringRunSummary) {
		return
	}
	entry.lastErr, entry.errAt, entry.errTicket, entry.errRun = err, time.Now(), ticket, loading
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
	if !entry.verifyFailAt.IsZero() && time.Since(entry.verifyFailAt) < verifyCooldown {
		c.mu.Unlock()
		return
	}
	done = make(chan struct{})
	entry.verifying = done
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.market(market).verifying = nil
		c.mu.Unlock()
		close(done)
	}()
	// The leader reads inside its own request, so the read is a stage of that
	// request's trace, but it does not end with the request: waiters share its
	// outcome, so a client that leaves must not cancel what they wait for.
	c.verify(context.WithoutCancel(ctx), market)
}

func (c *latestRunCache) verify(ctx context.Context, market string) {
	listCtx, cancelList := context.WithTimeout(ctx, verifyListBudget)
	runs, err := c.source.LatestRun(listCtx, market)
	cancelList()
	ticket := c.begin(market) // the order AT answered the lookup in
	if err != nil {
		c.verifyFailed(market, ticket, autotrader.ScoringRunSummary{}, err)
		return
	}
	if len(runs) == 0 {
		c.publish(market, ticket, nil, autotrader.ScoringRun{})
		return
	}
	runs = newestFirst(runs)
	head := runs[0]
	c.mu.Lock()
	entry := c.market(market)
	if !entry.fetched.IsZero() && strings.EqualFold(entry.run.ID, head.ID) {
		c.succeeded(entry, ticket, head, false)
		c.mu.Unlock()
		return
	}
	// Runs newer than AT's newest were withdrawn: keep only the older ones of
	// the list the background refresh stored.
	var known []autotrader.ScoringRunSummary
	for _, r := range entry.runs {
		if !olderRun(head, r) {
			known = append(known, r)
		}
	}
	c.mu.Unlock()
	detailCtx, cancelDetail := context.WithTimeout(ctx, verifyDetailBudget)
	run, err := c.source.Run(detailCtx, market, head.ID)
	cancelDetail()
	if err != nil {
		c.verifyFailed(market, ticket, head, err)
		return
	}
	if run.ID == "" {
		run.ScoringRunSummary = head
	}
	c.publish(market, ticket, mergeRuns(runs, known), run)
}

// verifyFailed records a failed newest-run check and arms the cooldown.
func (c *latestRunCache) verifyFailed(market string, ticket uint64, loading autotrader.ScoringRunSummary, err error) {
	c.failed(market, ticket, loading, err)
	c.mu.Lock()
	c.market(market).verifyFailAt = time.Now()
	c.mu.Unlock()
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
