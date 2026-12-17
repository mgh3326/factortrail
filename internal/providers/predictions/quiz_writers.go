package predictions

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

const MaxQuizRatingNote = 500

func QuizOperatorRaterKey(email string) string {
	hash := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(email))))
	return fmt.Sprintf("operator-%x", hash[:16])
}

type QuizRating struct {
	QuestionID int64  `json:"question_id"`
	Rater      string `json:"rater"`
	Clarity    int    `json:"clarity"`
	KeyCorrect string `json:"key_correct"`
	Usefulness int    `json:"usefulness"`
	Difficulty string `json:"difficulty"`
	Note       string `json:"note,omitempty"`
}

func (r QuizRating) Validate() error {
	if r.QuestionID < 1 || strings.TrimSpace(r.Rater) == "" || len(r.Rater) > MaxAuthor {
		return invalid("question_id and rater are required")
	}
	if r.Clarity < 1 || r.Clarity > 5 || r.Usefulness < 1 || r.Usefulness > 5 {
		return invalid("clarity and usefulness must be between 1 and 5")
	}
	if !slices.Contains([]string{"yes", "no", "partly"}, r.KeyCorrect) {
		return invalid("key_correct must be yes, no or partly")
	}
	if !slices.Contains([]string{"easy", "right", "hard"}, r.Difficulty) {
		return invalid("difficulty must be easy, right or hard")
	}
	if utf8.RuneCountInString(r.Note) > MaxQuizRatingNote {
		return invalid("note must be at most %d characters", MaxQuizRatingNote)
	}
	return nil
}

func (s *Store) RateQuizQuestion(ctx context.Context, r QuizRating) (int64, error) {
	r.Rater = strings.TrimSpace(r.Rater)
	if err := r.Validate(); err != nil {
		return 0, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var id int64
	err := s.pool.QueryRow(ctx, `INSERT INTO factortrail.quiz_ratings
		(question_id, rater, clarity, key_correct, usefulness, difficulty, note)
		SELECT question_id, $2, $3, $4, $5, $6, $7 FROM factortrail.quiz_reveals WHERE question_id = $1
		RETURNING id`, r.QuestionID, r.Rater, r.Clarity, r.KeyCorrect, r.Usefulness, r.Difficulty, r.Note).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, invalid("question must be revealed before rating")
	}
	if err != nil {
		return 0, mapError(err)
	}
	return id, nil
}

// The sealed dates are UTC and the upper endpoint is exclusive.
var quizSealedFrom = time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC)
var quizSealedTo = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)

func quizCrypto(market string) bool { return market == "binance" || market == "upbit" }

// QuizSealed marks crypto cutoffs inside the half-open sealed window.
func QuizSealed(symbol string, cutoff time.Time) bool {
	market, _, _ := strings.Cut(strings.ToLower(symbol), ":")
	return quizCrypto(market) && !cutoff.Before(quizSealedFrom) && cutoff.Before(quizSealedTo)
}

const QuizSealedNote = "This date is inside a sealed test window (2026-07-01 to 2026-12-31 UTC). The row is stored."

type QuizRequestSpec struct {
	Concepts []string  `json:"concepts"`
	Market   string    `json:"market"`
	DateFrom time.Time `json:"date_from"`
	DateTo   time.Time `json:"date_to"`
	Count    int       `json:"count"`
	Deadline time.Time `json:"deadline"`
}

func (r QuizRequestSpec) Validate(now time.Time) error {
	if !quizCrypto(r.Market) {
		return invalid("market must be binance or upbit")
	}
	if r.DateFrom.IsZero() || !r.DateTo.After(r.DateFrom) {
		return invalid("date_from must precede date_to")
	}
	if r.DateFrom.Before(quizSealedTo) && r.DateTo.After(quizSealedFrom) {
		return invalid("request dates overlap the sealed crypto window")
	}
	if !r.Deadline.After(now) {
		return invalid("deadline must be in the future")
	}
	if r.Count < 1 || r.Count > MaxListLimit || len(r.Concepts) < 1 || len(r.Concepts) > MaxQuizItems {
		return invalid("request needs 1 to %d questions and 1 to %d concepts", MaxListLimit, MaxQuizItems)
	}
	for i, concept := range r.Concepts {
		if !conceptRE.MatchString(concept) || slices.Contains(r.Concepts[:i], concept) {
			return invalid("request concepts must be distinct and match %s", conceptRE)
		}
	}
	return nil
}

func (r QuizRequestSpec) accepts(q QuizQuestion, now time.Time) error {
	market, _, _ := strings.Cut(strings.ToLower(q.Symbol), ":")
	if market != r.Market || q.CutoffAt.Before(r.DateFrom) || !q.CutoffAt.Before(r.DateTo) || !now.Before(r.Deadline) {
		return invalid("question must match the request market, cutoff range and deadline")
	}
	for _, item := range q.Items {
		if !slices.Contains(r.Concepts, item.Concept) {
			return invalid("question contains a concept outside the request")
		}
	}
	return nil
}

type QuizRequest struct {
	ID        int64     `json:"id"`
	CreatedAt time.Time `json:"created_at"`
	QuizRequestSpec
}

const quizRequestColumns = `id, created_at, concepts, market, date_from, date_to, question_count, deadline`

func scanQuizRequest(row pgx.Row) (r QuizRequest, err error) {
	err = row.Scan(&r.ID, &r.CreatedAt, &r.Concepts, &r.Market, &r.DateFrom, &r.DateTo, &r.Count, &r.Deadline)
	return r, err
}

func (s *Store) CreateQuizRequest(ctx context.Context, r QuizRequestSpec) (QuizRequest, error) {
	if err := r.Validate(time.Now()); err != nil {
		return QuizRequest{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	out, err := scanQuizRequest(s.pool.QueryRow(ctx, `INSERT INTO factortrail.quiz_requests
		(concepts, market, date_from, date_to, question_count, deadline) VALUES ($1,$2,$3,$4,$5,$6)
		RETURNING `+quizRequestColumns, r.Concepts, r.Market, r.DateFrom, r.DateTo, r.Count, r.Deadline))
	if err != nil {
		return out, mapError(err)
	}
	return out, nil
}

func (s *Store) ListQuizRequests(ctx context.Context, limit int) ([]QuizRequest, error) {
	if limit == 0 {
		limit = DefaultListLimit
	}
	if limit < 1 || limit > MaxListLimit {
		return nil, invalid("limit must be 1 to %d", MaxListLimit)
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT `+quizRequestColumns+` FROM factortrail.quiz_requests
		ORDER BY created_at DESC, id DESC LIMIT $1`, limit)
	if err != nil {
		return nil, mapError(err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (QuizRequest, error) { return scanQuizRequest(row) })
	if err != nil {
		return out, mapError(err)
	}
	return out, nil
}

func (s *Store) RecordQuizSaveRefusal(ctx context.Context, author string, requestID *int64) error {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.quiz_save_refusals (author, request_id)
		VALUES ($1, (SELECT id FROM factortrail.quiz_requests WHERE id = $2))`, author, requestID)
	if err != nil {
		return mapError(err)
	}
	return nil
}

type QuizWriterFilter struct {
	From      time.Time `json:"from"`
	To        time.Time `json:"to"`
	RequestID *int64    `json:"request_id,omitempty"`
}

func (f QuizWriterFilter) Validate() error {
	if f.From.IsZero() || !f.To.After(f.From) || (f.RequestID != nil && *f.RequestID < 1) {
		return invalid("from must precede to and request_id must be positive")
	}
	return nil
}

type QuizWriterStats struct {
	Author            string   `json:"author"`
	Written           int      `json:"written"`
	Refused           int      `json:"refused"`
	Revealed          int      `json:"revealed"`
	Sealed            int      `json:"sealed"`
	SolveRate         *float64 `json:"operator_solve_rate"`
	AverageClarity    *float64 `json:"average_clarity"`
	AverageUsefulness *float64 `json:"average_usefulness"`
	KeyCorrectShare   *float64 `json:"key_correct_share"`
	DifficultyEasy    int      `json:"difficulty_easy"`
	DifficultyRight   int      `json:"difficulty_right"`
	DifficultyHard    int      `json:"difficulty_hard"`
	LectureTags       []int32  `json:"lecture_tags"`
	DuplicateShare    *float64 `json:"duplicate_share"`
}

// Dates select the cohort by save/refusal time. Only revealed questions enter
// writer comparisons, including coverage and duplicate matching. A solve is a correct latest grade on
// the latest pre-reveal operator answer per item, among graded items.
const quizWriterStatsSQL = `
WITH cohort AS (
	-- author is the latest correction's author when one exists (migration 0027).
	SELECT q.id, q.created_at, COALESCE(c.author, q.author) AS author, q.symbol, q.tf, q.cutoff_at, q.outcome_until,
		q.mode, q.prompt, q.source_ref, q.round_key, q.request_id, r.created_at AS revealed_at,
		EXISTS (SELECT 1 FROM factortrail.quiz_questions other
			JOIN factortrail.quiz_reveals other_reveal ON other_reveal.question_id = other.id
			WHERE other.symbol = q.symbol AND other.tf = q.tf AND other.id <> q.id
			  AND other.cutoff_at BETWEEN q.cutoff_at - interval '24 hours' AND q.cutoff_at + interval '24 hours') AS duplicate
	FROM factortrail.quiz_questions q JOIN factortrail.quiz_reveals r ON r.question_id = q.id
	LEFT JOIN LATERAL (
		SELECT k.author FROM factortrail.quiz_author_corrections k
		WHERE k.question_id = q.id ORDER BY k.created_at DESC, k.id DESC LIMIT 1) c ON true
	WHERE q.created_at >= $1 AND q.created_at < $2 AND ($3::bigint IS NULL OR q.request_id = $3)
), written AS (
	SELECT author, count(*) AS written, count(revealed_at) AS revealed, count(*) FILTER (WHERE split_part(symbol, ':', 1) IN ('BINANCE','UPBIT')
			AND cutoff_at >= $4::timestamptz AND cutoff_at < $5::timestamptz) AS sealed,
		avg(duplicate::int) AS duplicate_share
	FROM cohort GROUP BY author
), refused AS (
	SELECT author, count(*) AS refused FROM factortrail.quiz_save_refusals
	WHERE created_at >= $1 AND created_at < $2 AND ($3::bigint IS NULL OR request_id = $3)
	GROUP BY author
), last_answers AS (
	SELECT DISTINCT ON (a.question_id, a.item_seq) c.author, a.id
	FROM cohort c JOIN factortrail.quiz_answers a ON a.question_id = c.id
	WHERE a.created_at <= c.revealed_at AND a.answered_by IN ('operator','claude_for_operator')
	ORDER BY a.question_id, a.item_seq, a.created_at DESC, a.id DESC
), solved AS (
	SELECT a.author, avg((g.result = 'correct')::int) FILTER (WHERE g.result <> 'ungraded') AS solve_rate
	FROM last_answers a JOIN LATERAL (
		SELECT result FROM factortrail.quiz_grades WHERE answer_id = a.id
		ORDER BY created_at DESC, id DESC LIMIT 1
	) g ON true GROUP BY a.author
), last_ratings AS (
	SELECT DISTINCT ON (r.question_id, r.rater) c.author, r.clarity, r.usefulness, r.key_correct, r.difficulty
	FROM cohort c JOIN factortrail.quiz_ratings r ON r.question_id = c.id
	ORDER BY r.question_id, r.rater, r.created_at DESC, r.id DESC
), ratings AS (
	SELECT author, avg(clarity) AS clarity, avg(usefulness) AS usefulness, avg((key_correct = 'yes')::int) AS key_correct,
		count(*) FILTER (WHERE difficulty = 'easy') AS easy,
		count(*) FILTER (WHERE difficulty = 'right') AS right_count,
		count(*) FILTER (WHERE difficulty = 'hard') AS hard
	FROM last_ratings GROUP BY author
), coverage AS (
	SELECT c.author, array_agg(DISTINCT tag ORDER BY tag) AS tags
	FROM cohort c JOIN factortrail.quiz_items i ON i.question_id = c.id
	CROSS JOIN LATERAL unnest(i.lecture_tags) AS t(tag) GROUP BY c.author
)
SELECT author, coalesce(w.written, 0), coalesce(f.refused, 0), coalesce(w.revealed, 0), coalesce(w.sealed, 0),
	s.solve_rate::float8, r.clarity::float8, r.usefulness::float8, r.key_correct::float8,
	coalesce(r.easy, 0), coalesce(r.right_count, 0), coalesce(r.hard, 0),
	coalesce(c.tags, '{}'::integer[]), w.duplicate_share::float8
FROM written w FULL JOIN refused f USING (author)
LEFT JOIN solved s USING (author) LEFT JOIN ratings r USING (author) LEFT JOIN coverage c USING (author)
ORDER BY author`

func (s *Store) QuizWriterStats(ctx context.Context, f QuizWriterFilter) ([]QuizWriterStats, error) {
	if err := f.Validate(); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, quizWriterStatsSQL, f.From, f.To, f.RequestID, quizSealedFrom, quizSealedTo)
	if err != nil {
		return nil, mapError(err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (v QuizWriterStats, err error) {
		err = r.Scan(&v.Author, &v.Written, &v.Refused, &v.Revealed, &v.Sealed, &v.SolveRate, &v.AverageClarity, &v.AverageUsefulness,
			&v.KeyCorrectShare, &v.DifficultyEasy, &v.DifficultyRight, &v.DifficultyHard, &v.LectureTags, &v.DuplicateShare)
		return v, err
	})
	if err != nil {
		return out, mapError(err)
	}
	return out, nil
}
