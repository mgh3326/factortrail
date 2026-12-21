package boarddata

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/getbars"
)

// The retro/v1 get_bars direct read: the same tables and columns as the AT
// reader, read-only in one REPEATABLE READ snapshot with an 8s statement
// timeout.

const getBarsKRDailyQuery = `
	SELECT time, venue, open::text, high::text, low::text, close::text, volume::text, source
	FROM public.kr_candles_1d
	WHERE symbol = $1 AND time >= $2 AND time < $3
	ORDER BY symbol, time, venue LIMIT $4`

const getBarsUSDailyQuery = `
	SELECT time, exchange, open::text, high::text, low::text, close::text, volume::text, source
	FROM public.us_candles_1d
	WHERE symbol = $1 AND time >= $2 AND time < $3
	ORDER BY symbol, time, exchange LIMIT $4`

const getBarsCryptoDailyQuery = `
	SELECT c.time, i.venue, c.open::text, c.high::text, c.low::text, c.close::text,
	       c.base_volume::text, c.source
	FROM public.crypto_candles_1d AS c
	JOIN public.crypto_instruments AS i ON i.id = c.instrument_id
	WHERE i.venue_symbol = $1 AND c.time >= $2 AND c.time < $3 AND c.is_closed = TRUE
	ORDER BY i.venue_symbol, c.time, i.venue LIMIT $4`

const getBarsKRMinuteQuery = `
	SELECT b.time, b.venue, b.session_segment,
	       CASE WHEN r.revised_at IS NULL THEN b.source ELSE 'KIS' END,
	       COALESCE(r.open, b.open)::text, COALESCE(r.high, b.high)::text,
	       COALESCE(r.low, b.low)::text, COALESCE(r.close, b.close)::text,
	       COALESCE(r.volume, b.volume)::text,
	       CASE WHEN r.revised_at IS NULL THEN b.value ELSE r.value END::text,
	       b.retrieved_at, b.batch_id, r.revised_at,
	       CASE WHEN (b.time AT TIME ZONE 'Asia/Seoul')::time = TIME '15:30'
	            THEN r.close END::text
	FROM public.kr_candles_1m_evidence AS b
	LEFT JOIN research.kr_auction_minute_revisions AS r
	  ON (r.time_utc, r.symbol, r.venue) = (b.time, b.symbol, b.venue)
	WHERE b.symbol = $1 AND b.time >= $2 AND b.time < $3
	ORDER BY b.symbol, b.time, b.venue LIMIT $4`

const getBarsUSMinuteQuery = `
	SELECT time, exchange, session_segment, source, open::text, high::text,
	       low::text, close::text, volume::text, value::text, retrieved_at, batch_id
	FROM public.us_candles_1m_evidence
	WHERE symbol = $1 AND time >= $2 AND time < $3
	ORDER BY symbol, time, exchange LIMIT $4`

const getBarsCryptoMinuteQuery = `
	SELECT c.time, i.venue, c.source, c.open::text, c.high::text, c.low::text,
	       c.close::text, c.base_volume::text, c.source_event_at
	FROM public.crypto_candles_1m AS c
	JOIN public.crypto_instruments AS i ON i.id = c.instrument_id
	WHERE i.venue_symbol = $1 AND c.time >= $2 AND c.time < $3 AND c.is_closed = TRUE
	ORDER BY i.venue_symbol, c.time, i.venue LIMIT $4`

const getBarsKREarliestQuery = `
	SELECT MIN(time) FROM public.kr_candles_1m_evidence WHERE symbol = $1`

const getBarsUSEarliestQuery = `
	SELECT MIN(time) FROM public.us_candles_1m_evidence WHERE symbol = $1`

const getBarsCoverageQuery = `
	SELECT lower(segment), upper(segment)
	FROM unnest((
	  SELECT range_agg(tstzrange(k.covered_from, k.covered_until, '[)'))
	  FROM public.upbit_minute_collection_coverage AS k
	  WHERE k.market = $1 AND k.completed_at <= $4
	    AND k.covered_until > $2 AND k.covered_from < $3
	)) AS segments(segment)
	ORDER BY 1`

func getBarsReadError(err error) *getbars.ReadError {
	var pgErr *pgconn.PgError
	timeout := errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &pgErr) && pgErr.Code == "57014")
	return &getbars.ReadError{Timeout: timeout}
}

func getBarsSection[T any](ctx context.Context, tx pgx.Tx, read func(pgx.Tx) (T, error)) (T, *getbars.ReadError) {
	var zero T
	sub, err := tx.Begin(ctx)
	if err != nil {
		return zero, getBarsReadError(err)
	}
	value, err := read(sub)
	if err != nil {
		_ = sub.Rollback(ctx)
		return zero, getBarsReadError(err)
	}
	if err := sub.Commit(ctx); err != nil {
		return zero, getBarsReadError(err)
	}
	return value, nil
}

// ReadGetBars reads one get_bars group in a REPEATABLE READ READ ONLY
// snapshot. Each select group has its own savepoint, so one failed read is an
// unknown while the other groups still return their data.
func (p *Postgres) ReadGetBars(ctx context.Context, q getbars.StoreQuery) (getbars.StoreData, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return getbars.StoreData{}, getBarsReadError(err)
	}
	defer tx.Rollback(ctx)
	var ignored string
	if err := tx.QueryRow(ctx, "SELECT set_config('statement_timeout', '8000', true)").Scan(&ignored); err != nil {
		return getbars.StoreData{}, getBarsReadError(err)
	}
	out := getbars.StoreData{}
	if q.TF == "1d" {
		out.Daily, out.DailyErr = getBarsSection(ctx, tx, func(t pgx.Tx) ([]getbars.DailyBar, error) {
			return readGetBarsDaily(ctx, t, q)
		})
		return out, nil
	}
	out.Minutes, out.MinutesErr = getBarsSection(ctx, tx, func(t pgx.Tx) ([]getbars.MinuteBar, error) {
		return readGetBarsMinutes(ctx, t, q)
	})
	if out.MinutesErr != nil {
		return out, nil
	}
	if q.NeedEarliest {
		out.Earliest, out.EarliestErr = getBarsSection(ctx, tx, func(t pgx.Tx) (*time.Time, error) {
			return readGetBarsEarliest(ctx, t, q.Market, q.Symbol)
		})
	}
	if q.NeedCoverage {
		out.Coverage, out.CoverageErr = getBarsSection(ctx, tx, func(t pgx.Tx) ([]getbars.CoverageRange, error) {
			return readGetBarsCoverage(ctx, t, q)
		})
	}
	return out, nil
}

func readGetBarsDaily(ctx context.Context, tx pgx.Tx, q getbars.StoreQuery) ([]getbars.DailyBar, error) {
	query := map[string]string{
		"kr":     getBarsKRDailyQuery,
		"us":     getBarsUSDailyQuery,
		"crypto": getBarsCryptoDailyQuery,
	}[q.Market]
	if query == "" {
		return nil, errors.New("unsupported market")
	}
	rows, err := tx.Query(ctx, query, q.Symbol, q.From, q.Until, q.Cap)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]getbars.DailyBar, 0)
	for rows.Next() {
		var bar getbars.DailyBar
		var venue, open, high, low, closeAt, volume, source *string
		if err := rows.Scan(&bar.Time, &venue, &open, &high, &low, &closeAt, &volume, &source); err != nil {
			return nil, err
		}
		bar.Venue, bar.Open, bar.High, bar.Low, bar.Close, bar.Volume, bar.Source =
			venue, open, high, low, closeAt, volume, source
		out = append(out, bar)
	}
	return out, rows.Err()
}

func readGetBarsMinutes(ctx context.Context, tx pgx.Tx, q getbars.StoreQuery) ([]getbars.MinuteBar, error) {
	switch q.Market {
	case "kr":
		return readGetBarsKRMinutes(ctx, tx, q)
	case "us":
		return readGetBarsUSMinutes(ctx, tx, q)
	case "crypto":
		return readGetBarsCryptoMinutes(ctx, tx, q)
	default:
		return nil, errors.New("unsupported market")
	}
}

func readGetBarsKRMinutes(ctx context.Context, tx pgx.Tx, q getbars.StoreQuery) ([]getbars.MinuteBar, error) {
	rows, err := tx.Query(ctx, getBarsKRMinuteQuery, q.Symbol, q.From, q.Until, q.Cap)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]getbars.MinuteBar, 0)
	for rows.Next() {
		var bar getbars.MinuteBar
		var venue, segment, source, open, high, low, closeAt, volume, value *string
		var retrievedAt, revisedAt *time.Time
		var batchID, krxOfficialClose *string
		if err := rows.Scan(&bar.Time, &venue, &segment, &source, &open, &high, &low, &closeAt,
			&volume, &value, &retrievedAt, &batchID, &revisedAt, &krxOfficialClose); err != nil {
			return nil, err
		}
		bar.Venue, bar.SessionSegment, bar.Source = venue, segment, source
		bar.Open, bar.High, bar.Low, bar.Close = open, high, low, closeAt
		bar.Volume, bar.Value = volume, value
		bar.RetrievedAt, bar.BatchID, bar.RevisedAt = retrievedAt, batchID, revisedAt
		bar.KrxOfficialClose = krxOfficialClose
		out = append(out, bar)
	}
	return out, rows.Err()
}

func readGetBarsUSMinutes(ctx context.Context, tx pgx.Tx, q getbars.StoreQuery) ([]getbars.MinuteBar, error) {
	rows, err := tx.Query(ctx, getBarsUSMinuteQuery, q.Symbol, q.From, q.Until, q.Cap)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]getbars.MinuteBar, 0)
	for rows.Next() {
		var bar getbars.MinuteBar
		var venue, segment, source, open, high, low, closeAt, volume, value *string
		var retrievedAt *time.Time
		var batchID *string
		if err := rows.Scan(&bar.Time, &venue, &segment, &source, &open, &high, &low, &closeAt,
			&volume, &value, &retrievedAt, &batchID); err != nil {
			return nil, err
		}
		bar.Venue, bar.SessionSegment, bar.Source = venue, segment, source
		bar.Open, bar.High, bar.Low, bar.Close = open, high, low, closeAt
		bar.Volume, bar.Value = volume, value
		bar.RetrievedAt, bar.BatchID = retrievedAt, batchID
		out = append(out, bar)
	}
	return out, rows.Err()
}

func readGetBarsCryptoMinutes(ctx context.Context, tx pgx.Tx, q getbars.StoreQuery) ([]getbars.MinuteBar, error) {
	rows, err := tx.Query(ctx, getBarsCryptoMinuteQuery, q.Symbol, q.From, q.Until, q.Cap)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]getbars.MinuteBar, 0)
	for rows.Next() {
		var bar getbars.MinuteBar
		var venue, source, open, high, low, closeAt, volume *string
		var sourceEventAt *time.Time
		if err := rows.Scan(&bar.Time, &venue, &source, &open, &high, &low, &closeAt,
			&volume, &sourceEventAt); err != nil {
			return nil, err
		}
		bar.Venue, bar.Source = venue, source
		bar.Open, bar.High, bar.Low, bar.Close = open, high, low, closeAt
		bar.Volume, bar.SourceEventAt = volume, sourceEventAt
		out = append(out, bar)
	}
	return out, rows.Err()
}

func readGetBarsEarliest(ctx context.Context, tx pgx.Tx, market, symbol string) (*time.Time, error) {
	query := map[string]string{"kr": getBarsKREarliestQuery, "us": getBarsUSEarliestQuery}[market]
	if query == "" {
		return nil, errors.New("unsupported market")
	}
	var earliest *time.Time
	if err := tx.QueryRow(ctx, query, symbol).Scan(&earliest); err != nil {
		return nil, err
	}
	return earliest, nil
}

func readGetBarsCoverage(ctx context.Context, tx pgx.Tx, q getbars.StoreQuery) ([]getbars.CoverageRange, error) {
	rows, err := tx.Query(ctx, getBarsCoverageQuery, q.Symbol, q.From, q.Until, q.AsOf)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]getbars.CoverageRange, 0)
	for rows.Next() {
		var span getbars.CoverageRange
		if err := rows.Scan(&span.From, &span.Until); err != nil {
			return nil, err
		}
		out = append(out, span)
	}
	return out, rows.Err()
}

// CheckGetBars is the bounded read-only readiness probe for retro DB mode:
// connectivity plus every query shape get_bars uses, under the configured role.
func (p *Postgres) CheckGetBars(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	from := time.Unix(0, 0).UTC()
	until := from.Add(time.Hour)
	for _, market := range []string{"kr", "us", "crypto"} {
		daily := getbars.StoreQuery{Market: market, Symbol: "__probe__", TF: "1d", From: from, Until: until, Cap: 1}
		if _, err := readGetBarsDaily(ctx, tx, daily); err != nil {
			return err
		}
		minute := getbars.StoreQuery{Market: market, Symbol: "__probe__", TF: "1m", From: from, Until: until, Cap: 1}
		if _, err := readGetBarsMinutes(ctx, tx, minute); err != nil {
			return err
		}
	}
	for _, market := range []string{"kr", "us"} {
		if _, err := readGetBarsEarliest(ctx, tx, market, "__probe__"); err != nil {
			return err
		}
	}
	if _, err := readGetBarsCoverage(ctx, tx, getbars.StoreQuery{Symbol: "__probe__", From: from, Until: until, AsOf: until}); err != nil {
		return err
	}
	return nil
}

// CheckGetBarsCutoff verifies the KR/US minute evidence query shapes the
// board's automatic cutoff path needs, including the KR revision join.
func (p *Postgres) CheckGetBarsCutoff(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	from := time.Unix(0, 0).UTC()
	until := from.Add(time.Hour)
	for _, market := range []string{"kr", "us"} {
		q := getbars.StoreQuery{Market: market, Symbol: "__probe__", TF: "1m", From: from, Until: until, Cap: 1}
		if _, err := readGetBarsMinutes(ctx, tx, q); err != nil {
			return err
		}
	}
	return nil
}
