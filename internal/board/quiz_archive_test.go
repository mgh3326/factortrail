package board

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type archiveBoardFixture struct {
	QuizStore
	rows   []predictions.QuizSummary
	detail predictions.QuizDetail
}

func (f *archiveBoardFixture) ListQuizBoardQuestions(context.Context) ([]predictions.QuizSummary, error) {
	return f.rows, nil
}

func (f *archiveBoardFixture) QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error) {
	return f.detail, nil
}

func TestQuizBoardArchiveTabsAndDetail(t *testing.T) {
	replacement := int64(8)
	replaced := &predictions.QuizArchiveState{Reason: "replaced", ReplacedBy: &replacement}
	at := time.Now()
	f := &archiveBoardFixture{
		rows: []predictions.QuizSummary{
			{ID: 8, Prompt: "새 문제"},
			{ID: 7, Prompt: "최근 공개", RevealedAt: &at},
			{ID: 6, Prompt: "최근 보관", Archive: replaced},
			{ID: 5, Prompt: "반복 문제", Archive: &predictions.QuizArchiveState{Reason: "repeat"}},
			{ID: 4, Prompt: "답한 문제", AnsweredItems: 1},
			{ID: 3, Prompt: "예전 공개", RevealedAt: &at},
			{ID: 2, Prompt: "오래된 문제", Archive: &predictions.QuizArchiveState{Reason: "outdated"}, RevealedAt: &at},
			{ID: 1, Prompt: "정리한 문제", Archive: &predictions.QuizArchiveState{Reason: "operator_request"}},
		},
		detail: predictions.QuizDetail{
			Question: predictions.QuizQuestionRow{ID: 6, Prompt: "최근 보관"},
			Archive:  replaced,
			Items:    []predictions.QuizItemRow{{Seq: 1, Kind: predictions.QuizFree, AnswerKey: []byte(`{"text":"private-answer-marker"}`), Explanation: "private-explanation-marker"}},
		},
	}
	h, err := New(&fixture{}, WithQuiz(f))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t: t, h: h}
	for _, tc := range []struct {
		path, empty     string
		ordered, absent []string
	}{
		{"/quiz", "풀 문제가 없습니다.", []string{"새 문제", "답한 문제"}, []string{"최근 공개", "최근 보관"}},
		{"/quiz?tab=revealed", "푼 문제가 없습니다.", []string{"최근 공개", "예전 공개"}, []string{"답한 문제", "오래된 문제"}},
		{"/quiz?tab=archived", "보관한 문제가 없습니다.", []string{"최근 보관", "반복 문제", "오래된 문제", "정리한 문제"}, []string{"최근 공개", "답한 문제"}},
	} {
		body := s.page(tc.path)
		requireText(t, body, "풀 문제 (2)", "푼 문제 (2)", "보관함 (4)")
		rejectText(t, body, tc.absent...)
		for _, label := range tc.ordered {
			_, after, ok := strings.Cut(body, label)
			if !ok {
				t.Fatalf("%s missing or out of order: %s", tc.path, label)
			}
			body = after
		}
	}
	requireText(t, s.page("/quiz?tab=archived"), "새 문제로 바뀜", " · 반복", "오래됨", "요청으로 정리",
		`<a href="/quiz/8">새 문제 8 풀기</a>`)
	detail := s.page("/quiz/6")
	requireText(t, detail, "보관한 문제입니다.", `<a href="/quiz/8">새 문제 8 풀기</a>`, `action="/quiz/6/answer"`)
	rejectText(t, detail, "private-answer-marker", "private-explanation-marker")
	if w := s.do(http.MethodGet, "/quiz?tab=unknown", "", "", &quizOperator); w.Code != http.StatusBadRequest {
		t.Fatalf("unknown tab status = %d", w.Code)
	}
	f.rows = nil
	requireText(t, s.page("/quiz"), "풀 문제가 없습니다.")
	requireText(t, s.page("/quiz?tab=revealed"), "푼 문제가 없습니다.")
	requireText(t, s.page("/quiz?tab=archived"), "보관한 문제가 없습니다.")
}
