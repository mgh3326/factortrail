package predictions

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

const PracticeMaxDeadline = 180

// PracticeCupAnchors are the four manual clicks of a cup_handle practice
// row, in click order. Prices are exact decimal strings.
type PracticeCupAnchors struct {
	LeftAt, BottomAt, RightAt, HandleAt time.Time
	Left, Bottom, Right, Handle         string
}

// PracticeRow records the plan at a chart bar open. Prices are exact decimal
// strings. Outcomes are read-time observations and are never written here.
// Cup is nil except for a cup_handle row.
type PracticeRow struct {
	ID                              int64
	Market, Symbol, TF              string
	Kind, Direction                 string
	Top, Bottom, Stop, Target, Note string
	Deadline                        int
	CursorAt, SavedAt               time.Time
	Cup                             *PracticeCupAnchors
}

func (s *Store) InsertPractice(ctx context.Context, row PracticeRow) error {
	if cup := row.Cup; cup != nil {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_cup_handle
			(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at,
			 cup_left_at, cup_left, cup_bottom_at, cup_bottom, cup_right_at, cup_right, cup_handle_at, cup_handle)
			VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
			        $8::text::numeric, $9::text::numeric, $10, $11, $12,
			        $13, $14::text::numeric, $15, $16::text::numeric,
			        $17, $18::text::numeric, $19, $20::text::numeric)`,
			row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
			row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt,
			cup.LeftAt, cup.Left, cup.BottomAt, cup.Bottom, cup.RightAt, cup.Right, cup.HandleAt, cup.Handle)
		return err
	}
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
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text
		FROM factortrail.chart_practice WHERE market = $1 AND symbol = $2
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at,
		cup_left_at, cup_left::text, cup_bottom_at, cup_bottom::text,
		cup_right_at, cup_right::text, cup_handle_at, cup_handle::text
		FROM factortrail.chart_practice_cup_handle WHERE market = $1 AND symbol = $2
		ORDER BY id DESC`, market, symbol)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (p PracticeRow, err error) {
		var leftAt, bottomAt, rightAt, handleAt *time.Time
		var left, bottom, right, handle *string
		err = r.Scan(&p.ID, &p.Market, &p.Symbol, &p.TF, &p.Kind, &p.Direction, &p.Top,
			&p.Bottom, &p.Stop, &p.Target, &p.Deadline, &p.Note, &p.CursorAt, &p.SavedAt,
			&leftAt, &left, &bottomAt, &bottom, &rightAt, &right, &handleAt, &handle)
		if err != nil {
			return
		}
		if leftAt != nil && bottomAt != nil && rightAt != nil && handleAt != nil &&
			left != nil && bottom != nil && right != nil && handle != nil {
			p.Cup = &PracticeCupAnchors{
				LeftAt: *leftAt, BottomAt: *bottomAt, RightAt: *rightAt, HandleAt: *handleAt,
				Left: *left, Bottom: *bottom, Right: *right, Handle: *handle,
			}
		}
		return
	})
}
