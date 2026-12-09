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

// cachedRun is one market's committed state.
//
// AT's run list is the authority on which run is newest. Lookups of it (the
// background limit=100 list and the open's limit=1 check) are serialized per
// market, so their answers have one order: each answer is numbered (a ticket)
// and recorded as the observed head before any detail is read. A result is
// accepted when it belongs to the newest observed head, whatever that head's
// cutoff: a later lookup may legitimately name an older run (a rollback) or no
// run at all.
type cachedRun struct {
	runs    []autotrader.ScoringRunSummary
	run     autotrader.ScoringRun
	fetched time.Time // when run's detail was last read: the payload receipt
	attempt time.Time
	refresh bool
	lastErr error
	errAt   time.Time
	// seq numbers lookup answers. headTicket and headID are the newest
	// observation (headID is empty when AT answered "no run"). payloadTicket is
	// the lookup the cached detail was read under. errTicket and errRun are the
	// lookup that failed and the run it was loading (zero when the list failed).
	seq, headTicket, payloadTicket, errTicket uint64
	headID                                    string
	errRun                                    autotrader.ScoringRunSummary
	// rev advances when the committed run changes (another run, or none). A
	// tab compares it with the one its page was rendered at.
	rev uint64
	// verifyFailAt is when the newest-run check itself last failed; only it
	// arms verifyCooldown, so a background failure never skips a first check.
	verifyFailAt time.Time
	// verifying is non-nil while one newest-run check runs; concurrent opens
	// wait for it instead of starting their own reads.
	verifying chan struct{}
	// lookup serializes the run-list lookups of the market.
	lookup chan struct{}
}

// latestRunCache keeps one last-successful board snapshot per market. The
// request path reads it under a short lock; AT I/O only runs outside it.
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
		entry = &cachedRun{lookup: make(chan struct{}, 1)}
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

// lockLookup serializes list lookups of a market; the wait ends with ctx.
func (c *latestRunCache) lockLookup(ctx context.Context, market string) (unlock func(), ok bool) {
	c.mu.Lock()
	gate := c.market(market).lookup
	c.mu.Unlock()
	select {
	case gate <- struct{}{}:
		return func() { <-gate }, true
	case <-ctx.Done():
		return nil, false
	}
}

// observed numbers AT's answer to a list lookup and records its head (nil: no
// run). Call it with the lookup lock held, right after the answer.
func (c *latestRunCache) observed(market string, head *autotrader.ScoringRunSummary) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	entry.seq++
	entry.headTicket = entry.seq
	entry.headID = ""
	if head != nil {
		entry.headID = head.ID
	}
	return entry.seq
}

// ticket numbers a failed lookup. Call it with the lookup lock held.
func (c *latestRunCache) ticket(market string) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	entry.seq++
	return entry.seq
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
		defer func() {
			c.mu.Lock()
			c.market(market).refresh = false
			c.mu.Unlock()
		}()
		unlock, ok := c.lockLookup(ctx, market)
		if !ok {
			return
		}
		runs, err := c.source.Runs(ctx, market)
		runs = newestFirst(runs)
		var ticket uint64
		switch {
		case err != nil:
			ticket = c.ticket(market)
		case len(runs) == 0:
			ticket = c.observed(market, nil)
		default:
			ticket = c.observed(market, &runs[0])
		}
		unlock()
		switch {
		case err != nil:
			c.failed(market, ticket, autotrader.ScoringRunSummary{}, err)
		case len(runs) == 0:
			c.publish(market, ticket, nil, autotrader.ScoringRun{})
		default:
			run, err := c.source.Run(ctx, market, runs[0].ID)
			if err != nil {
				c.failed(market, ticket, runs[0], err)
				return
			}
			if run.ID == "" {
				run.ScoringRunSummary = runs[0]
			}
			c.publish(market, ticket, runs, run)
		}
	}()
}

// store publishes a run known now: it observes the run as AT's head, then
// publishes it. Tests and callers that did no lookup use it.
func (c *latestRunCache) store(market string, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) bool {
	var ticket uint64
	if len(runs) == 0 {
		ticket = c.observed(market, nil)
	} else {
		ticket = c.observed(market, &runs[0])
	}
	return c.publish(market, ticket, runs, run)
}

// publish commits the detail read for lookup ticket: the run list (newest
// first) and the newest run. It is refused when a newer lookup has named
// another head (or none) since: a slow read of run A cannot overwrite run B,
// and a detail read before a rollback cannot bring the withdrawn run back. A
// result for the observed head is accepted from any lookup, so a same-run
// detail refresh is never lost. A failure clears when a later lookup, or the
// detail of the run that failed to load, is committed.
func (c *latestRunCache) publish(market string, ticket uint64, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if len(runs) == 0 {
		if ticket < entry.headTicket {
			return false
		}
	} else if ticket < entry.headTicket && !strings.EqualFold(run.ID, entry.headID) {
		return false
	}
	if !strings.EqualFold(entry.run.ID, run.ID) {
		entry.rev++
	}
	if len(runs) == 0 {
		entry.runs, entry.run = nil, autotrader.ScoringRun{}
	} else {
		entry.runs = append([]autotrader.ScoringRunSummary(nil), runs...)
		entry.run = run
	}
	entry.fetched = time.Now()
	entry.payloadTicket = max(entry.payloadTicket, ticket)
	entry.verifyFailAt = time.Time{}
	if entry.lastErr != nil && (ticket > entry.errTicket ||
		(!entry.errRun.CutoffAt.IsZero() && strings.EqualFold(run.ID, entry.errRun.ID))) {
		c.clearFailure(entry)
	}
	return true
}

// confirm records that lookup ticket verified head without reading its
// detail: the shown receipt stays the detail's, and a failed detail refresh
// stays visible. It clears only a failure of the list lookup itself.
func (c *latestRunCache) confirm(market string, ticket uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	entry.verifyFailAt = time.Time{}
	if entry.lastErr != nil && entry.errRun.CutoffAt.IsZero() && ticket > entry.errTicket {
		c.clearFailure(entry)
	}
}

func (c *latestRunCache) clearFailure(entry *cachedRun) {
	entry.lastErr, entry.errAt, entry.errRun = nil, time.Time{}, autotrader.ScoringRunSummary{}
}

// failed records that lookup ticket could not read AT, or could not read run
// loading (zero when the list failed). A detail failure is old news when a
// newer lookup has named another head, or when a newer read of that run's
// detail is already committed.
func (c *latestRunCache) failed(market string, ticket uint64, loading autotrader.ScoringRunSummary, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if !loading.CutoffAt.IsZero() {
		if ticket < entry.headTicket && !strings.EqualFold(loading.ID, entry.headID) {
			return
		}
		if ticket < entry.payloadTicket && strings.EqualFold(loading.ID, entry.run.ID) {
			return
		}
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
// per market at a time and concurrent opens share it; after a failed check
// opens keep the cached run and its reason for verifyCooldown instead of
// retrying. The outcome is in the snapshot: a new run, or lastErr.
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
	defer cancelList()
	unlock, ok := c.lockLookup(listCtx, market)
	if !ok {
		c.verifyFailed(market, c.ticket(market), autotrader.ScoringRunSummary{}, listCtx.Err())
		return
	}
	runs, err := c.source.LatestRun(listCtx, market)
	var ticket uint64
	switch {
	case err != nil:
		ticket = c.ticket(market)
	case len(runs) == 0:
		ticket = c.observed(market, nil)
	default:
		runs = newestFirst(runs)
		ticket = c.observed(market, &runs[0])
	}
	unlock()
	if err != nil {
		c.verifyFailed(market, ticket, autotrader.ScoringRunSummary{}, err)
		return
	}
	if len(runs) == 0 {
		c.publish(market, ticket, nil, autotrader.ScoringRun{})
		return
	}
	head := runs[0]
	c.mu.Lock()
	entry := c.market(market)
	if !entry.fetched.IsZero() && strings.EqualFold(entry.run.ID, head.ID) {
		c.mu.Unlock()
		c.confirm(market, ticket)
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
