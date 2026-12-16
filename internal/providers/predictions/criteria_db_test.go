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
	rows, err := s.ListCriteria(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("fresh list = %v, %v", rows, err)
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
	saved, err := s.SaveCriterion(ctx, fakeoutCriterion())
	if err != nil {
		t.Fatal(err)
	}
	assertCriterionDBCode(t, s.MigrateDown(ctx, version), "23001")
	applied, err = s.applyOne(ctx, criteria)
	if err != nil || applied {
		t.Fatalf("refused down altered ledger: %v, %v", applied, err)
	}
	if got, err := s.GetCriterion(ctx, saved.Key, 0); err != nil || !reflect.DeepEqual(got, saved) {
		t.Fatalf("refused down altered row: %+v, %v", got, err)
	}
}

func TestCriteriaAppendOnlyAndDatabaseConstraints(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	draft := fakeoutCriterion()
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
