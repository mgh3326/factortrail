package predictions

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const operationTimeout = 5 * time.Second

// Store is the write pool of the factortrail schema. It is separate from the
// read-only board pool and holds no AT table access.
type Store struct {
	pool *pgxpool.Pool
}

// Open validates the DSN, builds the pool and does not connect until first use.
func Open(ctx context.Context, dsn string) (*Store, error) {
	cfg, err := poolConfig(dsn)
	if err != nil {
		return nil, err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, errors.New("predictions PostgreSQL pool could not be created")
	}
	return &Store{pool: pool}, nil
}

// Close releases the pool.
func (s *Store) Close() { s.pool.Close() }

// Check reports whether the database answers.
func (s *Store) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var one int
	if err := s.pool.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil || one != 1 {
		return errors.New("predictions PostgreSQL unavailable")
	}
	return nil
}

// poolConfig applies the same URL rules as the board DSN: a PostgreSQL URL
// with an explicit user, host and database, and only TLS settings in the
// query. Writes are allowed; every query is schema-qualified, so the session
// search_path is pg_catalog.
func poolConfig(dsn string) (*pgxpool.Config, error) {
	invalid := errors.New("FACTORTRAIL_PREDICTIONS_POSTGRES_DSN must be a PostgreSQL URL with an explicit user, host and database")
	u, err := url.Parse(dsn)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") ||
		u.Hostname() == "" || u.User == nil || u.User.Username() == "" || strings.Trim(u.Path, "/") == "" || u.Fragment != "" {
		return nil, invalid
	}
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
		"statement_timeout": "4000",
		"search_path":       "pg_catalog",
	}
	cfg.ConnConfig.ConnectTimeout = operationTimeout
	cfg.MaxConns = 4
	cfg.MinConns = 0
	cfg.MinIdleConns = 0
	return cfg, nil
}

// ValidateDSN reports whether dsn passes the pool's URL rules, without
// connecting.
func ValidateDSN(dsn string) error {
	_, err := poolConfig(dsn)
	return err
}

const insertSQL = `INSERT INTO factortrail.chart_predictions
	(mode, author, symbol, tf, cutoff_at, target_bar_open_at, kind, level, probability, invalidation, rationale, context)
	VALUES ($1::text, $2::text, $3::text, $4::text, $5::timestamptz, $6::timestamptz, $7::text,
		$8::text::numeric, $9::text::numeric, $10::text, $11::text, $12::text::jsonb)
	RETURNING ` + rowColumns

const rowColumns = `id, created_at, mode, author, symbol, tf, cutoff_at, target_bar_open_at, kind,
	level::text, probability::text, invalidation, rationale, context::text`

// Insert validates p, writes it and returns the stored row. created_at comes
// from the database clock. A constraint refusal is returned as *Rejected.
func (s *Store) Insert(ctx context.Context, p Prediction) (Row, error) {
	if err := p.Validate(); err != nil {
		return Row{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var cutoff *time.Time
	if !p.CutoffAt.IsZero() {
		c := p.CutoffAt.UTC()
		cutoff = &c
	}
	var contextText *string
	if len(p.Context) > 0 {
		c := string(p.Context)
		contextText = &c
	}
	// The database stamps created_at during INSERT. Keep live stock rows
	// private until that exact timestamp passes the session deadline.
	query := s.pool.QueryRow
	var tx pgx.Tx
	if p.liveStock() {
		var err error
		tx, err = s.pool.Begin(ctx)
		if err != nil {
			return Row{}, mapError(err)
		}
		defer tx.Rollback(ctx)
		query = tx.QueryRow
	}
	row, err := scanRow(query(ctx, insertSQL,
		p.Mode, p.Author, p.Symbol, p.TF, cutoff, p.TargetBarOpenAt.UTC(), p.Kind, p.Level, p.Probability,
		nullable(p.Invalidation), nullable(p.Rationale), contextText))
	if err != nil {
		return Row{}, mapError(err)
	}
	if tx != nil {
		if err := p.checkStockTiming(row.CreatedAt); err != nil {
			return Row{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return Row{}, mapError(err)
		}
	}
	return row, nil
}

func (p Prediction) liveStock() bool {
	return p.Mode == ModeLive && IsQuizStock(p.Symbol)
}

func (p Prediction) checkStockTiming(createdAt time.Time) error {
	if !createdAt.Before(p.stockClose()) {
		return &Rejected{Constraint: "chart_predictions_live_timing"}
	}
	return nil
}

const listSQL = `SELECT ` + rowColumns + `
	FROM factortrail.chart_predictions
	WHERE ($1::text IS NULL OR symbol = $1::text)
	  AND ($2::text IS NULL OR mode = $2::text)
	  AND ($3::text IS NULL OR author = $3::text)
	  AND ($4::timestamptz IS NULL OR created_at >= $4::timestamptz)
	  AND ($5::timestamptz IS NULL OR created_at < $5::timestamptz)
	ORDER BY created_at DESC, id DESC
	LIMIT $6::int`

// List returns rows newest first.
func (s *Store) List(ctx context.Context, f Filter) ([]Row, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listSQL, nullable(f.Symbol), nullable(f.Mode), nullable(f.Author), f.From, f.To, limit)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := []Row{}
	for rows.Next() {
		row, err := scanRow(rows)
		if err != nil {
			return nil, mapError(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return out, nil
}

func nullable(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

func scanRow(r pgx.Row) (Row, error) {
	var row Row
	var contextText *string
	err := r.Scan(&row.ID, &row.CreatedAt, &row.Mode, &row.Author, &row.Symbol, &row.TF, &row.CutoffAt, &row.TargetBarOpenAt,
		&row.Kind, &row.Level, &row.Probability, &row.Invalidation, &row.Rationale, &contextText)
	if err != nil {
		return Row{}, err
	}
	row.CreatedAt, row.CutoffAt, row.TargetBarOpenAt = row.CreatedAt.UTC(), row.CutoffAt.UTC(), row.TargetBarOpenAt.UTC()
	if contextText != nil {
		row.Context = []byte(*contextText)
	}
	return row, nil
}

// mapError keeps constraint refusals and hides driver detail otherwise.
func mapError(err error) error {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.Code == "23514" && pgErr.ConstraintName != "" {
		return &Rejected{Constraint: pgErr.ConstraintName}
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return err
	}
	return errors.New("predictions PostgreSQL error")
}
