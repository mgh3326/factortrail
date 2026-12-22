package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type criteriaMemory struct {
	rows      []predictions.CriterionVersion
	listError error
	saves     int // every SaveCriterion call, refused ones included
}

func (m *criteriaMemory) SaveCriterion(_ context.Context, draft predictions.CriterionDraft) (predictions.CriterionVersion, error) {
	m.saves++
	if err := draft.Validate(); err != nil {
		return predictions.CriterionVersion{}, err
	}
	draft = draft.WithRuleDefaults() // as the store does before it writes
	version := len(m.rows) + 1
	item := predictions.CriterionVersion{CriterionDraft: draft, CriterionID: 1, Version: version,
		StrategyID: fmt.Sprintf("criterion.%s.v%d", draft.Key, version)}
	m.rows = append(m.rows, item)
	return item, nil
}

func (m *criteriaMemory) GetCriterion(_ context.Context, key string, version int) (predictions.CriterionVersion, error) {
	for i := len(m.rows) - 1; i >= 0; i-- {
		item := m.rows[i]
		if item.Key == key && (version == 0 || version == item.Version) {
			return item, nil
		}
	}
	return predictions.CriterionVersion{}, predictions.CriterionNotFound
}

func (m *criteriaMemory) ListCriteria(context.Context) ([]predictions.CriterionVersion, error) {
	if len(m.rows) == 0 || m.listError != nil {
		return nil, m.listError
	}
	return m.rows[len(m.rows)-1:], nil
}

func (m *criteriaMemory) SetCriterionState(ctx context.Context, key, state string) (predictions.CriterionVersion, error) {
	item, err := m.GetCriterion(ctx, key, 0)
	if err != nil {
		return item, err
	}
	item.State = state
	return m.SaveCriterion(ctx, item.CriterionDraft)
}

func criterionArgs() map[string]any {
	return map[string]any{
		"key": "kr-fakeout", "concept": "fakeout", "markets": []string{"kr"},
		"watched_symbols": map[string][]string{"kr": {"005930"}}, "timeframes": []string{"1h"},
		"conditions": map[string]any{"direction": "both", "min_r": 1.5},
		"entry_rule": "retest", "stop_rule": "beyond_extreme",
		"targets":        map[string]any{"kind": "r_multiple", "r_multiples": []float64{1, 2}},
		"risk_per_trade": map[string]any{"kind": "fraction", "value": 0.01},
		"mock_account":   "kiwoom_mock", "state": "draft", "note": "Practice",
	}
}

func TestCriteriaToolsAppendAndReadVersions(t *testing.T) {
	store := &criteriaMemory{}
	off := toolNamesOf(t, predServer(t, Options{}))
	s := predServer(t, Options{Criteria: store})
	on := toolNamesOf(t, s)
	for _, name := range []string{"criterion_save", "criterion_get", "criterion_list", "criterion_set_state"} {
		if slices.Contains(off, name) || !slices.Contains(on, name) {
			t.Errorf("%s registration with/without store = %v/%v", name, on, off)
		}
	}
	if tr := s.call(t, "criterion_list", map[string]any{}); tr.IsError || compact(t, tr.StructuredContent) != `{"criteria":[]}` {
		t.Fatalf("empty list = %+v", tr)
	}
	assertVersion := func(tr toolResult, number int, state string) predictions.CriterionVersion {
		t.Helper()
		var v predictions.CriterionVersion
		if err := json.Unmarshal(tr.StructuredContent, &v); err != nil || tr.IsError || v.Version != number ||
			v.State != state || v.StrategyID != fmt.Sprintf("criterion.kr-fakeout.v%d", number) {
			t.Fatalf("version content %s, want version %d and state %s (decode: %v)", tr.StructuredContent, number, state, err)
		}
		return v
	}
	key := map[string]any{"key": "kr-fakeout"}
	assertVersion(s.call(t, "criterion_save", criterionArgs()), 1, "draft")
	assertVersion(s.call(t, "criterion_get", key), 1, "draft")
	assertVersion(s.call(t, "criterion_set_state", map[string]any{"key": "kr-fakeout", "state": "active"}), 2, "active")
	historical := assertVersion(s.call(t, "criterion_get", map[string]any{"key": "kr-fakeout", "version": 1}), 1, "draft")
	latest := assertVersion(s.call(t, "criterion_get", key), 2, "active")
	if latest.Note != historical.Note || latest.MockAccount != historical.MockAccount {
		t.Fatalf("state change lost configuration: %+v vs %+v", latest, historical)
	}
	list := s.call(t, "criterion_list", map[string]any{})
	var items criteriaListOut
	if err := json.Unmarshal(list.StructuredContent, &items); err != nil || list.IsError || len(items.Criteria) != 1 || items.Criteria[0].Version != 2 {
		t.Fatalf("criteria_list = %s, %v", list.StructuredContent, err)
	}
}

func TestCriteriaToolsReturnClosedErrors(t *testing.T) {
	store := &criteriaMemory{listError: errors.New("internal connection details")}
	s := predServer(t, Options{Criteria: store})
	for _, tc := range []struct {
		field string
		value any
		code  predictions.CriterionError
	}{
		{"concept", "invalid", predictions.CriterionInvalidConcept},
		{"mock_account", "alpaca_paper", predictions.CriterionInvalidMarketAccount},
		{"conditions", map[string]any{"unknown": "key"}, predictions.CriterionInvalidConditions},
		{"conditions", map[string]any{"min_r": "wrong type"}, predictions.CriterionInvalidConditions},
		{"strategy_id", "client-id", predictions.CriterionInvalidArgument},
	} {
		a := criterionArgs()
		a[tc.field] = tc.value
		if tr := s.call(t, "criterion_save", a); !tr.IsError || tr.text() != tc.code.Error() {
			t.Errorf("%s returned %q, want %q", tc.field, tr.text(), tc.code)
		}
	}
	if tr := s.call(t, "criterion_get", map[string]any{"key": "missing"}); !tr.IsError || tr.text() != "not_found" {
		t.Errorf("missing key result = %q", tr.text())
	}
	if tr := s.call(t, "criterion_list", map[string]any{}); !tr.IsError || tr.text() != "store_unavailable" {
		t.Errorf("store failure result = %q", tr.text())
	}
	if len(store.rows) != 0 {
		t.Fatal("invalid writes reached persistence")
	}
}

func TestCriteriaToolsExecutionRulesAndStateMeaning(t *testing.T) {
	store := &criteriaMemory{}
	s := predServer(t, Options{Criteria: store})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name, Description string
			InputSchema       struct {
				Properties map[string]json.RawMessage
				Required   []string
			}
		}
	}
	if err := json.Unmarshal(result, &list); err != nil || rpcErr != nil {
		t.Fatalf("tools/list = %s, %v, %v", result, rpcErr, err)
	}
	count := 0
	for _, tool := range list.Tools {
		if !strings.HasPrefix(tool.Name, "criterion_") {
			continue
		}
		count++
		for _, meaning := range []string{"Draft and paused do nothing", "future mock runner may use this version",
			"No runner reads it today", "only to this version's mock_account, never to a live account"} {
			if !strings.Contains(tool.Description, meaning) {
				t.Errorf("%s description missing %q", tool.Name, meaning)
			}
		}
		if tool.Name == "criterion_save" {
			for _, field := range []string{"stop_trigger", "stop_buffer", "partial", "entry_ladder"} {
				if tool.InputSchema.Properties[field] == nil || slices.Contains(tool.InputSchema.Required, field) {
					t.Errorf("save schema should expose %s as optional", field)
				}
			}
		}
	}
	if count != 4 {
		t.Fatalf("listed %d criteria tools, want 4", count)
	}
	args := criterionArgs()
	args["entry_rule"] = "limit_at_level"
	args["stop_trigger"] = "close"
	args["stop_buffer"] = map[string]any{"kind": "pct", "value": 2}
	args["partial"] = "half_at_t1_then_stop_to_entry"
	args["entry_ladder"] = []map[string]any{{"position": "top", "weight": .5}, {"position": "bottom", "weight": .5}}
	save := s.call(t, "criterion_save", args)
	state := s.call(t, "criterion_set_state", map[string]any{"key": "kr-fakeout", "state": "active"})
	for _, response := range []toolResult{save, state} {
		var v predictions.CriterionVersion
		if err := json.Unmarshal(response.StructuredContent, &v); err != nil || response.IsError ||
			v.StopTrigger != "close" || v.Partial != "half_at_t1_then_stop_to_entry" ||
			v.StopBuffer != (predictions.CriterionStopBuffer{Kind: "pct", Value: 2}) ||
			!slices.Equal(v.EntryLadder, []predictions.CriterionEntryLevel{{Position: "top", Weight: .5}, {Position: "bottom", Weight: .5}}) {
			t.Fatalf("rules round trip = %s, %v", response.StructuredContent, err)
		}
	}
}

func TestCriteriaToolsLearningVocabulary(t *testing.T) {
	store := &criteriaMemory{}
	s := predServer(t, Options{Criteria: store})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name        string
			InputSchema struct {
				Properties map[string]json.RawMessage
			}
		}
	}
	if err := json.Unmarshal(result, &list); err != nil || rpcErr != nil {
		t.Fatalf("tools/list = %s, %v, %v", result, rpcErr, err)
	}
	described := 0
	for _, tool := range list.Tools {
		if tool.Name != "criterion_save" {
			continue
		}
		for field, values := range map[string][]string{
			"concept":    {"channel", "double", "trap"},
			"entry_rule": {"breakout_touch", "close_beyond"},
			"targets": {"projection", "multiples", "anchor", "neckline", "breakout_level", "pattern_low", "pattern_high",
				"at most 5"},
		} {
			described++
			for _, value := range values {
				if !strings.Contains(string(tool.InputSchema.Properties[field]), value) {
					t.Errorf("%s schema does not mention %q: %s", field, value, tool.InputSchema.Properties[field])
				}
			}
		}
	}
	if described != 3 {
		t.Fatalf("checked %d schema fields, want 3", described)
	}

	targets := map[string]any{"kind": "projection", "multiples": []float64{.5, 1}, "anchor": "breakout_level"}
	for _, concept := range []string{"channel", "double", "trap"} {
		for _, rule := range []string{"breakout_touch", "close_beyond"} {
			args := criterionArgs()
			args["concept"], args["entry_rule"], args["targets"] = concept, rule, targets
			response := s.call(t, "criterion_save", args)
			var v predictions.CriterionVersion
			if err := json.Unmarshal(response.StructuredContent, &v); err != nil || response.IsError ||
				v.Concept != concept || v.EntryRule != rule || v.Targets.Anchor != "breakout_level" ||
				!slices.Equal(v.Targets.Multiples, []float64{.5, 1}) {
				t.Fatalf("save %s/%s = %s, %v", concept, rule, response.StructuredContent, err)
			}
		}
	}
	saved := len(store.rows)
	for _, tc := range []struct {
		name   string
		change map[string]any
		code   predictions.CriterionError
	}{
		{"ladder with a breakout", map[string]any{"entry_rule": "close_beyond",
			"entry_ladder": []map[string]any{{"position": "top", "weight": 1}}}, predictions.CriterionInvalidRules},
		{"projection without anchor", map[string]any{"targets": map[string]any{"kind": "projection",
			"multiples": []float64{1}}}, predictions.CriterionInvalidRules},
		{"multiple over 5", map[string]any{"targets": map[string]any{"kind": "projection",
			"multiples": []float64{6}, "anchor": "neckline"}}, predictions.CriterionInvalidRules},
		{"unknown target field", map[string]any{"targets": map[string]any{"kind": "projection",
			"multiple": 1, "anchor": "neckline"}}, predictions.CriterionInvalidArgument},
	} {
		args := criterionArgs()
		for key, value := range tc.change {
			args[key] = value
		}
		if tr := s.call(t, "criterion_save", args); !tr.IsError || tr.text() != tc.code.Error() {
			t.Errorf("%s returned %q, want %q", tc.name, tr.text(), tc.code)
		}
	}
	if len(store.rows) != saved {
		t.Fatal("invalid writes reached persistence")
	}
}

func TestCriterionSaveRefusesGivenEmptyRules(t *testing.T) {
	store := &criteriaMemory{}
	s := predServer(t, Options{Criteria: store})
	save := func(t *testing.T, change map[string]any) (predictions.CriterionVersion, toolResult) {
		t.Helper()
		args := criterionArgs()
		for key, value := range change {
			args[key] = value
		}
		tr := s.call(t, "criterion_save", args)
		var v predictions.CriterionVersion
		if !tr.IsError {
			if err := json.Unmarshal(tr.StructuredContent, &v); err != nil {
				t.Fatal(err)
			}
		}
		return v, tr
	}
	// criterionArgs omits all three rules, so their defaults are stored.
	v, tr := save(t, nil)
	if tr.IsError || v.StopTrigger != "touch" || v.StopBuffer != (predictions.CriterionStopBuffer{Kind: "none"}) ||
		v.Partial != "none" || v.EntryLadder != nil {
		t.Fatalf("omitted rules = %s", tr.StructuredContent)
	}
	refused := func(t *testing.T, change map[string]any, field string) {
		t.Helper()
		saves := store.saves
		_, tr := save(t, change)
		if !tr.IsError || !strings.HasPrefix(tr.text(), "invalid_argument · "+field+" ") {
			t.Errorf("%v: isError=%v text=%q, want invalid_argument naming %s", change, tr.IsError, tr.text(), field)
		}
		var content map[string]string
		if err := json.Unmarshal(tr.StructuredContent, &content); err != nil ||
			content["code"] != "invalid_argument" || content["field"] != field {
			t.Errorf("%v: structured content = %s, %v", change, tr.StructuredContent, err)
		}
		if store.saves != saves {
			t.Errorf("%v reached the store", change)
		}
	}
	for _, field := range []string{"stop_trigger", "stop_buffer", "partial"} {
		for name, empty := range map[string]any{"empty string": "", "null": nil, "empty object": map[string]any{}} {
			t.Run(field+" "+name, func(t *testing.T) { refused(t, map[string]any{field: empty}, field) })
		}
		// The decoder matches argument names case-insensitively, so the check must too.
		t.Run(field+" upper case", func(t *testing.T) {
			refused(t, map[string]any{strings.ToUpper(field): ""}, field)
		})
	}
	for name, buffer := range map[string]any{
		"empty kind": map[string]any{"kind": ""},
		"null kind":  map[string]any{"kind": nil},
		"upper case": map[string]any{"Kind": ""},
	} {
		t.Run("stop_buffer "+name, func(t *testing.T) {
			refused(t, map[string]any{"stop_buffer": buffer}, "stop_buffer.kind")
		})
	}
	for name, buffer := range map[string]any{
		"null value":       map[string]any{"kind": "none", "value": nil},
		"empty string":     map[string]any{"kind": "none", "value": ""},
		"empty object":     map[string]any{"kind": "none", "value": map[string]any{}},
		"upper case value": map[string]any{"kind": "none", "Value": nil},
		"value alone null": map[string]any{"value": nil},
	} {
		t.Run("stop_buffer "+name, func(t *testing.T) {
			refused(t, map[string]any{"stop_buffer": buffer}, "stop_buffer.value")
		})
	}
}

func TestCriterionSaveAcceptsStopBufferWithoutEmptyValue(t *testing.T) {
	store := &criteriaMemory{}
	s := predServer(t, Options{Criteria: store})
	// A zero value is a real value: it reaches the store, which decides on it as before.
	for name, buffer := range map[string]any{
		"kind only":  map[string]any{"kind": "none"},
		"zero value": map[string]any{"kind": "pct", "value": 0},
		"real value": map[string]any{"kind": "pct", "value": 2},
	} {
		args := criterionArgs()
		args["stop_buffer"] = buffer
		saves := store.saves
		tr := s.call(t, "criterion_save", args)
		if store.saves != saves+1 {
			t.Errorf("%s: store saw %d calls, want 1 (%q)", name, store.saves-saves, tr.text())
		}
		if name != "zero value" && tr.IsError {
			t.Errorf("%s: isError=true text=%q, want it saved", name, tr.text())
		}
	}
}

func TestCriterionSaveEntryLadderAbsence(t *testing.T) {
	store := &criteriaMemory{}
	s := predServer(t, Options{Criteria: store})
	for name, set := range map[string]func(map[string]any){
		"omitted": func(map[string]any) {},
		"null":    func(a map[string]any) { a["entry_ladder"] = nil },
	} {
		args := criterionArgs()
		args["entry_rule"] = "limit_at_level"
		set(args)
		if tr := s.call(t, "criterion_save", args); tr.IsError || store.rows[len(store.rows)-1].EntryLadder != nil {
			t.Errorf("%s: %q, want no ladder", name, tr.text())
		}
	}
	saved := len(store.rows)
	args := criterionArgs()
	args["entry_rule"], args["entry_ladder"] = "limit_at_level", []any{}
	if tr := s.call(t, "criterion_save", args); !tr.IsError || tr.text() != "invalid_rules" || len(store.rows) != saved {
		t.Errorf("empty ladder: %q, rows %d, want invalid_rules and %d", tr.text(), len(store.rows), saved)
	}
}
