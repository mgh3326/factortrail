package predictions

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func quizQuestionInsert(q QuizQuestion) (string, []any) {
	const columns = "author, symbol, tf, cutoff_at, outcome_until, mode, prompt, source_ref, round_key, request_id"
	const values = "$1::text, $2::text, $3::text, $4::timestamptz, $5::timestamptz, $6::text, $7::text, $8::text, $9::text, $10::bigint"
	prefix := "INSERT INTO factortrail.quiz_questions (" + columns
	params := values
	const returning = ") RETURNING id, created_at"
	args := []any{q.Author, q.Symbol, q.TF, q.CutoffAt, q.OutcomeUntil, q.Mode, q.Prompt, nullable(q.SourceRef), nullable(q.RoundKey), q.RequestID}
	if q.DrillStep != "" {
		prefix += ", drill_step"
		params += ", $11::text"
		args = append(args, q.DrillStep)
	}
	if q.AnswerUntil != nil {
		prefix += ", answer_until"
		args = append(args, *q.AnswerUntil)
		params += ", $" + strconv.Itoa(len(args)) + "::timestamptz"
	}
	return prefix + ") VALUES (" + params + returning, args
}

// Store the public focus alongside the evidence in the existing JSON column.
const (
	insertQuizItemColumns = `INSERT INTO factortrail.quiz_items
	(question_id, seq, concept, lecture_tags, kind, answer_key, evidence, explanation`
	insertQuizItemValues = `)
	VALUES ($1::bigint, $2::integer, $3::text, $4::integer[], $5::text, $6::text::jsonb, $7::text::jsonb || CASE WHEN $9::text::jsonb = 'null'::jsonb
		THEN '{}'::jsonb ELSE jsonb_build_object('focus', $9::text::jsonb) END, $8::text`
	insertQuizItemSQL = insertQuizItemColumns + insertQuizItemValues + `)`
)

// quizItemInsert names the question and hints columns (migration 0042) only for
// an item that has one, so another item saves on a database without them.
func quizItemInsert(questionID int64, seq int, item QuizItem, focus string) (string, []any) {
	args := []any{questionID, seq, item.Concept, item.LectureTags, item.Kind,
		string(item.AnswerKey), string(item.Evidence), item.Explanation, focus}
	if item.Question == nil && item.Hints == nil {
		return insertQuizItemSQL, args
	}
	return insertQuizItemColumns + ", question, hints" + insertQuizItemValues + ", $10::text, $11::text[])",
		append(args, item.Question, item.Hints)
}

// SaveQuizQuestion validates q and writes it with its items in one
// transaction, then returns it as stored.
func (s *Store) SaveQuizQuestion(ctx context.Context, q QuizQuestion) (QuizDetail, error) {
	q, err := q.Normalized()
	if err != nil {
		return QuizDetail{}, err
	}
	writeCtx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(writeCtx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var request QuizRequest
	if q.RequestID != nil {
		request, err = scanQuizRequest(tx.QueryRow(writeCtx, `SELECT `+quizRequestColumns+`
			FROM factortrail.quiz_requests WHERE id = $1`, *q.RequestID))
		if errors.Is(err, pgx.ErrNoRows) {
			return QuizDetail{}, invalid("request_id does not exist")
		}
		if err != nil {
			return QuizDetail{}, mapError(err)
		}
	}
	if q.Replaces != nil {
		if err := lockQuizQuestion(writeCtx, tx, *q.Replaces); err != nil {
			return QuizDetail{}, err
		}
		var exists bool
		if err := tx.QueryRow(writeCtx, `SELECT EXISTS (SELECT 1 FROM factortrail.quiz_questions WHERE id = $1)`, *q.Replaces).Scan(&exists); err != nil {
			return QuizDetail{}, mapError(err)
		}
		if !exists {
			return QuizDetail{}, &QuizArchiveRefusal{*q.Replaces, ErrQuizNotFound}
		}
	}
	var id int64
	var createdAt time.Time
	insert, args := quizQuestionInsert(q)
	if err := tx.QueryRow(writeCtx, insert, args...).Scan(&id, &createdAt); err != nil {
		var pgErr *pgconn.PgError
		if q.AnswerUntil != nil && errors.As(err, &pgErr) && pgErr.Code == "42703" {
			return QuizDetail{}, invalid("answer_until을 저장하려면 마이그레이션 0043을 먼저 적용하세요.")
		}
		return QuizDetail{}, mapError(err)
	}
	if q.AnswerUntil != nil && !q.AnswerUntil.After(createdAt) {
		return QuizDetail{}, invalid("answer_until은 저장 시각보다 늦어야 합니다.")
	}
	if q.RequestID != nil {
		if err := request.accepts(q, createdAt); err != nil {
			return QuizDetail{}, err
		}
	}
	for i, item := range q.Items {
		focus, err := json.Marshal(item.Focus)
		if err != nil {
			return QuizDetail{}, err
		}
		insert, args := quizItemInsert(id, i+1, item, string(focus))
		if _, err := tx.Exec(writeCtx, insert, args...); err != nil {
			return QuizDetail{}, mapError(err)
		}
	}
	if q.Replaces != nil {
		if _, err := changeQuizArchive(writeCtx, tx, *q.Replaces, QuizArchived, "replaced", q.Author, nil, &id); err != nil {
			return QuizDetail{}, err
		}
	}
	// The saved question is read inside the transaction: a failed read rolls the
	// insert back, so a failed call never leaves a committed question behind.
	d, err := quizDetailIn(writeCtx, tx, id)
	if err != nil {
		return QuizDetail{}, err
	}
	if err := tx.Commit(writeCtx); err != nil {
		return QuizDetail{}, mapError(err)
	}
	return d, nil
}

// quizAuthorCorrectionJoin brings the latest correction of the question's
// author as c.author, when there is one (migration 0027). Every read that shows
// an author uses it, and keeps the stored author beside it.
const quizAuthorCorrectionJoin = `LEFT JOIN LATERAL (
		SELECT k.author FROM factortrail.quiz_author_corrections k
		WHERE k.question_id = q.id ORDER BY k.created_at DESC, k.id DESC LIMIT 1) c ON true`

// JSON lookup also works before migration 0043.
const quizDeadlineSQL = `(to_jsonb(q)->>'answer_until')::timestamptz`

const quizQuestionSQL = `SELECT q.id, q.created_at, COALESCE(c.author, q.author), q.author, q.symbol, q.tf,
		q.cutoff_at, q.outcome_until, ` + quizDeadlineSQL + `, q.mode, q.prompt, q.source_ref, q.round_key, q.request_id, r.created_at, r.first_hits::text, archive.reason, archive.replaced_by
	FROM factortrail.quiz_questions q
	LEFT JOIN factortrail.quiz_reveals r ON r.question_id = q.id
	` + quizAuthorCorrectionJoin + quizArchiveJoin + `
	WHERE q.id = $1::bigint`

// question and hints are read through to_jsonb, so a database without
// migration 0042 reads them as absent.
const quizItemsSQL = `SELECT seq, concept, lecture_tags, kind, answer_key::text, (evidence - 'focus')::text, explanation, COALESCE(evidence->'focus', 'null'::jsonb)::text,
		COALESCE(to_jsonb(quiz_items)->>'question', ''), COALESCE(to_jsonb(quiz_items)->'hints', 'null'::jsonb)::text
	FROM factortrail.quiz_items WHERE question_id = $1::bigint ORDER BY seq`

const quizAnswerColumns = `id, question_id, item_seq, created_at, answered_by, answer::text, rationale`

const quizAnswersSQL = `SELECT ` + quizAnswerColumns + `
	FROM factortrail.quiz_answers WHERE question_id = $1::bigint ORDER BY created_at, id`

const quizGradeColumns = `id, question_id, item_seq, answer_id, created_at, grader, result, reason`

const quizGradesSQL = `SELECT ` + quizGradeColumns + `
	FROM factortrail.quiz_grades WHERE question_id = $1::bigint ORDER BY created_at, id`

// QuizQuestionByID returns everything stored about one question, read in one
// snapshot so a reveal is seen with all its grades or not at all.
func (s *Store) QuizQuestionByID(ctx context.Context, id int64) (QuizDetail, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	return quizDetailIn(ctx, tx, id)
}

// quizDetailIn reads everything stored about one question inside tx, so the
// caller's snapshot decides what it sees.
func quizDetailIn(ctx context.Context, tx pgx.Tx, id int64) (QuizDetail, error) {
	var d QuizDetail
	var err error
	q := &d.Question
	var firstHits, archiveReason *string
	var replacedBy *int64
	err = tx.QueryRow(ctx, quizQuestionSQL, id).Scan(&q.ID, &q.CreatedAt, &q.Author, &q.StoredAuthor, &q.Symbol, &q.TF,
		&q.CutoffAt, &q.OutcomeUntil, &q.AnswerUntil, &q.Mode, &q.Prompt, &q.SourceRef, &q.RoundKey, &q.RequestID, &d.RevealedAt, &firstHits, &archiveReason, &replacedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return QuizDetail{}, ErrQuizNotFound
	}
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	d.Archive = quizArchiveState(archiveReason, replacedBy)
	q.CreatedAt, q.CutoffAt, q.OutcomeUntil = q.CreatedAt.UTC(), q.CutoffAt.UTC(), q.OutcomeUntil.UTC()
	q.SealedWindow = QuizSealed(q.Symbol, q.CutoffAt)
	if d.RevealedAt != nil {
		at := d.RevealedAt.UTC()
		d.RevealedAt = &at
	}

	rows, err := tx.Query(ctx, quizItemsSQL, id)
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	d.Items, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (item QuizItemRow, err error) {
		var key, evidence, focus, hints string
		err = r.Scan(&item.Seq, &item.Concept, &item.LectureTags, &item.Kind, &key, &evidence, &item.Explanation, &focus,
			&item.Question, &hints)
		if err != nil {
			return item, err
		}
		if err := json.Unmarshal([]byte(focus), &item.Focus); err != nil {
			return item, err
		}
		if err := json.Unmarshal([]byte(hints), &item.Hints); err != nil {
			return item, err
		}
		item.AnswerKey, item.Evidence = json.RawMessage(key), json.RawMessage(evidence)
		item.FirstHit = storedFirstHit(item.Evidence)
		return item, nil
	})
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	if d.RevealedAt != nil && firstHits != nil {
		var stored map[string]QuizFirstHitDecision
		if err := json.Unmarshal([]byte(*firstHits), &stored); err != nil {
			return QuizDetail{}, mapError(err)
		}
		for i := range d.Items {
			decision, ok := stored[strconv.Itoa(d.Items[i].Seq)]
			if !ok || (decision.Hit == "" && decision.Reason == "") {
				continue
			}
			d.Items[i].FirstHitDecision = &decision
		}
	}

	rows, err = tx.Query(ctx, quizAnswersSQL, id)
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	d.Answers, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuizAnswerRow, error) { return scanQuizAnswer(r) })
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	for i := range d.Answers {
		d.Answers[i].markDeadline(q.AnswerUntil)
		d.Answers[i].AfterReveal = d.RevealedAt != nil && d.Answers[i].CreatedAt.After(*d.RevealedAt)
	}

	rows, err = tx.Query(ctx, quizGradesSQL, id)
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	d.Grades, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (QuizGradeRow, error) { return scanQuizGrade(r) })
	if err != nil {
		return QuizDetail{}, mapError(err)
	}
	return d, nil
}

const insertQuizAnswerSQL = `INSERT INTO factortrail.quiz_answers
	(question_id, item_seq, answered_by, answer, rationale)
	VALUES ($1::bigint, $2::integer, $3::text, $4::text::jsonb, $5::text)
	RETURNING ` + quizAnswerColumns

// InsertQuizAnswer writes one answer. An answer to a revealed question is
// stored and marked AfterReveal; it is never scored.
func (s *Store) InsertQuizAnswer(ctx context.Context, a QuizAnswer) (QuizAnswerRow, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var kind, key string
	var until *time.Time
	err := s.pool.QueryRow(ctx, `SELECT i.kind, i.answer_key::text, `+quizDeadlineSQL+`
		FROM factortrail.quiz_items i JOIN factortrail.quiz_questions q ON q.id = i.question_id
		WHERE i.question_id = $1::bigint AND i.seq = $2::integer`, a.QuestionID, a.ItemSeq).Scan(&kind, &key, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return QuizAnswerRow{}, ErrQuizNotFound
	}
	if err != nil {
		return QuizAnswerRow{}, mapError(err)
	}
	if err := a.Validate(kind); err != nil {
		return QuizAnswerRow{}, err
	}
	answer, err := NormalizedQuizAnswer(kind, json.RawMessage(key), a.Answer)
	if err != nil {
		return QuizAnswerRow{}, err
	}
	row, err := scanQuizAnswer(s.pool.QueryRow(ctx, insertQuizAnswerSQL,
		a.QuestionID, a.ItemSeq, a.AnsweredBy, string(answer), nullable(a.Rationale)))
	if err != nil {
		return QuizAnswerRow{}, mapError(err)
	}
	row.markDeadline(until)
	// A second statement: the insert's own snapshot may predate a reveal it
	// waited for. Both times are stamped under the same lock.
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM factortrail.quiz_reveals
		WHERE question_id = $1::bigint AND created_at < $2::timestamptz)`, row.QuestionID, row.CreatedAt).Scan(&row.AfterReveal); err != nil {
		return QuizAnswerRow{}, mapError(err)
	}
	return row, nil
}

// gradableSQL reads the answers made before the reveal, with their items.
const gradableSQL = `SELECT a.id, a.item_seq, i.kind, i.answer_key::text, a.answer::text
	FROM factortrail.quiz_answers a
	JOIN factortrail.quiz_items i ON i.question_id = a.question_id AND i.seq = a.item_seq
	JOIN factortrail.quiz_reveals r ON r.question_id = a.question_id
	WHERE a.question_id = $1::bigint AND a.created_at <= r.created_at
	ORDER BY a.id`

type gradable struct {
	answerID          int64
	itemSeq           int
	kind, key, answer string
}

const insertAutoGradeSQL = `INSERT INTO factortrail.quiz_grades
	(question_id, item_seq, answer_id, grader, result, reason)
	VALUES ($1::bigint, $2::integer, $3::bigint, 'auto', $4::text, $5::text)`

// RevealQuizQuestion writes the question's reveal and, in the same
// transaction, the automatic grade of every answer made before it, then
// returns the stored question as that transaction leaves it. A question
// already revealed is returned as it is, with revealedNow false.
func (s *Store) RevealQuizQuestion(ctx context.Context, id int64) (d QuizDetail, revealedNow bool, err error) {
	// The bars are read before the reveal's transaction, which only grades.
	hits, err := s.firstHits(ctx, id)
	if err != nil {
		return QuizDetail{}, false, err
	}
	return s.reveal(ctx, id, hits)
}

// reveal writes the reveal and grades the answers made before it, then reads
// the detail in the same transaction: a failed read rolls the reveal and all
// its grades back. hits holds the decided first_hit parts of the question's
// items, by seq.
func (s *Store) reveal(ctx context.Context, id int64, hits map[int]firstHitResult) (QuizDetail, bool, error) {
	firstHits, err := firstHitsJSON(hits)
	if err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// Read committed: each statement after the reveal's insert, which waits for
	// the question's lock, sees the answers committed during the wait.
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var tf, mode string
	err = tx.QueryRow(ctx, `SELECT tf, mode FROM factortrail.quiz_questions WHERE id = $1::bigint`, id).Scan(&tf, &mode)
	if errors.Is(err, pgx.ErrNoRows) {
		return QuizDetail{}, false, ErrQuizNotFound
	}
	if err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	tag, err := tx.Exec(ctx, `INSERT INTO factortrail.quiz_reveals (question_id, first_hits) VALUES ($1::bigint, $2::text::jsonb)
		ON CONFLICT (question_id) DO NOTHING`, id, firstHits)
	if err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	if tag.RowsAffected() == 0 {
		d, err := quizDetailIn(ctx, tx, id)
		if err != nil {
			return QuizDetail{}, false, err
		}
		return d, false, nil
	}
	rows, err := tx.Query(ctx, gradableSQL, id)
	if err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	answers, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (g gradable, err error) {
		err = r.Scan(&g.answerID, &g.itemSeq, &g.kind, &g.key, &g.answer)
		return g, err
	})
	if err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	for _, g := range answers {
		var result, reason string
		var ok bool
		if hit, declared := hits[g.itemSeq]; declared {
			result, reason = gradeDeclaredOutcome(json.RawMessage(g.key), json.RawMessage(g.answer), hit)
			ok = true
		} else {
			result, reason, ok = GradeQuizAnswer(g.kind, tf, mode, json.RawMessage(g.key), json.RawMessage(g.answer))
		}
		if !ok {
			continue
		}
		if _, err := tx.Exec(ctx, insertAutoGradeSQL, id, g.itemSeq, g.answerID, result, reason); err != nil {
			return QuizDetail{}, false, mapError(err)
		}
	}
	// The detail is read inside the transaction: a failed read rolls the
	// reveal and all its grades back, so a failed call leaves nothing behind.
	d, err := quizDetailIn(ctx, tx, id)
	if err != nil {
		return QuizDetail{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return QuizDetail{}, false, mapError(err)
	}
	return d, true, nil
}

const insertQuizGradeSQL = `INSERT INTO factortrail.quiz_grades
	(question_id, item_seq, answer_id, grader, result, reason)
	SELECT a.question_id, a.item_seq, a.id, $2::text, $3::text, $4::text
	FROM factortrail.quiz_answers a WHERE a.id = $1::bigint
	RETURNING ` + quizGradeColumns

// InsertQuizGrade adds a caller's grade of one answer; the latest grade is the
// current one. The database refuses a grade before the reveal, a score for an
// answer made after it, and another grader than claude on a free item.
func (s *Store) InsertQuizGrade(ctx context.Context, g QuizGrade) (QuizGradeRow, error) {
	if err := g.Validate(); err != nil {
		return QuizGradeRow{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	row, err := scanQuizGrade(s.pool.QueryRow(ctx, insertQuizGradeSQL, g.AnswerID, g.Grader, g.Result, nullable(g.Reason)))
	if errors.Is(err, pgx.ErrNoRows) {
		return QuizGradeRow{}, ErrQuizNotFound
	}
	if err != nil {
		return QuizGradeRow{}, mapError(err)
	}
	return row, nil
}

// quizScoredAnswerSQL selects one scored answer per item, using question q,
// item i and reveal r. Progress on the to-do list includes practice as well.
const quizScoredAnswerSQL = `SELECT a.id, a.created_at
		FROM factortrail.quiz_answers a
		WHERE a.question_id = q.id AND a.item_seq = i.seq
		  AND (r.created_at IS NULL OR a.created_at <= r.created_at)
		  AND a.answered_by IN ('operator','claude_for_operator')
		  AND (` + quizDeadlineSQL + ` IS NULL OR a.created_at <= ` + quizDeadlineSQL + `)
		ORDER BY a.created_at DESC, a.id DESC LIMIT 1`

const listQuizSQL = `SELECT q.id, q.created_at, COALESCE(c.author, q.author), q.author, q.symbol, q.tf, q.cutoff_at, ` + quizDeadlineSQL + `, q.mode,
		q.prompt, q.round_key,
		(SELECT count(*) FROM factortrail.quiz_items i WHERE i.question_id = q.id),
		(SELECT count(DISTINCT a.item_seq) FROM factortrail.quiz_answers a
			WHERE a.question_id = q.id AND (r.created_at IS NULL OR a.created_at <= r.created_at)),
		r.created_at, archive.reason, archive.replaced_by,
		CASE WHEN $8::boolean THEN
			(SELECT max(a.created_at) FROM factortrail.quiz_answers a
				WHERE a.question_id = q.id AND (r.created_at IS NULL OR a.created_at <= r.created_at))
		END,
		COALESCE((SELECT jsonb_agg(jsonb_build_object('seq', i.seq,
			'entry', i.evidence->'first_hit'->>'entry', 'stop', i.evidence->'first_hit'->>'stop',
			'target', i.evidence->'first_hit'->>'target') ORDER BY i.seq)
			FROM factortrail.quiz_items i WHERE i.question_id = q.id AND i.evidence ? 'first_hit'), '[]'::jsonb)
	FROM factortrail.quiz_questions q
	LEFT JOIN factortrail.quiz_reveals r ON r.question_id = q.id
	` + quizAuthorCorrectionJoin + quizArchiveJoin + `
	WHERE ($7::boolean IS NULL OR COALESCE(archive.action = 'archived', false) = $7::boolean)
	  AND ($1::text IS NULL OR (q.round_key = $1::text AND (NOT $6::boolean OR r.created_at IS NOT NULL)))
	  AND (($2::text IS NULL AND $3::integer IS NULL) OR EXISTS (
		SELECT 1 FROM factortrail.quiz_items i WHERE i.question_id = q.id
		  AND ($2::text IS NULL OR i.concept = $2::text)
		  AND ($3::integer IS NULL OR $3::integer = ANY (i.lecture_tags))))
	  AND ($4::text IS NULL
		OR ($4::text = 'revealed' AND r.created_at IS NOT NULL)
		OR ($4::text = 'answered' AND r.created_at IS NULL
			AND EXISTS (SELECT 1 FROM factortrail.quiz_answers a WHERE a.question_id = q.id)))
	ORDER BY q.created_at DESC, q.id DESC
	LIMIT $5::int`

// ListQuizQuestions returns question summaries, newest first.
func (s *Store) ListQuizQuestions(ctx context.Context, f QuizFilter) ([]QuizSummary, error) {
	return s.listQuizQuestions(ctx, f, false, false)
}

// ListBlindQuizQuestions also prevents a round filter from identifying an unrevealed question.
func (s *Store) ListBlindQuizQuestions(ctx context.Context, f QuizFilter) ([]QuizSummary, error) {
	return s.listQuizQuestions(ctx, f, true, false)
}

// ListQuizBoardQuestions reads all three tabs in one snapshot for exact counts.
func (s *Store) ListQuizBoardQuestions(ctx context.Context) ([]QuizSummary, error) {
	return s.listQuizQuestions(ctx, QuizFilter{}, false, true)
}

func (s *Store) listQuizQuestions(ctx context.Context, f QuizFilter, blind, board bool) ([]QuizSummary, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	var limit *int
	var archived *bool
	if !board {
		if f.Limit == 0 {
			f.Limit = DefaultListLimit
		}
		limit, archived = &f.Limit, &f.Archived
	}
	var tag *int
	if f.LectureTag != 0 {
		tag = &f.LectureTag
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listQuizSQL, nullable(f.RoundKey), nullable(f.Concept), tag, nullable(f.Status), limit, blind, archived, board)
	if err != nil {
		return nil, mapError(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (q QuizSummary, err error) {
		var levels []byte
		var archiveReason *string
		var replacedBy *int64
		err = r.Scan(&q.ID, &q.CreatedAt, &q.Author, &q.StoredAuthor, &q.Symbol, &q.TF, &q.CutoffAt, &q.AnswerUntil, &q.Mode, &q.Prompt,
			&q.RoundKey, &q.ItemCount, &q.AnsweredItems, &q.RevealedAt, &archiveReason, &replacedBy, &q.LastAnsweredAt, &levels)
		q.Archive = quizArchiveState(archiveReason, replacedBy)
		if err == nil {
			err = json.Unmarshal(levels, &q.FirstHitLevels)
		}
		q.CreatedAt, q.CutoffAt = q.CreatedAt.UTC(), q.CutoffAt.UTC()
		q.SealedWindow = QuizSealed(q.Symbol, q.CutoffAt)
		switch {
		case q.RevealedAt != nil:
			at := q.RevealedAt.UTC()
			q.RevealedAt, q.Status = &at, QuizRevealed
		case q.AnsweredItems > 0:
			q.Status = QuizAnswered
		default:
			q.Status = QuizOpen
		}
		if board && q.RoundKey != nil {
			q.BoardRound = *q.RoundKey
		}
		return q.Blind(), err
	})
	if err != nil {
		return nil, mapError(err)
	}
	return out, nil
}

func scanQuizAnswer(r pgx.Row) (QuizAnswerRow, error) {
	var row QuizAnswerRow
	var answer string
	if err := r.Scan(&row.ID, &row.QuestionID, &row.ItemSeq, &row.CreatedAt, &row.AnsweredBy, &answer, &row.Rationale); err != nil {
		return QuizAnswerRow{}, err
	}
	row.CreatedAt, row.Answer = row.CreatedAt.UTC(), json.RawMessage(answer)
	return row, nil
}

func scanQuizGrade(r pgx.Row) (QuizGradeRow, error) {
	var row QuizGradeRow
	if err := r.Scan(&row.ID, &row.QuestionID, &row.ItemSeq, &row.AnswerID, &row.CreatedAt, &row.Grader, &row.Result, &row.Reason); err != nil {
		return QuizGradeRow{}, err
	}
	row.CreatedAt = row.CreatedAt.UTC()
	return row, nil
}
