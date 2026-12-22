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

func projectionTargets(anchor string, multiples ...float64) CriterionTargets {
	return CriterionTargets{Kind: "projection", Multiples: multiples, Anchor: anchor}
}

func TestCriterionLearningVocabulary(t *testing.T) {
	type vocabularyCase struct {
		name   string
		change func(*CriterionDraft)
		want   error
	}
	var cases []vocabularyCase
	add := func(name string, want error, change func(*CriterionDraft)) {
		cases = append(cases, vocabularyCase{name, change, want})
	}
	for _, concept := range []string{"channel", "double", "trap"} {
		add("concept "+concept, nil, func(d *CriterionDraft) { d.Concept = concept })
	}
	ladder := []CriterionEntryLevel{{"top", .5}, {"bottom", .5}}
	for _, rule := range []string{"breakout_touch", "close_beyond"} {
		add("entry "+rule, nil, func(d *CriterionDraft) { d.EntryRule = rule })
		add(rule+" refuses a ladder", CriterionInvalidRules, func(d *CriterionDraft) {
			d.EntryRule, d.EntryLadder = rule, ladder
		})
		add(rule+" refuses an empty ladder", CriterionInvalidRules, func(d *CriterionDraft) {
			d.EntryRule, d.EntryLadder = rule, []CriterionEntryLevel{}
		})
	}
	add("limit_at_level keeps its ladder", nil, func(d *CriterionDraft) {
		d.EntryRule, d.EntryLadder = "limit_at_level", ladder
	})
	targets := func(name string, want error, target CriterionTargets) {
		add(name, want, func(d *CriterionDraft) { d.Targets = target })
	}
	for _, anchor := range []string{"neckline", "breakout_level", "pattern_low", "pattern_high"} {
		targets("anchor "+anchor, nil, projectionTargets(anchor, .5, 1))
	}
	targets("one multiple at the limit", nil, projectionTargets("neckline", 5))
	targets("four multiples", nil, projectionTargets("neckline", .001, 1, 2, 5))
	for name, target := range map[string]CriterionTargets{
		"no multiples":                  projectionTargets("neckline"),
		"five multiples":                projectionTargets("neckline", .5, 1, 2, 3, 4),
		"zero multiple":                 projectionTargets("neckline", 0),
		"negative multiple":             projectionTargets("neckline", -1),
		"multiple over 5":               projectionTargets("neckline", 1, 5.01),
		"NaN multiple":                  projectionTargets("neckline", math.NaN()),
		"infinite multiple":             projectionTargets("neckline", math.Inf(1)),
		"repeated multiple":             projectionTargets("neckline", 1, 1),
		"no anchor":                     projectionTargets("", 1),
		"unknown anchor":                projectionTargets("handle", 1),
		"projection with R multiples":   {Kind: "projection", Multiples: []float64{1}, Anchor: "neckline", RMultiples: []float64{1}},
		"R multiple with anchor":        {Kind: "r_multiple", RMultiples: []float64{1}, Anchor: "neckline"},
		"R multiple with multiples":     {Kind: "r_multiple", RMultiples: []float64{1}, Multiples: []float64{1}},
		"opposite level with anchor":    {Kind: "opposite_level", Anchor: "neckline"},
		"opposite level with multiples": {Kind: "opposite_level", Multiples: []float64{1}},
	} {
		targets(name, CriterionInvalidRules, target)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := fakeoutCriterion()
			tc.change(&d)
			if err := d.Validate(); !errors.Is(err, tc.want) {
				t.Fatalf("Validate = %v, want %v", err, tc.want)
			}
		})
	}
}

// The database compares targets as JSONB, so kinds must not gain empty keys.
func TestCriterionTargetsJSONShape(t *testing.T) {
	for want, target := range map[string]CriterionTargets{
		`{"kind":"opposite_level"}`:                                     {Kind: "opposite_level"},
		`{"kind":"r_multiple","r_multiples":[1,2]}`:                     {Kind: "r_multiple", RMultiples: []float64{1, 2}},
		`{"kind":"projection","multiples":[0.5,1],"anchor":"neckline"}`: projectionTargets("neckline", .5, 1),
	} {
		got, err := json.Marshal(target)
		if err != nil || string(got) != want {
			t.Errorf("marshal = %s, %v; want %s", got, err, want)
		}
	}
}

// ladderSumRows are answered by Go here and by criterion_ladder_ok in the
// database test. Each ladder is the exact JSON the store sends to PostgreSQL.
var ladderSumRows = []struct {
	name, ladder string
	want         bool
}{
	{"0.3 0.3 0.4", `[{"position":"top","weight":0.3},{"position":"mid","weight":0.3},{"position":"bottom","weight":0.4}]`, true},
	{"three thirds", `[{"position":"top","weight":0.3333333333333333},{"position":"mid","weight":0.3333333333333333},{"position":"bottom","weight":0.3333333333333333}]`, true},
	{"1 plus 1e-12", `[{"position":"top","weight":0.5},{"position":"bottom","weight":0.500000000001}]`, true},
	{"1 minus 1e-12", `[{"position":"top","weight":0.5},{"position":"bottom","weight":0.499999999999}]`, true},
	{"just over 1 plus 1e-12", `[{"position":"top","weight":0.5},{"position":"bottom","weight":0.50000000000101}]`, false},
	{"just under 1 minus 1e-12", `[{"position":"top","weight":0.5},{"position":"bottom","weight":0.49999999999899}]`, false},
	{"exponent at the limit", `[{"position":"top","weight":1},{"position":"bottom","weight":1e-12}]`, true},
	{"exponent over the limit", `[{"position":"top","weight":1},{"position":"bottom","weight":1.01e-12}]`, false},
	// Adding these as floats gives a total inside the tolerance.
	{"float sum hides the excess", `[{"position":"top","weight":0.4},{"position":"mid","weight":0.2},{"position":"bottom","weight":0.39999999999899993}]`, false},
}

func ladderDraft(t *testing.T, ladder string) CriterionDraft {
	t.Helper()
	d := fakeoutCriterion()
	d.EntryRule = "limit_at_level"
	if err := json.Unmarshal([]byte(ladder), &d.EntryLadder); err != nil {
		t.Fatal(err)
	}
	return d
}

func TestCriterionLadderSum(t *testing.T) {
	for _, tc := range ladderSumRows {
		t.Run(tc.name, func(t *testing.T) {
			d := ladderDraft(t, tc.ladder)
			if sent, err := json.Marshal(d.EntryLadder); err != nil || string(sent) != tc.ladder {
				t.Fatalf("the store would send %s, %v; want the row's text", sent, err)
			}
			var want error
			if !tc.want {
				want = CriterionInvalidRules
			}
			if err := d.Validate(); !errors.Is(err, want) {
				t.Fatalf("Validate = %v, want %v", err, want)
			}
		})
	}
}
