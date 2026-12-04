package main

import (
	"context"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// observedScoring times each scoring source read as a trace stage and records
// how many rows it returned. The latest-run refresh uses a detached background
// trace; other reads remain child stages of their request. A failed read
// counts as one query with no rows. It changes no result and no error.
type observedScoring struct {
	next  board.Source
	usage *collectionusage.Usage
}

func (s observedScoring) LatestRun(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	ctx, st := observe.Start(ctx, observe.StageScoringRuns)
	runs, err := s.next.LatestRun(ctx, market)
	if err == nil {
		s.record()
	}
	st.Query(len(runs))
	st.End()
	return runs, err
}

func (s observedScoring) Runs(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	ctx, st := observe.Start(ctx, observe.StageScoringRuns)
	runs, err := s.next.Runs(ctx, market)
	if err == nil {
		s.record()
	}
	st.Query(len(runs))
	st.End()
	return runs, err
}

func (s observedScoring) Run(ctx context.Context, market, id string) (autotrader.ScoringRun, error) {
	ctx, st := observe.Start(ctx, observe.StageScoringRun)
	run, err := s.next.Run(ctx, market, id)
	if err == nil {
		s.record()
	}
	st.Query(runRows(run))
	st.End()
	return run, err
}

func (s observedScoring) Symbol(ctx context.Context, market, id, symbol string) (autotrader.ScoringRun, error) {
	ctx, st := observe.Start(ctx, observe.StageScoringSymbol)
	run, err := s.next.Symbol(ctx, market, id, symbol)
	if err == nil {
		s.record()
	}
	st.Query(runRows(run))
	st.End()
	return run, err
}

func (s observedScoring) record() {
	if s.usage != nil {
		s.usage.Record("board", "endpoint:candidate-scoring", time.Now())
		s.usage.Record("board", "review.candidate_scoring_runs", time.Now())
	}
}

// runRows counts the candidate rows a run returned across its boards.
func runRows(run autotrader.ScoringRun) int {
	n := 0
	for _, rows := range run.Boards {
		n += len(rows)
	}
	return n
}
