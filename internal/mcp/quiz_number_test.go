package mcp

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

// TestQuizSchemaDocumentsNumberKindAndLectures21To23: the number kind's shape
// is in the tool schema docs, and the lecture map names lectures 21 to 23.
func TestQuizSchemaDocumentsNumberKindAndLectures21To23(t *testing.T) {
	s := predServer(t, Options{Quiz: &comparisonQuizFixture{}})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatal(string(rpcErr))
	}
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Description string `json:"description"`
			InputSchema struct {
				Properties map[string]struct {
					Description string   `json:"description"`
					Enum        []string `json:"enum"`
					Items       struct {
						Properties map[string]struct {
							Description string   `json:"description"`
							Enum        []string `json:"enum"`
						} `json:"properties"`
					} `json:"items"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	var save, answer *struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		InputSchema struct {
			Properties map[string]struct {
				Description string   `json:"description"`
				Enum        []string `json:"enum"`
				Items       struct {
					Properties map[string]struct {
						Description string   `json:"description"`
						Enum        []string `json:"enum"`
					} `json:"properties"`
				} `json:"items"`
			} `json:"properties"`
		} `json:"inputSchema"`
	}
	for i := range list.Tools {
		switch list.Tools[i].Name {
		case "quiz_question_save":
			save = &list.Tools[i]
		case "quiz_answer_record":
			answer = &list.Tools[i]
		}
	}
	if save == nil || answer == nil {
		t.Fatal("quiz tools are missing")
	}
	for _, want := range []string{
		"number {field, value, tolerance_pct?, unit?}",
		"field quantity, notional, exposure_pct, loss_pct, avg_price, planned_loss or r",
		"value a decimal string",
		"tolerance_pct a number from above 0 to 5 (default 0.5)",
		"answer {field, value}",
		"correct when the field matches and the value is within tolerance_pct",
	} {
		if !strings.Contains(save.Description, want) {
			t.Errorf("quiz_question_save description lacks %q", want)
		}
	}
	if !slices.Contains(save.InputSchema.Properties["items"].Items.Properties["kind"].Enum, "number") {
		t.Errorf("item kind enum lacks number: %v", save.InputSchema.Properties["items"].Items.Properties["kind"].Enum)
	}
	for _, field := range []string{"concept", "lecture_tags"} {
		for _, entry := range []string{"position sizing 21", "setup selection and journal 22", "review and discipline 23"} {
			if !strings.Contains(save.InputSchema.Properties["items"].Items.Properties[field].Description, entry) {
				t.Errorf("%s description lacks %q", field, entry)
			}
		}
	}
	for _, want := range []string{"number {field, value}", "outcome_guess {direction, first_hit?}"} {
		if !strings.Contains(answer.Description, want) {
			t.Errorf("quiz_answer_record description lacks %q", want)
		}
	}
}

// TestQuizNumberAnswerFlow: a number item saves, answers and reveals with the
// unit in the ask and the automatic grade applied.
func TestQuizNumberAnswerFlow(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	args := quizSaveArgs()
	evidence := map[string]any{"anchors": []any{map[string]any{"bar_open_at": "2026-02-11T00:00:00Z"}}}
	args["items"] = []any{map[string]any{
		"concept": "risk_reward", "kind": "number", "evidence": evidence,
		"answer_key": map[string]any{"field": "quantity", "value": "0.01", "unit": "BTC"},
	}}
	if tr := s.call(t, "quiz_question_save", args); tr.IsError {
		t.Fatal(tr.text())
	}
	type askOut struct {
		Items []struct {
			Ask struct {
				Fields []string `json:"fields"`
				Field  string   `json:"field"`
				Unit   string   `json:"unit"`
			} `json:"ask"`
		} `json:"items"`
	}
	got := decode[askOut](t, s.call(t, "quiz_get", idArgs))
	ask := got.Items[0].Ask
	if !slices.Equal(ask.Fields, []string{"field", "value"}) || ask.Field != "quantity" || ask.Unit != "BTC" {
		t.Errorf("ask = %+v", ask)
	}
	for _, value := range []string{"0.01005", "0.0102"} {
		tr := s.call(t, "quiz_answer_record", answerArgs(1, map[string]any{"field": "quantity", "value": value}))
		if tr.IsError {
			t.Fatalf("answer %s: %s", value, tr.text())
		}
	}
	bad := s.call(t, "quiz_answer_record", answerArgs(1, map[string]any{"field": "r", "value": "0.01"}))
	if !bad.IsError || !strings.HasPrefix(bad.text(), "invalid_argument · ") {
		t.Errorf("wrong field = %q", bad.text())
	}
	revealed := decode[struct {
		Question struct {
			Items []struct {
				Key     json.RawMessage `json:"answer_key"`
				Answers []struct {
					Result string `json:"result"`
				} `json:"answers"`
			} `json:"items"`
		} `json:"question"`
	}](t, s.call(t, "quiz_reveal", idArgs))
	item := revealed.Question.Items[0]
	if !strings.Contains(string(item.Key), `"unit":"BTC"`) || len(item.Answers) != 2 ||
		item.Answers[0].Result != "correct" || item.Answers[1].Result != "incorrect" {
		t.Errorf("revealed = %s, answers = %+v", item.Key, item.Answers)
	}
}
