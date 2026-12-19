package predictions

import (
	"context"
	"errors"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestJournalPlanReviewAndNonEntryStorage(t *testing.T) {
	s, _ := migratedThrough(t, structurePracticeMigration)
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
	if _, err := s.SaveTradeJournalEntry(ctx, started); !errors.Is(err, ErrTradeJournalPlanLocked) {
		t.Fatalf("explicit locked plan update = %v", err)
	}
	started.PlanUpdate = nil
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
	if err := s.MigrateDown(ctx, structurePracticeMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, "0032_trade_journal_non_entry_regime"); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, "0031_trade_journal_plans"); err == nil {
		t.Fatal("rollback accepted an entry with operator metadata")
	}
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListTradeJournalNonEntries(ctx, e.OwnerEmail)
	if err != nil || len(rows) != 1 {
		t.Fatalf("failed rollback did not preserve the non-entry: %+v, %v", rows, err)
	}

}

func TestJournalPlanMigrationPreservesLegacyEntry(t *testing.T) {
	s, _ := migratedThrough(t, "0030_quiz_number_kind")
	ctx := context.Background()
	legacy, err := s.SaveTradeJournalEntry(ctx, journalDBRow())
	if err != nil {
		t.Fatal(err)
	}
	const version = "0031_trade_journal_plans"
	applied, err := s.Migrate(ctx)
	if err != nil || !reflect.DeepEqual(applied, []string{version, "0032_trade_journal_non_entry_regime", structurePracticeMigration, quizDrillMigration}) {
		t.Fatalf("migrate = %v, %v", applied, err)
	}
	for _, down := range []bool{false, true} {
		if down {
			if err := s.MigrateDown(ctx, quizDrillMigration); err != nil {
				t.Fatal(err)
			}
			if err := s.MigrateDown(ctx, structurePracticeMigration); err != nil {
				t.Fatal(err)
			}
			if err := s.MigrateDown(ctx, "0032_trade_journal_non_entry_regime"); err != nil {
				t.Fatal(err)
			}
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

func TestJournalPlanRollbackRefusesEachOperatorRecord(t *testing.T) {
	const version = "0031_trade_journal_plans"
	for _, kind := range []string{"plan", "lock", "review", "non-entry"} {
		t.Run(kind, func(t *testing.T) {
			s, _ := migratedThrough(t, structurePracticeMigration)
			ctx := context.Background()
			e := journalDBRow()
			e.OpenedAt, e.ClosedAt = time.Now().UTC().Add(time.Hour), nil
			switch kind {
			case "plan":
				e.PlanUpdate = &TradeJournalPlanSizing{PlannedR: "2"}
			case "lock":
				e.MarkStarted = true
			case "review":
				e.OperatorReview = &TradeJournalOperatorReview{OneChange: "계획 확인"}
			case "non-entry":
				_, err := s.AppendTradeJournalNonEntry(ctx, TradeJournalNonEntry{
					OwnerEmail: e.OwnerEmail, Symbol: e.Symbol, TF: "1h", Reason: "rule_kept_skip", ConsideredAt: e.OpenedAt,
				})
				if err != nil {
					t.Fatal(err)
				}
			}
			entry, err := s.SaveTradeJournalEntry(ctx, e)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.MigrateDown(ctx, structurePracticeMigration); err != nil {
				t.Fatal(err)
			}
			if err := s.MigrateDown(ctx, "0032_trade_journal_non_entry_regime"); err != nil {
				t.Fatal(err)
			}
			if err := s.MigrateDown(ctx, version); err == nil {
				t.Fatal("rollback discarded operator records")
			}
			got, err := s.GetTradeJournalEntry(ctx, e.OwnerEmail, entry.EntryID)
			if err != nil || !reflect.DeepEqual(got, entry) {
				t.Fatalf("failed rollback changed entry: %+v, %v", got, err)
			}
			if _, err := s.Migrate(ctx); err != nil {
				t.Fatal(err)
			}
			records, err := s.ListTradeJournalNonEntries(ctx, e.OwnerEmail)
			if err != nil || (len(records) == 1) != (kind == "non-entry") {
				t.Fatalf("failed rollback changed non-entries: %+v, %v", records, err)
			}
		})
	}
}

func TestJournalLegacyAppendCannotDropOperatorMetadata(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	entry := journalDBRow()
	entry.PlanUpdate = &TradeJournalPlanSizing{PlannedR: "2"}
	saved, err := s.SaveTradeJournalEntry(ctx, entry)
	if err != nil {
		t.Fatal(err)
	}
	legacy := validJournalSQLValues(saved.EntryID)
	legacy.Version, legacy.OwnerEmail = 2, saved.OwnerEmail
	if err := insertJournalDirect(ctx, s, legacy); !journalRefused(err, "trade_journal_require_operator_metadata") {
		t.Fatalf("legacy append should be refused: %v", err)
	}
	got, err := s.GetTradeJournalEntry(ctx, saved.OwnerEmail, saved.EntryID)
	if err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("legacy append changed entry: %+v, %v", got, err)
	}
}

func TestJournalNonEntryPromotionForCustomServeRole(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/service.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(doc), "### 거래 일지 계획 배포\n")
	if !ok {
		t.Fatal("missing journal plan promotion procedure")
	}
	section, _, _ = strings.Cut(section, "\n### ")
	blocks := strings.Split(section, "```")
	if len(blocks) != 5 {
		t.Fatal("expected a grant block and a readiness block")
	}
	grant := strings.TrimPrefix(blocks[1], "sql\n")
	readiness := strings.TrimPrefix(blocks[3], "sql\n")
	s := migrated(t)
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var db string
	if err := tx.QueryRow(ctx, "SELECT current_database()").Scan(&db); err != nil {
		t.Fatal(err)
	}
	role := pgx.Identifier{db + "_journal_serve"}.Sanitize()
	for _, sql := range []string{
		"CREATE ROLE " + role + " NOLOGIN",
		"GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT SELECT, INSERT ON factortrail.trade_journal_entries TO " + role,
		"GRANT USAGE ON SEQUENCE factortrail.trade_journal_entry_id_seq TO " + role,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, applyGrant := range []bool{false, true} {
		if applyGrant {
			if _, err := tx.Exec(ctx, strings.ReplaceAll(grant, "ft_serve", role)); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+role); err != nil {
			t.Fatal(err)
		}
		var ready bool
		if err := tx.QueryRow(ctx, readiness).Scan(&ready); err != nil || ready != applyGrant {
			t.Fatalf("readiness with documented grant=%v: %v, %v", applyGrant, ready, err)
		}
		if _, err := tx.Exec(ctx, "RESET ROLE"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, "SET LOCAL ROLE "+role); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := tx.QueryRow(ctx, `INSERT INTO factortrail.trade_journal_non_entries
		(owner_email, symbol, tf, considered_at, setup_tags, reason, note)
		VALUES ('owner@example.com', 'SYNTH', '1h', now(), '{}', 'rule_kept_skip', '')
		RETURNING id`).Scan(&id); err != nil || id <= 0 {
		t.Fatalf("insert with documented grants: id %d, %v", id, err)
	}
}

func TestJournalSchemaRejectsNullEntryPriceWithSplitPlan(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_entries
		(version, owner_email, source, market, symbol, side, opened_at, entry_price,
		 initial_stop, quantity, fee, currency, operator_metadata)
		VALUES (1, 'owner@example.com', 'manual', 'kr', 'SYNTH', 'long', now(), NULL,
		 90, 2, 0, 'KRW', '{"plan":{"entry_levels":[{"price":"103","weight":"1"}]}}')`)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23502" || pgErr.ColumnName != "entry_price" {
		t.Fatalf("NULL entry price with split plan: %v", err)
	}
}

func TestJournalRegimeStorage(t *testing.T) {
	s, _ := migratedThrough(t, "0031_trade_journal_plans")
	ctx := context.Background()
	e := journalDBRow()
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_non_entries
		(owner_email, symbol, tf, considered_at, setup_tags, reason, note)
		VALUES ($1, $2, '1h', $3, ARRAY[]::text[], 'missed', '')`, e.OwnerEmail, e.Symbol, e.OpenedAt); err != nil {
		t.Fatal(err)
	}
	migration := "0032_trade_journal_non_entry_regime"
	if applied, err := s.Migrate(ctx); err != nil || !reflect.DeepEqual(applied, []string{migration, structurePracticeMigration, quizDrillMigration}) {
		t.Fatalf("migrate = %v, %v", applied, err)
	}
	e.Regime = "trend"
	first, err := s.SaveTradeJournalEntry(ctx, e)
	if err != nil || first.Regime != "trend" {
		t.Fatalf("create regime = %q, %v", first.Regime, err)
	}
	first.Regime = "unknown"
	current, err := s.SaveTradeJournalEntry(ctx, first)
	if err != nil || current.Regime != "unknown" {
		t.Fatalf("clear regime = %q, %v", current.Regime, err)
	}
	var original string
	if err := s.pool.QueryRow(ctx, `SELECT operator_metadata->>'regime' FROM factortrail.trade_journal_entries
		WHERE entry_id = $1 AND version = 1`, first.EntryID).Scan(&original); err != nil || original != "trend" {
		t.Fatalf("original regime = %q, %v", original, err)
	}
	skip, err := s.AppendTradeJournalNonEntry(ctx, TradeJournalNonEntry{OwnerEmail: e.OwnerEmail,
		Symbol: e.Symbol, TF: "1h", ConsideredAt: e.OpenedAt, Reason: "rule_kept_skip", Regime: "range"})
	if err != nil || skip.Regime != "range" {
		t.Fatalf("non-entry regime = %q, %v", skip.Regime, err)
	}
	rows, err := s.ListTradeJournalNonEntries(ctx, e.OwnerEmail)
	if err != nil || len(rows) != 2 || rows[0].Regime != "range" || rows[1].Regime != "unknown" {
		t.Fatalf("non-entry regimes = %+v, %v", rows, err)
	}
	if err := s.MigrateDown(ctx, quizDrillMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, structurePracticeMigration); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := s.MigrateDown(ctx, migration); !errors.As(err, &pgErr) || pgErr.Code != "23001" {
		t.Fatalf("classified non-entry rollback = %v", err)
	}
}

func TestJournalLegacyWriterPreservesRegimeWithPlan(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	e := journalDBRow()
	e.Regime, e.PlanUpdate = "trend", &TradeJournalPlanSizing{PlannedR: "2"}
	first, err := s.SaveTradeJournalEntry(ctx, e)
	if err != nil || first.Plan == nil {
		t.Fatalf("create classified plan: %+v, %v", first, err)
	}
	// The preceding deployed writer serializes the plan but omits regime.
	_, err = s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_entries
		(entry_id, version, owner_email, source, market, symbol, side, opened_at, closed_at,
		 entry_price, exit_price, initial_stop, quantity, fee, currency, operator_metadata)
		SELECT entry_id, version+1, owner_email, source, market, symbol, side, opened_at, closed_at,
		       entry_price, exit_price, initial_stop, quantity, fee, currency, operator_metadata - 'regime'
		FROM factortrail.trade_journal_entries WHERE entry_id = $1 AND version = 1`, first.EntryID)
	if err != nil {
		t.Fatal(err)
	}
	got, err := s.GetTradeJournalEntry(ctx, e.OwnerEmail, first.EntryID)
	if err != nil || got.Version != 2 || got.Regime != "trend" || !reflect.DeepEqual(got.Plan, first.Plan) {
		t.Fatalf("legacy write lost plan or regime: %+v, %v", got, err)
	}
	got.Regime = "unknown"
	cleared, err := s.SaveTradeJournalEntry(ctx, got)
	if err != nil || cleared.Regime != "unknown" {
		t.Fatalf("explicit clear = %q, %v", cleared.Regime, err)
	}
}
