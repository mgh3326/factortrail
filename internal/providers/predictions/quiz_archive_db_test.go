package predictions

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const quizArchiveMigration = "0041_quiz_archive_events"

func TestQuizArchiveMigrationGuardsHistory(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	rollbackAfter(t, s, quizArchiveMigration)
	if err := s.MigrateDown(ctx, quizArchiveMigration); err != nil {
		t.Fatalf("down before any events: %v", err)
	}
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	id := saveQuiz(t, s, dbQuiz()).Question.ID
	other := saveQuiz(t, s, dbQuiz()).Question.ID
	const insert = `INSERT INTO factortrail.quiz_archive_events
		(question_id, action, reason, note, actor, replaced_by, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, '2000-01-01') RETURNING created_at`
	for _, c := range []struct {
		check, action string
		reason, note  any
		actor         string
		replacedBy    any
	}{
		{"action", "invalid", nil, nil, "writer-a", nil},
		{"reason", QuizArchived, nil, nil, "writer-a", nil},
		{"reason", QuizArchived, "invalid", nil, "writer-a", nil},
		{"reason", QuizRestored, "repeat", nil, "writer-a", nil},
		{"replacement", QuizRestored, nil, nil, "writer-a", other},
		{"replacement", QuizArchived, "replaced", nil, "writer-a", nil},
		{"replacement", QuizArchived, "repeat", nil, "writer-a", other},
		{"distinct_question", QuizArchived, "replaced", nil, "writer-a", id},
		{"note", QuizArchived, "repeat", strings.Repeat("한", 501), "writer-a", nil},
		{"actor", QuizArchived, "repeat", nil, "", nil},
	} {
		var at time.Time
		err := s.pool.QueryRow(ctx, insert, id, c.action, c.reason, c.note, c.actor, c.replacedBy).Scan(&at)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23514" || pgErr.ConstraintName != "quiz_archive_events_"+c.check {
			t.Errorf("%+v: %v", c, err)
		}
	}
	var at time.Time
	if err := s.pool.QueryRow(ctx, insert, id, QuizArchived, "replaced", strings.Repeat("한", 500), "writer-a", other).Scan(&at); err != nil || at.Year() == 2000 {
		t.Fatalf("stamped event = %v, %v", at, err)
	}
	for _, sql := range []string{
		"UPDATE factortrail.quiz_archive_events SET note = 'changed'",
		"DELETE FROM factortrail.quiz_archive_events",
		"TRUNCATE factortrail.quiz_archive_events",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", sql, err)
		}
	}
	rollbackAfter(t, s, quizArchiveMigration)
	if err := s.MigrateDown(ctx, quizArchiveMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with an event: %v", err)
	}
}

func TestQuizArchiveDecisionTable(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	for _, state := range []string{"unanswered", "answered", "revealed", "archived", "missing"} {
		for _, action := range []string{QuizArchived, QuizRestored} {
			t.Run(state+"/"+action, func(t *testing.T) {
				id := int64(99999)
				if state != "missing" {
					d := saveQuiz(t, s, dbQuiz())
					id = d.Question.ID
					switch state {
					case "answered":
						dbAnswer(t, s, d, 1)
					case "revealed":
						dbAnswer(t, s, d, 1)
						if _, _, err := s.RevealQuizQuestion(ctx, id); err != nil {
							t.Fatal(err)
						}
					case "archived":
						if _, err := s.ChangeQuizArchive(ctx, archiveTestChange(id)); err != nil {
							t.Fatal(err)
						}
					}
				}
				before := countRows(t, s, "quiz_archive_events")
				change := archiveTestChange(id)
				if action == QuizRestored {
					change.Action, change.Reason = action, ""
				}
				got, err := s.ChangeQuizArchive(ctx, change)
				want := "unchanged"
				switch {
				case state == "missing":
					if !errors.Is(err, ErrQuizNotFound) {
						t.Fatalf("missing: %v", err)
					}
				case state == "answered" && action == QuizArchived:
					if err == nil || !strings.Contains(err.Error(), "quiz_archive_answer_in_progress") {
						t.Fatalf("answered: %v", err)
					}
				default:
					if (state == "archived") != (action == QuizArchived) {
						want = "written"
					}
					if err != nil || len(got) != 1 || got[0] != (QuizArchiveResult{QuestionID: id, Status: want}) {
						t.Fatalf("result = %+v, %v, want %s", got, err, want)
					}
				}
				if want == "written" {
					before++
				}
				if after := countRows(t, s, "quiz_archive_events"); after != before {
					t.Fatalf("event count = %d, want %d", after, before)
				}
			})
		}
	}
}

func archiveTestChange(ids ...int64) QuizArchiveChange {
	return QuizArchiveChange{QuestionIDs: ids, Action: QuizArchived, Reason: "repeat", Actor: "writer-a"}
}

func TestQuizArchiveBatchAndReplacementAreAtomic(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	old := saveQuiz(t, s, dbQuiz()).Question.ID
	pending := saveQuiz(t, s, dbQuiz())
	dbAnswer(t, s, pending, 1)
	_, err := s.ChangeQuizArchive(ctx, archiveTestChange(old, pending.Question.ID))
	var refused *QuizArchiveRefusal
	if !errors.As(err, &refused) || refused.QuestionID != pending.Question.ID ||
		!strings.Contains(err.Error(), "quiz_archive_answer_in_progress") || countRows(t, s, "quiz_archive_events") != 0 {
		t.Fatalf("batch refusal = %v", err)
	}
	q := dbQuiz()
	q.Replaces = &old
	replacement := saveQuiz(t, s, q)
	d, err := s.QuizQuestionByID(ctx, old)
	if err != nil || d.Archive == nil || d.Archive.Reason != "replaced" ||
		d.Archive.ReplacedBy == nil || *d.Archive.ReplacedBy != replacement.Question.ID {
		t.Fatalf("replacement archive = %+v, %v", d.Archive, err)
	}
	var nextID int64
	if err := s.pool.QueryRow(ctx, `SELECT nextval(pg_get_serial_sequence('factortrail.quiz_questions', 'id')) + 1`).Scan(&nextID); err != nil {
		t.Fatal(err)
	}
	for _, refusal := range []struct {
		id     int64
		reason string
	}{{nextID, ErrQuizNotFound.Error()}, {old, "quiz_archive_already_archived"}, {pending.Question.ID, "quiz_archive_answer_in_progress"}} {
		q.Replaces = &refusal.id
		if _, err := s.SaveQuizQuestion(ctx, q); err == nil || !strings.Contains(err.Error(), refusal.reason) {
			t.Errorf("save replaces %d: %v", refusal.id, err)
		}
		if countRows(t, s, "quiz_questions") != 3 || countRows(t, s, "quiz_items") != 12 || countRows(t, s, "quiz_archive_events") != 1 {
			t.Fatal("refused save left rows")
		}
	}
	for _, archived := range []bool{false, true} {
		rows, err := s.ListBlindQuizQuestions(ctx, QuizFilter{Archived: archived, Limit: 1})
		want := replacement.Question.ID
		if archived {
			want = old
		}
		if err != nil || len(rows) != 1 || rows[0].ID != want {
			t.Fatalf("archived=%v list = %+v, %v", archived, rows, err)
		}
	}
	archived, err := s.QuizQuestionByID(ctx, old)
	if err != nil || archived.Archive == nil {
		t.Fatalf("open archive: %+v, %v", archived.Archive, err)
	}
	dbAnswer(t, s, archived, 1)
	revealed, now, err := s.RevealQuizQuestion(ctx, old)
	if err != nil || !now || revealed.Archive == nil || len(revealed.Grades) != 1 {
		t.Fatalf("reveal archived answer: %+v, %v", revealed, err)
	}
}

func TestQuizArchiveSerializesWithAnswerSave(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	for range 8 {
		id := saveQuiz(t, s, dbQuiz()).Question.ID
		start := make(chan struct{})
		archiveErr := make(chan error, 1)
		answerErr := make(chan error, 1)
		go func() {
			<-start
			_, err := s.ChangeQuizArchive(ctx, archiveTestChange(id))
			archiveErr <- err
		}()
		go func() {
			<-start
			_, err := s.InsertQuizAnswer(ctx, QuizAnswer{
				QuestionID: id, ItemSeq: 2, AnsweredBy: AnsweredByClaudeForOperator,
				Answer: json.RawMessage(`{"field":"stop","price":"100"}`),
			})
			answerErr <- err
		}()
		close(start)
		aerr, qerr := <-archiveErr, <-answerErr
		d, err := s.QuizQuestionByID(ctx, id)
		if qerr != nil || err != nil || len(d.Answers) != 1 {
			t.Fatalf("answer lost: %v, read: %v, answers: %v", qerr, err, d.Answers)
		}
		if aerr != nil {
			if d.Archive != nil || !strings.Contains(aerr.Error(), "quiz_archive_answer_in_progress") {
				t.Fatalf("archive refused incorrectly: %+v, %v", d.Archive, aerr)
			}
		} else {
			var archivedAt time.Time
			err := s.pool.QueryRow(ctx, `SELECT created_at FROM factortrail.quiz_archive_events WHERE question_id = $1`, id).Scan(&archivedAt)
			if err != nil || d.Archive == nil || archivedAt.After(d.Answers[0].CreatedAt) {
				t.Fatalf("archive succeeded after answer: %+v, %v, %v", d.Archive, archivedAt, err)
			}
		}
	}
}

func TestQuizArchivePreservesLearningResults(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	q := dbQuiz()
	q.Items = q.Items[1:2]
	d := saveQuiz(t, s, q)
	id := d.Question.ID
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 1, AnsweredBy: AnsweredByClaudeForOperator,
		Answer: json.RawMessage(`{"field":"stop","price":"100"}`)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RevealQuizQuestion(ctx, id); err != nil {
		t.Fatal(err)
	}
	load := func() ([]QuizDrillQuestion, []QuizWriterStats) {
		t.Helper()
		drill, err := s.ListQuizDrillQuestions(ctx, []string{"risk_reward"})
		if err != nil || len(drill) != 1 || !drill[0].Answered || !drill[0].Graded || !drill[0].Correct {
			t.Fatalf("drill: %+v, %v", drill, err)
		}
		writers, err := s.QuizWriterStats(ctx, QuizWriterFilter{From: d.Question.CreatedAt.Add(-time.Hour), To: d.Question.CreatedAt.Add(time.Hour)})
		if err != nil || len(writers) != 1 || writers[0].Revealed != 1 {
			t.Fatalf("writers: %+v, %v", writers, err)
		}
		return drill, writers
	}
	before, beforeWriters := load()
	if _, err := s.ChangeQuizArchive(ctx, archiveTestChange(id)); err != nil {
		t.Fatal(err)
	}
	after, afterWriters := load()
	if !after[0].Archived {
		t.Fatal("drill did not load the archive marker")
	}
	after[0].Archived = false
	if !reflect.DeepEqual(before, after) || !reflect.DeepEqual(beforeWriters, afterWriters) {
		t.Fatalf("archive changed learning results: %+v / %+v, %+v / %+v", before, after, beforeWriters, afterWriters)
	}
}
