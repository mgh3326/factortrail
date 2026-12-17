package predictions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestTradeJournalAssessmentStore(t *testing.T) {
	s, _ := migratedThrough(t, "0019_trade_journal_assessments")
	ctx := context.Background()
	entry, err := s.SaveTradeJournalEntry(ctx, journalDBRow())
	if err != nil {
		t.Fatal(err)
	}
	a := journalTestAssessment()
	a.EntryID, a.OwnerEmail, a.CreatedAt = entry.EntryID, "OWNER@example.com", time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC)
	first, err := s.InsertTradeJournalAssessment(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == 0 || first.OwnerEmail != entry.OwnerEmail || first.CreatedAt.Year() == 2000 ||
		first.TradeJournalGrades != a.TradeJournalGrades || first.Findings != a.Findings || first.NextAction != a.NextAction {
		t.Fatalf("stored = %+v", first)
	}

	future := a
	future.EntryVersion = 2
	if _, err := s.InsertTradeJournalAssessment(ctx, future); !errors.Is(err, ErrInvalid) {
		t.Errorf("a version that does not exist: %v", err)
	}
	foreign := a
	foreign.OwnerEmail = "other@example.com"
	if _, err := s.InsertTradeJournalAssessment(ctx, foreign); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Errorf("another owner: %v", err)
	}
	missing := a
	missing.EntryID = entry.EntryID + 1000
	if _, err := s.InsertTradeJournalAssessment(ctx, missing); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Errorf("missing entry: %v", err)
	}

	// An assessment leaves the entry alone; a later one of an older version is
	// the latest.
	edited, err := s.SaveTradeJournalEntry(ctx, entry)
	if err != nil || edited.Version != 2 {
		t.Fatalf("edit = %+v, %v", edited, err)
	}
	a.NextAction = "second action"
	second, err := s.InsertTradeJournalAssessment(ctx, a)
	if err != nil || second.EntryVersion != 1 {
		t.Fatalf("older version = %+v, %v", second, err)
	}
	latest, err := s.LatestTradeJournalAssessments(ctx, "owner@example.com", []int64{entry.EntryID, missing.EntryID})
	if err != nil || len(latest) != 1 || latest[entry.EntryID] != second {
		t.Fatalf("latest = %+v, %v", latest, err)
	}
	if other, err := s.LatestTradeJournalAssessments(ctx, "other@example.com", []int64{entry.EntryID}); err != nil || len(other) != 0 {
		t.Errorf("another owner reads %+v, %v", other, err)
	}
	if current, err := s.GetTradeJournalEntry(ctx, "owner@example.com", entry.EntryID); err != nil || current.Version != 2 {
		t.Errorf("entry = %+v, %v", current, err)
	}

	for _, sql := range []string{
		"UPDATE factortrail.trade_journal_assessments SET findings = 'x'",
		"DELETE FROM factortrail.trade_journal_assessments",
		"TRUNCATE factortrail.trade_journal_assessments",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%q error = %v, want append-only refusal", sql, err)
		}
	}

	insert := func(entryID int64, version int, owner, grade string) error {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_assessments
			(entry_id, entry_version, owner_email, author, plan_before_entry, stop_respected, rr_at_least_1_5,
			 with_htf_trend, grounds_count_ok, findings, next_action)
			VALUES ($1::bigint, $2::int, $3::text, 'claude', $4::text, 'met', 'met', 'met', 'met', 'f', 'n')`,
			entryID, version, owner, grade)
		return err
	}
	if err := insert(entry.EntryID, 2, "owner@example.com", "met"); err != nil {
		t.Fatalf("valid direct insert: %v", err)
	}
	for name, tc := range map[string]struct {
		err        error
		constraint string
	}{
		"grade":   {insert(entry.EntryID, 2, "owner@example.com", "yes"), "trade_journal_assessments_grades"},
		"version": {insert(entry.EntryID, 3, "owner@example.com", "met"), "trade_journal_assessments_entry"},
		"owner":   {insert(entry.EntryID, 2, "other@example.com", "met"), "trade_journal_assessments_entry"},
	} {
		if !journalRefused(tc.err, tc.constraint) {
			t.Errorf("%s: error = %v, want %s", name, tc.err, tc.constraint)
		}
	}

	if _, err := s.DeleteTradeJournalEntry(ctx, "owner@example.com", entry.EntryID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertTradeJournalAssessment(ctx, a); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Errorf("deleted entry: %v", err)
	}
	if err := insert(entry.EntryID, 2, "owner@example.com", "met"); !journalRefused(err, "trade_journal_assessments_entry") {
		t.Errorf("direct insert after delete: %v", err)
	}
	if err := s.MigrateDown(ctx, "0019_trade_journal_assessments"); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Errorf("down with rows = %v", err)
	}
}

func TestTradeJournalAssessmentMigrationDownWhenEmpty(t *testing.T) {
	s, assessments := migratedThrough(t, "0019_trade_journal_assessments")
	ctx := context.Background()
	if err := s.MigrateDown(ctx, "0019_trade_journal_assessments"); err != nil {
		t.Fatal(err)
	}
	if applied, err := s.applyOne(ctx, assessments); err != nil || !applied {
		t.Fatalf("up again = %v, %v", applied, err)
	}
}
