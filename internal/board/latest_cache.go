package board

import (
	"context"
	"crypto/rand"
	"fmt"
	"github.com/mgh3326/factortrail/internal/observe"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const (
	backgroundListBudget  = 25 * time.Second
	latestRefreshInterval = 10 * time.Second
)

// The detail read gets a full provider call budget after list arbitration.
var backgroundDetailBudget = 15 * time.Second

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
// AT's run list is the authority on which run is newest. Each accepted list
// answer gets a ticket and records the observed head before the detail read.
// A successful foreground lookup supersedes conflicting background results
// that may have read AT before the foreground lookup began. A later accepted
// lookup may legitimately name an older run (a rollback) or no run at all.
type cachedRun struct {
	runs    []autotrader.ScoringRunSummary
	run     autotrader.ScoringRun
	fetched time.Time // when run's detail was last read: the payload receipt
	attempt time.Time
	refresh chan struct{}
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
	// listVersion changes when foreground verification starts its list read.
	// A background lookup waits for an active foreground list to finish and
	// compares its answer with any successful overlapping foreground list.
	listVersion         uint64
	observedListVersion uint64
	foregroundList      chan struct{}
}

type verifyState struct {
	ticket      uint64
	listVersion uint64
	loading     autotrader.ScoringRunSummary
}

// latestRunCache keeps one last-successful board snapshot per market. The
// request path reads it under a short lock; AT I/O only runs outside it.
type latestRunCache struct {
	mu         sync.Mutex
	generation string
	markets    map[string]*cachedRun
	source     Source
	observe    func(context.Context) (context.Context, func())
	// committed, when set, takes each run list and payload the cache commits.
	committed func(market string, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun)
}

func newLatestRunCache(source Source) *latestRunCache {
	return &latestRunCache{source: source, generation: rand.Text(), markets: make(map[string]*cachedRun)}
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

// backgroundListVersion waits for any foreground list and captures the version
// under which a background answer can be used.
func (c *latestRunCache) backgroundListVersion(ctx context.Context, market string) (uint64, bool) {
	for {
		c.mu.Lock()
		entry := c.market(market)
		done, version := entry.foregroundList, entry.listVersion
		c.mu.Unlock()
		if done == nil {
			return version, ctx.Err() == nil
		}
		select {
		case <-done:
		case <-ctx.Done():
			return 0, false
		}
	}
}

// recordBackgroundList waits for overlapping foreground verification to
// resolve before deciding whether the history answer can still be used.
func (c *latestRunCache) recordBackgroundList(ctx context.Context, market string, version uint64, runs []autotrader.ScoringRunSummary, err error) (uint64, bool) {
	for {
		c.mu.Lock()
		entry := c.market(market)
		done := entry.foregroundList
		if done == nil {
			defer c.mu.Unlock()
			if version < entry.observedListVersion {
				var headID string
				if len(runs) > 0 {
					headID = runs[0].ID
				}
				if err != nil || !strings.EqualFold(headID, entry.headID) {
					return 0, false
				}
			}
			return entry.recordList(runs, err), true
		}
		c.mu.Unlock()
		select {
		case <-done:
		case <-ctx.Done():
			return 0, false
		}
	}
}

func (entry *cachedRun) recordList(runs []autotrader.ScoringRunSummary, err error) uint64 {
	if err != nil {
		entry.seq++
		return entry.seq
	}
	entry.seq++
	return entry.recordListAt(entry.seq, runs, nil)
}

func (entry *cachedRun) recordListAt(ticket uint64, runs []autotrader.ScoringRunSummary, err error) uint64 {
	if err != nil {
		return ticket
	}
	if len(runs) > 0 {
		return entry.observeHeadAt(ticket, &runs[0])
	}
	return entry.observeHeadAt(ticket, nil)
}

func (c *latestRunCache) observed(market string, head *autotrader.ScoringRunSummary) uint64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.market(market).observeHead(head)
}

func (entry *cachedRun) observeHead(head *autotrader.ScoringRunSummary) uint64 {
	entry.seq++
	return entry.observeHeadAt(entry.seq, head)
}

func (entry *cachedRun) observeHeadAt(ticket uint64, head *autotrader.ScoringRunSummary) uint64 {
	if ticket > entry.seq {
		entry.seq = ticket
	}
	if ticket < entry.headTicket {
		return ticket
	}
	entry.headTicket = ticket
	entry.headID = ""
	if head != nil {
		entry.headID = head.ID
	}
	return ticket
}

func (c *latestRunCache) refreshIfDue(ctx context.Context, market string) {
	c.mu.Lock()
	entry := c.market(market)
	now := time.Now()
	if entry.refresh != nil || (!entry.attempt.IsZero() && now.Sub(entry.attempt) < latestRefreshInterval) {
		c.mu.Unlock()
		return
	}
	done := make(chan struct{})
	entry.refresh = done
	entry.attempt = now
	detailBudget := backgroundDetailBudget
	c.mu.Unlock()

	go func() {
		ctx := observe.DetachAT(ctx)
		finish := func() {}
		if c.observe != nil {
			ctx, finish = c.observe(ctx)
		}
		listCtx, cancelList := context.WithTimeout(ctx, backgroundListBudget)
		defer cancelList()
		defer finish()
		defer func() {
			c.mu.Lock()
			c.market(market).refresh = nil
			close(done)
			c.mu.Unlock()
		}()
		version, ok := c.backgroundListVersion(listCtx, market)
		if !ok {
			return
		}
		runs, err := c.source.Runs(listCtx, market)
		runs = newestFirst(runs)
		ticket, accepted := c.recordBackgroundList(listCtx, market, version, runs, err)
		cancelList()
		if !accepted {
			return
		}
		switch {
		case err != nil:
			c.failed(market, ticket, autotrader.ScoringRunSummary{}, err)
		case len(runs) == 0:
			c.publish(market, ticket, nil, autotrader.ScoringRun{})
		default:
			detailCtx, cancelDetail := context.WithTimeout(ctx, detailBudget)
			defer cancelDetail()
			run, err := c.source.Run(detailCtx, market, runs[0].ID)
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
	if c.committed != nil {
		c.committed(market, entry.runs, run)
	}
	entry.payloadTicket = max(entry.payloadTicket, ticket)
	entry.verifyFailAt = time.Time{}
	if entry.lastErr != nil && (ticket > entry.errTicket ||
		(!entry.errRun.CutoffAt.IsZero() && strings.EqualFold(run.ID, entry.errRun.ID))) {
		c.clearFailure(entry)
	}
	return true
}

// checking reports whether a newest-run check is still running for market.
func (c *latestRunCache) checking(market string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.market(market).verifying != nil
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
func (c *latestRunCache) failed(market string, ticket uint64, loading autotrader.ScoringRunSummary, err error) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.market(market).recordFailure(ticket, loading, err)
}

// supersededBySuccess reports whether a newer successful answer replaced the
// check lookup ticket made of loading (zero for the list): a list older than
// AT's newest head, or a detail refused by the head or payload rules.
func (entry *cachedRun) supersededBySuccess(ticket uint64, loading autotrader.ScoringRunSummary) bool {
	if loading.ID == "" && ticket < entry.headTicket {
		return true
	}
	if !loading.CutoffAt.IsZero() {
		if ticket < entry.headTicket && !strings.EqualFold(loading.ID, entry.headID) {
			return true
		}
		if ticket < entry.payloadTicket && strings.EqualFold(loading.ID, entry.run.ID) {
			return true
		}
	}
	return false
}

func (entry *cachedRun) recordFailure(ticket uint64, loading autotrader.ScoringRunSummary, err error) bool {
	if entry.supersededBySuccess(ticket, loading) || (loading.ID == "" && ticket < entry.errTicket) {
		return false
	}
	entry.lastErr, entry.errAt, entry.errTicket, entry.errRun = err, time.Now(), ticket, loading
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
// per market at a time and concurrent opens share it; after a failed check
// opens keep the cached run and its reason for verifyCooldown instead of
// retrying. The outcome is in the snapshot: a new run, or lastErr.
func (c *latestRunCache) verifyLatest(ctx context.Context, market string) {
	c.mu.Lock()
	entry := c.market(market)
	done := entry.verifying
	if done == nil {
		if !entry.verifyFailAt.IsZero() && time.Since(entry.verifyFailAt) < verifyCooldown {
			c.mu.Unlock()
			return
		}
		done = make(chan struct{})
		entry.verifying = done
		go c.lead(ctx, market, done)
	}
	c.mu.Unlock()
	// The page waits for the check only within its AT budget (hk 9126). Past
	// it the page renders the cached run; the check finishes in the background
	// and the next open sees its outcome.
	defer observe.ATWait(ctx)()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

// lead runs the newest-run check for one market. It outlives the request that
// started it: waiters share its outcome, so a client that leaves must not
// cancel what the others wait for.
func (c *latestRunCache) lead(ctx context.Context, market string, done chan struct{}) {
	state := verifyState{}
	defer func() {
		// A panic here runs outside the request's recovery: record it as the
		// check's failure instead of ending the process (hk 9126 review).
		if r := recover(); r != nil {
			c.finishForegroundList(market, state.listVersion)
			c.verifyFailed(market, state.ticket, state.loading, fmt.Errorf("newest-run check panicked: %T", r))
		}
		c.mu.Lock()
		c.market(market).verifying = nil
		c.mu.Unlock()
		close(done)
	}()
	c.verify(context.WithoutCancel(ctx), market, &state)
}

func (c *latestRunCache) finishForegroundList(market string, version uint64) {
	if version == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if entry.listVersion == version && entry.foregroundList != nil {
		close(entry.foregroundList)
		entry.foregroundList = nil
	}
}

func (c *latestRunCache) verify(ctx context.Context, market string, state *verifyState) {
	c.mu.Lock()
	entry := c.market(market)
	entry.seq++
	state.ticket = entry.seq
	entry.listVersion++
	state.listVersion = entry.listVersion
	entry.foregroundList = make(chan struct{})
	c.mu.Unlock()

	listCtx, cancelList := context.WithTimeout(ctx, verifyListBudget)
	runs, err := c.source.LatestRun(listCtx, market)
	cancelList()
	runs = newestFirst(runs)
	c.mu.Lock()
	ticket := entry.recordListAt(state.ticket, runs, err)
	state.ticket = ticket
	if err == nil {
		entry.observedListVersion = entry.listVersion
	}
	close(entry.foregroundList)
	entry.foregroundList = nil
	c.mu.Unlock()
	if err != nil {
		c.verifyFailed(market, ticket, autotrader.ScoringRunSummary{}, err)
		return
	}
	if len(runs) == 0 {
		c.publish(market, ticket, nil, autotrader.ScoringRun{})
		return
	}
	head := runs[0]
	state.loading = head
	c.mu.Lock()
	entry = c.market(market)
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
	defer cancelDetail()
	run, err := c.source.Run(detailCtx, market, head.ID)
	if err != nil {
		c.verifyFailed(market, ticket, head, err)
		return
	}
	if run.ID == "" {
		run.ScoringRunSummary = head
	}
	if !c.publish(market, ticket, mergeRuns(runs, known), run) {
		// The background list observed a different head during this read.
		// Give its detail read the rest of this request's budget. The
		// snapshot identifies an unresolved head if we run out of time.
		if done := c.snapshot(market).refresh; done != nil {
			defer observe.ATWait(ctx)()
			select {
			case <-done:
			case <-detailCtx.Done():
			}
		}
	}
}

// verifyFailed records a failed newest-run check and arms the cooldown. The
// shown error and the cooldown are separate decisions: a failure refused only
// because a newer failure is already recorded still arms it, since the check
// itself failed. A check that a newer success replaced does not arm it.
func (c *latestRunCache) verifyFailed(market string, ticket uint64, loading autotrader.ScoringRunSummary, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.market(market)
	if entry.supersededBySuccess(ticket, loading) {
		return
	}
	entry.recordFailure(ticket, loading, err)
	entry.verifyFailAt = time.Now()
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
