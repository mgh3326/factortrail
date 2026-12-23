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
	"golang.org/x/sync/errgroup"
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
	route("GET /quiz/drill", "quiz.drill", s.quizDrill)
	route("GET /quiz/writers", "quiz.writers", s.quizWriters)
	route("GET /quiz/{id}", "quiz.detail", s.quizDetail)
	route("GET /quiz/{id}/chart", "quiz.chart", s.quizChartData)
	route("POST /quiz/{id}/rate", "quiz.rate", s.quizRate)
	route("POST /quiz/{id}/answer", "quiz.answer", s.quizAnswer)
	route("GET /quiz/{id}/reveal", "quiz.reveal.confirm", s.quizRevealConfirm)
	route("POST /quiz/{id}/reveal", "quiz.reveal", s.quizRevealAct)
	route("GET /quiz/{id}/state", "quiz.state", s.quizState)
}

// quizListReads bounds the question reads the list makes at once for scores.
const quizListReads = 4

type quizListRow struct {
	ID                             int64
	Prompt, Symbol, Author, Status string
	FirstHitPrices                 []string
	ArchiveReason                  string
	ReplacedBy                     *int64
}

type quizTab struct {
	Key, Label, URL, Empty string
	Count                  int
}

type quizListPage struct {
	Tabs     []quizTab
	Selected quizTab
	Rows     []quizListRow
}

var quizArchiveReasons = map[string]string{
	"repeat":           "반복",
	"replaced":         "새 문제로 바뀜",
	"outdated":         "오래됨",
	"operator_request": "요청으로 정리",
}

func (s server) quizList(w http.ResponseWriter, r *http.Request) {
	tabs := []quizTab{
		{Key: "open", Label: "풀 문제", URL: "/quiz", Empty: "풀 문제가 없습니다."},
		{Key: "revealed", Label: "푼 문제", URL: "/quiz?tab=revealed", Empty: "푼 문제가 없습니다."},
		{Key: "archived", Label: "보관함", URL: "/quiz?tab=archived", Empty: "보관한 문제가 없습니다."},
	}
	selected := 0
	if tab := r.URL.Query(); tab.Has("tab") {
		switch tab.Get("tab") {
		case "revealed":
			selected = 1
		case "archived":
			selected = 2
		default:
			http.Error(w, "알 수 없는 문제 목록입니다.", http.StatusBadRequest)
			return
		}
	}
	questions, err := s.quiz.ListQuizBoardQuestions(r.Context())
	if err != nil {
		http.Error(w, "문제 목록을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	var visible []predictions.QuizSummary
	for _, q := range questions {
		tab := 0
		switch {
		case q.Archive != nil:
			tab = 2
		case q.RevealedAt != nil:
			tab = 1
		}
		tabs[tab].Count++
		if tab == selected {
			visible = append(visible, q)
		}
	}
	rows := make([]quizListRow, len(visible))
	var group errgroup.Group
	group.SetLimit(quizListReads)
	for i, q := range visible {
		rows[i] = quizListRow{ID: q.ID, Prompt: q.Prompt, Symbol: q.Symbol, Author: q.Author, Status: "답하지 않음"}
		if q.Archive != nil {
			rows[i].ArchiveReason = quizArchiveReasons[q.Archive.Reason]
			rows[i].ReplacedBy = q.Archive.ReplacedBy
		}
		for _, levels := range q.FirstHitLevels {
			rows[i].FirstHitPrices = append(rows[i].FirstHitPrices, "진입 "+quizPrice(levels.Entry)+" · 손절 "+quizPrice(levels.Stop)+" · 목표 "+quizPrice(levels.Target))
		}
		switch {
		case q.RevealedAt != nil:
			group.Go(func() error {
				rows[i].Status = "공개됨 · 점수를 불러오지 못했습니다."
				if detail, err := s.quiz.QuizQuestionByID(r.Context(), q.ID); err == nil {
					rows[i].Status = "공개됨 · " + quizScore(detail.View().Items)
				}
				return nil
			})
		case q.AnsweredItems > 0:
			rows[i].Status = fmt.Sprintf("답함 (%d/%d문항)", q.AnsweredItems, q.ItemCount)
		}
	}
	_ = group.Wait()
	s.render(w, r, "quiz-list", quizListPage{Tabs: tabs, Selected: tabs[selected], Rows: rows}, http.StatusOK)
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
	if s.quizBars == nil {
		page.ChartUnavailable = quizChartNoSource
	} else if _, _, ok := quizChartRoute(view); !ok {
		page.ChartUnavailable = quizChartUnserved
	}
	if view.RevealedAt != nil {
		page.Keys, page.Summary = quizKeys(view), quizSummaryText(view.Items)
	} else {
		page.FirstHitAtReveal = detail.Question.QuizFirstHitReadsBars()
		page.Forms = quizForms(view.Items)
		page.Sheet = quizSteps(page.Forms)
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
	drawn := "0"
	if view.RevealedAt != nil {
		drawn = "1"
	}
	if r.URL.Query().Get("revealed") != drawn {
		http.Error(w, "문제의 공개 상태가 바뀌었습니다. 화면을 새로 고치세요.", http.StatusConflict)
		return
	}
	reply := s.quizChartFor(r.Context(), view, nowFunc(), r.URL.Query().Get("fill") == "1")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(reply)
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
	Rated            bool
	FirstHitAtReveal bool
	ChartUnavailable string
	TFText, Cutoff   string         // the head's timeframe and KST cutoff
	Keys             []quizKeyView  // after the reveal
	Summary          string         // after the reveal: the grade counts
	Forms            []quizForm     // before the reveal
	Sheet            quizSheetState // before the reveal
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
