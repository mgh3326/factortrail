package board

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The Korean text of a revealed quiz question (hk 9317). Everything here is
// built from predictions.QuizView, which holds no answer before the reveal.

// quizConceptText names the usual concepts; another concept is shown as stored.
var quizConceptText = predictions.QuizConceptNames()

var quizKindText = map[string]string{
	predictions.QuizIdentify: "찾기", predictions.QuizLevel: "가격", predictions.QuizYesNo: "예·아니요",
	predictions.QuizChoice: "선택", predictions.QuizPlan: "매매 계획", predictions.QuizFree: "서술",
	predictions.QuizOutcomeGuess: "결과 예상", predictions.QuizNumber: "숫자",
}

var quizFieldText = map[string]string{
	"entry": "진입가", "stop": "손절가", "target": "목표가", "invalidation": "무효화 가격",
	"box_top": "박스 상단", "box_bottom": "박스 하단", "neckline": "넥라인", "tp1": "1차 목표", "tp2": "2차 목표",
	"quantity": "수량", "notional": "명목 금액", "exposure_pct": "노출 비율", "loss_pct": "손실 비율",
	"avg_price": "평균 가격", "planned_loss": "계획 손실", "r": "R",
}

var (
	quizDecisionText         = map[string]string{"enter": "진입", "wait": "대기", "pass": "패스"}
	quizDirectionText        = map[string]string{"up": "상승", "down": "하락", "range": "횡보"}
	quizFirstHitText         = map[string]string{"target": "목표 먼저", "stop": "손절 먼저", "none": "둘 다 닿지 않음"}
	quizFirstHitDecisionText = map[string]string{
		"target": "목표가에 먼저 닿았습니다.",
		"stop":   "손절가에 먼저 닿았습니다.",
		"none":   "진입한 뒤 손절가나 목표가에 닿지 않았거나, 진입가에 닿지 않았습니다.",
	}
)

// quizAskText names a field where the page asks for it: a bare R says too
// little on an empty box.
func quizAskText(field string) string {
	if field == "r" {
		return "손익비(R)"
	}
	return quizText(quizFieldText, field)
}

func quizText(table map[string]string, key string) string {
	if text, ok := table[key]; ok {
		return text
	}
	return key
}

// quizCard is one numbered spot: its evidence bar in words.
type quizCard struct {
	N, Item        int
	Concept, Label string
	Bar            string // the bar's KST time and price, without a repeat of Label
}

// quizRow is one line of a readable answer key.
type quizRow struct{ Name, Value string }

// quizKeyView is one revealed item.
type quizKeyView struct {
	Seq                        int
	Concept, Kind, Explanation string
	Focus                      string // the public range and reference prices
	Question                   string // the item's own, when it has one
	Hints                      []string
	Rows                       []quizRow
	// Mine is the operator's answer in Korean lines; Grade is nil without one.
	Mine     []quizRow
	Grade    *quizGradeView
	Practice []quizPractice
	Mark     quizMark
	Spots    []quizCard
}

func quizPrice(value string) string { return grouped(trimDecimal(value)) }

// quizUnitValue is a number value with its unit, when it has one.
func quizUnitValue(value, unit string) string {
	if unit == "" {
		return quizPrice(value)
	}
	return quizPrice(value) + " " + unit
}

func quizBarTime(at time.Time) string { return at.In(kst).Format("2006-01-02 15:04") + " KST" }

// Stock daily opens identify a trading date. Deadlines and cutoffs remain instants.
func quizOpenLabel(view predictions.QuizView, at time.Time) string {
	if !quizStockDaily(view) {
		return quizBarTime(at)
	}
	exchange, _, _ := strings.Cut(view.Symbol, ":")
	market, _ := chartseries.StockRoute(exchange)
	return time.Unix(chartseries.EquityChartDate(market, at), 0).UTC().Format(time.DateOnly)
}

// quizFocusText is an item's public time range and reference prices, written on
// the item so they can be read without a chart.
func quizFocusText(f *predictions.QuizFocus) string {
	if f == nil {
		return ""
	}
	text := "표시된 기간 " + strings.TrimSuffix(quizBarTime(f.From), " KST") + " ~ " + quizBarTime(f.Until)
	prices := make([]string, len(f.ReferencePrices))
	for i, price := range f.ReferencePrices {
		prices[i] = quizPrice(price)
	}
	if len(prices) > 0 {
		text += " · 기준가 " + strings.Join(prices, " / ")
	}
	return text
}

// quizCards is one card per spot, numbered as quizSpots numbers the anchors.
func quizCards(view predictions.QuizView) []quizCard {
	items := view.Items
	var cards []quizCard
	for _, item := range items {
		for _, a := range quizAnchors(item.Evidence) {
			card := quizCard{N: len(cards) + 1, Item: item.Seq, Concept: quizText(quizConceptText, item.Concept), Label: a.Label}
			var bar []string
			if card.Label == "" {
				card.Label = "근거 봉 " + quizOpenLabel(view, a.BarOpenAt)
			} else {
				bar = append(bar, quizOpenLabel(view, a.BarOpenAt))
			}
			if price := a.Price; price != "" {
				price = quizPrice(price)
				if a.PriceHigh != "" {
					price += " ~ " + quizPrice(a.PriceHigh)
				}
				bar = append(bar, price)
			}
			card.Bar = strings.Join(bar, " · ")
			cards = append(cards, card)
		}
	}
	return cards
}

type quizPractice struct {
	Rows  []quizRow
	Grade *quizGradeView
}

func quizKeys(view predictions.QuizView) []quizKeyView {
	items := view.Items
	out := make([]quizKeyView, 0, len(items))
	cards := quizCards(view)
	for _, item := range items {
		v := quizKeyView{Seq: item.Seq, Concept: quizText(quizConceptText, item.Concept), Kind: quizText(quizKindText, item.Kind),
			Focus: quizFocusText(item.Focus), Question: item.Question, Hints: item.Hints,
			Rows: quizKeyRows(view, item), Mark: quizMarkOf(item)}
		for _, card := range cards {
			if card.Item == item.Seq {
				v.Spots = append(v.Spots, card)
			}
		}
		if item.Explanation != nil {
			v.Explanation = *item.Explanation
		}
		if answer, ok := quizScoredAnswer(item); ok {
			v.Mine, v.Grade = quizAnswerRows(view, item, answer), quizGrade(answer)
		}
		for _, a := range item.Answers {
			if !a.AfterReveal && a.Late != nil && *a.Late {
				v.Practice = append(v.Practice, quizPractice{quizAnswerRows(view, item, a), quizGrade(a)})
			}
		}
		out = append(out, v)
	}
	return out
}

// quizKeyRows reads an item's answer key as Korean lines.
func quizKeyRows(view predictions.QuizView, item predictions.QuizItemView) []quizRow {
	mode := view.Mode
	var rows []quizRow
	add := func(name, value string) { rows = append(rows, quizRow{name, value}) }
	switch item.Kind {
	case predictions.QuizIdentify:
		var k struct {
			Concept      string                   `json:"concept"`
			Anchors      []predictions.QuizAnchor `json:"anchors"`
			TolerancePct string                   `json:"tolerance_pct"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		add("개념", quizText(quizConceptText, k.Concept))
		for i, a := range k.Anchors {
			value := quizOpenLabel(view, a.BarOpenAt)
			if a.Price != "" {
				value += " · " + quizPrice(a.Price)
			}
			add(fmt.Sprintf("위치 %d", i+1), value)
		}
		if k.TolerancePct != "" {
			add("허용 오차", "2봉 이내 · 가격 "+k.TolerancePct+"%")
		}
	case predictions.QuizLevel:
		var k struct {
			Field        string `json:"field"`
			Price        string `json:"price"`
			TolerancePct string `json:"tolerance_pct"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		add(quizText(quizFieldText, k.Field), quizPrice(k.Price))
		if k.TolerancePct != "" {
			add("허용 오차", k.TolerancePct+"%")
		}
	case predictions.QuizNumber:
		var k struct {
			Field        string `json:"field"`
			Value        string `json:"value"`
			TolerancePct string `json:"tolerance_pct"`
			Unit         string `json:"unit"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		add(quizText(quizFieldText, k.Field), quizUnitValue(k.Value, k.Unit))
		if k.TolerancePct != "" {
			add("허용 오차", k.TolerancePct+"%")
		}
	case predictions.QuizYesNo:
		var k struct {
			Value *bool `json:"value"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil || k.Value == nil {
			break
		}
		if *k.Value {
			add("정답", "예")
		} else {
			add("정답", "아니요")
		}
	case predictions.QuizChoice:
		var k struct {
			Options []string `json:"options"`
			Correct []int    `json:"correct"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		for i, option := range k.Options {
			if slices.Contains(k.Correct, i) {
				add(fmt.Sprintf("정답 · %d번", i+1), option)
			}
		}
		var others []string
		for i, option := range k.Options {
			if !slices.Contains(k.Correct, i) {
				others = append(others, fmt.Sprintf("%d번 %s", i+1, option))
			}
		}
		if len(others) > 0 {
			add("다른 보기", strings.Join(others, " / "))
		}
	case predictions.QuizPlan:
		var k struct {
			quizPlanKey
			TolerancePct map[string]string `json:"tolerance_pct"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		add("결정", quizText(quizDecisionText, k.Decision))
		add("진입", quizPrice(k.Entry))
		add("손절", quizPrice(k.Stop))
		add("1차 목표", quizPrice(k.TP1))
		if k.TP2 != "" {
			add("2차 목표", quizPrice(k.TP2))
		}
		if r := k.reward(); r != "" {
			add("손익비(R)", r)
		}
		fields := []string{"entry", "stop", "tp1"}
		if k.TP2 != "" {
			fields = append(fields, "tp2")
		}
		var tolerances []string
		common := k.TolerancePct["entry"]
		for _, field := range fields {
			pct := k.TolerancePct[field]
			if pct != common {
				common = ""
			}
			if pct != "" {
				tolerances = append(tolerances, quizFieldText[field]+" ±"+pct+"%")
			}
		}
		if common != "" {
			add("자동 채점 허용 오차", "±"+common+"%")
		} else if len(tolerances) > 0 {
			add("자동 채점 허용 오차", strings.Join(tolerances, " · "))
		}
	case predictions.QuizFree:
		var k struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		if k.Text == "" {
			k.Text = "정해진 모범 답안이 없습니다."
		}
		add("모범 답안", k.Text)
	case predictions.QuizOutcomeGuess:
		var k struct {
			Direction string `json:"direction"`
			FirstHit  string `json:"first_hit"`
		}
		if json.Unmarshal(item.AnswerKey, &k) != nil {
			break
		}
		if k.Direction == "" {
			add("방향", "아직 정해지지 않음")
		} else {
			add("방향", quizText(quizDirectionText, k.Direction))
		}
		if k.FirstHit != "" {
			add("먼저 닿는 곳", quizText(quizFirstHitText, k.FirstHit))
		}
		var levels predictions.QuizFirstHitLevels
		if len(item.FirstHit) != 0 && json.Unmarshal(item.FirstHit, &levels) == nil && levels.Entry != "" {
			add("판정 가격", "진입 "+quizPrice(levels.Entry)+" · 손절 "+quizPrice(levels.Stop)+" · 목표 "+quizPrice(levels.Target))
			add("먼저 닿는 곳", quizFirstHitResultText(item, mode))
		}
	}
	return rows
}

// quizFirstHitResultText is the stored reveal decision; a row revealed before
// the column existed keeps the automatic-grade fallback below.
func quizFirstHitResultText(item predictions.QuizItemView, mode string) string {
	if mode == predictions.QuizLive {
		return "실시간 문제는 먼저 닿은 쪽을 자동으로 판정하지 않습니다."
	}
	if decision := item.FirstHitDecision; decision != nil {
		if text, ok := quizFirstHitDecisionText[decision.Hit]; ok {
			return text
		}
		if decision.Reason != "" {
			return decision.Reason
		}
	}
	return quizFirstHitGradeText(item, mode)
}

// quizFirstHitGradeText uses the automatic grade written at reveal. Later
// answers and manually entered grades do not establish a reveal decision.
func quizFirstHitGradeText(item predictions.QuizItemView, mode string) string {
	if mode == predictions.QuizLive {
		return "실시간 문제는 먼저 닿은 쪽을 자동으로 판정하지 않습니다."
	}
	for _, answer := range item.Answers {
		if answer.AfterReveal {
			continue
		}
		for _, grade := range answer.Grades {
			if grade.Grader != predictions.GraderAuto {
				continue
			}
			if grade.Result == predictions.ResultUngraded {
				if grade.Reason != nil && *grade.Reason != "" {
					return *grade.Reason
				}
				return "공개 때 먼저 닿은 쪽을 판정하지 못했습니다."
			}
			return "먼저 닿은 쪽은 공개 때 채점에 반영했습니다."
		}
	}
	return "공개 때 저장한 판정이 없습니다."
}
