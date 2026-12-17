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
