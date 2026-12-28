package predictions

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// PostgreSQL integration tests run in CI.
func TestQuizDeadlineMigration(t *testing.T) {
	const version = "0043_quiz_answer_until"
	ctx := t.Context()
	s, _ := migratedThrough(t, quizItemTextMigration)
	old := saveQuiz(t, s, dbQuiz())
	if d, err := s.QuizQuestionByID(ctx, old.Question.ID); err != nil || d.Question.AnswerUntil != nil {
		t.Fatalf("old read: %+v %v", d.Question, err)
	}
	if rows, err := s.ListQuizQuestions(ctx, QuizFilter{}); err != nil || len(rows) != 1 || rows[0].AnswerUntil != nil {
		t.Fatalf("old list: %+v %v", rows, err)
	}
	if a := dbAnswer(t, s, old, 2); a.Late != nil {
		t.Fatal(a)
	}
	q := dbQuiz()
	q.Mode = QuizLive
	q.Items = q.Items[1:2]
	q.OutcomeUntil = time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	q.AnswerUntil = &q.OutcomeUntil
	if _, err := s.SaveQuizQuestion(ctx, q); err == nil || !strings.Contains(err.Error(), "0043") {
		t.Fatalf("missing migration: %v", err)
	}
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	for limit, at := range map[string]time.Time{"quiz_questions_answer_cutoff": q.CutoffAt, "quiz_questions_answer_outcome": q.OutcomeUntil.Add(time.Second)} {
		q.AnswerUntil = &at
		stmt, args := quizQuestionInsert(q)
		if _, err := s.pool.Exec(ctx, stmt, args...); constraintOf(err) != limit {
			t.Errorf("%s: %v", limit, err)
		}
	}
	q.AnswerUntil = &q.OutcomeUntil
	d := saveQuiz(t, s, q)
	if d.Question.AnswerUntil == nil || !d.Question.AnswerUntil.Equal(q.OutcomeUntil) {
		t.Fatal(d.Question)
	}
	rollbackAfter(t, s, version)
	if err := s.MigrateDown(ctx, version); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `CREATE OR REPLACE FUNCTION factortrail.quiz_questions_stamp() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN NEW.created_at := NEW.answer_until; RETURN NEW; END; $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveQuizQuestion(ctx, q); !errors.Is(err, ErrInvalid) || countRows(t, s, "quiz_questions") != 2 {
		t.Fatalf("save at deadline: %v", err)
	}
}

func TestQuizDeadlineStatsPostgres(t *testing.T) {
	ctx := t.Context()
	s := migrated(t)
	// Fix the stamps at the boundary for the right answer and beyond it
	// for practice, with the reveal after both.
	if _, err := s.pool.Exec(ctx, `CREATE OR REPLACE FUNCTION factortrail.quiz_answers_stamp() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN
        SELECT answer_until + CASE WHEN NEW.answer->>'price' = '100' THEN interval '0' ELSE interval '1 second' END
        INTO NEW.created_at FROM factortrail.quiz_questions WHERE id = NEW.question_id;
        RETURN NEW; END; $$;
        CREATE OR REPLACE FUNCTION factortrail.quiz_reveals_stamp() RETURNS trigger
        LANGUAGE plpgsql AS $$ BEGIN SELECT answer_until + interval '2 seconds' INTO NEW.created_at FROM factortrail.quiz_questions WHERE id = NEW.question_id;
        RETURN NEW; END; $$;`); err != nil {
		t.Fatal(err)
	}
	q := dbQuiz()
	q.Items = q.Items[1:2]
	q.Mode, q.DrillStep = QuizLive, QuizDrillStop
	q.OutcomeUntil = time.Now().UTC().Add(time.Hour).Truncate(time.Second)
	q.AnswerUntil = new(q.OutcomeUntil.Add(-time.Minute))
	for n, onTime := range []bool{true, false} {
		if !onTime {
			q.Author = "writer-b"
		}
		d := saveQuiz(t, s, q)
		if onTime {
			a, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: d.Question.ID, ItemSeq: 1, AnsweredBy: AnsweredByOperator, Answer: []byte(`{"field":"stop","price":"100"}`)})
			if err != nil || a.Late == nil || *a.Late {
				t.Fatalf("boundary: %+v %v", a, err)
			}
		}
		late, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: d.Question.ID, ItemSeq: 1, AnsweredBy: AnsweredByOperator, Answer: []byte(`{"field":"stop","price":"150"}`)})
		if err != nil || late.Late == nil || !*late.Late {
			t.Fatalf("practice: %+v %v", late, err)
		}
		rows, err := s.ListQuizBoardQuestions(ctx)
		if err != nil || len(rows) != n+1 || rows[0].AnsweredItems != 1 || rows[0].AnswerUntil == nil {
			t.Fatalf("progress: %+v %v", rows, err)
		}
		revealed, _, err := s.RevealQuizQuestion(ctx, d.Question.ID)
		if err != nil {
			t.Fatal(err)
		}
		answers := revealed.View().Items[0].Answers
		if len(answers) != 2-n {
			t.Fatalf("revealed answers: %+v", answers)
		}
		if got := answers[len(answers)-1]; got.Late == nil || !*got.Late || got.Result != ResultIncorrect {
			t.Fatalf("practice grade: %+v", got)
		}
		drill, err := s.ListQuizDrillQuestions(ctx, []string{q.Items[0].Concept})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range drill {
			if row.ID != d.Question.ID {
				continue
			}
			if row.Answered != onTime || row.Graded != onTime || row.Correct != onTime || (row.LastAnsweredAt != nil) != onTime || row.Step != QuizDrillStop || (onTime && !row.LastAnsweredAt.Equal(*q.AnswerUntil)) {
				t.Fatalf("drill: %+v", row)
			}
		}
		if len(drill) != len(rows) {
			t.Fatalf("drill: %+v", drill)
		}
		stats, err := s.QuizWriterStats(ctx, QuizWriterFilter{From: q.CutoffAt, To: q.OutcomeUntil})
		if err != nil || len(stats) != n+1 || stats[0].SolveRate == nil || *stats[0].SolveRate != 1 || (!onTime && stats[1].SolveRate != nil) {
			t.Fatalf("writer: %+v %v", stats, err)
		}
	}
}
