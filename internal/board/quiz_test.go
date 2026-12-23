package board

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type boardQuizFixture struct {
	QuizStore
	revealed bool
	rating   predictions.QuizRating
	filter   predictions.QuizWriterFilter
}

func (f *boardQuizFixture) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	d := predictions.QuizDetail{Question: predictions.QuizQuestionRow{ID: id, Author: "writer-a", Prompt: "문제"}}
	if f.revealed {
		now := time.Now()
		d.RevealedAt = &now
		d.Question.SealedWindow = true
	}
	return d, nil
}

func (f *boardQuizFixture) RateQuizQuestion(_ context.Context, r predictions.QuizRating) (int64, error) {
	if !f.revealed {
		return 0, fmt.Errorf("%w: not revealed", predictions.ErrInvalid)
	}
	f.rating = r
	return 1, nil
}

func (f *boardQuizFixture) QuizWriterStats(_ context.Context, filter predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error) {
	f.filter = filter
	rate := .5
	return []predictions.QuizWriterStats{{Author: "writer-a", Written: 7, Sealed: 2, SolveRate: &rate, LectureTags: []int32{21}}}, nil
}

func TestQuizBoardRatesOnlyRevealedQuestionsAndShowsWriterStats(t *testing.T) {
	store := &boardQuizFixture{}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	operatorEmail := "operator@example.com"
	do := func(method, path, body, origin string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://board.example"+path, strings.NewReader(body))
		r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: operatorEmail}))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const form = "clarity=4&key_correct=yes&usefulness=5&difficulty=right"
	if w := do("GET", "/quiz/9", "", ""); w.Code != 200 || strings.Contains(w.Body.String(), "/quiz/9/rate") || strings.Contains(w.Body.String(), "writer-a") {
		t.Fatalf("open detail = %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/quiz/9/rate", form, "https://board.example"); w.Code != 409 {
		t.Fatalf("open rating status = %d", w.Code)
	}
	store.revealed = true
	if w := do("GET", "/quiz/9", "", ""); w.Code != 200 || w.Header().Get("Referrer-Policy") != "same-origin" || !strings.Contains(w.Body.String(), "/quiz/9/rate") || !strings.Contains(w.Body.String(), "writer-a") || !strings.Contains(w.Body.String(), "봉인 검증 기간") {
		t.Fatalf("revealed detail = %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "/quiz/9/rate", form, "https://elsewhere.example"); w.Code != 403 {
		t.Fatalf("cross-origin rating status = %d", w.Code)
	}
	if w := do("POST", "/quiz/9/rate", form, "https://board.example"); w.Code != 303 || w.Header().Get("Location") != "/quiz/9?rated=1" ||
		store.rating != (predictions.QuizRating{QuestionID: 9, Rater: predictions.QuizOperatorRaterKey(operatorEmail), Clarity: 4, Usefulness: 5, KeyCorrect: "yes", Difficulty: "right"}) {
		t.Fatalf("rated = %d %s, rating = %+v", w.Code, w.Header().Get("Location"), store.rating)
	}
	firstRater := store.rating.Rater
	for _, email := range []string{"second@example.com", "OPERATOR@example.com"} {
		operatorEmail = email
		if w := do("POST", "/quiz/9/rate", form, "https://board.example"); w.Code != 303 {
			t.Fatalf("rating for %s: %d", email, w.Code)
		}
		if (store.rating.Rater == firstRater) != strings.EqualFold(email, "operator@example.com") || firstRater == "" {
			t.Fatalf("unexpected rater identity %q for %s, first key %q", store.rating.Rater, email, firstRater)
		}
	}

	w := do("GET", "/quiz/writers?from=2026-12-01&through=2026-12-17&request_id=33", "", "")
	for _, want := range []string{"writer-a", "50.0%", ">21 ", ">2</td>"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("stats misses %q: %d %s", want, w.Code, w.Body.String())
		}
	}
	if store.filter.To.Format(time.RFC3339) != "2026-12-18T00:00:00Z" || store.filter.RequestID == nil || *store.filter.RequestID != 33 {
		t.Fatalf("filter = %+v", store.filter)
	}
}

type boardEvidenceFixture struct{ QuizStore }

func (boardEvidenceFixture) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	now := time.Now()
	return predictions.QuizDetail{
		Question:   predictions.QuizQuestionRow{ID: id, Prompt: "문제"},
		RevealedAt: &now,
		Items: []predictions.QuizItemRow{{Seq: 1, Concept: "fvg", Kind: predictions.QuizYesNo,
			AnswerKey: []byte(`{"value":true}`),
			Evidence:  []byte(`{"anchors":[{"bar_open_at":"2026-03-01T00:00:00Z","price":"100","price_high":"105","kind":"zone","label":"상승 <FVG> 박스"}]}`)}},
	}, nil
}

func TestQuizBoardRevealShowsEvidenceFields(t *testing.T) {
	h, err := New(&fixture{}, WithQuiz(boardEvidenceFixture{}))
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "https://board.example/quiz/9", nil)
	r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com"}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	// The bar is in words: its label, escaped, KST time and price.
	for _, want := range []string{"상승 &lt;FVG&gt; 박스", "2026-03-01 09:00 KST · 100 ~ 105"} {
		if w.Code != 200 || !strings.Contains(w.Body.String(), want) {
			t.Fatalf("revealed detail lacks %q: %d %s", want, w.Code, w.Body.String())
		}
	}
	for _, raw := range []string{"bar_open_at", "price_high", "anchors", "<pre"} {
		if strings.Contains(w.Body.String(), raw) {
			t.Fatalf("revealed detail holds stored JSON %q: %s", raw, w.Body.String())
		}
	}
}
