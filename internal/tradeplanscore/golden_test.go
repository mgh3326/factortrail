package tradeplanscore

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// goldenBars are the bar sequences every non-ladder plan shape is replayed over.
// The expected output was recorded from the scorer as it was before ladders
// existed (hk 8845), so a change to a plan without a ladder shows up as a diff.
var goldenBars = map[string][]hb{
	"fill_then_target":      {{"112", "108", "111"}, {"121", "111", "120"}},
	"fill_bar_target_alone": {{"125", "105", "110"}, {"121", "110", "120"}},
	"fill_bar_stop":         {{"112", "85", "100"}},
	"fill_bar_both":         {{"125", "85", "100"}},
	"stop_after_fill":       {{"112", "108", "110"}, {"109", "89", "95"}},
	"same_bar_after_fill":   {{"112", "108", "110"}, {"125", "85", "100"}},
	"two_targets":           {{"112", "108", "111"}, {"121", "111", "120"}, {"131", "119", "130"}},
	"t1_then_back_to_entry": {{"112", "108", "111"}, {"121", "111", "120"}, {"119", "109", "112"}, {"112", "99", "100"}},
	"t1_same_bar_as_back":   {{"112", "108", "111"}, {"121", "100", "112"}, {"111", "100", "105"}},
	"close_back_confirm":    {{"105", "99", "103"}, {"113", "104", "112"}, {"121", "111", "120"}},
	"close_back_void":       {{"105", "99", "103"}, {"104", "88", "92"}},
	"close_back_beyond_t1":  {{"105", "99", "103"}, {"125", "104", "122"}},
	"never_reaches":         {{"140", "125", "130"}, {"135", "122", "125"}},
	"below_the_zone":        {{"98", "92", "95"}, {"99", "93", "97"}, {"112", "99", "111"}},
	"drift_inside":          {{"112", "100", "105"}, {"110", "101", "104"}},
	"gap_missing":           {{"112", "108", "111"}, {}},
}

type goldenCase struct {
	name string
	plan predictions.PlanRow
	bars map[time.Time]predictionscore.Lookup
	now  time.Time
}

func goldenCases() []goldenCase {
	var out []goldenCase
	for _, side := range []string{"long", "short"} {
		for _, rule := range []string{"touch", "close_back"} {
			for _, partial := range []string{"none", "half_at_t1_then_stop_to_entry"} {
				for _, nt := range []int{1, 2} {
					for name, bars := range goldenBars {
						var targets []string
						switch {
						case side == "long" && nt == 1:
							targets = []string{"120"}
						case side == "long":
							targets = []string{"120", "130"}
						case nt == 1:
							targets = []string{"90"}
						default:
							targets = []string{"90", "80"}
						}
						p := longPlan(rule, partial, targets...)
						if side == "short" {
							p = shortPlan(rule, partial, targets...)
						}
						found := map[time.Time]predictionscore.Lookup{}
						for i, b := range bars {
							open := t0.Add(time.Duration(i) * time.Hour)
							if b == (hb{}) {
								found[open] = predictionscore.Lookup{Err: predictionscore.ErrBarMissing}
								continue
							}
							found[open] = predictionscore.Lookup{Bar: predictionscore.Bar{OpenAt: open, CloseAt: open.Add(time.Hour), High: b.h, Low: b.l, Close: b.c}}
						}
						for _, expired := range []bool{false, true} {
							c := goldenCase{name: fmt.Sprintf("%s/%s/%s/t%d/%s/expired=%v", side, rule, partial, nt, name, expired), plan: p, bars: found}
							c.now = t0.Add(time.Duration(len(bars)) * time.Hour)
							if expired {
								c.bars = padded(copyBars(found), hb{"108", "104", "106"})
								c.now = afterExpiry
							}
							out = append(out, c)
						}
					}
				}
			}
		}
	}
	return out
}

func copyBars(m map[time.Time]predictionscore.Lookup) map[time.Time]predictionscore.Lookup {
	out := map[time.Time]predictionscore.Lookup{}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func renderGolden(t *testing.T) string {
	t.Helper()
	cases := goldenCases()
	// stable order
	names := make([]string, len(cases))
	byName := map[string]goldenCase{}
	for i, c := range cases {
		names[i] = c.name
		byName[c.name] = c
	}
	sortStrings(names)
	var b strings.Builder
	for _, n := range names {
		c := byName[n]
		r := Evaluate(c.plan, c.bars, c.now)
		rs := "nil"
		if r.R != nil {
			rs = r.R.FloatString(4)
		}
		fmt.Fprintf(&b, "%s | %s %s entered=%v entry=%q hit=%d exit=%q R=%s\n", n, r.State, r.Reason, r.Entered, r.EntryPrice, r.TargetsHit, r.ExitPrice, rs)
		rep := Score(t.Context(), &tableReader{bars: c.bars}, []predictions.PlanRow{c.plan}, c.now)
		js, err := json.Marshal(rep.Rows[0])
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "  json %s\n", js)
		agg, err := json.Marshal(rep.Aggregates)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&b, "  agg %s\n", agg)
	}
	return b.String()
}

func sortStrings(s []string) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j] < s[j-1]; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// TestPlansWithoutALadderScoreExactlyAsBefore replays every non-ladder plan
// shape and compares the result, the scored JSON and the aggregate with the
// file recorded before ladders existed.
func TestPlansWithoutALadderScoreExactlyAsBefore(t *testing.T) {
	got := renderGolden(t)
	const path = "testdata/non_ladder_golden.txt"
	if os.Getenv("UPDATE_GOLDEN") != "" {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != got {
		gl, wl := strings.Split(got, "\n"), strings.Split(string(want), "\n")
		for i := range gl {
			if i >= len(wl) || gl[i] != wl[i] {
				w := ""
				if i < len(wl) {
					w = wl[i]
				}
				t.Fatalf("non-ladder scoring changed at line %d:\n got  %s\n want %s", i+1, gl[i], w)
			}
		}
		t.Fatalf("non-ladder scoring changed: %d lines, want %d", len(gl), len(wl))
	}
}
