package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalProcessStore struct{ *memJournalStore }

func (*journalProcessStore) ListTradeJournalNonEntries(_ context.Context, owner string) ([]predictions.TradeJournalNonEntry, error) {
	return []predictions.TradeJournalNonEntry{{
		ID: 3, OwnerEmail: owner, Symbol: "SYNTH", TF: "1h", Reason: "rule_kept_skip", Note: "기준 확인",
		ConsideredAt: tdNow, SavedAt: tdNow, SetupTags: []string{"fvg"},
	}}, nil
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

func TestJournalListLabelsUnconfirmedPriceAndOmitsRealizedMetrics(t *testing.T) {
	e := journalMCPEntry(2)
	e.EntryPriceProvisional = true
	s := journalServer(t, &memJournalStore{entries: []predictions.TradeJournalEntry{e}})
	got := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{})).Entries[0]
	if got.EntryPrice != "" || got.ExpectedEntryPrice != e.EntryPrice || !got.EntryPriceProvisional ||
		got.Derived.R != nil || got.Derived.Result != nil || got.Derived.PnL != nil {
		t.Fatalf("unconfirmed MCP row: %+v", got)
	}
}
