package predictions

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"
)

const planColumns = `id, created_at, author_kind, author, symbol, tf, side, published_at, source_ref,
	entry_low::text, entry_high::text, entry_rule, stop::text, array_to_json(targets)::text, partial, expires_at, rationale, context::text, record_mode,
	COALESCE(array_to_json(ladder_prices)::text, ''), COALESCE(array_to_json(ladder_weights)::text, '')`

const insertPlanSQL = `INSERT INTO factortrail.trade_plans
	(author_kind, author, symbol, tf, side, published_at, source_ref, entry_low, entry_high, entry_rule, stop, targets, partial, expires_at, rationale, context, ladder_prices, ladder_weights)
	VALUES ($1::text, $2::text, $3::text, $4::text, $5::text, $6::timestamptz, $7::text,
		$8::text::numeric, $9::text::numeric, $10::text, $11::text::numeric, ARRAY(SELECT x::numeric FROM unnest($12::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n), $13::text, $14::timestamptz, $15::text, $16::text::jsonb,
			CASE WHEN $17::text[] IS NULL THEN NULL ELSE ARRAY(SELECT x::numeric FROM unnest($17::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n) END,
			CASE WHEN $18::text[] IS NULL THEN NULL ELSE ARRAY(SELECT x::numeric FROM unnest($18::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n) END)
	RETURNING ` + planColumns

// InsertPlan validates p, writes it and returns the stored row. created_at and
// record_mode come from the database. A constraint refusal is returned as
// *Rejected.
func (s *Store) InsertPlan(ctx context.Context, p TradePlan) (PlanRow, error) {
	if err := p.Validate(); err != nil {
		return PlanRow{}, err
	}
	var obj map[string]any
	if len(p.Context) == 0 || len(p.Context) > MaxPlanContext || json.Unmarshal(p.Context, &obj) != nil || obj == nil {
		return PlanRow{}, invalid("context must be the server's snapshot, a JSON object of at most %d bytes", MaxPlanContext)
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// A plan without a ladder passes two NULLs, so its columns stay empty.
	var ladderPrices, ladderWeights []string
	for _, l := range p.Ladder {
		ladderPrices, ladderWeights = append(ladderPrices, l.Price), append(ladderWeights, l.Weight)
	}
	row, err := scanPlan(s.pool.QueryRow(ctx, insertPlanSQL,
		p.AuthorKind, p.Author, p.Symbol, p.TF, p.Side, p.PublishedAt.UTC(), nullable(p.SourceRef),
		p.EntryLow, p.EntryHigh, p.EntryRule, p.Stop, p.Targets, p.Partial, p.ExpiresAt.UTC(), nullable(p.Rationale), string(p.Context),
		ladderPrices, ladderWeights))
	if err != nil {
		return PlanRow{}, mapError(err)
	}
	return row, nil
}

const listPlansSQL = `SELECT ` + planColumns + `
	FROM factortrail.trade_plans
	WHERE ($1::text IS NULL OR symbol = $1::text)
	  AND ($2::text IS NULL OR author_kind = $2::text)
	  AND ($3::text IS NULL OR author = $3::text)
	  AND ($4::text IS NULL OR record_mode = $4::text)
	  AND ($5::timestamptz IS NULL OR created_at >= $5::timestamptz)
	  AND ($6::timestamptz IS NULL OR created_at < $6::timestamptz)
	ORDER BY created_at DESC, id DESC
	LIMIT $7::int`

// ListPlans returns rows newest first.
func (s *Store) ListPlans(ctx context.Context, f PlanFilter) ([]PlanRow, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	limit := f.Limit
	if limit == 0 {
		limit = DefaultListLimit
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listPlansSQL,
		nullable(f.Symbol), nullable(f.AuthorKind), nullable(f.Author), nullable(f.RecordMode), f.From, f.To, limit)
	if err != nil {
		return nil, mapError(err)
	}
	defer rows.Close()
	out := []PlanRow{}
	for rows.Next() {
		row, err := scanPlan(rows)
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

func scanPlan(r pgx.Row) (PlanRow, error) {
	var row PlanRow
	var contextText, targetsJSON, ladderPrices, ladderWeights string
	err := r.Scan(&row.ID, &row.CreatedAt, &row.AuthorKind, &row.Author, &row.Symbol, &row.TF, &row.Side, &row.PublishedAt, &row.SourceRef,
		&row.EntryLow, &row.EntryHigh, &row.EntryRule, &row.Stop, &targetsJSON, &row.Partial, &row.ExpiresAt, &row.Rationale, &contextText, &row.RecordMode, &ladderPrices, &ladderWeights)
	if err != nil {
		return PlanRow{}, err
	}
	var targets []json.Number
	if err := json.Unmarshal([]byte(targetsJSON), &targets); err != nil {
		return PlanRow{}, err
	}
	for _, t := range targets {
		row.Targets = append(row.Targets, t.String())
	}
	if ladderPrices != "" {
		var prices, weights []json.Number
		if err := json.Unmarshal([]byte(ladderPrices), &prices); err != nil {
			return PlanRow{}, err
		}
		if err := json.Unmarshal([]byte(ladderWeights), &weights); err != nil || len(weights) != len(prices) {
			return PlanRow{}, fmt.Errorf("ladder weights do not match prices")
		}
		for i := range prices {
			row.Ladder = append(row.Ladder, LadderLevel{Price: prices[i].String(), Weight: weights[i].String()})
		}
	}
	row.Context = []byte(contextText)
	row.CreatedAt, row.PublishedAt, row.ExpiresAt = row.CreatedAt.UTC(), row.PublishedAt.UTC(), row.ExpiresAt.UTC()
	return row, nil
}
