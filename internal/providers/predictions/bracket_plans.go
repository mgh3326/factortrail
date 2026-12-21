package predictions

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/factortrail/internal/bracketplans"
)

const bracketPlanSelect = `
SELECT p.plan_id::text, p.version, p.created_at, p.created_by, p.account, p.market,
       p.venue, p.symbol, p.side, p.quantity, p.entry_type, p.entry_price, p.entry_trigger,
       p.stop_price, p.target_price, p.valid_until,
       COALESCE(a.approval_id::text, ''), COALESCE(a.approved_by, ''), a.approved_at,
       COALESCE(a.channel, ''), COALESCE(a.plan_sha256, ''), COALESCE(e.event_type, '')
FROM (
    SELECT DISTINCT ON (plan_id) *
    FROM factortrail.bracket_plans
    WHERE ($1 = '' OR plan_id = NULLIF($1, '')::uuid) AND ($3::integer = 0 OR version = $3)
    ORDER BY plan_id, version DESC
) p
LEFT JOIN factortrail.bracket_plan_approvals a ON a.plan_id = p.plan_id AND a.plan_version = p.version
LEFT JOIN factortrail.bracket_plan_events e ON e.plan_id = p.plan_id
WHERE ($2 = '' OR p.account = $2)`

func scanBracketPlan(row pgx.Row, at time.Time) (bracketplans.Plan, error) {
	var p bracketplans.Plan
	var a bracketplans.Approval
	var approvedAt *time.Time
	var event string
	err := row.Scan(&p.ID, &p.Version, &p.CreatedAt, &p.CreatedBy, &p.Account, &p.Market,
		&p.Venue, &p.Symbol, &p.Side, &p.Quantity, &p.Entry.Type, &p.Entry.Price, &p.Entry.Trigger,
		&p.StopPrice, &p.TargetPrice, &p.ValidUntil,
		&a.ID, &a.By, &approvedAt, &a.Channel, &a.PlanSHA256, &event)
	if err != nil {
		return p, err
	}
	p.CreatedAt, p.ValidUntil = p.CreatedAt.UTC(), p.ValidUntil.UTC()
	p.State = bracketplans.Draft
	if approvedAt != nil {
		a.At, a.PlanVersion = approvedAt.UTC(), p.Version
		p.Approval, p.State = &a, bracketplans.Approved
	}
	if !at.Before(p.ValidUntil) {
		p.State = bracketplans.Expired
	}
	if event != "" {
		p.State = event
	}
	return p, nil
}

// lockBracketPlan serializes edits, approvals and terminal events for one plan.
func lockBracketPlan(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(hashtextextended('factortrail.bracket-plan:' || $1, 0))", id)
	return err
}

func bracketPlanID(raw string) (string, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil || id.String() != raw {
		return "", bracketplans.ErrInvalid
	}
	return id.String(), nil
}

func latestBracketPlan(ctx context.Context, tx pgx.Tx, id string, at time.Time) (bracketplans.Plan, error) {
	p, err := scanBracketPlan(tx.QueryRow(ctx, bracketPlanSelect, id, "", 0), at)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, bracketplans.ErrNotFound
	}
	return p, err
}

func bracketOperator(actor string) bool {
	return len(actor) <= 320 && strings.HasPrefix(actor, "operator:") && strings.TrimSpace(strings.TrimPrefix(actor, "operator:")) != ""
}

func activeBracketPlan(p bracketplans.Plan) bool {
	return p.State == bracketplans.Draft || p.State == bracketplans.Approved
}

// SaveBracketPlan creates a draft at the client-generated ID or appends a new version to an active plan.
// Edits use the caller's expected version to prevent overwriting concurrent work.
func (s *Store) SaveBracketPlan(ctx context.Context, id string, expected int, terms bracketplans.Terms, actor string) (bracketplans.Review, error) {
	var empty bracketplans.Review
	if !bracketOperator(actor) || expected < 0 {
		return empty, bracketplans.ErrInvalid
	}
	id, err := bracketPlanID(id)
	if err != nil {
		return empty, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return empty, err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockBracketPlan(ctx, tx, id); err != nil {
		return empty, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	terms.ValidUntil = terms.ValidUntil.UTC().Truncate(time.Microsecond)
	if expected == 0 {
		original, err := scanBracketPlan(tx.QueryRow(ctx, bracketPlanSelect, id, "", 1), now)
		switch {
		case err == nil:
			if original.CreatedBy != actor || original.Terms != terms {
				return empty, bracketplans.ErrConflict
			}
			return original.ReviewForApproval()
		case !errors.Is(err, pgx.ErrNoRows):
			return empty, err
		}
	}
	if err := terms.Validate(now); err != nil {
		return empty, err
	}
	if expected > 0 {
		current, err := latestBracketPlan(ctx, tx, id, now)
		if err != nil {
			return empty, err
		}
		if current.Version != expected {
			return empty, bracketplans.ErrConflict
		}
		if !activeBracketPlan(current) {
			return empty, bracketplans.ErrInactive
		}
	}
	p := bracketplans.Plan{ID: id, Version: expected + 1, Terms: terms, CreatedAt: now, CreatedBy: actor}
	review, err := p.ReviewForApproval()
	if err != nil {
		return empty, err
	}
	_, err = tx.Exec(ctx, `
		INSERT INTO factortrail.bracket_plans (
		    plan_id, version, created_at, created_by, account, market, venue, symbol, side,
		    quantity, entry_type, entry_price, entry_trigger, stop_price, target_price, valid_until
		) VALUES ($1::text::uuid,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16)`,
		p.ID, p.Version, p.CreatedAt, p.CreatedBy, p.Account, p.Market, p.Venue, p.Symbol, p.Side,
		p.Quantity, p.Entry.Type, p.Entry.Price, p.Entry.Trigger, p.StopPrice, p.TargetPrice, p.ValidUntil)
	if err != nil {
		return empty, err
	}
	if err := tx.Commit(ctx); err != nil {
		return empty, err
	}
	return review, nil
}

func (s *Store) ApproveBracketPlan(ctx context.Context, id string, version int, sha, actor, channel string) (bracketplans.Approval, error) {
	var a bracketplans.Approval
	if !bracketOperator(actor) || (channel != "board" && channel != "pickle") || version < 1 {
		return a, bracketplans.ErrInvalid
	}
	err := s.withLatestBracketPlan(ctx, id, func(ctx context.Context, tx pgx.Tx, p bracketplans.Plan, now time.Time) error {
		review, err := p.ReviewForApproval()
		if err != nil {
			return err
		}
		if p.Version != version || review.SHA256 != sha {
			return bracketplans.ErrConflict
		}
		if !activeBracketPlan(p) {
			return bracketplans.ErrInactive
		}
		if channel == "pickle" && p.Account != bracketplans.MockAccount {
			return bracketplans.ErrPickleLiveApproval
		}
		if p.Approval != nil {
			a = *p.Approval
			return nil
		}
		a = bracketplans.Approval{
			ID: uuid.NewString(), By: actor, At: now, Channel: channel,
			PlanVersion: version, PlanSHA256: sha,
		}
		_, err = tx.Exec(ctx, `
			INSERT INTO factortrail.bracket_plan_approvals
			    (approval_id, plan_id, plan_version, plan_sha256, approved_by, channel, approved_at)
			VALUES ($1::text::uuid,$2::text::uuid,$3,$4,$5,$6,$7)`, a.ID, p.ID, version, sha, actor, channel, now)
		return err
	})
	return a, err
}

func (s *Store) CancelBracketPlan(ctx context.Context, id, actor string) error {
	if !bracketOperator(actor) {
		return bracketplans.ErrInvalid
	}
	return s.withLatestBracketPlan(ctx, id, func(ctx context.Context, tx pgx.Tx, p bracketplans.Plan, now time.Time) error {
		if p.State == bracketplans.Cancelled {
			return nil
		}
		if !activeBracketPlan(p) {
			return bracketplans.ErrInactive
		}
		return appendBracketPlanEvent(ctx, tx, p, bracketplans.Cancelled, actor, now)
	})
}

// RecordBracketPlanExpiry persists expiry for housekeeping. Readers apply the
// deadline independently, so an expiry job cannot extend plan validity.
func (s *Store) RecordBracketPlanExpiry(ctx context.Context, id string, version int) error {
	return s.withLatestBracketPlan(ctx, id, func(ctx context.Context, tx pgx.Tx, p bracketplans.Plan, now time.Time) error {
		if p.Version != version {
			return bracketplans.ErrConflict
		}
		if p.State != bracketplans.Expired {
			return bracketplans.ErrInactive
		}
		return appendBracketPlanEvent(ctx, tx, p, bracketplans.Expired, "system", now)
	})
}

func appendBracketPlanEvent(ctx context.Context, tx pgx.Tx, p bracketplans.Plan, state, actor string, at time.Time) error {
	_, err := tx.Exec(ctx, `
		INSERT INTO factortrail.bracket_plan_events (plan_id, plan_version, event_type, recorded_by, recorded_at)
		VALUES ($1::text::uuid,$2,$3,$4,$5) ON CONFLICT (plan_id) DO NOTHING`, p.ID, p.Version, state, actor, at)
	return err
}

func (s *Store) withLatestBracketPlan(ctx context.Context, id string, apply func(context.Context, pgx.Tx, bracketplans.Plan, time.Time) error) error {
	id, err := bracketPlanID(id)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := lockBracketPlan(ctx, tx, id); err != nil {
		return err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	p, err := latestBracketPlan(ctx, tx, id, now)
	if err != nil {
		return err
	}
	if err := apply(ctx, tx, p, now); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (s *Store) ListBracketPlans(ctx context.Context, account string, at time.Time) ([]bracketplans.Plan, error) {
	return s.listBracketPlans(ctx, at, bracketPlanSelect+` ORDER BY p.plan_id`, "", account, 0)
}

// ListExecutableBracketPlans filters for execution eligibility before paging.
// A zero limit preserves the original unpaged feed for older consumers.
func (s *Store) ListExecutableBracketPlans(ctx context.Context, account, cursor string, limit int, at time.Time) ([]bracketplans.Plan, error) {
	return s.listBracketPlans(ctx, at, bracketPlanSelect+`
		AND ($4 = '' OR p.plan_id > NULLIF($4, '')::uuid)
		AND e.event_type IS NULL AND p.valid_until > $5
		AND (p.account = 'kis_mock' OR a.approval_id IS NOT NULL)
		ORDER BY p.plan_id LIMIT NULLIF($6::integer, 0)`, "", account, 0, cursor, at, limit)
}

func (s *Store) listBracketPlans(ctx context.Context, at time.Time, query string, args ...any) ([]bracketplans.Plan, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	plans := make([]bracketplans.Plan, 0)
	for rows.Next() {
		p, err := scanBracketPlan(rows, at)
		if err != nil {
			return nil, err
		}
		plans = append(plans, p)
	}
	return plans, rows.Err()
}
