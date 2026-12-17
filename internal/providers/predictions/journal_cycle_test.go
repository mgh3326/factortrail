package predictions

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

const journalCycleMigration = "0021_trade_journal_cycles"

func TestTradeJournalCyclePendingEntries(t *testing.T) {
	cycle := TradeJournalCycle{Past: []TradeJournalCycleClose{{EntryIDs: []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}}}}
	var entries []TradeJournalEntry
	for id := int64(24); id >= 1; id-- {
		entries = append(entries, TradeJournalEntry{EntryID: id, Lesson: "복기"})
	}
	entries[24-11].Deleted = true
	entries[24-12].Lesson = " "
	entries[24-13].Lesson, entries[24-13].ExitReason = "", "청산 근거"
	entries[24-14].Lesson, entries[24-14].EntryReason = "", "진입 근거"
	if got := cycle.PendingEntries(entries); !slices.Equal(got, []int64{13, 14, 15, 16, 17, 18, 19, 20, 21, 22}) {
		t.Fatalf("next cycle = %v", got)
	}
}

func TestTradeJournalCycleActionValidation(t *testing.T) {
	cycle := TradeJournalCycle{Revision: 12, Rules: []string{"거래 전 위험 확인"}}
	ids := []int64{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	for _, tc := range []struct {
		name   string
		action TradeJournalCycleAction
		want   error
	}{
		{"save up to three", TradeJournalCycleAction{Revision: 12, Rules: []string{"가", "나", "다"}}, nil},
		{"four rules", TradeJournalCycleAction{Revision: 12, Rules: []string{"가", "나", "다", "라"}}, ErrInvalid},
		{"multiline rule", TradeJournalCycleAction{Revision: 12, Rules: []string{"가\n나"}}, ErrInvalid},
		{"close", TradeJournalCycleAction{Revision: 12, Close: true, EntryIDs: ids, Met: []bool{false}, Summary: "정리"}, nil},
		{"stale", TradeJournalCycleAction{Revision: 11}, ErrTradeJournalConflict},
		{"not ten entries", TradeJournalCycleAction{Revision: 12, Close: true, EntryIDs: ids[:9], Met: []bool{true}, Summary: "정리"}, ErrInvalid},
		{"missing mark", TradeJournalCycleAction{Revision: 12, Close: true, EntryIDs: ids, Summary: "정리"}, ErrInvalid},
		{"multiline summary", TradeJournalCycleAction{Revision: 12, Close: true, EntryIDs: ids, Met: []bool{true}, Summary: "가\n나"}, ErrInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := validateTradeJournalCycle(cycle, tc.action); !errors.Is(err, tc.want) {
				t.Fatalf("validation = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestTradeJournalCycleMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, m := range all {
		if m.Version == journalCycleMigration {
			sql = m.SQL
		}
	}
	for _, fragment := range []string{"CREATE TABLE factortrail.trade_journal_cycles", "cardinality(entry_ids) = 10",
		"BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_cycles",
		"ENABLE ALWAYS TRIGGER trade_journal_cycles_append_only"} {
		if !strings.Contains(sql, fragment) {
			t.Errorf("migration missing %q", fragment)
		}
	}
	down, err := migrationFiles.ReadFile("migrations/down/" + journalCycleMigration + ".sql")
	if err != nil || !strings.Contains(string(down), "cannot be reversed with cycle history") {
		t.Fatalf("down migration must preserve cycle history: %s, %v", down, err)
	}
}
