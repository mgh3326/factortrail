package predictions

import (
	"context"
	"errors"
	"math/big"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Practice chart lines (hk 9375) are horizontal lines and boxes drawn during a
// practice replay. They live in their own table so an older release rolling
// back past migration 0035 never reads them as live chart lines.
const KindBox = "box"

// PracticeLine is what a caller saves. CursorAt is the cursor bar's open time;
// every anchor is at or before it. A box takes two anchors: the left and right
// bars, with their prices as the zone edges.
type PracticeLine struct {
	Symbol   string
	TF       string
	Kind     string
	Anchors  []Anchor
	Label    string
	CursorAt time.Time
}

// PracticeLineRow is a stored practice line.
type PracticeLineRow struct {
	ID        int64      `json:"id"`
	CreatedAt time.Time  `json:"created_at"`
	CursorAt  time.Time  `json:"practice_cursor_at"`
	Symbol    string     `json:"symbol"`
	TF        string     `json:"tf"`
	Kind      string     `json:"kind"`
	Anchors   []Anchor   `json:"anchors"`
	Label     *string    `json:"label"`
	RetiredAt *time.Time `json:"retired_at"`
}

// PracticeLineFilter selects practice lines. Retired lines are left out unless
// IncludeRetired is set. AsOf keeps lines whose cursor is before it;
// AnchorsThrough keeps lines whose anchors are at or before it.
type PracticeLineFilter struct {
	Symbol         string
	TF             string
	IncludeRetired bool
	AsOf           *time.Time
	AnchorsThrough *time.Time
	Limit          int
}

// PracticeLineAnchorCount is the number of anchors a practice line kind takes.
func PracticeLineAnchorCount(kind string) int {
	switch kind {
	case KindHorizontal:
		return 1
	case KindBox:
		return 2
	}
	return 0
}

// Normalized returns l with the box anchors in time order.
func (l PracticeLine) Normalized() PracticeLine {
	if l.Kind == KindBox && len(l.Anchors) >= 2 && l.Anchors[1].At.Before(l.Anchors[0].At) {
		anchors := append([]Anchor(nil), l.Anchors...)
		anchors[0], anchors[1] = anchors[1], anchors[0]
		l.Anchors = anchors
	}
	return l
}

// Validate applies the rules the database also enforces.
func (l PracticeLine) Validate() error {
	if !symbolRE.MatchString(l.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	step, ok := chartTimeframes[l.TF]
	if !ok {
		return invalid("tf must be 15m, 1h, 4h, 12h or 1d")
	}
	want := PracticeLineAnchorCount(l.Kind)
	if want == 0 {
		return invalid("practice line kind must be horizontal or box")
	}
	if len(l.Anchors) != want {
		return invalid("a %s practice line takes %d anchor(s)", l.Kind, want)
	}
	if l.CursorAt.IsZero() {
		return invalid("practice cursor must be set")
	}
	if l.CursorAt.Before(replayAsOfFloor) {
		return invalid("practice cursor must not be before 2017-01-01")
	}
	secs := int64(step / time.Second)
	if l.CursorAt.Nanosecond() != 0 || l.CursorAt.Unix()%secs != 0 {
		return invalid("practice cursor must be aligned to %s in UTC", l.TF)
	}
	times := make([]int64, want)
	prices := make([]*big.Rat, want)
	for i, a := range l.Anchors {
		if a.At.IsZero() || a.At.Nanosecond() != 0 || a.At.Unix()%secs != 0 {
			return invalid("anchor %d time must be aligned to %s in UTC", i+1, l.TF)
		}
		if a.At.After(l.CursorAt) {
			return invalid("anchor %d time must be at or before the practice cursor", i+1)
		}
		p, ok := positiveDecimal(a.Price)
		if !ok {
			return invalid("anchor %d price must be a positive decimal string", i+1)
		}
		times[i], prices[i] = a.At.Unix(), p
	}
	if want >= 2 && times[0] >= times[1] {
		return invalid("anchor 1 must be earlier than anchor 2")
	}
	if l.Kind == KindBox && prices[0].Cmp(prices[1]) == 0 {
		return invalid("box anchors must have different prices")
	}
	if utf8.RuneCountInString(l.Label) > MaxLabel {
		return invalid("label is at most %d characters", MaxLabel)
	}
	return nil
}

// Validate checks a practice line filter.
func (f PracticeLineFilter) Validate() error {
	if f.Symbol != "" && !symbolRE.MatchString(f.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	if f.TF != "" {
		if _, ok := chartTimeframes[f.TF]; !ok {
			return invalid("tf must be 15m, 1h, 4h, 12h or 1d")
		}
	}
	if f.Limit < 0 || f.Limit > MaxListLimit {
		return invalid("limit is 1 to %d", MaxListLimit)
	}
	return nil
}

const practiceLineColumns = `id, created_at, practice_cursor_at, symbol, tf, kind, t1, p1::text, t2, p2::text, label, retired_at`

const insertPracticeLineSQL = `INSERT INTO factortrail.chart_practice_lines (practice_cursor_at, symbol, tf, kind, t1, p1, t2, p2, label)
	VALUES ($1::timestamptz, $2::text, $3::text, $4::text, $5::timestamptz, $6::text::numeric,
		$7::timestamptz, $8::text::numeric, $9::text)
	RETURNING ` + practiceLineColumns

// InsertPracticeLine validates l, writes it and returns the stored row.
func (s *Store) InsertPracticeLine(ctx context.Context, l PracticeLine) (PracticeLineRow, error) {
	l = l.Normalized()
	if err := l.Validate(); err != nil {
		return PracticeLineRow{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var t [2]*time.Time
	var p [2]*string
	for i, a := range l.Anchors {
		at, price := a.At.UTC(), a.Price
		t[i], p[i] = &at, &price
	}
	cursor := l.CursorAt.UTC()
	row, err := scanPracticeLine(s.pool.QueryRow(ctx, insertPracticeLineSQL,
		cursor, l.Symbol, l.TF, l.Kind, t[0], p[0], t[1], p[1], nullable(l.Label)))
	if err != nil {
		return PracticeLineRow{}, mapError(err)
	}
	return row, nil
}

const listPracticeLinesSQL = `SELECT ` + practiceLineColumns + `
	FROM factortrail.chart_practice_lines
	WHERE ($1::text IS NULL OR symbol = $1::text)
	  AND ($2::text IS NULL OR tf = $2::text)
	  AND ($3::boolean OR retired_at IS NULL)
	  AND ($4::timestamptz IS NULL OR practice_cursor_at < $4::timestamptz)
	  AND ($5::timestamptz IS NULL OR GREATEST(t1, t2) <= $5::timestamptz)
	ORDER BY created_at DESC, id DESC
	LIMIT $6::int`

// ListPracticeLines returns practice lines newest first. Retired lines are
// filtered in the query before LIMIT unless IncludeRetired is set.
func (s *Store) ListPracticeLines(ctx context.Context, f PracticeLineFilter) ([]PracticeLineRow, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listPracticeLinesSQL, nullable(f.Symbol), nullable(f.TF), f.IncludeRetired, f.AsOf, f.AnchorsThrough, limit)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := []PracticeLineRow{}
	for rows.Next() {
		row, err := scanPracticeLine(rows)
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

const getPracticeLineSQL = `SELECT ` + practiceLineColumns + `
	FROM factortrail.chart_practice_lines WHERE id = $1::bigint`

// GetPracticeLine reads one practice line by id, including a retired one.
func (s *Store) GetPracticeLine(ctx context.Context, id int64) (PracticeLineRow, error) {
	if id <= 0 {
		return PracticeLineRow{}, ErrLineNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	row, err := scanPracticeLine(s.pool.QueryRow(ctx, getPracticeLineSQL, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return PracticeLineRow{}, ErrLineNotFound
	}
	if err != nil {
		return PracticeLineRow{}, mapError(err)
	}
	return row, nil
}

const retirePracticeLineSQL = `UPDATE factortrail.chart_practice_lines SET retired_at = clock_timestamp()
	WHERE id = $1::bigint AND retired_at IS NULL
	RETURNING ` + practiceLineColumns

const practiceLineExistsSQL = `SELECT true FROM factortrail.chart_practice_lines WHERE id = $1::bigint`

// RetirePracticeLine retires an active practice line and returns it.
func (s *Store) RetirePracticeLine(ctx context.Context, id int64) (PracticeLineRow, error) {
	if id <= 0 {
		return PracticeLineRow{}, ErrLineNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	row, err := scanPracticeLine(s.pool.QueryRow(ctx, retirePracticeLineSQL, id))
	if err == nil {
		return row, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return PracticeLineRow{}, mapError(err)
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, practiceLineExistsSQL, id).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return PracticeLineRow{}, ErrLineNotFound
		}
		return PracticeLineRow{}, mapError(err)
	}
	return PracticeLineRow{}, ErrLineRetired
}

func scanPracticeLine(r pgx.Row) (PracticeLineRow, error) {
	var row PracticeLineRow
	var t [2]*time.Time
	var p [2]*string
	err := r.Scan(&row.ID, &row.CreatedAt, &row.CursorAt, &row.Symbol, &row.TF, &row.Kind, &t[0], &p[0], &t[1], &p[1], &row.Label, &row.RetiredAt)
	if err != nil {
		return PracticeLineRow{}, err
	}
	row.CreatedAt = row.CreatedAt.UTC()
	row.CursorAt = row.CursorAt.UTC()
	if row.RetiredAt != nil {
		at := row.RetiredAt.UTC()
		row.RetiredAt = &at
	}
	row.Anchors = []Anchor{}
	for i := range t {
		if t[i] != nil && p[i] != nil {
			row.Anchors = append(row.Anchors, Anchor{At: t[i].UTC(), Price: *p[i]})
		}
	}
	return row, nil
}
