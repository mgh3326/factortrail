package predictions

import (
	"context"
	"encoding/json"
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
	return func(_ context.Context, symbol, tf string, open time.Time) (QuizBar, error) {
		if symbol != "UPBIT:BTCKRW" || tf != "1h" {
			return QuizBar{}, nil
		}
		switch open.Sub(cutoff) {
		case 0:
			return QuizBar{Low: "99", High: "103"}, nil
		case time.Hour:
			return QuizBar{Low: "97", High: "104"}, nil
		}
		return QuizBar{Low: "101", High: "102"}, nil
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
	gap := func(ctx context.Context, symbol, tf string, open time.Time) (QuizBar, error) {
		if open.Sub(cutoff) == 2*time.Hour {
			return QuizBar{}, nil
		}
		return firstHitBars(cutoff)(ctx, symbol, tf, open)
	}
	revealed, _, err := s.RevealQuizQuestion(WithBarLookup(ctx, gap), id)
	if err != nil {
		t.Fatal(err)
	}
	if len(revealed.Grades) != 1 || revealed.Grades[0].Result != ResultUngraded {
		t.Errorf("grades = %+v, want one ungraded", revealed.Grades)
	}
}
