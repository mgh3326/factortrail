package mcp

import (
	"encoding/json"
	"strings"
	"testing"
)

// quizTextArgs is quizSaveArgs with question and hints on item seq; a nil value
// leaves its field out.
func quizTextArgs(seq int, question, hints any) map[string]any {
	args := quizSaveArgs()
	item := args["items"].([]any)[seq-1].(map[string]any)
	if question != nil {
		item["question"] = question
	}
	if hints != nil {
		item["hints"] = hints
	}
	return args
}

func TestQuizSaveItemTextSchema(t *testing.T) {
	s := predServer(t, Options{Quiz: &memQuiz{}})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatal(string(rpcErr))
	}
	var list struct {
		Tools []struct {
			Name, Description string
			InputSchema       struct {
				Properties struct {
					Items struct {
						Items struct {
							AdditionalProperties any
							Properties           map[string]struct{ Type, Description string }
						}
					}
				}
			}
		}
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name != "quiz_question_save" {
			continue
		}
		for _, text := range []string{"Both are readable before the reveal", "neither may state the answer", "hints are shown only when the reader asks", "nothing is copied from the old question"} {
			if !strings.Contains(tool.Description, text) {
				t.Errorf("description is missing %q", text)
			}
		}
		item := tool.InputSchema.Properties.Items.Items
		if item.AdditionalProperties == nil {
			t.Error("the item schema is not closed")
		}
		for name, kind := range map[string]string{"question": "string", "hints": "array"} {
			if got := item.Properties[name]; got.Type != kind || !strings.Contains(got.Description, "before the reveal") {
				t.Errorf("%s = %+v", name, got)
			}
		}
		return
	}
	t.Fatal("missing quiz_question_save tool")
}

func TestQuizSaveItemText(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	saved := s.call(t, "quiz_question_save", quizTextArgs(2, "  넥라인은 어디입니까?  ", []any{"셋째 아님", "둘째", "셋째"}))
	noSecret(t, "save", saved)
	got := s.call(t, "quiz_get", idArgs)
	noSecret(t, "get", got)
	for name, tr := range map[string]toolResult{"save": saved, "get": got} {
		var view struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(tr.StructuredContent, &view); err != nil {
			t.Fatal(err)
		}
		if q, h := string(view.Items[1]["question"]), string(view.Items[1]["hints"]); q != `"넥라인은 어디입니까?"` || h != `["셋째 아님","둘째","셋째"]` {
			t.Errorf("%s: question %s, hints %s", name, q, h)
		}
		for _, i := range []int{0, 2, 3} {
			for _, key := range []string{"question", "hints"} {
				if _, ok := view.Items[i][key]; ok {
					t.Errorf("%s: item %d without text has %s", name, i+1, key)
				}
			}
		}
	}
}

func TestQuizSaveItemTextRefusals(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	long := strings.Repeat("가", 301)
	for name, c := range map[string]struct {
		seq             int
		question, hints any
		want            string
	}{
		"empty question":           {seq: 2, question: "", want: "item 2: question "},
		"blank question":           {seq: 2, question: "   ", want: "item 2: question "},
		"two lines":                {seq: 2, question: "a\nb", want: "item 2: question "},
		"over-long question":       {seq: 2, question: long, want: "item 2: question "},
		"empty hints list":         {seq: 3, hints: []any{}, want: "item 3: hints "},
		"four hints":               {seq: 3, hints: []any{"a", "b", "c", "d"}, want: "item 3: hints "},
		"blank hint":               {seq: 3, hints: []any{"a", " "}, want: "item 3: hints entry 2 "},
		"two line hint":            {seq: 3, hints: []any{"a\nb"}, want: "item 3: hints entry 1 "},
		"over-long hint":           {seq: 3, hints: []any{long}, want: "item 3: hints entry 1 "},
		"identify id in question":  {seq: 1, question: "Liquidity_SWEEP 자리는?", want: "item 1: question must not name"},
		"identify name in a hint":  {seq: 1, hints: []any{"유동성스윕"}, want: "item 1: hints entry 1 must not name"},
		"identify spaced id":       {seq: 1, hints: []any{"liquidity _ sweep"}, want: "item 1: hints entry 1 must not name"},
		"identify spaced name":     {seq: 1, question: "유 동 성 스 윕", want: "item 1: question must not name"},
		"null question is refused": {seq: 2, question: json.RawMessage("null"), want: "question"},
	} {
		tr := s.call(t, "quiz_question_save", quizTextArgs(c.seq, c.question, c.hints))
		if !tr.IsError || !strings.Contains(tr.text(), c.want) {
			t.Errorf("%s: %q, want %q", name, tr.text(), c.want)
		}
	}
	if len(store.questions) != 0 {
		t.Fatalf("refused saves stored %d questions", len(store.questions))
	}
	// The same words on a non-identify item are accepted.
	tr := s.call(t, "quiz_question_save", quizTextArgs(2, "Liquidity_SWEEP · 유동성 스윕", []any{"head _ shoulders", "liquidity_sweep"}))
	if tr.IsError || len(store.questions) != 1 {
		t.Fatalf("non-identify item: %s", tr.text())
	}
}
