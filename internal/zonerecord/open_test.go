package zonerecord_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/zonerecord"
	"github.com/mgh3326/factortrail/internal/zonerecord/zonetest"
)

// openFormation is formation with a chosen third bar, so a chosen first target.
func openFormation(ex *zonetest.Exchange, symbol string, confirmed time.Time, high string) {
	formation(ex, symbol, confirmed)
	ex.Hour(symbol, confirmed.Add(-time.Hour), "105", high, "105", high)
}

func listed(t *testing.T, report zonerecord.Report) []zonerecord.OpenZone {
	t.Helper()
	if len(report.Symbols) != 1 {
		t.Fatalf("%+v", report.Symbols)
	}
	return report.Symbols[0].Open
}

func oneListed(t *testing.T, report zonerecord.Report) zonerecord.OpenZone {
	t.Helper()
	open := listed(t, report)
	if len(open) != 1 {
		t.Fatalf("%d open zones, want 1: %+v", len(open), open)
	}
	return open[0]
}

func TestOpenZoneRaisesItsTargetWithNewHighs(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	ex.Flat(btc, seriesStart, after(0), "101")
	ex.Flat(btc, after(0), after(10), "105.5")
	openFormation(ex, btc, after(0), "106")
	ex.Hour(btc, after(2), "105.5", "107", "105.5", "105.5")
	r := runner(ex, store, btc)

	want := zonerecord.OpenZone{
		FormedOpen: after(-1), ConfirmedAt: after(0), ExpiresAt: after(48),
		Top: "105", Mid: "103", Bottom: "101", Stop: "100.45",
		Average: "102.5", Risk: "2.05", StopPercent: "2.000000000000",
		T1: "106", Reward: "1.707317073171", Reason: "reward_too_small", State: "waiting",
	}
	if got := oneListed(t, mustRun(t, r, ex, after(1))); !reflect.DeepEqual(got, want) {
		t.Errorf("before the high:\n got %+v\nwant %+v", got, want)
	}

	want.T1, want.Reward, want.Eligible, want.Reason = "107", "2.195121951220", true, ""
	got := oneListed(t, mustRun(t, r, ex, after(4)))
	if !reflect.DeepEqual(got, want) {
		t.Errorf("after the high:\n got %+v\nwant %+v", got, want)
	}
	line, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	const encoded = `{"formed_open":"2026-12-23T05:00:00Z","confirmed_at":"2026-12-23T06:00:00Z","expires_at":"2026-12-25T06:00:00Z",` +
		`"top":"105","mid":"103","bottom":"101","stop":"100.45","average":"102.5","risk":"2.05","stop_percent":"2.000000000000",` +
		`"t1":"107","reward":"2.195121951220","eligible":true,"state":"waiting"}`
	if string(line) != encoded {
		t.Errorf("encoded %s", line)
	}
}

func TestOpenZoneReasons(t *testing.T) {
	for reason, bars := range map[string][3][4]string{
		"stop_too_small":        {{"101", "101", "100.9", "101"}, {"101", "102", "101", "101.9"}, {"101.9", "102", "101.2", "101.5"}},
		"target_not_above_zone": {{"101", "101", "100.45", "101"}, {"101", "106", "101", "105"}, {"105", "105", "105", "105"}},
		"reward_too_small":      {{"101", "101", "100.45", "101"}, {"101", "106", "101", "105"}, {"105", "106", "105", "106"}},
	} {
		t.Run(reason, func(t *testing.T) {
			ex := zonetest.NewExchange()
			ex.Flat(btc, seriesStart, after(0), "101")
			for i, b := range bars {
				ex.Hour(btc, after(i-3), b[0], b[1], b[2], b[3])
			}
			got := oneListed(t, mustRun(t, runner(ex, zonetest.NewStore(), btc), ex, after(0)))
			if got.Eligible || got.Reason != reason {
				t.Errorf("%+v", got)
			}
		})
	}
}

func TestOpenZoneFilledKeepsTheTargetOfItsTouch(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	flatAround(ex, btc, after(0), after(10))
	ex.Hour(btc, after(1), "106", "106.8", "106", "106")
	// Fills the first rung.
	ex.Hour(btc, after(2), "106", "106", "104.9", "105.5")
	// Sells half at the target and stays above breakeven.
	ex.Hour(btc, after(3), "106", "108", "105.5", "106")

	got := oneListed(t, mustRun(t, runner(ex, store, btc), ex, after(6)))
	if got.State != "open" || got.TouchOpen == nil || !got.TouchOpen.Equal(after(2)) ||
		got.T1 != "106.8" || got.Reward != "2.097560975610" || !got.Eligible {
		t.Fatalf("%+v", got)
	}
}

func TestOpenZoneUsesFirstFillWhenHourlyTouchIsMissingOrLate(t *testing.T) {
	for _, name := range []string{"missing", "late"} {
		t.Run(name, func(t *testing.T) {
			ex, store := zonetest.NewExchange(), zonetest.NewStore()
			flatAround(ex, btc, after(0), after(20))
			openFormation(ex, btc, after(0), "106.2")
			ex.Hour(btc, after(1), "106", "106.5", "106", "106")
			// The missing hour fills only the first rung, below its limit.
			ex.Minute(btc, after(2).Add(10*time.Minute), "104.8", "105", "104.8", "105")
			ex.Hide(btc, "1h", after(2))
			ex.Hour(btc, after(3), "106", "107", "106", "106")
			if name == "late" {
				// This hourly touch stays above the fill price.
				ex.Hour(btc, after(4), "106", "106", "104.9", "106")
			}
			ex.Hour(btc, after(6), "106", "107.5", "106", "106")
			r := runner(ex, store, btc)

			touch := after(2)
			want := zonerecord.OpenZone{
				FormedOpen: after(-1), ConfirmedAt: after(0), ExpiresAt: after(48),
				Top: "105", Mid: "103", Bottom: "101", Stop: "100.45",
				Average: "102.5", Risk: "2.05", StopPercent: "2.000000000000",
				T1: "106.5", Reward: "1.951219512195", Reason: "reward_too_small",
				State: "open", TouchOpen: &touch,
			}
			for _, hour := range []int{5, 8} {
				got := oneListed(t, mustRun(t, r, ex, after(hour)))
				if !reflect.DeepEqual(got, want) {
					t.Errorf("as of hour %d: got %+v, want %+v", hour, got, want)
				}
				if got := only(t, store).Outcome; got != nil {
					t.Fatalf("as of hour %d: stored outcome %+v", hour, got)
				}
			}

			// A gap after the fill still reports the hourly values.
			ex.Hide(btc, "1m", after(4).Add(45*time.Minute))
			want.State, want.TouchOpen = "gap_minutes", nil
			want.T1, want.Reward, want.Eligible, want.Reason = "107.5", "2.439024390244", true, ""
			if name == "late" {
				hourlyTouch := after(4)
				want.TouchOpen = &hourlyTouch
				want.T1, want.Reward = "107", "2.195121951220"
			}
			got := oneListed(t, mustRun(t, r, ex, after(9)))
			if !reflect.DeepEqual(got, want) {
				t.Errorf("gap after fill: got %+v, want %+v", got, want)
			}
		})
	}
}

func TestOpenZoneConfirmedAtAsOfAndAfterIt(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	flatAround(ex, btc, after(0), after(20))
	// A second zone above the first, which it never touches.
	ex.Hour(btc, after(5), "106", "106", "105.9", "106")
	ex.Hour(btc, after(6), "106", "111", "106", "110")
	ex.Hour(btc, after(7), "110", "111.6", "110", "111")
	ex.Flat(btc, after(8), after(20), "111")
	r := runner(ex, store, btc)

	got := oneListed(t, mustRun(t, r, ex, after(0)))
	if !got.ConfirmedAt.Equal(after(0)) || got.State != "waiting" || got.TouchOpen != nil ||
		got.T1 != "106.6" || got.Reward != "2.000000000000" || !got.Eligible || got.Reason != "" {
		t.Fatalf("confirmed at as_of: %+v", got)
	}

	// A later clock stores the zone of after(8); an earlier one then reads.
	later := mustRun(t, r, ex, after(10))
	if open := listed(t, later); len(open) != 2 || !open[0].ConfirmedAt.Equal(after(0)) || !open[1].ConfirmedAt.Equal(after(8)) {
		t.Fatalf("not two zones, oldest first: %+v", open)
	}
	earlier := mustRun(t, r, ex, after(5))
	if got := oneListed(t, earlier); !got.ConfirmedAt.Equal(after(0)) || earlier.Symbols[0].Unresolved != 2 {
		t.Fatalf("unresolved %d, %+v", earlier.Symbols[0].Unresolved, got)
	}
}

func TestOpenZoneWithAMissingMinute(t *testing.T) {
	ex, store := zonetest.NewExchange(), zonetest.NewStore()
	flatAround(ex, btc, after(0), after(20))
	ex.Hide(btc, "1m", after(1).Add(10*time.Minute))
	got := oneListed(t, mustRun(t, runner(ex, store, btc), ex, after(3)))
	if got.State != "gap_minutes" || got.TouchOpen != nil {
		t.Fatalf("%+v", got)
	}
}

// The dry run, the recording run and the next run at the same as_of list the
// same zones, and every unresolved one.
func TestOpenZonesAreTheSameInEveryMode(t *testing.T) {
	ex, store := walkExchange(), zonetest.NewStore()
	r := runner(ex, store, btc, eth, sol)
	seen := map[string]int{}
	for hour := after(0); !hour.After(after(8 * 24)); hour = hour.Add(time.Hour) {
		now := hour.Add(5 * time.Minute)
		ex.Now = now
		dry := r.Run(context.Background(), now, true)
		first := r.Run(context.Background(), now, false)
		second := r.Run(context.Background(), now, false)
		for i, s := range first.Symbols {
			if s.Error != "" { // the hour that is never served
				continue
			}
			for name, other := range map[string]zonerecord.SymbolReport{"dry": dry.Symbols[i], "second": second.Symbols[i]} {
				if !reflect.DeepEqual(other.Open, s.Open) {
					t.Fatalf("%s at %s, %s run:\n%+v\n%+v", s.Symbol, hour.Format(time.RFC3339), name, other.Open, s.Open)
				}
			}
			if len(s.Open) != s.Unresolved {
				t.Fatalf("%s at %s: %d listed, %d unresolved", s.Symbol, hour.Format(time.RFC3339), len(s.Open), s.Unresolved)
			}
			for _, z := range s.Open {
				seen[z.State]++
				if z.TouchOpen != nil {
					seen["touched"]++
				}
			}
		}
	}
	for _, want := range []string{"waiting", "open", "gap_minutes", "touched"} {
		if seen[want] == 0 {
			t.Errorf("no %s zone listed: %v", want, seen)
		}
	}
}

func TestOpenZoneLeavesWhenItsOutcomeIsFinal(t *testing.T) {
	ex, store := closedByBreakeven(btc), zonetest.NewStore()
	r := runner(ex, store, btc)
	oneListed(t, mustRun(t, r, ex, after(7)))
	report := mustRun(t, r, ex, after(9))
	if open := listed(t, report); report.Symbols[0].NewOutcomes.Closed != 1 || len(open) != 0 {
		t.Fatalf("%+v", report.Symbols[0])
	}
}

// commitFails is a store whose transaction fails after the plan was computed.
type commitFails struct {
	*zonetest.Store
	planned *int
}

func (s commitFails) RecordZones(ctx context.Context, rule, symbol string, plan func(context.Context, zonerecord.SymbolState) (zonerecord.Batch, error)) error {
	return s.Store.RecordZones(ctx, rule, symbol, func(planCtx context.Context, state zonerecord.SymbolState) (zonerecord.Batch, error) {
		batch, err := plan(planCtx, state)
		if err != nil {
			return batch, err
		}
		*s.planned += len(batch.Candidates)
		return zonerecord.Batch{}, errors.New("commit failed")
	})
}

// planExpired runs the plan under a deadline that has already passed, as the
// store does after the plan timeout.
type planExpired struct{ *zonetest.Store }

func (s planExpired) RecordZones(ctx context.Context, rule, symbol string, plan func(context.Context, zonerecord.SymbolState) (zonerecord.Batch, error)) error {
	state, err := s.Store.ZoneState(ctx, rule, symbol)
	if err != nil {
		return err
	}
	expired, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel()
	_, err = plan(expired, state)
	return err
}

// A plan that reaches its deadline fails that symbol; it is not a skipped lock.
func TestPlanDeadlineFailsTheSymbol(t *testing.T) {
	ex, store := zonetest.NewExchange(), planExpired{zonetest.NewStore()}
	ex.Flat(btc, seriesStart, after(10), "101")
	r := runner(ex, store, btc)
	now := after(3).Add(5 * time.Minute)
	ex.Now = now
	report := r.Run(context.Background(), now, false)
	got := report.Symbols[0]
	if got.Error == "" || got.Skipped != "" || !report.Failed() {
		t.Fatalf("plan deadline: %+v", got)
	}
}

// encodedOpen returns the open field of every symbol as it is printed.
func encodedOpen(t *testing.T, report zonerecord.Report) []string {
	t.Helper()
	line, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	var printed struct {
		Symbols []map[string]json.RawMessage `json:"symbols"`
	}
	if err := json.Unmarshal(line, &printed); err != nil {
		t.Fatal(err)
	}
	var open []string
	for _, s := range printed.Symbols {
		open = append(open, string(s["open"]))
	}
	return open
}

func TestUnfinishedSymbolHasAnEmptyOpenList(t *testing.T) {
	// Every symbol has an open zone, so an empty list is not for lack of one.
	exchange := func() *zonetest.Exchange {
		ex := zonetest.NewExchange()
		for _, symbol := range []string{btc, eth, sol} {
			flatAround(ex, symbol, after(0), after(10))
		}
		return ex
	}
	run := func(ex *zonetest.Exchange, store zonerecord.Store, dryRun bool) zonerecord.Report {
		ex.Now = after(3).Add(5 * time.Minute)
		return runner(ex, store, btc, eth, sol).Run(context.Background(), ex.Now, dryRun)
	}
	for i, open := range encodedOpen(t, run(exchange(), zonetest.NewStore(), false)) {
		if open == "[]" {
			t.Fatalf("symbol %d has no open zone to hide", i)
		}
	}

	locked := zonetest.NewStore()
	locked.Taken = map[string]bool{eth: true}
	planned := 0
	for name, c := range map[string]struct {
		status func(zonetest.Request) int
		store  zonerecord.Store
		dryRun bool
		empty  []bool // by symbol
	}{
		"failed read":    {status: failOn(eth, "1m", http.StatusBadGateway), store: zonetest.NewStore(), empty: []bool{false, true, false}},
		"rate limited":   {status: failOn(eth, "1m", http.StatusTooManyRequests), store: zonetest.NewStore(), empty: []bool{false, true, true}},
		"locked":         {store: locked, empty: []bool{false, true, false}},
		"commit failed":  {store: commitFails{zonetest.NewStore(), &planned}, empty: []bool{true, true, true}},
		"store down":     {store: &zonetest.Store{Err: errors.New("down")}, empty: []bool{true, true, true}},
		"store down dry": {store: &zonetest.Store{Err: errors.New("down")}, dryRun: true, empty: []bool{true, true, true}},
	} {
		t.Run(name, func(t *testing.T) {
			ex := exchange()
			ex.Status = c.status
			for i, open := range encodedOpen(t, run(ex, c.store, c.dryRun)) {
				if c.empty[i] != (open == "[]") || open == "" || open == "null" {
					t.Errorf("symbol %d: open %s", i, open)
				}
			}
		})
	}
	if planned != 3 {
		t.Errorf("the failed commits had %d candidates planned, want 3", planned)
	}
}
