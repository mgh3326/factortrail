package mcp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// quizZoneSaveArgs is quizSaveArgs with one labelled zone as every item's
// evidence.
func quizZoneSaveArgs(anchor map[string]any) map[string]any {
	args := quizSaveArgs()
	for _, item := range args["items"].([]any) {
		item.(map[string]any)["evidence"] = map[string]any{"anchors": []any{anchor}}
	}
	return args
}

func TestQuizSaveSchemaAsksForKindAndLabel(t *testing.T) {
	s := predServer(t, Options{Quiz: &memQuiz{}})
	result, _ := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name        string          `json:"name"`
			Description string          `json:"description"`
			InputSchema json.RawMessage `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, tool := range list.Tools {
		if tool.Name != "quiz_question_save" {
			continue
		}
		found = true
		for _, want := range []string{"Give every evidence anchor a kind", "short Korean label", "kind zone, price to price_high, for an order block or FVG box", "bars that have closed by cutoff_at on BINANCE and UPBIT", "bars that open before cutoff_at on other exchanges"} {
			if !strings.Contains(tool.Description, want) {
				t.Errorf("description lacks %q", want)
			}
		}
		for _, want := range []string{`"price_high"`, `"kind"`, `"label"`, `"maxLength":60`, `["bar","wick","level","zone","entry","stop","target"]`} {
			if !strings.Contains(string(tool.InputSchema), want) {
				t.Errorf("schema lacks %s", want)
			}
		}
	}
	if !found {
		t.Fatal("quiz_question_save is not listed")
	}
}

func TestQuizRevealReturnsEvidenceFields(t *testing.T) {
	s := predServer(t, Options{Quiz: &memQuiz{}})
	label := strings.Repeat("가", 60)
	anchor := map[string]any{"bar_open_at": "2026-02-11T00:00:00Z", "price": "7111", "price_high": "7199", "kind": "zone", "label": label}
	saved := s.call(t, "quiz_question_save", quizZoneSaveArgs(anchor))
	noSecret(t, "quiz_question_save", saved)
	before := s.call(t, "quiz_get", idArgs)
	noSecret(t, "quiz_get", before)
	if all := string(saved.StructuredContent) + string(before.StructuredContent); strings.Contains(all, label) || strings.Contains(all, "7199") {
		t.Errorf("an evidence field shows before the reveal: %s", all)
	}
	want := []string{`"price_high":"7199"`, `"kind":"zone"`, `"label":"` + label + `"`}
	for name, tr := range map[string]toolResult{"quiz_reveal": s.call(t, "quiz_reveal", idArgs), "quiz_get": s.call(t, "quiz_get", idArgs)} {
		for _, w := range want {
			if tr.IsError || !strings.Contains(string(tr.StructuredContent), w) {
				t.Errorf("%s lacks %s: %s %s", name, w, tr.text(), tr.StructuredContent)
			}
		}
	}
}

func TestQuizSaveRefusesABadEvidenceAnchor(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	tr := s.call(t, "quiz_question_save", quizZoneSaveArgs(map[string]any{"bar_open_at": "2026-02-11T00:00:00Z", "price": "7111", "kind": "zone"}))
	if !tr.IsError || tr.text() != "invalid_argument · item 1: an anchor of kind zone needs price and price_high" {
		t.Errorf("zone without price_high = %q", tr.text())
	}
	if len(store.questions) != 0 {
		t.Errorf("a refused question was stored")
	}
}

func TestQuizSavePublicFocus(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	result, _ := s.rpc(t, "tools/list", map[string]any{})
	for _, want := range []string{"Keep the prompt short", "reference prices in focus", "never put answer locations or prices there"} {
		if !strings.Contains(string(result), want) {
			t.Errorf("writer guidance missing %q", want)
		}
	}
	newArgs := func() (map[string]any, map[string]any) {
		args := quizSaveArgs()
		focus := map[string]any{"from": "2026-02-24T09:00:00+09:00", "until": "2026-02-26T00:00:00Z", "reference_prices": []string{"6765.125"}}
		args["items"].([]any)[0].(map[string]any)["focus"] = focus
		return args, focus
	}
	args, _ := newArgs()
	saved := s.call(t, "quiz_question_save", args)
	for name, tr := range map[string]toolResult{"save": saved, "get": s.call(t, "quiz_get", idArgs)} {
		noSecret(t, name, tr)
		var out struct {
			Items []struct {
				Focus json.RawMessage `json:"focus"`
			} `json:"items"`
		}
		if err := json.Unmarshal(tr.StructuredContent, &out); err != nil || len(out.Items) < 2 {
			t.Fatalf("%s: %s (%v)", name, tr.StructuredContent, err)
		}
		want := `{"from":"2026-02-24T00:00:00Z","until":"2026-02-26T00:00:00Z","reference_prices":["6765.125"]}`
		var actual, expected map[string]any
		if err := json.Unmarshal([]byte(want), &expected); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Items[0].Focus, &actual); err != nil || !reflect.DeepEqual(actual, expected) || out.Items[1].Focus != nil {
			t.Errorf("%s focus = %+v: %s", name, out.Items, tr.StructuredContent)
		}
	}

	for _, tc := range []struct {
		name, key string
		value     any
	}{
		{"missing start", "from", nil},
		{"bad time", "from", "2026-02-24"},
		{"empty window", "from", "2026-02-26T00:00:00Z"},
		{"reversed window", "from", "2026-02-27T00:00:00Z"},
		{"past cutoff", "until", "2026-03-01T00:00:01Z"},
		{"too old", "from", "2010-02-24T00:00:00Z"},
		{"zero price", "reference_prices", []string{"0"}},
		{"nonnumeric price", "reference_prices", []string{"abc"}},
		{"numeric type", "reference_prices", []int{100}},
		{"too many prices", "reference_prices", []string{"1", "2", "3", "4", "5", "6", "7", "8", "9"}},
		{"private field", "anchors", []any{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad, focus := newArgs()
			if tc.value == nil {
				delete(focus, tc.key)
			} else {
				focus[tc.key] = tc.value
			}
			if tr := s.call(t, "quiz_question_save", bad); !tr.IsError {
				t.Fatalf("accepted invalid focus: %s", tr.StructuredContent)
			}
			if len(store.questions) != 1 {
				t.Fatal("invalid focus saved a question")
			}
		})
	}
}
