package predictions

import (
	"encoding/json"
	"errors"
	"math"
	"testing"
)

func fakeoutCriterion() CriterionDraft {
	return CriterionDraft{
		Key: "kr-fakeout", Concept: "fakeout", Markets: []string{"kr"},
		WatchedSymbols: map[string][]string{"kr": {"005930", "000660"}},
		Timeframes:     []string{"1h", "1d"}, Conditions: CriterionConditions{Direction: "both"},
		EntryRule: "close_back_inside", StopRule: "beyond_extreme",
		Targets: CriterionTargets{Kind: "r_multiple", RMultiples: []float64{1, 2}},
		Risk:    CriterionRisk{Kind: "fraction", Value: 0.01}, MockAccount: "kiwoom_mock",
		State: "draft", Note: "Practice review",
	}
}

func TestCriterionValidation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*CriterionDraft)
		want   error
	}{
		{"KR fakeout", func(*CriterionDraft) {}, nil},
		{"crypto fakeout", func(d *CriterionDraft) {
			d.Markets = []string{"binance"}
			d.MockAccount = "binance_spot_demo"
			d.WatchedSymbols = map[string][]string{"binance": {"BTCUSDT"}}
			d.Targets = CriterionTargets{Kind: "opposite_level"}
			d.Risk = CriterionRisk{Kind: "fixed_amount", Value: 25}
		}, nil},
		{"bad concept", func(d *CriterionDraft) { d.Concept = "double_top" }, CriterionInvalidConcept},
		{"market account mismatch", func(d *CriterionDraft) { d.MockAccount = "kiwoom_mock_us" }, CriterionInvalidMarketAccount},
		{"live account", func(d *CriterionDraft) { d.MockAccount = "kiwoom_live" }, CriterionInvalidMarketAccount},
		{"unwatched market", func(d *CriterionDraft) {
			d.WatchedSymbols = map[string][]string{"us": {"AAPL"}}
		}, CriterionInvalidArgument},
		{"unsupported timeframe", func(d *CriterionDraft) { d.Timeframes = []string{"15x"} }, CriterionInvalidArgument},
		{"bad direction", func(d *CriterionDraft) { d.Conditions.Direction = "bull" }, CriterionInvalidConditions},
		{"bad target", func(d *CriterionDraft) { d.Targets.Kind = "opposite_level" }, CriterionInvalidRules},
		{"negative target", func(d *CriterionDraft) { d.Targets.RMultiples = []float64{-1} }, CriterionInvalidRules},
		{"unbounded risk", func(d *CriterionDraft) { d.Risk.Value = math.Inf(1) }, CriterionInvalidRisk},
		{"too much fractional risk", func(d *CriterionDraft) { d.Risk.Value = 1.5 }, CriterionInvalidRisk},
		{"bad state", func(d *CriterionDraft) { d.State = "live" }, CriterionInvalidState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			draft := fakeoutCriterion()
			tc.change(&draft)
			if err := draft.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCriterionConditionsRejectUnknownKeysAndTypes(t *testing.T) {
	for _, tc := range []struct {
		json string
		want error
	}{
		{`{}`, nil},
		{`{"allowed_structures":["box"],"min_r":1.5,"max_bars_between":3,"min_box_height_pct":2,"direction":"long"}`, nil},
		{`{"unknown":true}`, CriterionInvalidConditions},
		{`{"MIN_R":1}`, CriterionInvalidConditions},
		{`{"max_bars_between":3.4}`, CriterionInvalidConditions},
		{`{"allowed_structures":"box"}`, CriterionInvalidConditions},
		{`{"min_r":null}`, CriterionInvalidConditions},
		{`null`, CriterionInvalidConditions},
	} {
		t.Run(tc.json, func(t *testing.T) {
			var conditions CriterionConditions
			if err := json.Unmarshal([]byte(tc.json), &conditions); !errors.Is(err, tc.want) {
				t.Fatalf("decode = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestCriterionConditionsDecodeIntegralJSONBNumbers(t *testing.T) {
	for raw, want := range map[string]int{"3.0": 3, "30e-1": 3, "2147483647.000": math.MaxInt32} {
		var got CriterionConditions
		if err := json.Unmarshal([]byte(`{"max_bars_between":`+raw+`}`), &got); err != nil ||
			got.MaxBarsBetween == nil || *got.MaxBarsBetween != want {
			t.Fatalf("%s decoded as %+v, %v", raw, got, err)
		}
	}
	for _, raw := range []string{"3.00000000000000000001", "2147483648.0", "0", `"3"`} {
		var got CriterionConditions
		if err := json.Unmarshal([]byte(`{"max_bars_between":`+raw+`}`), &got); !errors.Is(err, CriterionInvalidConditions) {
			t.Errorf("%s returned %v", raw, err)
		}
	}
}

func TestCriterionExecutionRuleDefaultsAndValidation(t *testing.T) {
	draft := fakeoutCriterion().WithRuleDefaults()
	if draft.StopTrigger != "touch" || draft.StopBuffer != (CriterionStopBuffer{Kind: "none"}) ||
		draft.Partial != "none" || draft.EntryLadder != nil {
		t.Fatalf("defaults = %+v", draft)
	}
	draft.EntryRule = "limit_at_level"
	draft.StopTrigger = "close"
	draft.StopBuffer = CriterionStopBuffer{Kind: "atr", Value: 3}
	draft.Partial = "half_at_t1_then_stop_to_entry"
	draft.EntryLadder = []CriterionEntryLevel{{"top", .25}, {"mid", .25}, {"bottom", .5}}
	for _, tc := range []struct {
		name   string
		change func(*CriterionDraft)
		want   error
	}{
		{"all rules", func(*CriterionDraft) {}, nil},
		{"pct boundary", func(d *CriterionDraft) { d.StopBuffer = CriterionStopBuffer{"pct", 5} }, nil},
		{"five levels", func(d *CriterionDraft) {
			d.EntryLadder = []CriterionEntryLevel{{"top", .2}, {"top", .2}, {"mid", .2}, {"bottom", .2}, {"bottom", .2}}
		}, nil},
		{"bad trigger", func(d *CriterionDraft) { d.StopTrigger = "price" }, CriterionInvalidRules},
		{"bad buffer kind", func(d *CriterionDraft) { d.StopBuffer.Kind = "fixed" }, CriterionInvalidRules},
		{"none with value", func(d *CriterionDraft) { d.StopBuffer.Kind = "none" }, CriterionInvalidRules},
		{"zero atr", func(d *CriterionDraft) { d.StopBuffer.Value = 0 }, CriterionInvalidRules},
		{"infinite atr", func(d *CriterionDraft) { d.StopBuffer.Value = math.Inf(1) }, CriterionInvalidRules},
		{"atr over limit", func(d *CriterionDraft) { d.StopBuffer.Value = 3.01 }, CriterionInvalidRules},
		{"pct over limit", func(d *CriterionDraft) { d.StopBuffer = CriterionStopBuffer{"pct", 5.01} }, CriterionInvalidRules},
		{"bad partial", func(d *CriterionDraft) { d.Partial = "all" }, CriterionInvalidRules},
		{"ladder without limit", func(d *CriterionDraft) { d.EntryRule = "retest" }, CriterionInvalidRules},
		{"empty ladder", func(d *CriterionDraft) { d.EntryLadder = []CriterionEntryLevel{} }, CriterionInvalidRules},
		{"six levels", func(d *CriterionDraft) { d.EntryLadder = make([]CriterionEntryLevel, 6) }, CriterionInvalidRules},
		{"bad position", func(d *CriterionDraft) { d.EntryLadder[0].Position = "center" }, CriterionInvalidRules},
		{"nonpositive weight", func(d *CriterionDraft) { d.EntryLadder[0].Weight = 0; d.EntryLadder[2].Weight = .75 }, CriterionInvalidRules},
		{"wrong total", func(d *CriterionDraft) { d.EntryLadder[0].Weight = .1 }, CriterionInvalidRules},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := draft
			d.EntryLadder = append([]CriterionEntryLevel(nil), draft.EntryLadder...)
			tc.change(&d)
			if err := d.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}
