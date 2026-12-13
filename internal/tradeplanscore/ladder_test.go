package tradeplanscore

import (
	"math/big"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// ladderPlan is longPlan (zone 100-110, stop 90) entered in three limit levels:
// 25% at 110 (the box top), 25% at 105 and 50% at 100 (the bottom).
func ladderPlan(partial string, targets ...string) predictions.PlanRow {
	p := longPlan("touch", partial, targets...)
	p.Ladder = []predictions.LadderLevel{{Price: "110", Weight: "0.25"}, {Price: "105", Weight: "0.25"}, {Price: "100", Weight: "0.5"}}
	return p
}

// shortLadderPlan is the mirror: zone 100-110, stop 120, levels 100 (25%), 105 (25%) and 110 (50%).
func shortLadderPlan(partial string, targets ...string) predictions.PlanRow {
	p := shortPlan("touch", partial, targets...)
	p.Ladder = []predictions.LadderLevel{{Price: "100", Weight: "0.25"}, {Price: "105", Weight: "0.25"}, {Price: "110", Weight: "0.5"}}
	return p
}

func wantFills(t *testing.T, r Result, weight string, filled ...bool) {
	t.Helper()
	if r.FilledWeight == nil || r.FilledWeight.FloatString(2) != weight || len(r.Levels) != len(filled) {
		t.Fatalf("filled weight / levels = %v / %+v, want %s / %v", r.FilledWeight, r.Levels, weight, filled)
	}
	for i, f := range filled {
		if r.Levels[i].Filled != f || (f && r.Levels[i].BarOpen == nil) || (!f && r.Levels[i].BarOpen != nil) {
			t.Errorf("level %d = %+v, want filled=%v", i, r.Levels[i], f)
		}
	}
}

func TestLadderWithNoLevelReachedFillsNothing(t *testing.T) {
	p := ladderPlan("none", "120")
	bars := seq(hb{"140", "125", "130"}, hb{"135", "122", "125"})
	r := eval(p, bars, midway)
	wantState(t, r, StatePending, ReasonWaitingForEntry)
	wantFills(t, r, "0.00", false, false, false)
	if r.Entered || r.EntryPrice != "" {
		t.Errorf("result = %+v, want not entered", r)
	}
	r = eval(p, padded(bars, hb{"135", "122", "125"}), afterExpiry)
	wantState(t, r, StateNotTriggered, ReasonExpiredNoEntry)
	wantFills(t, r, "0.00", false, false, false)
}

func TestLadderWithTopAndMiddleFilledIsHalfFilledAndPaysOnTheAverage(t *testing.T) {
	p := ladderPlan("none", "120")
	// 110 and 105 trade through (low 104); 100 is never reached
	r := eval(p, seq(hb{"112", "104", "106"}, hb{"121", "106", "120"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantFills(t, r, "0.50", true, true, false)
	// average (0.25*110 + 0.25*105) / 0.5 = 107.5, risk 17.5, R = 12.5/17.5
	wantR(t, r, "0.7143")
	if r.EntryPrice != "107.50000000" || !r.Entered {
		t.Errorf("entry = %q entered=%v, want the filled average 107.50000000", r.EntryPrice, r.Entered)
	}
}

func TestLadderWithEveryLevelFilled(t *testing.T) {
	p := ladderPlan("none", "120")
	r := eval(p, seq(hb{"112", "99", "104"}, hb{"121", "104", "120"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantFills(t, r, "1.00", true, true, true)
	// average 0.25*110 + 0.25*105 + 0.5*100 = 103.75, risk 13.75, R = 16.25/13.75
	wantR(t, r, "1.1818")
	if r.EntryPrice != "103.75000000" {
		t.Errorf("entry = %q", r.EntryPrice)
	}
	// the stop with everything filled is -1 R on the average
	r = eval(p, seq(hb{"112", "99", "104"}, hb{"105", "89", "92"}), midway)
	wantState(t, r, StateStopped, ReasonStopHit)
	wantFills(t, r, "1.00", true, true, true)
	wantR(t, r, "-1.0000")
}

func TestLadderStopToEntryAfterFirstTargetUsesTheFilledAverage(t *testing.T) {
	p := ladderPlan(predictions.PartialHalf, "120", "130")
	found := seq(hb{"112", "104", "106"}, hb{"121", "106", "120"}, hb{"112", "107", "108"})
	r := eval(p, found, midway)
	// half left at 120 on the 107.5 average: 0.5 * 12.5/17.5; the rest stops at 107.5 (low 107) for 0
	wantState(t, r, StateStopped, ReasonStopToEntry)
	wantFills(t, r, "0.50", true, true, false)
	wantR(t, r, "0.3571")
	if r.ExitPrice != "107.50000000" {
		t.Errorf("exit = %s, want the average 107.5", r.ExitPrice)
	}
	// a drop through the deeper level after the stop moved stops the rest at the
	// average first: the 100 level never fills
	found = seq(hb{"112", "104", "106"}, hb{"121", "106", "120"}, hb{"112", "99", "100"})
	r = eval(p, found, midway)
	wantState(t, r, StateStopped, ReasonStopToEntry)
	wantFills(t, r, "0.50", true, true, false)
	wantR(t, r, "0.3571")
	// the rest rides on to the last target
	r = eval(p, seq(hb{"112", "104", "106"}, hb{"121", "106", "120"}, hb{"131", "108", "130"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "1.0000") // 0.5*(12.5/17.5) + 0.5*(22.5/17.5)
}

func TestABarThatFillsALaterLevelDoesNotCreditATarget(t *testing.T) {
	p := ladderPlan("none", "120")
	// bar 1 fills 110; bar 2 fills 105 and reaches 120, but it cannot be ordered
	found := seq(hb{"112", "109", "111"}, hb{"121", "104", "110"})
	r := eval(p, found, midway)
	wantState(t, r, StateOpen, ReasonPositionOpen)
	wantFills(t, r, "0.50", true, true, false)
	if r.TargetsHit != 0 {
		t.Errorf("targets hit = %d, want 0 on a fill bar", r.TargetsHit)
	}
	// the next bar pays it on the 107.5 average
	r = eval(p, seq(hb{"112", "109", "111"}, hb{"121", "104", "110"}, hb{"121", "106", "120"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantR(t, r, "0.7143")
	// a fill bar that also reaches the stop and the target is ambiguous
	r = eval(p, seq(hb{"112", "109", "111"}, hb{"121", "85", "100"}), midway)
	wantState(t, r, StateAmbiguous, ReasonSameBarStopTarget)
	wantFills(t, r, "1.00", true, true, true)
}

func TestLadderFirstFillNeedsTheBestLevelNotTheZoneEdge(t *testing.T) {
	p := ladderPlan("none", "120")
	p.Ladder = []predictions.LadderLevel{{Price: "108", Weight: "0.5"}, {Price: "102", Weight: "0.5"}}
	// the bar touches the zone at 110 but not the best level 108: nothing fills
	r := eval(p, seq(hb{"115", "109", "112"}), midway)
	wantState(t, r, StatePending, ReasonWaitingForEntry)
	wantFills(t, r, "0.00", false, false)
	r = eval(p, seq(hb{"115", "109", "112"}, hb{"112", "108", "110"}), midway)
	wantState(t, r, StateOpen, ReasonPositionOpen)
	wantFills(t, r, "0.50", true, false)
	if r.EntryPrice != "108.00000000" {
		t.Errorf("entry = %q", r.EntryPrice)
	}
}

func TestShortLadderIsTheMirror(t *testing.T) {
	p := shortLadderPlan("none", "90")
	// 100 and 105 trade through (high 106); 110 does not
	r := eval(p, seq(hb{"106", "98", "104"}, hb{"104", "89", "90"}), midway)
	wantState(t, r, StateTargetHit, ReasonLastTargetHit)
	wantFills(t, r, "0.50", true, true, false)
	wantR(t, r, "0.7143") // average 102.5, risk 17.5, (102.5-90)/17.5
	if r.EntryPrice != "102.50000000" || r.ExitPrice != "90.00000000" {
		t.Errorf("entry %q exit %q", r.EntryPrice, r.ExitPrice)
	}
}

func TestLadderWithAMissingBarStaysUnknownWithItsLevels(t *testing.T) {
	p := ladderPlan("none", "120")
	found := seq(hb{"112", "104", "106"})
	found[t0.Add(time.Hour)] = predictionscore.Lookup{Err: predictionscore.ErrBarMissing}
	r := eval(p, found, t0.Add(3*time.Hour))
	wantState(t, r, StateUnknown, ReasonBarMissing)
	wantFills(t, r, "0.50", true, true, false)
}

func TestLadderWithCloseBackIsNotScored(t *testing.T) {
	p := ladderPlan("none", "120")
	p.EntryRule = "close_back"
	wantState(t, eval(p, seq(hb{"112", "104", "106"}), midway), StateUnknown, ReasonCoverageUnknown)
}

// A ladder of one level at the zone edge with weight 1 is the single zone: the
// replay agrees with the plan without a ladder on every golden scenario that
// uses the touch rule.
func TestOneLevelLadderAtTheZoneEdgeEqualsTheSingleZone(t *testing.T) {
	n := 0
	for _, c := range goldenCases() {
		if c.plan.EntryRule != "touch" {
			continue
		}
		n++
		edge := c.plan.EntryHigh
		if c.plan.Side == "short" {
			edge = c.plan.EntryLow
		}
		laddered := c.plan
		laddered.Ladder = []predictions.LadderLevel{{Price: edge, Weight: "1"}}
		a, b := Evaluate(c.plan, c.bars, c.now), Evaluate(laddered, c.bars, c.now)
		if a.State != b.State || a.Reason != b.Reason || a.Entered != b.Entered || a.TargetsHit != b.TargetsHit || a.ExitPrice != b.ExitPrice {
			t.Fatalf("%s: single zone %+v, one-level ladder %+v", c.name, a, b)
		}
		if (a.R == nil) != (b.R == nil) || (a.R != nil && a.R.Cmp(b.R) != 0) {
			t.Fatalf("%s: R %v vs %v", c.name, a.R, b.R)
		}
		if a.Entered {
			ea, _ := new(big.Rat).SetString(a.EntryPrice)
			eb, _ := new(big.Rat).SetString(b.EntryPrice)
			if ea.Cmp(eb) != 0 {
				t.Fatalf("%s: entry %s vs %s", c.name, a.EntryPrice, b.EntryPrice)
			}
		}
	}
	if n < 100 {
		t.Fatalf("compared %d scenarios", n)
	}
}

func TestScoredPlanCarriesPerLevelFillsAndFilledWeight(t *testing.T) {
	p := ladderPlan("none", "120")
	reader := &tableReader{bars: padded(seq(hb{"112", "104", "106"}, hb{"121", "106", "120"}), hb{"121", "106", "120"})}
	rep := Score(t.Context(), reader, []predictions.PlanRow{p}, afterExpiry)
	row := rep.Rows[0]
	if row.FilledWeight == nil || *row.FilledWeight != "0.50000000" || len(row.LadderFills) != 3 {
		t.Fatalf("row = %+v", row)
	}
	if !row.LadderFills[0].Filled || row.LadderFills[0].FillBarAt == nil || row.LadderFills[2].Filled || row.LadderFills[2].FillBarAt != nil {
		t.Errorf("fills = %+v", row.LadderFills)
	}
	if rep.Aggregates[0].Entered != 1 || rep.Aggregates[0].TargetHit != 1 {
		t.Errorf("aggregate = %+v", rep.Aggregates[0])
	}
}
