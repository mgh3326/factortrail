package chartseries

import (
	"context"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// Until falls inside the 12:00 window. Hours 15 to 23 were never read, so
// whole-day coverage must not count them as proven empty.
func TestFoldCompleteHoursDoesNotCreditHoursAtOrAfterUntil(t *testing.T) {
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	noon := day.Add(12 * time.Hour)
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: day, Until: day.Add(15 * time.Hour), AsOf: day.Add(48 * time.Hour)}
	coverage := []Span{{From: day, Until: day.Add(24 * time.Hour)}}
	// Hours 12, 13 and 14 were read; the rest of the window was not.
	hours := twelveHourHours(noon, "upbit", 3, 4, 5, 6, 7, 8, 9, 10, 11)
	if got := FoldCompleteHours(q, hours, coverage, time.Time{}); len(got) != 0 {
		t.Fatalf("12:00 window folded with unread hours credited as empty: %+v", got)
	}
}

// Chart API read: Until 23:00 cuts the 12:00 window in its last hour. The
// API serves hour 23 (trades at 23:00, coverage through the hour), Aggregate
// drops that hour because it starts at Until, and the fold must not credit it.
func TestFillwireTwelveHourDoesNotCreditHourAtOrAfterUntil(t *testing.T) {
	start := at("2026-12-10T00:00:00Z")
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: start, Until: start.Add(23 * time.Hour), AsOf: start.Add(48 * time.Hour)}
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		var rows []chartapi.BarStatus
		for m := query.From; m.Before(query.To); m = m.Add(time.Minute) {
			if m.Minute() == 0 && !m.Before(start.Add(12*time.Hour)) {
				rows = append(rows, minuteBar(m, "100"))
			} else {
				rows = append(rows, chartapi.BarStatus{Time: m, Status: chartapi.StatusNoTrade})
			}
		}
		return chartapi.Response{Bars: rows}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		// The API declined the window, so the stored source answers instead;
		// it holds nothing for this window.
		return Result{}, nil
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if len(out.Bars) != 0 {
		t.Fatalf("12h bar folded with hour 23 credited from coverage: %+v", out.Bars)
	}
}

// Until equals the window end, so the last hour (23:00) starts before Until
// and is read. One proven-empty hour there still completes the bar.
func TestFoldCompleteHoursKeepsWindowWhenUntilIsWindowEnd(t *testing.T) {
	base := time.Date(2026, 1, 2, 12, 0, 0, 0, time.UTC)
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: base, Until: base.Add(12 * time.Hour), AsOf: base.Add(24 * time.Hour)}
	coverage := []Span{{From: base, Until: base.Add(12 * time.Hour)}}
	hours := twelveHourHours(base, "upbit", 11)
	got := FoldCompleteHours(q, hours, coverage, time.Time{})
	if len(got) != 1 || !got[0].At.Equal(base) || !got[0].Complete || got[0].Present != 11 || got[0].Expected != 12 {
		t.Fatalf("window ending at Until with hour 23 proven empty folded into %+v, want one complete bar", got)
	}
}
