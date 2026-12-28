package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type QuizStore interface {
	ListQuizBoardQuestions(context.Context) ([]predictions.QuizSummary, error)
	QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error)
	RateQuizQuestion(context.Context, predictions.QuizRating) (int64, error)
	InsertQuizAnswer(context.Context, predictions.QuizAnswer) (predictions.QuizAnswerRow, error)
	RevealQuizQuestion(context.Context, int64) (predictions.QuizDetail, bool, error)
	QuizWriterStats(context.Context, predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error)
}

func WithQuiz(store QuizStore) Option {
	return func(s *server) { s.quiz = store }
}

// QuizRevealer reveals one question, as predictions.Store.RevealQuizQuestion
// does.
type QuizRevealer func(context.Context, int64) (predictions.QuizDetail, bool, error)

// WithQuizReveal makes the reveal button call reveal, which the board process
// binds to quiz_reveal's path so first_hit parts are decided from stored bars.
// Without it the store is called directly, and a question that needs those bars
// is refused before anything is written.
func WithQuizReveal(reveal QuizRevealer) Option {
	return func(s *server) { s.quizReveal = reveal }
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
	route("GET /quiz/open", "quiz.open", quizOpen)
	route("GET /quiz/drill", "quiz.drill", s.quizDrill)
	route("GET /quiz/writers", "quiz.writers", s.quizWriters)
	route("GET /quiz/{id}", "quiz.detail", s.quizDetail)
	route("GET /quiz/{id}/chart", "quiz.chart", s.quizChartData)
	route("GET /quiz/{id}/layers", "quiz.layers", s.quizLayersData)
	route("POST /quiz/{id}/rate", "quiz.rate", s.quizRate)
	route("POST /quiz/{id}/answer", "quiz.answer", s.quizAnswer)
	route("GET /quiz/{id}/reveal", "quiz.reveal.confirm", s.quizRevealConfirm)
	route("POST /quiz/{id}/reveal", "quiz.reveal", s.quizRevealAct)
	route("GET /quiz/{id}/state", "quiz.state", s.quizState)
}

func (s server) quizDetail(w http.ResponseWriter, r *http.Request) {
	detail, ok := s.quizQuestion(w, r)
	if !ok {
		return
	}
	// The page's forms post back, and a no-referrer page sends "Origin: null".
	w.Header().Set("Referrer-Policy", "same-origin")
	view := detail.View()
	page := quizPage{QuizView: view, Rated: r.URL.Query().Get("rated") == "1" && detail.RevealedAt != nil,
		TFText: quizText(quizTFText, view.TF), Cutoff: quizBarTime(view.CutoffAt)}
	if view.AnswerUntil != nil {
		now := nowFunc()
		page.Deadline = quizDeadlineText(*view.AnswerUntil, now)
		if view.RevealedAt != nil {
			page.Deadline = quizBarTime(*view.AnswerUntil)
		}
		page.ServerMillis = now.UnixMilli()
	}
	if quizStockDaily(view) {
		page.StockDaily = true
		if s.quizStockReader() == nil {
			page.ChartUnavailable = quizChartNoSource
		}
	} else if s.quizBars == nil {
		page.ChartUnavailable = quizChartNoSource
	} else if _, _, ok := quizChartRoute(view); !ok {
		page.ChartUnavailable = quizChartUnserved
	}
	if view.RevealedAt != nil {
		page.Keys, page.Summary = quizKeys(view), quizSummaryText(view.Items)
	} else {
		page.FirstHitAtReveal = detail.Question.QuizFirstHitReadsBars()
		page.Forms = quizForms(view.Items)
		page.PriceUnit = quizPriceUnit(view.Symbol)
		page.Sheet = quizSteps(page.Forms)
		page.Pending = quizPending(view)
		// Without the list the page is shown with no set links.
		if key := detail.Question.RoundKey; view.Archive == nil && key != nil && *key != "" {
			if questions, err := s.quiz.ListQuizBoardQuestions(r.Context()); err == nil {
				page.Set = quizSetNavOf(questions, view.ID)
			}
		}
	}
	s.render(w, r, "quiz-detail", page, http.StatusOK)
}

// quizChartData reads the chart of one question apart from its page, which
// draws without it (hk 10243): stored bars, or with fill=1 the missing ones too.
// revealed names the state the page was drawn for. When the question's differs,
// nothing of the chart is answered.
func (s server) quizChartData(w http.ResponseWriter, r *http.Request) {
	detail, ok := s.quizQuestion(w, r)
	if !ok {
		return
	}
	view := detail.View()
	if !quizStateNamed(w, r, view.RevealedAt != nil) {
		return
	}
	reply := s.quizChartFor(r.Context(), view, nowFunc(), r.URL.Query().Get("fill") == "1")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(reply)
}

// quizStateNamed reports whether revealed names the question's state, and
// answers 409 when it does not: the page was drawn for another one.
func quizStateNamed(w http.ResponseWriter, r *http.Request, revealed bool) bool {
	drawn := "0"
	if revealed {
		drawn = "1"
	}
	if r.URL.Query().Get("revealed") != drawn {
		http.Error(w, "문제의 공개 상태가 바뀌었습니다. 화면을 새로 고치세요.", http.StatusConflict)
		return false
	}
	return true
}

type quizItemState struct {
	Seq     int    `json:"seq"`
	Missing string `json:"missing"`
}

type quizQuestionState struct {
	Revealed bool            `json:"revealed"`
	Items    []quizItemState `json:"items"`
}

func (s server) quizState(w http.ResponseWriter, r *http.Request) {
	detail, ok := s.quizQuestion(w, r)
	if !ok {
		return
	}
	view := detail.View()
	state := quizQuestionState{Revealed: view.RevealedAt != nil, Items: make([]quizItemState, 0, len(view.Items))}
	for _, item := range view.Items {
		state.Items = append(state.Items, quizItemState{item.Seq, quizMissing(item)})
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(state)
}

// quizQuestion reads the question the path names, or answers why it cannot.
func (s server) quizQuestion(w http.ResponseWriter, r *http.Request) (predictions.QuizDetail, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return predictions.QuizDetail{}, false
	}
	detail, err := s.quiz.QuizQuestionByID(r.Context(), id)
	if errors.Is(err, predictions.ErrQuizNotFound) {
		http.NotFound(w, r)
		return predictions.QuizDetail{}, false
	}
	if err != nil {
		http.Error(w, "문제를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return predictions.QuizDetail{}, false
	}
	return detail, true
}

// quizPage is one question's page, all of it built from QuizView, the only form
// of a question that leaves the service.
type quizPage struct {
	predictions.QuizView
	Deadline         string
	ServerMillis     int64
	Rated            bool
	FirstHitAtReveal bool
	PriceUnit        string
	StockDaily       bool
	ChartUnavailable string
	TFText, Cutoff   string         // the head's timeframe and KST cutoff
	Keys             []quizKeyView  // after the reveal
	Summary          string         // after the reveal: the grade counts
	Forms            []quizForm     // before the reveal
	Sheet            quizSheetState // before the reveal
	Set              quizSetNav     // before the reveal
	Pending          string         // before the reveal: quizPending
}

// quizPending is the KST time after which a live question is graded, while its
// outcome is not yet known; "" otherwise.
func quizPending(view predictions.QuizView) string {
	if view.Mode != predictions.QuizLive || !view.OutcomeUntil.After(nowFunc()) {
		return ""
	}
	return quizBarTime(view.OutcomeUntil)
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
	today := nowFunc().UTC().Truncate(24 * time.Hour)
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
