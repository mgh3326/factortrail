package predictions

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestCriteriaMigrationDownAndUp(t *testing.T) {
	const version = "0013_criteria"
	s := newTestStore(t)
	ctx := context.Background()
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var criteria Migration
	for _, migration := range migrations {
		if migration.Version > version {
			break
		}
		if _, err := s.applyOne(ctx, migration); err != nil {
			t.Fatal(err)
		}
		criteria = migration
	}
	if criteria.Version != version {
		t.Fatalf("missing migration %s", version)
	}
	// Exercise migration 0013 using its own schema, before execution columns exist.
	var count int
	err = s.pool.QueryRow(ctx, "SELECT count(*) FROM factortrail.criterion_versions").Scan(&count)
	if err != nil || count != 0 {
		t.Fatalf("fresh row count = %d, %v", count, err)
	}
	if err := s.MigrateDown(ctx, version); err != nil {
		t.Fatal(err)
	}
	var removed bool
	err = s.pool.QueryRow(ctx, `SELECT to_regclass('factortrail.criteria') IS NULL
		AND to_regclass('factortrail.criterion_versions') IS NULL
		AND NOT EXISTS (SELECT 1 FROM factortrail.schema_migrations WHERE version = $1)`, version).Scan(&removed)
	if err != nil || !removed {
		t.Fatalf("criteria tables and ledger entry removed = %v, %v", removed, err)
	}
	applied, err := s.applyOne(ctx, criteria)
	if err != nil || !applied {
		t.Fatalf("reapply = %v, %v", applied, err)
	}
	insertLegacyCriterion(t, s)
	assertCriterionDBCode(t, s.MigrateDown(ctx, version), "23001")
	applied, err = s.applyOne(ctx, criteria)
	if err != nil || applied {
		t.Fatalf("refused down altered ledger: %v, %v", applied, err)
	}
	var strategyID string
	err = s.pool.QueryRow(ctx, "SELECT strategy_id FROM factortrail.criterion_versions").Scan(&strategyID)
	if err != nil || strategyID != "criterion.kr-fakeout.v1" {
		t.Fatalf("refused down altered row: %q, %v", strategyID, err)
	}
}

func TestCriteriaAppendOnlyAndDatabaseConstraints(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	draft := fakeoutCriterion().WithRuleDefaults()
	createdAfter := time.Now().Add(-time.Second)
	v1, err := s.SaveCriterion(ctx, draft)
	if err != nil {
		t.Fatal(err)
	}
	if !v1.CreatedAt.After(createdAfter) || v1.CriterionID <= 0 || v1.Version != 1 || v1.StrategyID != "criterion.kr-fakeout.v1" ||
		!reflect.DeepEqual(v1.CriterionDraft, draft) {
		t.Fatalf("save = %+v", v1)
	}
	draft.Note = "Revised after a quiz"
	v2, err := s.SaveCriterion(ctx, draft)
	if err != nil || v2.Version != 2 || v2.CriterionID != v1.CriterionID || v2.StrategyID != "criterion.kr-fakeout.v2" {
		t.Fatalf("second save = %+v, %v", v2, err)
	}
	v3, err := s.SetCriterionState(ctx, draft.Key, "paused")
	draft.State = "paused"
	if err != nil || v3.Version != 3 || v3.StrategyID != "criterion.kr-fakeout.v3" || !reflect.DeepEqual(v3.CriterionDraft, draft) {
		t.Fatalf("state append = %+v, %v", v3, err)
	}
	if _, err := s.SetCriterionState(ctx, "missing", "active"); !errors.Is(err, CriterionNotFound) {
		t.Fatalf("state append for missing key = %v", err)
	}
	if latest, err := s.ListCriteria(ctx); err != nil || !reflect.DeepEqual(latest, []CriterionVersion{v3}) {
		t.Fatalf("latest list = %+v, %v", latest, err)
	}
	if original, err := s.GetCriterion(ctx, draft.Key, 1); err != nil || !reflect.DeepEqual(original, v1) {
		t.Fatalf("original version = %+v, %v", original, err)
	}
	for _, q := range []string{
		"UPDATE factortrail.criteria SET key = 'edited'",
		"DELETE FROM factortrail.criteria",
		"TRUNCATE factortrail.criteria CASCADE",
		"UPDATE factortrail.criterion_versions SET note = 'edited'",
		"DELETE FROM factortrail.criterion_versions",
		"TRUNCATE factortrail.criterion_versions",
	} {
		_, err := s.pool.Exec(ctx, q)
		assertCriterionDBCode(t, err, "23001")
	}
	_, err = s.pool.Exec(ctx, `INSERT INTO factortrail.criterion_versions
		(criterion_id, version, concept, markets, watched_symbols, timeframes, conditions, entry_rule, stop_rule, targets,
		 risk_kind, risk_value, mock_account, state, note)
		SELECT criterion_id, 4, concept, markets, watched_symbols, timeframes, '{"unknown": true}', entry_rule, stop_rule, targets,
		 risk_kind, risk_value, mock_account, state, note
		FROM factortrail.criterion_versions WHERE criterion_id = $1 AND version = 1`, v1.CriterionID)
	assertCriterionDBCode(t, err, "23514")
}

func TestConcurrentCriterionSavesAllocateDistinctVersions(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	const saves = 8
	versions := make(chan int, saves)
	var writes sync.WaitGroup
	for range saves {
		writes.Go(func() {
			v, err := s.SaveCriterion(ctx, fakeoutCriterion())
			if err != nil {
				t.Error(err)
				return
			}
			versions <- v.Version
		})
	}
	writes.Wait()
	close(versions)
	seen := map[int]bool{}
	for version := range versions {
		seen[version] = true
	}
	for version := 1; version <= saves; version++ {
		if !seen[version] {
			t.Errorf("missing version %d (saved %v)", version, seen)
		}
	}
}

func assertCriterionDBCode(t *testing.T, err error, want string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != want {
		t.Fatalf("error = %v, want PostgreSQL code %s", err, want)
	}
}

func insertLegacyCriterion(t *testing.T, s *Store) {
	t.Helper()
	_, err := s.pool.Exec(context.Background(), `
        WITH added AS (INSERT INTO factortrail.criteria (key) VALUES ('kr-fakeout') RETURNING id)
        INSERT INTO factortrail.criterion_versions
            (criterion_id, version, concept, markets, watched_symbols, timeframes, conditions,
             entry_rule, stop_rule, targets, risk_kind, risk_value, mock_account, state, note)
        SELECT id, 1, 'fakeout', ARRAY['kr'], '{"kr":["005930"]}', ARRAY['1h'],
            '{"max_bars_between":3.0}', 'limit_at_level', 'box_edge', '{"kind":"opposite_level"}',
            'fraction', 0.01, 'kiwoom_mock', 'draft', 'Practice'
        FROM added`)
	if err != nil {
		t.Fatal(err)
	}
}

func TestCriteriaExecutionRulesMigrationAndStateCopy(t *testing.T) {
	s, _ := migratedThrough(t, "0021_trade_journal_cycles")
	insertLegacyCriterion(t, s)
	ctx := context.Background()
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	original, err := s.GetCriterion(ctx, "kr-fakeout", 1)
	if err != nil || original.StopTrigger != "touch" ||
		original.StopBuffer != (CriterionStopBuffer{Kind: "none"}) ||
		original.Partial != "none" || original.EntryLadder != nil ||
		original.Conditions.MaxBarsBetween == nil || *original.Conditions.MaxBarsBetween != 3 {
		t.Fatalf("upgraded version = %+v, %v", original, err)
	}
	draft := original.CriterionDraft
	draft.StopTrigger = "close"
	draft.StopBuffer = CriterionStopBuffer{Kind: "pct", Value: 5}
	draft.Partial = "half_at_t1_then_stop_to_entry"
	draft.EntryLadder = []CriterionEntryLevel{{"top", .25}, {"mid", .25}, {"bottom", .5}}
	saved, err := s.SaveCriterion(ctx, draft)
	if err != nil || saved.Version != 2 || !reflect.DeepEqual(saved.CriterionDraft, draft) {
		t.Fatalf("version with rules = %+v, %v", saved, err)
	}
	draft.State = "active"
	active, err := s.SetCriterionState(ctx, draft.Key, draft.State)
	if err != nil || active.Version != 3 || !reflect.DeepEqual(active.CriterionDraft, draft) {
		t.Fatalf("state append with rules = %+v, %v", active, err)
	}
	if historical, err := s.GetCriterion(ctx, draft.Key, 1); err != nil || !reflect.DeepEqual(historical, original) {
		t.Fatalf("original version changed = %+v, %v", historical, err)
	}
	_, err = s.pool.Exec(ctx, `
        INSERT INTO factortrail.criterion_versions
            (criterion_id, version, concept, markets, watched_symbols, timeframes, conditions,
             entry_rule, stop_rule, targets, risk_kind, risk_value, mock_account, state, note, entry_ladder)
        SELECT criterion_id, 4, concept, markets, watched_symbols, timeframes, conditions,
            entry_rule, stop_rule, targets, risk_kind, risk_value, mock_account, state, note,
            '[{"position":"top","weight":0.5}]'
        FROM factortrail.criterion_versions WHERE criterion_id = $1 AND version = 3`, active.CriterionID)
	assertCriterionDBCode(t, err, "23514")
}

func TestCriterionLadderSumMatchesGo(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	for _, tc := range ladderSumRows {
		t.Run(tc.name, func(t *testing.T) {
			var ok bool
			err := s.pool.QueryRow(ctx, "SELECT factortrail.criterion_ladder_ok($1::jsonb)", tc.ladder).Scan(&ok)
			if err != nil || ok != tc.want {
				t.Fatalf("criterion_ladder_ok = %v, %v; want %v", ok, err, tc.want)
			}
			// What Go accepts, the column's CHECK accepts too.
			if tc.want {
				if _, err := s.SaveCriterion(ctx, ladderDraft(t, tc.ladder)); err != nil {
					t.Fatalf("save = %v", err)
				}
			}
		})
	}
}
