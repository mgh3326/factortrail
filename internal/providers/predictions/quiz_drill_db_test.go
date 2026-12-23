package predictions

import (
	"strings"
	"testing"
)

func TestQuizDrillStoreFiltersWholeQuestionsAndUsesCurrentGrades(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	base := dbQuiz()
	saveQuiz(t, s, base) // contains order_block and risk_reward, but is mixed

	shape := base
	shape.DrillStep = QuizDrillShape
	shape.Items = base.Items[:1]
	single := saveQuiz(t, s, shape)

	multiQuestion := base
	multiQuestion.Items = []QuizItem{base.Items[0], base.Items[0]}
	multi := saveQuiz(t, s, multiQuestion)
	level := base
	level.Items = base.Items[1:2]
	level.DrillStep = QuizDrillStop
	other := saveQuiz(t, s, level)
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{
		QuestionID: other.Question.ID, ItemSeq: 1, AnsweredBy: AnsweredByClaudeForOperator,
		Answer: []byte(`{"field":"stop","price":"100"}`),
	}); err != nil {
		t.Fatal(err)
	}

	old := dbAnswer(t, s, single, 1)
	latest := dbAnswer(t, s, single, 1)
	dbAnswer(t, s, multi, 1)
	first, err := s.ListQuizDrillQuestions(ctx, []string{"order_block"})
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 2 || first[0].ID != multi.Question.ID || first[1].ID != single.Question.ID ||
		!first[0].Answered || !first[1].Answered || first[0].Graded || first[1].Graded || !first[0].HasIdentify || !first[1].HasIdentify {
		t.Fatalf("before reveal, ordered by answer time: %+v", first)
	}

	for _, d := range []QuizDetail{multi, single} {
		if _, _, err := s.RevealQuizQuestion(ctx, d.Question.ID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.InsertQuizGrade(ctx, QuizGrade{AnswerID: old.ID, Grader: GraderOperator, Result: ResultIncorrect}); err != nil {
		t.Fatal(err)
	}
	dbAnswer(t, s, single, 1) // after reveal, does not alter the order or score
	rows, err := s.ListQuizDrillQuestions(ctx, []string{"order_block", "risk_reward"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 || rows[0].ID != multi.Question.ID || !rows[0].Graded || rows[0].Correct ||
		rows[1].ID != single.Question.ID || !rows[1].Graded || !rows[1].Correct || rows[1].Step != QuizDrillShape ||
		rows[2].ID != other.Question.ID || rows[2].Graded || rows[2].Correct || rows[2].HasIdentify || rows[2].Step != QuizDrillStop {
		t.Fatalf("current pre-reveal answers and grades: %+v", rows)
	}
	if _, err := s.InsertQuizGrade(ctx, QuizGrade{AnswerID: latest.ID, Grader: GraderOperator, Result: ResultPartial}); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListQuizDrillQuestions(ctx, []string{"order_block"})
	if err != nil || len(rows) != 2 || rows[1].Correct || !rows[1].Graded {
		t.Fatalf("latest grade for the current answer: %+v, %v", rows, err)
	}
}

const quizDrillMigration = "0034_quiz_drill_step"

func TestQuizDrillMigrationGuardsStoredMarkers(t *testing.T) {
	body, err := migrationFiles.ReadFile("migrations/down/" + quizDrillMigration + ".sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(body)
	lock := strings.Index(sql, "LOCK TABLE factortrail.quiz_questions IN ACCESS EXCLUSIVE MODE")
	check := strings.Index(sql, "WHERE drill_step IS NOT NULL")
	refuse := strings.Index(sql, "RAISE EXCEPTION")
	drop := strings.Index(sql, "DROP COLUMN drill_step")
	if lock < 0 || check <= lock || refuse <= check || drop <= refuse {
		t.Fatal("expected an exclusive lock, a saved-marker check and a refusal before the drop")
	}
}

func TestQuizDrillMigrationDownPreservesAuthoredStep(t *testing.T) {
	s, migration := migratedThrough(t, quizDrillMigration)
	ctx := t.Context()
	insertLegacyQuizQuestion(t, s, dbQuiz())
	if err := s.MigrateDown(ctx, quizDrillMigration); err != nil {
		t.Fatalf("down without marked questions: %v", err)
	}
	insertLegacyQuizQuestion(t, s, dbQuiz())
	shape := dbQuiz()
	shape.DrillStep = QuizDrillShape
	shape.Items = shape.Items[:1]
	if _, err := s.SaveQuizQuestion(ctx, shape); err == nil {
		t.Fatal("marked question saved without the drill migration")
	}
	if applied, err := s.applyOne(ctx, migration); err != nil || !applied {
		t.Fatalf("up again = %v, %v", applied, err)
	}
	id := insertLegacyQuizQuestion(t, s, shape)
	if err := s.MigrateDown(ctx, quizDrillMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with a marked question = %v", err)
	}
	// The current drill reader also joins archive history.
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListQuizDrillQuestions(ctx, []string{"order_block"})
	if err != nil || len(rows) != 1 || rows[0].ID != id || rows[0].Step != QuizDrillShape {
		t.Fatalf("authored marker after refused rollback: %+v, %v", rows, err)
	}
}
