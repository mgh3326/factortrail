package predictions

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/zonerecord"
)

const (
	// ZoneRecordsDefaultLimit and ZoneRecordsMaxLimit bound a page of zone
	// records.
	ZoneRecordsDefaultLimit = 50
	ZoneRecordsMaxLimit     = 200
	// zoneRecordsBound is the most records ZoneRecords reads.
	zoneRecordsBound = 5000
	// zoneIdleTimeout is how long the server waits while the lock transaction
	// is idle. zonePlanTimeout ends the exchange reads before that.
	zoneIdleTimeout = "30min"
	zonePlanTimeout = 25 * time.Minute
)

// zonePlanTxKey carries the lock transaction to the plan step.
type zonePlanTxKey struct{}

// errZoneRecordsBound reports a rule with more records than one read returns.
var errZoneRecordsBound = errors.New("too many zone records to read them all")

const zoneCandidateColumns = `c.rule, c.symbol, c.formed_open, c.confirmed_at, c.top::text, c.mid::text,
	c.bottom::text, c.stop::text, c.average::text, c.risk::text, c.stop_percent::text,
	c.first_seen_at, c.backfilled`

type zoneQuerier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

var _ zonerecord.Store = (*Store)(nil)

// ZoneState reads the latest scan and the unresolved candidates of one symbol.
func (s *Store) ZoneState(ctx context.Context, rule, symbol string) (zonerecord.SymbolState, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return zoneState(ctx, s.pool, rule, symbol)
}

func zoneState(ctx context.Context, q zoneQuerier, rule, symbol string) (zonerecord.SymbolState, error) {
	var state zonerecord.SymbolState
	var through *time.Time
	if err := q.QueryRow(ctx, `SELECT max(hours_through) FROM factortrail.zone_rule_scans
		WHERE rule = $1::text AND symbol = $2::text`, rule, symbol).Scan(&through); err != nil {
		return state, mapError(err)
	}
	if through != nil {
		state.HoursThrough = through.UTC()
	}
	rows, err := q.Query(ctx, `SELECT `+zoneCandidateColumns+`
		FROM factortrail.zone_rule_candidates c
		WHERE c.rule = $1::text AND c.symbol = $2::text AND NOT EXISTS (
			SELECT 1 FROM factortrail.zone_rule_outcomes o
			WHERE o.rule = c.rule AND o.symbol = c.symbol AND o.formed_open = c.formed_open)
		ORDER BY c.formed_open`, rule, symbol)
	if err != nil {
		return state, mapError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var c zonerecord.Candidate
		if err := rows.Scan(zoneCandidateFields(&c)...); err != nil {
			return state, mapError(err)
		}
		utcCandidate(&c)
		state.Unresolved = append(state.Unresolved, c)
	}
	if err := rows.Err(); err != nil {
		return state, mapError(err)
	}
	return state, nil
}

func zoneCandidateFields(c *zonerecord.Candidate) []any {
	return []any{&c.Rule, &c.Symbol, &c.FormedOpen, &c.ConfirmedAt, &c.Top, &c.Mid, &c.Bottom, &c.Stop,
		&c.Average, &c.Risk, &c.StopPercent, &c.FirstSeenAt, &c.Backfilled}
}

func utcCandidate(c *zonerecord.Candidate) {
	c.FormedOpen, c.ConfirmedAt, c.FirstSeenAt = c.FormedOpen.UTC(), c.ConfirmedAt.UTC(), c.FirstSeenAt.UTC()
}

// RecordZones holds the lock of rule and symbol in one transaction around the
// state read, plan and the writes. The scan row is written last. The lock ends
// by itself after zoneIdleTimeout of idleness, and plan runs under the shorter
// zonePlanTimeout.
func (s *Store) RecordZones(ctx context.Context, rule, symbol string, plan func(context.Context, zonerecord.SymbolState) (zonerecord.Batch, error)) error {
	each := func() (context.Context, context.CancelFunc) { return context.WithTimeout(ctx, operationTimeout) }
	begin, cancel := each()
	tx, err := s.pool.BeginTx(begin, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	cancel()
	if err != nil {
		return mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	locked, state, err := func() (bool, zonerecord.SymbolState, error) {
		ctx, cancel := each()
		defer cancel()
		var none zonerecord.SymbolState
		// plan reads the exchange while the transaction waits.
		if _, err := tx.Exec(ctx, "SET LOCAL idle_in_transaction_session_timeout = '"+zoneIdleTimeout+"'"); err != nil {
			return false, none, mapError(err)
		}
		var locked bool
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(
			hashtextextended('factortrail.zone-record:' || $1::text || ':' || $2::text, 0))`, rule, symbol).Scan(&locked); err != nil {
			return false, none, mapError(err)
		}
		if !locked {
			return false, none, nil
		}
		state, err := zoneState(ctx, tx, rule, symbol)
		return true, state, err
	}()
	if err != nil {
		return err
	}
	if !locked {
		return zonerecord.ErrLocked
	}
	planCtx, cancelPlan := context.WithTimeout(ctx, zonePlanTimeout)
	planCtx = context.WithValue(planCtx, zonePlanTxKey{}, tx)
	batch, err := plan(planCtx, state)
	cancelPlan()
	if err != nil {
		return err
	}

	insert := func(sql string, args ...any) error {
		ctx, cancel := each()
		defer cancel()
		_, err := tx.Exec(ctx, sql, args...)
		return mapZoneError(err)
	}
	for _, c := range batch.Candidates {
		if err := insert(`INSERT INTO factortrail.zone_rule_candidates
			(rule, symbol, formed_open, confirmed_at, top, mid, bottom, stop, average, risk, stop_percent, first_seen_at, backfilled)
			VALUES ($1::text, $2::text, $3::timestamptz, $4::timestamptz, $5::text::numeric, $6::text::numeric,
				$7::text::numeric, $8::text::numeric, $9::text::numeric, $10::text::numeric, $11::text::numeric,
				$12::timestamptz, $13::boolean)
			ON CONFLICT (rule, symbol, formed_open) DO NOTHING`,
			c.Rule, c.Symbol, c.FormedOpen, c.ConfirmedAt, c.Top, c.Mid, c.Bottom, c.Stop, c.Average, c.Risk,
			c.StopPercent, c.FirstSeenAt, c.Backfilled); err != nil {
			return err
		}
	}
	for _, o := range batch.Outcomes {
		executions, err := json.Marshal(o.Executions)
		if err != nil {
			return errors.New("zone executions could not be encoded")
		}
		if err := insert(`INSERT INTO factortrail.zone_rule_outcomes
			(rule, symbol, formed_open, state, exit, touch_open, t1, reward, eligible, reason, gross_r, net_r, executions, resolved_as_of)
			VALUES ($1::text, $2::text, $3::timestamptz, $4::text, $5::text, $6::timestamptz, $7::text::numeric,
				$8::text::numeric, $9::boolean, $10::text, $11::text::numeric, $12::text::numeric, $13::text::jsonb,
				$14::timestamptz)
			ON CONFLICT (rule, symbol, formed_open) DO NOTHING`,
			o.Rule, o.Symbol, o.FormedOpen, o.State, nullable(o.Exit), o.TouchOpen, o.T1, o.Reward, o.Eligible, o.Reason,
			nullable(o.GrossR), nullable(o.NetR), string(executions), o.ResolvedAsOf); err != nil {
			return err
		}
	}
	if err := insert(`INSERT INTO factortrail.zone_rule_scans (rule, symbol, hours_through)
		VALUES ($1::text, $2::text, $3::timestamptz)
		ON CONFLICT (rule, symbol, hours_through) DO NOTHING`, rule, symbol, batch.HoursThrough); err != nil {
		return err
	}
	commit, cancel := each()
	defer cancel()
	if err := tx.Commit(commit); err != nil {
		return mapError(err)
	}
	return nil
}

// mapZoneError is mapError for an insert, which also succeeds.
func mapZoneError(err error) error {
	if err == nil {
		return nil
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) && pgErr.ConstraintName != "" {
		return &Rejected{Constraint: pgErr.ConstraintName}
	}
	return mapError(err)
}

// ListZoneRecords returns a page of candidates of rule, with their outcomes
// when they have one, newest formation first and by symbol within one hour.
// Pass the returned cursor to get the next page; it is nil after the last one.
func (s *Store) ListZoneRecords(ctx context.Context, rule string, after *zonerecord.Cursor, limit int) ([]zonerecord.Record, *zonerecord.Cursor, error) {
	if limit == 0 {
		limit = ZoneRecordsDefaultLimit
	}
	if rule == "" || limit < 1 || limit > ZoneRecordsMaxLimit {
		return nil, nil, ErrInvalid
	}
	var formed *time.Time
	var symbol string
	if after != nil {
		formed, symbol = &after.FormedOpen, after.Symbol
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// One row over the limit tells whether a next page exists.
	out, err := queryZoneRecords(ctx, s.pool, `c.rule = $1::text AND ($2::timestamptz IS NULL OR c.formed_open < $2::timestamptz
			OR (c.formed_open = $2::timestamptz AND c.symbol > $3::text))
		ORDER BY c.formed_open DESC, c.symbol
		LIMIT $4::int`, rule, formed, symbol, limit+1)
	if err != nil {
		return nil, nil, err
	}
	if len(out) <= limit {
		return out, nil, nil
	}
	out = out[:limit]
	last := out[limit-1]
	return out, &zonerecord.Cursor{FormedOpen: last.FormedOpen, Symbol: last.Symbol}, nil
}

// ZoneRecords returns every record of rule, newest formation first and by
// symbol within one hour. With more than 5,000 it returns an error: a partial
// list would give wrong totals.
func (s *Store) ZoneRecords(ctx context.Context, rule string) ([]zonerecord.Record, error) {
	return s.zoneRecordsWithin(ctx, rule, zoneRecordsBound)
}

func (s *Store) zoneRecordsWithin(ctx context.Context, rule string, bound int) ([]zonerecord.Record, error) {
	if rule == "" {
		return nil, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// One row over the bound tells that there are too many.
	out, err := queryZoneRecords(ctx, s.pool, `c.rule = $1::text ORDER BY c.formed_open DESC, c.symbol LIMIT $2::int`, rule, bound+1)
	if err != nil {
		return nil, err
	}
	if len(out) > bound {
		return nil, errZoneRecordsBound
	}
	return out, nil
}

// ZoneRecord returns the record of one zone, and false without one.
func (s *Store) ZoneRecord(ctx context.Context, rule, symbol string, formed time.Time) (zonerecord.Record, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	out, err := queryZoneRecords(ctx, s.pool, `c.rule = $1::text AND c.symbol = $2::text AND c.formed_open = $3::timestamptz`,
		rule, symbol, formed)
	if err != nil || len(out) == 0 {
		return zonerecord.Record{}, false, err
	}
	return out[0], true, nil
}

// ReadZoneRecordList reads the latest scans and every record of rule in one
// read-only snapshot, newest formation first and by symbol within one hour.
// With more than 5,000 records it returns an error: a partial list would give
// wrong totals.
func (s *Store) ReadZoneRecordList(ctx context.Context, rule string) ([]zonerecord.Record, map[string]time.Time, error) {
	if rule == "" {
		return nil, nil, ErrInvalid
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, nil, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	scans, err := lastZoneScans(ctx, tx, rule)
	if err != nil {
		return nil, nil, err
	}
	records, err := queryZoneRecords(ctx, tx, `c.rule = $1::text ORDER BY c.formed_open DESC, c.symbol LIMIT $2::int`, rule, zoneRecordsBound+1)
	if err != nil {
		return nil, nil, err
	}
	if len(records) > zoneRecordsBound {
		return nil, nil, errZoneRecordsBound
	}
	return records, scans, nil
}

// queryZoneRecords reads candidates joined with their outcomes. rest is the
// text after WHERE.
func queryZoneRecords(ctx context.Context, q zoneQuerier, rest string, args ...any) ([]zonerecord.Record, error) {
	rows, err := q.Query(ctx, `SELECT `+zoneCandidateColumns+`,
			o.state, o.exit, o.touch_open, o.t1::text, o.reward::text, o.eligible, o.reason,
			o.gross_r::text, o.net_r::text, o.executions::text, o.resolved_as_of, o.recorded_at
		FROM factortrail.zone_rule_candidates c
		LEFT JOIN factortrail.zone_rule_outcomes o
			ON o.rule = c.rule AND o.symbol = c.symbol AND o.formed_open = c.formed_open
		WHERE `+rest, args...)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := []zonerecord.Record{}
	for rows.Next() {
		record, err := scanZoneRecord(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, record)
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return out, nil
}

func scanZoneRecord(rows pgx.Rows) (zonerecord.Record, error) {
	var record zonerecord.Record
	var state, exit, t1, reward, reason, grossR, netR, executions *string
	var eligible *bool
	var touch, resolved, recorded *time.Time
	fields := append(zoneCandidateFields(&record.Candidate),
		&state, &exit, &touch, &t1, &reward, &eligible, &reason, &grossR, &netR, &executions, &resolved, &recorded)
	if err := rows.Scan(fields...); err != nil {
		return record, mapError(err)
	}
	utcCandidate(&record.Candidate)
	if state == nil {
		return record, nil
	}
	// A joined outcome row has every column that is NOT NULL.
	o := &zonerecord.Outcome{
		Rule: record.Rule, Symbol: record.Symbol, FormedOpen: record.FormedOpen,
		State: *state, Exit: orEmpty(exit), T1: *t1, Reward: *reward, Eligible: *eligible, Reason: *reason,
		GrossR: orEmpty(grossR), NetR: orEmpty(netR), ResolvedAsOf: resolved.UTC(), RecordedAt: recorded.UTC(),
	}
	if touch != nil {
		at := touch.UTC()
		o.TouchOpen = &at
	}
	if err := json.Unmarshal([]byte(*executions), &o.Executions); err != nil {
		return record, errors.New("stored zone executions could not be decoded")
	}
	record.Outcome = o
	return record, nil
}

func orEmpty(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// LastZoneScans returns the latest hour looked at for each symbol of rule.
func (s *Store) LastZoneScans(ctx context.Context, rule string) (map[string]time.Time, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return lastZoneScans(ctx, s.pool, rule)
}

func lastZoneScans(ctx context.Context, q zoneQuerier, rule string) (map[string]time.Time, error) {
	rows, err := q.Query(ctx, `SELECT symbol, max(hours_through) FROM factortrail.zone_rule_scans
		WHERE rule = $1::text GROUP BY symbol`, rule)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var symbol string
		var through time.Time
		if err := rows.Scan(&symbol, &through); err != nil {
			return nil, mapError(err)
		}
		out[symbol] = through.UTC()
	}
	if err := rows.Err(); err != nil {
		return nil, mapError(err)
	}
	return out, nil
}
