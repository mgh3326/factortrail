package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// A stored run's scores never change, so the run-level read (factor
// validation) is kept for good. What AT attaches at read time does change:
// the run list, and the level plan on a symbol row (the newest plan build
// that used the run). Those are shared for 30 s. A 404 from the symbol read
// cannot be told from an AT outage or a flag that is off, so it is kept for
// that long too (hk 8880).
const (
	// deferredListTTL and storedRunsMax apply to the board process's shared
	// scoring cache (WithDeferredScoring, hk 9184).
	deferredListTTL = 60 * time.Second
	storedRunsMax   = 64
	runListTTL      = 30 * time.Second
	symbolReadTTL   = 30 * time.Second
	symbolReadsMax  = 512
	factorReadsMax  = 64
	runListReadsMax = 8
	chartReadsMax   = 64
)

// errEmptyFactorValidation marks a stored run whose factor validation is nil or
// empty. It is kept only for symbolReadTTL: a later read may fill it (hk 8894).
// Callers see an empty answer, never this error.
var errEmptyFactorValidation = errors.New("stored run has no factor validation")

type runKey struct{ market, id string }

type symbolKey struct{ market, id, symbol string }

// runReads holds the board's kept AT reads of stored runs. A nil *runReads
// reads through to the source every time.
type runReads struct {
	symbols memo.Cache[symbolKey, autotrader.ScoringRun]
	factors memo.Cache[runKey, map[string]autotrader.FactorValidation]
	lists   memo.Cache[string, []autotrader.ScoringRunSummary]
	charts  memo.Cache[chartKey, chartRead]
	warmups memo.Cache[chartWarmupKey, indicatorWarmup]
	// runs holds whole run payloads by id until evicted. It is nil unless
	// WithDeferredScoring made every per-symbol lookup derive from them.
	runs *memo.Cache[runKey, autotrader.ScoringRun]
}

func readClock() time.Time { return nowFunc() }

func newRunReads() *runReads {
	return &runReads{
		symbols: memo.Cache[symbolKey, autotrader.ScoringRun]{TTL: symbolReadTTL, ErrTTL: symbolReadTTL, Max: symbolReadsMax, KeepErr: isSymbolMiss, Now: readClock},
		factors: memo.Cache[runKey, map[string]autotrader.FactorValidation]{ErrTTL: symbolReadTTL, Max: factorReadsMax, KeepErr: func(err error) bool { return errors.Is(err, errEmptyFactorValidation) }, Now: readClock},
		lists:   memo.Cache[string, []autotrader.ScoringRunSummary]{TTL: runListTTL, Max: runListReadsMax, Now: readClock},
		charts:  memo.Cache[chartKey, chartRead]{TTL: chartReadTTL, Max: chartReadsMax, Now: readClock},
		warmups: memo.Cache[chartWarmupKey, indicatorWarmup]{TTL: chartReadTTL, Max: chartReadsMax, Now: readClock},
	}
}

// shareRuns turns on the shared scoring cache: the run list is kept for
// deferredListTTL and a run payload by its id until evicted (hk 9184).
func (r *runReads) shareRuns() {
	r.lists.TTL = deferredListTTL
	r.runs = &memo.Cache[runKey, autotrader.ScoringRun]{Max: storedRunsMax, Now: readClock}
}

// commit follows what the latest-run cache has just committed: it drops the
// runs AT has withdrawn (newer than its newest, or all when it lists none) and
// keeps the payload that was read.
func (r *runReads) commit(market string, runs []autotrader.ScoringRunSummary, run autotrader.ScoringRun) {
	if r.runs == nil {
		return
	}
	r.runs.DeleteFunc(func(key runKey, held autotrader.ScoringRun) bool {
		return key.market == market && (len(runs) == 0 || olderRun(runs[0], held.ScoringRunSummary))
	})
	if len(runs) > 0 && run.ID != "" {
		r.runs.Put(normalRun(market, run.ID), run)
	}
}

func (s server) sharesRuns() bool { return s.reads != nil && s.reads.runs != nil }

// storedRun reads run id whole, once while it stays in the cache: a stored
// run's scores never change. The level plan AT attaches at read time does, and
// an empty factor validation may be filled later, so such a run is reloaded in
// the background, at most once per symbolReadTTL, while the held payload
// answers.
func (s server) storedRun(ctx context.Context, market, id string) (autotrader.ScoringRun, error) {
	key := normalRun(market, id)
	load := func(ctx context.Context) (autotrader.ScoringRun, error) {
		return s.source.Run(ctx, market, id)
	}
	run, err := s.reads.runs.Get(ctx, key, load)
	if err == nil && (carriesPlans(run) || len(run.FactorValidation) == 0) {
		s.reads.runs.Revalidate(observe.DetachAT(ctx), key, symbolReadTTL, load)
	}
	return run, err
}

// carriesPlans reports a run whose rows have level plan fields. AT attaches the
// newest plan build at read time, so a later read can differ.
func carriesPlans(run autotrader.ScoringRun) bool {
	for _, name := range []string{"buy", "sell"} {
		for _, row := range run.Boards[name] {
			if row.DerivedLevelPlan != nil || row.DerivedLevelPlanReason != "" {
				return true
			}
		}
	}
	return false
}

// symbolOfRun is AT's symbol projection of a whole run: every board the run
// has, cut to the symbol's rows. The point-in-time level_plan is not part of a
// run payload, so it is absent here. A run without the symbol is a 404, as AT
// answers it.
func symbolOfRun(run autotrader.ScoringRun, symbol string) (autotrader.ScoringRun, error) {
	out := run
	out.Symbol, out.Name, out.LevelPlan, out.LevelPlanReason = symbol, "", nil, ""
	out.Boards = make(map[string][]autotrader.ScoringRow, len(run.Boards))
	found := false
	for name, rows := range run.Boards {
		if rows == nil {
			continue
		}
		mine := []autotrader.ScoringRow{}
		for _, row := range rows {
			if row.Symbol == symbol {
				mine, found = append(mine, row), true
				if out.Name == "" {
					out.Name = row.Name
				}
			}
		}
		out.Boards[name] = mine
	}
	if !found {
		return autotrader.ScoringRun{}, &autotrader.CallError{Code: autotrader.ErrorCodeUpstreamUnavailable, Status: http.StatusNotFound}
	}
	return out, nil
}

// symbolRows is run id's rows for symbol: derived from the cached run when the
// runs are shared, else AT's symbol read.
func (s server) symbolRows(ctx context.Context, market, id, symbol string) (autotrader.ScoringRun, error) {
	if !s.sharesRuns() {
		return s.symbolRun(ctx, market, id, symbol)
	}
	run, err := s.storedRun(ctx, market, id)
	if err != nil {
		return autotrader.ScoringRun{}, err
	}
	return symbolOfRun(run, symbol)
}

// isSymbolMiss reports a 404: the run does not hold the symbol (or AT could not say).
func isSymbolMiss(err error) bool {
	var call *autotrader.CallError
	return errors.As(err, &call) && call.Status == http.StatusNotFound
}

func normalRun(market, id string) runKey { return runKey{market, strings.ToLower(id)} }

// symbolRun reads run id's projection of symbol, shared for symbolReadTTL.
func (s server) symbolRun(ctx context.Context, market, id, symbol string) (autotrader.ScoringRun, error) {
	if s.reads == nil {
		return s.source.Symbol(ctx, market, id, symbol)
	}
	key := symbolKey{market, strings.ToLower(id), symbol}
	return s.reads.symbols.Get(ctx, key, func(ctx context.Context) (autotrader.ScoringRun, error) {
		return s.source.Symbol(ctx, market, id, symbol)
	})
}

// factorValidation is the run-level factor provenance of run id. The symbol
// projection omits it, so the stored run is read once; the cached newest run
// answers without a read. A filled answer is kept for good, an empty one for
// symbolReadTTL only, and a failed read is not kept (hk 8894).
func (s server) factorValidation(ctx context.Context, market, id string) (map[string]autotrader.FactorValidation, error) {
	if s.latest != nil {
		if cached := s.latest.snapshot(market).run; strings.EqualFold(cached.ID, id) && len(cached.FactorValidation) != 0 {
			return cached.FactorValidation, nil
		}
	}
	if s.sharesRuns() {
		run, err := s.storedRun(ctx, market, id)
		return run.FactorValidation, err
	}
	if s.reads == nil {
		run, err := s.source.Run(ctx, market, id)
		return run.FactorValidation, err
	}
	load := func(ctx context.Context) (map[string]autotrader.FactorValidation, error) {
		run, err := s.source.Run(ctx, market, id)
		if err != nil {
			return nil, err
		}
		if len(run.FactorValidation) == 0 {
			return nil, errEmptyFactorValidation
		}
		return run.FactorValidation, nil
	}
	factors, err := s.reads.factors.Get(ctx, normalRun(market, id), load)
	if errors.Is(err, errEmptyFactorValidation) {
		return nil, nil
	}
	return factors, err
}

// recentRuns lists the market's stored runs, newest first. It reuses the
// latest-run cache's list while that is fresh and holds more than the newest
// run (the foreground check publishes only that one), else one shared read per
// list TTL.
func (s server) recentRuns(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	if s.latest != nil {
		cached := s.latest.snapshot(market)
		ttl := runListTTL
		if s.reads != nil {
			ttl = s.reads.lists.TTL
		}
		if len(cached.runs) > 1 && time.Since(cached.fetched) < ttl {
			return cached.runs, nil
		}
	}
	if s.reads == nil {
		return s.source.Runs(ctx, market)
	}
	return s.reads.lists.Get(ctx, market, func(ctx context.Context) ([]autotrader.ScoringRunSummary, error) {
		return s.source.Runs(ctx, market)
	})
}

// newestRun is the market's newest stored run for a lookup that needs its
// rows, not its freshness: the cached run when there is one, else one shared
// newest-run check (which fills the cache for the next lookup).
func (s server) newestRun(ctx context.Context, market string) (autotrader.ScoringRun, bool) {
	if s.latest == nil {
		summaries, err := s.source.LatestRun(ctx, market)
		if err != nil || len(summaries) == 0 {
			return autotrader.ScoringRun{}, false
		}
		run, err := s.source.Run(ctx, market, summaries[0].ID)
		return run, err == nil
	}
	cached := s.latest.snapshot(market)
	if cached.fetched.IsZero() {
		s.latest.verifyLatest(ctx, market)
		cached = s.latest.snapshot(market)
	}
	return cached.run, cached.run.ID != ""
}
