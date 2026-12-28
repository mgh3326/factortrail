package tradeplanscore

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

var t0 = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC) // published_at, aligned to 1h

// hb is one hourly bar by its high, low and close.
type hb struct{ h, l, c string }

// seq lays bars on hourly opens from t0.
func seq(bars ...hb) map[time.Time]predictionscore.Lookup {
	out := map[time.Time]predictionscore.Lookup{}
	for i, b := range bars {
		open := t0.Add(time.Duration(i) * time.Hour)
		out[open] = predictionscore.Lookup{Bar: predictionscore.Bar{OpenAt: open, CloseAt: open.Add(time.Hour), High: b.h, Low: b.l, Close: b.c}}
	}
	return out
}

// longPlan: zone 100-110, stop 90, entry 110, risk 20.
func longPlan(rule, partial string, targets ...string) predictions.PlanRow {
	return predictions.PlanRow{
		ID: 1, AuthorKind: "analyst", Author: "x", Symbol: "BINANCE:BTCUSDT", TF: "1h", Side: "long",
		PublishedAt: t0, EntryLow: "100", EntryHigh: "110", EntryRule: rule, Stop: "90", Targets: targets,
		Partial: partial, ExpiresAt: t0.Add(24 * time.Hour), RecordMode: "live",
	}
}

// shortPlan mirrors longPlan around 0: zone 100-110, stop 120, entry 100, risk 20.
func shortPlan(rule, partial string, targets ...string) predictions.PlanRow {
	p := longPlan(rule, partial, targets...)
	p.Side, p.Stop = "short", "120"
	return p
}

var (
	afterExpiry = t0.Add(48 * time.Hour)
	midway      = t0.Add(10 * time.Hour)
)

// eval replays p at now; midway means "right after the last bar given".
func eval(p predictions.PlanRow, found map[time.Time]predictionscore.Lookup, now time.Time) Result {
	if now.Equal(midway) {
		now = t0.Add(time.Duration(len(found)) * time.Hour)
	}
	return Evaluate(p, found, now)
}

// padded repeats bar b until the plan's 24 hourly bars exist.
func padded(found map[time.Time]predictionscore.Lookup, b hb) map[time.Time]predictionscore.Lookup {
	for i := len(found); i < 24; i++ {
		open := t0.Add(time.Duration(i) * time.Hour)
		found[open] = predictionscore.Lookup{Bar: predictionscore.Bar{OpenAt: open, CloseAt: open.Add(time.Hour), High: b.h, Low: b.l, Close: b.c}}
	}
	return found
}

func wantR(t *testing.T, r Result, want string) {
	t.Helper()
	if r.R == nil || r.R.FloatString(4) != want {
		got := "nil"
		if r.R != nil {
			got = r.R.FloatString(4)
		}
		t.Errorf("R = %s, want %s (state %s)", got, want, r.State)
	}
}

func wantState(t *testing.T, r Result, state, reason string) {
	t.Helper()
	if r.State != state || r.Reason != reason {
		t.Errorf("state = %s (%s), want %s (%s)", r.State, r.Reason, state, reason)
	}
}

func TestTouchFillsAtTheZoneEdgeAndTheTargetPaysItsR(t *testing.T) {
	p := longPlan("touch", "none", "120")
	r := eval(p, seq(hb{"130", "120", "125"}, hb{"125", "108", "112"}, hb{"121", "111", "120"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "0.5000") // (120-110)/(110-90)
	if !r.Entered || r.EntryPrice != "110" || r.TargetsHit != 1 || r.ExitPrice != "120.00000000" {
		t.Errorf("result = %+v", r)
	}
}

func TestStopPaysMinusOne(t *testing.T) {
	r := eval(longPlan("touch", "none", "120"), seq(hb{"130", "120", "125"}, hb{"112", "108", "110"}, hb{"109", "89", "95"}), midway)
	wantState(t, r, StateStopped, ReasonStopHit)
	wantR(t, r, "-1.0000")
}

func TestEntryBarOrderIsUnknownSoItDecidesOnlyWhatItProves(t *testing.T) {
	p := longPlan("touch", "none", "120")
	// the fill bar reaches the stop and a target: ambiguous, no R
	r := eval(p, seq(hb{"125", "85", "100"}), midway)
	wantState(t, r, StateAmbiguous, ReasonSameBarStopTarget)
	if r.R != nil || !r.Entered {
		t.Errorf("ambiguous result = %+v, want entered without R", r)
	}
	// the fill bar reaches the stop alone: stopped
	wantState(t, eval(p, seq(hb{"112", "85", "100"}), midway), StateStopped, ReasonStopHit)
	// the fill bar reaches the target alone: not credited, the plan stays open
	r = eval(p, seq(hb{"125", "105", "110"}), midway)
	wantState(t, r, StateOpen, ReasonPositionOpen)
	if r.TargetsHit != 0 {
		t.Errorf("targets hit = %d, want 0 in the fill bar", r.TargetsHit)
	}
	// the next bar then pays it
	wantState(t, eval(p, seq(hb{"125", "105", "110"}, hb{"121", "110", "120"}), midway), StateTargetHit, ReasonLastTargetHit)
}

func TestSameBarStopAndTargetAfterFillIsAmbiguous(t *testing.T) {
	r := eval(longPlan("touch", "none", "120"), seq(hb{"112", "108", "110"}, hb{"125", "85", "100"}), midway)
	wantState(t, r, StateAmbiguous, ReasonSameBarStopTarget)
	if r.R != nil {
		t.Errorf("ambiguous plan has R %s", r.R.FloatString(4))
	}
}

func TestCloseBackNeedsACloseBeyondTheEdgeWhereTouchFillsAtOnce(t *testing.T) {
	// bar 1 dips into the zone and closes below its top edge; bar 2 closes above it
	bars := seq(hb{"112", "104", "108"}, hb{"113", "107", "111"}, hb{"125", "112", "122"})
	touch := eval(longPlan("touch", "none", "120"), bars, midway)
	if !touch.Entered || *touch.EntryBarOpen != t0 {
		t.Errorf("touch entry bar = %v, want %v", touch.EntryBarOpen, t0)
	}
	cb := eval(longPlan("close_back", "none", "120"), bars, midway)
	if !cb.Entered || *cb.EntryBarOpen != t0.Add(time.Hour) {
		t.Fatalf("close_back entry bar = %v, want %v", cb.EntryBarOpen, t0.Add(time.Hour))
	}
	// the bar that confirms is not judged; the next one is
	wantState(t, cb, StateTargetHit, ReasonLastTargetHit)
	if *cb.ExitBarOpen != t0.Add(2*time.Hour) {
		t.Errorf("exit bar = %v, want the bar after the confirming one", cb.ExitBarOpen)
	}
	// a close exactly on the edge is not back beyond it
	wantState(t, eval(longPlan("close_back", "none", "120"), seq(hb{"112", "104", "110"}), midway), StatePending, ReasonWaitingForEntry)
	// same-bar confirmation
	same := eval(longPlan("close_back", "none", "120"), seq(hb{"118", "104", "112"}), midway)
	wantState(t, same, StateOpen, ReasonPositionOpen)
}

func TestCloseBackVoidsWhenTheStopIsReachedBeforeTheFill(t *testing.T) {
	r := eval(longPlan("close_back", "none", "120"), seq(hb{"112", "104", "108"}, hb{"113", "88", "112"}), midway)
	wantState(t, r, StateNotTriggered, ReasonStopBeforeEntry)
	if r.Entered {
		t.Error("a voided plan has no position")
	}
}

func TestPartialHalfThenStopToEntryAppliesFromTheNextBar(t *testing.T) {
	p := longPlan("touch", "half_at_t1_then_stop_to_entry", "120", "130")
	fill := hb{"112", "108", "111"}
	// t1 and a dip to the entry in one bar: the moved stop is not in force yet
	r := eval(p, seq(fill, hb{"121", "105", "115"}), midway)
	wantState(t, r, StateOpen, ReasonPositionOpen)
	if r.TargetsHit != 1 {
		t.Fatalf("targets hit = %d, want 1", r.TargetsHit)
	}
	// the next bar touches the entry price: the rest leaves at 110, R = half of t1's 0.5
	r = eval(p, seq(fill, hb{"121", "108", "115"}, hb{"116", "109", "112"}), midway)
	wantState(t, r, StateStopped, ReasonStopToEntry)
	wantR(t, r, "0.2500")
	// the rest reaches t2: 0.5*0.5 + 0.5*1.0
	r = eval(p, seq(fill, hb{"121", "111", "115"}, hb{"131", "113", "130"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "0.7500")
	// both targets in one bar
	r = eval(p, seq(fill, hb{"131", "111", "130"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "0.7500")
	// the original stop still applies before t1
	wantState(t, eval(p, seq(fill, hb{"119", "89", "95"}), midway), StateStopped, ReasonStopHit)
}

func TestPartialHalfWithOneTargetRidesToExpiryAtTheEntryStop(t *testing.T) {
	p := longPlan("touch", "half_at_t1_then_stop_to_entry", "120")
	bars := seq(hb{"112", "108", "111"}, hb{"121", "111", "118"}, hb{"125", "113", "124"})
	wantState(t, eval(p, bars, midway), StateOpen, ReasonPositionOpen)
	r := eval(p, padded(bars, hb{"125", "113", "124"}), afterExpiry)
	wantState(t, r, StateExpiredOpen, ReasonMarkToClose) // mark = the last bar's close
	wantR(t, r, "0.6000")                                // 0.5*0.5 + 0.5*(124-110)/20
}

func TestShortIsTheMirror(t *testing.T) {
	// entry is the zone's low edge, 100; stop 120; risk 20; target 90 pays 0.5
	hit := eval(shortPlan("touch", "none", "90"), seq(hb{"101", "92", "95"}, hb{"96", "89", "90"}), midway)
	wantState(t, hit, StateTargetHit, ReasonLastTargetHit)
	wantR(t, hit, "0.5000")
	if hit.EntryPrice != "100" {
		t.Errorf("short entry = %s, want 100", hit.EntryPrice)
	}
	stop := eval(shortPlan("touch", "none", "90"), seq(hb{"103", "98", "99"}, hb{"121", "99", "118"}), midway)
	wantState(t, stop, StateStopped, ReasonStopHit)
	wantR(t, stop, "-1.0000")
	// close_back: a short is confirmed by a close below entry_low
	cb := eval(shortPlan("close_back", "none", "90"), seq(hb{"106", "99", "104"}, hb{"101", "95", "98"}), midway)
	if !cb.Entered || *cb.EntryBarOpen != t0.Add(time.Hour) {
		t.Errorf("short close_back entry = %v", cb.EntryBarOpen)
	}
	wantState(t, eval(shortPlan("touch", "none", "90"), seq(hb{"101", "99", "100"}, hb{"125", "89", "100"}), midway), StateAmbiguous, ReasonSameBarStopTarget)
}

func TestMarkToCloseAtExpiryAndNotTriggered(t *testing.T) {
	p := longPlan("touch", "none", "130")
	bars := seq(hb{"112", "108", "111"}, hb{"113", "105", "100"})
	wantState(t, eval(p, bars, midway), StateOpen, ReasonPositionOpen)
	r := eval(p, padded(seq(hb{"112", "108", "111"}, hb{"113", "105", "100"}), hb{"113", "105", "100"}), afterExpiry)
	wantState(t, r, StateExpiredOpen, ReasonMarkToClose)
	wantR(t, r, "-0.5000") // (100-110)/20
	// a plan that never fills: pending until expiry, then not triggered
	away := seq(hb{"150", "140", "145"})
	wantState(t, eval(p, away, midway), StatePending, ReasonWaitingForEntry)
	wantState(t, eval(p, padded(seq(hb{"150", "140", "145"}), hb{"150", "140", "145"}), afterExpiry), StateNotTriggered, ReasonExpiredNoEntry)
}

func TestMissingBarBeforeTheDecisionIsUnknownNeverALoss(t *testing.T) {
	p := longPlan("touch", "none", "120")
	bars := seq(hb{"112", "108", "111"}, hb{"113", "105", "110"}, hb{"109", "89", "95"})
	delete(bars, t0.Add(time.Hour))
	r := eval(p, bars, midway)
	wantState(t, r, StateUnknown, ReasonBarMissing)
	if r.R != nil {
		t.Error("unknown has no R")
	}
	// a gap before the zone was ever touched also leaves the entry unknown
	gap := seq(hb{"150", "140", "145"}, hb{"150", "140", "145"}, hb{"112", "108", "111"})
	delete(gap, t0)
	wantState(t, eval(p, gap, midway), StateUnknown, ReasonBarMissing)
	// a gap after the stop decided it changes nothing
	late := seq(hb{"112", "108", "111"}, hb{"109", "89", "95"})
	wantState(t, eval(p, late, midway), StateStopped, ReasonStopHit)
	for name, tc := range map[string]struct {
		lookup predictionscore.Lookup
		reason string
	}{
		"no prices":      {predictionscore.Lookup{Err: predictionscore.ErrCoverageUnknown}, ReasonCoverageUnknown},
		"not configured": {predictionscore.Lookup{Err: predictionscore.ErrNotConfigured}, ReasonNotConfigured},
		"source error":   {predictionscore.Lookup{Err: errors.New("boom")}, ReasonSourceError},
		"partial bar": {predictionscore.Lookup{Bar: predictionscore.Bar{OpenAt: t0, CloseAt: t0.Add(time.Hour), High: "150", Low: "140", Close: "145", Partial: true}},
			ReasonCoverageUnknown},
	} {
		got := eval(p, map[time.Time]predictionscore.Lookup{t0: tc.lookup}, midway)
		if got.State != StateUnknown || got.Reason != tc.reason {
			t.Errorf("%s: %s (%s), want unknown (%s)", name, got.State, got.Reason, tc.reason)
		}
	}
}

func TestOnlyBarsOpeningAtOrAfterPublicationAreUsed(t *testing.T) {
	p := longPlan("touch", "none", "120")
	p.PublishedAt = t0.Add(30 * time.Minute) // mid-bar: the bar that opened at t0 was already running
	opens := Opens(p, midway)
	if opens[0] != t0.Add(time.Hour) {
		t.Fatalf("first bar = %v, want the next whole bar %v", opens[0], t0.Add(time.Hour))
	}
	p.PublishedAt = t0
	if got := Opens(p, midway)[0]; got != t0 {
		t.Errorf("a plan published exactly at an open starts with that bar, got %v", got)
	}
	// a bar not closed yet at now is not read
	if got := Opens(p, t0.Add(150*time.Minute)); len(got) != 2 {
		t.Errorf("bars at 02:30 = %d, want 2 closed ones", len(got))
	}
}

// close_back fills at the confirming close, so R, the entry price and the moved
// stop are measured from it, not from the zone edge.
func TestCloseBackIsScoredFromTheConfirmingClose(t *testing.T) {
	// zone 100-110, stop 90; bar 1 confirms with close 111, bar 2 reaches T1 120
	bars := seq(hb{"112", "104", "108"}, hb{"113", "107", "111"}, hb{"125", "112", "122"})
	r := eval(longPlan("close_back", "none", "120"), bars, midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "0.4286") // (120-111)/(111-90), not (120-110)/(110-90)
	if r.EntryPrice != "111" {
		t.Errorf("entry price = %q, want the confirming close 111", r.EntryPrice)
	}
	// half at T1, the rest stopped at the real entry 111 from the next bar on
	half := eval(longPlan("close_back", "half_at_t1_then_stop_to_entry", "120", "130"),
		seq(hb{"112", "104", "108"}, hb{"113", "107", "111"}, hb{"121", "112", "118"}, hb{"119", "110", "112"}), midway)
	wantState(t, half, StateStopped, ReasonStopToEntry)
	wantR(t, half, "0.2143") // half at (120-111)/21 = 0.4286 -> 0.2143, the rest leaves at 111: 0
}

// The reviewer's case: the confirming close already sits beyond the first
// target, so no trade is left to take and the plan is no free win.
func TestCloseBackWhoseConfirmingCloseIsBeyondTheFirstTargetIsNotATrade(t *testing.T) {
	bars := seq(hb{"113", "104", "108"}, hb{"126", "104", "125"}, hb{"126", "119", "120"})
	r := eval(longPlan("close_back", "none", "120"), bars, midway)
	wantState(t, r, StateNotTriggered, ReasonEntryBeyondTarget)
	if r.R != nil || r.Entered {
		t.Errorf("entered %v R %v, want neither", r.Entered, r.R)
	}
}

func TestShortCloseBackIsScoredFromTheConfirmingCloseToo(t *testing.T) {
	// zone 100-110, stop 120, T1 90: bar 1 touches, bar 2 closes 98 (< 100), bar 3 reaches 90
	r := eval(shortPlan("close_back", "none", "90"), seq(hb{"106", "99", "104"}, hb{"101", "95", "98"}, hb{"97", "89", "91"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "0.3636") // (98-90)/(120-98)
}

// Rows recorded before Validate refused them can hold a window with no whole
// bar; once expired they say nothing was examined instead of a missed entry.
func TestAWindowWithNoWholeBarIsUnknownNotUntriggered(t *testing.T) {
	p := longPlan("touch", "none", "120")
	p.ExpiresAt = t0.Add(30 * time.Minute)
	wantState(t, Evaluate(p, nil, t0.Add(2*time.Hour)), StateUnknown, ReasonNoBarInWindow)
}

// Reasons must name every Reason constant the evaluator declares.
func TestReasonsListsEveryReasonConstant(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "evaluate.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	declared, listed := map[string]bool{}, map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		switch d := n.(type) {
		case *ast.ValueSpec:
			for _, name := range d.Names {
				if strings.HasPrefix(name.Name, "Reason") && name.Name != "Reasons" {
					declared[name.Name] = true
				}
				if name.Name == "Reasons" {
					for _, e := range d.Values[0].(*ast.CompositeLit).Elts {
						listed[e.(*ast.Ident).Name] = true
					}
				}
			}
		}
		return true
	})
	for name := range declared {
		if !listed[name] {
			t.Errorf("%s is declared but missing from Reasons", name)
		}
	}
	if len(declared) != len(Reasons) {
		t.Errorf("%d Reason constants, %d in Reasons", len(declared), len(Reasons))
	}
}

func TestStockPlanSessions(t *testing.T) {
	for _, tc := range []struct {
		from, to string
		want     []string
	}{
		{"2026-11-25T14:31:00Z", "2026-11-27T18:00:00Z", []string{"2026-11-27"}},
		{"2026-11-27T14:30:00Z", "2026-11-27T17:59:59Z", nil},
		{"2026-03-06T14:30:00Z", "2026-03-09T20:00:00Z", []string{"2026-03-06", "2026-03-09"}},
		{"2026-03-09T13:30:01Z", "2026-03-10T20:00:00Z", []string{"2026-03-10"}},
	} {
		from, _ := time.Parse(time.RFC3339, tc.from)
		to, _ := time.Parse(time.RFC3339, tc.to)
		got := StockSessions("us", from, to)
		if len(got) != len(tc.want) {
			t.Errorf("%+v: %v", tc, got)
			continue
		}
		for i, day := range got {
			if day.Format(time.DateOnly) != tc.want[i] || day != day.UTC().Truncate(24*time.Hour) {
				t.Errorf("date %s, want %s", day, tc.want[i])
			}
		}
	}
}

func TestStockPlanReplay(t *testing.T) {
	p := longPlan(predictions.RuleTouch, predictions.PartialNone, "130")
	p.Symbol, p.TF = "KRX:005930", "1d"
	day2 := t0.AddDate(0, 0, 1)
	p.ExpiresAt = day2.Add(6*time.Hour + 30*time.Minute)
	end := day2.Add(11 * time.Hour)
	entry := predictionscore.Lookup{Bar: predictionscore.Bar{High: "115", Low: "105", Close: "112"}}
	for _, tc := range []struct {
		name          string
		now           time.Time
		second        predictionscore.Lookup
		state, reason string
	}{
		{"before end", end.Add(-time.Second), entry, StateOpen, ReasonPositionOpen},
		{"stop", end, predictionscore.Lookup{Bar: predictionscore.Bar{High: "115", Low: "89", Close: "92"}}, StateStopped, ReasonStopHit},
		{"target", end, predictionscore.Lookup{Bar: predictionscore.Bar{High: "131", Low: "111", Close: "130"}}, StateTargetHit, ReasonLastTargetHit},
		{"mark", end, entry, StateExpiredOpen, ReasonMarkToClose},
		{"early missing", end, predictionscore.Lookup{Err: predictionscore.ErrBarMissing}, StateOpen, ReasonTargetBarNotStored},
		{"late missing", end.Add(24 * time.Hour), predictionscore.Lookup{Err: predictionscore.ErrBarMissing}, StateUnknown, ReasonBarMissing},
		{"partial", end, predictionscore.Lookup{Err: predictionscore.ErrCoverageUnknown}, StateUnknown, ReasonCoverageUnknown},
		{"failed", end, predictionscore.Lookup{Err: errors.New("read")}, StateUnknown, ReasonSourceError},
		{"no store", end, predictionscore.Lookup{Err: predictionscore.ErrNotConfigured}, StateUnknown, ReasonNotConfigured},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Evaluate(p, map[time.Time]predictionscore.Lookup{t0: entry, day2: tc.second}, tc.now)
			wantState(t, r, tc.state, tc.reason)
			if !r.Entered || r.EntryBarOpen == nil || !r.EntryBarOpen.Equal(t0) {
				t.Fatalf("lost entry: %+v", r)
			}
			if tc.name == "mark" {
				wantR(t, r, "0.1000")
			}
		})
	}
	// The final session's bar is already in the store. Its high cannot
	// pay the target before the daily end, even after regular close.
	last := predictionscore.Lookup{Bar: predictionscore.Bar{High: "132", Low: "111", Close: "130"}}
	early := Evaluate(p, map[time.Time]predictionscore.Lookup{t0: entry, day2: last}, end.Add(-time.Nanosecond))
	wantState(t, early, StateOpen, ReasonPositionOpen)
	if early.TargetsHit != 0 || early.ExitPrice != "" {
		t.Fatalf("early target: %+v", early)
	}
	p.ExpiresAt = t0.Add(7 * time.Hour)
	wantState(t, Evaluate(p, map[time.Time]predictionscore.Lookup{t0: entry}, t0.Add(10*time.Hour)), StatePending, ReasonWaitingForEntry)
	wantState(t, Evaluate(p, nil, t0.Add(11*time.Hour)), StatePending, ReasonTargetBarNotStored)
	p.ExpiresAt = day2.Add(2 * 24 * time.Hour)
	p.Ladder = []predictions.LadderLevel{{Price: "110", Weight: "0.5"}, {Price: "105", Weight: "0.5"}}
	p.Partial = predictions.PartialHalf
	p.Targets = []string{"120", "130"}
	r := Evaluate(p, map[time.Time]predictionscore.Lookup{t0: entry, day2: {Bar: predictionscore.Bar{High: "125", Low: "111", Close: "120"}}, day2.AddDate(0, 0, 1): {Bar: predictionscore.Bar{High: "122", Low: "105", Close: "110"}}}, p.ExpiresAt)
	wantState(t, r, StateStopped, ReasonStopToEntry)
	if r.TargetsHit != 1 || r.FilledWeight.Cmp(big.NewRat(1, 1)) != 0 {
		t.Fatalf("ladder %+v", r)
	}
}
