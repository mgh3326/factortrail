package mcp

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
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
	for _, want := range []string{`"first_hit"`, `"first_hit_levels":{"entry":"100","stop":"98","target":"106"}`} {
		if !strings.Contains(view, want) {
			t.Errorf("quiz_get lacks %s: %s", want, view)
		}
	}
	for _, secret := range []string{`"answer_key"`, `"direction":"`, `"first_hit":"stop"`, `"first_hit":"target"`, `"first_hit":"none"`} {
		if strings.Contains(view, secret) {
			t.Errorf("unrevealed quiz_get exposes %s: %s", secret, view)
		}
	}
	listed := s.call(t, "quiz_list", map[string]any{}).text()
	if !strings.Contains(listed, `"entry":"100"`) || !strings.Contains(listed, `"stop":"98"`) || !strings.Contains(listed, `"target":"106"`) {
		t.Errorf("quiz_list lacks declared levels: %s", listed)
	}
	for _, secret := range []string{`"answer_key"`, `"direction":"`, `"first_hit":"stop"`, `"first_hit":"target"`, `"first_hit":"none"`} {
		if strings.Contains(listed, secret) {
			t.Errorf("unrevealed quiz_list exposes %s: %s", secret, listed)
		}
	}
}

type quizUpbitRevealStore struct {
	*memQuiz
}

func (s quizUpbitRevealStore) RevealQuizQuestion(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
	open := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	lookup := predictions.BarLookupFromContext(ctx)
	if _, err := lookup(ctx, "UPBIT:BTCKRW", "1h", open, open.Add(time.Hour)); err != nil {
		return predictions.QuizDetail{}, false, err
	}
	return s.memQuiz.RevealQuizQuestion(ctx, id)
}

func TestQuizRevealNamesTheUnconfiguredUpbitReader(t *testing.T) {
	s := predServer(t, Options{Quiz: quizUpbitRevealStore{&memQuiz{}}})
	result := s.call(t, "quiz_reveal", idArgs)
	message := result.text()
	if !result.IsError || !strings.HasPrefix(message, "not_configured · ") ||
		!strings.Contains(message, "UPBIT") || !strings.Contains(message, "retro") {
		t.Fatalf("quiz_reveal error = %q", message)
	}
}
