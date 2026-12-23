package predictions

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const (
	QuizArchived = "archived"
	QuizRestored = "restored"

	MaxQuizArchiveIDs  = 50
	MaxQuizArchiveNote = 500
)

// QuizArchiveState is the public metadata for an archived question. The
// operator's note and actor stay in the event history.
type QuizArchiveState struct {
	Reason     string `json:"reason"`
	ReplacedBy *int64 `json:"replaced_by,omitempty"`
}

func quizArchiveState(reason *string, replacedBy *int64) *QuizArchiveState {
	if reason == nil {
		return nil
	}
	return &QuizArchiveState{Reason: *reason, ReplacedBy: replacedBy}
}

type QuizArchiveChange struct {
	QuestionIDs []int64
	Action      string
	Reason      string
	Note        *string
	Actor       string
}

type QuizArchiveResult struct {
	QuestionID int64  `json:"question_id"`
	Status     string `json:"status"`
}

type QuizArchiveRefusal struct {
	QuestionID int64
	Cause      error
}

func (e *QuizArchiveRefusal) Error() string {
	return fmt.Sprintf("question_id %d: %v", e.QuestionID, e.Cause)
}

func (e *QuizArchiveRefusal) Unwrap() error { return e.Cause }

func (c QuizArchiveChange) validate() error {
	if err := ValidQuizAuthor(c.Actor); err != nil {
		return err
	}
	if len(c.QuestionIDs) < 1 || len(c.QuestionIDs) > MaxQuizArchiveIDs {
		return invalid("question_ids must contain 1 to %d ids", MaxQuizArchiveIDs)
	}
	seen := make(map[int64]bool, len(c.QuestionIDs))
	for _, id := range c.QuestionIDs {
		if id < 1 || seen[id] {
			return invalid("question_ids must be positive and unique")
		}
		seen[id] = true
	}
	if c.Note != nil && utf8.RuneCountInString(*c.Note) > MaxQuizArchiveNote {
		return invalid("note is at most %d characters", MaxQuizArchiveNote)
	}
	switch c.Action {
	case QuizArchived:
		switch c.Reason {
		case "repeat", "outdated", "operator_request":
			return nil
		}
		return invalid("archive reason must be repeat, outdated or operator_request")
	case QuizRestored:
		if c.Reason != "" {
			return invalid("a restore must omit reason")
		}
		return nil
	default:
		return invalid("action must be archived or restored")
	}
}

const quizArchiveJoin = ` LEFT JOIN LATERAL (
	SELECT e.action, e.reason, e.replaced_by
	FROM factortrail.quiz_archive_events e WHERE e.question_id = q.id
	ORDER BY e.created_at DESC, e.id DESC LIMIT 1
) archive ON true`

// quizLockKey and lockQuizQuestion use the question lock already taken by the
// answer and reveal stamp triggers in 0012. No UPDATE grant on quiz_questions
// is needed. Acquire batch locks in lock-key order, including modulo collisions.
func quizLockKey(id int64) int32 { return int32(id % 2147483647) }

func lockQuizQuestion(ctx context.Context, tx pgx.Tx, id int64) error {
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(1718907253, $1::integer)`, quizLockKey(id))
	if err != nil {
		return mapError(err)
	}
	return nil
}

func (s *Store) ChangeQuizArchive(ctx context.Context, c QuizArchiveChange) ([]QuizArchiveResult, error) {
	if err := c.validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	ids := slices.Clone(c.QuestionIDs)
	slices.SortFunc(ids, func(a, b int64) int { return cmp.Compare(quizLockKey(a), quizLockKey(b)) })
	for _, id := range ids {
		if err := lockQuizQuestion(ctx, tx, id); err != nil {
			return nil, err
		}
	}
	results := make([]QuizArchiveResult, 0, len(ids))
	for _, id := range c.QuestionIDs {
		status, err := changeQuizArchive(ctx, tx, id, c.Action, c.Reason, c.Actor, c.Note, nil)
		if err != nil {
			return nil, err
		}
		results = append(results, QuizArchiveResult{QuestionID: id, Status: status})
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, mapError(err)
	}
	return results, nil
}

// changeQuizArchive runs after acquiring the question lock, in a separate
// statement so its snapshot sees writers that committed while it waited.
func changeQuizArchive(ctx context.Context, tx pgx.Tx, id int64, action, reason, actor string, note *string, replacedBy *int64) (string, error) {
	var archived, answered, revealed bool
	err := tx.QueryRow(ctx, `SELECT COALESCE(archive.action = 'archived', false),
		EXISTS (SELECT 1 FROM factortrail.quiz_answers WHERE question_id = q.id),
		EXISTS (SELECT 1 FROM factortrail.quiz_reveals WHERE question_id = q.id)
		FROM factortrail.quiz_questions q `+quizArchiveJoin+` WHERE q.id = $1`, id).Scan(&archived, &answered, &revealed)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", &QuizArchiveRefusal{id, ErrQuizNotFound}
	}
	if err != nil {
		return "", mapError(err)
	}
	switch {
	case archived && replacedBy != nil:
		return "", &QuizArchiveRefusal{id, &Rejected{Constraint: "quiz_archive_already_archived"}}
	case archived == (action == QuizArchived):
		return "unchanged", nil
	case action == QuizArchived && answered && !revealed:
		return "", &QuizArchiveRefusal{id, &Rejected{Constraint: "quiz_archive_answer_in_progress"}}
	}
	_, err = tx.Exec(ctx, `INSERT INTO factortrail.quiz_archive_events
		(question_id, action, reason, actor, note, replaced_by) VALUES ($1, $2, $3, $4, $5, $6)`,
		id, action, nullable(reason), actor, note, replacedBy)
	if err != nil {
		return "", mapError(err)
	}
	return "written", nil
}
