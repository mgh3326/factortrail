package boarddata

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/board"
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
	rows, err := p.pool.Query(readCtx, query)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (board.PatternUniverseRow, error) {
		var out board.PatternUniverseRow
		err := row.Scan(&out.Symbol, &out.Name, &out.AverageValue, &out.Bars)
		return out, err
	})
}
