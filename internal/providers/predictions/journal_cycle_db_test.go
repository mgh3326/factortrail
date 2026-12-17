package predictions

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
)

func TestTradeJournalCycleDatabaseAppendOnly(t *testing.T) {
	s, _ := migratedThrough(t, journalCycleMigration)
	ctx := context.Background()
	const owner = "owner@example.com"
	var ids []int64
	for range 11 {
		entry, err := s.SaveTradeJournalEntry(ctx, journalDBRow())
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, entry.EntryID)
	}
	rules := []string{"진입 전 확인", "손절 준수"}
	for _, draft := range [][]string{{"이전 규칙"}, rules} {
		cycle, err := s.ReadTradeJournalCycle(ctx, owner)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.AppendTradeJournalCycle(ctx, owner, TradeJournalCycleAction{Revision: cycle.Revision, Rules: draft}); err != nil {
			t.Fatal(err)
		}
	}
	cycle, err := s.ReadTradeJournalCycle(ctx, "OWNER@example.com")
	if err != nil || !slices.Equal(cycle.Rules, rules) || len(cycle.Past) != 0 {
		t.Fatalf("current cycle = %+v, %v", cycle, err)
	}
	action := TradeJournalCycleAction{Revision: cycle.Revision, Close: true, EntryIDs: ids[1:], Met: []bool{true, false}, Summary: "다음에는 손절 준수"}
	if err := s.AppendTradeJournalCycle(ctx, owner, action); !errors.Is(err, ErrTradeJournalConflict) {
		t.Fatalf("accepted wrong entry membership: %v", err)
	}
	action.EntryIDs = ids[:10]
	if err := s.AppendTradeJournalCycle(ctx, owner, action); err != nil {
		t.Fatal(err)
	}
	if err := s.AppendTradeJournalCycle(ctx, owner, action); !errors.Is(err, ErrTradeJournalConflict) {
		t.Fatalf("duplicate close = %v", err)
	}
	cycle, err = s.ReadTradeJournalCycle(ctx, owner)
	if err != nil || len(cycle.Past) != 1 || len(cycle.Rules) != 0 {
		t.Fatalf("closed cycle = %+v, %v", cycle, err)
	}
	closed := cycle.Past[0]
	if !slices.Equal(closed.EntryIDs, action.EntryIDs) || !slices.Equal(closed.Rules, rules) || !slices.Equal(closed.Met, action.Met) || closed.Summary != action.Summary {
		t.Fatalf("close snapshot = %+v", closed)
	}
	entries, err := s.ListTradeJournalEntries(ctx, owner)
	if err != nil || !slices.Equal(cycle.PendingEntries(entries), ids[10:]) {
		t.Fatalf("entries in next cycle = %v, %v", cycle.PendingEntries(entries), err)
	}
	other, err := s.ReadTradeJournalCycle(ctx, "other@example.com")
	if err != nil || other.Revision != 0 || len(other.Past) != 0 {
		t.Fatalf("other owner cycle = %+v, %v", other, err)
	}
	for _, mutation := range []string{
		"UPDATE factortrail.trade_journal_cycles SET summary = 'rewrite'",
		"DELETE FROM factortrail.trade_journal_cycles",
		"TRUNCATE factortrail.trade_journal_cycles",
	} {
		if _, err := s.pool.Exec(ctx, mutation); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s = %v", mutation, err)
		}
	}
	var events int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM factortrail.trade_journal_cycles").Scan(&events); err != nil || events != 3 {
		t.Fatalf("cycle event count = %d, %v", events, err)
	}
	if err := s.MigrateDown(ctx, journalCycleMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with cycle history = %v", err)
	}
}
