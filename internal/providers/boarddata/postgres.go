package boarddata

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/markettime"
)

const operationTimeout = 2 * time.Second

// Postgres owns the board's read-only request and health-check pools.
// Add schema-qualified, fixed queries here as board data sources are introduced.
type Postgres struct {
	pool      *pgxpool.Pool
	probePool *pgxpool.Pool
	// calendar resolves XKRX regular sessions through the AT exchange
	// calendar. Nil keeps the stored-dates fallback: the newest weekday
	// with a KRX row in any stored table.
	calendar SessionCalendar
}

// SetSessionCalendar pins the previous-session search to the AT/XKRX
// calendar first. It is a setter so tests and the no-upstream path keep the
// stored-dates fallback without changing OpenPostgres.
func (p *Postgres) SetSessionCalendar(c SessionCalendar) {
	if c == nil {
		p.calendar = nil
		return
	}
	if mc, ok := c.(*memoCalendar); ok {
		p.calendar = mc
		return
	}
	p.calendar = newMemoCalendar(c)
}

func OpenPostgres(ctx context.Context, dsn string) (*Postgres, error) {
	cfg, err := postgresConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("board PostgreSQL pool could not be created")
	}
	probeCfg := cfg.Copy()
	probeCfg.MaxConns = 2
	probeCfg.MaxConnIdleTime = time.Minute
	probePool, err := pgxpool.NewWithConfig(ctx, probeCfg)
	if err != nil {
		pool.Close()
		return nil, errors.New("board PostgreSQL pool could not be created")
	}
	return &Postgres{pool: pool, probePool: probePool}, nil
}

func postgresConfig(dsn string) (*pgxpool.Config, error) {
	invalid := errors.New("FACTORTRAIL_BOARD_POSTGRES_DSN must be a PostgreSQL URL with an explicit user, host and database")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || u.User == nil || u.User.Username() == "" || strings.Trim(u.Path, "/") == "" || u.Fragment != "" {
		return nil, invalid
	}
	// Avoid alternate connection targets or startup options in the URL query.
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, invalid
	}
	for key := range query {
		switch key {
		case "sslmode", "sslrootcert", "sslcert", "sslkey":
		default:
			return nil, invalid
		}
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, invalid
	}
	cfg.ConnConfig.RuntimeParams = map[string]string{
		"default_transaction_read_only": "on",
		"statement_timeout":             "1500",
		"search_path":                   "pg_catalog",
	}
	cfg.ConnConfig.ConnectTimeout = operationTimeout
	cfg.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	cfg.MaxConns = 4
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	return cfg, nil
}

func (p *Postgres) Close() {
	p.probePool.Close()
	p.pool.Close()
}

// Pool exposes the board-owned read pool to other read-only board providers.
func (p *Postgres) Pool() *pgxpool.Pool { return p.pool }

func (p *Postgres) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var result int
	if err := p.probePool.QueryRow(ctx, "SELECT 1").Scan(&result); err != nil || result != 1 {
		return errors.New("board PostgreSQL unavailable")
	}
	return nil
}

// CheckMockReads verifies the runtime login can select the mock reader projections.
func (p *Postgres) CheckMockReads(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	conn, err := p.probePool.Acquire(ctx)
	if err != nil {
		return errors.New("mock read probe could not acquire a connection")
	}
	defer conn.Release()
	return checkMockReads(ctx, conn.QueryRow, conn.Exec)
}

func checkMockReads(ctx context.Context, queryRow func(context.Context, string, ...any) pgx.Row, exec func(context.Context, string, ...any) (pgconn.CommandTag, error)) error {
	var usage bool
	if err := queryRow(ctx, "SELECT pg_catalog.has_schema_privilege('review', 'USAGE')").Scan(&usage); err != nil {
		return errors.New("review: schema USAGE probe failed")
	}
	if !usage {
		return errors.New("review: schema_usage_denied")
	}

	var failures []error
	for _, source := range []struct{ table, columns string }{
		{orderTable, orderColumns},
		{candidateTable, candidateColumns},
	} {
		probe := func(columns string) error {
			_, err := exec(ctx, "SELECT "+columns+" FROM "+source.table+" LIMIT 0")
			return err
		}
		err := probe(source.columns)
		if err == nil {
			continue
		}
		table, _, _ := strings.Cut(source.table, " ")
		var denied []string
		columns := strings.Split(source.columns, ",")
		if insufficientPrivilege(err) {
			// PostgreSQL can report the table alone when any projected column is denied.
			for _, expression := range columns {
				expression = strings.TrimSpace(expression)
				if err := probe(expression); insufficientPrivilege(err) {
					column, _, _ := strings.Cut(expression, "::")
					_, column, _ = strings.Cut(column, ".")
					denied = append(denied, column)
				}
				if ctx.Err() != nil {
					break
				}
			}
		}
		switch {
		case len(denied) == 0 || ctx.Err() != nil:
			failures = append(failures, fmt.Errorf("%s: mock read probe failed", table))
		case len(denied) == len(columns):
			// A table-level SELECT grant would allow every projected column.
			failures = append(failures, fmt.Errorf("%s: select_denied: table SELECT denied", table))
		default:
			failures = append(failures, fmt.Errorf("%s: select_denied: SELECT denied for %s", table, strings.Join(denied, ", ")))
		}
	}
	return errors.Join(failures...)
}

func insufficientPrivilege(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "42501"
}

// LatestStoredTimes reads only fixed, schema-qualified source timestamps. Each
// table is queried independently so a missing SELECT grant yields an unknown
// timestamp for that input without hiding rows the role can read.
func (p *Postgres) LatestStoredTimes(ctx context.Context, market, symbol string) map[string]time.Time {
	queries := map[string]string{
		"toss_investor_rankings": `SELECT MAX(s.first_received_at) FROM research.toss_investor_ranking_snapshots AS s JOIN research.toss_investor_ranking_rows AS r ON r.snapshot_id = s.id WHERE r.symbol = $1`,
		"event_direction":        `SELECT MAX(ingested_at) FROM public.toss_ai_signals WHERE symbol = $1`,
		"rsi_5m":                 `SELECT MAX(stored_at) FROM research.kr_rsi_5m WHERE symbol = $1`,
	}
	if market == "kr" {
		queries["sector_strength"] = `SELECT MAX(ingested_at) FROM public.kr_candles_1d WHERE symbol = $1`
	} else if market == "us" {
		queries["sector_strength"] = `SELECT MAX(ingested_at) FROM public.us_candles_1d WHERE symbol = $1`
	}
	if market != "kr" {
		delete(queries, "rsi_5m")
	}
	result := make(map[string]time.Time, len(queries))
	var mu sync.Mutex
	var wg sync.WaitGroup
	for key, query := range queries {
		key, query := key, query
		wg.Add(1)
		go func() {
			defer wg.Done()
			readCtx, cancel := context.WithTimeout(ctx, operationTimeout)
			defer cancel()
			var at *time.Time
			if err := p.pool.QueryRow(readCtx, query, symbol).Scan(&at); err == nil && at != nil && !at.IsZero() {
				mu.Lock()
				result[key] = *at
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	return result
}

// ReadSessionMinutes reads today's stored minute closes in one bounded query.
// Venue remains part of the result so KR's KRX and NTX series never mix.
func (p *Postgres) ReadSessionMinutes(ctx context.Context, market, symbol string, now time.Time) ([]board.MinuteBar, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var query string
	var sessionDate string
	switch market {
	case "kr":
		query = krSessionMinutesQuery
		sessionDate = now.In(markettime.KST).Format("2006-01-02")
	case "us":
		location, err := time.LoadLocation("America/New_York")
		if err != nil {
			return nil, errors.New("US session timezone unavailable")
		}
		query = usSessionMinutesQuery
		sessionDate = usSessionDate(now.In(location))
	default:
		return nil, errors.New("unsupported live RSI market")
	}
	rows, err := p.pool.Query(ctx, query, symbol, sessionDate)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	bars := make([]board.MinuteBar, 0, 400)
	for rows.Next() {
		var bar board.MinuteBar
		if err := rows.Scan(&bar.At, &bar.Venue, &bar.Session, &bar.Close, &bar.ReceivedAt); err != nil {
			return nil, err
		}
		bars = append(bars, bar)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return bars, nil
}

// ReadListingVenue resolves the exchange used in AT's venue-bound request key.
func (p *Postgres) ReadListingVenue(ctx context.Context, symbol string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var venue string
	if err := p.pool.QueryRow(ctx, usListingVenueQuery, symbol).Scan(&venue); err != nil {
		return "", err
	}
	return venue, nil
}

// The live RSI uses the values and receipt time the board could first have
// known, so it reads the first-receipt evidence view.
const krSessionMinutesQuery = `SELECT time AS time_utc, venue, session_segment, close::double precision, retrieved_at
	FROM public.kr_candles_1m_evidence
	WHERE symbol = $1 AND session_date_kst = $2
	ORDER BY venue, time`

// The live RSI uses the values and receipt time the board could first have
// known, so it reads the first-receipt evidence view; exchange maps to Venue.
const usSessionMinutesQuery = `SELECT time AS time_utc, exchange AS venue, session_segment, close::double precision, retrieved_at
	FROM public.us_candles_1m_evidence
	WHERE symbol = $1 AND session_date = $2
	ORDER BY exchange, time`

const usListingVenueQuery = `SELECT exchange FROM public.us_symbol_universe WHERE symbol = $1 AND is_active IS TRUE`

func usSessionDate(et time.Time) string {
	if et.Hour() >= 20 {
		et = et.AddDate(0, 0, 1)
	}
	return et.Format("2006-01-02")
}

// BinancePositioning reads fresh values known by each cutoff. Fresh settlement
// funding takes precedence over premium-index funding. The live slot (Unix
// epoch) can also fall back to the most recent stale observation.
func (p *Postgres) BinancePositioning(ctx context.Context, symbol string, opens, cutoffs []time.Time) ([]board.BinancePositioningPoint, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := p.pool.Query(ctx, `
SELECT s.bar_time, pick.metric, pick.value::text, pick.received, pick.first_available, pick.snapshot_at
FROM unnest($2::timestamptz[], $3::timestamptz[]) AS s(bar_time, cutoff)
CROSS JOIN LATERAL (
    SELECT DISTINCT ON (kind) metric, value, received, first_available, snapshot_at
    FROM (VALUES ('funding', 0, 'binance_settlement', 'funding_settlement_rate'),
                 ('funding', 1, 'binance', 'funding_rate'),
                 ('oi', 0, 'binance_usdm', 'open_interest')) AS src(kind, priority, provider, metric)
    CROSS JOIN LATERAL (
        SELECT i.value, i.snapshot_at, GREATEST(i.created_at, i.updated_at) AS received,
               i.raw_payload #>> '{timing,first_available_at}' AS first_available
        FROM public.crypto_insight_snapshots AS i
        WHERE i.symbol = $1 AND i.provider = src.provider AND i.metric = src.metric
          AND i.snapshot_at <= s.cutoff AND GREATEST(i.created_at, i.updated_at) <= s.cutoff
          AND i.value IS NOT NULL
        ORDER BY i.snapshot_at DESC
        LIMIT 1
    ) AS latest
    CROSS JOIN LATERAL (
        SELECT s.cutoff - latest.snapshot_at <=
               make_interval(secs => CASE WHEN src.kind = 'oi' THEN $5::double precision ELSE $4::double precision END) AS fresh
    ) AS age
    WHERE age.fresh OR s.bar_time = 'epoch'::timestamptz
    ORDER BY kind, age.fresh DESC, CASE WHEN NOT age.fresh THEN latest.snapshot_at END DESC, priority
) AS pick
ORDER BY s.bar_time, pick.metric`, symbol, opens, cutoffs, board.BinanceFundingMaxAge.Seconds(), board.BinanceOpenInterestMaxAge.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var points []board.BinancePositioningPoint
	for rows.Next() {
		var at time.Time
		var point board.BinancePositioningPoint
		var firstAvailable *string
		if err := rows.Scan(&at, &point.Metric, &point.Value, &point.Received, &firstAvailable, &point.Event); err != nil {
			return nil, err
		}
		// Canonical append-only rows record their provider receipt separately
		// from storage. Legacy rows have only the stored version timestamp.
		if firstAvailable != nil {
			received, err := time.Parse(time.RFC3339Nano, *firstAvailable)
			if err == nil && !received.After(point.Received) {
				point.Received = received
			}
		}
		point.BarTime = at.Unix()
		points = append(points, point)
	}
	return points, rows.Err()
}
