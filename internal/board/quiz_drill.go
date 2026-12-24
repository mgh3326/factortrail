package board

import (
	"cmp"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type quizDrillStore interface {
	ListQuizDrillQuestions(context.Context, []string) ([]predictions.QuizDrillQuestion, error)
}

// quizDrillConcept is one concept as the drill shows it. Number is its place in
// the learning order, from 1. Due and Check are the emphasised counts, Tag is for
// a concept with nothing left to solve, and Next, Action, Label and Reason are
// for one with something left. Main marks the card with the page's dark button.
type quizDrillConcept struct {
	ID, Name, Counts string
	Number           int
	Due, Check       string
	Tag              string
	Next, Action     string
	Label, Reason    string
	Main             bool
}

// quizDrillGroup is one of the concept list's groups: live has something left to
// solve or check, resting has nothing left, and unused has no question.
type quizDrillGroup struct {
	Kind, Heading, Note string
	Concepts            []quizDrillConcept
}

// quizDrillQuestion is one question of the selected concept. StepNumber is 0
// without a step. Mark is the status kind: open, partial, full, revealed, graded
// or correct.
type quizDrillQuestion struct {
	ID                     int64
	ItemCount, StepNumber  int
	Prompt, Symbol, TFText string
	StepName               string
	State, Action, Mark    string
	Current                bool // the question to do now
	Muted, Main            bool // revealed, and holding the page's dark button
	Resume                 string
}

// quizDrillPage is the concept list when Selected is nil, and one concept's
// questions otherwise. Groups are the concept cards below either. PreviousCount
// and NextCount are the questions on the neighbouring pages.
type quizDrillPage struct {
	Idle                     bool // no concept has anything left to solve or check
	Selected                 *quizDrillConcept
	Questions                []quizDrillQuestion
	Notice, NoticeDetail     string
	Position                 string
	Previous, Next           int
	PreviousCount, NextCount int
	Groups                   []quizDrillGroup
}

const quizDrillPageSize = 3

// quizDrillSteps are the drill steps in the order one round asks them.
var quizDrillSteps = []struct{ step, name string }{
	{predictions.QuizDrillShape, "형태 찾기"},
	{predictions.QuizDrillStop, "손절가 정하기"},
	{predictions.QuizDrillTP1, "첫 목표가 정하기"},
}

// quizDrillStepIndex is step's place in a round, or -1 without a step.
func quizDrillStepIndex(step string) int {
	for i, s := range quizDrillSteps {
		if s.step == step {
			return i
		}
	}
	return -1
}

// quizDrillRounds orders one concept's questions: each step's questions are
// numbered by id, a round takes one of each step, and questions without a step
// come last by id.
func quizDrillRounds(questions []predictions.QuizDrillQuestion) {
	slices.SortFunc(questions, func(a, b predictions.QuizDrillQuestion) int { return cmp.Compare(a.ID, b.ID) })
	rounds, seen := make(map[int64]int, len(questions)), make(map[string]int)
	for _, q := range questions {
		if quizDrillStepIndex(q.Step) < 0 {
			rounds[q.ID] = math.MaxInt
			continue
		}
		rounds[q.ID] = seen[q.Step]
		seen[q.Step]++
	}
	slices.SortStableFunc(questions, func(a, b predictions.QuizDrillQuestion) int {
		return cmp.Or(cmp.Compare(rounds[a.ID], rounds[b.ID]),
			cmp.Compare(quizDrillStepIndex(a.Step), quizDrillStepIndex(b.Step)))
	})
}

// quizDrillTally is what the drill knows about one concept. total, archived,
// answered and streak count archived questions too; the rest leaves them out.
type quizDrillTally struct {
	concept                           string
	number                            int // place in the learning order, from 1
	total, archived, answered, streak int
	todo, confirm                     int  // unrevealed: still to answer, and fully answered
	partly                            bool // a question to answer is partly answered
	begun                             bool // a question is fully answered or revealed
	open                              []predictions.QuizDrillQuestion
	current                           *predictions.QuizDrillQuestion // the one to do now
}

func quizDrillAnswerTime(q predictions.QuizDrillQuestion) time.Time {
	if q.LastAnsweredAt != nil {
		return *q.LastAnsweredAt
	}
	return time.Time{}
}

// tallyQuizDrill reads one concept from the store's rows, which come latest
// answer first.
func tallyQuizDrill(concept string, questions []predictions.QuizDrillQuestion) quizDrillTally {
	t := quizDrillTally{concept: concept}
	streakOpen := true
	for _, q := range questions {
		if q.Concept != concept {
			continue
		}
		t.total++
		if q.Answered {
			t.answered++
		}
		// Pending and ungraded questions do not affect the streak.
		if q.Graded && streakOpen {
			if q.Correct {
				t.streak++
			} else {
				streakOpen = false
			}
		}
		if q.Archived {
			t.archived++
			continue
		}
		t.open = append(t.open, q)
		switch {
		case q.Revealed:
			t.begun = true
		case q.Answered:
			t.begun = true
			t.confirm++
		default:
			t.todo++
			if q.AnsweredItems > 0 {
				t.partly = true
				if t.current == nil || quizDrillAnswerTime(q).After(quizDrillAnswerTime(*t.current)) {
					t.current = &q
				}
			}
		}
	}
	quizDrillRounds(t.open)
	if t.current == nil {
		i := slices.IndexFunc(t.open, func(q predictions.QuizDrillQuestion) bool {
			return !q.Revealed && !q.Answered
		})
		if i >= 0 {
			t.current = &t.open[i]
		}
	}
	return t
}

func (t quizDrillTally) live() bool { return t.todo+t.confirm > 0 }

// rank orders the concepts to do now, lowest first: one left half answered, one
// already begun, one with a question to answer, then one only to check.
func (t quizDrillTally) rank() int {
	switch {
	case t.partly:
		return 0
	case t.todo > 0 && t.begun:
		return 1
	case t.todo > 0:
		return 2
	default:
		return 3
	}
}

var quizDrillRanks = [...]struct{ label, reason, action string }{
	{"지금 연습할 개념", "답하다 만 문제가 있는 개념", "이어서 연습하기"},
	{"지금 연습할 개념", "이미 시작한 개념", "이어서 연습하기"},
	{"지금 연습할 개념", "배우는 순서에서 가장 앞", "연습하기"},
	{"지금 확인할 개념", "모두 답했습니다", "답 확인하기"},
}

func (t quizDrillTally) card() quizDrillConcept {
	questions := fmt.Sprintf("문제 %d개", t.total)
	switch {
	case t.archived == 0:
	case t.archived == t.total:
		questions = fmt.Sprintf("보관 %d개", t.archived)
	default:
		questions += fmt.Sprintf("(보관 %d개)", t.archived)
	}
	card := quizDrillConcept{ID: t.concept, Number: t.number, Name: predictions.QuizDrillConceptName(t.concept),
		Counts: fmt.Sprintf("%s · 답한 문제 %d개 · 연속 정답 %d개", questions, t.answered, t.streak)}
	if t.todo > 0 {
		card.Due = fmt.Sprintf("답할 문제 %d개", t.todo)
	}
	if t.confirm > 0 {
		card.Check = fmt.Sprintf("답 확인 %d개 · 공개 전", t.confirm)
	}
	return card
}

func (t quizDrillTally) liveCard() quizDrillConcept {
	card := t.card()
	card.Action = quizDrillRanks[t.rank()].action
	if t.todo > 0 {
		step := "단계 없는 문제"
		if i := quizDrillStepIndex(t.current.Step); i >= 0 {
			step = fmt.Sprintf("%d단계 %s", i+1, quizDrillSteps[i].name)
		}
		card.Next = "다음: " + step
	}
	return card
}

// quizDrillLiveGroup is the concepts with something left, in the order given.
// other marks the ones listed beside a selected concept.
func quizDrillLiveGroup(tallies []quizDrillTally, other string) quizDrillGroup {
	heading := "답을 확인할 "
	if slices.ContainsFunc(tallies, func(t quizDrillTally) bool { return t.todo > 0 }) {
		heading = "풀 문제가 있는 "
	}
	group := quizDrillGroup{Kind: "live", Heading: fmt.Sprintf("%s%s개념 (%d)", heading, other, len(tallies))}
	for _, t := range tallies {
		group.Concepts = append(group.Concepts, t.liveCard())
	}
	return group
}

func quizDrillQuestionRow(q predictions.QuizDrillQuestion) quizDrillQuestion {
	row := quizDrillQuestion{ID: q.ID, ItemCount: q.Items, Prompt: q.Prompt, Symbol: q.Symbol,
		TFText: quizText(quizTFText, q.TF), StepName: "단계 없음", Mark: "open", Muted: q.Revealed}
	if i := quizDrillStepIndex(q.Step); i >= 0 {
		row.StepNumber, row.StepName = i+1, quizDrillSteps[i].name
	}
	row.State, row.Action = quizProgressWords(q.Revealed, q.AnsweredItems, q.Items)
	switch {
	case q.Revealed:
		row.Mark = "revealed"
	case q.Answered:
		row.Mark, row.Action = "full", "답 확인하기"
	case q.AnsweredItems > 0:
		row.Mark = "partial"
	}
	switch {
	case q.Correct:
		row.State, row.Action, row.Mark = "정답", "결과 보기", "correct"
	case q.Graded:
		row.State, row.Action, row.Mark = "채점 완료", "결과 보기", "graded"
	}
	return row
}

// buildQuizDrill is the whole drill page from the store's rows. selected is a
// concept id or "" for the list, and number is the page asked for, or 0 to open
// the one holding the question to do now. ok is false for a page past the end.
func buildQuizDrill(questions []predictions.QuizDrillQuestion, selected string, number int) (page quizDrillPage, ok bool) {
	var live, resting, unused []quizDrillTally
	var chosen quizDrillTally
	for i, concept := range predictions.QuizDrillConcepts() {
		t := tallyQuizDrill(concept, questions)
		t.number = i + 1
		switch {
		case concept == selected:
			chosen = t
		case t.live():
			live = append(live, t)
		case t.total > 0:
			resting = append(resting, t)
		default:
			unused = append(unused, t)
		}
	}
	if selected == "" {
		page.Idle = len(live) == 0
		if len(live) > 0 {
			// The concept to do now leads; the rest keep the learning order.
			now := slices.MinFunc(live, func(a, b quizDrillTally) int { return cmp.Compare(a.rank(), b.rank()) })
			i := slices.IndexFunc(live, func(t quizDrillTally) bool { return t.concept == now.concept })
			live = slices.Insert(slices.Delete(live, i, i+1), 0, now)
			group := quizDrillLiveGroup(live, "")
			group.Concepts[0].Label, group.Concepts[0].Reason = quizDrillRanks[now.rank()].label, quizDrillRanks[now.rank()].reason
			group.Concepts[0].Main = true
			group.Note = "문제, 답한 문제, 연속 정답은 보관한 문제까지 센 수입니다."
			page.Groups = append(page.Groups, group)
		}
		if len(resting) > 0 {
			group := quizDrillGroup{Kind: "resting", Heading: fmt.Sprintf("지금 풀 문제가 없는 개념 (%d)", len(resting))}
			for _, t := range resting {
				card := t.card()
				card.Tag = "풀 문제 모두 공개함"
				if t.archived == t.total {
					card.Tag = "보관한 문제만"
				}
				group.Concepts = append(group.Concepts, card)
			}
			page.Groups = append(page.Groups, group)
		}
		if len(unused) > 0 {
			group := quizDrillGroup{Kind: "unused", Heading: fmt.Sprintf("아직 문제가 없는 개념 (%d)", len(unused)),
				Note: "문제, 답한 문제, 연속 정답이 모두 0개입니다."}
			for _, t := range unused {
				group.Concepts = append(group.Concepts, t.card())
			}
			page.Groups = append(page.Groups, group)
		}
		return page, true
	}

	count := len(chosen.open)
	if number == 0 {
		number = 1
		if chosen.current != nil {
			i := slices.IndexFunc(chosen.open, func(q predictions.QuizDrillQuestion) bool { return q.ID == chosen.current.ID })
			number = i/quizDrillPageSize + 1
		}
	}
	if number-1 > max(0, count-1)/quizDrillPageSize {
		return quizDrillPage{}, false
	}
	card := chosen.card()
	page.Selected = &card
	switch {
	case chosen.total == 0:
		page.Notice = "이 개념에 저장된 문제가 없습니다."
	case count == 0:
		page.Notice, page.NoticeDetail = "지금 풀 수 있는 문제가 없습니다.", "보관한 문제만 있습니다."
	}
	start := (number - 1) * quizDrillPageSize
	end := min(start+quizDrillPageSize, count)
	for _, q := range chosen.open[start:end] {
		row := quizDrillQuestionRow(q)
		if chosen.current != nil && chosen.current.ID == q.ID {
			row.Current = true
			if q.AnsweredItems > 0 {
				row.Resume = fmt.Sprintf("답하다 만 문제 · %d문항 남음", q.Items-q.AnsweredItems)
			}
		}
		page.Questions = append(page.Questions, row)
	}
	// The one dark button: the question to do now, or without one the first
	// answered question shown that is still to check.
	i := slices.IndexFunc(page.Questions, func(q quizDrillQuestion) bool {
		if chosen.current != nil {
			return q.Current
		}
		return q.Mark == "full"
	})
	if i >= 0 {
		page.Questions[i].Main = true
	}
	page.Previous = number - 1
	if page.Previous > 0 {
		page.PreviousCount = quizDrillPageSize // only the last page is short
	}
	if end < count {
		page.Next, page.NextCount = number+1, min(quizDrillPageSize, count-end)
	}
	switch {
	case count == 0:
	case count <= quizDrillPageSize:
		page.Position = fmt.Sprintf("%d개를 모두 보고 있습니다.", count)
	case start+1 == end:
		page.Position = fmt.Sprintf("보관한 문제를 뺀 %d개 가운데 %d번째", count, end)
	default:
		page.Position = fmt.Sprintf("보관한 문제를 뺀 %d개 가운데 %d~%d번째", count, start+1, end)
	}
	if len(live) > 0 {
		page.Groups = append(page.Groups, quizDrillLiveGroup(live, "다른 "))
	}
	return page, true
}

func (s server) quizDrill(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	selected := query.Get("concept")
	if selected != "" && !slices.Contains(predictions.QuizDrillConcepts(), selected) {
		http.NotFound(w, r)
		return
	}
	number := 0
	if query.Has("page") {
		raw := query.Get("page")
		var err error
		number, err = strconv.Atoi(raw)
		if err != nil || number < 1 || strconv.Itoa(number) != raw || selected == "" {
			http.NotFound(w, r)
			return
		}
	}
	store, ok := s.quiz.(quizDrillStore)
	if !ok {
		http.Error(w, "연습 문제를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	// Every concept: a selected one also lists the others with something left.
	questions, err := store.ListQuizDrillQuestions(r.Context(), predictions.QuizDrillConcepts())
	if err != nil {
		http.Error(w, "연습 문제를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	page, ok := buildQuizDrill(questions, selected, number)
	if !ok {
		http.NotFound(w, r)
		return
	}
	s.render(w, r, "quiz-drill", page, http.StatusOK)
}
