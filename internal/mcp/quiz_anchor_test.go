package mcp

import (
	"encoding/json"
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
		for _, want := range []string{"Give every evidence anchor a kind", "short Korean label", "kind zone, price to price_high, for an order block or FVG box"} {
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
