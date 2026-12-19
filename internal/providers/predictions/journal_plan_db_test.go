package predictions

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestJournalPlanReviewAndNonEntryStorage(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	e := journalDBRow()
	e.OpenedAt, e.ClosedAt = time.Now().UTC().Add(time.Hour), nil
	e.PlanUpdate = &TradeJournalPlanSizing{RiskPct: "1", PlannedR: "2"}
	e.Quantity = ""
	first, err := s.SaveTradeJournalEntry(ctx, e)
	if err != nil || first.Plan == nil || first.PlanRecordedLate() || first.Plan.RiskPct != "1" {
		t.Fatalf("create plan: %+v, %v", first, err)
	}
	first.MarkStarted = true
	started, err := s.SaveTradeJournalEntry(ctx, first)
	if err != nil || started.PlanLockedAt == nil {
		t.Fatalf("mark started: %+v, %v", started, err)
	}
	started.EntryPrice = "102"
	started.OpenedAt = started.OpenedAt.Add(24 * time.Hour)
	started.PlanUpdate = &TradeJournalPlanSizing{RiskPct: "2", PlannedR: "3"}
	actual, err := s.SaveTradeJournalEntry(ctx, started)
	if err != nil || actual.EntryPrice != "102" || !reflect.DeepEqual(actual.Plan, first.Plan) {
		t.Fatalf("save actual: %+v, %v", actual, err)
	}
	review := TradeJournalOperatorReview{OneChange: "주문 전에 계획 확인", Checklist: map[string]TradeJournalRuleCheck{
		"plan_before_entry":  {State: "kept"},
		"stop_at_rule_spot":  {State: "kept", Note: "기준 위치 확인"},
		"r_at_least_1_5":     {State: "kept"},
		"size_within_budget": {State: "kept"},
		"no_unplanned_add":   {State: "not_applicable"},
		"no_chase":           {State: "broken"},
		"stop_not_delayed":   {State: "not_applicable"},
	}}
	reviewed, err := s.SaveTradeJournalReview(ctx, e.OwnerEmail, actual.EntryID, actual.Version, review)
	if err != nil || reviewed.Version != actual.Version+1 || !reflect.DeepEqual(reviewed.OperatorReview, &review) {
		t.Fatalf("review: %+v, %v", reviewed, err)
	}
	if _, err := s.SaveTradeJournalReview(ctx, e.OwnerEmail, actual.EntryID, actual.Version, review); !errors.Is(err, ErrTradeJournalConflict) {
		t.Fatalf("stale review: %v", err)
	}
	got, err := s.GetTradeJournalEntry(ctx, e.OwnerEmail, actual.EntryID)
	if err != nil || !reflect.DeepEqual(got.OperatorReview, &review) || !reflect.DeepEqual(got.Plan, first.Plan) {
		t.Fatalf("read review: %+v, %v", got, err)
	}
	var absent bool
	if err := s.pool.QueryRow(ctx, `SELECT NOT (operator_metadata ? 'operator_review') FROM factortrail.trade_journal_entries WHERE entry_id=$1 AND version=$2`,
		actual.EntryID, actual.Version).Scan(&absent); err != nil || !absent {
		t.Fatalf("previous version unchanged: %v, %v", absent, err)
	}
	skip, err := s.AppendTradeJournalNonEntry(ctx, TradeJournalNonEntry{
		OwnerEmail: e.OwnerEmail, Symbol: "SYNTH", TF: "12h", ConsideredAt: e.OpenedAt,
		SetupTags: []string{"fvg"}, Reason: "rule_kept_skip", Note: "진입 조건 부족",
	})
	if err != nil || skip.ID <= first.EntryID || skip.SavedAt.IsZero() {
		t.Fatalf("save non-entry: %+v, %v", skip, err)
	}
	rows, err := s.ListTradeJournalNonEntries(ctx, "OWNER@example.com")
	if err != nil || len(rows) != 1 || !reflect.DeepEqual(rows[0], skip) {
		t.Fatalf("list non-entries: %+v, %v", rows, err)
	}
	rows, err = s.ListTradeJournalNonEntries(ctx, "other@example.com")
	if err != nil || len(rows) != 0 {
		t.Fatalf("other owner non-entries: %+v, %v", rows, err)
	}
	for _, sql := range []string{
		"UPDATE factortrail.trade_journal_non_entries SET note = 'changed'",
		"DELETE FROM factortrail.trade_journal_non_entries",
		"TRUNCATE factortrail.trade_journal_non_entries",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil {
			t.Fatalf("append-only guard accepted %s", sql)
		}
	}
	if err := s.MigrateDown(ctx, "0030_trade_journal_plans"); err == nil {
		t.Fatal("rollback accepted a risk-only entry that the previous schema cannot represent")
	}
	rows, err = s.ListTradeJournalNonEntries(ctx, e.OwnerEmail)
	if err != nil || len(rows) != 1 {
		t.Fatalf("failed rollback did not preserve the non-entry: %+v, %v", rows, err)
	}

}

func TestJournalPlanMigrationPreservesLegacyEntry(t *testing.T) {
	s, _ := migratedThrough(t, "0029_chart_practice_liquidity_sweep")
	ctx := context.Background()
	legacy, err := s.SaveTradeJournalEntry(ctx, journalDBRow())
	if err != nil {
		t.Fatal(err)
	}
	const version = "0030_trade_journal_plans"
	applied, err := s.Migrate(ctx)
	if err != nil || !reflect.DeepEqual(applied, []string{version}) {
		t.Fatalf("migrate = %v, %v", applied, err)
	}
	for _, down := range []bool{false, true} {
		if down {
			if err := s.MigrateDown(ctx, version); err != nil {
				t.Fatal(err)
			}
		}
		got, err := s.GetTradeJournalEntry(ctx, legacy.OwnerEmail, legacy.EntryID)
		if err != nil || !reflect.DeepEqual(got, legacy) {
			t.Fatalf("legacy entry (down=%v) = %+v, %v", down, got, err)
		}
	}
}
