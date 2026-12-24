package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// boardMemQuiz is the MCP tests' store as the board takes it.
type boardMemQuiz struct{ *memQuiz }

func (m boardMemQuiz) ListQuizBoardQuestions(ctx context.Context) ([]predictions.QuizSummary, error) {
	return m.ListQuizQuestions(ctx, predictions.QuizFilter{})
}

func (boardMemQuiz) RateQuizQuestion(context.Context, predictions.QuizRating) (int64, error) {
	return 0, nil
}

func (boardMemQuiz) QuizWriterStats(context.Context, predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error) {
	return nil, nil
}

// An answer saved on the board is the one quiz_get shows, and the board's
// reveal, through RevealQuiz, is the reveal quiz_reveal would have made.
func TestQuizBoardAndToolsShareAnswersAndReveal(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	if tr := s.call(t, "quiz_question_save", quizSaveArgs()); tr.IsError {
		t.Fatalf("save refused: %s", tr.text())
	}
	h, err := board.New(nil, board.WithQuiz(boardMemQuiz{store}),
		board.WithQuizReveal(func(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
			return RevealQuiz(ctx, store, nil, nil, nil, id)
		}))
	if err != nil {
		t.Fatal(err)
	}
	post := func(path, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, "https://board.example"+path, strings.NewReader(body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "https://board.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	d := store.questions[0]
	var seq int
	for _, item := range d.Items {
		if item.Kind == predictions.QuizOutcomeGuess {
			seq = item.Seq
		}
	}
	form := url.Values{"item": {strconv.Itoa(seq)}, "direction": {"up"}}
	if w := post("/quiz/1/answer", form.Encode()); w.Code != http.StatusOK {
		t.Fatalf("answer = %d %s", w.Code, w.Body.String())
	}
	if got := s.call(t, "quiz_get", idArgs).text(); !strings.Contains(got, `"answered_by":"operator"`) || !strings.Contains(got, `"direction":"up"`) {
		t.Fatalf("quiz_get lacks the board's answer: %s", got)
	}
	if w := post("/quiz/1/reveal", ""); w.Code != http.StatusSeeOther {
		t.Fatalf("reveal = %d %s", w.Code, w.Body.String())
	}
	if got := s.call(t, "quiz_get", idArgs).text(); !strings.Contains(got, `"status":"revealed"`) {
		t.Fatalf("quiz_get after the board's reveal: %s", got)
	}
	if got := s.call(t, "quiz_reveal", idArgs).text(); !strings.Contains(got, `"already_revealed":true`) {
		t.Fatalf("quiz_reveal after the board's reveal: %s", got)
	}
}

type quizListSummaryStore struct {
	*memQuiz
	summary predictions.QuizSummary
}

func (s *quizListSummaryStore) ListQuizQuestions(context.Context, predictions.QuizFilter) ([]predictions.QuizSummary, error) {
	return []predictions.QuizSummary{s.summary}, nil
}

func TestQuizListJSONIgnoresBoardLastAnsweredAt(t *testing.T) {
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	summary := predictions.QuizSummary{ID: 24, Prompt: "문제", Symbol: "UPBIT:BTCKRW", TF: "1h",
		CutoffAt: at, CreatedAt: at, Status: predictions.QuizAnswered, ItemCount: 2, AnsweredItems: 1}
	store := &quizListSummaryStore{memQuiz: &memQuiz{}, summary: summary}
	s := predServer(t, Options{Quiz: store})
	before := s.call(t, "quiz_list", map[string]any{})
	store.summary.LastAnsweredAt = &at
	after := s.call(t, "quiz_list", map[string]any{})
	if before.IsError || after.IsError || decode[quizListOut](t, before).Count != 1 {
		t.Fatalf("quiz_list results: before %s, after %s", before.text(), after.text())
	}
	if after.text() != before.text() || string(after.StructuredContent) != string(before.StructuredContent) {
		t.Errorf("quiz_list JSON changed: before %s, after %s", before.text(), after.text())
	}
}
