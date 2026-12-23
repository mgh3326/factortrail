package predictions

import (
	"context"

	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestQuizWriterComparisonPostgres(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	now := time.Now().UTC()
	cutoff := time.Date(2025, 1, 1, 4, 0, 0, 0, time.UTC)
	spec := QuizRequestSpec{
		Concepts: []string{"fakeout"}, Market: "binance", Count: 2, Deadline: now.Add(time.Hour),
		DateFrom: cutoff, DateTo: cutoff.Add(48 * time.Hour),
	}
	request, err := s.CreateQuizRequest(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	list, err := s.ListQuizRequests(ctx, 1)
	if err != nil || len(list) != 1 || list[0].ID != request.ID || list[0].Count != 2 {
		t.Fatalf("request list = %+v, %v", list, err)
	}
	question := func(author string, at time.Time, requestID *int64) QuizQuestion {
		return QuizQuestion{
			Author: author, Symbol: "BINANCE:BTCUSDT", TF: "4h", CutoffAt: at, OutcomeUntil: at,
			Mode: QuizResolved, Prompt: "q", RoundKey: author + "-round", RequestID: requestID,
			Items: []QuizItem{{Concept: "fakeout", Kind: QuizYesNo, LectureTags: []int32{4, 9},
				AnswerKey: json.RawMessage(`{"value":true}`),
				Evidence:  json.RawMessage(`{"anchors":[{"bar_open_at":"` + at.Add(-4*time.Hour).Format(time.RFC3339) + `"}]}`),
			}},
		}
	}
	first := saveQuiz(t, s, question("writer-a", cutoff, &request.ID))
	second := saveQuiz(t, s, question("writer-b", cutoff.Add(24*time.Hour), &request.ID))
	bad := question("writer-a", spec.DateTo, &request.ID)
	if _, err := s.SaveQuizQuestion(ctx, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("out-of-request save = %v", err)
	}
	if rows, err := s.ListBlindQuizQuestions(ctx, QuizFilter{RoundKey: "writer-a-round"}); err != nil || len(rows) != 0 {
		t.Fatalf("blind round filter returned %+v, %v", rows, err)
	}
	r := QuizRating{QuestionID: first.Question.ID, Rater: "operator", Clarity: 1, Usefulness: 1, KeyCorrect: "no", Difficulty: "hard"}
	if _, err := s.RateQuizQuestion(ctx, r); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unrevealed rating = %v", err)
	}
	record := func(id int64, value string) {
		t.Helper()
		if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 1, AnsweredBy: AnsweredByOperator,
			Answer: json.RawMessage(value)}); err != nil {
			t.Fatal(err)
		}
	}
	record(first.Question.ID, `{"value":false}`)
	record(first.Question.ID, `{"value":true}`)
	if _, _, err := s.RevealQuizQuestion(ctx, first.Question.ID); err != nil {
		t.Fatal(err)
	}
	record(first.Question.ID, `{"value":false}`)
	if rows, err := s.ListBlindQuizQuestions(ctx, QuizFilter{RoundKey: "writer-a-round"}); err != nil || len(rows) != 1 || rows[0].Author != "writer-a" {
		t.Fatalf("revealed round filter returned %+v, %v", rows, err)
	}
	rate := func(r QuizRating) {
		t.Helper()
		if _, err := s.RateQuizQuestion(ctx, r); err != nil {
			t.Fatal(err)
		}
	}
	rate(r)
	r.Clarity, r.Usefulness, r.KeyCorrect, r.Difficulty = 5, 4, "yes", "right"
	rate(r)
	r.Rater, r.Clarity, r.Usefulness, r.KeyCorrect, r.Difficulty = "assistant-a", 3, 2, "partly", "easy"
	rate(r)
	if _, err := s.pool.Exec(ctx, "UPDATE factortrail.quiz_ratings SET clarity = 2"); err == nil {
		t.Fatal("rating table allowed UPDATE")
	}
	for _, author := range []string{"writer-a", "writer-c"} {
		if err := s.RecordQuizSaveRefusal(ctx, author, &request.ID); err != nil {
			t.Fatal(err)
		}
	}
	sealed := saveQuiz(t, s, question("writer-a", quizSealedFrom, nil))
	if !sealed.View().SealedWindow || sealed.View().SealedNote != QuizSealedNote {
		t.Fatalf("sealed row = %+v", sealed.View())
	}
	rows, err := s.ListBlindQuizQuestions(ctx, QuizFilter{})
	if err != nil || len(rows) != 3 || rows[0].ID != sealed.Question.ID || !rows[0].SealedWindow || rows[0].SealedNote != QuizSealedNote ||
		rows[1].ID != second.Question.ID || rows[1].SealedWindow {
		t.Fatalf("list with sealed flag = %+v, %v", rows, err)
	}
	f := QuizWriterFilter{From: now.Add(-time.Minute), To: now.Add(time.Hour), RequestID: &request.ID}
	blind, err := s.QuizWriterStats(ctx, f)
	if err != nil || len(blind) != 2 || blind[0].Author != "writer-a" || blind[0].DuplicateShare == nil || *blind[0].DuplicateShare != 0 ||
		blind[1].Author != "writer-c" {
		t.Fatalf("before revealing writer-b: %+v, %v", blind, err)
	}
	for _, id := range []int64{second.Question.ID, sealed.Question.ID} {
		if _, _, err := s.RevealQuizQuestion(ctx, id); err != nil {
			t.Fatal(err)
		}
	}
	stats, err := s.QuizWriterStats(ctx, f)
	if err != nil || len(stats) != 3 {
		t.Fatalf("request stats = %+v, %v", stats, err)
	}
	a, b, c := stats[0], stats[1], stats[2]
	value := func(p *float64, want float64) bool { return p != nil && *p == want }
	if a.Author != "writer-a" || a.Written != 1 || a.Refused != 1 || a.Revealed != 1 || a.Sealed != 0 ||
		!value(a.SolveRate, 1) || !value(a.DuplicateShare, 1) || !value(a.KeyCorrectShare, .5) ||
		!value(a.AverageClarity, 4) || !value(a.AverageUsefulness, 3) || a.DifficultyEasy != 1 ||
		a.DifficultyRight != 1 || a.DifficultyHard != 0 || !slices.Equal(a.LectureTags, []int32{4, 9}) {
		t.Errorf("writer-a = %+v", a)
	}
	if b.Author != "writer-b" || b.Written != 1 || b.Revealed != 1 || b.AverageClarity != nil || !value(b.DuplicateShare, 1) ||
		c.Author != "writer-c" || c.Refused != 1 || c.Written != 0 || c.DuplicateShare != nil {
		t.Errorf("writer-b = %+v, writer-c = %+v", b, c)
	}
	f.RequestID = nil
	stats, err = s.QuizWriterStats(ctx, f)
	if err != nil || len(stats) != 3 || stats[0].Written != 2 || stats[0].Sealed != 1 || !value(stats[0].DuplicateShare, .5) {
		t.Fatalf("all stats = %+v, %v", stats, err)
	}
}

func TestQuizRequestRejectsDatabaseStampedDeadline(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	cutoff := time.Date(2025, 1, 1, 4, 0, 0, 0, time.UTC)
	q := QuizQuestion{
		Author: "writer-a", Symbol: "BINANCE:BTCUSDT", TF: "4h", CutoffAt: cutoff, OutcomeUntil: cutoff,
		Mode: QuizResolved, Prompt: "q",
		Items: []QuizItem{{Concept: "fakeout", Kind: QuizYesNo, AnswerKey: json.RawMessage(`{"value":true}`),
			Evidence: json.RawMessage(`{"anchors":[{"bar_open_at":"2025-01-01T00:00:00Z"}]}`)}},
	}
	request, err := s.CreateQuizRequest(ctx, QuizRequestSpec{
		Concepts: []string{"fakeout"}, Market: "binance", Count: 1,
		DateFrom: cutoff, DateTo: cutoff.Add(time.Hour), Deadline: time.Now().Add(time.Hour),
	})
	if err != nil {
		t.Fatal(err)
	}
	q.RequestID = &request.ID
	// Simulate a write that started before the deadline and was stamped at
	// the deadline, without sleeping or depending on wall-clock scheduling.
	if _, err := s.pool.Exec(ctx, `CREATE OR REPLACE FUNCTION factortrail.quiz_questions_stamp() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN
			SELECT deadline INTO NEW.created_at FROM factortrail.quiz_requests WHERE id = NEW.request_id;
			RETURN NEW;
		END; $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveQuizQuestion(ctx, q); !errors.Is(err, ErrInvalid) {
		t.Fatalf("database-stamped late submission = %v", err)
	}
	rows, err := s.ListQuizQuestions(ctx, QuizFilter{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("late submission left a question: %+v, %v", rows, err)
	}
}

func TestQuizWriterMigrationDownGuardsComparisonHistory(t *testing.T) {
	const version = "0026_quiz_writers"
	for _, kind := range []string{"empty comparison", "request and link", "refusal", "rating"} {
		t.Run(kind, func(t *testing.T) {
			// Saves read the corrections table (migration 0027), so the database
			// is migrated through 0027 and 0027 is taken down again before the
			// 0026 guard runs; 0027 holds no corrections in this test.
			s, _ := migratedThrough(t, "0027_quiz_author_corrections")
			all, err := Migrations()
			if err != nil {
				t.Fatal(err)
			}
			var migration, corrections Migration
			for _, m := range all {
				switch m.Version {
				case version:
					migration = m
				case "0027_quiz_author_corrections":
					corrections = m
				}
			}
			ctx := t.Context()
			q := dbQuiz()
			cutoff := time.Date(2025, 1, 1, 4, 0, 0, 0, time.UTC)
			q.CutoffAt, q.OutcomeUntil = cutoff, cutoff
			q.Author, q.Symbol, q.TF = "writer-a", "BINANCE:BTCUSDT", "4h"
			q.Items = []QuizItem{{Concept: "fakeout", Kind: QuizYesNo, AnswerKey: json.RawMessage(`{"value":true}`),
				Evidence: json.RawMessage(`{"anchors":[{"bar_open_at":"2025-01-01T00:00:00Z"}]}`)}}
			if kind == "request and link" {
				request, err := s.CreateQuizRequest(ctx, QuizRequestSpec{
					Concepts: []string{"fakeout"}, Market: "binance", Count: 1,
					DateFrom: cutoff, DateTo: cutoff.Add(time.Hour), Deadline: time.Now().Add(time.Hour),
				})
				if err != nil {
					t.Fatal(err)
				}
				q.RequestID = &request.ID
			}
			id := insertLegacyQuizQuestion(t, s, q)
			switch kind {
			case "refusal":
				if err := s.RecordQuizSaveRefusal(ctx, q.Author, nil); err != nil {
					t.Fatal(err)
				}
			case "rating":
				// A reveal row from before migration 0040 has no first_hits column.
				if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_reveals (question_id) VALUES ($1::bigint)`, id); err != nil {
					t.Fatal(err)
				}
				if _, err := s.RateQuizQuestion(ctx, QuizRating{QuestionID: id, Rater: "operator",
					Clarity: 5, Usefulness: 5, KeyCorrect: "yes", Difficulty: "right"}); err != nil {
					t.Fatal(err)
				}
			}
			if err := s.MigrateDown(ctx, "0027_quiz_author_corrections"); err != nil {
				t.Fatalf("down 0027 with no corrections: %v", err)
			}
			err = s.MigrateDown(ctx, version)
			if kind == "empty comparison" {
				if err != nil {
					t.Fatal(err)
				}
				if reapplied, err := s.applyOne(ctx, migration); err != nil || !reapplied {
					t.Fatalf("reapply = %v, %v", reapplied, err)
				}
			} else {
				var pgErr *pgconn.PgError
				if !errors.As(err, &pgErr) || pgErr.Code != "23001" {
					t.Fatalf("down migration must refuse to drop %s data: %v", kind, err)
				}
			}
			// The read joins the corrections table, which the step above took down.
			if reapplied, err := s.applyOne(ctx, corrections); err != nil || !reapplied {
				t.Fatalf("reapply 0027 = %v, %v", reapplied, err)
			}
			var afterAuthor string
			var afterRequest *int64
			err = s.pool.QueryRow(ctx, `SELECT author, request_id FROM factortrail.quiz_questions WHERE id = $1::bigint`,
				id).Scan(&afterAuthor, &afterRequest)
			if err != nil || afterAuthor != q.Author ||
				(kind == "request and link" && (afterRequest == nil || *afterRequest != *q.RequestID)) {
				t.Fatalf("question or request link lost: author %q request %v, %v", afterAuthor, afterRequest, err)
			}
		})
	}
}

func TestQuizWriterMigrationPreservesQuestionsHeapAndMarksLegacySealedRow(t *testing.T) {
	s, _ := migratedThrough(t, "0025_criterion_references")
	ctx := t.Context()
	var id int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO factortrail.quiz_questions
		(author, symbol, tf, cutoff_at, outcome_until, mode, prompt)
		VALUES ('writer-a','BINANCE:BTCUSDT','4h',$1,$1,'resolved','q') RETURNING id`, quizSealedFrom).Scan(&id); err != nil {
		t.Fatal(err)
	}
	heap := func() uint32 {
		t.Helper()
		var oid uint32
		if err := s.pool.QueryRow(ctx, `SELECT pg_relation_filenode('factortrail.quiz_questions'::regclass)`).Scan(&oid); err != nil {
			t.Fatal(err)
		}
		return oid
	}
	before := heap()
	applied, err := s.Migrate(ctx)
	if err != nil || !slices.Contains(applied, "0026_quiz_writers") {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if after := heap(); after != before {
		t.Fatalf("migration rewrote quiz_questions: %d -> %d", before, after)
	}
	result, err := s.QuizQuestionByID(ctx, id)
	if err != nil || !result.View().SealedWindow {
		t.Fatalf("old sealed question = %+v, %v", result.View(), err)
	}
}

func TestQuizWriterMigrationDownFailsFastWhileRequestTableInUse(t *testing.T) {
	const version = "0026_quiz_writers"
	s, _ := migratedThrough(t, version)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT id FROM factortrail.quiz_requests LIMIT 1"); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if err := s.MigrateDown(ctx, version); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("busy rollback should return lock_not_available: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, version); err != nil {
		t.Fatalf("retry after the reader exits: %v", err)
	}
}
