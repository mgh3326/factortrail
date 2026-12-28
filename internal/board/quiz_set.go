package board

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The order of a set (hk 11287): the open questions of one round_key whose
// first prompt lines say N/M are solved by N. The round_key stays on the server.

// quizPlaceRE is an N/M that is not part of a longer number or date.
var quizPlaceRE = regexp.MustCompile(`(?:^|[^0-9./])([0-9]{1,3})/([0-9]{1,3})(?:$|[^0-9./]|\.(?:$|[^0-9]))`)

// quizPlace is a question's N of the M of its set.
type quizPlace struct{ n, m int }

func (p quizPlace) String() string { return fmt.Sprintf("%d/%d", p.n, p.m) }

func quizPromptPlace(prompt string) (quizPlace, bool) {
	line, _, _ := strings.Cut(strings.TrimSpace(prompt), "\n")
	match := quizPlaceRE.FindStringSubmatch(line)
	if match == nil {
		return quizPlace{}, false
	}
	n, _ := strconv.Atoi(match[1])
	m, _ := strconv.Atoi(match[2])
	return quizPlace{n, m}, n >= 1 && n <= m
}

// quizIsOpen reports whether a question is on the open tab.
func quizIsOpen(q predictions.QuizSummary) bool { return q.Archive == nil && q.RevealedAt == nil }

// quizFullyAnswered reports whether an open question waits only for its reveal.
func quizFullyAnswered(q predictions.QuizSummary) bool {
	return q.ItemCount > 0 && q.AnsweredItems >= q.ItemCount
}

// quizPlaces is the place of every question of a numbered set: a round_key
// whose open questions all say N/M, with one M.
func quizPlaces(questions []predictions.QuizSummary) map[int64]quizPlace {
	places := map[int64]quizPlace{}
	totals := map[string]int{} // by round; 0 when the round is not numbered
	for _, q := range questions {
		if !quizIsOpen(q) || q.BoardRound == "" {
			continue
		}
		place, ok := quizPromptPlace(q.Prompt)
		total, seen := totals[q.BoardRound]
		switch {
		case !ok || seen && total != place.m:
			totals[q.BoardRound] = 0
		default:
			totals[q.BoardRound], places[q.ID] = place.m, place
		}
	}
	for _, q := range questions {
		if totals[q.BoardRound] == 0 {
			delete(places, q.ID)
		}
	}
	return places
}

// quizTodoCompare is 풀 순서 apart from a set's own order: partly answered
// first, the latest answer first, then the newest.
func quizTodoCompare(a, b predictions.QuizSummary) int {
	if (a.AnsweredItems > 0) != (b.AnsweredItems > 0) {
		if a.AnsweredItems > 0 {
			return -1
		}
		return 1
	}
	if a.AnsweredItems > 0 {
		if order := quizAnswerTime(b).Compare(quizAnswerTime(a)); order != 0 {
			return order
		}
	}
	return cmp.Compare(b.ID, a.ID)
}

// quizOrderSets gives the members of each numbered set the places their set
// holds in rows, by N. Every other row stays.
func quizOrderSets(rows []predictions.QuizSummary, places map[int64]quizPlace) {
	at := map[string][]int{}
	for i, q := range rows {
		if _, ok := places[q.ID]; ok {
			at[q.BoardRound] = append(at[q.BoardRound], i)
		}
	}
	for _, slots := range at {
		members := make([]predictions.QuizSummary, len(slots))
		for i, slot := range slots {
			members[i] = rows[slot]
		}
		slices.SortStableFunc(members, func(a, b predictions.QuizSummary) int { return cmp.Compare(places[a.ID].n, places[b.ID].n) })
		for i, slot := range slots {
			rows[slot] = members[i]
		}
	}
}

// quizSetNav links a question to its neighbours in its set, in 풀 순서. It holds
// question ids and the prompt's N/M, nothing of the round or an answer.
type quizSetNav struct {
	Previous, Next int64  // zero at an end
	Place          string // N/M in a numbered set
}

func quizSetNavOf(questions []predictions.QuizSummary, id int64) quizSetNav {
	here := slices.IndexFunc(questions, func(q predictions.QuizSummary) bool { return q.ID == id })
	if here < 0 || !quizIsOpen(questions[here]) || questions[here].BoardRound == "" {
		return quizSetNav{}
	}
	var main, answered []predictions.QuizSummary
	for _, q := range questions {
		switch {
		case !quizIsOpen(q) || q.BoardRound != questions[here].BoardRound:
		case quizFullyAnswered(q):
			answered = append(answered, q)
		default:
			main = append(main, q)
		}
	}
	slices.SortFunc(main, quizTodoCompare)
	slices.SortFunc(answered, func(a, b predictions.QuizSummary) int { return cmp.Compare(b.ID, a.ID) })
	set := append(main, answered...)
	// A numbered set runs by N across both groups of the list; without numbers
	// every place is zero and the list's order stays.
	places := quizPlaces(set)
	slices.SortStableFunc(set, func(a, b predictions.QuizSummary) int { return cmp.Compare(places[a.ID].n, places[b.ID].n) })
	at := slices.IndexFunc(set, func(q predictions.QuizSummary) bool { return q.ID == id })
	var nav quizSetNav
	if at > 0 {
		nav.Previous = set[at-1].ID
	}
	if at+1 < len(set) {
		nav.Next = set[at+1].ID
	}
	if place, ok := places[id]; ok {
		nav.Place = place.String()
	}
	return nav
}
