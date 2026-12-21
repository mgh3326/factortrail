package main

import (
	"context"
	"errors"

	"github.com/mgh3326/factortrail/internal/mcp"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
)

var errRetroReadsNoUpstream = errors.New("retro upstream is not configured")

// retroReads routes mock_round_trips and mock_experiments to PostgreSQL when
// the DB reader is configured and leaves every other retro operation on the
// existing upstream. With no DB reader it is a transparent wrapper.
type retroReads struct {
	upstream mcp.Retro
	db       *boarddata.Postgres
}

func (r *retroReads) pick(upstreamCall func(mcp.Retro) (autotrader.Result, error), dbCall func(*boarddata.Postgres) (autotrader.Result, error)) (autotrader.Result, error) {
	if r.db != nil {
		return dbCall(r.db)
	}
	if r.upstream != nil {
		return upstreamCall(r.upstream)
	}
	return nil, errRetroReadsNoUpstream
}

func (r *retroReads) MockRoundTrips(ctx context.Context, q *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return r.pick(
		func(u mcp.Retro) (autotrader.Result, error) { return u.MockRoundTrips(ctx, q) },
		func(d *boarddata.Postgres) (autotrader.Result, error) { return d.MockRoundTrips(ctx, q) },
	)
}

func (r *retroReads) MockExperiments(ctx context.Context, q *autotrader.MockExperimentsParams) (autotrader.Result, error) {
	return r.pick(
		func(u mcp.Retro) (autotrader.Result, error) { return u.MockExperiments(ctx, q) },
		func(d *boarddata.Postgres) (autotrader.Result, error) { return d.MockExperiments(ctx, q) },
	)
}

func (r *retroReads) RetroDay(ctx context.Context, q *autotrader.RetroDayParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroDay(ctx, q)
}

func (r *retroReads) RetroSymbol(ctx context.Context, q *autotrader.RetroSymbolParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroSymbol(ctx, q)
}

func (r *retroReads) RetroFunnel(ctx context.Context, q *autotrader.RetroFunnelParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroFunnel(ctx, q)
}

func (r *retroReads) RetroScoreboard(ctx context.Context, q *autotrader.RetroScoreboardParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroScoreboard(ctx, q)
}

func (r *retroReads) RetroPositions(ctx context.Context, q *autotrader.RetroPositionsParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroPositions(ctx, q)
}

func (r *retroReads) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.GetBars(ctx, q)
}

func (r *retroReads) DataGaps(ctx context.Context, q *autotrader.DataGapsParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.DataGaps(ctx, q)
}

func (r *retroReads) RetroTrades(ctx context.Context, q *autotrader.RetroTradesParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroTrades(ctx, q)
}

func (r *retroReads) RetroDecisions(ctx context.Context, q *autotrader.RetroDecisionsParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroDecisions(ctx, q)
}

func (r *retroReads) RetroTimeline(ctx context.Context, q *autotrader.RetroTimelineParams) (autotrader.Result, error) {
	if r.upstream == nil {
		return nil, errRetroReadsNoUpstream
	}
	return r.upstream.RetroTimeline(ctx, q)
}
