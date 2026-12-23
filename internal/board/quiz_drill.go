package board

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strconv"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

var quizDrillConceptNames = map[string]string{
	"basics": "기초", "candle_reading": "캔들 읽기", "support_resistance": "지지와 저항",
	"market_structure": "시장 구조", "trend_reversal": "추세 반전", "liquidity_sweep": "유동성 스윕",
	"trendline": "추세선", "channel": "채널", "order_block": "오더 블록",
	"fvg": "공정가치 갭", "fakeout": "거짓 돌파", "trap": "함정",
	"risk_reward": "손익비", "position_sizing": "포지션 크기", "moving_average": "이동평균",
	"volume": "거래량", "rsi": "RSI", "divergence": "다이버전스",
}

type quizDrillStore interface {
	ListQuizDrillQuestions(context.Context, []string) ([]predictions.QuizDrillQuestion, error)
}

type quizDrillConcept struct {
	ID, Name                string
	Total, Answered, Streak int
}

type quizDrillPage struct {
	Concepts       []quizDrillConcept
	Selected       *quizDrillConcept
	Questions      []predictions.QuizDrillQuestion
	Previous, Next int
}

const quizDrillPageSize = 3

var quizDrillSteps = []string{predictions.QuizDrillShape, predictions.QuizDrillStop, predictions.QuizDrillTP1, ""}

func (s server) quizDrill(w http.ResponseWriter, r *http.Request) {
	var page quizDrillPage
	concepts := predictions.QuizDrillConcepts()
	selected := r.URL.Query().Get("concept")
	for _, concept := range concepts {
		page.Concepts = append(page.Concepts, quizDrillConcept{ID: concept, Name: quizDrillConceptNames[concept]})
	}
	index := slices.Index(concepts, selected)
	if selected != "" && index == -1 {
		http.NotFound(w, r)
		return
	}
	number := 1
	if raw := r.URL.Query().Get("page"); raw != "" {
		var err error
		number, err = strconv.Atoi(raw)
		if err != nil || number < 1 || index < 0 {
			http.NotFound(w, r)
			return
		}
	}
	store, ok := s.quiz.(quizDrillStore)
	if !ok {
		http.Error(w, "연습 문제를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	if index >= 0 {
		concepts = concepts[index : index+1]
	}
	questions, err := store.ListQuizDrillQuestions(r.Context(), concepts)
	if err != nil {
		http.Error(w, "연습 문제를 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	// The store sorts by the latest pre-reveal answer. Pending and ungraded
	// questions do not affect the streak.
	closedStreak := make(map[string]bool)
	for _, q := range questions {
		if q.HasIdentify && !q.Revealed && q.Step == "" {
			continue // Its concept would give away an unrevealed quiz answer.
		}
		for i := range page.Concepts {
			c := &page.Concepts[i]
			if c.ID != q.Concept {
				continue
			}
			c.Total++
			if q.Answered {
				c.Answered++
			}
			if q.Graded && !closedStreak[q.Concept] {
				if q.Correct {
					c.Streak++
				} else {
					closedStreak[q.Concept] = true
				}
			}
			break
		}
		if q.Concept == selected && !q.Archived {
			page.Questions = append(page.Questions, q)
		}
	}
	if index >= 0 {
		page.Selected = &page.Concepts[index]
		if number-1 > max(0, len(page.Questions)-1)/quizDrillPageSize {
			http.NotFound(w, r)
			return
		}
		slices.SortFunc(page.Questions, func(a, b predictions.QuizDrillQuestion) int {
			order := slices.Index(quizDrillSteps, a.Step) - slices.Index(quizDrillSteps, b.Step)
			if order != 0 {
				return order
			}
			return cmp.Compare(a.ID, b.ID)
		})
		start := (number - 1) * quizDrillPageSize
		end := min(start+quizDrillPageSize, len(page.Questions))
		if end < len(page.Questions) {
			page.Next = number + 1
		}
		page.Previous = number - 1
		page.Questions = page.Questions[start:end]
	}
	s.render(w, r, "quiz-drill", page, http.StatusOK)
}
