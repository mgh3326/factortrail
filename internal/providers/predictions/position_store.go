package predictions

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const positionColumns = `id, position_id, created_at, type, actor, chart_market, symbol, tf,
	COALESCE(side, ''), COALESCE(quantity::text, ''), COALESCE(notional::text, ''), COALESCE(entry_kind, ''),
	COALESCE(array_to_json(ladder_prices)::text, ''), COALESCE(array_to_json(ladder_weights)::text, ''),
	COALESCE(plan_id, 0), COALESCE(price::text, ''), COALESCE(fraction::text, ''), COALESCE(note, '')`

const insertPositionEventSQL = `INSERT INTO factortrail.position_events
	(position_id, type, actor, chart_market, symbol, tf, side, quantity, notional, entry_kind, ladder_prices, ladder_weights, plan_id, price, fraction, note)
	VALUES ($1::bigint, $2::text, $3::text, $4::text, $5::text, $6::text, $7::text, $8::text::numeric, $9::text::numeric, $10::text,
		CASE WHEN $11::text[] IS NULL THEN NULL ELSE ARRAY(SELECT x::numeric FROM unnest($11::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n) END,
		CASE WHEN $12::text[] IS NULL THEN NULL ELSE ARRAY(SELECT x::numeric FROM unnest($12::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n) END,
		$13::bigint, $14::text::numeric, $15::text::numeric, $16::text)
	RETURNING ` + positionColumns

// positionLockBase keeps a position's advisory lock apart from every other
// advisory key this schema uses.
const positionLockBase int64 = 0x7a_0000_0000_0000

// AppendPositionEvents validates and writes events in one transaction and
// returns the stored rows in order. The first event may be an open event; the
// events after it that carry no PositionID then belong to the position it
// starts, so a position can be opened with its stop and target in one step.
// Events on an existing position are written under that position's advisory
// lock, so two actions on one position never interleave. created_at comes
// from the database clock. A constraint refusal, including an event after a
// close or on an unknown position, is returned as *Rejected.
func (s *Store) AppendPositionEvents(ctx context.Context, events []PositionEvent) ([]PositionEventRow, error) {
	if len(events) == 0 || len(events) > 8 {
		return nil, invalid("1 to 8 events per call")
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var out []PositionEventRow
	var opened int64
	for i, ev := range events {
		if ev.Type != EventOpen && ev.PositionID == 0 && i > 0 && opened > 0 {
			ev.PositionID = opened
		}
		if err := ev.Validate(); err != nil {
			return nil, err
		}
		var positionID *int64
		if ev.Type != EventOpen {
			if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", positionLockBase+ev.PositionID); err != nil {
				return nil, mapError(err)
			}
			id := ev.PositionID
			positionID = &id
		}
		var ladderPrices, ladderWeights []string
		for _, l := range ev.Ladder {
			ladderPrices, ladderWeights = append(ladderPrices, l.Price), append(ladderWeights, l.Weight)
		}
		var planID *int64
		if ev.PlanID != 0 {
			id := ev.PlanID
			planID = &id
		}
		row, err := scanPositionEvent(tx.QueryRow(ctx, insertPositionEventSQL,
			positionID, ev.Type, ev.Actor, ev.ChartMarket, ev.Symbol, ev.TF, nullable(ev.Side), nullable(ev.Quantity), nullable(ev.Notional), nullable(ev.EntryKind),
			ladderPrices, ladderWeights, planID, nullable(ev.Price), nullable(ev.Fraction), nullable(ev.Note)))
		if err != nil {
			return nil, mapError(err)
		}
		if ev.Type == EventOpen {
			opened = row.ID
		}
		out = append(out, row)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapError(err)
	}
	return out, nil
}

const listPositionsSQL = `SELECT ` + positionColumns + `
	FROM factortrail.position_events
	WHERE position_id IN (
		SELECT id FROM factortrail.position_events
		WHERE type = 'open'
		  AND ($1::text IS NULL OR symbol = $1::text)
		  AND ($2::bigint IS NULL OR id = $2::bigint)
		  AND ($4::text IS NULL OR translate(actor, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $4::text)
		ORDER BY id DESC
		LIMIT $3::int)
	ORDER BY position_id DESC, id ASC
	LIMIT 5000`

const listPositionsByActorSQL = `SELECT ` + positionColumns + `
	FROM factortrail.position_events
	WHERE position_id IN (
		SELECT id FROM factortrail.position_events WHERE type = 'open'
		  AND translate(actor, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz') = $1
	)
	ORDER BY position_id DESC, id ASC`

// ListPositions returns the events of the newest positions that match f, the
// newest position first and each position's events in the order they were
// written.
func (s *Store) ListPositions(ctx context.Context, f PositionFilter) ([]PositionEventRow, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultPositions
	}
	var id *int64
	if f.PositionID != 0 {
		v := f.PositionID
		id = &v
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listPositionsSQL, nullable(f.Symbol), id, limit, nullable(f.Actor))
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := []PositionEventRow{}
	for rows.Next() {
		row, err := scanPositionEvent(rows)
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

// ListPositionsByActor returns all position event chains owned by actor.
func (s *Store) ListPositionsByActor(ctx context.Context, actor string) ([]PositionEventRow, error) {
	if actor == "" || len(actor) > MaxActor {
		return nil, invalid("actor is required, at most %d bytes", MaxActor)
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listPositionsByActorSQL, actor)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	var out []PositionEventRow
	for rows.Next() {
		row, err := scanPositionEvent(rows)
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

func scanPositionEvent(r pgx.Row) (PositionEventRow, error) {
	var row PositionEventRow
	var ladderPrices, ladderWeights string
	err := r.Scan(&row.ID, &row.PositionID, &row.CreatedAt, &row.Type, &row.Actor, &row.ChartMarket, &row.Symbol, &row.TF,
		&row.Side, &row.Quantity, &row.Notional, &row.EntryKind, &ladderPrices, &ladderWeights,
		&row.PlanID, &row.Price, &row.Fraction, &row.Note)
	if err != nil {
		return PositionEventRow{}, err
	}
	if ladderPrices != "" {
		var prices, weights []json.Number
		if err := json.Unmarshal([]byte(ladderPrices), &prices); err != nil {
			return PositionEventRow{}, err
		}
		if err := json.Unmarshal([]byte(ladderWeights), &weights); err != nil || len(weights) != len(prices) {
			return PositionEventRow{}, fmt.Errorf("ladder weights do not match prices")
		}
		for i := range prices {
			row.Ladder = append(row.Ladder, LadderLevel{Price: prices[i].String(), Weight: weights[i].String()})
		}
	}
	row.CreatedAt = row.CreatedAt.UTC()
	return row, nil
}
