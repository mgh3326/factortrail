package predictions

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// QuizDrillQuestion contains only the data shown on the concept drill board.
type QuizDrillQuestion struct {
	ID                 int64
	Concept, Prompt    string
	Symbol, Step       string
	Answered, Revealed bool
	Graded, Correct    bool
}

const listQuizDrillSQL = `
	WITH single_concept AS (
		SELECT question_id, min(concept) AS concept
		FROM factortrail.quiz_items
		GROUP BY question_id
		HAVING min(concept) = max(concept) AND min(concept) = ANY($1::text[])
	)
	SELECT q.id, c.concept, q.prompt, q.symbol, COALESCE(q.drill_step, ''),
	       count(a.id) > 0, r.created_at IS NOT NULL,
	       count(*) FILTER (WHERE g.result IN ('correct', 'partial', 'incorrect')) > 0,
	       count(*) FILTER (WHERE g.result = 'correct') = count(*)
	FROM single_concept c
	JOIN factortrail.quiz_questions q ON q.id = c.question_id
	JOIN factortrail.quiz_items i ON i.question_id = q.id
	LEFT JOIN factortrail.quiz_reveals r ON r.question_id = q.id
	LEFT JOIN LATERAL (
		SELECT a.id, a.created_at
		FROM factortrail.quiz_answers a
		WHERE a.question_id = q.id AND a.item_seq = i.seq
		  AND (r.created_at IS NULL OR a.created_at <= r.created_at)
		ORDER BY a.created_at DESC, a.id DESC LIMIT 1
	) a ON true
	LEFT JOIN LATERAL (
		SELECT g.result FROM factortrail.quiz_grades g
		WHERE r.created_at IS NOT NULL AND g.question_id = q.id AND g.answer_id = a.id
		ORDER BY g.created_at DESC, g.id DESC LIMIT 1
	) g ON true
	GROUP BY q.id, c.concept, r.created_at
	ORDER BY max(a.created_at) DESC NULLS LAST, max(a.id) DESC NULLS LAST, q.id DESC`

// ListQuizDrillQuestions reads the current results in latest-answer order.
// Each question appears once, and a correct question has every item correct.
func (s *Store) ListQuizDrillQuestions(ctx context.Context, concepts []string) ([]QuizDrillQuestion, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listQuizDrillSQL, concepts)
	if err != nil {
		return nil, mapError(err)
	}
	questions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (q QuizDrillQuestion, err error) {
		err = row.Scan(&q.ID, &q.Concept, &q.Prompt, &q.Symbol, &q.Step, &q.Answered, &q.Revealed, &q.Graded, &q.Correct)
		return q, err
	})
	if err != nil {
		return nil, mapError(err)
	}
	return questions, nil
}
