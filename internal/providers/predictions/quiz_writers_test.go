package predictions

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestQuizWriterMetadataOnlyAfterReveal(t *testing.T) {
	round := "writer-a-round"
	q := QuizDetail{Question: QuizQuestionRow{Author: "writer-a", RoundKey: &round}}
	s := QuizSummary{Author: "writer-a", RoundKey: &round}
	check := func(view any, revealed bool) {
		t.Helper()
		data, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{`"author"`, `"round_key"`, "writer-a"} {
			if strings.Contains(string(data), key) != revealed {
				t.Fatalf("unexpected visibility of %s in %s", key, data)
			}
		}
	}
	check(q.View(), false)
	check(s.Blind(), false)
	at := time.Now()
	q.RevealedAt, s.RevealedAt = &at, &at
	check(q.View(), true)
	check(s.Blind(), true)
}

func TestQuizRequestChecksSealedOverlapAndSubmission(t *testing.T) {
	now := quizSealedTo.Add(time.Hour)
	spec := QuizRequestSpec{
		Market: "binance", Concepts: []string{"fakeout", "order_block"}, Count: 4,
		DateFrom: quizSealedFrom.Add(-24 * time.Hour), DateTo: quizSealedFrom, Deadline: now.Add(time.Hour),
	}
	if err := spec.Validate(now); err != nil {
		t.Fatal(err)
	}
	overlap := spec
	overlap.DateTo = quizSealedFrom.Add(time.Second)
	if overlap.Validate(now) == nil {
		t.Fatal("accepted range overlapping sealed dates")
	}
	q := QuizQuestion{Symbol: "BINANCE:BTCUSDT", CutoffAt: spec.DateFrom, Items: []QuizItem{{Concept: "fakeout"}}}
	if err := spec.accepts(q, now); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*QuizQuestion){
		func(q *QuizQuestion) { q.Symbol = "UPBIT:BTCKRW" },
		func(q *QuizQuestion) { q.CutoffAt = spec.DateTo },
		func(q *QuizQuestion) { q.Items = []QuizItem{{Concept: "risk_reward"}} },
	} {
		bad := q
		edit(&bad)
		if spec.accepts(bad, now) == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
	if spec.accepts(q, spec.Deadline) == nil {
		t.Fatal("accepted a question at the deadline")
	}
}

func TestQuizRatingBoundedUnicodeNoteAndValues(t *testing.T) {
	r := QuizRating{QuestionID: 1, Rater: "operator", Clarity: 1, Usefulness: 5, KeyCorrect: "partly",
		Difficulty: "right", Note: strings.Repeat("값", MaxQuizRatingNote)}
	if err := r.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, edit := range []func(*QuizRating){
		func(r *QuizRating) { r.Note += "값" },
		func(r *QuizRating) { r.Clarity = 0 },
		func(r *QuizRating) { r.Usefulness = 6 },
		func(r *QuizRating) { r.Rater = " " },
		func(r *QuizRating) { r.KeyCorrect = "unknown" },
		func(r *QuizRating) { r.Difficulty = "unknown" },
	} {
		bad := r
		edit(&bad)
		if bad.Validate() == nil {
			t.Fatalf("accepted %+v", bad)
		}
	}
}

func TestQuizSealedFlagVisibleBeforeReveal(t *testing.T) {
	d := QuizDetail{Question: QuizQuestionRow{Author: "writer-a", SealedWindow: true}}
	s := QuizSummary{Author: "writer-a", SealedWindow: true}
	view, summary := d.View(), s.Blind()
	if !view.SealedWindow || view.SealedNote != QuizSealedNote || view.Author != "" ||
		!summary.SealedWindow || summary.SealedNote != QuizSealedNote || summary.Author != "" {
		t.Fatalf("view = %+v, summary = %+v", view, summary)
	}
}
