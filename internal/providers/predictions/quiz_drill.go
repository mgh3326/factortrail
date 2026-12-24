package predictions

import (
	"context"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// quizDrillConcepts is the learning order and the set of concepts writers can mark.
var quizDrillConcepts = []string{
	"basics", "candle_reading", "support_resistance", "market_structure",
	"trend_reversal", "liquidity_sweep", "trendline", "channel", "order_block",
	"fvg", "fakeout", "trap", "risk_reward", "position_sizing", "moving_average",
	"volume", "rsi", "divergence",
}

func QuizDrillConcepts() []string { return slices.Clone(quizDrillConcepts) }

// quizDrillConceptNames are the Korean display names of those concepts.
var quizDrillConceptNames = map[string]string{
	"basics": "기초", "candle_reading": "캔들 읽기", "support_resistance": "지지와 저항",
	"market_structure": "시장 구조", "trend_reversal": "추세 반전", "liquidity_sweep": "유동성 스윕",
	"trendline": "추세선", "channel": "채널", "order_block": "오더 블록",
	"fvg": "공정가치 갭", "fakeout": "거짓 돌파", "trap": "함정",
	"risk_reward": "손익비", "position_sizing": "포지션 크기", "moving_average": "이동평균",
	"volume": "거래량", "rsi": "RSI", "divergence": "다이버전스",
}

// QuizDrillConceptName is concept's Korean display name, or "" for a concept
// without one.
func QuizDrillConceptName(concept string) string { return quizDrillConceptNames[concept] }

// quizConceptNames are the Korean names of the usual concepts on the revealed
// page and in the answer form.
var quizConceptNames = map[string]string{
	"order_block": "오더블록", "fvg": "FVG(공정가치 갭)", "liquidity_sweep": "유동성 스윕",
	"trendline": "추세선", "channel": "채널", "fakeout": "거짓 돌파", "trap": "트랩(함정)",
	"diamond": "다이아몬드", "adam_eve": "아담 앤 이브", "double": "이중 바닥·천장",
	"double_bottom": "이중 바닥", "double_top": "이중 천장", "cup_handle": "컵앤핸들",
	"head_shoulders": "헤드앤숄더", "inverse_head_and_shoulders": "역헤드앤숄더",
	"support_resistance": "지지와 저항", "support": "지지", "resistance": "저항",
	"risk_reward": "손익비", "stop": "손절", "stop_loss": "손절", "stop_and_risk": "손절과 위험 관리",
	"top_down": "하향식 분석", "chart_hygiene": "차트 정리", "pattern": "차트 패턴", "chart_pattern": "차트 패턴",
	"triangle": "삼각수렴", "wedge": "쐐기형", "flag": "깃발형", "rectangle": "박스권",
	"breakout": "돌파", "retest": "리테스트", "market_structure": "시장 구조", "pivot": "피벗",
	"fibonacci": "피보나치", "volume": "거래량", "trend": "추세",
}

// QuizConceptNames is a copy of those names by concept id.
func QuizConceptNames() map[string]string { return maps.Clone(quizConceptNames) }

// quizConceptNameParts are the words that a name above joins: either one alone
// names the concept.
var quizConceptNameParts = map[string][]string{
	"fvg":    {"FVG", "공정가치 갭"},
	"trap":   {"트랩", "함정"},
	"double": {"이중 바닥", "이중 천장"},
}

// quizAnswerNames is every word that names concept: its id and each name a quiz
// page shows for it.
func quizAnswerNames(concept string) []string {
	names := []string{concept}
	for _, name := range []string{quizDrillConceptNames[concept], quizConceptNames[concept]} {
		if name != "" {
			names = append(names, name)
		}
	}
	return append(names, quizConceptNameParts[concept]...)
}

// QuizDrillQuestion contains only the data shown on the concept drill board.
type QuizDrillQuestion struct {
	ID              int64
	Concept, Prompt string
	Symbol, TF      string
	Step            string
	// Items and AnsweredItems count the items, and LastAnsweredAt is the newest
	// answer among them, all from answers made before the reveal. Answered
	// means every item has one.
	Items, AnsweredItems int
	LastAnsweredAt       *time.Time
	Answered, Revealed   bool
	Graded, Correct      bool
	Archived             bool
}

const listQuizDrillSQL = `
	WITH single_concept AS (
		SELECT question_id, min(concept) AS concept
		FROM factortrail.quiz_items
		GROUP BY question_id
		HAVING min(concept) = max(concept) AND min(concept) = ANY($1::text[])
	)
	SELECT q.id, c.concept, q.prompt, q.symbol, q.tf, COALESCE(q.drill_step, ''),
	       count(*), count(a.id), max(a.created_at),
	       count(a.id) = count(*), r.created_at IS NOT NULL,
	       count(*) FILTER (WHERE g.result IN ('correct', 'partial', 'incorrect')) > 0,
	       count(*) FILTER (WHERE g.result = 'correct') = count(*),
	       COALESCE(archive.action = 'archived', false)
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
	` + quizArchiveJoin + `
	GROUP BY q.id, c.concept, r.created_at, archive.action
	-- An unrevealed question with something to point out stays out unless it is a
	-- drill step: the concept it is listed under would give its answer away.
	HAVING r.created_at IS NOT NULL OR q.drill_step IS NOT NULL OR NOT bool_or(i.kind = 'identify')
	ORDER BY max(a.created_at) DESC NULLS LAST, max(a.id) DESC NULLS LAST, q.id DESC`

// ListQuizDrillQuestions reads the current results in latest-answer order.
// Each question appears once, and a correct question has every item correct.
// An unrevealed question with an identify item and no drill step is left out,
// archived or not, so nothing built from the result can depend on it.
func (s *Store) ListQuizDrillQuestions(ctx context.Context, concepts []string) ([]QuizDrillQuestion, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, listQuizDrillSQL, concepts)
	if err != nil {
		return nil, mapError(err)
	}
	questions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (q QuizDrillQuestion, err error) {
		err = row.Scan(&q.ID, &q.Concept, &q.Prompt, &q.Symbol, &q.TF, &q.Step, &q.Items, &q.AnsweredItems, &q.LastAnsweredAt,
			&q.Answered, &q.Revealed, &q.Graded, &q.Correct, &q.Archived)
		return q, err
	})
	if err != nil {
		return nil, mapError(err)
	}
	return questions, nil
}
