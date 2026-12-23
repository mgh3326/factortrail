package predictions

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

// firstHitQuiz is a resolved question with two outcome_guess items that declare
// the same long levels (entry 100, stop 98, target 106) and keep the direction
// in the key. Synthetic data only.
func firstHitQuiz(cutoff time.Time) QuizQuestion {
	evidence := json.RawMessage(`{"anchors":[{"bar_open_at":"` + cutoff.Add(-10*time.Hour).Format(time.RFC3339) + `"}]}`)
	item := func(concept string) QuizItem {
		return QuizItem{Concept: concept, Kind: QuizOutcomeGuess, AnswerKey: json.RawMessage(`{"direction":"up"}`),
			FirstHit: json.RawMessage(`{"entry":"100","stop":"98","target":"106"}`), Evidence: evidence, Explanation: "x"}
	}
	return QuizQuestion{
		Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: cutoff, OutcomeUntil: cutoff.Add(5 * time.Hour),
		Mode: QuizResolved, Prompt: "q1", RoundKey: "hk9308", Items: []QuizItem{item("channel"), item("fakeout")},
	}
}

// firstHitBars is the stored chart of the window: the entry fills in the first
// bar, the stop is reached in the second, and the rest stay between the levels.
func firstHitBars(cutoff time.Time) BarLookup {
	return func(_ context.Context, symbol, tf string, from, until time.Time) ([]QuizBar, error) {
		if symbol != "UPBIT:BTCKRW" || tf != "1h" {
			return nil, nil
		}
		var bars []QuizBar
		for open := from; open.Before(until); open = open.Add(time.Hour) {
			switch open.Sub(cutoff) {
			case 0:
				bars = append(bars, QuizBar{Low: "99", High: "103"})
			case time.Hour:
				bars = append(bars, QuizBar{Low: "97", High: "104"})
			default:
				bars = append(bars, QuizBar{Low: "101", High: "102"})
			}
		}
		return bars, nil
	}
}

// TestQuizFirstHitRevealGradesFromStoredBars: the reveal decides each declared
// part from the stored bars of the window and grades the answers against it.
// Without a bar lookup the reveal fails and writes nothing.
func TestQuizFirstHitRevealGradesFromStoredBars(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, firstHitQuiz(cutoff))
	id := saved.Question.ID

	if got := saved.View().Items[0].Ask.Fields; len(got) != 2 || got[1] != "first_hit" {
		t.Fatalf("the answer form asks %v, want direction and first_hit", got)
	}
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 1, AnsweredBy: AnsweredByClaudeForOperator,
		Answer: json.RawMessage(`{"direction":"up","first_hit":"stop"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 2, AnsweredBy: AnsweredByClaudeForOperator,
		Answer: json.RawMessage(`{"direction":"up","first_hit":"target"}`)}); err != nil {
		t.Fatal(err)
	}

	if _, _, err := s.RevealQuizQuestion(ctx, id); err == nil {
		t.Fatal("reveal without a bar lookup succeeded")
	}
	if d, err := s.QuizQuestionByID(ctx, id); err != nil || d.RevealedAt != nil || len(d.Grades) != 0 {
		t.Fatalf("a failed reveal wrote: revealed=%v grades=%d err=%v", d.RevealedAt != nil, len(d.Grades), err)
	}
	lookupErr := func(context.Context, string, string, time.Time, time.Time) ([]QuizBar, error) {
		return nil, errors.New("store down")
	}
	if _, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, lookupErr), id); err == nil {
		t.Fatal("reveal after lookup error succeeded")
	}
	if d, err := s.QuizQuestionByID(ctx, id); err != nil || d.RevealedAt != nil || len(d.Grades) != 0 {
		t.Fatalf("lookup error wrote a reveal: revealed=%v grades=%d err=%v", d.RevealedAt != nil, len(d.Grades), err)
	}

	revealed, now, err := s.RevealQuizQuestion(WithBarLookup(ctx, firstHitBars(cutoff)), id)
	if err != nil || !now {
		t.Fatalf("reveal = %v %v", now, err)
	}
	results := map[int]string{}
	for _, g := range revealed.Grades {
		results[g.ItemSeq] = g.Result
	}
	if results[1] != ResultCorrect || results[2] != ResultPartial {
		t.Errorf("grades = %v, want stop correct and target partial (direction only)", results)
	}
	// Postgres stores jsonb with its own key order, so compare the decoded levels.
	var levels firstHitDecl
	if err := json.Unmarshal(revealed.View().Items[0].FirstHit, &levels); err != nil || levels != (firstHitDecl{Entry: "100", Stop: "98", Target: "106"}) {
		t.Errorf("revealed first_hit_levels = %s, %v", revealed.View().Items[0].FirstHit, err)
	}
}

// TestQuizFirstHitMissingBarsStayUngraded: a window with a bar the stored chart
// does not hold reveals, and grades its first_hit parts ungraded rather than
// none.
func TestQuizFirstHitMissingBarsStayUngraded(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saved := saveQuiz(t, s, firstHitQuiz(cutoff))
	id := saved.Question.ID
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 1, AnsweredBy: AnsweredByClaudeForOperator,
		Answer: json.RawMessage(`{"direction":"up","first_hit":"none"}`)}); err != nil {
		t.Fatal(err)
	}
	gap := func(context.Context, string, string, time.Time, time.Time) ([]QuizBar, error) {
		return []QuizBar{{Low: "99", High: "103"}, {}, {Low: "101", High: "102"}, {Low: "101", High: "102"}, {Low: "101", High: "102"}}, nil
	}
	revealed, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, gap), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(revealed.Grades) != 1 || revealed.Grades[0].Result != ResultUngraded {
		t.Errorf("grades = %+v, want one ungraded", revealed.Grades)
	}
}

func TestQuizFirstHitMissingReaderLeavesRevealAndGradesUnwritten(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	saveWithAnswer := func(q QuizQuestion) int64 {
		t.Helper()
		id := saveQuiz(t, s, q).Question.ID
		if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 1, AnsweredBy: AnsweredByClaudeForOperator,
			Answer: json.RawMessage(`{"direction":"up","first_hit":"stop"}`)}); err != nil {
			t.Fatal(err)
		}
		return id
	}

	q := firstHitQuiz(cutoff)
	id := saveWithAnswer(q)
	var missing *MissingQuizBarReaderError
	if _, wrote, err := s.RevealQuizQuestion(ctx, id); !errors.As(err, &missing) || missing.Exchange != "UPBIT" || wrote {
		t.Errorf("reveal without a reader: wrote=%v err=%v", wrote, err)
	}
	if reveals, grades := countRows(t, s, "quiz_reveals"), countRows(t, s, "quiz_grades"); reveals != 0 || grades != 0 {
		t.Fatalf("missing reader left %d reveals and %d grades", reveals, grades)
	}
	detail, wrote, err := s.RevealQuizQuestion(WithBarLookup(ctx, firstHitBars(cutoff)), id)
	if err != nil || !wrote || detail.RevealedAt == nil || len(detail.Grades) != 1 || detail.Grades[0].Result != ResultCorrect {
		t.Fatalf("retry with reader: wrote=%v grades=%+v err=%v", wrote, detail.Grades, err)
	}

	q.OutcomeUntil = q.CutoffAt
	q.Prompt = "empty first-hit window"
	id = saveWithAnswer(q)
	detail, wrote, err = s.RevealQuizQuestion(ctx, id)
	if err != nil || !wrote || detail.RevealedAt == nil || len(detail.Grades) != 1 || detail.Grades[0].Result != ResultUngraded {
		t.Fatalf("empty window without a lookup: wrote=%v grades=%+v err=%v", wrote, detail.Grades, err)
	}
}
