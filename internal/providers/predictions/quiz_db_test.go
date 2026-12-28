package predictions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

var quizTables = []string{"quiz_questions", "quiz_items", "quiz_answers", "quiz_reveals", "quiz_grades", "quiz_author_corrections", "quiz_archive_events"}

// dbQuiz is a resolved question whose window is over: identify (concept
// order_block), level, free and outcome_guess.
func dbQuiz() QuizQuestion {
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-72 * time.Hour)
	anchor := cutoff.Add(-10 * time.Hour).Format(time.RFC3339)
	evidence := json.RawMessage(`{"anchors":[{"bar_open_at":"` + anchor + `"}]}`)
	item := func(concept, kind, key string, tags ...int32) QuizItem {
		return QuizItem{Concept: concept, Kind: kind, AnswerKey: json.RawMessage(key), Evidence: evidence, LectureTags: tags, Explanation: "x"}
	}
	return QuizQuestion{
		Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: cutoff, OutcomeUntil: cutoff.Add(48 * time.Hour),
		Mode: QuizResolved, Prompt: "q1", RoundKey: "r1", SourceRef: "s1",
		Items: []QuizItem{
			item("order_block", QuizIdentify, `{"concept":"order_block","anchors":[{"bar_open_at":"`+anchor+`","price":"200"}]}`, 3, 4),
			item("risk_reward", QuizLevel, `{"field":"stop","price":"100"}`),
			item("support_resistance", QuizFree, `{}`),
			item("fakeout", QuizOutcomeGuess, `{"direction":"up"}`, 9),
		},
	}
}

func saveQuiz(t *testing.T, s *Store, q QuizQuestion) QuizDetail {
	t.Helper()
	d, err := s.SaveQuizQuestion(t.Context(), q)
	if err != nil {
		t.Fatalf("save: %v", err)
	}
	return d
}

// insertLegacyQuizQuestion seeds a question and its items with SQL that names
// only columns present before migration 0040, so a migration rollback test can
// keep its fixture on the schema under test.
func insertLegacyQuizQuestion(t *testing.T, s *Store, q QuizQuestion) int64 {
	t.Helper()
	q, err := q.Normalized()
	if err != nil {
		t.Fatalf("normalize legacy question: %v", err)
	}
	ctx := t.Context()
	columns := []string{"author", "symbol", "tf", "cutoff_at", "outcome_until", "mode", "prompt", "source_ref", "round_key", "request_id"}
	values := []string{"$1::text", "$2::text", "$3::text", "$4::timestamptz", "$5::timestamptz", "$6::text", "$7::text", "$8::text", "$9::text", "$10::bigint"}
	args := []any{q.Author, q.Symbol, q.TF, q.CutoffAt, q.OutcomeUntil, q.Mode, q.Prompt, nullable(q.SourceRef), nullable(q.RoundKey), q.RequestID}
	if q.DrillStep != "" {
		columns = append(columns, "drill_step")
		values = append(values, fmt.Sprintf("$%d::text", len(args)+1))
		args = append(args, q.DrillStep)
	}
	var id int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO factortrail.quiz_questions (`+strings.Join(columns, ", ")+`) VALUES (`+strings.Join(values, ", ")+`) RETURNING id`, args...).Scan(&id); err != nil {
		t.Fatalf("seed legacy question: %v", err)
	}
	for i, item := range q.Items {
		focus, err := json.Marshal(item.Focus)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.pool.Exec(ctx, insertQuizItemSQL, id, i+1, item.Concept, item.LectureTags, item.Kind,
			string(item.AnswerKey), string(item.Evidence), item.Explanation, string(focus)); err != nil {
			t.Fatalf("seed legacy item %d: %v", i+1, err)
		}
	}
	return id
}

// dbAnswer records an answer to item seq of the dbQuiz question d: right for
// items 1 and 4, wrong for item 2, text for item 3.
func dbAnswer(t *testing.T, s *Store, d QuizDetail, seq int) QuizAnswerRow {
	t.Helper()
	anchor := d.Question.CutoffAt.Add(-10 * time.Hour).Format(time.RFC3339)
	answers := map[int]string{
		1: `{"concept":"order_block","anchors":[{"bar_open_at":"` + anchor + `","price":"200"}]}`,
		2: `{"field":"stop","price":"150"}`,
		3: `{"text":"t"}`,
		4: `{"direction":"up"}`,
	}
	row, err := s.InsertQuizAnswer(t.Context(), QuizAnswer{
		QuestionID: d.Question.ID, ItemSeq: seq, AnsweredBy: AnsweredByClaudeForOperator, Answer: json.RawMessage(answers[seq]), Rationale: "why",
	})
	if err != nil {
		t.Fatalf("answer item %d: %v", seq, err)
	}
	return row
}

func constraintOf(err error) string {
	var rej *Rejected
	if errors.As(err, &rej) {
		return rej.Constraint
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.ConstraintName
	}
	return ""
}

func countRows(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(t.Context(), "SELECT count(*) FROM factortrail."+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// quizFlow runs a question from save to a claude grade on s and checks every
// step; it is used for the owner and for the serve role.
func quizFlow(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	saved := saveQuiz(t, s, dbQuiz())
	id := saved.Question.ID
	if saved.RevealedAt != nil || saved.Status() != QuizOpen || len(saved.Items) != 4 {
		t.Fatalf("saved = %+v", saved)
	}
	if d := time.Since(saved.Question.CreatedAt); d < -time.Minute || d > time.Minute {
		t.Errorf("created_at = %v, want the server clock", saved.Question.CreatedAt)
	}
	if !slices.Equal(saved.Items[0].LectureTags, []int32{3, 4}) || len(saved.Items[1].LectureTags) != 0 {
		t.Errorf("lecture_tags = %v %v", saved.Items[0].LectureTags, saved.Items[1].LectureTags)
	}
	view, err := json.Marshal(saved.View())
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"order_block", `"answer_key"`, `"evidence"`, `"explanation"`, `"source_ref"`} {
		if strings.Contains(string(view), secret) {
			t.Errorf("the saved view holds %s: %s", secret, view)
		}
	}

	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 1, AnsweredBy: AnsweredByOperator,
		Answer: json.RawMessage(`{"concept":"order_block","anchors":[]}`)}); !errors.Is(err, ErrInvalid) {
		t.Errorf("identify without a rationale: %v", err)
	}
	if _, err := s.InsertQuizAnswer(ctx, QuizAnswer{QuestionID: id, ItemSeq: 9, AnsweredBy: AnsweredByOperator,
		Answer: json.RawMessage(`{"value":true}`)}); !errors.Is(err, ErrQuizNotFound) {
		t.Errorf("unknown item: %v", err)
	}
	var answers []QuizAnswerRow
	for seq := 1; seq <= 4; seq++ {
		row := dbAnswer(t, s, saved, seq)
		if row.AfterReveal || time.Since(row.CreatedAt) > time.Minute {
			t.Errorf("answer %d = %+v", seq, row)
		}
		answers = append(answers, row)
	}
	_, err = s.InsertQuizGrade(ctx, QuizGrade{AnswerID: answers[2].ID, Grader: GraderClaude, Result: ResultCorrect})
	if constraintOf(err) != "quiz_grades_not_revealed" {
		t.Errorf("grade before the reveal: %v", err)
	}
	if d, err := s.QuizQuestionByID(ctx, id); err != nil || d.Status() != QuizAnswered || len(d.Answers) != 4 || len(d.Grades) != 0 {
		t.Fatalf("answered = %+v, %v", d, err)
	}

	revealed, now, err := s.RevealQuizQuestion(ctx, id)
	if err != nil || !now || revealed.RevealedAt == nil {
		t.Fatalf("reveal = %v %v", now, err)
	}
	results := map[int]string{}
	for _, g := range revealed.Grades {
		if g.Grader != GraderAuto || g.Reason == nil {
			t.Errorf("grade = %+v", g)
		}
		results[g.ItemSeq] = g.Result
	}
	want := map[int]string{1: ResultCorrect, 2: ResultIncorrect, 4: ResultCorrect}
	if fmt.Sprint(results) != fmt.Sprint(want) || len(revealed.Grades) != 3 {
		t.Errorf("auto grades = %v, want %v and none for the free item", results, want)
	}
	again, now, err := s.RevealQuizQuestion(ctx, id)
	if err != nil || now || len(again.Grades) != 3 || !again.RevealedAt.Equal(*revealed.RevealedAt) {
		t.Errorf("second reveal = %v %v %d grades", now, err, len(again.Grades))
	}

	// After the reveal an answer is kept and never scored.
	late := dbAnswer(t, s, saved, 2)
	if !late.AfterReveal {
		t.Errorf("late answer = %+v", late)
	}
	_, err = s.InsertQuizGrade(ctx, QuizGrade{AnswerID: late.ID, Grader: GraderClaude, Result: ResultCorrect})
	if constraintOf(err) != "quiz_grades_after_reveal" {
		t.Errorf("score of a late answer: %v", err)
	}
	if _, err := s.InsertQuizGrade(ctx, QuizGrade{AnswerID: late.ID, Grader: GraderClaude, Result: ResultUngraded}); err != nil {
		t.Errorf("ungraded note on a late answer: %v", err)
	}

	// The free item takes claude's grade only; a claude grade over an auto one
	// becomes current.
	_, err = s.InsertQuizGrade(ctx, QuizGrade{AnswerID: answers[2].ID, Grader: GraderOperator, Result: ResultCorrect})
	if constraintOf(err) != "quiz_grades_free_grader" {
		t.Errorf("operator grade of a free item: %v", err)
	}
	for _, g := range []QuizGrade{
		{AnswerID: answers[2].ID, Grader: GraderClaude, Result: ResultPartial, Reason: "r"},
		{AnswerID: answers[0].ID, Grader: GraderClaude, Result: ResultPartial},
	} {
		if _, err := s.InsertQuizGrade(ctx, g); err != nil {
			t.Fatalf("grade %+v: %v", g, err)
		}
	}
	if _, err := s.InsertQuizGrade(ctx, QuizGrade{AnswerID: 999999, Grader: GraderClaude, Result: ResultCorrect}); !errors.Is(err, ErrQuizNotFound) {
		t.Errorf("grade of no answer: %v", err)
	}
	final, err := s.QuizQuestionByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	items := final.View().Items
	if got := items[0].Answers[0]; got.Result != ResultPartial || len(got.Grades) != 2 {
		t.Errorf("item 1 = %+v, want claude's later grade current", got)
	}
	if got := items[2].Answers[0]; got.Result != ResultPartial {
		t.Errorf("free item = %+v", got)
	}
	if got := items[1].Answers[1]; !got.AfterReveal || got.Result != ResultUngraded {
		t.Errorf("late answer in the view = %+v", got)
	}
}

func TestQuizFromSaveToGrade(t *testing.T) {
	quizFlow(t, migrated(t))
}

func TestQuizLookupsAndListFilters(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	if _, err := s.QuizQuestionByID(ctx, 1); !errors.Is(err, ErrQuizNotFound) {
		t.Errorf("get: %v", err)
	}
	if _, _, err := s.RevealQuizQuestion(ctx, 1); !errors.Is(err, ErrQuizNotFound) {
		t.Errorf("reveal: %v", err)
	}
	open := saveQuiz(t, s, dbQuiz())
	answered := saveQuiz(t, s, dbQuiz())
	dbAnswer(t, s, answered, 1)
	dbAnswer(t, s, answered, 1)
	other := dbQuiz()
	other.RoundKey, other.Items = "r2", other.Items[1:2]
	revealed := saveQuiz(t, s, other)
	if _, _, err := s.RevealQuizQuestion(ctx, revealed.Question.ID); err != nil {
		t.Fatal(err)
	}
	ids := func(f QuizFilter) []int64 {
		t.Helper()
		rows, err := s.ListQuizQuestions(ctx, f)
		if err != nil {
			t.Fatalf("list %+v: %v", f, err)
		}
		out := []int64{}
		for _, r := range rows {
			out = append(out, r.ID)
		}
		return out
	}
	o, a, r := open.Question.ID, answered.Question.ID, revealed.Question.ID
	for name, tc := range map[string]struct {
		filter QuizFilter
		want   []int64
	}{
		"all, newest first":          {QuizFilter{}, []int64{r, a, o}},
		"round":                      {QuizFilter{RoundKey: "r1"}, []int64{a, o}},
		"concept":                    {QuizFilter{Concept: "order_block"}, []int64{a, o}},
		"lecture tag":                {QuizFilter{LectureTag: 9}, []int64{a, o}},
		"concept and tag, one item":  {QuizFilter{Concept: "order_block", LectureTag: 3}, []int64{a, o}},
		"concept and tag, two items": {QuizFilter{Concept: "order_block", LectureTag: 9}, []int64{}},
		"answered":                   {QuizFilter{Status: QuizAnswered}, []int64{a}},
		"revealed":                   {QuizFilter{Status: QuizRevealed}, []int64{r}},
		"limit":                      {QuizFilter{Limit: 1}, []int64{r}},
	} {
		if got := ids(tc.filter); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
	rows, err := s.ListQuizQuestions(ctx, QuizFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if rows[0].Status != QuizRevealed || rows[1].Status != QuizAnswered || rows[1].AnsweredItems != 1 || rows[1].ItemCount != 4 || rows[2].Status != QuizOpen {
		t.Errorf("rows = %+v", rows)
	}
}

func TestQuizSaveIsOneTransaction(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	// The window of a resolved question must be over: the database's rule.
	q := dbQuiz()
	q.OutcomeUntil = time.Now().Add(time.Hour)
	if _, err := s.SaveQuizQuestion(ctx, q); constraintOf(err) != "quiz_questions_resolved" {
		t.Errorf("resolved with an open window: %v", err)
	}
	q.Mode = QuizLive
	q.Items = q.Items[:1]
	if _, err := s.SaveQuizQuestion(ctx, q); err != nil {
		t.Errorf("live with an open window: %v", err)
	}
	q = dbQuiz()
	q.CutoffAt, q.OutcomeUntil, q.Mode = time.Now().Add(time.Hour), time.Now().Add(2*time.Hour), QuizLive
	q.Items = q.Items[1:2]
	if _, err := s.SaveQuizQuestion(ctx, q); constraintOf(err) != "quiz_questions_cutoff" {
		t.Errorf("cutoff in the future: %v", err)
	}
	// The last item fails in the database after the question and three items
	// went in: nothing of them stays.
	questions, items := countRows(t, s, "quiz_questions"), countRows(t, s, "quiz_items")
	q = dbQuiz()
	q.Items[3].Explanation = "a\x00b"
	if _, err := s.SaveQuizQuestion(ctx, q); err == nil {
		t.Fatal("a NUL byte was stored")
	}
	if got, gotItems := countRows(t, s, "quiz_questions"), countRows(t, s, "quiz_items"); got != questions || gotItems != items {
		t.Errorf("after a failed save: %d questions %d items, want %d %d", got, gotItems, questions, items)
	}
}

func TestQuizTablesAreAppendOnly(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	d := saveQuiz(t, s, dbQuiz())
	dbAnswer(t, s, d, 1)
	if _, _, err := s.RevealQuizQuestion(ctx, d.Question.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
		VALUES ($1, 'muse', 'operator', 'test')`, d.Question.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ChangeQuizArchive(ctx, archiveTestChange(d.Question.ID)); err != nil {
		t.Fatal(err)
	}
	column := map[string]string{"quiz_questions": "prompt", "quiz_items": "explanation", "quiz_answers": "rationale",
		"quiz_reveals": "created_at", "quiz_grades": "reason", "quiz_author_corrections": "reason", "quiz_archive_events": "note"}
	for _, table := range quizTables {
		before := countRows(t, s, table)
		if before == 0 {
			t.Fatalf("%s has no row to protect", table)
		}
		for name, sql := range map[string]string{
			"update": "UPDATE factortrail." + table + " SET " + column[table] + " = " + column[table],
			"delete": "DELETE FROM factortrail." + table,
			// CASCADE gets past the foreign keys to the triggers.
			"truncate": "TRUNCATE factortrail." + table + " CASCADE",
			"replica":  "BEGIN; SET LOCAL session_replication_role = replica; DELETE FROM factortrail." + table + "; COMMIT",
		} {
			if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
				t.Errorf("%s %s: err = %v, want append-only refusal", table, name, err)
			}
		}
		if got := countRows(t, s, table); got != before {
			t.Errorf("%s rows = %d, want %d", table, got, before)
		}
	}
}

func TestQuizRawWritesAreStampedAndConstrained(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	d := saveQuiz(t, s, dbQuiz())
	id := d.Question.ID
	const old = "'2000-01-01T00:00:00Z'"
	near := func(what, sql string, args ...any) {
		t.Helper()
		var at time.Time
		if err := s.pool.QueryRow(ctx, sql, args...).Scan(&at); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if since := time.Since(at); since < -time.Minute || since > time.Minute {
			t.Errorf("%s: client created_at survived: %v", what, at)
		}
	}
	near("question", `INSERT INTO factortrail.quiz_questions (created_at, author, symbol, tf, cutoff_at, outcome_until, mode, prompt)
		VALUES (`+old+`, 'ab', 'UPBIT:BTCKRW', '12h', now() - interval '2 days', now() - interval '1 day', 'resolved', 'q2') RETURNING created_at`)
	var answerID int64
	if err := s.pool.QueryRow(ctx, `INSERT INTO factortrail.quiz_answers (created_at, question_id, item_seq, answered_by, answer)
		VALUES (`+old+`, $1, 2, 'operator', '{}') RETURNING id`, id).Scan(&answerID); err != nil {
		t.Fatal(err)
	}
	near("answer", `SELECT created_at FROM factortrail.quiz_answers WHERE id = $1`, answerID)

	refused := func(what, constraint, sql string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql, args...); constraintOf(err) != constraint {
			t.Errorf("%s: err = %v, want %s", what, err, constraint)
		}
	}
	question := `INSERT INTO factortrail.quiz_questions (author, symbol, tf, cutoff_at, outcome_until, mode, prompt)
		VALUES ('ab', 'UPBIT:BTCKRW', $1, now() + $2::interval, now() + $3::interval, $4, 'q')`
	refused("tf", "quiz_questions_tf", question, "2h", "-2 days", "-1 day", "resolved")
	refused("mode", "quiz_questions_mode", question, "1h", "-2 days", "-1 day", "blind")
	refused("cutoff ahead", "quiz_questions_cutoff", question, "1h", "1 hour", "2 hours", "live")
	refused("outcome before cutoff", "quiz_questions_outcome", question, "1h", "-1 day", "-2 days", "live")
	refused("resolved window open", "quiz_questions_resolved", question, "1h", "-1 day", "1 day", "resolved")
	item := `INSERT INTO factortrail.quiz_items (question_id, seq, concept, lecture_tags, kind, answer_key, evidence, explanation)
		VALUES ($1, $2, $3, '{}', $4, '{}', '{}', '')`
	refused("concept", "quiz_items_concept", item, id, 9, "Order Block", "free")
	refused("kind", "quiz_items_kind", item, id, 9, "fvg", "essay")
	refused("identify without rationale", "quiz_answers_rationale",
		`INSERT INTO factortrail.quiz_answers (question_id, item_seq, answered_by, answer, rationale) VALUES ($1, 1, 'operator', '{}', ' ')`, id)
	refused("answered_by", "quiz_answers_answered_by",
		`INSERT INTO factortrail.quiz_answers (question_id, item_seq, answered_by, answer) VALUES ($1, 2, 'claude', '{}')`, id)
	refused("answer to no item", "quiz_answers_item",
		`INSERT INTO factortrail.quiz_answers (question_id, item_seq, answered_by, answer) VALUES ($1, 9, 'operator', '{}')`, id)

	grade := `INSERT INTO factortrail.quiz_grades (created_at, question_id, item_seq, answer_id, grader, result)
		VALUES (` + old + `, $1, $2, $3, $4, $5)`
	refused("grade before the reveal", "quiz_grades_not_revealed", grade, id, 2, answerID, "claude", "correct")
	near("reveal", `INSERT INTO factortrail.quiz_reveals (question_id, created_at) VALUES ($1, `+old+`) RETURNING created_at`, id)
	refused("second reveal", "quiz_reveals_pkey", `INSERT INTO factortrail.quiz_reveals (question_id) VALUES ($1)`, id)
	refused("grade of another item", "quiz_grades_answer", grade, id, 4, answerID, "claude", "correct")
	refused("grader", "quiz_grades_grader", grade, id, 2, answerID, "rule", "correct")
	refused("result", "quiz_grades_result", grade, id, 2, answerID, "claude", "good")
	near("grade", grade+" RETURNING created_at", id, 2, answerID, "claude", "correct")
}

// The reveal and an answer of one question are serialised: an answer written
// but not yet committed when the reveal starts is waited for and scored.
func TestQuizRevealWaitsForAnAnswerInFlight(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	d := saveQuiz(t, s, dbQuiz())
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `INSERT INTO factortrail.quiz_answers (question_id, item_seq, answered_by, answer)
		VALUES ($1, 2, 'operator', '{"field":"stop","price":"100"}')`, d.Question.ID); err != nil {
		t.Fatal(err)
	}
	type outcome struct {
		d   QuizDetail
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		got, _, err := s.RevealQuizQuestion(ctx, d.Question.ID)
		done <- outcome{got, err}
	}()
	deadline := time.Now().Add(3 * time.Second)
	for waiting := 0; waiting == 0; time.Sleep(20 * time.Millisecond) {
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_locks l JOIN pg_database db ON db.oid = l.database
			WHERE l.locktype = 'advisory' AND NOT l.granted AND db.datname = current_database()`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 0 && time.Now().After(deadline) {
			t.Fatal("the reveal did not wait for the answer's lock")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := <-done
	if got.err != nil {
		t.Fatal(got.err)
	}
	if len(got.d.Answers) != 1 || got.d.Answers[0].AfterReveal || len(got.d.Grades) != 1 || got.d.Grades[0].Result != ResultCorrect {
		t.Errorf("answers %+v grades %+v, want the answer scored", got.d.Answers, got.d.Grades)
	}
}

// The GRANTs of docs/service.md (SELECT and INSERT on the five tables) are
// enough for the whole flow, and give no way to change a row.
func TestQuizServeRoleNeedsOnlySelectAndInsert(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_serve_" + hex.EncodeToString(buf)
	// No sequence grant: the new ids are identity columns, which PostgreSQL
	// fills without a privilege check on their sequence.
	grants := []string{"CREATE ROLE " + role + " NOLOGIN", "GRANT USAGE ON SCHEMA factortrail TO " + role}
	for _, table := range quizTables {
		privileges := "SELECT, INSERT"
		if table == "quiz_author_corrections" {
			// Corrections come from the migration seed and operator DB work only:
			// the serve role reads them and never writes them (docs/service.md).
			privileges = "SELECT"
		}
		grants = append(grants, "GRANT "+privileges+" ON factortrail."+table+" TO "+role)
	}
	t.Cleanup(func() {
		// Roles are cluster-wide: drop it before the database goes away.
		_, _ = s.pool.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = s.pool.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})
	for _, sql := range grants {
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cfg := s.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	serve := &Store{pool: pool}
	var user string
	if err := pool.QueryRow(ctx, "SELECT current_user").Scan(&user); err != nil || user != role {
		t.Fatalf("current_user = %q, %v", user, err)
	}
	quizFlow(t, serve)
	// The table grants cover the question and hints columns, and PUBLIC runs
	// their checks.
	saveQuiz(t, serve, textQuiz(2, new("q"), []string{"h"}))
	archiveCandidate := saveQuiz(t, serve, dbQuiz())
	if _, err := serve.ChangeQuizArchive(ctx, QuizArchiveChange{QuestionIDs: []int64{archiveCandidate.Question.ID},
		Action: QuizArchived, Reason: "repeat", Actor: "writer-a"}); err != nil {
		t.Fatalf("archive as the serve role: %v", err)
	}
	if _, err := serve.ListQuizQuestions(ctx, QuizFilter{Status: QuizRevealed}); err != nil {
		t.Errorf("list as the serve role: %v", err)
	}
	// Permission is checked before the foreign key, so an unknown question id
	// still reports the missing privilege.
	var pgErr *pgconn.PgError
	if _, err := pool.Exec(ctx, `INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
		VALUES (1, 'muse', 'serve', 'test')`); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Errorf("serve role insert into quiz_author_corrections = %v, want insufficient privilege", err)
	}
	for _, table := range quizTables {
		for _, sql := range []string{"DELETE FROM factortrail." + table, "TRUNCATE factortrail." + table + " CASCADE",
			"ALTER TABLE factortrail." + table + " DISABLE TRIGGER ALL"} {
			if _, err := pool.Exec(ctx, sql); err == nil {
				t.Errorf("serve role: %s succeeded", sql)
			}
		}
	}
}

// Every read that shows an author uses the latest correction and keeps the
// stored author beside it; a question without one shows its stored author.
func TestQuizAuthorCorrectionsOverrideTheReads(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	corrected := saveQuiz(t, s, dbQuiz())
	plain := saveQuiz(t, s, dbQuiz())
	id := corrected.Question.ID
	correct := func(author string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
			VALUES ($1, $2, 'operator', 'test')`, id, author); err != nil {
			t.Fatal(err)
		}
	}
	listed := func(want int64) QuizSummary {
		t.Helper()
		rows, err := s.ListQuizQuestions(ctx, QuizFilter{})
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.ID == want {
				return r
			}
		}
		t.Fatalf("question %d is not listed", want)
		return QuizSummary{}
	}
	check := func(what, author string) {
		t.Helper()
		got, err := s.QuizQuestionByID(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if v := got.View(); got.Question.Author != author || v.Author != author || v.StoredAuthor != "claude" {
			t.Errorf("%s: get author %q, view %q / stored %q; want %q and stored claude", what, got.Question.Author, v.Author, v.StoredAuthor, author)
		}
		if r := listed(id); r.Author != author || r.StoredAuthor != "claude" {
			t.Errorf("%s: list author %q / stored %q; want %q and stored claude", what, r.Author, r.StoredAuthor, author)
		}
	}
	// Before the reveal the view and the list are blind: no writer metadata.
	if got, err := s.QuizQuestionByID(ctx, id); err != nil {
		t.Fatal(err)
	} else if v := got.View(); v.Author != "" || v.StoredAuthor != "" {
		t.Errorf("unrevealed view shows author %q / stored %q", v.Author, v.StoredAuthor)
	}
	if r := listed(id); r.Author != "" || r.StoredAuthor != "" {
		t.Errorf("unrevealed list shows author %q / stored %q", r.Author, r.StoredAuthor)
	}
	for _, q := range []int64{id, plain.Question.ID} {
		if _, _, err := s.RevealQuizQuestion(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	check("no correction yet", "claude")
	correct("muse")
	check("one correction", "muse")
	correct("dots")
	check("the latest correction wins", "dots")
	if r := listed(plain.Question.ID); r.Author != "claude" || r.StoredAuthor != "claude" {
		t.Errorf("uncorrected question: list author %q / stored %q", r.Author, r.StoredAuthor)
	}
}

// The database refuses a placeholder or a non-name author on a new question, even
// when it is written without the Go checks.
func TestQuizAuthorRuleIsEnforcedForNewRows(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	question := `INSERT INTO factortrail.quiz_questions (author, symbol, tf, cutoff_at, outcome_until, mode, prompt)
		VALUES ($1, 'UPBIT:BTCKRW', '1h', now() - interval '2 days', now() - interval '1 day', 'resolved', 'q')`
	for _, author := range []string{"author", "AUTHOR", "Writer", "unknown", "Claude", "a", "dots service"} {
		if _, err := s.pool.Exec(ctx, question, author); constraintOf(err) != "quiz_questions_author_name" {
			t.Errorf("author %q: err = %v, want quiz_questions_author_name", author, err)
		}
	}
	if _, err := s.pool.Exec(ctx, question, "muse"); err != nil {
		t.Errorf("author muse: %v", err)
	}
}

// Migration 0027 reverses only while no correction exists: the corrections are
// the operator's record, so a down run with rows is refused.
func TestQuizAuthorCorrectionsMigrationDown(t *testing.T) {
	s, corrections := migratedThrough(t, "0027_quiz_author_corrections")
	ctx := t.Context()
	if err := s.MigrateDown(ctx, "0027_quiz_author_corrections"); err != nil {
		t.Fatalf("down when empty: %v", err)
	}
	if applied, err := s.applyOne(ctx, corrections); err != nil || !applied {
		t.Fatalf("up again = %v, %v", applied, err)
	}

	id := insertLegacyQuizQuestion(t, s, dbQuiz())
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
		VALUES ($1, 'muse', 'operator', 'test')`, id); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, "0027_quiz_author_corrections"); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Errorf("down with corrections = %v", err)
	}
}

// A save whose read-back fails rolls the whole save back: the role below may
// write the question and its items but cannot read the corrections, so the save
// is refused and no question is left behind.
func TestQuizSaveRollsBackWhenTheSavedReadFails(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_nocorr_" + hex.EncodeToString(buf)
	grants := []string{"CREATE ROLE " + role + " NOLOGIN", "GRANT USAGE ON SCHEMA factortrail TO " + role}
	for _, table := range quizTables {
		if table == "quiz_author_corrections" {
			continue
		}
		grants = append(grants, "GRANT SELECT, INSERT ON factortrail."+table+" TO "+role)
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = s.pool.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})
	for _, sql := range grants {
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cfg := s.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	serve := &Store{pool: pool}
	before := countRows(t, s, "quiz_questions")
	if _, err := serve.SaveQuizQuestion(ctx, dbQuiz()); err == nil {
		t.Fatal("save with an unreadable corrections table succeeded")
	}
	if got := countRows(t, s, "quiz_questions"); got != before {
		t.Errorf("failed save left %d questions, want %d", got, before)
	}
	if got := countRows(t, s, "quiz_items"); got != 0 {
		t.Errorf("failed save left %d items", got)
	}
}

func sameQuizGrades(a, b []QuizGradeRow) bool {
	return slices.EqualFunc(a, b, func(x, y QuizGradeRow) bool {
		sameReason := x.Reason == nil && y.Reason == nil || x.Reason != nil && y.Reason != nil && *x.Reason == *y.Reason
		return x.ID == y.ID && x.QuestionID == y.QuestionID && x.ItemSeq == y.ItemSeq && x.AnswerID == y.AnswerID &&
			x.CreatedAt.Equal(y.CreatedAt) && x.Grader == y.Grader && x.Result == y.Result && sameReason
	})
}

// A reveal whose read-back fails leaves nothing behind: the role below may
// write the reveal and grades but cannot read the corrections table, so the
// reveal is refused and no reveal or grade row exists. After the grant the
// same call succeeds.
func TestQuizRevealRollsBackWhenTheDetailReadFails(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	saved := saveQuiz(t, s, dbQuiz())
	dbAnswer(t, s, saved, 1)
	dbAnswer(t, s, saved, 2)
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_nocorr_" + hex.EncodeToString(buf)
	grants := []string{"CREATE ROLE " + role + " NOLOGIN", "GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA factortrail TO " + role}
	for _, table := range quizTables {
		if table == "quiz_author_corrections" {
			continue
		}
		grants = append(grants, "GRANT SELECT, INSERT ON factortrail."+table+" TO "+role)
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = s.pool.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})
	for _, sql := range grants {
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	cfg := s.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, c *pgx.Conn) error {
		_, err := c.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	serve := &Store{pool: pool}
	if _, _, err := serve.RevealQuizQuestion(ctx, saved.Question.ID); err == nil {
		t.Fatal("reveal with an unreadable corrections table succeeded")
	}
	if got := countRows(t, s, "quiz_reveals"); got != 0 {
		t.Errorf("failed reveal left %d reveal rows", got)
	}
	if got := countRows(t, s, "quiz_grades"); got != 0 {
		t.Errorf("failed reveal left %d grades", got)
	}
	if _, err := s.pool.Exec(ctx, "GRANT SELECT ON factortrail.quiz_author_corrections TO "+role); err != nil {
		t.Fatal(err)
	}
	revealed, now, err := serve.RevealQuizQuestion(ctx, saved.Question.ID)
	if err != nil || !now || revealed.RevealedAt == nil || len(revealed.Grades) != 2 {
		t.Fatalf("retry after the grant = revealed %v, revealedNow %v, %d grades, err %v; want revealed with 2 grades",
			revealed.RevealedAt != nil, now, len(revealed.Grades), err)
	}
}

// A successful reveal returns the reveal time and the automatic grades that a
// separate read then returns; a second call returns the same detail with
// revealedNow false and writes no row.
func TestQuizRevealReturnsWhatItStored(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	saved := saveQuiz(t, s, dbQuiz())
	id := saved.Question.ID
	dbAnswer(t, s, saved, 1)
	dbAnswer(t, s, saved, 2)
	revealed, now, err := s.RevealQuizQuestion(ctx, id)
	if err != nil || !now {
		t.Fatalf("reveal = %v, %v; want revealedNow true", now, err)
	}
	if revealed.RevealedAt == nil || len(revealed.Grades) != 2 {
		t.Fatalf("revealed detail = %v with %d grades, want a reveal time and 2 grades", revealed.RevealedAt, len(revealed.Grades))
	}
	read, err := s.QuizQuestionByID(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if read.RevealedAt == nil || !read.RevealedAt.Equal(*revealed.RevealedAt) {
		t.Errorf("read reveal time = %v, want %v", read.RevealedAt, revealed.RevealedAt)
	}
	if !sameQuizGrades(revealed.Grades, read.Grades) {
		t.Errorf("revealed grades = %+v, read grades = %+v", revealed.Grades, read.Grades)
	}
	reveals, grades := countRows(t, s, "quiz_reveals"), countRows(t, s, "quiz_grades")
	again, now, err := s.RevealQuizQuestion(ctx, id)
	if err != nil || now {
		t.Fatalf("second reveal = %v, %v; want revealedNow false", now, err)
	}
	if again.RevealedAt == nil || !again.RevealedAt.Equal(*revealed.RevealedAt) || !sameQuizGrades(again.Grades, revealed.Grades) {
		t.Errorf("second reveal detail = %v with %+v, want %v with %+v", again.RevealedAt, again.Grades, revealed.RevealedAt, revealed.Grades)
	}
	if got := countRows(t, s, "quiz_reveals"); got != reveals {
		t.Errorf("second reveal wrote %d reveal rows, want %d", got, reveals)
	}
	if got := countRows(t, s, "quiz_grades"); got != grades {
		t.Errorf("second reveal wrote %d grade rows, want %d", got, grades)
	}
}

// Migration 0027 seeds the operator's eight corrections only onto rows that match
// every fact the operator read: id, stored placeholder author, created_at, symbol,
// tf and cutoff_at. A row that differs in any fact, an already attributed row and
// an unrelated placeholder are left alone, and no stored author changes.
func TestQuizAuthorCorrectionSeedMapsOnlyMatchingRows(t *testing.T) {
	s, _ := migratedThrough(t, "0026_quiz_writers")
	ctx := t.Context()
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var seed Migration
	for _, m := range all {
		if m.Version == "0027_quiz_author_corrections" {
			seed = m
		}
	}
	type legacy struct {
		author, symbol, tf string
		createdAt, cutoff  string
	}
	// created_at is stamped by the server clock, so the test writes it with the
	// stamp trigger disabled for the owner, then restores it.
	rows := map[int64]legacy{
		6:  {"AUTHOR", "BINANCE:BTCUSDT", "4h", "2026-12-17 08:38:10.473026+00", "2026-06-10 00:00:00+00"},
		7:  {"AUTHOR", "BINANCE:ETHUSDT", "4h", "2026-12-17 08:38:13.760728+00", "2026-05-20 00:00:00+00"},
		8:  {"AUTHOR", "BINANCE:BNBUSDT", "1h", "2026-12-17 08:38:16.693193+00", "2026-12-17 08:00:00+00"}, // symbol differs: not this deployment's row
		9:  {"AUTHOR", "UPBIT:BTCKRW", "1h", "2026-12-17 08:38:19.757714+00", "2026-12-17 08:00:00+00"},
		20: {"AUTHOR", "BINANCE:BTCUSDT", "4h", "2026-12-17 09:38:56.471487+00", "2026-06-10 00:00:00+00"},
		21: {"AUTHOR", "BINANCE:ETHUSDT", "4h", "2026-12-17 09:38:57.567373+00", "2026-05-20 00:00:00+00"},
		22: {"AUTHOR", "BINANCE:SOLUSDT", "1h", "2026-12-17 09:38:58.377995+00", "2026-12-17 09:00:00+00"},
		23: {"AUTHOR", "UPBIT:BTCKRW", "1h", "2026-12-17 09:38:59.073946+00", "2026-12-17 09:00:00+00"},
		30: {"author", "UPBIT:BTCKRW", "1h", "2026-12-17 09:40:00+00", "2026-12-17 09:00:00+00"}, // unrelated placeholder
	}
	if _, err := s.pool.Exec(ctx, "ALTER TABLE factortrail.quiz_questions DISABLE TRIGGER quiz_questions_stamp"); err != nil {
		t.Fatal(err)
	}
	for id, r := range rows {
		if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_questions (id, created_at, author, symbol, tf, cutoff_at, outcome_until, mode, prompt)
			OVERRIDING SYSTEM VALUE VALUES ($1, $2::timestamptz, $3, $4, $5, $6::timestamptz, $6::timestamptz + interval '1 day', 'live', 'q')`,
			id, r.createdAt, r.author, r.symbol, r.tf, r.cutoff); err != nil {
			t.Fatalf("legacy row %d: %v", id, err)
		}
	}
	if _, err := s.pool.Exec(ctx, "ALTER TABLE factortrail.quiz_questions ENABLE TRIGGER quiz_questions_stamp"); err != nil {
		t.Fatal(err)
	}
	if applied, err := s.applyOne(ctx, seed); err != nil || !applied {
		t.Fatalf("apply 0027 = %v, %v", applied, err)
	}
	got := map[int64]string{}
	corrRows, err := s.pool.Query(ctx, `SELECT question_id, author FROM factortrail.quiz_author_corrections ORDER BY question_id`)
	if err != nil {
		t.Fatal(err)
	}
	for corrRows.Next() {
		var id int64
		var author string
		if err := corrRows.Scan(&id, &author); err != nil {
			t.Fatal(err)
		}
		got[id] = author
	}
	corrRows.Close()
	if err := corrRows.Err(); err != nil {
		t.Fatal(err)
	}
	want := map[int64]string{6: "muse", 7: "muse", 9: "muse", 20: "dots", 21: "dots", 22: "dots", 23: "dots"}
	if !maps.Equal(got, want) {
		t.Errorf("corrections = %v, want %v", got, want)
	}
	stored, err := s.pool.Query(ctx, `SELECT id, author FROM factortrail.quiz_questions ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for stored.Next() {
		var id int64
		var author string
		if err := stored.Scan(&id, &author); err != nil {
			t.Fatal(err)
		}
		if author != rows[id].author {
			t.Errorf("stored author of %d = %q, want %q unchanged", id, author, rows[id].author)
		}
	}
	stored.Close()
}

// The writer comparison groups by the corrected author: a revealed question
// stored under claude and corrected to muse is counted under muse only.
func TestQuizWriterStatsGroupByTheCorrectedAuthor(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	d := saveQuiz(t, s, dbQuiz())
	if _, _, err := s.RevealQuizQuestion(ctx, d.Question.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
		VALUES ($1, 'muse', 'operator', 'test')`, d.Question.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := s.QuizWriterStats(ctx, QuizWriterFilter{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, st := range stats {
		seen[st.Author] = st.Written
	}
	if seen["muse"] != 1 || seen["claude"] != 0 {
		t.Errorf("writer stats = %v, want muse written 1 and no claude row", seen)
	}
}

func TestQuizBoardLastAnsweredAt(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	unanswered := saveQuiz(t, s, dbQuiz())
	question := saveQuiz(t, s, dbQuiz())
	first := dbAnswer(t, s, question, 2)
	latest := dbAnswer(t, s, question, 2)

	checkBoard := func(wantAuthor string) {
		t.Helper()
		rows, err := s.ListQuizBoardQuestions(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 2 || rows[0].ID != question.Question.ID || rows[1].ID != unanswered.Question.ID {
			t.Fatalf("board rows = %+v", rows)
		}
		if got := rows[0]; got.LastAnsweredAt == nil || !got.LastAnsweredAt.Equal(latest.CreatedAt) || got.AnsweredItems != 1 || got.Author != wantAuthor {
			t.Errorf("board answered summary = %+v, want time %v, one answered item, and author %q", got, latest.CreatedAt, wantAuthor)
		}
		if got := rows[1]; got.LastAnsweredAt != nil || got.AnsweredItems != 0 || got.Author != "" {
			t.Errorf("board unanswered summary = %+v", got)
		}
		// The board keeps the round of a blinded row, to order its set.
		if got := rows[1]; got.RoundKey != nil || got.BoardRound != "r1" {
			t.Errorf("board round = %q with round_key %v, want r1 and none", got.BoardRound, got.RoundKey)
		}
	}
	if !latest.CreatedAt.After(first.CreatedAt) {
		t.Fatalf("test needs distinct ordered answers: %v, %v", first.CreatedAt, latest.CreatedAt)
	}
	checkBoard("")
	revealed, _, err := s.RevealQuizQuestion(ctx, question.Question.ID)
	if err != nil {
		t.Fatal(err)
	}
	postReveal := dbAnswer(t, s, question, 3)
	if revealed.RevealedAt == nil || latest.CreatedAt.After(*revealed.RevealedAt) || !postReveal.CreatedAt.After(*revealed.RevealedAt) {
		t.Fatalf("test needs answers on both sides of reveal: %v, %v, %v", latest.CreatedAt, revealed.RevealedAt, postReveal.CreatedAt)
	}
	checkBoard(question.Question.Author)

	rows, err := s.ListQuizQuestions(ctx, QuizFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].LastAnsweredAt != nil || rows[1].LastAnsweredAt != nil || rows[1].Author != "" {
		t.Errorf("unexpected non-board summaries: %+v", rows)
	}
}
