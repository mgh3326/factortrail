package boarddata

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/factortrail/internal/board"
)

const patternScreenerTimeout = 15 * time.Second

const patternRunsQuery = `
	SELECT DISTINCT ON (market, timeframe)
	       id, market, timeframe, computed_at, input_basis_at, definition_version
	FROM public.chart_pattern_runs
	ORDER BY market, timeframe, computed_at DESC, id DESC`

// The newest run of one market and timeframe. The table's only index is its
// primary key, so this walks ids downward and stops at the first match instead
// of scanning and sorting every run. barlab inserts the run row first in its
// transaction and leaves computed_at to the column default, so id order follows
// computed_at (hk 9369).
const patternLatestRunQuery = `
	SELECT id, market, timeframe, computed_at, input_basis_at, definition_version
	FROM public.chart_pattern_runs
	WHERE market = $1 AND timeframe = $2
	ORDER BY id DESC
	LIMIT 1`

// Latest stored state of every pattern episode for the selected run's
// definition version. The event table is append-only, so a transition row
// (for example retest or failed) supersedes the earlier state of the episode.
const patternEventsQuery = `
	SELECT DISTINCT ON (e.symbol, e.venue, e.kind, e.start_at)
	       e.id, e.symbol,
	       COALESCE(CASE $1::text
	         WHEN 'kr' THEN ku.name
	         WHEN 'us' THEN COALESCE(NULLIF(uu.name_kr, ''), uu.name_en, '')
	         ELSE ''
	       END, ''),
	       e.venue, e.kind, e.direction, e.state, e.start_at, e.breakout_at,
	       e.breakout_level::text, e.target::text, e.stop_tight::text,
	       e.stop_wide::text, e.height::text, e.anchors::text,
	       e.first_captured_at
	FROM public.chart_pattern_events AS e
	LEFT JOIN public.kr_symbol_universe AS ku
	  ON $1::text = 'kr' AND ku.symbol = e.symbol
	LEFT JOIN public.us_symbol_universe AS uu
	  ON $1::text = 'us' AND uu.symbol = e.symbol
	WHERE e.market = $1 AND e.timeframe = $2 AND e.definition_version = $3
	ORDER BY e.symbol, e.venue, e.kind, e.start_at,
	         e.first_captured_at DESC, e.id DESC`

const patternStatsQuery = `
	SELECT kind, direction, sample_count,
	       target_before_tight_stop_rate::text, target_before_wide_stop_rate::text,
	       expectancy_r_tight::text, expectancy_r_wide::text,
	       median_planned_rr_tight::text, median_planned_rr_wide::text, cost_bps::text
	FROM public.chart_pattern_stats
	WHERE run_id = $1 AND COALESCE(reasons ->> 'signal_kind', '') = ''
	ORDER BY kind, direction, id`

// Keep only explicit boolean outcomes. A generic retest event or a NULL
// outcome cannot establish whether the broken boundary preceded the target.
const patternDiamondPullbacksQuery = `
	SELECT count(*) FILTER (WHERE pulled_back = 'true'::jsonb), count(*)
	FROM (
	    SELECT DISTINCT ON (symbol, venue, kind, start_at, breakout_at)
	           anchors -> 'pullback_before_target' AS pulled_back
	    FROM public.chart_pattern_events
	    WHERE market = $1 AND timeframe = $2 AND definition_version = $3
	      AND kind IN ('diamond_top', 'diamond_bottom') AND breakout_at IS NOT NULL
	      AND jsonb_typeof(anchors -> 'pullback_before_target') = 'boolean'
	    ORDER BY symbol, venue, kind, start_at, breakout_at, first_captured_at DESC, id DESC
	) AS diamond_outcomes`

// The newest stored episode of one symbol, kind and direction: its stop widths
// are compared with a planned stop (hk 9123).
const patternChartEventQuery = `
	SELECT e.stop_tight::text, e.stop_wide::text
	FROM public.chart_pattern_events AS e
	WHERE e.market = $1 AND e.timeframe = $2 AND e.definition_version = $3
	  AND e.symbol = $4 AND e.kind = $5 AND e.direction = $6
	ORDER BY e.start_at DESC, e.first_captured_at DESC, e.id DESC
	LIMIT 1`

// The latest run's statistic of one kind and direction.
const patternChartStatQuery = `
	SELECT kind, direction, sample_count,
	       target_before_tight_stop_rate::text, target_before_wide_stop_rate::text,
	       expectancy_r_tight::text, expectancy_r_wide::text,
	       median_planned_rr_tight::text, median_planned_rr_wide::text, cost_bps::text
	FROM public.chart_pattern_stats
	WHERE run_id = $1 AND kind = $2 AND direction = $3
	  AND COALESCE(reasons ->> 'signal_kind', '') = ''
	ORDER BY id
	LIMIT 1`

// ReadPatternRuns reads the latest stored run of each market and timeframe.
func (p *Postgres) ReadPatternRuns(ctx context.Context) ([]board.PatternRunInfo, error) {
	ctx, cancel := context.WithTimeout(ctx, patternScreenerTimeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, patternRunsQuery)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (board.PatternRunInfo, error) {
		var run board.PatternRunInfo
		err := row.Scan(&run.ID, &run.Market, &run.TF, &run.ComputedAt, &run.InputBasisAt, &run.DefinitionVersion)
		return run, err
	})
}

// ReadPatternStore reads the latest stored events and per-kind statistics of
// one market and timeframe through fixed, schema-qualified SELECTs.
func (p *Postgres) ReadPatternStore(ctx context.Context, market, tf string) (board.PatternStoreSnapshot, error) {
	ctx, cancel := context.WithTimeout(ctx, patternScreenerTimeout)
	defer cancel()
	var snapshot board.PatternStoreSnapshot
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return snapshot, err
	}
	defer tx.Rollback(ctx)
	if err := tx.QueryRow(ctx, patternLatestRunQuery, market, tf).Scan(
		&snapshot.Run.ID, &snapshot.Run.Market, &snapshot.Run.TF,
		&snapshot.Run.ComputedAt, &snapshot.Run.InputBasisAt, &snapshot.Run.DefinitionVersion,
	); err != nil {
		return snapshot, err
	}
	eventRows, err := tx.Query(ctx, patternEventsQuery, market, tf, snapshot.Run.DefinitionVersion)
	if err != nil {
		return snapshot, err
	}
	defer eventRows.Close()
	for eventRows.Next() {
		var event board.PatternEvent
		var anchors string
		if err := eventRows.Scan(
			&event.ID, &event.Symbol, &event.Name, &event.Venue, &event.Kind,
			&event.Direction, &event.State, &event.StartAt, &event.BreakoutAt,
			&event.BreakoutLevel, &event.Target, &event.StopTight, &event.StopWide,
			&event.Height, &anchors, &event.FirstCapturedAt,
		); err != nil {
			return snapshot, err
		}
		event.Market, event.TF = market, tf
		event.Anchors = []byte(anchors)
		snapshot.Events = append(snapshot.Events, event)
	}
	if err := eventRows.Err(); err != nil {
		return snapshot, err
	}
	statRows, err := tx.Query(ctx, patternStatsQuery, snapshot.Run.ID)
	if err != nil {
		return snapshot, err
	}
	defer statRows.Close()
	for statRows.Next() {
		var stat board.PatternStat
		if err := statRows.Scan(
			&stat.Kind, &stat.Direction, &stat.SampleCount,
			&stat.TargetBeforeTightStopRate, &stat.TargetBeforeWideStopRate,
			&stat.ExpectancyRTight, &stat.ExpectancyRWide,
			&stat.MedianPlannedRRTight, &stat.MedianPlannedRRWide, &stat.CostBps,
		); err != nil {
			return snapshot, err
		}
		snapshot.Stats = append(snapshot.Stats, stat)
	}
	if err := statRows.Err(); err != nil {
		return snapshot, err
	}
	if err := tx.QueryRow(ctx, patternDiamondPullbacksQuery, market, tf, snapshot.Run.DefinitionVersion).Scan(
		&snapshot.DiamondPullbacks.Count, &snapshot.DiamondPullbacks.Sample,
	); err != nil {
		return snapshot, err
	}
	if err := tx.Commit(ctx); err != nil {
		return snapshot, err
	}
	if tf == "1d" {
		p.enrichDiamondDailyVolume(ctx, market, snapshot.Events)
	}
	return snapshot, nil
}

// ReadPatternChartEvidence reads the stored evidence of one symbol's pattern
// kind in the latest run of a market and timeframe. A market with no run, or a
// symbol with no stored episode or statistic, returns the missing part as nil.
func (p *Postgres) ReadPatternChartEvidence(ctx context.Context, market, tf, symbol, kind, direction string) (board.PatternChartEvidence, error) {
	ctx, cancel := context.WithTimeout(ctx, patternScreenerTimeout)
	defer cancel()
	var evidence board.PatternChartEvidence
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return evidence, err
	}
	defer tx.Rollback(ctx)
	var run board.PatternRunInfo
	err = tx.QueryRow(ctx, patternLatestRunQuery, market, tf).Scan(
		&run.ID, &run.Market, &run.TF, &run.ComputedAt, &run.InputBasisAt, &run.DefinitionVersion,
	)
	if errors.Is(err, pgx.ErrNoRows) {
		return evidence, nil
	}
	if err != nil {
		return evidence, err
	}
	err = tx.QueryRow(ctx, patternChartEventQuery, market, tf, run.DefinitionVersion, symbol, kind, direction).Scan(
		&evidence.StopTight, &evidence.StopWide,
	)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return evidence, err
	}
	var stat board.PatternStat
	err = tx.QueryRow(ctx, patternChartStatQuery, run.ID, kind, direction).Scan(
		&stat.Kind, &stat.Direction, &stat.SampleCount,
		&stat.TargetBeforeTightStopRate, &stat.TargetBeforeWideStopRate,
		&stat.ExpectancyRTight, &stat.ExpectancyRWide,
		&stat.MedianPlannedRRTight, &stat.MedianPlannedRRWide, &stat.CostBps,
	)
	if err == nil {
		evidence.Stat = &stat
	} else if !errors.Is(err, pgx.ErrNoRows) {
		return evidence, err
	}
	if err := tx.Commit(ctx); err != nil {
		return evidence, err
	}
	return evidence, nil
}
