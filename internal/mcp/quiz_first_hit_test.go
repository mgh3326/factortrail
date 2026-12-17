package mcp

import (
	"strings"
	"testing"
)

// TestQuizSaveKeepsFirstHitAndNumericTolerance: quiz_question_save takes an
// identify tolerance_pct as a JSON number and an outcome_guess item's first_hit
// declaration, and the answer form then asks for first_hit (hk 9308).
func TestQuizSaveKeepsFirstHitAndNumericTolerance(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	args := quizSaveArgs()
	items := args["items"].([]any)
	key := items[0].(map[string]any)["answer_key"].(map[string]any)
	key["tolerance_pct"] = 0.5
	items[3].(map[string]any)["first_hit"] = map[string]any{"entry": "100", "stop": "98", "target": "106"}

	if tr := s.call(t, "quiz_question_save", args); tr.IsError {
		t.Fatalf("save refused: %s", tr.text())
	}
	saved := store.questions[0]
	if got := string(saved.Items[3].FirstHit); got != `{"entry":"100","stop":"98","target":"106"}` {
		t.Errorf("first_hit stored as %s", got)
	}
	if got := string(saved.Items[0].AnswerKey); !strings.Contains(got, `"tolerance_pct":"0.5"`) {
		t.Errorf("identify key stored as %s", got)
	}
	view := s.call(t, "quiz_get", idArgs).text()
	if !strings.Contains(view, `"first_hit"`) {
		t.Errorf("the answer form does not ask first_hit: %s", view)
	}
}
