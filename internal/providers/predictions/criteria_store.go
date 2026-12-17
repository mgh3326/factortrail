package predictions

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

const criterionColumns = `v.criterion_id, v.version, v.created_at, v.strategy_id,
	v.concept, v.markets, v.watched_symbols, v.timeframes, v.conditions,
	v.entry_rule, v.stop_rule, v.targets, v.risk_kind, v.risk_value, v.mock_account, v.state, v.note,
	v.stop_trigger, v.stop_buffer, v.partial, v.entry_ladder`

func readCriterion(row pgx.Row, key string) (CriterionVersion, error) {
	v := CriterionVersion{CriterionDraft: CriterionDraft{Key: key}}
	err := row.Scan(criterionScanFields(&v)...)
	return v, err
}

func criterionScanFields(v *CriterionVersion) []any {
	return []any{&v.CriterionID, &v.Version, &v.CreatedAt, &v.StrategyID,
		&v.Concept, &v.Markets, &v.WatchedSymbols, &v.Timeframes, &v.Conditions,
		&v.EntryRule, &v.StopRule, &v.Targets, &v.Risk.Kind, &v.Risk.Value, &v.MockAccount, &v.State, &v.Note,
		&v.StopTrigger, &v.StopBuffer, &v.Partial, &v.EntryLadder}
}

func (s *Store) SaveCriterion(ctx context.Context, draft CriterionDraft) (CriterionVersion, error) {
	if err := draft.Validate(); err != nil {
		return CriterionVersion{}, err
	}
	draft = draft.WithRuleDefaults()
	return s.appendCriterion(ctx, draft.Key, true, func(ctx context.Context, tx pgx.Tx, id int64) pgx.Row {
		return tx.QueryRow(ctx, `INSERT INTO factortrail.criterion_versions AS v
			(criterion_id, version, concept, markets, watched_symbols, timeframes, conditions,
			entry_rule, stop_rule, targets, risk_kind, risk_value, mock_account, state, note,
			stop_trigger, stop_buffer, partial, entry_ladder)
			VALUES ($1, COALESCE((SELECT MAX(version) FROM factortrail.criterion_versions WHERE criterion_id = $1), 0) + 1,
				$2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, COALESCE($18::jsonb, 'null'::jsonb))
			RETURNING `+criterionColumns, id, draft.Concept, draft.Markets, draft.WatchedSymbols, draft.Timeframes,
			draft.Conditions, draft.EntryRule, draft.StopRule, draft.Targets, draft.Risk.Kind, draft.Risk.Value,
			draft.MockAccount, draft.State, draft.Note, draft.StopTrigger, draft.StopBuffer, draft.Partial, draft.EntryLadder)
	})
}

func (s *Store) SetCriterionState(ctx context.Context, key, state string) (CriterionVersion, error) {
	if !criterionKeyPattern.MatchString(key) {
		return CriterionVersion{}, CriterionInvalidArgument
	}
	if !ValidCriterionState(state) {
		return CriterionVersion{}, CriterionInvalidState
	}
	return s.appendCriterion(ctx, key, false, func(ctx context.Context, tx pgx.Tx, id int64) pgx.Row {
		return tx.QueryRow(ctx, `INSERT INTO factortrail.criterion_versions AS v
			(criterion_id, version, concept, markets, watched_symbols, timeframes, conditions,
			entry_rule, stop_rule, targets, risk_kind, risk_value, mock_account, state, note,
			stop_trigger, stop_buffer, partial, entry_ladder)
			SELECT criterion_id, version + 1, concept, markets, watched_symbols, timeframes, conditions,
				entry_rule, stop_rule, targets, risk_kind, risk_value, mock_account, $2, note,
				stop_trigger, stop_buffer, partial, entry_ladder
			FROM factortrail.criterion_versions WHERE criterion_id = $1
			ORDER BY version DESC LIMIT 1
			RETURNING `+criterionColumns, id, state)
	})
}

func (s *Store) appendCriterion(ctx context.Context, key string, create bool, appendVersion func(context.Context, pgx.Tx, int64) pgx.Row) (CriterionVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return CriterionVersion{}, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	// A lock per key serializes appends, including the first save and state changes.
	// It does not require UPDATE privileges on either append-only table.
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1718895474, hashtext($1))", key); err != nil {
		return CriterionVersion{}, err
	}
	if create {
		if _, err := tx.Exec(ctx, "INSERT INTO factortrail.criteria (key) VALUES ($1) ON CONFLICT (key) DO NOTHING", key); err != nil {
			return CriterionVersion{}, err
		}
	}
	var id int64
	err = tx.QueryRow(ctx, "SELECT id FROM factortrail.criteria WHERE key = $1", key).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return CriterionVersion{}, CriterionNotFound
	}
	if err != nil {
		return CriterionVersion{}, err
	}
	version, err := readCriterion(appendVersion(ctx, tx, id), key)
	if errors.Is(err, pgx.ErrNoRows) {
		return CriterionVersion{}, CriterionNotFound
	}
	if err != nil {
		return CriterionVersion{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return CriterionVersion{}, err
	}
	return version, nil
}

// GetCriterion returns the requested version, or the latest when version is zero.
func (s *Store) GetCriterion(ctx context.Context, key string, version int) (CriterionVersion, error) {
	if !criterionKeyPattern.MatchString(key) || version < 0 || int64(version) > 2147483647 {
		return CriterionVersion{}, CriterionInvalidArgument
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	result, err := readCriterion(s.pool.QueryRow(ctx, `SELECT `+criterionColumns+`
		FROM factortrail.criteria c JOIN factortrail.criterion_versions v ON v.criterion_id = c.id
		WHERE c.key = $1 AND ($2 = 0 OR v.version = $2) ORDER BY v.version DESC LIMIT 1`, key, version), key)
	if errors.Is(err, pgx.ErrNoRows) {
		return CriterionVersion{}, CriterionNotFound
	}
	return result, err
}

// ListCriteria returns the latest version of every criterion in key order.
func (s *Store) ListCriteria(ctx context.Context) ([]CriterionVersion, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT c.key, `+criterionColumns+`
		FROM factortrail.criteria c CROSS JOIN LATERAL (
			SELECT * FROM factortrail.criterion_versions WHERE criterion_id = c.id ORDER BY version DESC LIMIT 1
		) v ORDER BY c.key`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (v CriterionVersion, err error) {
		err = r.Scan(append([]any{&v.Key}, criterionScanFields(&v)...)...)
		return v, err
	})
}
