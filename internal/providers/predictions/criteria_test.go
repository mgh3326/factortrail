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
