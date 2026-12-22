package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalProcessStore struct{ *memJournalStore }

func (s *journalProcessStore) ReadTradeJournalList(ctx context.Context, owner string, includeNonEntries bool, selectEntries func([]predictions.TradeJournalEntry, []predictions.TradeJournalNonEntry) []int64) (map[int64]predictions.TradeJournalAssessment, error) {
	var nonEntries []predictions.TradeJournalNonEntry
	if includeNonEntries {
		nonEntries = []predictions.TradeJournalNonEntry{{
			ID: 3, OwnerEmail: owner, Symbol: "SYNTH", TF: "1h", Reason: "rule_kept_skip", Note: "기준 확인",
			ConsideredAt: tdNow, SavedAt: tdNow, SetupTags: []string{"fvg"},
		}}
	}
	return s.memJournalStore.ReadTradeJournalList(ctx, owner, false, func(entries []predictions.TradeJournalEntry, _ []predictions.TradeJournalNonEntry) []int64 {
		return selectEntries(entries, nonEntries)
	})
}

func TestJournalListProcessRecords(t *testing.T) {
	e := journalMCPEntry(2)
	e.Plan = &predictions.TradeJournalPlan{RecordedAt: e.OpenedAt.Add(time.Minute), EntryPrice: "99", Side: "long"}
	e.OperatorReview = &predictions.TradeJournalOperatorReview{OneChange: "계획 확인", Checklist: map[string]predictions.TradeJournalRuleCheck{
		"plan_before_entry": {State: "broken", Note: "진입 뒤에 작성"},
	}}
	s := journalServer(t, &journalProcessStore{&memJournalStore{entries: []predictions.TradeJournalEntry{e}}})
	first := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{"limit": 1}))
	if first.Count != 1 || first.NextCursor != "3" || len(first.Entries) != 0 ||
		len(first.NonEntries) != 1 || first.NonEntries[0].Reason != "rule_kept_skip" || first.NonEntries[0].OwnerEmail != "" {
		t.Fatalf("first page: %+v", first)
	}
	second := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{"cursor": first.NextCursor, "limit": 1}))
	if second.Count != 1 || len(second.Entries) != 1 || len(second.NonEntries) != 0 || second.NextCursor != "" {
		t.Fatalf("second page: %+v", second)
	}
	got := second.Entries[0]
	if got.Plan == nil || got.Plan.EntryPrice != "99" || !got.PlanRecordedLate || got.PlanCutoff == nil ||
		got.OperatorReview == nil || got.OperatorReview.OneChange != "계획 확인" ||
		got.OperatorReview.Checklist["plan_before_entry"].State != "broken" {
		t.Fatalf("entry: %+v", got)
	}
	for _, name := range toolNamesOf(t, s) {
		if strings.HasPrefix(name, "journal_") && name != "journal_list" && name != "journal_assessment_save" {
			t.Fatalf("unexpected journal tool %s", name)
		}
	}
}

func TestJournalListIncludesDerivedRuleFlags(t *testing.T) {
	e := journalMCPEntry(2)
	e.Plan = &predictions.TradeJournalPlan{
		Side: e.Side, RecordedAt: e.OpenedAt.Add(-time.Minute), EntryPrice: "99", InitialStop: "90", Quantity: "10",
	}
	legacy := journalMCPEntry(1)
	s := journalServer(t, &memJournalStore{entries: []predictions.TradeJournalEntry{e, legacy}})
	out := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{}))
	if len(out.Entries) != 2 {
		t.Fatalf("entries: %+v", out.Entries)
	}
	for _, entry := range out.Entries {
		if len(entry.Flags) != 4 {
			t.Fatalf("entry %d flags: %+v", entry.EntryID, entry.Flags)
		}
		switch entry.EntryID {
		case e.EntryID:
			chase := entry.Flags[0]
			if chase.Key != predictions.JournalChase || chase.State != predictions.JournalFlagRaised ||
				chase.Numbers["planned_entry_edge"] != "99" || chase.Numbers["entry_price"] != "100" {
				t.Fatalf("chase: %+v", chase)
			}
		case legacy.EntryID:
			for _, flag := range entry.Flags {
				if flag.State != predictions.JournalFlagUnknown || flag.Reason != "no_plan" {
					t.Fatalf("legacy flag: %+v", flag)
				}
			}
		}
	}
}
