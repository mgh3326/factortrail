package boarddata

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const operationTimeout = 2 * time.Second

// Postgres owns the board's read-only pool. Add schema-qualified, fixed queries
// here as board data sources are introduced.
type Postgres struct {
	pool *pgxpool.Pool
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
	return &Postgres{pool: pool}, nil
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
	p.pool.Close()
}

func (p *Postgres) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var result int
	if err := p.pool.QueryRow(ctx, "SELECT 1").Scan(&result); err != nil || result != 1 {
		return errors.New("board PostgreSQL unavailable")
	}
	return nil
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
