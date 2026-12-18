package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type QuizStore interface {
	ListQuizQuestions(context.Context, predictions.QuizFilter) ([]predictions.QuizSummary, error)
	QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error)
	RateQuizQuestion(context.Context, predictions.QuizRating) (int64, error)
	QuizWriterStats(context.Context, predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error)
}

func WithQuiz(store QuizStore) Option {
	return func(s *server) { s.quiz = store }
}

func (s server) quizRoutes(mux *http.ServeMux) {
	route := func(pattern, name string, handler http.HandlerFunc) {
		mux.HandleFunc(pattern, s.trackRoute(name, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			id, ok := auth.IdentityFrom(r.Context())
			if !ok || id.Email == "" || id.Service != "" {
				http.Error(w, "운영자 인증이 필요합니다.", http.StatusForbidden)
				return
			}
			handler(w, r)
		}))
	}
	route("GET /quiz", "quiz.list", s.quizList)
	route("GET /quiz/writers", "quiz.writers", s.quizWriters)
	route("GET /quiz/{id}", "quiz.detail", s.quizDetail)
	route("POST /quiz/{id}/rate", "quiz.rate", s.quizRate)
}

func (s server) quizList(w http.ResponseWriter, r *http.Request) {
	rows, err := s.quiz.ListQuizQuestions(r.Context(), predictions.QuizFilter{Status: predictions.QuizRevealed})
	if err != nil {
		http.Error(w, "문제 목록을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	s.render(w, r, "quiz-list", rows, http.StatusOK)
}

func (s server) quizDetail(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	detail, err := s.quiz.QuizQuestionByID(r.Context(), id)
	if errors.Is(err, predictions.ErrQuizNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "문제를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	if detail.RevealedAt != nil {
		w.Header().Set("Referrer-Policy", "same-origin")
	}
	view := detail.View()
	page := quizPage{QuizView: view, Rated: r.URL.Query().Get("rated") == "1" && detail.RevealedAt != nil}
	page.Chart, page.ChartNotes = s.quizChartFor(r.Context(), view, quizEarliestAnchor(detail.Items), nowFunc())
	if view.RevealedAt != nil {
		page.Cards, page.Keys = quizCards(view.Items), quizKeys(view.Items)
	}
	s.render(w, r, "quiz-detail", page, http.StatusOK)
}

// quizPage is one question's page. All but the history size of Chart is built
// from QuizView, the only form of a question that leaves the service.
type quizPage struct {
	predictions.QuizView
	Rated      bool
	Chart      *quizChart
	ChartNotes []string
	Cards      []quizCard
	Keys       []quizKeyView
}

func (s server) quizRate(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "다른 사이트에서 평가를 제출할 수 없습니다.", http.StatusForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "평가 양식을 읽을 수 없습니다.", http.StatusBadRequest)
		return
	}
	clarity, _ := strconv.Atoi(r.PostForm.Get("clarity"))
	usefulness, _ := strconv.Atoi(r.PostForm.Get("usefulness"))
	identity, _ := auth.IdentityFrom(r.Context())
	rating := predictions.QuizRating{
		QuestionID: id, Rater: predictions.QuizOperatorRaterKey(identity.Email), Clarity: clarity, Usefulness: usefulness,
		KeyCorrect: r.PostForm.Get("key_correct"), Difficulty: r.PostForm.Get("difficulty"), Note: r.PostForm.Get("note"),
	}
	if err := rating.Validate(); err != nil {
		http.Error(w, "평가 항목을 모두 선택하고 메모를 500자 이내로 입력하세요.", http.StatusBadRequest)
		return
	}
	if _, err := s.quiz.RateQuizQuestion(r.Context(), rating); err != nil {
		if errors.Is(err, predictions.ErrInvalid) {
			http.Error(w, "공개된 문제만 평가할 수 있습니다.", http.StatusConflict)
			return
		}
		http.Error(w, "평가를 저장하지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/quiz/%d?rated=1", id), http.StatusSeeOther)
}

func (s server) quizWriters(w http.ResponseWriter, r *http.Request) {
	today := time.Now().UTC().Truncate(24 * time.Hour)
	query := r.URL.Query()
	from, through := query.Get("from"), query.Get("through")
	if from == "" {
		from = today.AddDate(0, 0, -29).Format(time.DateOnly)
	}
	if through == "" {
		through = today.Format(time.DateOnly)
	}
	start, startErr := time.Parse(time.DateOnly, from)
	end, endErr := time.Parse(time.DateOnly, through)
	f := predictions.QuizWriterFilter{From: start, To: end.AddDate(0, 0, 1)}
	request := query.Get("request_id")
	var requestErr error
	if request != "" {
		var id int64
		id, requestErr = strconv.ParseInt(request, 10, 64)
		f.RequestID = &id
	}
	if startErr != nil || endErr != nil || requestErr != nil || f.Validate() != nil {
		http.Error(w, "기간과 요청 번호를 확인하세요.", http.StatusBadRequest)
		return
	}
	stats, err := s.quiz.QuizWriterStats(r.Context(), f)
	if err != nil {
		http.Error(w, "작성자 통계를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	page := struct {
		From, Through, Request string
		Rows                   []quizWriterRow
	}{From: from, Through: through, Request: request}
	for _, v := range stats {
		page.Rows = append(page.Rows, quizWriterRow{
			QuizWriterStats: v, Solve: quizMetric(v.SolveRate, true), Clarity: quizMetric(v.AverageClarity, false),
			Usefulness: quizMetric(v.AverageUsefulness, false), KeyCorrect: quizMetric(v.KeyCorrectShare, true),
			Duplicates: quizMetric(v.DuplicateShare, true),
		})
	}
	s.render(w, r, "quiz-writers", page, http.StatusOK)
}

type quizWriterRow struct {
	predictions.QuizWriterStats
	Solve, Clarity, Usefulness, KeyCorrect, Duplicates string
}

func quizMetric(v *float64, percent bool) string {
	if v == nil {
		return "—"
	}
	if percent {
		return fmt.Sprintf("%.1f%%", *v*100)
	}
	return fmt.Sprintf("%.2f", *v)
}
