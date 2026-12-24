package board

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizListText is a page's markup without its tags.
func quizListText(body string) string {
	return regexp.MustCompile(`<[^>]*>`).ReplaceAllString(body, "")
}

const (
	quizListOneLine = "마지막 봉을 고르세요."
	// Long enough to pass two lines in the widest column, whatever the font.
	quizListLongPrompt = "표시한 기간의 봉을 보고 아래 물음에 차례로 답해 주세요. 앞쪽 봉은 더 불러와도 됩니다. 답은 저장한 뒤에도 공개하기 전까지 고칠 수 있습니다.\n" +
		"1) 가장 뚜렷한 구간 하나를 고르세요.\n2) 그 구간의 위쪽 가격과 아래쪽 가격을 적으세요.\n3) 앞으로의 방향을 예상해 주세요. (위·아래·옆)"
	quizListLongSymbol = "BINANCE:1000000VERYLONGSYMBOLNAMEUSDTPERPETUAL"
	quizListLongAuthor = "an_author_with_a_very_long_name_that_has_no_space_to_break_at"
)

// quizListStore is a board of list rows with one stored answer set a question.
type quizListStore struct {
	archiveBoardFixture
	details map[int64]predictions.QuizDetail
}

func (s *quizListStore) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	detail, ok := s.details[id]
	if !ok {
		return predictions.QuizDetail{}, errors.New("fixture read failure")
	}
	return detail, nil
}

// quizListScored has items of which the first answered ones are correct or
// not, and the rest unanswered.
func quizListScored(items, correct, answered int) predictions.QuizDetail {
	d := predictions.QuizDetail{RevealedAt: &quizCutoff}
	for seq := 1; seq <= items; seq++ {
		d.Items = append(d.Items, predictions.QuizItemRow{Seq: seq, Kind: predictions.QuizFree})
		if seq > answered {
			continue
		}
		result := predictions.ResultIncorrect
		if seq <= correct {
			result = predictions.ResultCorrect
		}
		d.Answers = append(d.Answers, predictions.QuizAnswerRow{ID: int64(seq), ItemSeq: seq, Answer: json.RawMessage(`{"text":"a"}`)})
		d.Grades = append(d.Grades, predictions.QuizGradeRow{AnswerID: int64(seq), ItemSeq: seq, Result: result})
	}
	return d
}

func quizListQuestion(id int64, symbol string, items, answered int, prompt string) predictions.QuizSummary {
	return predictions.QuizSummary{ID: id, Symbol: symbol, TF: "4h", CutoffAt: quizCutoff.Add(time.Duration(id) * time.Hour),
		Author: "sample", ItemCount: items, AnsweredItems: answered, Prompt: prompt}
}

// quizListBoard has every tab: a half-answered question, more unanswered ones
// than a page shows, two fully answered ones, revealed and archived ones.
func quizListBoard() *quizListStore {
	s := &quizListStore{details: map[int64]predictions.QuizDetail{
		32: quizListScored(3, 2, 2), 31: quizListScored(3, 0, 3),
	}}
	half := quizListQuestion(36, "BINANCE:BTCUSDT", 4, 2, quizListLongPrompt)
	half.LastAnsweredAt = &quizCutoff
	priced := quizListQuestion(39, "UPBIT:BTCKRW", 2, 0, quizListLongPrompt)
	for seq := 1; seq <= 5; seq++ {
		priced.FirstHitLevels = append(priced.FirstHitLevels,
			predictions.QuizFirstHitLevels{Seq: seq, Entry: "158500000", Stop: "153500000", Target: "168500000"})
	}
	long := quizListQuestion(38, quizListLongSymbol, 1, 0, quizListOneLine)
	long.Author = quizListLongAuthor
	s.rows = []predictions.QuizSummary{half, priced, long}
	for id := int64(9); id <= 29; id++ {
		s.rows = append(s.rows, quizListQuestion(id, "BINANCE:ETHUSDT", 1, 0, quizListOneLine))
	}
	s.rows = append(s.rows,
		quizListQuestion(34, "BINANCE:ETHUSDT", 2, 2, quizListLongPrompt),
		quizListQuestion(33, "BINANCE:ETHUSDT", 1, 1, quizListOneLine))
	for id, symbol := range map[int64]string{32: quizListLongSymbol, 31: "BINANCE:BTCUSDT", 30: "UPBIT:BTCKRW"} {
		q := quizListQuestion(id, symbol, 3, 3, quizListLongPrompt)
		q.RevealedAt = &quizCutoff
		s.rows = append(s.rows, q)
	}
	replacement := int64(38)
	for id, state := range map[int64]predictions.QuizArchiveState{
		6: {Reason: "replaced", ReplacedBy: &replacement}, 5: {Reason: "repeat"}, 4: {Reason: "operator_request"},
	} {
		q := quizListQuestion(id, "BINANCE:SOLUSDT", 1, 0, quizListLongPrompt)
		q.Archive = &state
		s.rows = append(s.rows, q)
	}
	return s
}

// quizListOnlyAnswered has nothing left to answer and nothing revealed yet.
func quizListOnlyAnswered() *quizListStore {
	s := &quizListStore{}
	for id := int64(1); id <= 3; id++ {
		s.rows = append(s.rows, quizListQuestion(id, "BINANCE:ETHUSDT", 2, 2, quizListLongPrompt))
	}
	return s
}

// quizListStates are the list states the look is checked in. main is the row
// with the dark button, or 0.
var quizListStates = []struct {
	name, path string
	store      func() *quizListStore
	main       int64
}{
	{"open", "/quiz", quizListBoard, 36},
	{"revealed", "/quiz?tab=revealed", quizListBoard, 0},
	{"archived", "/quiz?tab=archived", quizListBoard, 0},
	{"filtered empty", "/quiz?symbol=BINANCE%3ASOLUSDT", quizListBoard, 0},
	{"no questions", "/quiz", func() *quizListStore { return &quizListStore{} }, 0},
	{"only answered", "/quiz", quizListOnlyAnswered, 3},
}

// Without its script the page holds every prompt whole and shows no button: the
// button is hidden as served, and only the script's class cuts a prompt.
func TestQuizListPromptWithoutScript(t *testing.T) {
	body := newQuizListSheet(t, quizListBoard()).page("/quiz")
	requireText(t, body, quizListLongPrompt, `src="/assets/quiz-list.js?v=`)
	buttons := regexp.MustCompile(`(?s)<button[^>]*class="quiz-list-more"[^>]*>.*?</button>`).FindAllString(body, -1)
	if len(buttons) != 22 { // twenty rows and the two answered ones
		t.Fatalf("prompt buttons = %d", len(buttons))
	}
	for _, button := range buttons {
		if opening, _, _ := strings.Cut(button, ">"); !slices.Contains(strings.Fields(opening), "hidden") {
			t.Errorf("button is not hidden as served: %s", button)
		}
		body = strings.Replace(body, button, "", 1)
	}
	rejectText(t, body, "모두 보기")
	css, err := files.ReadFile("assets/quiz.css")
	if err != nil {
		t.Fatal(err)
	}
	cuts := 0
	for _, line := range strings.Split(string(css), "\n") {
		if strings.Contains(line, "line-clamp") {
			cuts++
			if !strings.HasPrefix(line, ".quiz-list-clip ") {
				t.Errorf("a prompt is cut without the script: %s", line)
			}
		}
	}
	if cuts != 1 {
		t.Errorf("line-clamp rules = %d", cuts)
	}
}

func TestQuizListHasOneMainRowAction(t *testing.T) {
	states := slices.Clone(quizListStates)
	// A filter or a chosen order takes the recommendation and its dark button.
	chosen := states[0]
	chosen.name, chosen.path, chosen.main = "chosen order", "/quiz?sort=new", 0
	// The answered group also stands alone when a filter leaves only it.
	alone := states[0]
	alone.name, alone.path, alone.main = "answered status with a half answered row", "/quiz?status=answered", 0
	states = append(states, chosen, alone)
	for _, tc := range states {
		t.Run(tc.name, func(t *testing.T) {
			body := newQuizListSheet(t, tc.store()).page(tc.path)
			var got []int64
			for _, row := range strings.Split(body, `<li id="quiz-`)[1:] {
				raw, _, _ := strings.Cut(row, `"`)
				id, err := strconv.ParseInt(raw, 10, 64)
				if err != nil {
					t.Fatal(err)
				}
				for range strings.Count(row, "quiz-list-go-main") {
					got = append(got, id)
				}
			}
			var want []int64
			if tc.main != 0 {
				want = []int64{tc.main}
			}
			if !slices.Equal(got, want) || strings.Count(body, "quiz-list-go-main") != len(want) {
				t.Errorf("dark row actions = %v, want %v", got, want)
			}
		})
	}
}

func TestQuizListFilterControl(t *testing.T) {
	const (
		closed = `<details class="quiz-list-tools">`
		open   = `<details class="quiz-list-tools" open>`
	)
	empty := &quizListStore{}
	empty.rows = []predictions.QuizSummary{quizListQuestion(1, "BINANCE:BTCUSDT", 1, 0, quizListOneLine)}
	for _, tc := range []struct{ path, want string }{
		{"/quiz", closed},
		{"/quiz?tab=revealed", closed},
		{"/quiz?symbol=&tf=&status=&sort=todo", closed},
		{"/quiz?tab=revealed&sort=new", closed},
		{"/quiz?show=40", closed},
		{"/quiz?symbol=BINANCE%3ABTCUSDT", open},
		{"/quiz?tf=4h", open},
		{"/quiz?status=open", open},
		{"/quiz?tab=archived&status=repeat", open},
		{"/quiz?sort=new", open},
		{"/quiz?tab=archived&sort=old", open},
	} {
		body := newQuizListSheet(t, quizListBoard()).page(tc.path)
		if !strings.Contains(body, tc.want) || strings.Count(body, "quiz-list-tools") != 1 {
			t.Errorf("%s: filter control is not %s", tc.path, tc.want)
		}
		requireText(t, body, `action="/quiz/open"`)
	}
	// An empty tab keeps the control only when a filter is there to undo.
	for _, path := range []string{"/quiz?tab=revealed", "/quiz?tab=archived", "/quiz?tab=archived&sort=old"} {
		body := newQuizListSheet(t, empty).page(path)
		rejectText(t, body, "quiz-list-tools", `action="/quiz/open"`, "번호로 열기")
	}
	requireText(t, newQuizListSheet(t, empty).page("/quiz?tab=revealed&tf=1h"), open, "조건에 맞는 문제가 없습니다")
	rejectText(t, newQuizListSheet(t, &quizListStore{}).page("/quiz"), "quiz-list-tools", "번호로 열기")
}

func TestQuizListStatusColourAndText(t *testing.T) {
	body := newQuizListSheet(t, quizListBoard()).page("/quiz?tab=revealed")
	requireText(t, body,
		`<span class="quiz-list-right quiz-list-ok">맞음 2/3</span>`,
		`<span class="quiz-list-right">맞음 0/3</span>`)
	if n := strings.Count(body, "quiz-list-ok"); n != 1 {
		t.Errorf("green parts = %d", n)
	}
	statuses := func(body string) []string {
		var out []string
		for _, m := range regexp.MustCompile(`(?s)</svg><strong>(.*?)</strong></span>`).FindAllStringSubmatch(body, -1) {
			out = append(out, quizListText(m[1]))
		}
		return out
	}
	got, want := statuses(body), []string{"공개됨 · 맞음 2/3 · 답 없음 1", "공개됨 · 맞음 0/3", quizScoreUnavailable}
	if !slices.Equal(got, want) {
		t.Errorf("revealed statuses = %q, want %q", got, want)
	}
	open := statuses(newQuizListSheet(t, quizListBoard()).page("/quiz?show=40"))
	for _, want := range []string{"답하지 않음", "답함(2/4문항)", "답함(2/2문항)", "답함(1/1문항)"} {
		if !slices.Contains(open, want) {
			t.Errorf("open statuses lack %q: %q", want, open)
		}
	}
}
