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

const PracticeFakeout = "fakeout"
const PracticeLiquiditySweep = "liquidity_sweep"
const PracticeChannelTouch = "channel_fourth_touch"
const PracticeChannelRetest = "channel_break_retest"

// PracticeChannelPlan snapshots the boundaries at the replay cursor and the
// slope per slot. Rational strings preserve exact interpolated prices.
type PracticeChannelPlan struct {
	Upper, Lower, Slope string
	Liquidity           []string
}

const PracticeTopDown = "top_down"

// TopDownEvidenceKeys is the closed evidence checklist stored on a top_down
// practice row. "other" is valid only with EvidenceOther text.
var TopDownEvidenceKeys = []string{
	"htf_trend_agrees", "htf_zone", "order_block", "fvg", "fakeout",
	"sweep", "level", "channel", "pattern", "other",
}

// TopDownPracticeRow records one three-timeframe practice plan. Prices are
// exact decimal strings. Outcomes are read-time observations and are never
// written here.
type TopDownPracticeRow struct {
	ID                                int64
	Market, Symbol                    string
	HTF, HTFTrend, ZoneTF, TriggerTF  string
	ZoneStartAt, ZoneEndAt, TriggerAt time.Time
	ZoneTop, ZoneBottom               string
	Direction                         string
	Entry, Stop, Target, Target2      string
	Deadline                          int
	Evidence                          []string
	EvidenceOther, Note, OwnerEmail   string
	SavedAt                           time.Time
	Platform                          *string
	// Criterion is the criterion version the plan followed, if recorded.
	Criterion CriterionRef
}

// PracticeBoundary snapshots the selected source and its exact price at the
// confirmation bar. Price is a rational string because lines can interpolate
// to a nonterminating decimal.
type PracticeBoundary struct {
	Key, Kind, Edge, Label, Price string
	CreatedAt                     time.Time
}

type PracticeFakeoutPlan struct {
	Boundary   PracticeBoundary
	Entry      string `json:",omitempty"` // sweep confirmation close, fixed at save time
	RetestBars int    // zero uses the next open
	Target2    string // empty holds the second half
	BreakEven  bool
}

// PracticeRow records the plan at a chart bar open. Prices are exact decimal
// strings. Outcomes are read-time observations and are never written here.
// Cup is nil except for a cup_handle row.
type PracticeRow struct {
	ID                              int64
	Market, Symbol, TF              string
	OwnerEmail, RRSide, RREntry     string
	RRStop, RRTarget, LadderTarget2 string
	Kind, Direction                 string
	Top, Bottom, Stop, Target, Note string
	Deadline                        int
	CursorAt, SavedAt               time.Time
	Cup                             *PracticeCupAnchors
	Diamond                         *PracticeDiamondAnchors
	Double                          *PracticeDoubleAnchors
	Fakeout                         *PracticeFakeoutPlan
	Channel                         *PracticeChannelPlan
}

func (s *Store) InsertPractice(ctx context.Context, row PracticeRow) error {
	if row.Kind == PracticeChannelTouch || row.Kind == PracticeChannelRetest {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_channel
			(market, symbol, tf, kind, direction, deadline, note, cursor_at, owner_email, plan)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10::jsonb)`,
			row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Deadline,
			row.Note, row.CursorAt, row.OwnerEmail, row.Channel)
		return err
	}
	if row.Kind == PracticeLiquiditySweep {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_liquidity_sweep
			(market, symbol, tf, direction, stop, target, deadline, note, cursor_at, owner_email, plan)
			VALUES ($1, $2, $3, $4, $5::text::numeric, $6::text::numeric, $7, $8, $9, $10, $11::jsonb)`,
			row.Market, row.Symbol, row.TF, row.Direction, row.Stop, row.Target,
			row.Deadline, row.Note, row.CursorAt, row.OwnerEmail, row.Fakeout)
		return err
	}
	if row.Kind == PracticeFakeout {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_fakeout
			(market, symbol, tf, direction, stop, target, deadline, note, cursor_at, owner_email, plan)
			VALUES ($1, $2, $3, $4, $5::text::numeric, $6::text::numeric, $7, $8, $9, $10, $11::jsonb)`,
			row.Market, row.Symbol, row.TF, row.Direction, row.Stop, row.Target,
			row.Deadline, row.Note, row.CursorAt, row.OwnerEmail, row.Fakeout)
		return err
	}
	if d := row.Diamond; d != nil {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_diamond
			(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at, owner_email, rr_side, rr_entry, rr_stop, rr_target,
			 start_at, start_price, high_at, apex_high, low_at, apex_low, lower_high_at, lower_high, higher_low_at, higher_low)
			VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
			        $8::text::numeric, $9::text::numeric, $10, $11, $12, NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, '')::text::numeric,
			        NULLIF($16, '')::text::numeric, NULLIF($17, '')::text::numeric,
			        $18, $19::text::numeric, $20, $21::text::numeric, $22, $23::text::numeric,
			        $24, $25::text::numeric, $26, $27::text::numeric)`,
			row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
			row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt, row.OwnerEmail, row.RRSide, row.RREntry, row.RRStop, row.RRTarget,
			d.Start.At, d.Start.Price, d.High.At, d.High.Price, d.Low.At, d.Low.Price,
			d.LowerHigh.At, d.LowerHigh.Price, d.HigherLow.At, d.HigherLow.Price)
		return err
	}
	if cup := row.Cup; cup != nil {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_cup_handle
			(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at, owner_email, rr_side, rr_entry, rr_stop, rr_target,
			 cup_left_at, cup_left, cup_bottom_at, cup_bottom, cup_right_at, cup_right, cup_handle_at, cup_handle)
			VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
			        $8::text::numeric, $9::text::numeric, $10, $11, $12, NULLIF($13, ''), NULLIF($14, ''), NULLIF($15, '')::text::numeric,
			        NULLIF($16, '')::text::numeric, NULLIF($17, '')::text::numeric,
			        $18, $19::text::numeric, $20, $21::text::numeric,
			        $22, $23::text::numeric, $24, $25::text::numeric)`,
			row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
			row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt, row.OwnerEmail, row.RRSide, row.RREntry, row.RRStop, row.RRTarget,
			cup.LeftAt, cup.Left, cup.BottomAt, cup.Bottom, cup.RightAt, cup.Right, cup.HandleAt, cup.Handle)
		return err
	}
	if row.Double != nil {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_double
		(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at, owner_email, rr_side, rr_entry, rr_stop, rr_target, double_anchors)
		VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
		        $8::text::numeric, $9::text::numeric, $10, $11, $12, NULLIF($13, ''), NULLIF($14, ''),
		        NULLIF($15, '')::text::numeric, NULLIF($16, '')::text::numeric, NULLIF($17, '')::text::numeric, $18::jsonb)`,
			row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
			row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt, row.OwnerEmail, row.RRSide, row.RREntry, row.RRStop, row.RRTarget, row.Double)
		return err
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice
		(market, symbol, tf, kind, direction, top, bottom, stop, target, deadline, note, cursor_at, owner_email, rr_side, rr_entry, rr_stop, rr_target, ladder_target2)
		VALUES ($1, $2, $3, $4, $5, $6::text::numeric, $7::text::numeric,
		        $8::text::numeric, $9::text::numeric, $10, $11, $12, NULLIF($13, ''), NULLIF($14, ''),
		        NULLIF($15, '')::text::numeric, NULLIF($16, '')::text::numeric, NULLIF($17, '')::text::numeric, NULLIF($18, '')::text::numeric)`,
		row.Market, row.Symbol, row.TF, row.Kind, row.Direction, row.Top, row.Bottom,
		row.Stop, row.Target, row.Deadline, row.Note, row.CursorAt, row.OwnerEmail, row.RRSide, row.RREntry, row.RRStop, row.RRTarget, row.LadderTarget2)
	return err
}

func (s *Store) InsertTopDownPractice(ctx context.Context, row TopDownPracticeRow) error {
	if err := row.Criterion.Validate(); err != nil {
		return err
	}
	refNames, refValues, refArgs := row.Criterion.columns(21)
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_top_down
		(market, symbol, htf, htf_trend, zone_tf, trigger_tf, zone_start_at, zone_end_at,
		 zone_top, zone_bottom, trigger_at, direction, entry, stop, target, target2,
		 deadline, evidence, evidence_other, note, owner_email`+refNames+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8,
		        $9::text::numeric, $10::text::numeric, $11, $12,
		        $13::text::numeric, $14::text::numeric, $15::text::numeric, NULLIF($16, '')::text::numeric,
		        $17, $18, $19, $20, $21`+refValues+`)`,
		append([]any{row.Market, row.Symbol, row.HTF, row.HTFTrend, row.ZoneTF, row.TriggerTF, row.ZoneStartAt, row.ZoneEndAt,
			row.ZoneTop, row.ZoneBottom, row.TriggerAt, row.Direction, row.Entry, row.Stop, row.Target, row.Target2,
			row.Deadline, row.Evidence, row.EvidenceOther, row.Note, row.OwnerEmail}, refArgs...)...)
	return err
}

// The row lookup also supports reading practice rows on schemas before the
// optional platform migration or after a rollback.
const topDownPlatformColumn = `to_jsonb(chart_practice_top_down)->>'platform'`

var topDownPracticeColumns = `id, market, symbol, htf, htf_trend, zone_tf, trigger_tf,
	zone_start_at, zone_end_at, zone_top::text, zone_bottom::text, trigger_at,
	direction, entry::text, stop::text, target::text, COALESCE(target2::text, ''),
	deadline, evidence, evidence_other, note, owner_email, saved_at, ` + topDownPlatformColumn + `,
	` + criterionRefColumns("chart_practice_top_down")

func (s *Store) ListTopDownPractice(ctx context.Context, owner, market, symbol string, beforeID int64, limit int) ([]TopDownPracticeRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+topDownPracticeColumns+`
		FROM factortrail.chart_practice_top_down
		WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		  AND market = $2 AND symbol = $3
		  AND ($4::bigint = 0 OR id < $4)
		ORDER BY id DESC LIMIT $5`, owner, market, symbol, beforeID, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectTopDownPracticeRow)
}

func (s *Store) ListOwnedTopDownPractice(ctx context.Context, owner string) ([]TopDownPracticeRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+topDownPracticeColumns+`
		FROM factortrail.chart_practice_top_down
		WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		ORDER BY id DESC`, owner)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, collectTopDownPracticeRow)
}

func collectTopDownPracticeRow(r pgx.CollectableRow) (row TopDownPracticeRow, err error) {
	err = r.Scan(&row.ID, &row.Market, &row.Symbol, &row.HTF, &row.HTFTrend, &row.ZoneTF, &row.TriggerTF,
		&row.ZoneStartAt, &row.ZoneEndAt, &row.ZoneTop, &row.ZoneBottom, &row.TriggerAt,
		&row.Direction, &row.Entry, &row.Stop, &row.Target, &row.Target2,
		&row.Deadline, &row.Evidence, &row.EvidenceOther, &row.Note, &row.OwnerEmail, &row.SavedAt, &row.Platform,
		&row.Criterion.Key, &row.Criterion.Version)
	return row, err
}

// ListOwnedPractice returns this login's practice records and counts rows that
// predate login-scoped entry data. Legacy rows are intentionally never
// attributed to the requesting login.
func (s *Store) ListOwnedPractice(ctx context.Context, owner string) ([]PracticeRow, int, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, market, symbol, tf, kind, direction, top::text, bottom::text,
		stop::text, target::text, deadline, note, cursor_at, saved_at, owner_email, rr_side, rr_entry::text, rr_stop::text, rr_target::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text, NULL::timestamptz[], NULL::text[], NULL::jsonb, NULL::jsonb, COALESCE(ladder_target2::text, ''), NULL::jsonb
		FROM factortrail.chart_practice WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text, bottom::text,
		stop::text, target::text, deadline, note, cursor_at, saved_at, owner_email, rr_side, rr_entry::text, rr_stop::text, rr_target::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text, NULL::timestamptz[], NULL::text[], double_anchors, NULL::jsonb, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_double WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text, bottom::text, stop::text, target::text,
		deadline, note, cursor_at, saved_at, owner_email, rr_side, rr_entry::text, rr_stop::text, rr_target::text,
		cup_left_at, cup_left::text, cup_bottom_at, cup_bottom::text, cup_right_at, cup_right::text,
		cup_handle_at, cup_handle::text, NULL::timestamptz[], NULL::text[], NULL::jsonb, NULL::jsonb, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_cup_handle WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text, bottom::text, stop::text, target::text,
		deadline, note, cursor_at, saved_at, owner_email, rr_side, rr_entry::text, rr_stop::text, rr_target::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text,
		NULL::timestamptz, NULL::text, ARRAY[start_at, high_at, low_at, lower_high_at, higher_low_at],
		ARRAY[start_price::text, apex_high::text, apex_low::text, lower_high::text, higher_low::text], NULL::jsonb, NULL::jsonb, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_diamond WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
		ORDER BY id DESC`, owner)
	if err != nil {
		return nil, 0, err
	}
	owned, err := pgx.CollectRows(rows, collectPracticeRow)
	if err != nil {
		return nil, 0, err
	}
	var legacy int
	err = s.pool.QueryRow(ctx, `SELECT
		(SELECT count(*) FROM factortrail.chart_practice WHERE owner_email IS NULL OR rr_entry IS NULL) +
		(SELECT count(*) FROM factortrail.chart_practice_cup_handle WHERE owner_email IS NULL OR rr_entry IS NULL) +
		(SELECT count(*) FROM factortrail.chart_practice_diamond WHERE owner_email IS NULL OR rr_entry IS NULL)`).Scan(&legacy)
	return owned, legacy, err
}

type RRRecordPreference struct {
	RiskPercent, AccountValue string
}

func (s *Store) GetRRRecordPreference(ctx context.Context, owner string) (RRRecordPreference, error) {
	var p RRRecordPreference
	err := s.pool.QueryRow(ctx, `SELECT risk_percent::text, COALESCE(account_value::text, '')
		FROM factortrail.rr_record_preferences WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1`, owner).Scan(&p.RiskPercent, &p.AccountValue)
	if err == pgx.ErrNoRows {
		return RRRecordPreference{RiskPercent: "1"}, nil
	}
	return p, err
}

func (s *Store) SaveRRRecordPreference(ctx context.Context, owner string, p RRRecordPreference) error {
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.rr_record_preferences (owner_email, risk_percent, account_value)
		VALUES ($1, $2::text::numeric, NULLIF($3, '')::text::numeric)
		ON CONFLICT (owner_email) DO UPDATE SET risk_percent = EXCLUDED.risk_percent, account_value = EXCLUDED.account_value`,
		owner, p.RiskPercent, p.AccountValue)
	return err
}

func (s *Store) ListPractice(ctx context.Context, owner, market, symbol string) ([]PracticeRow, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at, COALESCE(owner_email, ''), COALESCE(rr_side, ''), COALESCE(rr_entry::text, ''), COALESCE(rr_stop::text, ''), COALESCE(rr_target::text, ''),
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text, NULL::timestamptz[], NULL::text[], NULL::jsonb, NULL::jsonb, COALESCE(ladder_target2::text, ''), NULL::jsonb
		FROM factortrail.chart_practice WHERE (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1 OR owner_email IS NULL) AND market = $2 AND symbol = $3
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at, COALESCE(owner_email, ''), COALESCE(rr_side, ''), COALESCE(rr_entry::text, ''), COALESCE(rr_stop::text, ''), COALESCE(rr_target::text, ''),
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text,
		NULL::timestamptz, NULL::text, NULL::timestamptz, NULL::text, NULL::timestamptz[], NULL::text[], double_anchors, NULL::jsonb, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_double WHERE (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1) AND market = $2 AND symbol = $3
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at, COALESCE(owner_email, ''), COALESCE(rr_side, ''), COALESCE(rr_entry::text, ''), COALESCE(rr_stop::text, ''), COALESCE(rr_target::text, ''),
		cup_left_at, cup_left::text, cup_bottom_at, cup_bottom::text,
		cup_right_at, cup_right::text, cup_handle_at, cup_handle::text, NULL, NULL, NULL::jsonb, NULL::jsonb, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_cup_handle WHERE (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1 OR owner_email IS NULL) AND market = $2 AND symbol = $3
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, top::text,
		bottom::text, stop::text, target::text, deadline, note, cursor_at, saved_at, COALESCE(owner_email, ''), COALESCE(rr_side, ''), COALESCE(rr_entry::text, ''), COALESCE(rr_stop::text, ''), COALESCE(rr_target::text, ''),
		NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL,
		ARRAY[start_at, high_at, low_at, lower_high_at, higher_low_at],
		ARRAY[start_price::text, apex_high::text, apex_low::text, lower_high::text, higher_low::text], NULL::jsonb, NULL::jsonb, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_diamond WHERE (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1 OR owner_email IS NULL) AND market = $2 AND symbol = $3
		UNION ALL
		SELECT id, market, symbol, tf, 'fakeout', direction, '', '', stop::text, target::text,
		deadline, note, cursor_at, saved_at, owner_email, '', '', '', '',
		NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL::jsonb, plan, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_fakeout WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1 AND market = $2 AND symbol = $3
		UNION ALL
		SELECT id, market, symbol, tf, 'liquidity_sweep', direction, '', '', stop::text, target::text,
		deadline, note, cursor_at, saved_at, owner_email, '', '', '', '',
		NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL::jsonb, plan, ''::text, NULL::jsonb
		FROM factortrail.chart_practice_liquidity_sweep WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1 AND market = $2 AND symbol = $3
		UNION ALL
		SELECT id, market, symbol, tf, kind, direction, '', '', '', '',
		deadline, note, cursor_at, saved_at, owner_email, '', '', '', '',
		NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL, NULL::jsonb, NULL::jsonb, ''::text, plan
		FROM factortrail.chart_practice_channel WHERE translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1 AND market = $2 AND symbol = $3
		ORDER BY id DESC`, owner, market, symbol)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (p PracticeRow, err error) {
		return collectPracticeRow(r)
	})
}

func collectPracticeRow(r pgx.CollectableRow) (p PracticeRow, err error) {
	var leftAt, bottomAt, rightAt, handleAt *time.Time
	var left, bottom, right, handle *string
	var times []time.Time
	var prices []string
	err = r.Scan(&p.ID, &p.Market, &p.Symbol, &p.TF, &p.Kind, &p.Direction, &p.Top,
		&p.Bottom, &p.Stop, &p.Target, &p.Deadline, &p.Note, &p.CursorAt, &p.SavedAt,
		&p.OwnerEmail, &p.RRSide, &p.RREntry, &p.RRStop, &p.RRTarget,
		&leftAt, &left, &bottomAt, &bottom, &rightAt, &right, &handleAt, &handle, &times, &prices, &p.Double, &p.Fakeout, &p.LadderTarget2, &p.Channel)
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
}
