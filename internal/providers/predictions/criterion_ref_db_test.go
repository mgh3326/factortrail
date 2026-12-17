package predictions

import (
	"context"
	"errors"
	"strings"
	"testing"
)

const criterionReferencesMigration = "0025_criterion_references"

func referencedPractice(ref CriterionRef) TopDownPracticeRow {
	row := validTopDownPracticeRow()
	row.OwnerEmail, row.Criterion = "owner@example.com", ref
	return row
}

func referencedEntry(ref CriterionRef) TradeJournalEntry {
	entry := journalDBRow()
	entry.SourceRef, entry.Criterion = "", ref
	return entry
}

func assertRefusedReference(t *testing.T, err error) {
	t.Helper()
	var rejected *Rejected
	if !errors.As(err, &rejected) || rejected.Constraint != "criterion_reference" {
		t.Errorf("err = %v, want the criterion_reference rejection", err)
	}
}

func TestCriterionReferenceLinking(t *testing.T) {
	// Rows written before 0025 stay readable and name no criterion.
	s, _ := migratedThrough(t, "0024_chart_practice_top_down_platform")
	ctx := context.Background()
	if _, err := s.InsertAssistantTopDownPractice(ctx, referencedPractice(CriterionRef{}), ""); err != nil {
		t.Fatalf("practice before 0025: %v", err)
	}
	old, err := s.SaveTradeJournalEntry(ctx, referencedEntry(CriterionRef{}))
	if err != nil || !old.Criterion.IsZero() {
		t.Fatalf("journal before 0025 = %+v, %v", old.Criterion, err)
	}
	// Only 0025, so reversing it below stays possible when later ones exist.
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version == criterionReferencesMigration {
			if _, err := s.applyOne(ctx, m); err != nil {
				t.Fatal(err)
			}
		}
	}
	draft := fakeoutCriterion().WithRuleDefaults()
	if _, err := s.SaveCriterion(ctx, draft); err != nil {
		t.Fatal(err)
	}
	v1 := CriterionRef{Key: draft.Key, Version: 1}

	practice, err := s.InsertAssistantTopDownPractice(ctx, referencedPractice(v1), "")
	if err != nil || practice.Criterion != v1 {
		t.Fatalf("practice = %+v, %v", practice.Criterion, err)
	}
	entry, err := s.SaveTradeJournalEntry(ctx, referencedEntry(v1))
	if err != nil || entry.Criterion != v1 {
		t.Fatalf("journal = %+v, %v", entry.Criterion, err)
	}
	for _, bad := range []CriterionRef{{Key: draft.Key, Version: 2}, {Key: "learn-missing", Version: 1}} {
		_, err := s.InsertAssistantTopDownPractice(ctx, referencedPractice(bad), "")
		assertRefusedReference(t, err)
		// The board's insert keeps the driver error.
		if err := s.InsertTopDownPractice(ctx, referencedPractice(bad)); !journalRefused(err, "criterion_reference") {
			t.Errorf("board insert: %v", err)
		}
		_, err = s.SaveTradeJournalEntry(ctx, referencedEntry(bad))
		assertRefusedReference(t, err)
	}
	if _, err := s.SaveTradeJournalEntry(ctx, referencedEntry(CriterionRef{Key: draft.Key})); !errors.Is(err, ErrInvalid) {
		t.Errorf("key without a version: %v", err)
	}

	// A later version moves nothing saved against version 1.
	draft.Note = "revised"
	if _, err := s.SaveCriterion(ctx, draft); err != nil {
		t.Fatal(err)
	}
	reviewed, err := s.ReviewTradeJournalEntry(ctx, "owner@example.com", entry.EntryID)
	if err != nil || reviewed.Version != 2 || reviewed.Criterion != v1 {
		t.Fatalf("review copy = %+v, %v", reviewed, err)
	}
	rows, err := s.ListOwnedTopDownPractice(ctx, "owner@example.com")
	if err != nil || len(rows) != 2 || rows[0].Criterion != v1 || !rows[1].Criterion.IsZero() {
		t.Fatalf("practice rows = %+v, %v", rows, err)
	}
	entries, err := s.ListTradeJournalEntries(ctx, "owner@example.com")
	if err != nil || len(entries) != 2 || entries[0].Criterion != v1 || !entries[1].Criterion.IsZero() {
		t.Fatalf("journal entries = %+v, %v", entries, err)
	}
	versions, err := s.ListCriterionVersions(ctx, draft.Key)
	if err != nil || len(versions) != 2 || versions[0].Version != 1 || versions[1].Note != "revised" || versions[0].Key != draft.Key {
		t.Fatalf("versions = %+v, %v", versions, err)
	}

	// A platform tag and a criterion reference share one insert.
	both := referencedPractice(v1)
	both.Platform = new("board")
	tagged, err := s.InsertAssistantTopDownPractice(ctx, both, "")
	if err != nil || tagged.Criterion != v1 || tagged.Platform == nil || *tagged.Platform != "board" {
		t.Fatalf("tagged and referenced = %+v, %v", tagged, err)
	}

	// A role with no access to the criteria tables still saves rows naming none.
	serve := practiceServeStore(t, s)
	if _, err := serve.InsertAssistantTopDownPractice(ctx, referencedPractice(CriterionRef{}), ""); err != nil {
		t.Errorf("unreferenced insert: %v", err)
	}
	if err := s.MigrateDown(ctx, criterionReferencesMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Errorf("reversed while rows name a criterion: %v", err)
	}
}

func TestCriterionReferenceMigrationDownWhenUnused(t *testing.T) {
	s, _ := migratedThrough(t, criterionReferencesMigration)
	ctx := context.Background()
	if err := s.MigrateDown(ctx, criterionReferencesMigration); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertAssistantTopDownPractice(ctx, referencedPractice(CriterionRef{}), ""); err != nil {
		t.Errorf("insert after down: %v", err)
	}
}
