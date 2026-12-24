package board

import (
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// drillMany is count questions of one concept in one state, with ids from first.
func drillMany(first int64, count int, concept, state string) []predictions.QuizDrillQuestion {
	out := make([]predictions.QuizDrillQuestion, count)
	for i := range out {
		out[i] = drillQ(first+int64(i), concept, "", state)
	}
	return out
}

// drillSample gives a question its own symbol and prompt.
func drillSample(q predictions.QuizDrillQuestion, symbol, prompt string) predictions.QuizDrillQuestion {
	q.Symbol, q.Prompt = symbol, prompt
	return q
}

// drillBoard has all three groups, the concept to do now not the first of the
// learning order, and counts of five digits.
func drillBoard() []predictions.QuizDrillQuestion {
	out := []predictions.QuizDrillQuestion{
		drillQ(1, "market_structure", predictions.QuizDrillShape, "a"),
		drillQ(2, "market_structure", predictions.QuizDrillStop, "o"),
		drillQ(3, "market_structure", predictions.QuizDrillTP1, "r"),
		drillQ(4, "support_resistance", predictions.QuizDrillShape, "o"),
		drillQ(5, "order_block", "", "o"),
		drillQ(6, "candle_reading", "", "c"),
		archived(drillQ(7, "basics", "", "c")),
	}
	out = append(out, drillMany(1_000, 10_000, "order_block", "a")...)
	out = append(out, drillMany(20_000, 10_000, "volume", "o")...)
	for _, q := range drillMany(40_000, 10_000, "liquidity_sweep", "c") {
		out = append(out, archived(q))
	}
	return out
}

func drillOnlyToCheck() []predictions.QuizDrillQuestion {
	return []predictions.QuizDrillQuestion{
		drillSample(drillQ(40, "market_structure", predictions.QuizDrillShape, "a"), "BINANCE:BTCUSDT", quizListLongPrompt),
		drillSample(drillQ(41, "market_structure", predictions.QuizDrillStop, "a"), "BINANCE:SOLUSDT", quizListLongPrompt),
		drillQ(9, "order_block", "", "a"),
		archived(drillQ(7, "basics", "", "c")),
	}
}

func drillNothingToDo() []predictions.QuizDrillQuestion {
	return []predictions.QuizDrillQuestion{
		drillQ(6, "candle_reading", "", "r"), archived(drillQ(7, "basics", "", "c")),
	}
}

// drillOthers is what the selected concept's page lists under its questions.
func drillOthers() []predictions.QuizDrillQuestion {
	return []predictions.QuizDrillQuestion{
		drillQ(4, "support_resistance", predictions.QuizDrillShape, "o"), drillQ(5, "order_block", "", "a"),
	}
}

// drillThreeSteps is one concept with a round of three steps, the half answered
// one of them to do now, and a fourth question on the next page.
func drillThreeSteps() []predictions.QuizDrillQuestion {
	return append(drillOthers(),
		drillSample(drillQ(40, "market_structure", predictions.QuizDrillShape, "a"), "BINANCE:BTCUSDT", quizListLongPrompt),
		drillSample(drillQ(41, "market_structure", predictions.QuizDrillStop, "h"), "BINANCE:SOLUSDT", quizListLongPrompt),
		drillSample(drillQ(42, "market_structure", predictions.QuizDrillTP1, "o"), "UPBIT:BTCKRW", quizListOneLine),
		drillSample(drillQ(43, "market_structure", "", "o"), quizListLongSymbol, quizListLongPrompt),
		archived(drillQ(44, "market_structure", "", "c")),
	)
}

func drillArchivedOnly() []predictions.QuizDrillQuestion {
	return append(drillOthers(), archived(drillQ(8, "liquidity_sweep", "", "c")))
}

// quizDrillStates are the drill states the look is checked in. main is what
// holds the dark button: a concept's card, a question's row, or nothing.
var quizDrillStates = []struct {
	name, path string
	questions  func() []predictions.QuizDrillQuestion
	main       string
}{
	{"three groups", "/quiz/drill", drillBoard, "concept=market_structure"},
	{"only to check", "/quiz/drill", drillOnlyToCheck, "concept=market_structure"},
	{"nothing to do", "/quiz/drill", drillNothingToDo, ""},
	{"three steps", "/quiz/drill?concept=market_structure", drillThreeSteps, "quiz-41"},
	{"concept to check", "/quiz/drill?concept=market_structure", drillOnlyToCheck, "quiz-40"},
	{"archived only", "/quiz/drill?concept=liquidity_sweep", drillArchivedOnly, ""},
	{"no question", "/quiz/drill?concept=channel", drillOthers, ""},
}

// drillMains names the list items that hold a dark button.
func drillMains(body string) (mains []string) {
	for _, item := range strings.Split(body, "<li")[1:] {
		item, _, _ = strings.Cut(item, "</li>")
		name := regexp.MustCompile(`quiz-\d+|concept=[a-z_]+`).FindString(item)
		for range strings.Count(item, "quiz-list-go-main") {
			mains = append(mains, name)
		}
	}
	return mains
}

// Without its script the page holds every prompt whole and shows no button.
func TestQuizDrillPromptWithoutScript(t *testing.T) {
	s := drillSheet(t, drillFixture{questions: drillThreeSteps()})
	body := s.page("/quiz/drill?concept=market_structure")
	requireText(t, body, `src="/assets/quiz-list.js?v=`)
	if n := strings.Count(body, ">"+quizListLongPrompt+"</p>"); n != 2 {
		t.Errorf("whole long prompts = %d, want 2", n)
	}
	buttons := regexp.MustCompile(`(?s)<button[^>]*class="quiz-list-more"[^>]*>.*?</button>`).FindAllString(body, -1)
	if len(buttons) != 3 {
		t.Fatalf("prompt buttons = %d", len(buttons))
	}
	for _, button := range buttons {
		if opening, _, _ := strings.Cut(button, ">"); !slices.Contains(strings.Fields(opening), "hidden") {
			t.Errorf("button is not hidden as served: %s", button)
		}
		body = strings.Replace(body, button, "", 1)
	}
	rejectText(t, body, "모두 보기")
}

func TestQuizDrillHasOneDarkButton(t *testing.T) {
	type state struct {
		name, path string
		questions  []predictions.QuizDrillQuestion
		main       string
	}
	var states []state
	for _, s := range quizDrillStates {
		states = append(states, state{s.name, s.path, s.questions(), s.main})
	}
	// The question to do now is on page 2: page 1 holds neither.
	const ob = "/quiz/drill?concept=order_block&page="
	elsewhere := []predictions.QuizDrillQuestion{
		drillQ(1, "order_block", "", "r"), drillQ(2, "order_block", "", "a"), drillQ(3, "order_block", "", "r"),
		drillQ(4, "order_block", "", "o"),
	}
	// Nothing to do now: the first answer to check on the page, whatever is first.
	later := []predictions.QuizDrillQuestion{
		drillQ(1, "order_block", "", "a"), drillQ(2, "order_block", "", "r"), drillQ(3, "order_block", "", "r"),
		drillQ(4, "order_block", "", "r"), drillQ(5, "order_block", "", "a"), drillQ(6, "order_block", "", "a"),
		drillQ(7, "order_block", "", "r"),
	}
	states = append(states,
		state{"to do on another page", ob + "1", elsewhere, ""},
		state{"its page", ob + "2", elsewhere, "quiz-4"},
		state{"second to check on a later page", ob + "2", later, "quiz-5"},
		state{"only revealed on the page", ob + "3", later, ""},
	)
	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			body := drillSheet(t, drillFixture{questions: tc.questions}).page(tc.path)
			var want []string
			if tc.main != "" {
				want = []string{tc.main}
			}
			if got := drillMains(body); !slices.Equal(got, want) {
				t.Errorf("dark buttons = %q, want %q", got, want)
			}
			if n := strings.Count(body, "quiz-list-go-main") + strings.Count(body, "quiz-list-button-dark"); n != len(want) {
				t.Errorf("dark buttons on the page = %d", n)
			}
		})
	}
}

func TestQuizDrillStatusColourAndText(t *testing.T) {
	var questions []predictions.QuizDrillQuestion
	for i, state := range []string{"o", "h", "a", "r", "g", "c"} {
		questions = append(questions, drillQ(int64(i+1), "order_block", "", state))
	}
	s := drillSheet(t, drillFixture{questions: questions})
	var got []string
	row := regexp.MustCompile(`(?s)<span class="quiz-list-status (quiz-list-status-[a-z]+)">.*?</svg><strong>(.*?)</strong>`)
	for _, page := range []string{"1", "2"} {
		for _, m := range row.FindAllStringSubmatch(s.page("/quiz/drill?concept=order_block&page="+page), -1) {
			got = append(got, m[1]+" "+m[2])
		}
	}
	want := []string{
		"quiz-list-status-open 답하지 않음",
		"quiz-list-status-partial 답함(1/2문항)",
		"quiz-list-status-full 답함(2/2문항)",
		"quiz-list-status-revealed 공개됨",
		"quiz-list-status-graded 채점 완료",
		"quiz-list-status-correct 정답",
	}
	if !slices.Equal(got, want) {
		t.Errorf("statuses = %q, want %q", got, want)
	}
	css, err := files.ReadFile("assets/quiz.css")
	if err != nil {
		t.Fatal(err)
	}
	var green []string
	for _, m := range regexp.MustCompile(`([^{}]*)\{([^{}]*)\}`).FindAllStringSubmatch(string(css), -1) {
		if strings.Contains(m[1], "quiz-list-status") && strings.Contains(m[2], "var(--ok)") {
			green = append(green, strings.TrimSpace(m[1]))
		}
	}
	if want := []string{".quiz-drill-page .quiz-list-status-correct"}; !slices.Equal(green, want) {
		t.Errorf("green status rules = %q, want %q", green, want)
	}
}

func TestQuizDrillNumbersFollowTheLearningOrder(t *testing.T) {
	number := map[string]int{}
	for i, concept := range predictions.QuizDrillConcepts() {
		number[concept] = i + 1
	}
	// fvg, half answered, is shown first; then live, resting and unused ones.
	store := drillFixture{questions: []predictions.QuizDrillQuestion{
		drillQ(1, "basics", "", "o"), drillQ(2, "fvg", "", "h"), drillQ(3, "trap", "", "r"),
	}}
	s := drillSheet(t, store)
	body := s.page("/quiz/drill")
	var shown []string
	for _, m := range regexp.MustCompile(`(?s)concept=([a-z_]+)">.*?<span class="quiz-drill-number">(\d+)</span>`).FindAllStringSubmatch(body, -1) {
		shown = append(shown, m[1])
		if m[2] != strconv.Itoa(number[m[1]]) {
			t.Errorf("%s is numbered %s, want %d", m[1], m[2], number[m[1]])
		}
	}
	if len(shown) != 18 || shown[0] != "fvg" || shown[1] != "basics" {
		t.Errorf("cards = %q", shown)
	}
	for concept, n := range number {
		requireText(t, s.page("/quiz/drill?concept="+concept), fmt.Sprintf(`<h2><span class="quiz-drill-number">%d</span> <span>%s</span></h2>`,
			n, predictions.QuizDrillConceptName(concept)))
	}
}

func TestQuizDrillPageLinksNameTheirCounts(t *testing.T) {
	for _, total := range []int{4, 6, 7} {
		s := drillSheet(t, drillFixture{questions: drillMany(1, total, "order_block", "o")})
		var pages []string
		var rows []int
		for number := 1; (number-1)*quizDrillPageSize < total; number++ {
			body := s.page(fmt.Sprintf("/quiz/drill?concept=order_block&page=%d", number))
			pages, rows = append(pages, drillText(body)), append(rows, strings.Count(body, `<li id="quiz-`))
		}
		link := regexp.MustCompile(`(이전|다음) 문제 \d+개`)
		for i, page := range pages {
			var want []string
			if i > 0 {
				want = append(want, fmt.Sprintf("이전 문제 %d개", rows[i-1]))
			}
			if i+1 < len(pages) {
				want = append(want, fmt.Sprintf("다음 문제 %d개", rows[i+1]))
			}
			if got := link.FindAllString(page, -1); !slices.Equal(got, want) {
				t.Errorf("%d questions, page %d: links %q, want %q", total, i+1, got, want)
			}
		}
	}
}

func TestQuizDrillNotes(t *testing.T) {
	const (
		first   = "문제, 답한 문제, 연속 정답은 보관한 문제까지 센 수입니다."
		unused  = "문제, 답한 문제, 연속 정답이 모두 0개입니다."
		concept = "보관한 문제까지 센 수입니다."
	)
	for _, tc := range quizDrillStates {
		t.Run(tc.name, func(t *testing.T) {
			body := drillSheet(t, drillFixture{questions: tc.questions()}).page(tc.path)
			text := drillText(body)
			selected := strings.Contains(tc.path, "?concept=")
			// The note on the list's first group, when it is the one with something left.
			beside := regexp.MustCompile(`<h2>(풀 문제가 있는|답을 확인할) 개념 \(\d+\)</h2><p>` + first + `</p>`)
			live := !selected && tc.name != "nothing to do"
			if got := strings.Count(text, first); got != map[bool]int{true: 1}[live] || beside.MatchString(body) != live {
				t.Errorf("first group's note: %d, beside its heading %v", got, beside.MatchString(body))
			}
			want := 0
			if !selected {
				want = 1
				if !regexp.MustCompile(`<h2>아직 문제가 없는 개념 \(\d+\)</h2><p>` + unused + `</p>`).MatchString(body) {
					t.Error("the unused note is not beside its heading")
				}
			}
			if got := strings.Count(text, unused); got != want {
				t.Errorf("unused notes = %d, want %d", got, want)
			}
			want = 0
			if selected {
				want = 1
				under := regexp.MustCompile(`(?s)<p class="quiz-drill-counts">[^<]*</p>\s*<p class="quiz-drill-note">` + concept + `</p>`)
				if !under.MatchString(body) {
					t.Error("the concept's note is not under its counts")
				}
			}
			if got := strings.Count(body, `class="quiz-drill-note"`); got != want {
				t.Errorf("concept notes = %d, want %d", got, want)
			}
		})
	}
}
