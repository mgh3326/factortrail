package predictions

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestQuizDrillStoreReportsItemProgress(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	q := dbQuiz()
	q.TF = "4h"
	q.Items = []QuizItem{q.Items[1], q.Items[1]} // two stop levels of one concept
	d := saveQuiz(t, s, q)
	answer := func(seq int) QuizAnswerRow {
		t.Helper()
		row, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: d.Question.ID, ItemSeq: seq,
			AnsweredBy: AnsweredByClaudeForOperator, Answer: json.RawMessage(`{"field":"stop","price":"150"}`)})
		if err != nil {
			t.Fatalf("answer item %d: %v", seq, err)
		}
		return row
	}
	check := func(answered int, last *time.Time, all, revealed bool) {
		t.Helper()
		rows, err := s.ListQuizDrillQuestions(ctx, []string{"risk_reward"})
		if err != nil || len(rows) != 1 {
			t.Fatalf("rows = %+v, %v", rows, err)
		}
		got := rows[0]
		sameTime := got.LastAnsweredAt == nil && last == nil ||
			got.LastAnsweredAt != nil && last != nil && got.LastAnsweredAt.Equal(*last)
		if got.TF != "4h" || got.Items != 2 || got.AnsweredItems != answered || !sameTime ||
			got.Answered != all || got.Revealed != revealed {
			t.Fatalf("progress = %+v (last %v), want %d answered at %v, all %v, revealed %v",
				got, got.LastAnsweredAt, answered, last, all, revealed)
		}
	}

	check(0, nil, false, false)
	first := answer(1)
	check(1, &first.CreatedAt, false, false)
	again := answer(1)
	check(1, &again.CreatedAt, false, false)
	if _, _, err := s.RevealQuizQuestion(ctx, d.Question.ID); err != nil {
		t.Fatal(err)
	}
	answer(2) // after the reveal: neither counted nor the latest
	check(1, &again.CreatedAt, false, true)

	d = saveQuiz(t, s, q)
	answer(1)
	second := answer(2)
	rows, err := s.ListQuizDrillQuestions(ctx, []string{"risk_reward"})
	if err != nil || len(rows) != 2 || rows[0].ID != d.Question.ID || !rows[0].Answered || rows[0].AnsweredItems != 2 ||
		rows[0].LastAnsweredAt == nil || !rows[0].LastAnsweredAt.Equal(second.CreatedAt) {
		t.Fatalf("every item answered: %+v, %v", rows, err)
	}
}

// A question the reader must not know about changes nothing the store returns.
func TestQuizDrillStoreLeavesOutUnrevealedIdentifyQuestions(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	base := dbQuiz()
	ofConcept := func(item QuizItem) QuizItem {
		item.Concept = "order_block"
		return item
	}
	// A visible data set: an answered and graded question and an untouched one.
	level := base
	level.Items = []QuizItem{ofConcept(base.Items[1])}
	graded := saveQuiz(t, s, level)
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: graded.Question.ID, ItemSeq: 1,
		AnsweredBy: AnsweredByClaudeForOperator, Answer: json.RawMessage(`{"field":"stop","price":"100"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RevealQuizQuestion(ctx, graded.Question.ID); err != nil {
		t.Fatal(err)
	}
	untouched := saveQuiz(t, s, level)
	load := func() []QuizDrillQuestion {
		t.Helper()
		rows, err := s.ListQuizDrillQuestions(ctx, QuizDrillConcepts())
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	stored := load()
	if len(stored) != 2 || stored[0].ID != graded.Question.ID || stored[1].ID != untouched.Question.ID {
		t.Fatalf("visible data set: %+v", stored)
	}
	same := func(step string) {
		t.Helper()
		if got := load(); !reflect.DeepEqual(got, stored) {
			t.Fatalf("after %s: %+v, want %+v", step, got, stored)
		}
	}

	hidden := base
	hidden.Items = []QuizItem{base.Items[0], ofConcept(base.Items[1])} // identify, then a level
	first := saveQuiz(t, s, hidden)
	same("one hidden question")
	more := []QuizDetail{first}
	for range 100 {
		more = append(more, saveQuiz(t, s, hidden))
	}
	same("a hundred more")
	dbAnswer(t, s, more[1], 1) // partly answered
	same("a partial answer")
	dbAnswer(t, s, more[2], 1)
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: more[2].Question.ID, ItemSeq: 2,
		AnsweredBy: AnsweredByClaudeForOperator, Answer: json.RawMessage(`{"field":"stop","price":"150"}`)}); err != nil {
		t.Fatal(err)
	}
	same("a full answer")
	if _, err := s.ChangeQuizArchive(ctx, archiveTestChange(more[3].Question.ID, more[4].Question.ID)); err != nil {
		t.Fatal(err)
	}
	same("archiving")

	if _, _, err := s.RevealQuizQuestion(ctx, first.Question.ID); err != nil {
		t.Fatal(err)
	}
	rows := load()
	if len(rows) != 3 || !slices.ContainsFunc(rows, func(q QuizDrillQuestion) bool {
		return q.ID == first.Question.ID && q.Revealed
	}) {
		t.Fatalf("revealed identify question: %+v", rows)
	}
	shape := base
	shape.DrillStep = QuizDrillShape
	shape.Items = base.Items[:1]
	drill := saveQuiz(t, s, shape)
	rows = load()
	if len(rows) != 4 || !slices.ContainsFunc(rows, func(q QuizDrillQuestion) bool {
		return q.ID == drill.Question.ID && !q.Revealed && q.Step == QuizDrillShape
	}) {
		t.Fatalf("identify drill step: %+v", rows)
	}
}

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
	// The unmarked identify question stays out until its reveal.
	if len(first) != 1 || first[0].ID != single.Question.ID || !first[0].Answered || first[0].Graded {
		t.Fatalf("before reveal: %+v", first)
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
		rows[2].ID != other.Question.ID || rows[2].Graded || rows[2].Correct || rows[2].Step != QuizDrillStop {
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
