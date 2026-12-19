package predictions

import (
	"errors"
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
			err := applyJournalPlan(&edit, entry, tc.at)
			if tc.wantFrozen {
				if !errors.Is(err, ErrTradeJournalPlanLocked) {
					t.Fatalf("explicit plan edit error = %v", err)
				}
				edit.PlanUpdate = nil
				if err := applyJournalPlan(&edit, entry, tc.at); err != nil {
					t.Fatalf("actual edit after freeze: %v", err)
				}
				next := edit
				next.MarkStarted, next.PlanUpdate = false, entry.PlanUpdate
				if err := applyJournalPlan(&next, edit, tc.at.Add(time.Second)); !errors.Is(err, ErrTradeJournalPlanLocked) {
					t.Fatalf("editing opened_at unlocked plan: %v", err)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if reflect.DeepEqual(edit.Plan, entry.Plan) != tc.wantFrozen || edit.EntryPrice != "101" || edit.PlanRecordedLate() {
				t.Fatalf("edit plan = %+v, actual %s, cutoff %s", edit.Plan, edit.EntryPrice, edit.PlanCutoff())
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
	edit.PlanUpdate = nil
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
	e.EntryPrice, e.Quantity = "104", ""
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
	if e.EntryPrice != "104" || e.Plan.EntryPrice != "" || e.Plan.Quantity != "" ||
		e.Plan.RiskPct != "1" || e.Plan.PlannedR != "2.5" || len(e.Plan.EntryLevels) != 2 {
		t.Fatalf("plan = %+v, entry price %s", e.Plan, e.EntryPrice)
	}
	if p := e.Plan.ReferenceEntryPrice(); p == nil || p.RatString() != "103" {
		t.Fatalf("weighted plan reference = %s", p)
	}
	e.PlanUpdate.EntryLevels[1].Weight = "0.5"
	if _, err := newTradeJournalPlan(e, e.OpenedAt); err == nil {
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

func TestJournalFirstPlanAtStartIsLate(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	current := journalTestEntry()
	current.OpenedAt = now.Add(time.Hour)
	e := current
	e.PlanUpdate = &TradeJournalPlanSizing{PlannedR: "2"}
	e.MarkStarted = true
	if err := applyJournalPlan(&e, current, now); err != nil {
		t.Fatal(err)
	}
	if !e.PlanRecordedLate() || !e.Plan.RecordedAt.Equal(e.PlanCutoff()) {
		t.Fatalf("effective start %s, recorded %s, late %v", e.PlanCutoff(), e.Plan.RecordedAt, e.PlanRecordedLate())
	}
}

func TestJournalExplicitPlanEditAtCutoffIsRejected(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	current := journalTestEntry()
	current.OpenedAt = now
	current.Plan = &TradeJournalPlan{RecordedAt: now.Add(-time.Hour)}
	edit := current
	edit.PlanUpdate = &TradeJournalPlanSizing{PlannedR: "3"}
	if err := applyJournalPlan(&edit, current, now); err == nil {
		t.Fatal("explicit update to a locked plan reported success")
	}
}

func TestJournalSplitPlanRequiresOperatorEntryPrice(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	e := journalTestEntry()
	e.OpenedAt = now.Add(time.Hour)
	e.EntryPrice = ""
	e.PlanUpdate = &TradeJournalPlanSizing{EntryLevels: []TradeJournalTPLevel{
		{Price: "100", Weight: "0.25"}, {Price: "104", Weight: "0.75"},
	}}
	if err := applyJournalPlan(&e, TradeJournalEntry{}, now); err != nil {
		t.Fatal(err)
	}
	if err := e.Validate(nil); err == nil {
		t.Fatal("split plan accepted without an operator-entered entry price")
	}
	e.EntryPrice = "104"
	if err := applyJournalPlan(&e, TradeJournalEntry{}, now); err != nil {
		t.Fatal(err)
	}
	if err := e.Validate(nil); err != nil {
		t.Fatal(err)
	}
	if price := e.Plan.ReferenceEntryPrice(); e.EntryPrice != "104" || price == nil || price.RatString() != "103" {
		t.Fatalf("operator price %q, weighted plan price %v", e.EntryPrice, price)
	}
}

func TestJournalExpectedEntryRequiresFillConfirmationBeforeClose(t *testing.T) {
	now := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	e := journalTestEntry()
	e.OpenedAt = now.Add(time.Hour)
	e.PlanUpdate = &TradeJournalPlanSizing{}
	if err := applyJournalPlan(&e, TradeJournalEntry{}, now); err != nil {
		t.Fatal(err)
	}
	if err := applyJournalFill(&e, TradeJournalEntry{}, now); err != nil || !e.EntryPriceProvisional {
		t.Fatalf("expected price state: %v, %v", e.EntryPriceProvisional, err)
	}
	edit := e
	edit.EntryPriceProvisional = false // only the persisted state and explicit confirmation count
	edit.ExitPrice = "105"
	if err := applyJournalFill(&edit, e, now.Add(2*time.Hour)); !errors.Is(err, ErrTradeJournalFillUnconfirmed) {
		t.Fatalf("exit without confirmation: %v", err)
	}
	if d := DeriveTradeJournal(edit); d.R != nil || d.PnL != nil || d.Result != "" {
		t.Fatalf("unconfirmed realized metrics: %+v", d)
	}
	edit.EntryPrice, edit.ConfirmEntryPrice = "110", true
	if err := applyJournalFill(&edit, e, now.Add(2*time.Hour)); err != nil || edit.EntryPriceProvisional {
		t.Fatalf("confirmed fill: %v, %v", edit.EntryPriceProvisional, err)
	}
	if d := DeriveTradeJournal(edit); d.R == nil || d.R.RatString() != "-1/4" || d.Result != "loss" {
		t.Fatalf("confirmed realized metrics: %+v", d)
	}
}
