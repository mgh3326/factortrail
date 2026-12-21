package predictions

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/bracketplans"
)

const bracketPlanMigration = "0038_bracket_plans"

func TestBracketPlanDBLifecycle(t *testing.T) {
	s, _ := migratedThrough(t, bracketPlanMigration)
	ctx := context.Background()
	const actor = "operator:owner@example.com"
	terms := bracketplans.Terms{
		Account: "kis_live", Market: "kr", Venue: "KRX", Symbol: "005930",
		Side: "buy", Quantity: "2", Entry: bracketplans.Entry{Type: "limit", Trigger: "none", Price: "100"},
		StopPrice: "99", TargetPrice: "101", ValidUntil: time.Now().Add(time.Hour),
	}
	first, err := s.SaveBracketPlan(ctx, "", 0, terms, actor)
	if err != nil || first.Version != 1 || len(first.SHA256) != 64 || first.CanonicalPlan == "" {
		t.Fatalf("create: %+v %v", first, err)
	}
	current := func() bracketplans.Plan {
		t.Helper()
		plans, err := s.ListBracketPlans(ctx, terms.Account, time.Now())
		if err != nil || len(plans) != 1 {
			t.Fatalf("list: %+v %v", plans, err)
		}
		return plans[0]
	}
	if p := current(); p.State != bracketplans.Draft || p.Approval != nil {
		t.Fatalf("new plan: %+v", p)
	}
	if _, err := s.ApproveBracketPlan(ctx, first.ID, first.Version, "wrong", actor, "pickle"); !errors.Is(err, bracketplans.ErrConflict) {
		t.Fatalf("wrong hash approval: %v", err)
	}
	approval, err := s.ApproveBracketPlan(ctx, first.ID, first.Version, first.SHA256, actor, "pickle")
	if err != nil || approval.PlanSHA256 != first.SHA256 || approval.By != actor || approval.Channel != "pickle" {
		t.Fatalf("approve: %+v %v", approval, err)
	}
	retry, err := s.ApproveBracketPlan(ctx, first.ID, first.Version, first.SHA256, actor, "pickle")
	if err != nil || retry != approval {
		t.Fatalf("approval retry: %+v %v", retry, err)
	}
	p := current()
	reread, err := p.ReviewForApproval()
	if err != nil || reread != first || p.State != bracketplans.Approved || p.Approval == nil {
		t.Fatalf("approval round trip: %+v, %+v, %v", p, reread, err)
	}
	terms.TargetPrice = "102"
	second, err := s.SaveBracketPlan(ctx, first.ID, first.Version, terms, actor)
	if err != nil || second.Version != 2 || second.SHA256 == first.SHA256 {
		t.Fatalf("edit: %+v %v", second, err)
	}
	if _, err := s.ApproveBracketPlan(ctx, first.ID, first.Version, first.SHA256, actor, "pickle"); !errors.Is(err, bracketplans.ErrConflict) {
		t.Fatalf("stale approval: %v", err)
	}
	if p := current(); p.State != bracketplans.Draft || p.Approval != nil || p.Version != second.Version {
		t.Fatalf("edited plan: %+v", p)
	}
	expired, err := s.ListBracketPlans(ctx, terms.Account, terms.ValidUntil)
	if err != nil || len(expired) != 1 || expired[0].State != bracketplans.Expired {
		t.Fatalf("deadline: %+v %v", expired, err)
	}

	if err := s.CancelBracketPlan(ctx, first.ID, actor); err != nil {
		t.Fatal(err)
	}
	if err := s.CancelBracketPlan(ctx, first.ID, actor); err != nil {
		t.Fatalf("cancel retry: %v", err)
	}
	if p := current(); p.State != bracketplans.Cancelled {
		t.Fatalf("cancelled plan: %+v", p)
	}
	if _, err := s.ApproveBracketPlan(ctx, second.ID, second.Version, second.SHA256, actor, "pickle"); !errors.Is(err, bracketplans.ErrInactive) {
		t.Fatalf("cancelled approval: %v", err)
	}

	for _, table := range []string{"bracket_plans", "bracket_plan_approvals", "bracket_plan_events"} {
		for _, query := range []string{
			"UPDATE factortrail." + table + " SET plan_id = plan_id",
			"DELETE FROM factortrail." + table,
			"TRUNCATE factortrail." + table + " CASCADE",
		} {
			_, err := s.pool.Exec(ctx, query)
			var pgErr *pgconn.PgError
			if !errors.As(err, &pgErr) || pgErr.Code != "55000" {
				t.Fatalf("%s: expected append-only trigger, got %v", query, err)
			}
		}
	}
	if err := s.MigrateDown(ctx, bracketPlanMigration); err == nil {
		t.Fatal("rollback accepted bracket plan history")
	}
}

func TestBracketPlanDBRecordExpiry(t *testing.T) {
	s, _ := migratedThrough(t, bracketPlanMigration)
	ctx := context.Background()
	const id = "869a129b-113d-49b6-a640-fc829579c1d0"
	_, err := s.pool.Exec(ctx, `
		INSERT INTO factortrail.bracket_plans (
			plan_id, version, account, market, venue, symbol, side, quantity, entry_type,
			entry_price, entry_trigger, stop_price, target_price, valid_until, created_by, created_at
		) VALUES ($1::text::uuid, 1, 'kis_mock', 'kr', 'KRX', '005930', 'buy', '1', 'limit',
			'100', 'none', '99', '101', now() - interval '1 hour', 'operator:owner@example.com', now() - interval '2 hours')`, id)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.RecordBracketPlanExpiry(ctx, id, 2); !errors.Is(err, bracketplans.ErrConflict) {
		t.Fatalf("stale expiry: %v", err)
	}
	for range 2 {
		if err := s.RecordBracketPlanExpiry(ctx, id, 1); err != nil {
			t.Fatalf("record expiry: %v", err)
		}
	}
	var count int
	err = s.pool.QueryRow(ctx, `SELECT count(*) FROM factortrail.bracket_plan_events
		WHERE plan_id = $1::text::uuid AND event_type = 'expired' AND plan_version = 1`, id).Scan(&count)
	if err != nil || count != 1 {
		t.Fatalf("expiry rows: %d %v", count, err)
	}
}
