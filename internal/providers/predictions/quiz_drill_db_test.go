package predictions

import "testing"

func TestQuizDrillStoreFiltersWholeQuestionsAndUsesCurrentGrades(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	base := dbQuiz()
	saveQuiz(t, s, base) // contains order_block and risk_reward, but is mixed

	shape := base
	shape.DrillStep = QuizDrillShape
	shape.Items = base.Items[:1]
	single := saveQuiz(t, s, shape)
	if single.Question.DrillStep != QuizDrillShape {
		t.Fatalf("marker did not round trip: %+v", single.Question)
	}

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
		!first[0].Answered || !first[1].Answered || first[0].Graded || first[1].Graded {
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
		rows[2].ID != other.Question.ID || rows[2].Graded || rows[2].Correct {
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
