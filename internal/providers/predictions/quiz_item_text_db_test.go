package predictions

import (
	"slices"
	"strings"
	"testing"
)

const quizItemTextMigration = "0042_quiz_item_question_hints"

func TestQuizItemTextSaveAndRead(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	longest := strings.Repeat("가", MaxQuizItemLine)
	q := textQuiz(2, new(" "+longest+" "), []string{"첫째 {\"} \\", "둘째", "NULL"})
	saved := saveQuiz(t, s, q)
	read, err := s.QuizQuestionByID(ctx, saved.Question.ID)
	if err != nil {
		t.Fatal(err)
	}
	for name, d := range map[string]QuizDetail{"save": saved, "read": read} {
		if d.Items[1].Question != longest || !slices.Equal(d.Items[1].Hints, []string{"첫째 {\"} \\", "둘째", "NULL"}) {
			t.Errorf("%s: %q and %q", name, d.Items[1].Question, d.Items[1].Hints)
		}
		if d.Items[0].Question != "" || d.Items[0].Hints != nil {
			t.Errorf("%s: an item without text has %q and %q", name, d.Items[0].Question, d.Items[0].Hints)
		}
	}
	// A replacement holds only what its own save gives.
	next := dbQuiz()
	next.Replaces = &saved.Question.ID
	if got := saveQuiz(t, s, next).Items[1]; got.Question != "" || got.Hints != nil {
		t.Errorf("replacement copied %q and %q", got.Question, got.Hints)
	}
}

func TestQuizItemTextChecks(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	id := saveQuiz(t, s, dbQuiz()).Question.ID
	const insert = `INSERT INTO factortrail.quiz_items
		(question_id, seq, concept, lecture_tags, kind, answer_key, evidence, explanation, question, hints)
		VALUES ($1::bigint, $2::integer, 'fvg', '{}', 'free', '{}', '{}', '', $3::text, $4::text[])`
	long := strings.Repeat("가", MaxQuizItemLine+1)
	seq := 10
	for name, c := range map[string]struct {
		question, hints any
		constraint      string
	}{
		"empty question":     {question: "", constraint: "quiz_items_question_line"},
		"blank question":     {question: " \t\u3000", constraint: "quiz_items_question_line"},
		"two line question":  {question: "a\nb", constraint: "quiz_items_question_line"},
		"trailing CR":        {question: "a\r", constraint: "quiz_items_question_line"},
		"line separator":     {question: "a\u2028b", constraint: "quiz_items_question_line"},
		"over-long question": {question: long, constraint: "quiz_items_question_line"},
		"empty hints":        {hints: []string{}, constraint: "quiz_items_hints"},
		"four hints":         {hints: []string{"a", "b", "c", "d"}, constraint: "quiz_items_hints"},
		"NULL hint":          {hints: []*string{new("a"), nil}, constraint: "quiz_items_hints"},
		"empty hint":         {hints: []string{""}, constraint: "quiz_items_hints"},
		"blank hint":         {hints: []string{"a", "  "}, constraint: "quiz_items_hints"},
		"two line hint":      {hints: []string{"a", "b", "c\nd"}, constraint: "quiz_items_hints"},
		"over-long hint":     {hints: []string{long}, constraint: "quiz_items_hints"},
		"two dimensions":     {hints: [][]string{{"a"}, {"b"}}, constraint: "quiz_items_hints"},
	} {
		seq++
		if _, err := s.pool.Exec(ctx, insert, id, seq, c.question, c.hints); constraintOf(err) != c.constraint {
			t.Errorf("%s: err = %v, want %s", name, err, c.constraint)
		}
	}
	// The longest values and the outer spaces the check trims are accepted.
	longest := strings.Repeat("가", MaxQuizItemLine)
	if _, err := s.pool.Exec(ctx, insert, id, 40, " "+longest+" ", []string{longest, longest, longest}); err != nil {
		t.Errorf("longest values: %v", err)
	}
}

// An item without text saves and reads on a database that lacks the columns.
func TestQuizItemTextAbsentColumns(t *testing.T) {
	s, _ := migratedThrough(t, "0041_quiz_archive_events")
	saved := saveQuiz(t, s, dbQuiz())
	read, err := s.QuizQuestionByID(t.Context(), saved.Question.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(read.Items) != 4 || read.Items[1].Question != "" || read.Items[1].Hints != nil {
		t.Errorf("read without the columns: %+v", read.Items)
	}
	questions := countRows(t, s, "quiz_questions")
	if _, err := s.SaveQuizQuestion(t.Context(), textQuiz(2, new("q"), nil)); err == nil {
		t.Error("a question saved without its column")
	}
	if got := countRows(t, s, "quiz_questions"); got != questions {
		t.Errorf("a failed save left %d questions, want %d", got, questions)
	}
}

func TestQuizItemTextMigrationDownGuardsStoredValues(t *testing.T) {
	for name, q := range map[string]QuizQuestion{
		"question": textQuiz(2, new("q"), nil),
		"hints":    textQuiz(2, nil, []string{"h"}),
	} {
		t.Run(name, func(t *testing.T) {
			s := migrated(t)
			ctx := t.Context()
			rollbackAfter(t, s, quizItemTextMigration)
			saveQuiz(t, s, dbQuiz())
			if err := s.MigrateDown(ctx, quizItemTextMigration); err != nil {
				t.Fatalf("down with no values: %v", err)
			}
			if _, err := s.Migrate(ctx); err != nil {
				t.Fatalf("up again: %v", err)
			}
			rollbackAfter(t, s, quizItemTextMigration)
			id := saveQuiz(t, s, q).Question.ID
			if err := s.MigrateDown(ctx, quizItemTextMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
				t.Fatalf("down with a stored value = %v", err)
			}
			read, err := s.QuizQuestionByID(ctx, id)
			if err != nil || (read.Items[1].Question == "" && read.Items[1].Hints == nil) {
				t.Errorf("value after the refused rollback: %+v, %v", read.Items, err)
			}
		})
	}
}
