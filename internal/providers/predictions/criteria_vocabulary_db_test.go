package predictions

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const vocabularyVersion = "0023_criterion_learning_vocabulary"

type vocabularyRow struct{ name, concept, entry, targets, ladder string }

func legacyVocabularyRow(name string) vocabularyRow {
	return vocabularyRow{name, "fakeout", "limit_at_level", `{"kind":"opposite_level"}`, `null`}
}

// newVocabularyRows use one value each that 0023 added.
func newVocabularyRows() []vocabularyRow {
	var rows []vocabularyRow
	for _, concept := range []string{"channel", "double", "trap"} {
		row := legacyVocabularyRow("concept " + concept)
		row.concept = concept
		rows = append(rows, row)
	}
	for _, entry := range []string{"breakout_touch", "close_beyond"} {
		row := legacyVocabularyRow("entry " + entry)
		row.entry = entry
		rows = append(rows, row)
	}
	for _, anchor := range []string{"neckline", "breakout_level", "pattern_low", "pattern_high"} {
		row := legacyVocabularyRow("anchor " + anchor)
		row.targets = `{"kind":"projection","multiples":[0.5,1],"anchor":"` + anchor + `"}`
		rows = append(rows, row)
	}
	return rows
}

type vocabularyExecer interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}

// insertVocabulary appends a version past Go validation, so only the database
// decides. It needs the row insertLegacyCriterion writes.
func insertVocabulary(q vocabularyExecer, row vocabularyRow) error {
	_, err := q.Exec(context.Background(), `INSERT INTO factortrail.criterion_versions
		(criterion_id, version, concept, markets, watched_symbols, timeframes, conditions, entry_rule, stop_rule,
		 targets, risk_kind, risk_value, mock_account, state, note, entry_ladder)
		SELECT criterion_id, (SELECT max(version) + 1 FROM factortrail.criterion_versions), $1::text, markets,
			watched_symbols, timeframes, conditions, $2::text, stop_rule, $3::jsonb, risk_kind, risk_value,
			mock_account, state, note, $4::jsonb
		FROM factortrail.criterion_versions WHERE version = 1`, row.concept, row.entry, row.targets, row.ladder)
	return err
}

func TestCriterionVocabularyDatabaseConstraints(t *testing.T) {
	s := migrated(t)
	insertLegacyCriterion(t, s)
	accepted := newVocabularyRows()
	for _, multiples := range []string{`[5]`, `[0.001,1,2,5]`} {
		row := legacyVocabularyRow("multiples " + multiples)
		row.targets = `{"kind":"projection","multiples":` + multiples + `,"anchor":"neckline"}`
		accepted = append(accepted, row)
	}
	for _, row := range accepted {
		if err := insertVocabulary(s.pool, row); err != nil {
			t.Errorf("%s refused: %v", row.name, err)
		}
	}

	var refused []vocabularyRow
	for _, targets := range []string{
		`{"kind":"projection","anchor":"neckline"}`,
		`{"kind":"projection","multiples":1,"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[0.5,1,2,3,4],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[0],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[-1],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[1,5.01],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":["1"],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[[1]],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[null],"anchor":"neckline"}`,
		`{"kind":"projection","multiples":[1]}`,
		`{"kind":"projection","multiples":[1],"anchor":null}`,
		`{"kind":"projection","multiples":[1],"anchor":"handle"}`,
		`{"kind":"projection","multiples":[1],"anchor":"neckline","r_multiples":[1]}`,
		`{"kind":"r_multiple","r_multiples":[1],"anchor":"neckline"}`,
		`{"kind":"r_multiple","r_multiples":[1],"multiples":[1]}`,
		`{"kind":"opposite_level","anchor":"neckline"}`,
	} {
		row := legacyVocabularyRow(targets)
		row.targets = targets
		refused = append(refused, row)
	}
	for _, entry := range []string{"retest", "close_back_inside", "breakout_touch", "close_beyond"} {
		row := legacyVocabularyRow(entry + " with a ladder")
		row.entry, row.ladder = entry, `[{"position":"top","weight":1}]`
		refused = append(refused, row)
	}
	unknownConcept := legacyVocabularyRow("unknown concept")
	unknownConcept.concept = "double_top"
	unknownEntry := legacyVocabularyRow("unknown entry")
	unknownEntry.entry = "breakout"
	for _, row := range append(refused, unknownConcept, unknownEntry) {
		t.Run(row.name, func(t *testing.T) {
			assertCriterionDBCode(t, insertVocabulary(s.pool, row), "23514")
		})
	}
}

func TestCriterionVocabularySaveAndStateCopy(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	for _, tc := range []struct{ concept, entry, anchor string }{
		{"channel", "breakout_touch", "neckline"},
		{"double", "close_beyond", "breakout_level"},
		{"trap", "close_beyond", "pattern_low"},
		{"cup_handle", "breakout_touch", "pattern_high"},
	} {
		draft := fakeoutCriterion().WithRuleDefaults()
		draft.Key = "kr-" + tc.anchor[:1] + "-" + tc.concept
		draft.Concept, draft.EntryRule = tc.concept, tc.entry
		draft.Targets = projectionTargets(tc.anchor, .5, 1)
		saved, err := s.SaveCriterion(ctx, draft)
		if err != nil || !reflect.DeepEqual(saved.CriterionDraft, draft) {
			t.Fatalf("save %s = %+v, %v", tc.concept, saved, err)
		}
		draft.State = "active"
		active, err := s.SetCriterionState(ctx, draft.Key, draft.State)
		if err != nil || !reflect.DeepEqual(active.CriterionDraft, draft) {
			t.Fatalf("state copy of %s = %+v, %v", tc.concept, active, err)
		}
	}
}

func TestCriterionVocabularyMigrationKeepsRowsAndGuardsDown(t *testing.T) {
	s, _ := migratedThrough(t, "0022_criterion_execution_rules")
	ctx := context.Background()
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var vocabulary Migration
	for _, m := range all {
		if m.Version == vocabularyVersion {
			vocabulary = m
		}
	}
	insertLegacyCriterion(t, s)
	storedRows := func() (rows string) {
		t.Helper()
		if err := s.pool.QueryRow(ctx, `SELECT string_agg(row_to_json(v)::text, ',' ORDER BY version)
			FROM factortrail.criterion_versions v`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	before := storedRows()
	up := func() {
		t.Helper()
		if applied, err := s.applyOne(ctx, vocabulary); err != nil || !applied {
			t.Fatalf("apply %s = %v, %v", vocabularyVersion, applied, err)
		}
		if got := storedRows(); got != before {
			t.Fatalf("migration changed a stored row: %s, want %s", got, before)
		}
	}

	up()
	if err := s.MigrateDown(ctx, vocabularyVersion); err != nil {
		t.Fatalf("down with only old values: %v", err)
	}
	if got := storedRows(); got != before {
		t.Fatalf("down changed a stored row: %s, want %s", got, before)
	}
	for _, row := range newVocabularyRows() {
		assertCriterionDBCode(t, insertVocabulary(s.pool, row), "23514")
	}
	up()

	script, err := migrationFiles.ReadFile("migrations/down/" + vocabularyVersion + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	// Each new value alone must block the down script.
	for _, row := range newVocabularyRows() {
		t.Run(row.name, func(t *testing.T) {
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if err := insertVocabulary(tx, row); err != nil {
				t.Fatal(err)
			}
			_, err = tx.Exec(ctx, string(script))
			assertCriterionDBCode(t, err, "23001")
		})
	}

	if err := insertVocabulary(s.pool, newVocabularyRows()[0]); err != nil {
		t.Fatal(err)
	}
	assertCriterionDBCode(t, s.MigrateDown(ctx, vocabularyVersion), "23001")
	if applied, err := s.applyOne(ctx, vocabulary); err != nil || applied {
		t.Fatalf("refused down altered ledger: %v, %v", applied, err)
	}
	if err := insertVocabulary(s.pool, newVocabularyRows()[1]); err != nil {
		t.Fatalf("refused down narrowed the checks: %v", err)
	}
}
