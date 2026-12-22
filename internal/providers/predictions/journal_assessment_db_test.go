package predictions

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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

func TestTradeJournalListSnapshotAcrossConcurrentCommit(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	entry, err := s.SaveTradeJournalEntry(ctx, journalDBRow())
	if err != nil {
		t.Fatal(err)
	}
	a := journalTestAssessment()
	a.EntryID, a.OwnerEmail = entry.EntryID, entry.OwnerEmail
	first, err := s.InsertTradeJournalAssessment(ctx, a)
	if err != nil {
		t.Fatal(err)
	}

	latest, err := s.ReadTradeJournalList(ctx, "OWNER@example.com", false, func(entries []TradeJournalEntry, _ []TradeJournalNonEntry) []int64 {
		if len(entries) != 1 || entries[0].Version != entry.Version || entries[0].Lesson != entry.Lesson {
			t.Fatalf("snapshot entries = %+v", entries)
		}
		// The reader still holds its transaction's connection. Commit both
		// writes on another connection before the assessment SELECT.
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		edit := entry
		edit.Version++
		edit.Lesson = "new lesson"
		if _, err := insertTradeJournalVersion(ctx, tx, edit); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO factortrail.trade_journal_assessments
			(entry_id, entry_version, owner_email, author, plan_before_entry, stop_respected,
			 rr_at_least_1_5, with_htf_trend, grounds_count_ok, findings, next_action)
			VALUES ($1, $2, $3, 'claude', 'met', 'met', 'met', 'met', 'met', 'new findings', 'new action')`,
			edit.EntryID, edit.Version, edit.OwnerEmail); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return []int64{entry.EntryID}
	})
	if err != nil || len(latest) != 1 || latest[entry.EntryID] != first {
		t.Fatalf("snapshot assessments = %+v, %v, want %+v", latest, err, first)
	}
	current, err := s.ReadTradeJournalDetail(ctx, entry.OwnerEmail, entry.EntryID)
	if err != nil || current.AssessmentError != nil || current.Entry.Version != entry.Version+1 || current.Entry.Lesson != "new lesson" ||
		current.Assessment == nil || current.Assessment.EntryVersion != current.Entry.Version || current.Assessment.Findings != "new findings" {
		t.Fatalf("fresh detail = %+v, assessment %+v, %v", current, current.Assessment, err)
	}
}

func TestTradeJournalSnapshotOwnerDeletionAndMissingAssessment(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	save := func(owner, symbol string) TradeJournalEntry {
		t.Helper()
		row := journalDBRow()
		row.OwnerEmail, row.Symbol = owner, symbol
		entry, err := s.SaveTradeJournalEntry(ctx, row)
		if err != nil {
			t.Fatal(err)
		}
		return entry
	}
	own := save("owner@example.com", "OWN")
	deleted := save(own.OwnerEmail, "DELETED")
	other := save("other@example.com", "OTHER")
	a := journalTestAssessment()
	a.EntryID, a.OwnerEmail = deleted.EntryID, deleted.OwnerEmail
	if _, err := s.InsertTradeJournalAssessment(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteTradeJournalEntry(ctx, own.OwnerEmail, deleted.EntryID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{deleted.EntryID, other.EntryID} {
		if _, err := s.ReadTradeJournalDetail(ctx, "OWNER@example.com", id); !errors.Is(err, ErrTradeJournalNotFound) {
			t.Errorf("entry %d returned %v, want not found", id, err)
		}
	}
	detail, err := s.ReadTradeJournalDetail(ctx, "OWNER@example.com", own.EntryID)
	if err != nil || detail.Entry.EntryID != own.EntryID || detail.Assessment != nil || detail.AssessmentError != nil {
		t.Fatalf("detail without assessment = %+v, %v", detail, err)
	}
	latest, err := s.ReadTradeJournalList(ctx, "OWNER@example.com", false, func(entries []TradeJournalEntry, _ []TradeJournalNonEntry) []int64 {
		if len(entries) != 1 || entries[0].EntryID != own.EntryID {
			t.Fatalf("owner's entries = %+v", entries)
		}
		return []int64{own.EntryID}
	})
	if err != nil || len(latest) != 0 {
		t.Fatalf("assessments = %+v, %v", latest, err)
	}
}
