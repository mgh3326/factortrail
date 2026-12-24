package board

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type drillFixture struct {
	QuizStore
	questions []predictions.QuizDrillQuestion
	calls     *[][]string // the concepts of each drill read
}

func (f drillFixture) ListQuizBoardQuestions(context.Context) ([]predictions.QuizSummary, error) {
	return nil, nil
}

func (f drillFixture) ListQuizDrillQuestions(_ context.Context, concepts []string) ([]predictions.QuizDrillQuestion, error) {
	if f.calls != nil {
		*f.calls = append(*f.calls, concepts)
	}
	var out []predictions.QuizDrillQuestion
	for _, q := range f.questions {
		if slices.Contains(concepts, q.Concept) {
			out = append(out, q)
		}
	}
	return out, nil
}

// drillQ is a two-item question. state is o (untouched), h (one item
// answered), a (both answered), r (revealed untouched), g (graded) or
// c (correct).
func drillQ(id int64, concept, step, state string) predictions.QuizDrillQuestion {
	q := predictions.QuizDrillQuestion{ID: id, Concept: concept, Step: step, Items: 2,
		Prompt: fmt.Sprintf("질문 %d번 글", id), Symbol: "BINANCE:BTCUSDT", TF: "1h"}
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	switch state {
	case "h":
		q.AnsweredItems, q.LastAnsweredAt = 1, &at
	case "a", "g", "c":
		q.AnsweredItems, q.LastAnsweredAt, q.Answered = 2, &at, true
	}
	q.Revealed = state == "r" || state == "g" || state == "c"
	q.Graded = state == "g" || state == "c"
	q.Correct = state == "c"
	return q
}

func archived(q predictions.QuizDrillQuestion) predictions.QuizDrillQuestion {
	q.Archived = true
	return q
}

func drillSheet(t *testing.T, store drillFixture) *sheet {
	t.Helper()
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	return &sheet{t: t, h: h}
}

func mustBuildDrill(t *testing.T, questions []predictions.QuizDrillQuestion, selected string, number int) quizDrillPage {
	t.Helper()
	page, ok := buildQuizDrill(questions, selected, number)
	if !ok {
		t.Fatalf("no page %d of %q", number, selected)
	}
	return page
}

func drillIDs(page quizDrillPage) (ids []int64) {
	for _, q := range page.Questions {
		ids = append(ids, q.ID)
	}
	return ids
}

var drillIcon = regexp.MustCompile(`(?s)<svg.*?</svg>`)

// drillText is markup's text, one space between its words.
func drillText(markup string) string {
	markup = drillIcon.ReplaceAllString(markup, "")
	return strings.Join(strings.Fields(regexp.MustCompile(`<[^>]*>`).ReplaceAllString(markup, " ")), " ")
}

// drillLinks is the text of each concept's link, by concept.
func drillLinks(body string) map[string]string {
	links := map[string]string{}
	for _, m := range regexp.MustCompile(`(?s)href="/quiz/drill\?concept=([a-z_]+)">(.*?)</a>`).FindAllStringSubmatch(body, -1) {
		links[m[1]] = drillText(m[2])
	}
	return links
}

func TestQuizDrillQuestionStates(t *testing.T) {
	half := drillQ(1, "order_block", "", "h")
	half.Revealed = true
	for _, tc := range []struct {
		name          string
		q             predictions.QuizDrillQuestion
		state, action string
	}{
		{"correct", drillQ(1, "order_block", "", "c"), "정답", "결과 보기"},
		{"graded", drillQ(1, "order_block", "", "g"), "채점 완료", "결과 보기"},
		{"revealed", drillQ(1, "order_block", "", "r"), "공개됨", "결과 보기"},
		{"revealed, partly answered", half, "공개됨", "결과 보기"},
		{"all answered", drillQ(1, "order_block", "", "a"), "답함(2/2문항)", "답 확인하기"},
		{"partly answered", drillQ(1, "order_block", "", "h"), "답함(1/2문항)", "이어서 풀기"},
		{"untouched", drillQ(1, "order_block", "", "o"), "답하지 않음", "풀기"},
	} {
		got := mustBuildDrill(t, []predictions.QuizDrillQuestion{tc.q}, "order_block", 1).Questions[0]
		if got.State != tc.state || got.Action != tc.action {
			t.Errorf("%s = %q, %q; want %q, %q", tc.name, got.State, got.Action, tc.state, tc.action)
		}
	}
}

func TestQuizDrillCounts(t *testing.T) {
	ob := func(id int64, state string) predictions.QuizDrillQuestion {
		return drillQ(id, "order_block", "", state)
	}
	for _, tc := range []struct {
		name               string
		questions          []predictions.QuizDrillQuestion
		counts, due, check string
	}{
		{"none", nil, "문제 0개 · 답한 문제 0개 · 연속 정답 0개", "", ""},
		{"to answer", []predictions.QuizDrillQuestion{ob(1, "o"), ob(2, "h")},
			"문제 2개 · 답한 문제 0개 · 연속 정답 0개", "답할 문제 2개", ""},
		{"to answer and to check", []predictions.QuizDrillQuestion{ob(1, "o"), ob(2, "a")},
			"문제 2개 · 답한 문제 1개 · 연속 정답 0개", "답할 문제 1개", "답 확인 1개 · 공개 전"},
		{"only to check", []predictions.QuizDrillQuestion{ob(1, "a"), ob(2, "r")},
			"문제 2개 · 답한 문제 1개 · 연속 정답 0개", "", "답 확인 1개 · 공개 전"},
		{"some archived", []predictions.QuizDrillQuestion{ob(1, "c"), archived(ob(2, "o")), archived(ob(3, "a"))},
			"문제 3개(보관 2개) · 답한 문제 2개 · 연속 정답 1개", "", ""},
		{"all archived", []predictions.QuizDrillQuestion{archived(ob(1, "c")), archived(ob(2, "o"))},
			"보관 2개 · 답한 문제 1개 · 연속 정답 1개", "", ""},
		// Latest answer first: pending and ungraded ones are skipped, the first
		// graded miss ends the streak, and an archived question still counts.
		{"streak", []predictions.QuizDrillQuestion{ob(1, "c"), ob(2, "a"), ob(3, "r"), archived(ob(4, "c")), ob(5, "g"), ob(6, "c")},
			"문제 6개(보관 1개) · 답한 문제 5개 · 연속 정답 2개", "", "답 확인 1개 · 공개 전"},
	} {
		got := *mustBuildDrill(t, tc.questions, "order_block", 1).Selected
		if got.Counts != tc.counts || got.Due != tc.due || got.Check != tc.check {
			t.Errorf("%s = %q, %q, %q; want %q, %q, %q", tc.name, got.Counts, got.Due, got.Check, tc.counts, tc.due, tc.check)
		}
	}
}

func TestQuizDrillConceptGroups(t *testing.T) {
	type group struct {
		heading string
		cards   []string // concept id, then its tag
	}
	groups := func(page quizDrillPage) (out []group) {
		for _, g := range page.Groups {
			got := group{heading: g.Heading}
			for _, c := range g.Concepts {
				got.cards = append(got.cards, strings.TrimSpace(c.ID+" "+c.Tag))
			}
			out = append(out, got)
		}
		return out
	}
	rest := func(taken ...string) []string {
		return slices.DeleteFunc(predictions.QuizDrillConcepts(), func(c string) bool { return slices.Contains(taken, c) })
	}
	unused := func(taken ...string) group {
		ids := rest(taken...)
		return group{fmt.Sprintf("아직 문제가 없는 개념 (%d)", len(ids)), ids}
	}
	for _, tc := range []struct {
		name      string
		questions []predictions.QuizDrillQuestion
		idle      bool
		want      []group
	}{
		{"nothing stored", nil, true, []group{unused()}},
		{"something to solve", []predictions.QuizDrillQuestion{
			drillQ(1, "basics", "", "o"), drillQ(2, "fvg", "", "a"),
			drillQ(3, "candle_reading", "", "c"), archived(drillQ(4, "trap", "", "o")),
		}, false, []group{
			{"풀 문제가 있는 개념 (2)", []string{"basics", "fvg"}},
			{"지금 풀 문제가 없는 개념 (2)", []string{"candle_reading 풀 문제 모두 공개함", "trap 보관한 문제만"}},
			unused("basics", "fvg", "candle_reading", "trap"),
		}},
		{"only something to check", []predictions.QuizDrillQuestion{drillQ(1, "fvg", "", "a")},
			false, []group{{"답을 확인할 개념 (1)", []string{"fvg"}}, unused("fvg")}},
		{"nothing left", []predictions.QuizDrillQuestion{drillQ(1, "fvg", "", "r"), archived(drillQ(2, "fvg", "", "o"))},
			true, []group{{"지금 풀 문제가 없는 개념 (1)", []string{"fvg 풀 문제 모두 공개함"}}, unused("fvg")}},
	} {
		page := mustBuildDrill(t, tc.questions, "", 0)
		got := groups(page)
		if page.Idle != tc.idle || fmt.Sprint(got) != fmt.Sprint(tc.want) {
			t.Errorf("%s: idle %v, groups %q; want %v, %q", tc.name, page.Idle, got, tc.idle, tc.want)
		}
	}

	// Every concept with a question: no "none yet" group is shown.
	var all []predictions.QuizDrillQuestion
	for i, concept := range predictions.QuizDrillConcepts() {
		all = append(all, drillQ(int64(i+1), concept, "", "o"))
	}
	if got := mustBuildDrill(t, all, "", 0).Groups; len(got) != 1 || got[0].Heading != "풀 문제가 있는 개념 (18)" {
		t.Errorf("one group expected: %+v", got)
	}

	const empty, more = "지금 풀 문제가 없습니다</h2>", "새 문제가 저장되면 그 개념이 여기에 나옵니다."
	requireText(t, drillSheet(t, drillFixture{}).page("/quiz/drill"), empty, more)
	rejectText(t, drillSheet(t, drillFixture{questions: []predictions.QuizDrillQuestion{drillQ(1, "fvg", "", "o")}}).page("/quiz/drill"), empty, more)
}

func TestQuizDrillConceptToDoNow(t *testing.T) {
	q := func(id int64, concept, state string) predictions.QuizDrillQuestion {
		return drillQ(id, concept, "", state)
	}
	const (
		half  = "지금 연습할 개념|답하다 만 문제가 있는 개념|이어서 연습하기"
		begun = "지금 연습할 개념|이미 시작한 개념|이어서 연습하기"
		fresh = "지금 연습할 개념|배우는 순서에서 가장 앞|연습하기"
		check = "지금 확인할 개념|모두 답했습니다|답 확인하기"
	)
	for _, tc := range []struct {
		name      string
		questions []predictions.QuizDrillQuestion
		order     []string // concept id and action
		first     string
	}{
		{"to answer beats to check", []predictions.QuizDrillQuestion{q(1, "basics", "a"), q(2, "fvg", "o")},
			[]string{"fvg 연습하기", "basics 답 확인하기"}, fresh},
		{"begun beats not begun", []predictions.QuizDrillQuestion{q(1, "basics", "o"), q(2, "fvg", "o"), q(3, "fvg", "r")},
			[]string{"fvg 이어서 연습하기", "basics 연습하기"}, begun},
		{"a fully answered question begins it", []predictions.QuizDrillQuestion{q(1, "basics", "o"), q(2, "fvg", "o"), q(3, "fvg", "a")},
			[]string{"fvg 이어서 연습하기", "basics 연습하기"}, begun},
		{"an archived one does not", []predictions.QuizDrillQuestion{q(1, "basics", "o"), q(2, "fvg", "o"), archived(q(3, "fvg", "r"))},
			[]string{"basics 연습하기", "fvg 연습하기"}, fresh},
		{"half answered beats begun", []predictions.QuizDrillQuestion{q(1, "basics", "o"), q(2, "basics", "r"), q(3, "fvg", "h")},
			[]string{"fvg 이어서 연습하기", "basics 이어서 연습하기"}, half},
		{"an archived half answer does not count", []predictions.QuizDrillQuestion{q(1, "basics", "o"), q(2, "fvg", "o"), archived(q(3, "fvg", "h"))},
			[]string{"basics 연습하기", "fvg 연습하기"}, fresh},
		{"ties keep the learning order", []predictions.QuizDrillQuestion{q(1, "fvg", "h"), q(2, "basics", "h")},
			[]string{"basics 이어서 연습하기", "fvg 이어서 연습하기"}, half},
		{"only the first leaves the learning order", []predictions.QuizDrillQuestion{
			q(1, "basics", "o"), q(2, "candle_reading", "o"), q(3, "candle_reading", "r"), q(4, "fvg", "h")},
			[]string{"fvg 이어서 연습하기", "basics 연습하기", "candle_reading 이어서 연습하기"}, half},
		{"only to check", []predictions.QuizDrillQuestion{q(1, "fvg", "a"), q(2, "basics", "a")},
			[]string{"basics 답 확인하기", "fvg 답 확인하기"}, check},
	} {
		cards := mustBuildDrill(t, tc.questions, "", 0).Groups[0].Concepts
		var order []string
		for i, c := range cards {
			order = append(order, c.ID+" "+c.Action)
			if i > 0 && (c.Label != "" || c.Reason != "") {
				t.Errorf("%s: card %d is labelled: %+v", tc.name, i, c)
			}
		}
		first := strings.Join([]string{cards[0].Label, cards[0].Reason, cards[0].Action}, "|")
		if !slices.Equal(order, tc.order) || first != tc.first {
			t.Errorf("%s = %q, %q; want %q, %q", tc.name, order, first, tc.order, tc.first)
		}
	}
}

func TestQuizDrillRoundOrderAndQuestionToDoNow(t *testing.T) {
	const shape, stop, tp1 = predictions.QuizDrillShape, predictions.QuizDrillStop, predictions.QuizDrillTP1
	ob := func(id int64, step, state string) predictions.QuizDrillQuestion {
		return drillQ(id, "order_block", step, state)
	}
	// every reads all pages: the ids in order, and the rows marked to do now.
	every := func(questions []predictions.QuizDrillQuestion) (ids []int64, now []string) {
		for number := 1; ; number++ {
			page := mustBuildDrill(t, questions, "order_block", number)
			ids = append(ids, drillIDs(page)...)
			for _, q := range page.Questions {
				if q.Current {
					now = append(now, strings.TrimSpace(fmt.Sprintf("%d %s", q.ID, q.Resume)))
				}
			}
			if page.Next == 0 {
				return ids, now
			}
		}
	}
	nextText := func(questions []predictions.QuizDrillQuestion) string {
		return mustBuildDrill(t, questions, "", 0).Groups[0].Concepts[0].Next
	}

	uneven := []predictions.QuizDrillQuestion{
		ob(1, "", "o"), ob(2, "", "o"), ob(8, tp1, "o"), ob(9, shape, "o"), ob(3, stop, "o"),
		ob(7, tp1, "o"), ob(5, shape, "o"), archived(ob(6, tp1, "o")), ob(4, tp1, "o"),
	}
	ids, now := every(uneven)
	if want := []int64{5, 3, 4, 9, 7, 8, 1, 2}; !slices.Equal(ids, want) || !slices.Equal(now, []string{"5"}) {
		t.Errorf("rounds = %v, now %q", ids, now)
	}
	if got := nextText(uneven); got != "다음: 1단계 형태 찾기" {
		t.Errorf("next = %q", got)
	}

	early, late := ob(4, tp1, "h"), ob(2, "", "h")
	soon := early.LastAnsweredAt.Add(time.Hour)
	late.LastAnsweredAt = &soon
	partly := []predictions.QuizDrillQuestion{ob(1, shape, "o"), early, late}
	_, now = every(partly)
	if !slices.Equal(now, []string{"2 답하다 만 문제 · 1문항 남음"}) {
		t.Errorf("latest of two partly answered = %q", now)
	}
	if got := nextText(partly); got != "다음: 단계 없는 문제" {
		t.Errorf("next = %q", got)
	}
	_, now = every([]predictions.QuizDrillQuestion{ob(1, shape, "o"), early})
	if !slices.Equal(now, []string{"4 답하다 만 문제 · 1문항 남음"}) {
		t.Errorf("partly answered before an earlier untouched one = %q", now)
	}

	// The first untouched one, past what is answered, revealed or archived.
	_, now = every([]predictions.QuizDrillQuestion{ob(1, shape, "a"), ob(2, stop, "r"), archived(ob(3, tp1, "o")), ob(4, "", "o")})
	if !slices.Equal(now, []string{"4"}) {
		t.Errorf("first untouched = %q", now)
	}
	check := []predictions.QuizDrillQuestion{ob(1, shape, "a"), ob(2, stop, "r")}
	if _, now = every(check); len(now) != 0 {
		t.Errorf("only to check has a question to do now: %q", now)
	}
	if got := nextText(check); got != "" {
		t.Errorf("next = %q", got)
	}
}

func TestQuizDrillPages(t *testing.T) {
	var questions []predictions.QuizDrillQuestion
	for id := int64(1); id <= 7; id++ {
		state := "o"
		if id <= 3 {
			state = "r"
		}
		questions = append(questions, drillQ(id, "order_block", "", state))
	}
	s := drillSheet(t, drillFixture{questions: questions})
	const path = "/quiz/drill?concept=order_block"
	link := func(number int, text string) string {
		return fmt.Sprintf(`href="/quiz/drill?concept=order_block&page=%d">%s</a>`, number, text)
	}
	// Question 4 is the one to do, on page 2.
	get := func(path string) string { return drillIcon.ReplaceAllString(s.page(path), "") }
	body := get(path)
	requireText(t, body, `href="/quiz/4"`, "지금 풀 문제", "보관한 문제를 뺀 7개 가운데 4~6번째", link(1, "이전 문제 3개"), link(3, "다음 문제 1개"))
	rejectText(t, body, `href="/quiz/3"`, `href="/quiz/7"`)
	body = get(path + "&page=1")
	requireText(t, body, `href="/quiz/1"`, "보관한 문제를 뺀 7개 가운데 1~3번째", link(2, "다음 문제 3개"))
	rejectText(t, body, `href="/quiz/4"`, "이전 문제", "지금 풀 문제</strong>")
	body = get(path + "&page=3")
	requireText(t, body, `href="/quiz/7"`, "보관한 문제를 뺀 7개 가운데 7번째", link(2, "이전 문제 3개"))
	rejectText(t, body, "다음 문제")

	for _, target := range []string{
		path + "&page=0", path + "&page=01", path + "&page=x", path + "&page=", path + "&page=%2B1",
		path + "&page=4", path + "&page=99999999999999999999", "/quiz/drill?concept=unknown",
		"/quiz/drill?concept=unknown&page=1", "/quiz/drill?page=1",
	} {
		if w := s.do("GET", target, "", "", &quizOperator); w.Code != http.StatusNotFound {
			t.Errorf("%s status = %d", target, w.Code)
		}
	}

	// One page: the count alone. Nothing to do now: page 1.
	body = drillSheet(t, drillFixture{questions: questions[:3]}).page(path)
	requireText(t, body, "3개를 모두 보고 있습니다.", `href="/quiz/1"`)
	rejectText(t, body, "이전 문제", "다음 문제")
}

func TestQuizDrillSelectedConceptListsTheOthers(t *testing.T) {
	var calls [][]string
	store := drillFixture{calls: &calls, questions: []predictions.QuizDrillQuestion{
		drillQ(1, "basics", "", "a"), drillQ(2, "order_block", predictions.QuizDrillShape, "c"),
		drillQ(3, "fvg", predictions.QuizDrillStop, "h"), drillQ(4, "trap", "", "r"),
	}}
	body := drillSheet(t, store).page("/quiz/drill?concept=order_block")
	if len(calls) != 1 || !slices.Equal(calls[0], predictions.QuizDrillConcepts()) {
		t.Fatalf("store calls = %q", calls)
	}
	requireText(t, body, `<h2><span class="quiz-drill-number">9</span> <span>오더 블록</span></h2>`)
	_, row, _ := strings.Cut(body, `<li id="quiz-2">`)
	row, _, _ = strings.Cut(row, "</li>")
	const question = "1단계 형태 찾기 정답 문제 2 BINANCE:BTCUSDT · 1시간봉 · 2문항 질문 2번 글 문제 글 모두 보기 결과 보기"
	if got := drillText(row); got != question {
		t.Errorf("question = %q, want %q", got, question)
	}
	requireText(t, drillIcon.ReplaceAllString(row, ""), `href="/quiz/2">결과 보기</a>`)
	_, others, found := strings.Cut(body, "<h2>풀 문제가 있는 다른 개념 (2)</h2>")
	if !found {
		t.Fatalf("no other concepts: %s", body)
	}
	// Learning order, although the half-answered concept would lead the list.
	basics, fvg := strings.Index(others, "concept=basics"), strings.Index(others, "concept=fvg")
	if basics < 0 || fvg <= basics {
		t.Errorf("others out of order: %s", others)
	}
	cards := drillLinks(others)
	if !strings.Contains(cards["basics"], "답 확인하기") || !strings.HasSuffix(cards["fvg"], "다음: 2단계 손절가 정하기") ||
		!strings.Contains(cards["fvg"], "이어서 연습하기") {
		t.Errorf("other concepts = %q", cards)
	}
	rejectText(t, others, "concept=order_block", "concept=trap", "지금 연습할 개념", "모두 답했습니다")

	store.questions = store.questions[:2]
	requireText(t, drillSheet(t, store).page("/quiz/drill?concept=order_block"), "<h2>답을 확인할 다른 개념 (1)</h2>")
}

func TestQuizDrillConceptsStreakAndPages(t *testing.T) {
	correct := func(id int64, concept, step string) predictions.QuizDrillQuestion {
		return drillQ(id, concept, step, "c")
	}
	named := func(q predictions.QuizDrillQuestion, prompt string) predictions.QuizDrillQuestion {
		q.Prompt = prompt
		return q
	}
	store := drillFixture{questions: []predictions.QuizDrillQuestion{
		named(drillQ(100, "order_block", "", "a"), "미채점"),
		named(correct(103, "order_block", "tp1"), "목표 문제"),
		named(correct(200, "fvg", ""), "갭 문제"),
		named(correct(102, "order_block", "stop"), "손절 문제"),
		named(drillQ(104, "order_block", "", "g"), "오답 문제"),
		named(correct(101, "order_block", "shape"), "형태 문제"),
		named(drillQ(105, "order_block", "", "o"), "새 문제"),
	}}
	s := drillSheet(t, store)
	requireText(t, s.page("/quiz"), `href="/quiz/drill"`)
	path := "/quiz/drill"
	if w := s.do("GET", path, "", "", nil); w.Code != http.StatusForbidden {
		t.Fatalf("unauthenticated drill status = %d", w.Code)
	}
	body := drillSheet(t, drillFixture{}).page(path)
	order := strings.Fields("basics candle_reading support_resistance market_structure trend_reversal liquidity_sweep trendline channel order_block fvg fakeout trap risk_reward position_sizing moving_average volume rsi divergence")
	for _, concept := range order {
		link := `href="/quiz/drill?concept=` + concept + `"`
		_, remainder, ok := strings.Cut(body, link)
		if !ok {
			t.Fatalf("missing or out-of-order concept %s", concept)
		}
		body = remainder
	}
	cards := drillLinks(s.page(path))
	for concept, want := range map[string]string{
		"order_block": "지금 연습할 개념 이미 시작한 개념 9 오더 블록 답할 문제 1개 답 확인 1개 · 공개 전 이어서 연습하기 " +
			"문제 6개 · 답한 문제 5개 · 연속 정답 2개 다음: 단계 없는 문제",
		"fvg":    "10 공정가치 갭 풀 문제 모두 공개함 문제 1개 · 답한 문제 1개 · 연속 정답 1개",
		"basics": "1 기초", // no counts in an unused concept's box
	} {
		if cards[concept] != want {
			t.Errorf("%s = %q, want %q", concept, cards[concept], want)
		}
	}
	path += "?concept=order_block"
	body = s.page(path + "&page=1")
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

func TestQuizDrillArchiveRemovesChoiceAndKeepsResults(t *testing.T) {
	named := func(q predictions.QuizDrillQuestion, prompt string) predictions.QuizDrillQuestion {
		q.Prompt = prompt
		return q
	}
	store := drillFixture{questions: []predictions.QuizDrillQuestion{
		named(drillQ(1, "risk_reward", "", "c"), "정답 문제"),
		named(drillQ(2, "risk_reward", "", "o"), "풀어 볼 문제"),
		named(drillQ(3, "risk_reward", "", "o"), "다른 문제"),
	}}
	s := drillSheet(t, store)
	const path = "/quiz/drill?concept=risk_reward"
	const results = "답한 문제 1개 · 연속 정답 1개"
	requireText(t, s.page(path), results, "정답 문제", "풀어 볼 문제")
	store.questions[0].Archived, store.questions[1].Archived = true, true
	body := s.page(path)
	requireText(t, body, results, "다른 문제")
	rejectText(t, body, "정답 문제", "풀어 볼 문제")

	store.questions[2].Archived = true
	body = s.page(path)
	requireText(t, drillIcon.ReplaceAllString(body, ""), "보관 3개 · "+results,
		"<h2>지금 풀 수 있는 문제가 없습니다.</h2>", "<p>보관한 문제만 있습니다.</p>", `href="/quiz/drill">개념 목록</a>`)
	rejectText(t, body, "다른 문제", "이 개념에 저장된 문제가 없습니다.")

	body = s.page("/quiz/drill?concept=basics")
	requireText(t, drillIcon.ReplaceAllString(body, ""), "문제 0개 · 답한 문제 0개 · 연속 정답 0개", "이 개념에 저장된 문제가 없습니다.", `href="/quiz/drill">개념 목록</a>`)
	rejectText(t, body, "지금 풀 수 있는 문제가 없습니다.")
}
