package boarddata

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

const chartMinuteLimit = 60000

const krChartMinuteBase = `
	SELECT b.time, b.venue, b.session_segment, b.source,
	       b.open::text, b.high::text, b.low::text, b.close::text, b.volume::text, b.value::text
	FROM public.kr_candles_1m_evidence b
	WHERE b.symbol = $1 AND b.time >= $2 AND b.time < $3
	ORDER BY b.time, b.venue LIMIT 60000`

const krChartMinuteRevised = `
	SELECT b.time, b.venue, b.session_segment,
	       CASE WHEN r.revised_at IS NULL THEN b.source ELSE 'KIS' END,
	       COALESCE(r.open, b.open)::text, COALESCE(r.high, b.high)::text,
	       COALESCE(r.low, b.low)::text, COALESCE(r.close, b.close)::text,
	       COALESCE(r.volume, b.volume)::text,
	       CASE WHEN r.revised_at IS NULL THEN b.value ELSE r.value END::text
	FROM public.kr_candles_1m_evidence b
	LEFT JOIN research.kr_auction_minute_revisions r ON (r.time_utc, r.symbol, r.venue) = (b.time, b.symbol, b.venue)
	WHERE b.symbol = $1 AND b.time >= $2 AND b.time < $3
	ORDER BY b.time, b.venue LIMIT 60000`

const usChartMinuteQuery = `
	SELECT time, exchange, session_segment, source, open::text, high::text, low::text, close::text,
	       volume::text, value::text
	FROM public.us_candles_1m_evidence
	WHERE symbol = $1 AND time >= $2 AND time < $3
	ORDER BY time, exchange LIMIT 60000`

const cryptoChartMinuteQuery = `
	SELECT c.time, i.venue, NULL, c.source, c.open::text, c.high::text, c.low::text, c.close::text,
	       c.base_volume::text, NULL
	FROM public.crypto_candles_1m c JOIN public.crypto_instruments i ON i.id = c.instrument_id
	WHERE i.venue_symbol = $1 AND c.time >= $2 AND c.time < $3 AND i.venue = 'upbit' AND c.is_closed
	ORDER BY c.time LIMIT 60000`

// The Binance spot websocket and REST writers stamp these sources. Futures
// use separate tags, and the board grant does not include instrument product.
const binanceSpotMinuteSources = "'binance_sdk_ws', 'binance_rest_1m'"
const binanceSpotDailySource = "'binance_rest_1d'"

const binanceChartMinuteQuery = `
	SELECT c.time, i.venue, NULL, c.source, c.open::text, c.high::text, c.low::text, c.close::text,
	       c.base_volume::text, NULL
	FROM public.crypto_candles_1m c JOIN public.crypto_instruments i ON i.id = c.instrument_id
	WHERE i.venue_symbol = $1 AND c.time >= $2 AND c.time < $3 AND i.venue = 'binance' AND c.source IN (` + binanceSpotMinuteSources + `) AND c.is_closed
	ORDER BY c.time LIMIT 60000`

const chartCryptoCoverageQuery = `
	SELECT covered_from, covered_until
	FROM public.upbit_minute_collection_coverage
	WHERE market = $1 AND covered_from < $3 AND covered_until > $2 AND completed_at <= $4`

// Use the complete official KRX candle when one exists, and keep stored
// broker data for other venues and for dates without a usable official row.
const krChartDailyQuery = `
	WITH stored AS (
	  SELECT time, venue, open, high, low, close, volume, source
	  FROM public.kr_candles_1d WHERE symbol = $1 AND time >= $2 AND time < $3
	), official AS (
	  SELECT session_date, session_date::timestamp AT TIME ZONE 'Asia/Seoul' AS time,
	         open_price, high_price, low_price, close_price, volume, source
	  FROM public.krx_official_daily
	  WHERE symbol = $1 AND session_date >= (($2::timestamptz) AT TIME ZONE 'Asia/Seoul')::date
	    AND session_date <= (($3::timestamptz) AT TIME ZONE 'Asia/Seoul')::date
	    AND open_price IS NOT NULL AND high_price IS NOT NULL AND low_price IS NOT NULL AND close_price IS NOT NULL
	), reconciled AS (
	  SELECT time, 'KRX' AS venue, source, open_price AS open, high_price AS high,
	         low_price AS low, close_price AS close, volume
	  FROM official WHERE time >= $2 AND time < $3
	  UNION ALL
	  SELECT s.time, s.venue, s.source, s.open, s.high, s.low, s.close, s.volume
	  FROM stored s WHERE s.venue <> 'KRX' OR NOT EXISTS (
	    SELECT 1 FROM official o WHERE o.session_date = (s.time AT TIME ZONE 'Asia/Seoul')::date
	  )
	)
	SELECT time, venue, NULL, source, open::text, high::text, low::text, close::text, volume::text, NULL
	FROM reconciled ORDER BY time, venue`

const usChartDailyQuery = `
	SELECT time, exchange, NULL, source, open::text, high::text, low::text, close::text, volume::text, NULL
	FROM public.us_candles_1d
	WHERE symbol = $1 AND time >= $2 AND time < $3 ORDER BY time, exchange`

const cryptoChartDailyQuery = `
	SELECT c.time, i.venue, NULL, c.source, c.open::text, c.high::text, c.low::text, c.close::text, c.base_volume::text, NULL
	FROM public.crypto_candles_1d c JOIN public.crypto_instruments i ON i.id = c.instrument_id
	WHERE i.venue_symbol = $1 AND c.time >= $2 AND c.time < $3 AND i.venue = 'upbit' AND c.is_closed
	ORDER BY c.time`

const binanceChartDailyQuery = `
	SELECT c.time, i.venue, NULL, c.source, c.open::text, c.high::text, c.low::text, c.close::text,
	       c.base_volume::text, NULL
	FROM public.crypto_candles_1d c JOIN public.crypto_instruments i ON i.id = c.instrument_id
	WHERE i.venue_symbol = $1 AND c.time >= $2 AND c.time < $3 AND i.venue = 'binance' AND c.source = ` + binanceSpotDailySource + ` AND c.is_closed
	ORDER BY c.time`

type chartQuerier interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func chartRows(ctx context.Context, db chartQuerier, query string, q chartseries.Request) ([]chartseries.Row, error) {
	rows, err := db.Query(ctx, query, q.Symbol, q.From, q.Until)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (chartseries.Row, error) {
		return scanChartRow(row)
	})
}

func scanChartRow(row pgx.CollectableRow, prefix ...any) (chartseries.Row, error) {
	var r chartseries.Row
	var venue, segment, source, open, high, low, close, volume, value *string
	err := row.Scan(append(prefix, &r.At, &venue, &segment, &source, &open, &high, &low, &close, &volume, &value)...)
	r.Venue, r.Segment, r.Source = stringValue(venue), stringValue(segment), stringValue(source)
	r.Open, r.High, r.Low, r.Close = stringValue(open), stringValue(high), stringValue(low), stringValue(close)
	r.Volume, r.Value = stringValue(volume), stringValue(value)
	return r, err
}

func stringValue(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func chartGrantMissing(err error) bool {
	var dbErr *pgconn.PgError
	return errors.As(err, &dbErr) && dbErr.Code == "42501"
}

func (p *Postgres) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	out, err := p.readChart(ctx, q)
	if chartGrantMissing(err) {
		reason := "stored_unavailable"
		if q.Market == "crypto" && q.TF == "1d" {
			reason = "daily_unavailable"
		}
		return chartseries.Result{Source: chartseries.Database, Reasons: []string{reason}}, nil
	}
	if q.CompleteOnly {
		out.Bars = slices.DeleteFunc(out.Bars, func(b chartseries.Bar) bool { return !b.Complete })
	}
	return out, err
}

func (p *Postgres) readChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	out := chartseries.Result{Source: chartseries.Database}
	binance := q.Market == "binance"
	if binance {
		q.Market = "crypto"
	}
	if q.TF == "1d" {
		query := map[string]string{"kr": krChartDailyQuery, "us": usChartDailyQuery, "crypto": cryptoChartDailyQuery}[q.Market]
		if binance {
			query = binanceChartDailyQuery
		}
		if query == "" {
			return out, errors.New("unsupported chart market")
		}
		rows, err := chartRows(ctx, p.pool, query, q)
		if err == nil {
			out.Bars = chartseries.Daily(q, rows)
		}
		return out, err
	}
	switch {
	case q.TF == "15m" || q.TF == "1h" || q.TF == "4h":
	case q.TF == "12h" && q.Market == "crypto" && !binance:
	default:
		return out, errors.New("unsupported chart timeframe")
	}
	// Load through the end of the last possible bucket. A KST date boundary
	// can fall inside a US session-aligned hour.
	load := q
	load.Until = q.Until.Add(storedChartStep(q.TF))
	if binance {
		rows, err := chartRows(ctx, p.pool, binanceChartMinuteQuery, load)
		if err == nil {
			out = aggregateStored(q, out, rows)
		}
		return out, err
	}
	switch q.Market {
	case "kr":
		rows, err := chartRows(ctx, p.pool, krChartMinuteRevised, load)
		if chartGrantMissing(err) {
			out.Reasons = append(out.Reasons, "revisions_unavailable")
			rows, err = chartRows(ctx, p.pool, krChartMinuteBase, load)
		}
		if err == nil {
			out = aggregateStored(q, out, rows)
		}
		return out, err
	case "us":
		rows, err := chartRows(ctx, p.pool, usChartMinuteQuery, load)
		if err == nil {
			out = aggregateStored(q, out, rows)
		}
		return out, err
	case "crypto":
		return p.readUpbitChart(ctx, q, load, out)
	default:
		return out, errors.New("unsupported chart market")
	}
}

// Intraday buckets follow the session grid; 12h bars are folded from 1h bars.
func storedChartStep(tf string) time.Duration {
	switch tf {
	case "15m":
		return 15 * time.Minute
	case "4h":
		return 4 * time.Hour
	default:
		return time.Hour
	}
}

// minuteCutoff is the last loaded minute when the minute read hit its row
// limit; evidence after it was never loaded.
func minuteCutoff(rows []chartseries.Row) time.Time {
	if len(rows) >= chartMinuteLimit {
		return rows[len(rows)-1].At
	}
	return time.Time{}
}

func aggregateStored(q chartseries.Request, out chartseries.Result, rows []chartseries.Row) chartseries.Result {
	cutoff := minuteCutoff(rows)
	if !cutoff.IsZero() {
		out.Reasons = append(out.Reasons, "incomplete_evidence")
	}
	bars, unaligned := chartseries.Aggregate(q, rows, storedChartStep(q.TF), nil, cutoff)
	if unaligned > 0 {
		out.Reasons = append(out.Reasons, "unsupported")
	}
	out.Bars = bars
	return out
}

// foldStored turns stored 1h bars into 12h bars when 12h was asked for. It
// runs after collection coverage has said which hours are complete.
func foldStored(q chartseries.Request, out chartseries.Result, spans []chartseries.Span, loadedUntil time.Time) chartseries.Result {
	if q.TF == "12h" {
		out.Bars = chartseries.FoldCompleteHours(q, out.Bars, spans, loadedUntil)
	}
	return out
}

func (p *Postgres) readUpbitChart(ctx context.Context, q, load chartseries.Request, out chartseries.Result) (chartseries.Result, error) {
	tx, err := p.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return out, err
	}
	defer tx.Rollback(ctx)
	return readUpbitChartRows(ctx, tx, q, load, out)
}

// upbitNeedsCoverage reports whether the read must load collection coverage:
// an incomplete bar, a gap between consecutive bars, or for a 12h request a
// UTC 12h window in range that holds a bar and misses one of its twelve hours.
func upbitNeedsCoverage(q chartseries.Request, bars []chartseries.Bar) bool {
	if slices.ContainsFunc(bars, func(b chartseries.Bar) bool { return !b.Complete }) {
		return true
	}
	for i := 1; i < len(bars); i++ {
		previous, bar := bars[i-1], bars[i]
		if previous.Venue == "upbit" && bar.Venue == previous.Venue && bar.Segment == previous.Segment &&
			!previous.EndsSeries && bar.At.After(previous.End) {
			return true
		}
	}
	if q.TF != "12h" {
		return false
	}
	type windowKey struct {
		venue, segment string
		start          time.Time
	}
	windows := map[windowKey]map[time.Time]bool{}
	for _, b := range bars {
		if b.At.Minute() != 0 || b.At.Second() != 0 || b.At.Nanosecond() != 0 {
			continue
		}
		start := b.At.UTC().Truncate(12 * time.Hour)
		if start.Before(q.From) || !start.Before(q.Until) || start.Add(12*time.Hour).After(q.AsOf) {
			continue
		}
		key := windowKey{b.Venue, b.Segment, start}
		if windows[key] == nil {
			windows[key] = map[time.Time]bool{}
		}
		windows[key][b.At.UTC()] = true
	}
	for _, seen := range windows {
		if len(seen) < 12 {
			return true
		}
	}
	return false
}

func readUpbitChartRows(ctx context.Context, db chartQuerier, q, load chartseries.Request, out chartseries.Result) (chartseries.Result, error) {
	rows, err := chartRows(ctx, db, cryptoChartMinuteQuery, load)
	if err != nil {
		return out, err
	}
	out = aggregateStored(q, out, rows)
	var spans []chartseries.Span
	if upbitNeedsCoverage(q, out.Bars) {
		spans, err = chartCoverage(ctx, db, load)
		if err != nil {
			// The candle rows already loaded are safe to show as partial when
			// coverage cannot be read, including before hk 8910 is applied.
			out.Reasons = append(out.Reasons, "coverage_unavailable")
			spans = nil
		} else {
			chartseries.ApplyUpbitCoverage(out.Bars, spans)
		}
	}
	out = foldStored(q, out, spans, minuteCutoff(rows))
	if q.CompleteOnly {
		before := len(out.Bars)
		out.Bars = slices.DeleteFunc(out.Bars, func(b chartseries.Bar) bool { return !b.Complete })
		if len(out.Bars) != before && len(spans) != 0 {
			// Dropping an incomplete bar changes which earlier bar is the
			// neighbour of the next gap proof; recompute against survivors.
			chartseries.ApplyUpbitCoverage(out.Bars, spans)
		}
	}
	return out, nil
}

func chartCoverage(ctx context.Context, db chartQuerier, q chartseries.Request) ([]chartseries.Span, error) {
	rows, err := db.Query(ctx, chartCryptoCoverageQuery, q.Symbol, q.From, q.Until, q.AsOf)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (chartseries.Span, error) {
		var s chartseries.Span
		err := row.Scan(&s.From, &s.Until)
		return s, err
	})
}
