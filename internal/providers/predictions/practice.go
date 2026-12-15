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

const PracticeDiamond = "diamond"

type PracticeDiamondPoint struct {
	At    time.Time
	Price string
}

type PracticeDiamondAnchors struct {
	Start, High, Low, LowerHigh, HigherLow PracticeDiamondPoint
}

func (d PracticeDiamondAnchors) LastAt() time.Time {
	if d.LowerHigh.At.After(d.HigherLow.At) {
		return d.LowerHigh.At
	}
	return d.HigherLow.At
}

type PracticeDoubleAnchors struct {
	First, Neck, Second                 PracticeDiamondPoint
	FirstShape, SecondShape, EntryStyle string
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
	Diamond                         *PracticeDiamondAnchors
	Double                          *PracticeDoubleAnchors
}

func (s *Store) InsertPractice(ctx context.Context, row PracticeRow) error {
	if d := row.Diamond; d != nil {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_diamond
			(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at,
			 start_at, start_price, high_at, apex_high, low_at, apex_low, lower_high_at, lower_high, higher_low_at, higher_low)
			VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
			        $8::text::numeric, $9::text::numeric, $10, $11, $12,
			        $13, $14::text::numeric, $15, $16::text::numeric, $17, $18::text::numeric,
			        $19, $20::text::numeric, $21, $22::text::numeric)`,
			row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
			row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt,
			d.Start.At, d.Start.Price, d.High.At, d.High.Price, d.Low.At, d.Low.Price,
			d.LowerHigh.At, d.LowerHigh.Price, d.HigherLow.At, d.HigherLow.Price)
		return err
	}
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
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text, NULL::timestamptz[], NULL::text[]
		FROM factortrail.chart_practice WHERE market = $1 AND symbol = $2
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at,
		cup_left_at, cup_left::text, cup_bottom_at, cup_bottom::text,
		cup_right_at, cup_right::text, cup_handle_at, cup_handle::text, NULL, NULL
		FROM factortrail.chart_practice_cup_handle WHERE market = $1 AND symbol = $2
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at,
		NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
		ARRAY[start_at, high_at, low_at, lower_high_at, higher_low_at],
		ARRAY[start_price::text, apex_high::text, apex_low::text, lower_high::text, higher_low::text]
		FROM factortrail.chart_practice_diamond WHERE market = $1 AND symbol = $2
		ORDER BY id DESC`, market, symbol)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (p PracticeRow, err error) {
		var leftAt, bottomAt, rightAt, handleAt *time.Time
		var left, bottom, right, handle *string
		var times []time.Time
		var prices []string
		err = r.Scan(&p.ID, &p.Market, &p.Symbol, &p.TF, &p.Kind, &p.Direction, &p.Top,
			&p.Bottom, &p.Stop, &p.Target, &p.Deadline, &p.Note, &p.CursorAt, &p.SavedAt,
			&leftAt, &left, &bottomAt, &bottom, &rightAt, &right, &handleAt, &handle, &times, &prices)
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
		if len(times) == 5 && len(prices) == 5 {
			p.Diamond = &PracticeDiamondAnchors{}
			for i, point := range []*PracticeDiamondPoint{
				&p.Diamond.Start, &p.Diamond.High, &p.Diamond.Low, &p.Diamond.LowerHigh, &p.Diamond.HigherLow,
			} {
				*point = PracticeDiamondPoint{At: times[i], Price: prices[i]}
			}
		}
		return
	})
}
