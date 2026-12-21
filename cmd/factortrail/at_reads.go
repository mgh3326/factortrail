package main

import (
	"context"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

// scoringReads serves the scoring reads from the board's read-only PostgreSQL
// pool when FACTORTRAIL_AUTOTRADER_READS=db, and otherwise through the existing
// HTTP client. The kr swing and signal reads keep using HTTP (hk 9591 owns
// those direct readers).
type scoringReads struct {
	http *autotrader.Scoring
	db   *boarddata.Postgres
}

func (s scoringReads) LatestRun(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	if s.db != nil {
		return s.db.ScoringLatestRun(ctx, market)
	}
	return s.http.LatestRun(ctx, market)
}

func (s scoringReads) Runs(ctx context.Context, market string) ([]autotrader.ScoringRunSummary, error) {
	if s.db != nil {
		return s.db.ScoringRuns(ctx, market)
	}
	return s.http.Runs(ctx, market)
}

func (s scoringReads) Run(ctx context.Context, market, id string) (autotrader.ScoringRun, error) {
	if s.db != nil {
		return s.db.ScoringRun(ctx, market, id)
	}
	return s.http.Run(ctx, market, id)
}

func (s scoringReads) Symbol(ctx context.Context, market, id, symbol string) (autotrader.ScoringRun, error) {
	if s.db != nil {
		return s.db.ScoringSymbol(ctx, market, id, symbol)
	}
	return s.http.Symbol(ctx, market, id, symbol)
}

func (s scoringReads) KRSwingSignals(ctx context.Context, date string) (autotrader.KRSwingSignals, error) {
	return s.http.KRSwingSignals(ctx, date)
}

func (s scoringReads) KRSignals(ctx context.Context, day, signal string, offset int) (autotrader.KRSignalPage, error) {
	return s.http.KRSignals(ctx, day, signal, offset)
}

// strategyReads moves list and the directly readable activity sources to
// PostgreSQL; approve/pause and the non-portable activity sources stay on the
// HTTP client.
type strategyReads struct {
	http *autotrader.Strategies
	db   *boarddata.Postgres
}

func (s strategyReads) List(ctx context.Context) ([]autotrader.Strategy, error) {
	if s.db != nil {
		return s.db.StrategyList(ctx)
	}
	return s.http.List(ctx)
}

func (s strategyReads) Activity(ctx context.Context, strategyID string) (autotrader.StrategyActivity, error) {
	if s.db == nil {
		return s.http.Activity(ctx, strategyID)
	}
	base, err := s.db.StrategyActivity(ctx, strategyID)
	if err != nil {
		return autotrader.StrategyActivity{}, err
	}
	remote, err := s.http.Activity(ctx, strategyID)
	if err != nil {
		return autotrader.StrategyActivity{}, err
	}
	merged := boarddata.MergeStrategyActivity(base, remote)
	if err := autotrader.ValidateStrategyActivity(merged, strategyID); err != nil {
		return autotrader.StrategyActivity{}, err
	}
	return merged, nil
}

func (s strategyReads) Approve(ctx context.Context, action autotrader.StrategyAction) (autotrader.StrategyActionResult, error) {
	return s.http.Approve(ctx, action)
}

func (s strategyReads) Pause(ctx context.Context, action autotrader.StrategyAction) (autotrader.StrategyActionResult, error) {
	return s.http.Pause(ctx, action)
}

func (s strategyReads) ApprovalsEnabled() bool { return s.http.ApprovalsEnabled() }

// orderBoardReads moves the level-plans v2 read to PostgreSQL and keeps every
// approval, proposal and order request call on AT HTTP.
type orderBoardReads struct {
	http *autotrader.OrderBoard
	db   *boarddata.Postgres
}

func (o orderBoardReads) Pending(ctx context.Context, operator string) (autotrader.PendingApprovals, error) {
	return o.http.Pending(ctx, operator)
}

func (o orderBoardReads) Proposal(ctx context.Context, operator, id string) (autotrader.ApprovalDetail, error) {
	return o.http.Proposal(ctx, operator, id)
}

func (o orderBoardReads) Decide(ctx context.Context, decision autotrader.ApprovalDecision) (autotrader.ApprovalOutcome, error) {
	return o.http.Decide(ctx, decision)
}

func (o orderBoardReads) Preview(ctx context.Context, operator string, planID int64, account string) (autotrader.OrderPreview, error) {
	return o.http.Preview(ctx, operator, planID, account)
}

func (o orderBoardReads) CreateRequest(ctx context.Context, request autotrader.OrderRequest) (autotrader.OrderRequestResult, error) {
	return o.http.CreateRequest(ctx, request)
}

func (o orderBoardReads) LevelPlans(ctx context.Context, market, symbol string) (autotrader.PlanBatch, error) {
	if o.db != nil {
		return o.db.LevelPlansV2(ctx, market, symbol)
	}
	return o.http.LevelPlans(ctx, market, symbol)
}

func (o orderBoardReads) LevelPlansEnabled() bool {
	if o.db != nil {
		return true
	}
	return o.http.LevelPlansEnabled()
}
