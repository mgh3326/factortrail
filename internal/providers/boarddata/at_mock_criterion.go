package boarddata

import (
	"context"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

var _ criterionresults.DirectSource = (*Postgres)(nil)

// StrategyTrips serves criterion_results and the board's criterion page: the
// complete snapshot of one strategy, from the same load, episodes and
// rendering as the mock tool, plus what its envelope cannot say.
func (p *Postgres) StrategyTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (criterionresults.StrategyPage, error) {
	return p.mocks().StrategyTrips(ctx, params)
}

// StrategyTrips is the criterion read over this store.
func (m mockStore) StrategyTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (criterionresults.StrategyPage, error) {
	if params == nil || params.StrategyId == nil {
		return criterionresults.StrategyPage{}, validationError()
	}
	strategy, callErr := checkStrategyID(params.StrategyId)
	if callErr != nil {
		return criterionresults.StrategyPage{}, callErr
	}
	venue, callErr := checkVenue(params.Venue)
	if callErr != nil {
		return criterionresults.StrategyPage{}, callErr
	}
	// The builder emits at most one episode per source order.
	snap, err := m.loadRoundTrips(ctx, strategy, venue, 0, maxSourceRows)
	if err != nil {
		return criterionresults.StrategyPage{}, err
	}
	page := criterionresults.StrategyPage{}
	switch {
	case !snap.ordersOK, snap.candQueried && !snap.candidatesOK:
		page.Missing = criterionresults.MissingSource
	case snap.ordersCap:
		page.Missing = criterionresults.MissingStrategy
	}
	if page.Missing != criterionresults.MissingNothing {
		return page, nil
	}
	page.Result = renderRoundTrips(snap, maxSourceRows, nil, 0, "", time.Now().UTC())
	page.Resting = make(map[int]bool)
	// The renderer and resting indexes use the same episode order.
	for i, episode := range snap.pageEpisodes {
		if resting(episode) {
			page.Resting[i] = true
		}
	}
	return page, nil
}

// resting reports an episode that waits on an entry with no fill. The builders
// say awaiting_fill for a resting entry and, for a legacy journal entry, also
// for a partially filled one, which did fill.
func resting(e episodeView) bool {
	return e.State == "open" && e.Reason == "awaiting_fill" &&
		!slices.ContainsFunc(e.Legs, func(l legView) bool { return l.role == "entry" && l.status == "partially_filled" })
}
