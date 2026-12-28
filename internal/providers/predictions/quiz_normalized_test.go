package predictions

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// TestNormalizedLeavesTheCallerQuestionUnchanged: Normalized returns a canonical
// copy and does not write into the question it was called on, its items, or
// the pointers and slices those items hold (hk 11278). The store normalizes the
// same question again, so a write here would show up as a second refusal.
func TestNormalizedLeavesTheCallerQuestionUnchanged(t *testing.T) {
	build := func() QuizQuestion {
		question := "  first hit of the channel?  "
		channel := quizItem("channel", QuizOutcomeGuess, `{"direction":"up"}`)
		channel.FirstHit = json.RawMessage(` {"entry":"100","stop":"98","target":"106"} `)
		channel.Question = &question
		channel.Hints = []string{" look at the stop ", "the entry fills first"}
		channel.LectureTags = []int32{3, 1}
		return testQuiz(channel, quizItem("fakeout", QuizOutcomeGuess, `{"direction":"up"}`))
	}
	q := build()
	out, err := q.Normalized()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(q, build()) {
		t.Errorf("Normalized changed the caller's question:\n got %+v\nwant %+v", q, build())
	}
	if out.Items[0].Question == nil || *out.Items[0].Question != "first hit of the channel?" {
		t.Errorf("the copy is not trimmed: %+v", out.Items[0].Question)
	}
	if len(out.Items) != 2 || string(out.Items[0].FirstHit) != `{"entry":"100","stop":"98","target":"106"}` {
		t.Errorf("the copy lost its items or first_hit: %+v", out.Items)
	}
}

// TestNormalizedRefusesFirstHitInsideEvidence: a first_hit written into evidence
// is refused with the item's message, the one a save returns when the
// declaration sits in the wrong place (hk 11278).
func TestNormalizedRefusesFirstHitInsideEvidence(t *testing.T) {
	item := quizItem("channel", QuizOutcomeGuess, `{"direction":"up"}`)
	item.Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"2026-03-01T00:00:00Z","price":"100"}],` +
		`"first_hit":{"entry":"100","stop":"98","target":"106"}}`)
	_, err := testQuiz(item).Normalized()
	if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "first_hit is declared on the item, not in its evidence") {
		t.Fatalf("evidence first_hit error = %v", err)
	}
}
