package board

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// A pending live trade saved from a form without cost_status keeps its costs
// unknown; with cost_status the checkbox decides.
func TestJournalNewLiveFormCostConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		extra url.Values
		want  bool
	}{
		{"form without cost_status", nil, true},
		{"cost_status with box unchecked", url.Values{"cost_status": {"1"}}, false},
		{"cost_status with box checked", url.Values{"cost_status": {"1"}, "cost_unknown": {"1"}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := newMemJournal()
			h := journalHandlerFor(t, mem)
			form := validJournalPostForm()
			form.Set("pending", "live:trade-a")
			form.Set("setup_tags", "order_block")
			for key, values := range tc.extra {
				form[key] = values
			}
			rec := journalPost(t, h, "/journal/new", form, "http://example.com")
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
			}
			saved, ok := mem.entries[1]
			if !ok || saved.Source != "live" || saved.SourceRef != "trade-a" {
				t.Fatalf("saved entry = %+v", saved)
			}
			if saved.CostUnknown != tc.want {
				t.Fatalf("CostUnknown = %t, want %t", saved.CostUnknown, tc.want)
			}
		})
	}
}

// An edit that changes only the regime keeps the closing time to the second
// when the submitted minute is the stored one, so trades closed in the same
// minute keep their order; a changed minute is stored as submitted.
func TestJournalDetailKeepsClosingTimeWithinMinute(t *testing.T) {
	first := handlerJournalEntry(1, "AAA")
	closedFirst := time.Date(2026, 1, 5, 4, 30, 15, 0, time.UTC) // 13:30:15 KST
	first.ClosedAt = &closedFirst
	second := handlerJournalEntry(2, "BBB")
	closedSecond := time.Date(2026, 1, 5, 4, 30, 45, 0, time.UTC) // 13:30:45 KST
	second.ClosedAt = &closedSecond
	mem := newMemJournal(first, second)
	h := journalHandlerFor(t, mem)

	edit := validJournalPostForm()
	edit.Set("base_version", "1")
	edit.Set("opened_at", first.OpenedAt.In(kst).Format(practiceDateTime))
	edit.Set("closed_at", closedFirst.In(kst).Format(practiceDateTime))
	edit.Set("regime", "trend")
	edit.Set("setup_tags", "order_block")
	rec := journalPost(t, h, "/journal/1", edit, "http://example.com")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("regime edit = %d: %s", rec.Code, rec.Body.String())
	}
	got := mem.entries[1]
	if got.Version != 2 || got.Regime != "trend" || got.ClosedAt == nil || !got.ClosedAt.Equal(closedFirst) {
		t.Fatalf("after regime edit = %+v (closed %v), want closed %v", got, got.ClosedAt, closedFirst)
	}
	if other := mem.entries[2]; other.ClosedAt == nil || !other.ClosedAt.Equal(closedSecond) {
		t.Fatalf("other trade closed = %v, want %v", other.ClosedAt, closedSecond)
	}
	if !got.ClosedAt.Before(*mem.entries[2].ClosedAt) {
		t.Fatal("trades closed in the same minute changed their order")
	}

	edit.Set("base_version", "2")
	movedMinute := time.Date(2026, 1, 5, 4, 31, 0, 0, time.UTC) // 13:31 KST
	edit.Set("closed_at", movedMinute.In(kst).Format(practiceDateTime))
	rec = journalPost(t, h, "/journal/1", edit, "http://example.com")
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("minute edit = %d: %s", rec.Code, rec.Body.String())
	}
	if moved := mem.entries[1]; moved.ClosedAt == nil || !moved.ClosedAt.Equal(movedMinute) {
		t.Fatalf("moved closing time = %v, want %v", moved.ClosedAt, movedMinute)
	}
}

// A trade with a profit and loss but no exit price is counted in 승률, and the
// page explains how a trade is judged.
func TestJournalAnalysisWinRateCountsStatedProfitAndLoss(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	for i := range 5 {
		e := handlerJournalEntry(int64(i+1), "SYNTH")
		e.ExitPrice, e.PnL = "", "10"
		entries = append(entries, e)
	}
	h := journalHandlerFor(t, newMemJournal(entries...))
	body := request(t, h, http.MethodGet, "/journal/analysis", false, http.StatusOK)
	requireText(t, body, "<th scope=\"col\">승률</th>", "승률은 승 ÷ (승 + 패 + 본전)입니다.", "<td>100%</td>")
	rejectText(t, body, "가격 기준 승률")
}
