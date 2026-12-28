package board

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// sheetStore is one question in memory. It validates and grades with the
// predictions package's own functions.
type sheetStore struct {
	QuizStore
	detail  predictions.QuizDetail
	reveals int
}

func (s *sheetStore) QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error) {
	d := s.detail
	d.Answers, d.Grades = slices.Clone(d.Answers), slices.Clone(d.Grades)
	return d, nil
}

func (s *sheetStore) ListQuizBoardQuestions(_ context.Context) ([]predictions.QuizSummary, error) {
	seen := map[int]bool{}
	for _, a := range s.detail.Answers {
		seen[a.ItemSeq] = true
	}
	q := s.detail.Question
	summary := predictions.QuizSummary{ID: q.ID, Prompt: q.Prompt, Symbol: q.Symbol, TF: q.TF, CutoffAt: q.CutoffAt, ItemCount: len(s.detail.Items),
		AnsweredItems: len(seen), RevealedAt: s.detail.RevealedAt}
	for _, item := range s.detail.Items {
		var levels predictions.QuizFirstHitLevels
		if len(item.FirstHit) > 0 && json.Unmarshal(item.FirstHit, &levels) == nil {
			levels.Seq = item.Seq
			summary.FirstHitLevels = append(summary.FirstHitLevels, levels)
		}
	}
	return []predictions.QuizSummary{summary}, nil
}

func (s *sheetStore) InsertQuizAnswer(_ context.Context, a predictions.QuizAnswer) (predictions.QuizAnswerRow, error) {
	item := s.detail.Items[a.ItemSeq-1]
	if err := a.Validate(item.Kind); err != nil {
		return predictions.QuizAnswerRow{}, err
	}
	answer, err := predictions.NormalizedQuizAnswer(item.Kind, item.AnswerKey, a.Answer)
	if err != nil {
		return predictions.QuizAnswerRow{}, err
	}
	row := predictions.QuizAnswerRow{ID: int64(len(s.detail.Answers) + 1), QuestionID: a.QuestionID, ItemSeq: a.ItemSeq,
		AnsweredBy: a.AnsweredBy, Answer: answer, CreatedAt: quizUntil, AfterReveal: s.detail.RevealedAt != nil}
	if until := s.detail.Question.AnswerUntil; until != nil {
		row.Late = new(row.CreatedAt.After(*until))
	}
	if a.Rationale != "" {
		row.Rationale = &a.Rationale
	}
	s.detail.Answers = append(s.detail.Answers, row)
	return row, nil
}

func (s *sheetStore) RevealQuizQuestion(context.Context, int64) (predictions.QuizDetail, bool, error) {
	if s.detail.RevealedAt != nil {
		return s.detail, false, nil
	}
	s.reveals++
	at := quizUntil.Add(time.Hour)
	s.detail.RevealedAt = &at
	for _, a := range s.detail.Answers {
		item := s.detail.Items[a.ItemSeq-1]
		result, reason, ok := predictions.GradeQuizAnswer(item.Kind, s.detail.Question.TF, s.detail.Question.Mode, item.AnswerKey, a.Answer)
		if ok {
			s.detail.Grades = append(s.detail.Grades, predictions.QuizGradeRow{AnswerID: a.ID, ItemSeq: a.ItemSeq,
				Grader: predictions.GraderAuto, Result: result, Reason: &reason})
		}
	}
	return s.detail, true, nil
}

type sheet struct {
	t     *testing.T
	store *sheetStore
	h     http.Handler
}

func newSheet(t *testing.T) *sheet {
	t.Helper()
	store := &sheetStore{detail: quizAllKinds()}
	// The stored form of the plan key: normalization fills the tolerances.
	store.detail.Items[2].AnswerKey = json.RawMessage(`{"entry":"100","stop":"95","tp1":"110","decision":"enter","tolerance_pct":{"entry":"0.5","stop":"0.5","tp1":"0.5"}}`)
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	return &sheet{t, store, h}
}

var quizOperator = auth.Identity{Email: "operator@example.com"}

func (s *sheet) do(method, path, body, origin string, identity *auth.Identity) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "https://board.example"+path, strings.NewReader(body))
	if identity != nil {
		r = r.WithContext(auth.WithIdentity(r.Context(), *identity))
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	return w
}

func (s *sheet) page(path string) string {
	s.t.Helper()
	w := s.do("GET", path, "", "", &quizOperator)
	if w.Code != http.StatusOK {
		s.t.Fatalf("GET %s = %d %s", path, w.Code, w.Body.String())
	}
	return html.UnescapeString(w.Body.String())
}

type quizSaveReply struct {
	Saved   bool   `json:"saved"`
	Message string `json:"message"`
}

func (s *sheet) save(form string) (int, quizSaveReply) {
	s.t.Helper()
	w := s.do("POST", "/quiz/9/answer", form, "https://board.example", &quizOperator)
	var out quizSaveReply
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		s.t.Fatalf("save %q = %d %s", form, w.Code, w.Body.String())
	}
	return w.Code, out
}

func (s *sheet) stored() predictions.QuizAnswerRow {
	s.t.Helper()
	if len(s.store.detail.Answers) == 0 {
		s.t.Fatal("nothing stored")
	}
	return s.store.detail.Answers[len(s.store.detail.Answers)-1]
}

var quizBar = strconv.FormatInt(quizCutoff.Add(-30*time.Hour).Unix(), 10)

// Every kind's form, as a phone user fills it, and what is stored of it.
var quizSheetAnswers = []struct{ form, stored string }{
	{"item=1&concept=order_block&bar=" + quizBar + "&bar_price=111.111&rationale=+아래+꼬리+",
		`{"concept":"order_block","anchors":[{"bar_open_at":"2026-05-19T06:00:00Z","price":"111.111"}]}`},
	{"item=2&price=92,222", `{"field":"stop","price":"92222"}`},
	{"item=2&price=92,222.5", `{"field":"stop","price":"92222.5"}`},
	{"item=3&entry=100&stop=95&tp1=110&tp2=&decision=enter", `{"entry":"100","stop":"95","tp1":"110","decision":"enter"}`},
	{"item=4&value=false", `{"value":false}`},
	{"item=5&correct=2&correct=0", `{"correct":[0,2]}`},
	{"item=6&text=거래량이+줄었다", `{"text":"거래량이 줄었다"}`},
	{"item=7&direction=down&first_hit=stop", `{"direction":"down","first_hit":"stop"}`},
}

func TestQuizBoardSavesEveryKind(t *testing.T) {
	s := newSheet(t)
	for _, c := range quizSheetAnswers {
		code, reply := s.save(c.form)
		if code != http.StatusOK || !reply.Saved || !strings.HasPrefix(reply.Message, "저장됨 ") {
			t.Fatalf("save %q = %d %+v", c.form, code, reply)
		}
		row := s.stored()
		if string(row.Answer) != c.stored || row.AnsweredBy != predictions.AnsweredByOperator || row.QuestionID != 9 {
			t.Errorf("%q stored %s by %s", c.form, row.Answer, row.AnsweredBy)
		}
		if (row.ItemSeq == 1) != (row.Rationale != nil) || (row.ItemSeq == 1 && *row.Rationale != "아래 꼬리") {
			t.Errorf("%q rationale = %v", c.form, row.Rationale)
		}
	}
	// A key that asks for R gets the one the page shows, from the typed prices.
	s.store.detail.Items[2].AnswerKey = json.RawMessage(`{"entry":"100","stop":"95","tp1":"110","r":"2","decision":"enter","tolerance_pct":{"entry":"0.5","stop":"0.5","tp1":"0.5"}}`)
	if code, _ := s.save("item=3&entry=100&stop=96&tp1=110&decision=wait"); code != 200 || string(s.stored().Answer) != `{"entry":"100","stop":"96","tp1":"110","r":"2.5","decision":"wait"}` {
		t.Errorf("plan with r = %d %s", code, s.stored().Answer)
	}
	// No R can be read from these: the answer is stored without one.
	for _, form := range []string{"item=3&decision=pass", "item=3&entry=100&stop=100&tp1=110&decision=pass"} {
		if code, _ := s.save(form); code != 200 || strings.Contains(string(s.stored().Answer), `"r"`) {
			t.Errorf("%s = %d %s", form, code, s.stored().Answer)
		}
	}

	// The page shows what is stored, for each kind.
	body := s.page("/quiz/9")
	barTime := quizBarTime(time.Unix(quizCutoff.Add(-30*time.Hour).Unix(), 0))
	for _, want := range []string{
		`data-value="order_block"`, `name="bar" value="` + quizBar + `"`, `value="111.111"`,
		`aria-label="` + barTime + ` 가격"`, `<p class="quiz-limit muted" role="status" hidden></p>`, ">아래 꼬리</textarea>",
		`name="price" inputmode="decimal" value="92222.5"`, `name="decision" value="pass" checked`, `name="value" value="false" checked`,
		`name="correct" value="0" checked`, `name="correct" value="2" checked`, "3번 공개 보기 다", ">거래량이 줄었다</textarea>",
		`name="direction" value="down" checked`, `name="first_hit" value="stop" checked`, `data-kind="free" data-seq="6" data-saved`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("sheet lacks %q", want)
		}
	}
	if strings.Contains(body, `name="correct" value="1" checked`) {
		t.Error("an unpicked option is checked")
	}
}

func TestQuizBoardRefusesBadAnswers(t *testing.T) {
	s := newSheet(t)
	for _, form := range []string{
		"item=1&concept=order_block", "item=1&concept=&rationale=x", "item=1&concept=fvg&rationale=x&bar=nine&bar_price=",
		"item=1&concept=fvg&rationale=x&bar=" + quizBar, "item=2&price=", "item=2&price=1e9", "item=3&entry=100",
		"item=3&entry=1e999999999&decision=enter", "item=4", "item=4&value=maybe", "item=5", "item=5&correct=7",
		"item=6&text=+", "item=7&direction=sideways",
	} {
		code, reply := s.save(form)
		if code != http.StatusBadRequest || reply.Saved || !regexp.MustCompile(`\p{Hangul}`).MatchString(reply.Message) {
			t.Errorf("save %q = %d %+v", form, code, reply)
		}
	}
	if code, reply := s.save("item=8&value=true"); code != http.StatusNotFound || reply.Saved {
		t.Errorf("unknown item = %d %+v", code, reply)
	}
	if n := len(s.store.detail.Answers); n != 0 {
		t.Errorf("%d refused answers were stored", n)
	}
}

func TestQuizBoardReanswerShowsTheLatestAndListsStatus(t *testing.T) {
	s := newSheet(t)
	if body := s.page("/quiz"); !strings.Contains(body, "<strong>답하지 않음</strong>") {
		t.Fatalf("open list = %s", body)
	}
	for _, form := range []string{"item=4&value=true", "item=4&value=false"} {
		if code, _ := s.save(form); code != 200 {
			t.Fatalf("%s refused", form)
		}
	}
	// Answers are appended as quiz_answer_record appends them; the last counts.
	body := s.page("/quiz/9")
	if len(s.store.detail.Answers) != 2 || !strings.Contains(body, `value="false" checked`) || strings.Contains(body, `value="true" checked`) {
		t.Errorf("after a second answer: %d rows, %s", len(s.store.detail.Answers), body)
	}
	if body := s.page("/quiz"); !strings.Contains(body, "<strong>답함(1/7문항)</strong>") {
		t.Errorf("answered list = %s", body)
	}
}

func TestQuizBoardShowsFirstHitPricesBeforeReveal(t *testing.T) {
	s := newSheet(t)
	page := s.page("/quiz/9")
	prices := "판정 가격: 진입 101.5 · 손절 103 · 목표 97"
	if !strings.Contains(page, prices) {
		t.Fatalf("answer page lacks declared prices: %s", page)
	}
	for _, secret := range []string{`"answer_key"`, `"direction":"down"`, `"first_hit":"stop"`, `"first_hit":"target"`, `"first_hit":"none"`} {
		if strings.Contains(page, secret) {
			t.Errorf("unrevealed page exposes %s", secret)
		}
	}
	list := s.page("/quiz")
	if !strings.Contains(quizListText(list), prices) {
		t.Errorf("quiz list lacks declared prices: %s", list)
	}
}

func TestQuizBoardRevealsAndShowsAnswersWithGrades(t *testing.T) {
	s := newSheet(t)
	for _, form := range []string{
		"item=2&price=92.222", "item=3&entry=100&stop=90&tp1=110&decision=enter", "item=4&value=true", "item=4&value=false",
		"item=5&correct=0", "item=6&text=내+서술",
	} {
		if code, _ := s.save(form); code != 200 {
			t.Fatalf("%s refused", form)
		}
	}
	// The button asks first, in Korean, and only the confirmation's post reveals.
	if body := s.page("/quiz/9"); !strings.Contains(body, `action="/quiz/9/reveal"`) || !strings.Contains(body, "공개하기") {
		t.Fatalf("no reveal button: %s", body)
	}
	w := s.do("GET", "/quiz/9/reveal", "", "", &quizOperator)
	confirm := html.UnescapeString(w.Body.String())
	for _, want := range []string{"공개하면 답을 더 이상 바꿀 수 없습니다. 공개할까요?", `<form method="post" action="/quiz/9/reveal"`,
		"1번 · 찾기 — 답 없음", "2번 · 가격 — 답 저장됨", "7번 문항(결과 예상)에는 저장된 예상이 없습니다."} {
		if !strings.Contains(confirm, want) {
			t.Errorf("confirmation lacks %q: %s", want, confirm)
		}
	}
	// A no-referrer page would post "Origin: null".
	if w.Header().Get("Referrer-Policy") != "same-origin" || s.store.reveals != 0 {
		t.Fatalf("confirmation: policy %q, reveals %d", w.Header().Get("Referrer-Policy"), s.store.reveals)
	}
	if w := s.do("POST", "/quiz/9/reveal", "", "https://board.example", &quizOperator); w.Code != 303 || w.Header().Get("Location") != "/quiz/9" || s.store.reveals != 1 {
		t.Fatalf("reveal = %d %s, reveals %d", w.Code, w.Header().Get("Location"), s.store.reveals)
	}

	body := s.page("/quiz/9")
	items := strings.Split(body, `<div class="quiz-compare">`)
	if len(items) != 8 || strings.Contains(body, "quiz-answer.js") || strings.Contains(body, `action="/quiz/9/answer"`) {
		t.Fatalf("revealed page has %d items or still takes answers: %s", len(items)-1, body)
	}
	for seq, wants := range map[int][]string{
		1: {"<h3>정답</h3>", "<h3>내 답</h3>", "답하지 않았습니다."},
		2: {`<dl class="quiz-mine"><dt>손절가</dt><dd>92.222</dd></dl>`, "채점: 맞음", "자동 채점"},
		3: {"<dt>손절</dt><dd>90</dd>", "채점: 부분 정답", "어긋난 항목: stop"},
		4: {`<dl class="quiz-mine"><dt>답</dt><dd>아니요</dd></dl>`, "채점: 맞음"},
		5: {"<dt>고른 1번</dt><dd>공개 보기 가</dd>", "채점: 틀림"},
		6: {"<dt>서술</dt><dd>내 서술</dd>", "채점: 채점 안 됨"},
	} {
		for _, want := range wants {
			if !strings.Contains(items[seq], want) {
				t.Errorf("item %d lacks %q: %s", seq, want, items[seq])
			}
		}
	}
	if list := s.page("/quiz?tab=revealed"); !strings.Contains(list, `<strong>공개됨 · <span class="quiz-list-right quiz-list-ok">맞음 2/7</span> · 답 없음 2</strong>`) {
		t.Errorf("revealed list = %s", list)
	}

	// Answers cannot change afterwards, and a second reveal changes nothing.
	if code, reply := s.save("item=4&value=true"); code != http.StatusConflict || reply.Saved || len(s.store.detail.Answers) != 6 {
		t.Errorf("save after the reveal = %d %+v, %d rows", code, reply, len(s.store.detail.Answers))
	}
	if w := s.do("POST", "/quiz/9/reveal", "", "https://board.example", &quizOperator); w.Code != 303 || s.store.reveals != 1 {
		t.Errorf("second reveal = %d, reveals %d", w.Code, s.store.reveals)
	}
	if w := s.do("GET", "/quiz/9/reveal", "", "", &quizOperator); w.Code != 303 {
		t.Errorf("confirmation of a revealed question = %d", w.Code)
	}
}

func TestQuizBoardAnswerAndRevealNeedTheOperator(t *testing.T) {
	s := newSheet(t)
	const origin = "https://board.example"
	for name, c := range map[string]struct {
		identity *auth.Identity
		origin   string
	}{
		"no identity":   {nil, origin},
		"service":       {&auth.Identity{Service: "reader"}, origin},
		"service+email": {&auth.Identity{Email: "operator@example.com", Service: "reader"}, origin},
		"no origin":     {&quizOperator, ""},
		"other site":    {&quizOperator, "https://elsewhere.example"},
		"null origin":   {&quizOperator, "null"},
	} {
		for _, path := range []string{"/quiz/9/answer", "/quiz/9/reveal"} {
			if w := s.do("POST", path, "item=4&value=true", c.origin, c.identity); w.Code != http.StatusForbidden {
				t.Errorf("%s %s = %d", name, path, w.Code)
			}
		}
	}
	if len(s.store.detail.Answers) != 0 || s.store.reveals != 0 {
		t.Errorf("a refused write stored %d answers and %d reveals", len(s.store.detail.Answers), s.store.reveals)
	}
}

// Desired 6: with answers saved, nothing from a key reaches the sheet, the
// confirmation or a save's reply.
func TestQuizAnswerSheetHoldsNothingFromTheKeys(t *testing.T) {
	s := newSheet(t)
	var seen []string
	for _, c := range quizSheetAnswers {
		_, reply := s.save(strings.Replace(c.form, "111.111", "55", 1))
		seen = append(seen, reply.Message)
	}
	_, reply := s.save("item=2&price=x")
	_, main, _ := strings.Cut(s.page("/quiz/9"), "<main>")
	seen = append(seen, reply.Message, main, s.page("/quiz/9/reveal"))
	for _, text := range seen {
		for _, secret := range []string{"secret", "111.111", "custom_idea", "answer_key", "price_high", "모범", "quiz-grade", "quiz-key"} {
			if strings.Contains(text, secret) {
				t.Errorf("unrevealed answer sheet holds %q: %s", secret, text)
			}
		}
	}
	// Which option is right changes nothing on the page.
	a, b := newSheet(t), newSheet(t)
	b.store.detail.Items[4].AnswerKey = json.RawMessage(`{"options":["공개 보기 가","공개 보기 나","공개 보기 다"],"correct":[0,2]}`)
	if a.page("/quiz/9") != b.page("/quiz/9") {
		t.Error("the unrevealed page depends on the correct indexes")
	}
}

func TestQuizAnswerConceptsMatchBoard(t *testing.T) {
	// The script's concept names are the board's.
	script, err := os.ReadFile("assets/quiz-answer.js")
	if err != nil {
		t.Fatal(err)
	}
	match := regexp.MustCompile(`(?s)const CONCEPTS = (\{.*?\});`).FindSubmatch(script)
	var names map[string]string
	if match == nil || json.Unmarshal(match[1], &names) != nil || !maps.Equal(names, quizConceptText) {
		t.Errorf("quiz-answer.js concepts differ from quizConceptText: %v", names)
	}
}

func TestQuizPlanRewards(t *testing.T) {
	raw, err := os.ReadFile("testdata/quiz-plan.json")
	if err != nil {
		t.Fatal(err)
	}
	var cases []struct {
		Name, Entry, Stop, TP1, TP2, First, Second, Warning string
	}
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Name, func(t *testing.T) {
			key := quizPlanKey{Entry: c.Entry, Stop: c.Stop, TP1: c.TP1, TP2: c.TP2}
			if first, second, warning := key.rewards(); first != c.First || second != c.Second || warning != c.Warning {
				t.Fatalf("rewards = %q, %q, %q; want %q, %q, %q", first, second, warning, c.First, c.Second, c.Warning)
			}
			key.R = "7.5"
			if got := key.reward(); got != key.R {
				t.Fatalf("stated reward = %q, want %q", got, key.R)
			}
		})
	}
}

func TestQuizWrongSidePlanSavesWithoutReward(t *testing.T) {
	s := newSheet(t)
	s.store.detail.Items[2].AnswerKey = json.RawMessage(`{"entry":"100","stop":"95","tp1":"110","r":"2","decision":"enter"}`)
	code, reply := s.save("item=3&entry=100&stop=95&tp1=90&decision=enter")
	if code != http.StatusOK || !reply.Saved || strings.Contains(string(s.stored().Answer), `"r":`) {
		t.Fatalf("save = %d %+v; answers = %+v", code, reply, s.store.detail.Answers)
	}
}

func TestQuizQuestionState(t *testing.T) {
	s := newSheet(t)
	item := &s.store.detail.Items[3]
	item.AnswerKey = json.RawMessage(`{"value":true,"secret":"key_secret"}`)
	item.Explanation = "explanation_secret"
	item.Evidence = json.RawMessage(`{"secret":"evidence_secret"}`)
	read := func(identity *auth.Identity) *httptest.ResponseRecorder {
		return s.do("GET", "/quiz/9/state", "", "", identity)
	}
	if state, page := read(nil), s.do("GET", "/quiz/9", "", "", nil); state.Code != http.StatusForbidden || state.Code != page.Code {
		t.Fatalf("anonymous status = %d, page %d", state.Code, page.Code)
	}
	check := func(revealed, saved bool) {
		t.Helper()
		w := read(&quizOperator)
		var state quizQuestionState
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" || json.Unmarshal(w.Body.Bytes(), &state) != nil {
			t.Fatalf("state = %d %v %s", w.Code, w.Header(), w.Body)
		}
		if state.Revealed != revealed || len(state.Items) != 7 || state.Items[3].Seq != 4 || (state.Items[3].Missing == "") != saved {
			t.Fatalf("unexpected state: %+v", state)
		}
		for _, secret := range []string{"key_secret", "explanation_secret", "evidence_secret", "grade_secret"} {
			if strings.Contains(w.Body.String(), secret) {
				t.Errorf("state contains %q", secret)
			}
		}
	}
	check(false, false)
	if code, reply := s.save("item=4&value=true"); code != http.StatusOK || !reply.Saved {
		t.Fatalf("other tab save = %d %+v", code, reply)
	}
	grade := "grade_secret"
	s.store.detail.Grades = append(s.store.detail.Grades, predictions.QuizGradeRow{ItemSeq: 4, AnswerID: s.stored().ID, Reason: &grade})
	check(false, true)
	s.store.detail.RevealedAt = &quizUntil
	check(true, true)
}

func TestQuizPageShowsNormalizedPlanTolerances(t *testing.T) {
	const title = "<dt>자동 채점 허용 오차</dt>"
	for _, tc := range []struct{ name, tolerance, want string }{
		{"omitted uses default", "", "<dd>±0.5%</dd>"},
		{"empty uses default", `,"tolerance_pct":{}`, "<dd>±0.5%</dd>"},
		{"same for all prices", `,"tolerance_pct":{"entry":"1","stop":"1","tp1":"1","tp2":"1"}`, "<dd>±1%</dd>"},
		{"omitted prices use default", `,"tolerance_pct":{"stop":"2"}`, "<dd>진입가 ±0.5% · 손절가 ±2% · 1차 목표 ±0.5% · 2차 목표 ±0.5%</dd>"},
		{"different per price", `,"tolerance_pct":{"entry":"0.5","stop":"2","tp1":"0.5","tp2":"1"}`, "<dd>진입가 ±0.5% · 손절가 ±2% · 1차 목표 ±0.5% · 2차 목표 ±1%</dd>"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := revealed(quizAllKinds())
			q, err := (predictions.QuizQuestion{
				Author: "claude", Symbol: detail.Question.Symbol, TF: detail.Question.TF,
				Mode: detail.Question.Mode, CutoffAt: detail.Question.CutoffAt, OutcomeUntil: detail.Question.OutcomeUntil,
				Prompt: detail.Question.Prompt, Items: []predictions.QuizItem{{
					Concept: detail.Items[2].Concept, Kind: predictions.QuizPlan, Explanation: detail.Items[2].Explanation,
					Evidence:  detail.Items[2].Evidence,
					AnswerKey: json.RawMessage(`{"entry":"100","stop":"95","tp1":"110","tp2":"120","decision":"enter"` + tc.tolerance + "}"),
				}},
			}).Normalized()
			if err != nil {
				t.Fatal(err)
			}
			detail.Items[2].AnswerKey = q.Items[0].AnswerKey
			body := quizPageBody(t, detail, nil)
			if !strings.Contains(body, title+tc.want) {
				t.Errorf("answer key lacks %s", title+tc.want)
			}
		})
	}
}

func TestQuizDeadlinePage(t *testing.T) {
	s := newSheet(t)
	d := &s.store.detail
	until := quizUntil.Add(-time.Minute)
	d.Question.AnswerUntil = &until
	old := nowFunc
	defer func() { nowFunc = old }()
	nowFunc = func() time.Time { return until.Add(-30 * time.Second) }
	body := s.page("/quiz/9")
	requireText(t, body, "1분 미만 남음", `id="quiz-deadline"`, `action="/quiz/9/answer"`)
	if strings.Contains(body, "기한이 지났습니다") {
		t.Fatal("premature expiry")
	}
	d.Answers = []predictions.QuizAnswerRow{{ID: 1, ItemSeq: 2, CreatedAt: until, Answer: json.RawMessage(`{"field":"stop","price":"92.222"}`)}}
	nowFunc = func() time.Time { return quizUntil }
	if code, reply := s.save("item=2&price=91.111"); code != 200 || !reply.Saved || !strings.Contains(reply.Message, "연습(늦음)") || !strings.Contains(reply.Message, "92.222") {
		t.Fatal(code, reply)
	}
	body = s.page("/quiz/9")
	requireText(t, body, "기한이 지났습니다. 지금 답하면 연습으로 저장되고 성적에는 들어가지 않습니다.", "연습(늦음)", "성적에 반영할 답", "92.222", "91.111", `action="/quiz/9/answer"`)
	for _, secret := range []string{"secret", "111.111", "custom_idea", "answer_key", "lecture_tags", "evidence", "source_ref", "quiz-grade", "quiz-key"} {
		if strings.Contains(body, secret) {
			t.Errorf("leak %s", secret)
		}
	}
	if _, _, err := s.store.RevealQuizQuestion(t.Context(), 9); err != nil {
		t.Fatal(err)
	}
	requireText(t, s.page("/quiz/9"), "92.222", "91.111", "연습(늦음) · 채점: 틀림")
}

func TestQuizScoredAnswer(t *testing.T) {
	until := quizUntil
	in := predictions.QuizAnswerRow{ID: 1, ItemSeq: 1, CreatedAt: until.Add(-time.Minute)}
	exact := predictions.QuizAnswerRow{ID: 2, ItemSeq: 1, CreatedAt: until}
	late := predictions.QuizAnswerRow{ID: 3, ItemSeq: 1, CreatedAt: until.Add(time.Microsecond)}
	after := predictions.QuizAnswerRow{ID: 4, ItemSeq: 1, CreatedAt: until.Add(time.Hour), AfterReveal: true}
	for _, tc := range []struct {
		name     string
		deadline *time.Time
		answers  []predictions.QuizAnswerRow
		want     int64
	}{
		{"in time", &until, []predictions.QuizAnswerRow{in}, 1},
		{"practice after right", &until, []predictions.QuizAnswerRow{in, late}, 1},
		{"only practice", &until, []predictions.QuizAnswerRow{late}, 0},
		{"exact", &until, []predictions.QuizAnswerRow{in, exact}, 2},
		{"no deadline", nil, []predictions.QuizAnswerRow{in, late}, 3},
		{"after reveal", nil, []predictions.QuizAnswerRow{in, after}, 1},
		{"practice after reveal", &until, []predictions.QuizAnswerRow{after}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			detail := predictions.QuizDetail{Question: predictions.QuizQuestionRow{AnswerUntil: tc.deadline}, RevealedAt: new(until.Add(time.Second)), Items: []predictions.QuizItemRow{{Seq: 1}}, Answers: tc.answers,
				Grades: []predictions.QuizGradeRow{{AnswerID: 1, Result: predictions.ResultCorrect}, {AnswerID: 2, Result: predictions.ResultCorrect}, {AnswerID: 3, Result: predictions.ResultIncorrect}}}
			items := detail.View().Items
			a, ok := quizScoredAnswer(items[0])
			if a.ID != tc.want || ok != (tc.want != 0) {
				t.Fatalf("scored %d, %v", a.ID, ok)
			}
			correct, missing := 0, 0
			mark := "none"
			if tc.want == 1 || tc.want == 2 {
				correct = 1
				mark = predictions.ResultCorrect
			}
			if tc.want == 3 {
				mark = predictions.ResultIncorrect
			}
			if tc.want == 0 {
				missing = 1
			}
			// The drill query projects the scored answer into these flags.
			// Seed one preceding correct step to catch a practice miss ending the streak.
			if tc.deadline != nil {
				previous := drillQ(1, "order_block", predictions.QuizDrillShape, "c")
				current := predictions.QuizDrillQuestion{
					ID: 2, Concept: previous.Concept, Step: predictions.QuizDrillStop, Items: 1, Revealed: true,
					Answered: ok, Graded: ok, Correct: ok && a.Result == predictions.ResultCorrect,
				}
				tally := tallyQuizDrill(previous.Concept, []predictions.QuizDrillQuestion{current, previous})
				if tally.streak != 1+correct || tally.answered != 1+correct || (quizDrillQuestionRow(current).Mark == "correct") != (correct == 1) {
					t.Fatalf("practice affected drill: %+v", tally)
				}
			}
			score := quizListScore(items)
			if score.Correct != correct || score.Missing != missing || quizMarkOf(items[0]).Class != mark {
				t.Fatalf("score %+v mark %+v", score, quizMarkOf(items[0]))
			}
			if !strings.Contains(quizScore(items), fmt.Sprintf("맞음 %d/1", correct)) || !strings.Contains(quizSummaryText(items), fmt.Sprintf("맞음 %d ·", correct)) {
				t.Fatal(quizScore(items), quizSummaryText(items))
			}
			if tc.deadline != nil && (strings.Contains(quizSummaryText(items), "틀림 1") || strings.Contains(quizScore(items), "틀림 1")) {
				t.Fatal("practice counted")
			}
		})
	}
}
