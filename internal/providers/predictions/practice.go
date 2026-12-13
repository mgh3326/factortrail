package predictions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const PracticeMaxDeadline = 180

// PracticeRow records the plan at a chart bar open. Prices are exact decimal
// strings. Outcomes are read-time observations and are never written here.
type PracticeRow struct {
	ID                              int64
	Market, Symbol, TF              string
	Kind, Direction                 string
	Top, Bottom, Stop, Target, Note string
	Deadline                        int
	CursorAt, SavedAt               time.Time
}

func (s *Store) InsertPractice(ctx context.Context, row PracticeRow) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice
		(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at)
		VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
		        $8::text::numeric, $9::text::numeric, $10, $11, $12)`,
		row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
		row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt)
	return err
}

func (s *Store) ListPractice(ctx context.Context, market, symbol string) ([]PracticeRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at
		FROM factortrail.chart_practice WHERE market = $1 AND symbol = $2 ORDER BY id DESC`, market, symbol)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (p PracticeRow, err error) {
		err = r.Scan(&p.ID, &p.Market, &p.Symbol, &p.TF, &p.Kind, &p.Direction, &p.Top,
			&p.Bottom, &p.Stop, &p.Target, &p.Deadline, &p.Note, &p.CursorAt, &p.SavedAt)
		return
	})
}
