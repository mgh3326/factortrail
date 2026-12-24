package board

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type drillFixture struct {
	QuizStore
	questions []predictions.QuizDrillQuestion
}

func (f drillFixture) ListQuizBoardQuestions(context.Context) ([]predictions.QuizSummary, error) {
	return nil, nil
}

func (f drillFixture) ListQuizDrillQuestions(_ context.Context, concepts []string) ([]predictions.QuizDrillQuestion, error) {
	var out []predictions.QuizDrillQuestion
	for _, q := range f.questions {
		if slices.Contains(concepts, q.Concept) {
			out = append(out, q)
		}
	}
	return out, nil
}

func TestQuizDrillConceptsStreakAndPages(t *testing.T) {
	store := drillFixture{questions: []predictions.QuizDrillQuestion{
		{ID: 100, Concept: "order_block", Prompt: "미채점", Answered: true},
		{ID: 103, Concept: "order_block", Prompt: "목표 문제", Step: "tp1", Answered: true, Revealed: true, Graded: true, Correct: true},
		{ID: 200, Concept: "fvg", Prompt: "갭 문제", Answered: true, Revealed: true, Graded: true, Correct: true},
		{ID: 102, Concept: "order_block", Prompt: "손절 문제", Step: "stop", Answered: true, Revealed: true, Graded: true, Correct: true},
		{ID: 104, Concept: "order_block", Prompt: "오답 문제", Answered: true, Revealed: true, Graded: true},
		{ID: 101, Concept: "order_block", Prompt: "형태 문제", Step: "shape", Answered: true, Revealed: true, Graded: true, Correct: true},
		{ID: 105, Concept: "order_block", Prompt: "새 문제"},
	}}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t: t, h: h}
	requireText(t, s.page("/quiz"), `href="/quiz/drill"`)
	path := "/quiz/drill"
	if w := s.do("GET", path, "", "", nil); w.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated drill status = %d", w.Code)
	}
	body := s.page(path)
	order := strings.Fields("basics candle_reading support_resistance market_structure trend_reversal liquidity_sweep trendline channel order_block fvg fakeout trap risk_reward position_sizing moving_average volume rsi divergence")
	for _, concept := range order {
		link := `href="/quiz/drill?concept=` + concept + `"`
		_, remainder, ok := strings.Cut(body, link)
		if !ok {
			t.Fatalf("missing or out-of-order concept %s", concept)
		}
		body = remainder
	}
	body = s.page(path)
	requireText(t, body, "오더 블록</a> · 문제 6개 · 답한 문제 5개 · 연속 정답 2개")
	requireText(t, body, "공정가치 갭</a> · 문제 1개 · 답한 문제 1개 · 연속 정답 1개")
	requireText(t, body, "기초</a> · 문제 0개 · 답한 문제 0개 · 연속 정답 0개")
	path += "?concept=order_block"
	body = s.page(path)
	prior := 0
	for _, link := range []string{`href="/quiz/101"`, `href="/quiz/102"`, `href="/quiz/103"`} {
		next := strings.Index(body, link)
		if next <= prior {
			t.Fatalf("missing or out-of-order question %s", link)
		}
		prior = next
	}
	requireText(t, body, "형태 찾기")
	requireText(t, body, "손절가 정하기")
	requireText(t, body, "첫 목표가 정하기")
	rejectText(t, body, "갭 문제", "미채점", "새 문제")
	requireText(t, body, path+"&page=2")
	body = s.page(path + "&page=2")
	requireText(t, body, "미채점")
	requireText(t, body, "새 문제")
	rejectText(t, body, "형태 문제", "갭 문제", "다음 문제")
	for _, path := range []string{path + "&page=3", "/quiz/drill?concept=unknown"} {
		if w := s.do("GET", path, "", "", &quizOperator); w.Code != http.StatusNotFound {
			t.Errorf("%s status = %d", path, w.Code)
		}
	}
}

func TestQuizDrillKeepsUnmarkedIdentifyQuestionsBlind(t *testing.T) {
	store := drillFixture{questions: []predictions.QuizDrillQuestion{
		{ID: 301, Concept: "order_block", Prompt: "미공개 식별 문제", HasIdentify: true},
		{ID: 302, Concept: "order_block", Prompt: "공개된 식별 문제", HasIdentify: true, Revealed: true},
		{ID: 303, Concept: "order_block", Prompt: "형태 연습 문제", HasIdentify: true, Step: predictions.QuizDrillShape},
		{ID: 304, Concept: "order_block", Prompt: "일반 가격 문제"},
	}}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t: t, h: h}
	requireText(t, s.page("/quiz/drill"), "오더 블록</a> · 문제 3개")
	body := s.page("/quiz/drill?concept=order_block")
	requireText(t, body, "공개된 식별 문제", "형태 연습 문제", "일반 가격 문제")
	rejectText(t, body, "미공개 식별 문제", `href="/quiz/301"`, "다음 문제")
}

func TestQuizDrillArchiveRemovesChoiceAndKeepsResults(t *testing.T) {
	store := drillFixture{questions: []predictions.QuizDrillQuestion{
		{ID: 1, Concept: "risk_reward", Prompt: "정답 문제", Answered: true, Revealed: true, Graded: true, Correct: true},
		{ID: 2, Concept: "risk_reward", Prompt: "풀어 볼 문제"},
		{ID: 3, Concept: "risk_reward", Prompt: "다른 문제"},
	}}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t: t, h: h}
	const path = "/quiz/drill?concept=risk_reward"
	const results = "답한 문제 1개 · 연속 정답 1개"
	requireText(t, s.page(path), results, "정답 문제", "풀어 볼 문제")
	store.questions[0].Archived, store.questions[1].Archived = true, true
	body := s.page(path)
	requireText(t, body, results, "다른 문제")
	rejectText(t, body, "정답 문제", "풀어 볼 문제")

	store.questions[2].Archived = true
	body = s.page(path)
	requireText(t, body, "문제 3개 · "+results, "지금 풀 수 있는 문제가 없습니다. 보관한 문제만 있습니다.")
	rejectText(t, body, "다른 문제", "이 개념에 저장된 문제가 없습니다.")

	body = s.page("/quiz/drill?concept=basics")
	requireText(t, body, "문제 0개 · 답한 문제 0개 · 연속 정답 0개", "이 개념에 저장된 문제가 없습니다.")
	rejectText(t, body, "지금 풀 수 있는 문제가 없습니다.")
}
