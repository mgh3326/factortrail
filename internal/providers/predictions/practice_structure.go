package predictions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// StructurePracticeRow records one operator state picked at one replay bar.
// BarAt is the bar time and SavedAt is the server time from the insert
// trigger. Rows are append-only and one row is kept per session bar.
type StructurePracticeRow struct {
	ID                             int64
	Market, Symbol, TF, OwnerEmail string
	SessionStart, BarAt, SavedAt   time.Time
	State, ReferencePrice          string
	ExpectedState, RuleVersion     string
}

// InsertStructurePractice appends one structure practice step.
func (s *Store) InsertStructurePractice(ctx context.Context, row StructurePracticeRow) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_structure
		(market, symbol, tf, owner_email, session_start, bar_at, state, reference_price, expected_state, rule_version)
		VALUES ($1, $2, $3, $4, $5, $6, $7, NULLIF($8, '')::text::numeric, $9, $10)`,
		row.Market, row.Symbol, row.TF, row.OwnerEmail, row.SessionStart, row.BarAt, row.State, row.ReferencePrice,
		row.ExpectedState, row.RuleVersion)
	return err
}

// ListStructurePractice returns one owner's steps for a session, oldest bar first.
func (s *Store) ListStructurePractice(ctx context.Context, owner, market, symbol, tf string, sessionStart time.Time) ([]StructurePracticeRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, market, symbol, tf, owner_email, session_start, bar_at, state,
		COALESCE(reference_price::text, ''), expected_state, rule_version, saved_at
		FROM factortrail.chart_practice_structure
		WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		  AND market = $2 AND symbol = $3 AND tf = $4 AND session_start = $5
		ORDER BY bar_at ASC, id ASC`, owner, market, symbol, tf, sessionStart)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (row StructurePracticeRow, err error) {
		err = r.Scan(&row.ID, &row.Market, &row.Symbol, &row.TF, &row.OwnerEmail,
			&row.SessionStart, &row.BarAt, &row.State, &row.ReferencePrice,
			&row.ExpectedState, &row.RuleVersion, &row.SavedAt)
		return
	})
}
