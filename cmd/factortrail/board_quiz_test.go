package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type quizRevealFixture struct {
	board.QuizStore
	bounded bool
}

func (f *quizRevealFixture) RevealQuizQuestion(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
	// quiz_reveal's path reads bars within a deadline; a direct call has none.
	_, f.bounded = ctx.Deadline()
	return predictions.QuizDetail{Question: predictions.QuizQuestionRow{ID: id}}, true, nil
}

type quizBarsFixture struct{ chartapi.Source }

// The board's reveal button takes quiz_reveal's path when the process has a
// stored-bar reader, and the store's own call without one.
func TestBoardQuizRevealTakesTheToolPath(t *testing.T) {
	for name, c := range map[string]struct {
		chart chartapi.Source
		bound bool
	}{"chart API": {quizBarsFixture{}, true}, "no stored bars": {nil, false}} {
		store := &quizRevealFixture{}
		opts := append([]board.Option{board.WithQuiz(store)}, quizRevealOptions(store, nil, c.chart)...)
		h, err := board.New((*autotrader.Scoring)(nil), opts...)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "https://board.example/quiz/9/reveal", nil)
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
		r.Header.Set("Origin", "https://board.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/quiz/9" || store.bounded != c.bound {
			t.Errorf("%s: reveal = %d %s, tool path = %v", name, w.Code, w.Header().Get("Location"), store.bounded)
		}
	}
}
