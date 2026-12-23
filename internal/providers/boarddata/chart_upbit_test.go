package boarddata

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/factortrail/internal/chartseries"
)

type chartFixtureRows struct {
	pgx.Rows
	n    int
	at   int
	scan func(i int, dest ...any) error
}

func (r *chartFixtureRows) Next() bool { r.at++; return r.at <= r.n }
func (r *chartFixtureRows) Err() error { return nil }
func (r *chartFixtureRows) Close()     {}
func (r *chartFixtureRows) Scan(dest ...any) error {
	return r.scan(r.at-1, dest...)
}

type chartFixtureQuerier struct {
	minute, coverage func() (pgx.Rows, error)
	coverageReads    int
}

func (f *chartFixtureQuerier) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "upbit_minute_collection_coverage") {
		f.coverageReads++
		if f.coverage == nil {
			return nil, errors.New("fixture: coverage query is not expected")
		}
		return f.coverage()
	}
	if f.minute == nil {
		return nil, errors.New("fixture: unexpected query")
	}
	return f.minute()
}

func chartMinuteRows(rows []chartseries.Row) pgx.Rows {
	return &chartFixtureRows{n: len(rows), scan: func(i int, dest ...any) error {
		r := rows[i]
		*dest[0].(*time.Time) = r.At
		for j, v := range []string{r.Venue, r.Segment, r.Source, r.Open, r.High, r.Low, r.Close, r.Volume, r.Value} {
			s := v
			*dest[j+1].(**string) = &s
		}
		return nil
	}}
}

func chartMinuteSequence(n int, base time.Time) pgx.Rows {
	return &chartFixtureRows{n: n, scan: func(i int, dest ...any) error {
		*dest[0].(*time.Time) = base.Add(time.Duration(i) * time.Minute)
		for j, v := range []string{"upbit", "", "upbit_rest", "1", "1", "1", "1", "1", ""} {
			s := v
			*dest[j+1].(**string) = &s
		}
		return nil
	}}
}

func chartCoverageRows(spans []chartseries.Span) pgx.Rows {
	return &chartFixtureRows{n: len(spans), scan: func(i int, dest ...any) error {
		*dest[0].(*time.Time) = spans[i].From
		*dest[1].(*time.Time) = spans[i].Until
		return nil
	}}
}

func TestStoredUpbitHourGapUsesCoverageProof(t *testing.T) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h",
		From: from, Until: from.Add(3 * time.Hour), AsOf: from.Add(3 * time.Hour)}
	load := q
	var minutes []chartseries.Row
	for _, hour := range []int{0, 2} {
		for minute := range 60 {
			minutes = append(minutes, chartseries.Row{
				At:    from.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute),
				Venue: "upbit", Source: "upbit_rest",
				Open: "100", High: "101", Low: "99", Close: "100", Volume: "1"})
		}
	}
	gap := from.Add(time.Hour)
	full := make([]chartseries.Span, 0, 60)
	for minute := range 60 {
		at := gap.Add(time.Duration(minute) * time.Minute)
		full = append(full, chartseries.Span{From: at, Until: at.Add(time.Minute)})
	}
	for _, tc := range []struct {
		name   string
		spans  []chartseries.Span
		wantGp bool
	}{
		{"60 of 60 no_trade minutes", full, true},
		{"59 of 60 no_trade minutes", append(append([]chartseries.Span(nil), full[:30]...), full[31:]...), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &chartFixtureQuerier{
				minute:   func() (pgx.Rows, error) { return chartMinuteRows(minutes), nil },
				coverage: func() (pgx.Rows, error) { return chartCoverageRows(tc.spans), nil },
			}
			out, err := readUpbitChartRows(context.Background(), db, q, load, chartseries.Result{})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if db.coverageReads != 1 {
				t.Fatalf("coverage reads = %d, want 1", db.coverageReads)
			}
			if len(out.Bars) != 2 || !out.Bars[0].At.Equal(from) || !out.Bars[1].At.Equal(from.Add(2*time.Hour)) {
				t.Fatalf("bars must keep the source sequence without an empty hour: %+v", out.Bars)
			}
			if out.Bars[0].NoTradeGap || out.Bars[1].NoTradeGap != tc.wantGp {
				t.Fatalf("gap flags = %t/%t, want false/%t", out.Bars[0].NoTradeGap, out.Bars[1].NoTradeGap, tc.wantGp)
			}
		})
	}
}

func TestStoredUpbitCompleteOnlyDropsIncompleteNeighbourGapProof(t *testing.T) {
	from := time.Date(2026, 1, 2, 9, 45, 0, 0, time.UTC)
	q := chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "15m", CompleteOnly: true,
		From: from, Until: from.Add(90 * time.Minute), AsOf: from.Add(120 * time.Minute)}
	load := q
	var minutes []chartseries.Row
	addMinutes := func(start time.Time, count int) {
		for minute := range count {
			minutes = append(minutes, chartseries.Row{
				At:    start.Add(time.Duration(minute) * time.Minute),
				Venue: "upbit", Source: "upbit_rest",
				Open: "100", High: "101", Low: "99", Close: "100", Volume: "1"})
		}
	}
	addMinutes(from, 15)                     // 09:45-10:00 complete
	addMinutes(from.Add(15*time.Minute), 5)  // 10:00-10:04 trades; 10:05-10:14 not covered
	addMinutes(from.Add(45*time.Minute), 15) // 10:30-10:45 complete
	var covered []chartseries.Span
	for minute := range 15 {
		at := from.Add(30*time.Minute + time.Duration(minute)*time.Minute) // 10:15-10:30 empty receipt
		covered = append(covered, chartseries.Span{From: at, Until: at.Add(time.Minute)})
	}
	db := &chartFixtureQuerier{
		minute:   func() (pgx.Rows, error) { return chartMinuteRows(minutes), nil },
		coverage: func() (pgx.Rows, error) { return chartCoverageRows(covered), nil },
	}
	out, err := readUpbitChartRows(context.Background(), db, q, load, chartseries.Result{})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if db.coverageReads != 1 {
		t.Fatalf("coverage reads = %d, want 1", db.coverageReads)
	}
	if len(out.Bars) != 2 || !out.Bars[0].At.Equal(from) || !out.Bars[1].At.Equal(from.Add(45*time.Minute)) {
		t.Fatalf("complete-only bars = %+v, want 09:45 and 10:30", out.Bars)
	}
	if out.Bars[1].NoTradeGap {
		t.Fatalf("10:30 kept a stale gap proof after the incomplete 10:00 bar dropped: %+v", out.Bars[1])
	}
}

func TestStoredUpbitTwelveHourReadsCoverageForMissingHour(t *testing.T) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	q := chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: from, Until: from.Add(12 * time.Hour), AsOf: from.Add(24 * time.Hour)}
	load := q
	load.Until = q.Until.Add(time.Hour)
	var minutes []chartseries.Row
	for hour := range 12 {
		if hour == 5 {
			continue
		}
		for minute := range 60 {
			minutes = append(minutes, chartseries.Row{
				At:    from.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute),
				Venue: "upbit", Source: "upbit_rest",
				Open: strconv.Itoa(100 + hour), High: strconv.Itoa(101 + hour), Low: strconv.Itoa(99 + hour),
				Close: strconv.Itoa(100 + hour), Volume: "1"})
		}
	}
	for _, tc := range []struct {
		name       string
		coverage   func() (pgx.Rows, error)
		wantBars   int
		wantReason string
	}{
		{"coverage proves the empty hour", func() (pgx.Rows, error) {
			return chartCoverageRows([]chartseries.Span{{From: from, Until: from.Add(12 * time.Hour)}}), nil
		}, 1, ""},
		{"coverage error drops the window", func() (pgx.Rows, error) {
			return nil, errors.New("coverage unavailable")
		}, 0, "coverage_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := &chartFixtureQuerier{
				minute:   func() (pgx.Rows, error) { return chartMinuteRows(minutes), nil },
				coverage: tc.coverage,
			}
			out, err := readUpbitChartRows(context.Background(), db, q, load, chartseries.Result{})
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if db.coverageReads != 1 {
				t.Fatalf("coverage reads = %d, want 1", db.coverageReads)
			}
			if len(out.Bars) != tc.wantBars {
				t.Fatalf("bars = %+v, want %d", out.Bars, tc.wantBars)
			}
			if tc.wantReason != "" && !slices.Contains(out.Reasons, tc.wantReason) {
				t.Fatalf("reasons = %v, want %s", out.Reasons, tc.wantReason)
			}
			if tc.wantBars == 1 {
				b := out.Bars[0]
				if !b.At.Equal(from) || !b.End.Equal(from.Add(12*time.Hour)) || !b.Complete ||
					b.Open != "100" || b.High != "112" || b.Low != "99" || b.Close != "111" ||
					b.Volume != "660" || b.Present != 11 || b.Expected != 12 {
					t.Errorf("12h bar = %+v", b)
				}
			}
		})
	}
}

func TestStoredUpbitTwelveHourRowLimitStopsCoverage(t *testing.T) {
	from := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	q := chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: from, Until: from.Add(42 * 24 * time.Hour), AsOf: from.Add(42 * 24 * time.Hour)}
	load := q
	load.Until = q.Until.Add(time.Hour)
	db := &chartFixtureQuerier{
		minute: func() (pgx.Rows, error) { return chartMinuteSequence(chartMinuteLimit, from), nil },
		coverage: func() (pgx.Rows, error) {
			return chartCoverageRows([]chartseries.Span{{From: from, Until: q.Until}}), nil
		},
	}
	out, err := readUpbitChartRows(context.Background(), db, q, load, chartseries.Result{})
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if db.coverageReads != 1 || !slices.Contains(out.Reasons, "incomplete_evidence") {
		t.Fatalf("coverage reads = %d, reasons = %v", db.coverageReads, out.Reasons)
	}
	// The read stopped at minute 15:59 of day 41. The window that follows the
	// last full one has a covered hour after that minute and must stay absent.
	lastWindow := from.Add(41 * 24 * time.Hour)
	if len(out.Bars) != 83 || !out.Bars[len(out.Bars)-1].At.Equal(lastWindow) {
		t.Fatalf("bars = %d, last = %s, want 83 ending at %s", len(out.Bars), out.Bars[len(out.Bars)-1].At, lastWindow)
	}
}
