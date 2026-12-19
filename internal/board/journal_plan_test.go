package board

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type journalProcessFixture struct {
	*memJournal
	nonEntries []predictions.TradeJournalNonEntry
}

func (f *journalProcessFixture) SaveTradeJournalReview(ctx context.Context, owner string, id int64, version int, review predictions.TradeJournalOperatorReview) (predictions.TradeJournalEntry, error) {
	e, err := f.GetTradeJournalEntry(ctx, owner, id)
	if err != nil {
		return e, err
	}
	if e.Version != version {
		return e, predictions.ErrTradeJournalConflict
	}
	e.OperatorReview, e.ReviewState = &review, "reviewed"
	return f.SaveTradeJournalEntry(ctx, e)
}

func (f *journalProcessFixture) AppendTradeJournalNonEntry(_ context.Context, e predictions.TradeJournalNonEntry) (predictions.TradeJournalNonEntry, error) {
	e.ID = 20 + int64(len(f.nonEntries))
	f.nonEntries = append(f.nonEntries, e)
	return e, nil
}

func (f *journalProcessFixture) ListTradeJournalNonEntries(_ context.Context, owner string) ([]predictions.TradeJournalNonEntry, error) {
	var result []predictions.TradeJournalNonEntry
	for _, e := range f.nonEntries {
		if e.OwnerEmail == owner {
			result = append(result, e)
		}
	}
	return result, nil
}

func TestJournalPlanAndOperatorReviewPage(t *testing.T) {
	entry := handlerJournalEntry(7, "SYNTH")
	entry.Plan = &predictions.TradeJournalPlan{
		RecordedAt: entry.OpenedAt.Add(time.Minute), EntryPrice: "99", Side: entry.Side, InitialStop: entry.InitialStop,
		Quantity: entry.Quantity, TradeJournalPlanSizing: predictions.TradeJournalPlanSizing{PlannedR: "2"},
	}
	store := &journalProcessFixture{memJournal: newMemJournal(entry)}
	assistant := &memAssessments{rows: []predictions.TradeJournalAssessment{{
		OwnerEmail: "owner@example.com", EntryID: 7, EntryVersion: 1, Author: "synthetic",
		PlanBeforeEntry: "not_met", Findings: "어시스턴트 점검",
	}}}
	h, err := New(&fixture{}, WithTradeJournal(store), WithTradeJournalAssessments(assistant))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, "owner@example.com")
	body := request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, body, "계획이 진입 뒤에 기록됨", "계획 잠김", "<td>99</td><td>100</td><td>다름</td>",
		"<td>2</td><td>2R</td><td>—</td>", "다음에 바꿀 한 가지", "운영자 기준 복기", "어시스턴트 평가", "어시스턴트 점검")
	form := url.Values{
		"base_version": {"1"}, "operator_review": {"1"}, "one_change": {"진입 전에 확인"},
		"rule_no_chase": {"broken"}, "note_no_chase": {"가격을 따라감"},
	}
	rec := journalPost(t, h, "/journal/7/review", form, "http://example.com")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save review %d: %s", rec.Code, rec.Body.String())
	}
	body = request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, body, "진입 전에 확인", "가격을 따라감", `value="broken" selected`, "복기 수정 저장", "계획이 진입 뒤에 기록됨")
	rec = journalPost(t, h, "/journal/7/review", form, "http://example.com")
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale review status %d", rec.Code)
	}
}

func TestJournalNonEntryFormAndListing(t *testing.T) {
	store := &journalProcessFixture{memJournal: newMemJournal(handlerJournalEntry(7, "TRADE"))}
	h, err := New(&fixture{}, WithTradeJournal(store))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, "owner@example.com")
	body := request(t, h, http.MethodGet, "/journal/non-entry", false, http.StatusOK)
	requireText(t, body, "진입하지 않음", "기준을 지킨 미진입")
	form := url.Values{"symbol": {"SKIP"}, "tf": {"12h"}, "reason": {"rule_kept_skip"},
		"considered_at": {"2026-01-05T11:00"}, "setup_tags": {"fvg"}, "note": {"설정 확인"}}
	rec := journalPost(t, h, "/journal/non-entry", form, "http://other.example")
	if rec.Code != http.StatusNotFound || len(store.nonEntries) != 0 {
		t.Fatalf("cross-origin non-entry = %d, rows %d", rec.Code, len(store.nonEntries))
	}
	rec = journalPost(t, h, "/journal/non-entry", form, "http://example.com")
	if rec.Code != http.StatusSeeOther || len(store.nonEntries) != 1 {
		t.Fatalf("save non-entry %d: %s", rec.Code, rec.Body.String())
	}
	store.nonEntries = append(store.nonEntries, predictions.TradeJournalNonEntry{OwnerEmail: "other@example.com", Symbol: "PRIVATE"})
	body = request(t, h, http.MethodGet, "/journal", false, http.StatusOK)
	requireText(t, body, "TRADE", "SKIP · 12h", "기준을 지킨 미진입", "설정 확인")
	rejectText(t, body, "PRIVATE")
	if strings.Index(body, "SKIP · 12h") > strings.Index(body, ">TRADE<") {
		t.Fatal("non-entry should sort with journal rows by descending id")
	}
	body = request(t, h, http.MethodGet, "/journal?result=loss", false, http.StatusOK)
	rejectText(t, body, "SKIP · 12h")
}

func TestJournalPlanComparesWeightedPriceWithConfirmedFill(t *testing.T) {
	e := handlerJournalEntry(7, "SYNTH")
	e.Plan = &predictions.TradeJournalPlan{TradeJournalPlanSizing: predictions.TradeJournalPlanSizing{
		EntryLevels: []predictions.TradeJournalTPLevel{{Price: "100", Weight: "0.25"}, {Price: "104", Weight: "0.75"}},
	}}
	for _, tc := range []struct {
		fill      string
		different bool
	}{{"103", false}, {"104", true}, {"", false}} {
		e.EntryPrice = tc.fill
		for _, row := range journalPlanComparisonRows(e) {
			if row.Label == "진입가·구간" {
				if row.Different != tc.different || row.Actual != tc.fill || !strings.Contains(row.Plan, "100") || !strings.Contains(row.Plan, "104") {
					t.Fatalf("weighted comparison for %q: %+v", tc.fill, row)
				}
			}
		}
	}
}

func TestJournalPlanComparesOnlyComparableQuantitiesAndExactR(t *testing.T) {
	e := handlerJournalEntry(7, "SYNTH")
	e.ExitPrice = "120.000001"
	e.Plan = &predictions.TradeJournalPlan{TradeJournalPlanSizing: predictions.TradeJournalPlanSizing{
		RiskPct: "1", PlannedR: "2.0000001",
	}}
	for _, row := range journalPlanComparisonRows(e) {
		switch row.Label {
		case "수량·위험 비율":
			if row.Plan != "1%" || row.Actual != e.Quantity || row.Different {
				t.Errorf("quantity and risk percentage comparison: %+v", row)
			}
		case "R":
			if row.Actual != "2R" || row.Different {
				t.Errorf("exact R equality with rounded display: %+v", row)
			}
		}
	}
	e.Plan.RiskPct, e.Plan.Quantity, e.Plan.PlannedR = "", "9", "2"
	for _, row := range journalPlanComparisonRows(e) {
		if (row.Label == "수량·위험 비율" || row.Label == "R") && !row.Different {
			t.Errorf("comparable numeric difference missing: %+v", row)
		}
	}
}

func TestJournalStartSelectionSurvivesRejectedSave(t *testing.T) {
	entry := handlerJournalEntry(7, "SYNTH")
	entry.OpenedAt = nowFunc().Add(time.Hour)
	mem := newMemJournal(entry)
	h := journalHandlerFor(t, mem)
	form := validJournalPostForm()
	form.Set("opened_at", entry.OpenedAt.In(kst).Format(practiceDateTime))
	form.Del("closed_at")
	form.Set("base_version", "1")
	form.Set("mark_started", "1")
	form.Set("fee", "invalid")
	rec := journalPost(t, h, "/journal/7", form, "http://example.com")
	if rec.Code != http.StatusUnprocessableEntity || !strings.Contains(rec.Body.String(), `name="mark_started" value="1" checked`) {
		t.Fatalf("rejected save status %d, start selection restored: %v", rec.Code,
			strings.Contains(rec.Body.String(), `name="mark_started" value="1" checked`))
	}
}

func TestJournalPlanQuantityDiffersWhenActualQuantityIsMissing(t *testing.T) {
	e := handlerJournalEntry(7, "SYNTH")
	e.Source, e.Quantity = "practice", ""
	e.Plan = &predictions.TradeJournalPlan{Quantity: "10"}
	for _, row := range journalPlanComparisonRows(e) {
		if row.Label == "수량·위험 비율" {
			if row.Plan != "10" || row.Actual != "" || !row.Different {
				t.Fatalf("missing actual quantity comparison: %+v", row)
			}
			return
		}
	}
	t.Fatal("comparison has no quantity row")
}

func TestJournalPlanHidesUnconfirmedPriceFromActualColumn(t *testing.T) {
	e := handlerJournalEntry(7, "SYNTH")
	e.EntryPriceProvisional = true
	e.Plan = &predictions.TradeJournalPlan{TradeJournalPlanSizing: predictions.TradeJournalPlanSizing{
		EntryLevels: []predictions.TradeJournalTPLevel{{Price: "100", Weight: "0.25"}, {Price: "104", Weight: "0.75"}},
	}}
	h := journalHandlerFor(t, newMemJournal(e))
	body := request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, body, "실제 체결가 미확인", `name="confirm_entry_price"`, "<td>—</td><td>—</td>")
	for _, row := range journalPlanComparisonRows(e) {
		if row.Label == "진입가·구간" && (row.Actual != "" || row.Different) {
			t.Fatalf("unconfirmed comparison: %+v", row)
		}
	}
}
