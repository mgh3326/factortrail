package predictions

import (
	"reflect"
	"testing"
	"time"
)

func TestJournalPlanCutoff(t *testing.T) {
	start := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	entry := journalTestEntry()
	entry.OpenedAt = start
	entry.PlanUpdate = &TradeJournalPlanSizing{PlannedR: "2"}
	if err := applyJournalPlan(&entry, TradeJournalEntry{}, start.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if entry.Plan == nil || entry.PlanRecordedLate() {
		t.Fatalf("before entry = %+v", entry.Plan)
	}
	for _, tc := range []struct {
		name                string
		at                  time.Time
		started, wantFrozen bool
	}{
		{"before", start.Add(-time.Minute), false, false},
		{"marked started", start.Add(-time.Minute), true, true},
		{"at boundary", start, false, true},
		{"after", start.Add(time.Minute), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			edit := entry
			edit.EntryPrice = "101"
			edit.OpenedAt = start.Add(time.Hour)
			edit.MarkStarted = tc.started
			if err := applyJournalPlan(&edit, entry, tc.at); err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(edit.Plan, entry.Plan) != tc.wantFrozen || edit.EntryPrice != "101" || edit.PlanRecordedLate() {
				t.Fatalf("edit plan = %+v, actual %s, cutoff %s", edit.Plan, edit.EntryPrice, edit.PlanCutoff())
			}
			if tc.wantFrozen {
				next := edit
				next.MarkStarted = false
				if err := applyJournalPlan(&next, edit, tc.at.Add(time.Second)); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(next.Plan, entry.Plan) {
					t.Fatalf("editing opened_at unlocked plan: %+v", next.Plan)
				}
			}
		})
	}
	late := entry
	lateAt := start.Add(time.Second)
	if err := applyJournalPlan(&late, TradeJournalEntry{}, lateAt); err != nil {
		t.Fatal(err)
	}
	if !late.PlanRecordedLate() || !late.Plan.RecordedAt.Equal(lateAt) {
		t.Fatalf("late plan = %+v", late.Plan)
	}
	edit := late
	edit.OpenedAt = start.Add(time.Hour)
	if err := applyJournalPlan(&edit, late, lateAt.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if !edit.PlanRecordedLate() || edit.Plan != late.Plan {
		t.Fatalf("late status changed: %+v", edit)
	}
}

func TestJournalPlanWeightedEntryAndRiskBudget(t *testing.T) {
	e := journalTestEntry()
	e.OpenedAt = time.Now().UTC().Add(time.Hour)
	e.EntryPrice, e.Quantity = "", ""
	e.PlanUpdate = &TradeJournalPlanSizing{
		EntryLevels: []TradeJournalTPLevel{{Price: "100", Weight: "0.25"}, {Price: "104", Weight: "0.75"}},
		RiskPct:     "1", PlannedR: "2.5",
	}
	if err := applyJournalPlan(&e, TradeJournalEntry{}, e.OpenedAt.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := e.Validate(nil); err != nil {
		t.Fatal(err)
	}
	if e.EntryPrice != "103" || e.Plan.EntryPrice != "" || e.Plan.Quantity != "" ||
		e.Plan.RiskPct != "1" || e.Plan.PlannedR != "2.5" || len(e.Plan.EntryLevels) != 2 {
		t.Fatalf("plan = %+v, entry price %s", e.Plan, e.EntryPrice)
	}
	e.PlanUpdate.EntryLevels[1].Weight = "0.5"
	if _, err := newTradeJournalPlan(&e, e.OpenedAt); err == nil {
		t.Fatal("accepted entry levels whose weights do not sum to 1")
	}
}

func TestJournalOperatorReviewValidation(t *testing.T) {
	review := TradeJournalOperatorReview{Checklist: map[string]TradeJournalRuleCheck{
		"plan_before_entry": {State: "kept"},
		"no_chase":          {State: "broken", Note: "늦게 따라감"},
		"no_unplanned_add":  {State: "not_applicable"},
	}}
	if err := review.validate(); err != nil {
		t.Fatal(err)
	}
	review.OneChange = "첫 줄\n둘째 줄"
	if review.validate() == nil {
		t.Fatal("accepted a multiline one change")
	}
	review.OneChange = "계획 다시 확인"
	review.Checklist["no_chase"] = TradeJournalRuleCheck{State: "met"}
	if review.validate() == nil {
		t.Fatal("accepted an assistant assessment status")
	}
}
