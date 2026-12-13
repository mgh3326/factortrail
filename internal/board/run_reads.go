package board

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// A stored run's scores never change, so the run-level read (factor
// validation) is kept for good. What AT attaches at read time does change:
// the run list, and the level plan on a symbol row (the newest plan build
// that used the run). Those are shared for 30 s. A 404 from the symbol read
// cannot be told from an AT outage or a flag that is off, so it is kept for
// that long too (hk 8880).
const (
	runListTTL      = 30 * time.Second
	symbolReadTTL   = 30 * time.Second
	symbolReadsMax  = 512
	factorReadsMax  = 64
	runListReadsMax = 8
	chartReadsMax   = 64
)

type runKey struct{ market, id string }

type symbolKey struct{ market, id, symbol string }

// runReads holds the board's kept AT reads of stored runs. A nil *runReads
// reads through to the source every time.
type runReads struct {
	symbols memo.Cache[symbolKey, autotrader.ScoringRun]
	factors memo.Cache[runKey, map[string]autotrader.FactorValidation]
	lists   memo.Cache[string, []autotrader.ScoringRunSummary]
	charts  memo.Cache[chartKey, chartseries.Result]
}

func readClock() time.Time { return nowFunc() }

func newRunReads() *runReads {
	return &runReads{
		symbols: memo.Cache[symbolKey, autotrader.ScoringRun]{TTL: symbolReadTTL, ErrTTL: symbolReadTTL, Max: symbolReadsMax, KeepErr: isSymbolMiss, Now: readClock},
		factors: memo.Cache[runKey, map[string]autotrader.FactorValidation]{Max: factorReadsMax, Now: readClock},
		lists:   memo.Cache[string, []autotrader.ScoringRunSummary]{TTL: runListTTL, Max: runListReadsMax, Now: readClock},
		charts:  memo.Cache[chartKey, chartseries.Result]{TTL: chartReadTTL, Max: chartReadsMax, Now: readClock},
	}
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
// answers without a read.
func (s server) factorValidation(ctx context.Context, market, id string) (map[string]autotrader.FactorValidation, error) {
	if s.latest != nil {
		if cached := s.latest.snapshot(market).run; strings.EqualFold(cached.ID, id) && cached.FactorValidation != nil {
			return cached.FactorValidation, nil
		}
	}
	load := func(ctx context.Context) (map[string]autotrader.FactorValidation, error) {
		run, err := s.source.Run(ctx, market, id)
		return run.FactorValidation, err
	}
	if s.reads == nil {
		return load(ctx)
	}
	return s.reads.factors.Get(ctx, normalRun(market, id), load)
}

// recentRuns lists the market's stored runs, newest first. It reuses the
// latest-run cache's list while that is fresh and holds more than the newest
// run (the foreground check publishes only that one), else one shared read per
// runListTTL.
func (s server) recentRuns(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	if s.latest != nil {
		cached := s.latest.snapshot(market)
		if len(cached.runs) > 1 && time.Since(cached.fetched) < runListTTL {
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
