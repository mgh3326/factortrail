package zonerecord_test

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/zonerecord"
	"github.com/mgh3326/factortrail/internal/zonerecord/zonetest"
)

const (
	btc = "BTCUSDT"
	eth = "ETHUSDT"
	sol = "SOLUSDT"
)

// after is a time counted from the first hour boundary after the bound,
// 2026-12-23T06:00Z.
func after(hours int) time.Time {
	return time.Date(2026, 12, 23, 6, 0, 0, 0, time.UTC).Add(time.Duration(hours) * time.Hour)
}

// seriesStart is more than 60 hours before the bound.
var seriesStart = time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

func runner(ex *zonetest.Exchange, store zonerecord.Store, symbols ...string) zonerecord.Runner {
	return zonerecord.Runner{Klines: binancepublic.NewWithTransport(ex), Store: store, Symbols: symbols}
}

// at runs once, five minutes after the hour boundary, seeing no later bar.
func at(t *testing.T, r zonerecord.Runner, ex *zonetest.Exchange, hour time.Time) zonerecord.Report {
	t.Helper()
	now := hour.Add(5 * time.Minute)
	ex.Now = now
	return r.Run(context.Background(), now, false)
}

func mustRun(t *testing.T, r zonerecord.Runner, ex *zonetest.Exchange, hour time.Time) zonerecord.Report {
	t.Helper()
	report := at(t, r, ex, hour)
	for _, s := range report.Symbols {
		if s.Error != "" || s.Skipped != "" {
			t.Fatalf("%s at %s: %q %q %v", s.Symbol, hour.Format(time.RFC3339), s.Error, s.Skipped, s.Cause())
		}
	}
	return report
}

// formation puts the three bars of a zone confirmed at the given hour: top 105,
// bottom 101, average 102.5, stop 100.45, first target 106.6.
func formation(ex *zonetest.Exchange, symbol string, confirmed time.Time) {
	b1 := confirmed.Add(-3 * time.Hour)
	ex.Hour(symbol, b1, "101", "101", "100.45", "101")
	ex.Hour(symbol, b1.Add(time.Hour), "101", "106", "101", "105")
	ex.Hour(symbol, b1.Add(2*time.Hour), "105", "106.6", "105", "106")
}

// flatAround is a symbol at 101 up to a zone's formation and above the zone at
// 106 after its confirmation.
func flatAround(ex *zonetest.Exchange, symbol string, confirmed, until time.Time) {
	ex.Flat(symbol, seriesStart, confirmed, "101")
	ex.Flat(symbol, confirmed, until, "106")
	formation(ex, symbol, confirmed)
}

// closedByBreakeven has a zone confirmed at after(0) that fills its first rung
// in hour 3, sells half at the target in hour 5 and the rest at breakeven in
// hour 8.
func closedByBreakeven(symbol string) *zonetest.Exchange {
	ex := zonetest.NewExchange()
	flatAround(ex, symbol, after(0), after(100))
	ex.Hour(symbol, after(3), "106", "106", "104.9", "106")
	ex.Hour(symbol, after(5), "106", "107", "106", "106.5")
	ex.Hour(symbol, after(8), "106", "106", "104", "106")
	return ex
}

func only(t *testing.T, store *zonetest.Store) zonerecord.Record {
	t.Helper()
	records := store.Records()
	if len(records) != 1 {
		t.Fatalf("%d records, want 1: %+v", len(records), records)
	}
	return records[0]
}

// walkExchange holds nine days of random walks with a few holes in them.
func walkExchange() *zonetest.Exchange {
	ex := zonetest.NewExchange()
	for i, symbol := range []string{btc, eth, sol} {
		ex.Walk(symbol, seriesStart, after(9*24), uint64(i+11))
	}
	// Minutes that never arrive.
	for _, hidden := range []struct {
		symbol string
		at     time.Time
	}{
		{btc, after(31).Add(7 * time.Minute)},
		{btc, after(110).Add(13 * time.Minute)},
		{eth, after(64).Add(59 * time.Minute)},
		{sol, after(12)},
	} {
		ex.Hide(hidden.symbol, "1m", hidden.at)
	}
	// An hour the exchange never serves.
	ex.Hide(sol, "1h", after(52))
	return ex
}

// replay runs at every hour boundary of [from, to] that run keeps.
func replay(t *testing.T, ex *zonetest.Exchange, store zonerecord.Store, run func(time.Time) bool) {
	t.Helper()
	r := runner(ex, store, btc, eth, sol)
	for hour := after(-6); !hour.After(after(8 * 24)); hour = hour.Add(time.Hour) {
		if !run(hour) {
			continue
		}
		for _, s := range at(t, r, ex, hour).Symbols {
			// Only the hour that is never served fails, and the next run catches up.
			if s.Error != "" && (s.Symbol != sol || !hour.Equal(after(53)) || s.Error != "last_hour_missing") {
				t.Fatalf("%s at %s: %s %v", s.Symbol, hour.Format(time.RFC3339), s.Error, s.Cause())
			}
		}
	}
}

// Acceptance 1: hourly runs, one late run and runs with two-day holes store the
// same candidates and outcomes.
func TestReplaySchedulesStoreTheSameRecords(t *testing.T) {
	ex := walkExchange()
	hourly := zonetest.NewStore()
	replay(t, ex, hourly, func(time.Time) bool { return true })
	want := zonetest.Comparable(hourly.Records())
	checkVariety(t, hourly.Records())

	for name, run := range map[string]func(time.Time) bool{
		"one late run": func(hour time.Time) bool { return hour.Equal(after(8 * 24)) },
		"two-day holes": func(hour time.Time) bool {
			hole := func(from int) bool { return !hour.Before(after(from)) && hour.Before(after(from+48)) }
			return !hole(20) && !hole(100)
		},
	} {
		t.Run(name, func(t *testing.T) {
			store := zonetest.NewStore()
			replay(t, ex, store, run)
			got := zonetest.Comparable(store.Records())
			if len(got) != len(want) {
				t.Fatalf("%d records, hourly has %d", len(got), len(want))
			}
			for i := range want {
				if !reflect.DeepEqual(got[i], want[i]) {
					t.Fatalf("record %d differs:\n got %+v %+v\nwant %+v %+v", i, got[i].Candidate, got[i].Outcome, want[i].Candidate, want[i].Outcome)
				}
			}
			for _, symbol := range []string{btc, eth, sol} {
				if !store.HoursThrough(symbol).Equal(after(8 * 24)) {
					t.Errorf("%s scanned through %s", symbol, store.HoursThrough(symbol))
				}
			}
		})
	}
}

// checkVariety keeps the comparison meaningful: the walks must reach every
// state, the usual exits and both sides of the eligibility filter.
func checkVariety(t *testing.T, records []zonerecord.Record) {
	t.Helper()
	seen := map[string]int{}
	overlaps := 0
	for i, r := range records {
		if !r.ConfirmedAt.After(zonerecord.Bound()) {
			t.Errorf("stored a zone confirmed at %s", r.ConfirmedAt)
		}
		if r.Backfilled || r.FirstSeenAt.Sub(r.ConfirmedAt) > 2*time.Hour {
			// Only the hour that is never served delays an hourly run.
			t.Errorf("hourly run backfilled %s %s", r.Symbol, r.ConfirmedAt)
		}
		if i > 0 && records[i-1].Symbol == r.Symbol && r.FormedOpen.Sub(records[i-1].FormedOpen) < 48*time.Hour {
			overlaps++
		}
		o := r.Outcome
		if o == nil {
			seen["unresolved"]++
			continue
		}
		seen[o.State]++
		seen["exit "+o.Exit]++
		seen["reason "+o.Reason]++
		if o.Eligible {
			seen["eligible"]++
		}
		if o.State == "gap_minutes" && len(o.Executions) > 0 {
			seen["gap after a fill"]++
		}
	}
	t.Logf("%d records, %d overlaps: %v", len(records), overlaps, seen)
	for _, want := range []string{"closed", "unfilled", "gap_minutes", "unresolved", "eligible",
		"exit stopped", "exit t1_be", "exit t1_t2", "reason stop_too_small", "reason reward_too_small"} {
		if seen[want] == 0 {
			t.Errorf("no %s record", want)
		}
	}
	if overlaps == 0 {
		t.Error("no overlapping zones")
	}
}

// Acceptance 2.
func TestSecondRunAtTheSameAsOfWritesNothing(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	r := runner(ex, store, btc, eth, sol)
	mustRun(t, r, ex, after(40))
	rows := store.Rows()
	if rows == 0 {
		t.Fatal("the first run stored nothing")
	}
	second := mustRun(t, r, ex, after(40))
	if store.Rows() != rows {
		t.Fatalf("second run added %d rows", store.Rows()-rows)
	}
	for _, s := range second.Symbols {
		if s.NewCandidates != 0 || s.NewOutcomes != (zonerecord.Outcomes{}) {
			t.Errorf("%s reports new rows: %+v", s.Symbol, s)
		}
	}
}

// Acceptance 3: the bound, and pivot history from before it.
func TestOnlyZonesConfirmedAfterTheBoundAreStored(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	ex.Flat(btc, seriesStart, after(30), "101")
	// A pivot low a day before the bound.
	ex.Hour(btc, after(-25), "101", "101", "95", "101")
	// Confirmed at 05:00, before the bound of 05:03. Its first bar stays at 101,
	// so it is no nearer pivot for the next zone.
	formation(ex, btc, after(-1))
	ex.Hour(btc, after(-4), "101", "101", "101", "101")
	ex.Hour(btc, after(-1), "106", "106", "101", "101")
	// Confirmed at 09:00.
	formation(ex, btc, after(3))
	ex.Flat(btc, after(3), after(30), "106")

	mustRun(t, runner(ex, store, btc), ex, after(10))
	got := only(t, store)
	if !got.ConfirmedAt.Equal(after(3)) || got.Stop != "95" || got.Top != "105" || got.Mid != "103" ||
		got.Bottom != "101" || got.Average != "102.5" || got.Risk != "7.5" || got.StopPercent != "7.317073170732" {
		t.Errorf("stored %+v", got.Candidate)
	}
	first := ex.Requests()[0]
	if want := after(-61); first.Interval != "1h" || !first.From.Equal(want) {
		t.Errorf("first read %+v, want hours from %s", first, want)
	}

	// A run before the bound stores no zone.
	early := zonetest.NewStore()
	mustRun(t, runner(ex, early, btc), ex, after(-1))
	if len(early.Records()) != 0 {
		t.Errorf("stored before the bound: %+v", early.Records())
	}
}

// Acceptance 4: every zone is stored, whatever its filters and neighbours.
func TestOverlappingAndTooSmallZonesAreStored(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	ex.Flat(btc, seriesStart, after(80), "101")
	// Three rising hours give two zones, one hour apart.
	ex.Hour(btc, after(1), "101", "101", "100.45", "101")
	ex.Hour(btc, after(2), "101", "106", "101", "105")
	ex.Hour(btc, after(3), "105", "110", "105", "109")
	ex.Hour(btc, after(4), "109", "113", "108", "112")
	ex.Hour(btc, after(5), "112", "112", "109", "110")
	// A narrow zone on its own symbol: stop 0.17 % below the average.
	ex.Flat(eth, seriesStart, after(80), "101")
	ex.Hour(eth, after(1), "101", "101", "100.9", "101")
	ex.Hour(eth, after(2), "101", "102", "101", "101.9")
	ex.Hour(eth, after(3), "101.9", "102", "101.2", "101.5")

	mustRun(t, runner(ex, store, btc, eth), ex, after(60))
	records := store.Records()
	if len(records) != 3 {
		t.Fatalf("records %+v", records)
	}
	a, b, narrow := records[0], records[1], records[2]
	if !a.ConfirmedAt.Equal(after(4)) || !b.ConfirmedAt.Equal(after(5)) || a.Top != "105" || b.Top != "108" || a.Outcome == nil || b.Outcome == nil {
		t.Errorf("overlapping zones: %+v %+v", a, b)
	}
	if o := narrow.Outcome; narrow.Symbol != eth || o == nil || o.Eligible || o.Reason != "stop_too_small" {
		t.Errorf("narrow zone: %+v %+v", narrow.Candidate, o)
	}
}

// Acceptance 5.
func TestMissingMinute(t *testing.T) {
	const zoneEnd = 48 // hours after the confirmation at after(0)
	missing := after(3).Add(10 * time.Minute)

	complete := zonetest.NewStore()
	ex := closedByBreakeven(btc)
	mustRun(t, runner(ex, complete, btc), ex, after(20))
	want := only(t, complete).Outcome
	if want == nil || want.State != "closed" || want.Exit != "t1_be" || !want.ResolvedAsOf.Equal(after(9)) || len(want.Executions) != 3 {
		t.Fatalf("complete outcome %+v", want)
	}

	t.Run("never arrives", func(t *testing.T) {
		ex, store := closedByBreakeven(btc), zonetest.NewStore()
		ex.Hide(btc, "1m", missing)
		r := runner(ex, store, btc)
		for _, hour := range []int{2, 4, 10, 30, zoneEnd - 1} {
			report := mustRun(t, r, ex, after(hour))
			if got := only(t, store); got.Outcome != nil || report.Symbols[0].Unresolved != 1 {
				t.Fatalf("stored an outcome at hour %d: %+v", hour, got.Outcome)
			}
		}
		report := mustRun(t, r, ex, after(zoneEnd))
		o := only(t, store).Outcome
		if o == nil || o.State != "gap_minutes" || o.GrossR != "" || o.NetR != "" || o.Exit != "" ||
			!o.ResolvedAsOf.Equal(after(zoneEnd)) || report.Symbols[0].NewOutcomes.GapMinutes != 1 || report.Symbols[0].Unresolved != 0 {
			t.Fatalf("after the life: %+v %+v", o, report.Symbols[0])
		}
	})

	t.Run("arrives in time", func(t *testing.T) {
		ex, store := closedByBreakeven(btc), zonetest.NewStore()
		ex.Hide(btc, "1m", missing)
		r := runner(ex, store, btc)
		mustRun(t, r, ex, after(20))
		if only(t, store).Outcome != nil {
			t.Fatal("stored an outcome over the gap")
		}
		ex.Show(btc, "1m", missing)
		mustRun(t, r, ex, after(30))
		got := only(t, store).Outcome
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("outcome %+v, want %+v", got, want)
		}
	})
}

// An hour the exchange never serves hides the touch from the hours while the
// minutes have it. A late run must still record what hourly runs did.
func TestMissingTouchHourRecordsTheSameForLateRuns(t *testing.T) {
	ex := zonetest.NewExchange()
	flatAround(ex, btc, after(0), after(20))
	// Hour 2 fills, reaches the target and returns to breakeven.
	ex.Minute(btc, after(2).Add(10*time.Minute), "106", "106", "104.9", "106")
	ex.Minute(btc, after(2).Add(20*time.Minute), "106", "106.7", "106", "106")
	ex.Minute(btc, after(2).Add(30*time.Minute), "106", "106", "104.9", "106")
	ex.Hide(btc, "1h", after(2))
	// Hour 3 is higher than the target of the time.
	ex.Hour(btc, after(3), "106", "110", "106", "106")

	hourly := zonetest.NewStore()
	for hour := 1; hour <= 8; hour++ {
		at(t, runner(ex, hourly, btc), ex, after(hour))
	}
	late := zonetest.NewStore()
	mustRun(t, runner(ex, late, btc), ex, after(8))
	want, got := only(t, hourly), only(t, late)
	if o := want.Outcome; o == nil || o.Exit != "t1_be" || o.T1 != "106.6" || !o.ResolvedAsOf.Equal(after(3)) {
		t.Fatalf("hourly: %+v", o)
	}
	if !reflect.DeepEqual(got.Outcome, want.Outcome) {
		t.Fatalf("late %+v\nhourly %+v", got.Outcome, want.Outcome)
	}
}

// The record of a missing touch hour has no touch time. It is judged by the
// hour of its first fill.
func TestZoneSummaryTakesTheRecordOfAMissingTouchHour(t *testing.T) {
	ex := zonetest.NewExchange()
	flatAround(ex, btc, after(0), after(20))
	ex.Minute(btc, after(2).Add(10*time.Minute), "106", "106", "104.9", "106")
	ex.Minute(btc, after(2).Add(20*time.Minute), "106", "106.7", "106", "106")
	ex.Minute(btc, after(2).Add(30*time.Minute), "106", "106", "104.9", "106")
	ex.Hide(btc, "1h", after(2))

	store := zonetest.NewStore()
	mustRun(t, runner(ex, store, btc), ex, after(8))
	record := only(t, store)
	if o := record.Outcome; o == nil || o.State != "closed" || !o.Eligible || o.TouchOpen != nil {
		t.Fatalf("not the shape under test: %+v", o)
	}
	got, err := zonerecord.Summarize([]zonerecord.Record{record})
	if err != nil || got.Sample != 1 {
		t.Fatalf("sample %d, %v", got.Sample, err)
	}
}

// Acceptance 7: nothing from the unfinished hour.
func TestOutcomeWaitsForItsHourToClose(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	flatAround(ex, btc, after(0), after(20))
	// Minute 30 of hour 3 falls through every rung and the stop.
	ex.Minute(btc, after(3).Add(30*time.Minute), "106", "106", "100", "100")
	r := runner(ex, store, btc)

	now := after(3).Add(45 * time.Minute)
	ex.Now = now
	if report := r.Run(context.Background(), now, false); report.Failed() || !report.AsOf.Equal(after(3)) {
		t.Fatalf("report %+v", report)
	}
	if o := only(t, store).Outcome; o != nil {
		t.Fatalf("stored within the hour: %+v", o)
	}
	for _, request := range ex.Requests() {
		if request.Until.After(after(3)) {
			t.Errorf("read past the closed hour: %+v", request)
		}
	}
	mustRun(t, r, ex, after(4))
	o := only(t, store).Outcome
	if o == nil || o.State != "closed" || o.Exit != "stopped" || !o.ResolvedAsOf.Equal(after(4)) ||
		o.TouchOpen == nil || !o.TouchOpen.Equal(after(3)) || o.T1 != "106.6" || o.Reward != "2.000000000000" || !o.Eligible {
		t.Fatalf("after the hour closed: %+v", o)
	}
	stop := after(3).Add(30 * time.Minute)
	want := []zonerecord.Execution{
		{Kind: "fill", At: stop, Price: "105", Weight: "0.25", Reason: "rung"},
		{Kind: "fill", At: stop, Price: "103", Weight: "0.25", Reason: "rung"},
		{Kind: "fill", At: stop, Price: "101", Weight: "0.5", Reason: "rung"},
		{Kind: "exit", At: stop, Price: "100.45", Weight: "1", Reason: "stop"},
	}
	if !slices.Equal(o.Executions, want) {
		t.Errorf("executions %+v", o.Executions)
	}
}

// Acceptance 6: a failing symbol writes nothing, the others go on and the next
// good run catches up.
func TestFailedSymbolWritesNothingAndCatchesUp(t *testing.T) {
	const good, bad = 40, 100
	clean, store := walkExchange(), zonetest.NewStore()
	mustRun(t, runner(clean, store, btc, eth, sol), clean, after(good))
	mustRun(t, runner(clean, store, btc, eth, sol), clean, after(bad))
	want := zonetest.Comparable(store.Records())

	for name, c := range map[string]struct {
		break_, mend func(*zonetest.Exchange)
		class        string
	}{
		"missing last hour": {
			func(ex *zonetest.Exchange) { ex.Hide(eth, "1h", after(bad-1)) },
			func(ex *zonetest.Exchange) { ex.Show(eth, "1h", after(bad-1)) },
			"last_hour_missing",
		},
		"failed hour read": {
			func(ex *zonetest.Exchange) { ex.Status = failOn(eth, "1h", http.StatusInternalServerError) },
			func(ex *zonetest.Exchange) { ex.Status = nil },
			"read",
		},
		"failed minute read": {
			func(ex *zonetest.Exchange) { ex.Status = failOn(eth, "1m", http.StatusBadGateway) },
			func(ex *zonetest.Exchange) { ex.Status = nil },
			"read",
		},
	} {
		t.Run(name, func(t *testing.T) {
			ex, store := walkExchange(), zonetest.NewStore()
			r := runner(ex, store, btc, eth, sol)
			mustRun(t, r, ex, after(good))
			before := ethRecords(store)
			c.break_(ex)
			report := at(t, r, ex, after(bad))
			if !report.Failed() {
				t.Fatal("the report did not fail")
			}
			for _, s := range report.Symbols {
				wrote := store.HoursThrough(s.Symbol).Equal(after(bad))
				if s.Symbol == eth && (s.Error != c.class || wrote || s.NewCandidates != 0 || s.Unresolved != 0) {
					t.Errorf("eth: %+v, wrote %v", s, wrote)
				}
				if s.Symbol != eth && (s.Error != "" || !wrote) {
					t.Errorf("%s: %+v, wrote %v", s.Symbol, s, wrote)
				}
			}
			if got := ethRecords(store); !reflect.DeepEqual(got, before) {
				t.Errorf("the failed symbol changed")
			}
			c.mend(ex)
			mustRun(t, r, ex, after(bad))
			if got := zonetest.Comparable(store.Records()); !reflect.DeepEqual(got, want) {
				t.Errorf("after catching up: %d records, want %d", len(got), len(want))
			}
		})
	}
}

func failOn(symbol, interval string, status int) func(zonetest.Request) int {
	return func(r zonetest.Request) int {
		if r.Symbol == symbol && r.Interval == interval {
			return status
		}
		return 0
	}
}

func ethRecords(store *zonetest.Store) []zonerecord.Record {
	var out []zonerecord.Record
	for _, r := range store.Records() {
		if r.Symbol == eth {
			out = append(out, r)
		}
	}
	return out
}

func TestRateLimitEndsTheRunAtOnce(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusTeapot} {
		ex, store := walkExchange(), zonetest.NewStore()
		ex.Status = failOn(eth, "1m", status)
		report := at(t, runner(ex, store, btc, eth, sol), ex, after(45))
		got := report.Symbols
		if !report.Failed() || got[0].Error != "" || got[1].Error != "rate_limited" || got[2].Skipped != "rate_limited" || got[2].Error != "" {
			t.Fatalf("%d: %+v", status, got)
		}
		requests := ex.Requests()
		if last := requests[len(requests)-1]; last.Symbol != eth || last.Interval != "1m" {
			t.Errorf("%d: asked again after the refusal: %+v", status, last)
		}
		if !store.HoursThrough(eth).IsZero() || !store.HoursThrough(sol).IsZero() || store.HoursThrough(btc).IsZero() {
			t.Errorf("%d: wrong symbols wrote", status)
		}
	}
}

func TestLockedSymbolIsSkipped(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	store.Taken = map[string]bool{eth: true}
	report := at(t, runner(ex, store, btc, eth, sol), ex, after(45))
	got := report.Symbols
	if report.Failed() || got[1].Skipped != "locked" || got[1].Error != "" || got[0].Skipped != "" || got[2].Skipped != "" {
		t.Fatalf("%+v", got)
	}
	for _, r := range ex.Requests() {
		if r.Symbol == eth {
			t.Fatalf("read a locked symbol: %+v", r)
		}
	}
}

// Acceptance 9: a dry run computes the same and never takes the write path.
func TestDryRunStoresNothing(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	r := runner(ex, store, btc, eth, sol)
	now := after(45).Add(5 * time.Minute)
	ex.Now = now
	dry := r.Run(context.Background(), now, true)
	if store.WriteCalls() != 0 || store.Rows() != 0 || dry.Failed() || !dry.DryRun {
		t.Fatalf("dry run: %d write calls, %d rows, %+v", store.WriteCalls(), store.Rows(), dry)
	}
	real := r.Run(context.Background(), now, false)
	if !reflect.DeepEqual(dry.Symbols, real.Symbols) {
		t.Errorf("dry %+v\nreal %+v", dry.Symbols, real.Symbols)
	}
	if real.Symbols[0].NewCandidates == 0 {
		t.Error("nothing to compare")
	}
}

func TestStoreFailureIsReportedAsDatabase(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	store.Err = errors.New("down")
	for _, dryRun := range []bool{false, true} {
		report := runner(ex, store, btc, eth).Run(context.Background(), after(45), dryRun)
		if !report.Failed() || report.Symbols[0].Error != "database" || report.Symbols[1].Error != "database" {
			t.Errorf("dry run %v: %+v", dryRun, report.Symbols)
		}
	}
}

// After downtime the reads are paged at 500 bars, one minute range for all
// unresolved zones, with a pause between requests.
func TestLateRunPagesAndPauses(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	const pause = 3 * time.Millisecond
	r := runner(ex, store, btc)
	r.Pause = pause
	started := time.Now()
	mustRun(t, r, ex, after(8*24))
	elapsed := time.Since(started)

	requests := ex.Requests()
	if elapsed < time.Duration(len(requests)-1)*pause {
		t.Errorf("%d requests in %s", len(requests), elapsed)
	}
	var minutes []zonetest.Request
	for _, request := range requests {
		step := time.Hour
		if request.Interval == "1m" {
			step = time.Minute
			minutes = append(minutes, request)
		}
		if n := request.Until.Sub(request.From) / step; n < 1 || n > 500 {
			t.Errorf("request of %d bars", n)
		}
	}
	if len(minutes) < 10 {
		t.Fatalf("%d minute requests", len(minutes))
	}
	for i := 1; i < len(minutes); i++ {
		if !minutes[i].From.Equal(minutes[i-1].Until) {
			t.Errorf("minute pages are not one range: %+v then %+v", minutes[i-1], minutes[i])
		}
	}
	first := store.Records()[0]
	if !minutes[0].From.Equal(first.ConfirmedAt) || !minutes[len(minutes)-1].Until.Equal(after(8*24)) {
		t.Errorf("minutes %s..%s", minutes[0].From, minutes[len(minutes)-1].Until)
	}
	// Seen days late, so every old zone is backfilled.
	if !first.Backfilled {
		t.Errorf("not backfilled: %+v", first.Candidate)
	}
}

// The requests of a pass: listing the open zones reads nothing of its own.
func TestPassRequestCount(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	r := runner(ex, store, btc, eth, sol)
	asked := 0
	for _, pass := range []struct {
		name   string
		hour   int
		dryRun bool
		want   int
	}{
		{"first dry run", 45, true, 20},
		{"first run", 45, false, 20},
		{"same as_of again", 45, false, 11},
		{"next hour", 46, false, 11},
	} {
		ex.Now = after(pass.hour).Add(5 * time.Minute)
		if report := r.Run(context.Background(), ex.Now, pass.dryRun); report.Failed() {
			t.Fatalf("%s: %+v", pass.name, report)
		}
		if got := len(ex.Requests()) - asked; got != pass.want {
			t.Errorf("%s: %d requests, want %d", pass.name, got, pass.want)
		}
		asked = len(ex.Requests())
	}

	// A zone confirmed at as_of has no minute to read.
	fresh := zonetest.NewExchange()
	flatAround(fresh, btc, after(0), after(10))
	mustRun(t, runner(fresh, zonetest.NewStore(), btc), fresh, after(0))
	if got := len(fresh.Requests()); got != 1 {
		t.Errorf("confirmed at as_of: %d requests, want 1", got)
	}
}

func TestSymbolsAndBound(t *testing.T) {
	want := []string{btc, eth, sol, "XRPUSDT", "BNBUSDT", "DOGEUSDT"}
	if got := zonerecord.Symbols(); !slices.Equal(got, want) {
		t.Errorf("symbols %v", got)
	}
	if got := zonerecord.Bound(); got.Format(time.RFC3339) != "2026-12-23T05:03:00Z" {
		t.Errorf("bound %s", got)
	}
}

// Backfilled means first seen more than two hours after the confirmation.
func TestBackfilledBoundary(t *testing.T) {
	for _, c := range []struct {
		late time.Duration
		want bool
	}{{2 * time.Hour, false}, {2*time.Hour + time.Microsecond, true}} {
		ex, store := closedByBreakeven(btc), zonetest.NewStore()
		now := after(0).Add(c.late)
		ex.Now = now
		if report := runner(ex, store, btc).Run(context.Background(), now, false); report.Failed() {
			t.Fatalf("%+v", report)
		}
		if got := only(t, store); got.Backfilled != c.want || !got.FirstSeenAt.Equal(now) {
			t.Errorf("after %s: %+v", c.late, got.Candidate)
		}
	}
}
