package predictions

import (
	"context"
	"errors"
	"math/big"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// Operator chart lines (hk 8843) live in the same factortrail schema, on the
// same write pool and migrations as the predictions: a line is inserted once
// and retired once, and nothing else about it ever changes.

// Line kinds, the same values as the table's CHECK constraint.
const (
	KindHorizontal = "horizontal"
	KindTrend      = "trend"
	KindChannel    = "channel"
	KindBox        = "box"
)

// MaxLabel is the longest line label, in characters.
const MaxLabel = 200

// Line mode filters for ListLines: live lines have no replay_as_of, replay
// lines carry one, and all returns both.
const (
	LineModeLive     = "live"
	LineModeReplay   = "replay"
	LineModePractice = "practice"
	LineModeAll      = "all"
)

// replayAsOfFloor is the earliest replay point a line may carry.
var replayAsOfFloor = time.Date(2017, 1, 1, 0, 0, 0, 0, time.UTC)

// Anchor is one point of a line: a bar open time, aligned to the line's
// timeframe in UTC, and an exact decimal price.
type Anchor struct {
	At    time.Time `json:"time"`
	Price string    `json:"price"`
}

// AnchorCount is the number of anchors a kind takes: 1 for horizontal, 2 for
// trend and box, 3 for channel; 0 for an unknown kind.
func AnchorCount(kind string) int {
	switch kind {
	case KindHorizontal:
		return 1
	case KindTrend, KindBox:
		return 2
	case KindChannel:
		return 3
	}
	return 0
}

// Line is what a caller saves. There is no created_at: the database stamps it.
// ReplayAsOf, when set, is the past replay point the line belongs to; it must
// not be before 2017-01-01 and every anchor must be at or before it. For a
// trend or channel the first two anchors are the base line; for a channel the
// third is a point on the parallel line. PracticeCursorAt, when set, marks a
// practice line drawn at that cursor bar open time; it is horizontal or box
// only, and every anchor is at or before it. For a box the two anchors are the
// left and right bars and their prices are the zone edges.
type Line struct {
	Symbol           string
	TF               string
	Kind             string
	Anchors          []Anchor
	Label            string
	ReplayAsOf       *time.Time
	PracticeCursorAt *time.Time
}

// LineRow is a stored line. Prices are the stored decimal text.
type LineRow struct {
	ID               int64      `json:"id"`
	CreatedAt        time.Time  `json:"created_at"`
	ReplayAsOf       *time.Time `json:"replay_as_of,omitempty"`
	PracticeCursorAt *time.Time `json:"practice_cursor_at,omitempty"`
	Symbol           string     `json:"symbol"`
	TF               string     `json:"tf"`
	Kind             string     `json:"kind"`
	Anchors          []Anchor   `json:"anchors"`
	Label            *string    `json:"label"`
	RetiredAt        *time.Time `json:"retired_at"`
}

// LineFilter selects lines for ListLines. Empty fields do not filter; retired
// lines are left out unless IncludeRetired is set. Mode empty means live.
type LineFilter struct {
	Symbol         string
	TF             string
	IncludeRetired bool
	Mode           string
	Limit          int
	// AsOf selects lines active before this cutoff, including lines since
	// retired; a replay line's active-from time is its replay_as_of and a
	// practice line's is its practice_cursor_at.
	AsOf           *time.Time
	AnchorsThrough *time.Time
	// ExcludePractice leaves practice lines out of the result.
	ExcludePractice bool
}

// Validate checks a list filter.
func (f LineFilter) Validate() error {
	if f.Symbol != "" && !symbolRE.MatchString(f.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	if f.TF != "" {
		if _, ok := chartTimeframes[f.TF]; !ok {
			return invalid("tf must be 15m, 1h, 4h, 12h or 1d")
		}
	}
	switch f.Mode {
	case "", LineModeLive, LineModeReplay, LineModePractice, LineModeAll:
	default:
		return invalid("mode must be live, replay or all")
	}
	if f.Limit < 0 || f.Limit > MaxListLimit {
		return invalid("limit is 1 to %d", MaxListLimit)
	}
	return nil
}

var (
	// ErrLineNotFound and ErrLineRetired answer RetireLine.
	ErrLineNotFound = errors.New("chart line not found")
	ErrLineRetired  = errors.New("chart line is already retired")
)

// Normalized returns l with the first two anchors of a trend, channel or box
// in time order, so a caller may give them either way round.
func (l Line) Normalized() Line {
	if (l.Kind == KindTrend || l.Kind == KindChannel || l.Kind == KindBox) && len(l.Anchors) >= 2 && l.Anchors[1].At.Before(l.Anchors[0].At) {
		anchors := append([]Anchor(nil), l.Anchors...)
		anchors[0], anchors[1] = anchors[1], anchors[0]
		l.Anchors = anchors
	}
	return l
}

func positiveDecimal(s string) (*big.Rat, bool) {
	r, ok := new(big.Rat).SetString(s)
	if !decimalRE.MatchString(s) || !ok || r.Sign() <= 0 || len(s) > 40 {
		return nil, false
	}
	return r, true
}

// Validate applies every rule the database also enforces, so a refusal is
// named before any write. It expects the first two anchors in time order (see
// Normalized).
func (l Line) Validate() error {
	if !symbolRE.MatchString(l.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	step, ok := chartTimeframes[l.TF]
	if !ok {
		return invalid("tf must be 15m, 1h, 4h, 12h or 1d")
	}
	want := AnchorCount(l.Kind)
	if want == 0 {
		return invalid("kind must be horizontal, trend, channel or box")
	}
	if len(l.Anchors) != want {
		return invalid("a %s line takes %d anchor(s)", l.Kind, want)
	}
	if l.ReplayAsOf != nil {
		if l.ReplayAsOf.IsZero() {
			return invalid("as_of must be set")
		}
		if l.ReplayAsOf.Before(replayAsOfFloor) {
			return invalid("as_of must not be before 2017-01-01")
		}
	}
	if l.PracticeCursorAt != nil {
		if l.ReplayAsOf != nil {
			return invalid("a practice line cannot also be a replay line")
		}
		if l.Kind != KindHorizontal && l.Kind != KindBox {
			return invalid("practice lines must be horizontal or box")
		}
		if l.PracticeCursorAt.IsZero() {
			return invalid("practice cursor must be set")
		}
		if l.PracticeCursorAt.Before(replayAsOfFloor) {
			return invalid("practice cursor must not be before 2017-01-01")
		}
	}
	secs := int64(step / time.Second)
	times := make([]int64, want)
	prices := make([]*big.Rat, want)
	for i, a := range l.Anchors {
		if a.At.IsZero() || a.At.Nanosecond() != 0 || a.At.Unix()%secs != 0 {
			return invalid("anchor %d time must be aligned to %s in UTC", i+1, l.TF)
		}
		if l.ReplayAsOf != nil && a.At.After(*l.ReplayAsOf) {
			return invalid("anchor %d time must be at or before as_of", i+1)
		}
		if l.PracticeCursorAt != nil && a.At.After(*l.PracticeCursorAt) {
			return invalid("anchor %d time must be at or before the practice cursor", i+1)
		}
		p, ok := positiveDecimal(a.Price)
		if !ok {
			return invalid("anchor %d price must be a positive decimal string", i+1)
		}
		times[i], prices[i] = a.At.Unix(), p
	}
	if l.PracticeCursorAt != nil && l.PracticeCursorAt.Unix()%secs != 0 {
		return invalid("practice cursor must be aligned to %s in UTC", l.TF)
	}
	if want >= 2 && times[0] >= times[1] {
		return invalid("anchor 1 must be earlier than anchor 2")
	}
	if l.Kind == KindBox && prices[0].Cmp(prices[1]) == 0 {
		return invalid("box anchors must have different prices")
	}
	if want == 3 {
		// Cross product of (a2-a1) and (a3-a1): zero when a3 is on the base line.
		left := new(big.Rat).Sub(prices[1], prices[0])
		left.Mul(left, big.NewRat(times[2]-times[0], 1))
		right := new(big.Rat).Sub(prices[2], prices[0])
		right.Mul(right, big.NewRat(times[1]-times[0], 1))
		if left.Cmp(right) == 0 {
			return invalid("anchor 3 must not lie on the line through anchors 1 and 2")
		}
	}
	if utf8.RuneCountInString(l.Label) > MaxLabel {
		return invalid("label is at most %d characters", MaxLabel)
	}
	return nil
}

const lineColumns = `id, created_at, replay_as_of, practice_cursor_at, symbol, tf, kind, t1, p1::text, t2, p2::text, t3, p3::text, label, retired_at`

const insertLineSQL = `INSERT INTO factortrail.chart_lines (symbol, tf, kind, t1, p1, t2, p2, t3, p3, label, replay_as_of, practice_cursor_at)
	VALUES ($1::text, $2::text, $3::text, $4::timestamptz, $5::text::numeric,
		$6::timestamptz, $7::text::numeric, $8::timestamptz, $9::text::numeric, $10::text, $11::timestamptz, $12::timestamptz)
	RETURNING ` + lineColumns

// InsertLine validates l, writes it and returns the stored row. created_at
// comes from the database clock; a constraint refusal is returned as *Rejected.
func (s *Store) InsertLine(ctx context.Context, l Line) (LineRow, error) {
	l = l.Normalized()
	if err := l.Validate(); err != nil {
		return LineRow{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var t [3]*time.Time
	var p [3]*string
	for i, a := range l.Anchors {
		at, price := a.At.UTC(), a.Price
		t[i], p[i] = &at, &price
	}
	var replay, practice *time.Time
	if l.ReplayAsOf != nil {
		at := l.ReplayAsOf.UTC()
		replay = &at
	}
	if l.PracticeCursorAt != nil {
		at := l.PracticeCursorAt.UTC()
		practice = &at
	}
	row, err := scanLine(s.pool.QueryRow(ctx, insertLineSQL, l.Symbol, l.TF, l.Kind, t[0], p[0], t[1], p[1], t[2], p[2], nullable(l.Label), replay, practice))
	if err != nil {
		return LineRow{}, mapError(err)
	}
	return row, nil
}

const listLinesSQL = `SELECT ` + lineColumns + `
	FROM factortrail.chart_lines
	WHERE ($1::text IS NULL OR symbol = $1::text)
	  AND ($2::text IS NULL OR tf = $2::text)
	  AND ($7::text = 'all'
	       OR ($7::text = 'live' AND replay_as_of IS NULL AND practice_cursor_at IS NULL)
	       OR ($7::text = 'replay' AND replay_as_of IS NOT NULL)
	       OR ($7::text = 'practice' AND practice_cursor_at IS NOT NULL))
	  AND (NOT $8::boolean OR practice_cursor_at IS NULL)
	  AND (($5::timestamptz IS NULL AND ($3::boolean OR retired_at IS NULL))
	       OR (COALESCE(replay_as_of, practice_cursor_at, created_at) < $5 AND (retired_at IS NULL OR retired_at > $5)))
	  AND ($6::timestamptz IS NULL OR GREATEST(t1, t2, t3) <= $6)
	ORDER BY created_at DESC, id DESC
	LIMIT $4::int`

// ListLines returns lines newest first. Mode empty lists live lines only.
func (s *Store) ListLines(ctx context.Context, f LineFilter) ([]LineRow, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	mode := f.Mode
	if mode == "" {
		mode = LineModeLive
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listLinesSQL, nullable(f.Symbol), nullable(f.TF), f.IncludeRetired, limit, f.AsOf, f.AnchorsThrough, mode, f.ExcludePractice)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := []LineRow{}
	for rows.Next() {
		row, err := scanLine(rows)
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

// The retire is the table's one allowed UPDATE: it sets retired_at and
// nothing else (the row trigger stamps it from the server clock).
const retireLineSQL = `UPDATE factortrail.chart_lines SET retired_at = clock_timestamp()
	WHERE id = $1::bigint AND retired_at IS NULL
	RETURNING ` + lineColumns

const lineExistsSQL = `SELECT true FROM factortrail.chart_lines WHERE id = $1::bigint`

// RetireLine retires an active line and returns it. A line that does not exist
// is ErrLineNotFound; one already retired is ErrLineRetired and is left as it
// was.
func (s *Store) RetireLine(ctx context.Context, id int64) (LineRow, error) {
	if id <= 0 {
		return LineRow{}, invalid("id must be positive")
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	row, err := scanLine(s.pool.QueryRow(ctx, retireLineSQL, id))
	if err == nil {
		return row, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return LineRow{}, mapError(err)
	}
	var exists bool
	if err := s.pool.QueryRow(ctx, lineExistsSQL, id).Scan(&exists); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return LineRow{}, ErrLineNotFound
		}
		return LineRow{}, mapError(err)
	}
	return LineRow{}, ErrLineRetired
}

func scanLine(r pgx.Row) (LineRow, error) {
	var row LineRow
	var t [3]*time.Time
	var p [3]*string
	err := r.Scan(&row.ID, &row.CreatedAt, &row.ReplayAsOf, &row.PracticeCursorAt, &row.Symbol, &row.TF, &row.Kind, &t[0], &p[0], &t[1], &p[1], &t[2], &p[2], &row.Label, &row.RetiredAt)
	if err != nil {
		return LineRow{}, err
	}
	row.CreatedAt = row.CreatedAt.UTC()
	if row.ReplayAsOf != nil {
		at := row.ReplayAsOf.UTC()
		row.ReplayAsOf = &at
	}
	if row.PracticeCursorAt != nil {
		at := row.PracticeCursorAt.UTC()
		row.PracticeCursorAt = &at
	}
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
