package boarddata

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

// Stored read: Until 23:00 cuts the 12:00 window in its last hour. Hour 23
// has trades, and whole-day coverage proves the rest of the day. Aggregate
// drops hour 23 because it starts at Until, so the fold must not credit it.
func TestStoredUpbitTwelveHourDoesNotCreditHourAtOrAfterUntil(t *testing.T) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: from, Until: from.Add(23 * time.Hour), AsOf: from.Add(48 * time.Hour)}
	load := q
	load.Until = q.Until.Add(time.Hour)
	var minutes []chartseries.Row
	for hour := 12; hour < 24; hour++ {
		for minute := range 60 {
			minutes = append(minutes, chartseries.Row{
				At:    from.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute),
				Venue: "upbit", Source: "upbit_rest",
				Open: strconv.Itoa(100 + hour), High: strconv.Itoa(101 + hour), Low: strconv.Itoa(99 + hour),
				Close: strconv.Itoa(100 + hour), Volume: "1"})
		}
	}
	db := &chartFixtureQuerier{
		minute: func() (pgx.Rows, error) { return chartMinuteRows(minutes), nil },
		coverage: func() (pgx.Rows, error) {
			return chartCoverageRows([]chartseries.Span{{From: from, Until: from.Add(24 * time.Hour)}}), nil
		},
	}
	out, err := readUpbitChartRows(context.Background(), db, q, load, chartseries.Result{})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if db.coverageReads != 1 {
		t.Fatalf("coverage reads = %d, want 1", db.coverageReads)
	}
	if len(out.Bars) != 0 {
		t.Fatalf("12h bar folded with hour 23 credited from coverage: %+v", out.Bars)
	}
}
