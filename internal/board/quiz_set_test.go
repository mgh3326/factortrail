package board

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// setStore is several questions in memory, listed as the board's store lists
// them: with the round_key beside the blinded row.
type setStore struct {
	QuizStore
	details []predictions.QuizDetail
}

func (s setStore) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	for _, d := range s.details {
		if d.Question.ID == id {
			return d, nil
		}
	}
	return predictions.QuizDetail{}, predictions.ErrQuizNotFound
}

func (s setStore) ListQuizBoardQuestions(context.Context) ([]predictions.QuizSummary, error) {
	var out []predictions.QuizSummary
	for _, d := range s.details {
		q := d.Question
		answered := map[int]bool{}
		for _, a := range d.Answers {
			answered[a.ItemSeq] = true
		}
		summary := predictions.QuizSummary{ID: q.ID, Prompt: q.Prompt, Symbol: q.Symbol, TF: q.TF, CutoffAt: q.CutoffAt,
			ItemCount: len(d.Items), AnsweredItems: len(answered), RevealedAt: d.RevealedAt, Archive: d.Archive}
		if q.RoundKey != nil {
			summary.BoardRound = *q.RoundKey
		}
		out = append(out, summary)
	}
	return out, nil
}

// setQuestion is question id of round with one choice item, every hidden value
// of it marked.
func setQuestion(id int64, prompt, round string) predictions.QuizDetail {
	source := "secret-source"
	d := predictions.QuizDetail{
		Question: predictions.QuizQuestionRow{ID: id, Author: "secret-writer", Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: quizCutoff,
			OutcomeUntil: quizUntil, Mode: predictions.QuizResolved, Prompt: prompt, SourceRef: &source},
		Items: []predictions.QuizItemRow{{Seq: 1, Concept: "secret_concept", LectureTags: []int32{98765}, Kind: predictions.QuizChoice,
			AnswerKey:   json.RawMessage(`{"options":["보기 가","보기 나"],"correct":[1]}`),
			Evidence:    json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(3) + `","price":"77123.25","label":"secret 근거"}]}`),
			Explanation: "secret 설명"}},
	}
	if round != "" {
		d.Question.RoundKey = &round
	}
	return d
}

// lessonSet is a set of seven whose ids follow the order it was written in:
// 1,2,3,4,5,7,6. The id of lesson n is the returned ids[n-1].
func lessonSet() (details []predictions.QuizDetail, ids []int64) {
	ids = make([]int64, 7)
	for i, n := range []int{1, 2, 3, 4, 5, 7, 6} {
		id := int64(101 + i)
		ids[n-1] = id
		details = append(details, setQuestion(id, fmt.Sprintf("첫 연습 %d/7 · 봉 읽기 (12월 28일 09:00 기준)\n먼저 알기: 1/2", n), "secret-round"))
	}
	return details, ids
}

func listed(t *testing.T, store setStore, query string) (ids []int64, rows []quizListRow) {
	t.Helper()
	values, err := url.ParseQuery(query)
	if err != nil {
		t.Fatal(err)
	}
	params, ok := parseQuizListParams(values)
	if !ok {
		t.Fatalf("refused %q", query)
	}
	questions, err := store.ListQuizBoardQuestions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	page := buildQuizList(questions, params)
	rows = append(page.Rows, page.Answered...)
	for _, row := range rows {
		ids = append(ids, row.ID)
	}
	return ids, rows
}

func TestQuizListSetOrder(t *testing.T) {
	details, lessons := lessonSet()
	ids, rows := listed(t, setStore{details: details}, "")
	if !slices.Equal(ids, lessons) {
		t.Fatalf("풀 순서 = %v, want lessons 1 to 7 %v", ids, lessons)
	}
	if got := rows[0]; got.Recommendation != "순서대로 풀 문제 · 1/7" || !got.Main {
		t.Errorf("recommended row = %+v", got)
	}
	newest := []int64{107, 106, 105, 104, 103, 102, 101}
	if ids, _ := listed(t, setStore{details: details}, "sort=new"); !slices.Equal(ids, newest) {
		t.Errorf("최신순 = %v, want %v", ids, newest)
	}

	// Fully answered ones keep N order in their own group.
	answered, _ := lessonSet()
	for _, i := range []int{0, 2, 6} { // lessons 1, 3 and 6
		answered[i].Answers = []predictions.QuizAnswerRow{{ItemSeq: 1, CreatedAt: quizCutoff}}
	}
	want := []int64{lessons[1], lessons[3], lessons[4], lessons[6], lessons[0], lessons[2], lessons[5]}
	if ids, _ := listed(t, setStore{details: answered}, ""); !slices.Equal(ids, want) {
		t.Errorf("with answers = %v, want %v", ids, want)
	}

	// Another round's and a roundless question keep the places today's order
	// gives them.
	mixed, _ := lessonSet()
	mixed = append(mixed, setQuestion(104+100, "혼자 1/7", ""), setQuestion(100, "다른 묶음", "other-round"))
	mixed[3].Question.ID, mixed[len(mixed)-2].Question.ID = 204, 104
	ids, _ = listed(t, setStore{details: mixed}, "")
	if want := []int64{101, 102, 103, 204, 104, 105, 107, 106, 100}; !slices.Equal(ids, want) {
		t.Errorf("mixed = %v, want %v: the roundless 104 stays fifth and 100 last", ids, want)
	}

	// One open question without N/M, or with another M, keeps today's order.
	for name, prompt := range map[string]string{"no number": "첫 연습 · 봉 읽기", "other total": "첫 연습 6/8", "a date": "12/7 흐름",
		"later line": "첫 연습\n6/7"} {
		details, _ := lessonSet()
		details[6].Question.Prompt = prompt
		ids, rows := listed(t, setStore{details: details}, "")
		if !slices.Equal(ids, newest) || rows[0].Recommendation != "아직 답하지 않은 가장 새 문제" {
			t.Errorf("%s = %v (%s), want %v", name, ids, rows[0].Recommendation, newest)
		}
	}
	// A revealed or archived question is not one of the set's open ones.
	details, _ = lessonSet()
	details[6].Question.Prompt, details[6].RevealedAt = "번호 없음", &quizUntil
	want = append(slices.Clone(lessons[:5]), lessons[6])
	if ids, _ := listed(t, setStore{details: details}, ""); !slices.Equal(ids, want) {
		t.Errorf("with lesson 6 revealed = %v, want %v", ids, want)
	}
}

func TestQuizPromptPlace(t *testing.T) {
	for prompt, want := range map[string]string{
		"첫 연습 1/7 · 봉 하나 읽기": "1/7", "1/7": "1/7", "연습(3/7)": "3/7", "연습 7/7.": "7/7", "  \n연습 2/7번": "2/7",
		"2026/12/28 흐름": "", "12/7 흐름": "", "0.5/1 배": "", "1/2.5 배": "", "0/7": "", "연습\n1/7": "", "": "",
	} {
		place, ok := quizPromptPlace(prompt)
		got := ""
		if ok {
			got = place.String()
		}
		if got != want {
			t.Errorf("%q = %q, want %q", prompt, got, want)
		}
	}
}

func setLink(class string, id int64) string {
	return fmt.Sprintf(`<a class="%s" href="/quiz/%d">`, class, id)
}

// The links of a question page follow 풀 순서 inside its set and say nothing of
// an answer.
func TestQuizSetLinks(t *testing.T) {
	details, lessons := lessonSet()
	// An answered page has them too, and N decides, not the answer state.
	details[1].Answers = []predictions.QuizAnswerRow{{ItemSeq: 1, CreatedAt: quizCutoff, Answer: json.RawMessage(`{"correct":[0]}`)}}
	store := setStore{details: details}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t: t, h: h}
	hidden := []string{"secret", "98765", "77123", "round_key", "source_ref"}
	for i, id := range lessons {
		page := s.page(fmt.Sprintf("/quiz/%d", id))
		for class, at := range map[string]int{"quiz-set-previous": i - 1, "quiz-set-next": i + 1} {
			if at < 0 || at >= len(lessons) {
				if strings.Contains(page, class) {
					t.Errorf("lesson %d has a %s link at the end", i+1, class)
				}
			} else if !strings.Contains(page, setLink(class, lessons[at])) {
				t.Errorf("lesson %d lacks %s", i+1, setLink(class, lessons[at]))
			}
		}
		if want := fmt.Sprintf(`<span class="quiz-set-place">%d/7</span>`, i+1); !strings.Contains(page, want) {
			t.Errorf("lesson %d lacks %s", i+1, want)
		}
		for _, secret := range hidden {
			if strings.Contains(page, secret) {
				t.Errorf("lesson %d holds %q before the reveal", i+1, secret)
			}
		}
	}
	for _, secret := range hidden {
		if list := s.page("/quiz"); strings.Contains(list, secret) {
			t.Errorf("the list holds %q before the reveal", secret)
		}
	}
}

func TestQuizSetNavWithoutNumbers(t *testing.T) {
	later := quizCutoff.Add(time.Hour)
	questions := []predictions.QuizSummary{
		{ID: 1, ItemCount: 2, BoardRound: "r"},
		{ID: 2, ItemCount: 2, AnsweredItems: 1, LastAnsweredAt: &later, BoardRound: "r"},
		{ID: 3, ItemCount: 2, BoardRound: "r"},
		{ID: 4, ItemCount: 1, AnsweredItems: 1, BoardRound: "r"},
		{ID: 5, ItemCount: 2, BoardRound: "r", RevealedAt: &later},
		{ID: 6, ItemCount: 2, BoardRound: "r", Archive: &predictions.QuizArchiveState{Reason: "repeat"}},
		{ID: 7, ItemCount: 2, BoardRound: "other"},
		{ID: 8, ItemCount: 2},
	}
	// The list's order: the partly answered, the newest, then the all answered.
	for id, want := range map[int64]quizSetNav{2: {Next: 3}, 3: {Previous: 2, Next: 1}, 1: {Previous: 3, Next: 4}, 4: {Previous: 1},
		5: {}, 6: {}, 7: {}, 8: {}, 99: {}} {
		if got := quizSetNavOf(questions, id); got != want {
			t.Errorf("question %d = %+v, want %+v", id, got, want)
		}
	}
}

func TestQuizQuestionPageNamesTheRField(t *testing.T) {
	detail := quizAllKinds()
	detail.Items = []predictions.QuizItemRow{{Seq: 1, Concept: "risk_reward", Kind: predictions.QuizNumber,
		AnswerKey: json.RawMessage(`{"field":"r","value":"2","tolerance_pct":"0.5"}`)}}
	page := quizPageBody(t, detail, nil)
	for _, want := range []string{"손익비(R)는 얼마입니까?", `<label class="quiz-field">손익비(R) <input type="text" name="value"`, "손익비(R) 값 필요"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// Every item kind takes a reason, kept as the answer's rationale.
func TestQuizAnswerKeepsAReason(t *testing.T) {
	s := newSheet(t)
	page := s.page("/quiz/9")
	if got := strings.Count(page, `<textarea name="rationale"`); got != len(s.store.detail.Items) {
		t.Errorf("reason boxes = %d, want one an item", got)
	}
	for label, want := range map[string]int{"그렇게 본 이유 (선택) <textarea": 1, "고른 이유 (선택) <textarea": 5, "고른 이유 <textarea": 1} {
		if got := strings.Count(page, label); got != want {
			t.Errorf("%q = %d, want %d", label, got, want)
		}
	}

	if code, reply := s.save("item=7&direction=up"); code != 200 || !reply.Saved {
		t.Fatalf("without a reason = %d %+v", code, reply)
	}
	if got := s.store.detail.Answers[0].Rationale; got != nil {
		t.Errorf("rationale = %q, want none", *got)
	}
	if code, reply := s.save("item=7&direction=down&rationale=" + url.QueryEscape(" 고점이 낮아짐 ")); code != 200 || !reply.Saved {
		t.Fatalf("with a reason = %d %+v", code, reply)
	}
	if got := s.store.detail.Answers[1].Rationale; got == nil || *got != "고점이 낮아짐" {
		t.Fatalf("rationale = %v", got)
	}
	if page := s.page("/quiz/9"); !strings.Contains(page, `<textarea name="rationale" maxlength="1300">고점이 낮아짐</textarea>`) {
		t.Error("the reloaded page does not show the reason")
	}
	// identify still needs one.
	if code, _ := s.save("item=1&concept=order_block&bar=" + fmt.Sprint(quizCutoff.Add(-time.Hour).Unix()) + "&bar_price="); code != 400 {
		t.Errorf("identify without a reason = %d, want 400", code)
	}
}

func TestQuizQuestionPageAwaitsALiveOutcome(t *testing.T) {
	t.Cleanup(func() { nowFunc = time.Now })
	until := time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	const warning = "지금 공개하면 결과를 알기 전에 답하기가 끝납니다"
	for _, tc := range []struct {
		name, mode string
		now        time.Time
		pending    bool
	}{
		{"before", predictions.QuizLive, until.Add(-time.Second), true},
		{"at", predictions.QuizLive, until, false},
		{"after", predictions.QuizLive, until.Add(time.Second), false},
		{"resolved", predictions.QuizResolved, until.Add(-time.Second), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			nowFunc = func() time.Time { return tc.now }
			detail := quizAllKinds()
			detail.Question.Mode, detail.Question.OutcomeUntil = tc.mode, until
			store := &sheetStore{detail: detail}
			h, err := New(&fixture{}, WithQuiz(store))
			if err != nil {
				t.Fatal(err)
			}
			s := &sheet{t, store, h}
			page := s.page("/quiz/9")
			badge := `<span class="quiz-badge">공개 전</span>`
			if tc.pending {
				badge = `<span class="quiz-badge">결과 대기</span>`
			}
			if !strings.Contains(page, badge) {
				t.Errorf("page lacks %q", badge)
			}
			if got := strings.Contains(page, `<p class="quiz-pending">2026-12-29 09:00 KST 이후에 채점합니다.</p>`); got != tc.pending {
				t.Errorf("waiting line = %v, want %v", got, tc.pending)
			}
			// Beside the reveal button, in its sheet and on the confirm page.
			want := 0
			if tc.pending {
				want = 2
			}
			if got := strings.Count(page, warning); got != want {
				t.Errorf("warnings = %d, want %d", got, want)
			}
			if got := strings.Contains(s.page("/quiz/9/reveal"), warning); got != tc.pending {
				t.Errorf("confirm page warns = %v, want %v", got, tc.pending)
			}
			if !strings.Contains(page, `<button type="submit">공개하기</button>`) {
				t.Error("the reveal is not offered")
			}
		})
	}
}
