package boarddata

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

// The pattern universe reads active rows from the symbol universe and, for
// each one, only its twenty newest stored daily bars. The LATERAL read uses
// the per-symbol time index instead of scanning the daily hypertable.
const krPatternUniverseQuery = `
	SELECT u.symbol, u.name, COALESCE(x.avg_value::text, ''), x.bars
	FROM public.kr_symbol_universe AS u
	CROSS JOIN LATERAL (
	  SELECT AVG(v.value) AS avg_value, COUNT(*)::int AS bars
	  FROM (
	    SELECT c.value
	    FROM public.kr_candles_1d AS c
	    WHERE c.symbol = u.symbol AND c.venue = 'KRX'
	    ORDER BY c.time DESC
	    LIMIT 20
	  ) AS v
	) AS x
	WHERE u.is_active IS TRUE
	ORDER BY u.symbol`

const usPatternUniverseQuery = `
	SELECT u.symbol, COALESCE(NULLIF(u.name_kr, ''), NULLIF(u.name_en, ''), ''),
	       COALESCE(x.avg_value::text, ''), x.bars
	FROM public.us_symbol_universe AS u
	CROSS JOIN LATERAL (
	  SELECT AVG(v.value) AS avg_value, COUNT(*)::int AS bars
	  FROM (
	    SELECT c.value
	    FROM public.us_candles_1d AS c
	    WHERE c.symbol = u.symbol AND c.exchange = u.exchange
	    ORDER BY c.time DESC
	    LIMIT 20
	  ) AS v
	) AS x
	WHERE u.is_active IS TRUE AND u.is_common_stock IS TRUE
	ORDER BY u.symbol`

// Keep the longer batch budgets local to one read on the shared board pool.
func (p *Postgres) readPattern(ctx context.Context, timeout time.Duration, read func(pgx.Tx) error) error {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, fmt.Sprintf("SET LOCAL statement_timeout = %d", timeout.Milliseconds())); err != nil {
		return err
	}
	if err := read(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ReadPatternUniverse reads the active KR or US stock universe inputs for the
// pattern list. It is a fixed schema-qualified SELECT through the board's
// read-only role; no write or dynamic table name is possible.
func (p *Postgres) ReadPatternUniverse(ctx context.Context, market string) ([]board.PatternUniverseRow, error) {
	query := map[string]string{"kr": krPatternUniverseQuery, "us": usPatternUniverseQuery}[market]
	if query == "" {
		return nil, errors.New("unsupported pattern universe market")
	}
	readCtx, cancel := context.WithTimeout(ctx, 2*operationTimeout)
	defer cancel()
	var result []board.PatternUniverseRow
	err := p.readPattern(readCtx, 3500*time.Millisecond, func(tx pgx.Tx) error {
		rows, err := tx.Query(readCtx, query)
		if err != nil {
			return err
		}
		result, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (board.PatternUniverseRow, error) {
			var out board.PatternUniverseRow
			err := row.Scan(&out.Symbol, &out.Name, &out.AverageValue, &out.Bars)
			return out, err
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// ReadPatternDaily reuses the chart's stored daily SELECT for every selected
// symbol in one query. The lateral join can use the same per-symbol indexes.
func (p *Postgres) ReadPatternDaily(ctx context.Context, q chartseries.Request, symbols []string) (map[string][]chartseries.Bar, error) {
	daily := map[string]string{"kr": krChartDailyQuery, "us": usChartDailyQuery}[q.Market]
	if daily == "" || q.TF != "1d" {
		return nil, errors.New("unsupported pattern daily market or timeframe")
	}
	query := "SELECT u.symbol, b.* FROM unnest($1::text[]) AS u(symbol) CROSS JOIN LATERAL (" +
		strings.ReplaceAll(daily, "$1", "u.symbol") + ") AS b"
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	bySymbol := make(map[string][]chartseries.Row, len(symbols))
	err := p.readPattern(ctx, 19*time.Second, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, query, symbols, q.From, q.Until)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var symbol string
			bar, err := scanChartRow(rows, &symbol)
			if err != nil {
				return err
			}
			bySymbol[symbol] = append(bySymbol[symbol], bar)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	result := make(map[string][]chartseries.Bar, len(bySymbol))
	for symbol, bars := range bySymbol {
		result[symbol] = chartseries.Daily(q, bars)
	}
	return result, nil
}
