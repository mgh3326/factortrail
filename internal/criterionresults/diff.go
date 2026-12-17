package criterionresults

import (
	"bytes"
	"cmp"
	"encoding/json"
	"maps"
	"slices"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Change is one rule field that differs between two versions. Before or After
// is empty when that version does not set the field.
type Change struct {
	Field  string `json:"field"`
	Before string `json:"before"`
	After  string `json:"after"`
}

func compare(a, b string) int { return cmp.Compare(a, b) }

// ruleFields writes a version's rules by field name, one level into objects
// (conditions.min_r). It follows the draft's JSON, so a new rule field is
// compared without a change here. Omitted execution rules take their defaults.
func ruleFields(draft predictions.CriterionDraft) (map[string]string, error) {
	encoded, err := json.Marshal(draft.WithRuleDefaults())
	if err != nil {
		return nil, err
	}
	var values map[string]any
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.UseNumber()
	if err := decoder.Decode(&values); err != nil {
		return nil, err
	}
	delete(values, "key")
	out := map[string]string{}
	var put func(name string, value any) error
	put = func(name string, value any) error {
		switch v := value.(type) {
		case nil:
		case string:
			out[name] = v
		case map[string]any:
			for key, inner := range v {
				if err := put(name+"."+key, inner); err != nil {
					return err
				}
			}
		default:
			text, err := json.Marshal(v)
			if err != nil {
				return err
			}
			out[name] = string(text)
		}
		return nil
	}
	for name, value := range values {
		if err := put(name, value); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func changes(before, after map[string]string) []Change {
	names := slices.Sorted(maps.Keys(before))
	for name := range after {
		if _, ok := before[name]; !ok {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	out := []Change{}
	for _, name := range names {
		if before[name] != after[name] {
			out = append(out, Change{Field: name, Before: before[name], After: after[name]})
		}
	}
	return out
}
