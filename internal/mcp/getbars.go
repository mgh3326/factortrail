package mcp

import (
	"context"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// GetBarsReader is the get_bars backend selected by the autotrader_reads
// switch. It returns the same retro/v1 response map as the AT HTTP provider.
type GetBarsReader interface {
	GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)
}

// WithGetBars returns next with GetBars served by bars. Other operations keep
// going to next; when next is nil they answer that the upstream is not
// configured while get_bars remains available.
func WithGetBars(next Retro, bars GetBarsReader) Retro {
	if bars == nil {
		return next
	}
	if next == nil {
		return barsOnly{bars: bars}
	}
	return overrideGetBars{Retro: next, bars: bars}
}

type overrideGetBars struct {
	Retro
	bars GetBarsReader
}

func (o overrideGetBars) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	return o.bars.GetBars(ctx, q)
}

type barsOnly struct {
	bars GetBarsReader
}

func (b barsOnly) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	return b.bars.GetBars(ctx, q)
}

func (barsOnly) RetroDay(context.Context, *autotrader.RetroDayParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroSymbol(context.Context, *autotrader.RetroSymbolParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroFunnel(context.Context, *autotrader.RetroFunnelParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroScoreboard(context.Context, *autotrader.RetroScoreboardParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroPositions(context.Context, *autotrader.RetroPositionsParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) MockExperiments(context.Context, *autotrader.MockExperimentsParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) DataGaps(context.Context, *autotrader.DataGapsParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroTrades(context.Context, *autotrader.RetroTradesParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroDecisions(context.Context, *autotrader.RetroDecisionsParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}

func (barsOnly) RetroTimeline(context.Context, *autotrader.RetroTimelineParams) (autotrader.Result, error) {
	return nil, errNoUpstream
}
