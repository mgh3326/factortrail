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
	assistant := &memAssessments{journal: store.memJournal, rows: []predictions.TradeJournalAssessment{{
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

func TestJournalPlanUsesEntryFieldsWithoutConfirmation(t *testing.T) {
	entry := handlerJournalEntry(7, "SYNTH")
	entry.OpenedAt = nowFunc().Add(time.Hour)
	entry.ExitPrice = ""
	entry.Plan = &predictions.TradeJournalPlan{
		RecordedAt: entry.OpenedAt.Add(-time.Hour),
		EntryPrice: "99", Side: entry.Side, InitialStop: entry.InitialStop, Quantity: entry.Quantity,
	}
	h := journalHandlerFor(t, newMemJournal(entry))
	body := request(t, h, http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, body, `name="capture_plan"`, `name="entry_price"`, "<td>99</td><td>100</td><td>다름</td>")
	rejectText(t, body, `name="confirm_entry_price"`, "예상 진입가")
}

func TestJournalRuleFlagsAndPauseBanner(t *testing.T) {
	entry := func(id int64, entryPrice string) predictions.TradeJournalEntry {
		e := handlerJournalEntry(id, "SYNTH")
		closed := e.OpenedAt.Add(time.Duration(id) * time.Hour)
		e.ClosedAt, e.EntryPrice = &closed, entryPrice
		e.Plan = &predictions.TradeJournalPlan{
			Side: e.Side, RecordedAt: e.OpenedAt.Add(-time.Minute), EntryPrice: "100", InitialStop: "90", Quantity: "10",
		}
		return e
	}
	first, second := entry(7, "100.2"), entry(8, "100.2")
	second.OperatorReview = &predictions.TradeJournalOperatorReview{Checklist: map[string]predictions.TradeJournalRuleCheck{
		"no_chase": {State: "kept"}, "stop_not_delayed": {State: "kept"},
	}}
	unknown := entry(9, "101")
	unknown.Plan = nil
	clear := entry(10, "100")
	newHandler := func(entries ...predictions.TradeJournalEntry) http.Handler {
		t.Helper()
		store := &journalProcessFixture{memJournal: newMemJournal(entries...)}
		h, err := New(&fixture{}, WithTradeJournal(store))
		if err != nil {
			t.Fatal(err)
		}
		return withOperator(h, "owner@example.com")
	}

	h := newHandler(first, second, unknown)
	body := request(t, h, http.MethodGet, "/journal/8", false, http.StatusOK)
	requireText(t, body, "운영자 기준 복기", "기록으로 확인한 기준", "<dt>추격 진입</dt><dd>기준 위반",
		"<mark>복기에서 지킴으로 표시했으나 기록에서는 위반</mark>", "실제 진입가 100.2",
		"가격 허용 오차 0.1", "<dt>손절 지연</dt><dd>위반 없음",
		"<dt>위험 한도 초과</dt>", "<dt>계획 없는 추가 진입</dt>")
	if strings.Count(body, "<mark>복기에서 지킴으로 표시했으나 기록에서는 위반</mark>") != 1 {
		t.Fatal("expected only the raised chase rule to disagree")
	}
	requireText(t, request(t, h, http.MethodGet, "/journal/9", false, http.StatusOK), "판단할 수 없음 · 계획 없음")

	const banner = "잠시 멈춤: 추격 진입 2회 연속"
	cleared := newHandler(first, second, unknown, clear)
	for _, path := range []string{"/journal", "/journal?market=us", "/journal/new", "/journal/calculator"} {
		t.Run(path, func(t *testing.T) {
			requireText(t, request(t, h, http.MethodGet, path, false, http.StatusOK), banner)
			if body := request(t, cleared, http.MethodGet, path, false, http.StatusOK); strings.Contains(body, banner) {
				t.Fatalf("pause remains on %s after an evaluated clear", path)
			}
		})
	}
}

func TestJournalRegimeFormsAndAnalysis(t *testing.T) {
	store := &journalProcessFixture{memJournal: newMemJournal()}
	for i := range 15 {
		e := handlerJournalEntry(int64(i+1), "TRADE")
		e.Regime, e.PnL = "trend", "0"
		if i < 5 {
			e.PnL = "100"
		}
		store.entries[e.EntryID] = e
	}
	raw, err := New(&fixture{}, WithTradeJournal(store))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(raw, "owner@example.com")
	for _, path := range []string{"/journal/new", "/journal/non-entry"} {
		body := request(t, h, http.MethodGet, path, false, http.StatusOK)
		requireText(t, body, `name="regime"`, `value="unknown" selected`, `value="trend"`, `value="range"`)
	}
	form := validJournalPostForm()
	form.Set("regime", "range")
	form.Set("setup_tags", "order_block")
	form.Set("base_version", "1")
	rec := journalPost(t, h, "/journal/15", form, "http://example.com")
	if rec.Code != http.StatusSeeOther || store.entries[15].Regime != "range" {
		t.Fatalf("save entry regime = %d: %s", rec.Code, rec.Body.String())
	}
	body := request(t, h, http.MethodGet, "/journal/15", false, http.StatusOK)
	requireText(t, body, `value="range" selected`)
	rec = journalPost(t, h, "/journal/non-entry", url.Values{
		"symbol": {"SYNTH"}, "tf": {"1h"}, "reason": {"rule_kept_skip"}, "regime": {"trend"},
		"considered_at": {"2026-01-05T11:00"}, "setup_tags": {"order_block"},
	}, "http://example.com")
	if rec.Code != http.StatusSeeOther || len(store.nonEntries) != 1 || store.nonEntries[0].Regime != "trend" {
		t.Fatalf("save non-entry regime = %d: %s", rec.Code, rec.Body.String())
	}
	body = request(t, h, http.MethodGet, "/journal/analysis", false, http.StatusOK)
	requireText(t, body, "최근 하락", "평균 순 R", "평균 가격 R", "본전")
	body = request(t, h, http.MethodGet, "/journal/analysis?regime=trend", false, http.StatusOK)
	requireText(t, body, `value="trend" selected`, "<td>추세</td>", "<td>15</td><td>14</td><td>1</td><td>0</td>")
	rejectText(t, body, "<td>횡보</td>", "<td>전체</td>")
	request(t, h, http.MethodGet, "/journal/analysis?regime=invalid", false, http.StatusNotFound)
}

func TestJournalDetailShowsSideMismatchReason(t *testing.T) {
	e := handlerJournalEntry(7, "SYNTH")
	e.Side, e.EntryPrice, e.InitialStop, e.ExitPrice = "short", "100", "110", "95"
	e.Plan = &predictions.TradeJournalPlan{
		Side: "long", RecordedAt: e.OpenedAt.Add(-time.Minute), EntryPrice: "100", InitialStop: "90", Quantity: "10",
	}
	store := &journalProcessFixture{memJournal: newMemJournal(e)}
	h, err := New(&fixture{}, WithTradeJournal(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, withOperator(h, "owner@example.com"), http.MethodGet, "/journal/7", false, http.StatusOK)
	requireText(t, body, "판단할 수 없음 · 계획과 실제 방향이 다름", "<dt>위험 한도 초과</dt>")
}

func TestJournalNewFormReportsFailedHistoryReadAndStillSaves(t *testing.T) {
	mem := newMemJournal()
	mem.addSeedTag("owner@example.com", "my setup", false)
	mem.listEntriesErr = context.DeadlineExceeded
	h := journalHandlerFor(t, mem)
	body := request(t, h, http.MethodGet, "/journal/new", false, http.StatusOK)
	requireText(t, body, "거래 일지 기록을 불러오지 못해", "잠시 멈춤", `action="/journal/new"`)
	rec := journalPost(t, h, "/journal/new", validJournalPostForm(), "http://example.com")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("new save with failed history read = %d: %s", rec.Code, rec.Body.String())
	}
	if _, ok := mem.entries[1]; !ok {
		t.Fatal("new trade was not saved while the pause history read failed")
	}
}
