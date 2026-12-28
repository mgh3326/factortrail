package board

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The question page shows one item at a time (hk 10041). Everything here is
// built from predictions.QuizView, which holds no key before the reveal.

// quizLines is the one question line of each item, by kind and, for level and
// number, by the field it asks.
var quizLines = map[[2]string]string{
	{predictions.QuizIdentify, ""}:     "개념을 고르고 이유를 적은 뒤, 차트에서 해당하는 봉을 고르세요.",
	{predictions.QuizYesNo, ""}:        "문제 글의 물음에 예 또는 아니요로 답하세요.",
	{predictions.QuizChoice, ""}:       "맞는 보기를 모두 고르세요.",
	{predictions.QuizPlan, ""}:         "진입·손절·1·2차 목표 가격과 결정(진입·대기·패스)을 정하세요.",
	{predictions.QuizFree, ""}:         "문제 글의 물음에 대한 답을 적으세요.",
	{predictions.QuizOutcomeGuess, ""}: "문제 시점 뒤의 흐름을 예상해 고르세요.",

	{predictions.QuizLevel, "entry"}:        "진입 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "stop"}:         "손절 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "target"}:       "목표 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "invalidation"}: "무효화 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "box_top"}:      "박스 상단 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "box_bottom"}:   "박스 하단 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "neckline"}:     "넥라인 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "tp1"}:          "1차 목표 가격을 얼마로 정하시겠습니까?",
	{predictions.QuizLevel, "tp2"}:          "2차 목표 가격을 얼마로 정하시겠습니까?",

	{predictions.QuizNumber, "quantity"}:     "수량은 얼마입니까?",
	{predictions.QuizNumber, "notional"}:     "명목 금액은 얼마입니까?",
	{predictions.QuizNumber, "exposure_pct"}: "노출 비율은 몇 %입니까?",
	{predictions.QuizNumber, "loss_pct"}:     "손실 비율은 몇 %입니까?",
	{predictions.QuizNumber, "avg_price"}:    "평균 가격은 얼마입니까?",
	{predictions.QuizNumber, "planned_loss"}: "계획 손실은 얼마입니까?",
	{predictions.QuizNumber, "r"}:            "손익비(R)는 얼마입니까?",
}

func quizLine(item predictions.QuizItemView) string {
	field := ""
	if item.Kind == predictions.QuizLevel || item.Kind == predictions.QuizNumber {
		field = item.Ask.Field
	}
	return quizLines[[2]string{item.Kind, field}]
}

var quizTFText = map[string]string{"15m": "15분봉", "1h": "1시간봉", "4h": "4시간봉", "12h": "12시간봉", "1d": "일봉"}

// quizMissing is the one rule of "answered" (hk 10041): what the item's current
// answer still lacks, or "" when the item is answered. It says nothing about
// what the store accepts: an answer can be saved and still lack something.
func quizMissing(item predictions.QuizItemView) string {
	var a quizStoredAnswer
	answer, saved := quizLatestAnswer(item)
	if !saved || json.Unmarshal(answer.Answer, &a) != nil {
		a, answer = quizStoredAnswer{}, predictions.QuizAnswerView{}
	}
	var lacks []string
	need := func(have bool, name string) {
		if !have {
			lacks = append(lacks, name)
		}
	}
	text := func() (s string) {
		_ = json.Unmarshal(a.Value, &s)
		return strings.TrimSpace(s)
	}
	switch item.Kind {
	case predictions.QuizIdentify:
		need(a.Concept != "", "개념")
		need(answer.Rationale != nil && strings.TrimSpace(*answer.Rationale) != "", "고른 이유")
		need(len(a.Anchors) > 0, "봉 1개 이상")
	case predictions.QuizPlan:
		if a.Decision == "" {
			return "결정을 고르면 답함"
		}
		if a.Decision == "enter" {
			need(a.Entry != "", "진입가")
			need(a.Stop != "", "손절가")
			need(a.TP1 != "", "1차 목표")
		}
	case predictions.QuizLevel:
		need(a.Price != "", quizText(quizFieldText, item.Ask.Field))
	case predictions.QuizNumber:
		need(text() != "", quizAskText(item.Ask.Field)+" 값")
	case predictions.QuizYesNo:
		var yes *bool
		need(json.Unmarshal(a.Value, &yes) == nil && yes != nil, "예·아니요 선택")
	case predictions.QuizChoice:
		need(len(a.Correct) > 0, "보기 선택")
	case predictions.QuizFree:
		need(strings.TrimSpace(a.Text) != "", "서술")
	case predictions.QuizOutcomeGuess:
		need(a.Direction != "", "방향 선택")
		for _, field := range item.Ask.Fields {
			if field == "first_hit" {
				need(a.FirstHit != "", "먼저 닿는 곳 선택")
			}
		}
	}
	if len(lacks) == 0 {
		return ""
	}
	return strings.Join(lacks, "·") + " 필요"
}

// quizStateText is the line at the top of an item's card.
func quizStateText(missing string) string {
	if missing == "" {
		return "답함"
	}
	return missing
}

func quizPriceUnit(symbol string) string {
	exchange, ticker, _ := strings.Cut(symbol, ":")
	if ticker == "" {
		return ""
	}
	switch exchange {
	case "BINANCE":
		if strings.HasSuffix(ticker, "USDT") {
			return "USDT"
		}
	case "UPBIT":
		// An UPBIT ticker is BASE then its quote currency; ATSymbol is QUOTE-BASE.
		if sym, err := predictionscore.ParseSymbol(symbol); err == nil {
			quote, _, _ := strings.Cut(sym.ATSymbol, "-")
			return quote
		}
	case "KRX":
		return "KRW"
	}
	return ""
}

// quizCountText is the answered count of the bottom bar. quiz-answer.js writes
// the same words after a save.
func quizCountText(answered, total int) string {
	return fmt.Sprintf("%d문항 중 %d개 답함", total, answered)
}

const (
	quizAllSteps = 6 // up to this many items, every step cell shows
	quizWindow   = 5 // the cells of a longer question: the current one and two a side
	quizNamed    = 3 // up to this many items, a cell also names the kind
)

type quizStep struct {
	Seq                       int
	Name                      string
	Answered, Current, Hidden bool
}

// quizSheetState is what the step cells, the bottom bar and the reveal sheet
// show, all from quizMissing.
type quizSheetState struct {
	Steps          []quizStep
	Current, Total int
	Many           bool // a window of cells with previous, next and current/total
	Named          bool // the cells name each item's kind
	Count          string
	Unanswered     string // the unanswered items by number, for the reveal sheet
}

// quizSteps lays out the step cells of forms and marks the current one: the
// first unanswered item, else the first.
func quizSteps(forms []quizForm) quizSheetState {
	n := len(forms)
	state := quizSheetState{Total: n, Many: n > quizAllSteps, Named: n <= quizNamed}
	current, answered := -1, 0
	var unanswered []string
	for i := range forms {
		if forms[i].Missing == "" {
			answered++
			continue
		}
		unanswered = append(unanswered, fmt.Sprintf("%d번", forms[i].Seq))
		if current < 0 {
			current = i
		}
	}
	current = max(current, 0)
	// A long question shows a window that keeps its width at both ends.
	first := max(0, min(current-quizWindow/2, n-quizWindow))
	for i := range forms {
		step := quizStep{Seq: forms[i].Seq, Answered: forms[i].Missing == "", Current: i == current,
			Hidden: state.Many && (i < first || i >= first+quizWindow)}
		if state.Named {
			step.Name = forms[i].KindText
		}
		if i == current {
			state.Current = step.Seq
			forms[i].Current = true
		}
		state.Steps = append(state.Steps, step)
	}
	state.Count = quizCountText(answered, n)
	state.Unanswered = strings.Join(unanswered, ", ")
	return state
}

// quizMark is the grade badge of a revealed item.
type quizMark struct{ Text, Class string }

// quizMarkOf is the badge of an item's current answer.
func quizMarkOf(item predictions.QuizItemView) quizMark {
	answer, ok := quizScoredAnswer(item)
	if !ok {
		return quizMark{"답 없음", "none"}
	}
	return quizMark{quizText(quizResultText, answer.Result), answer.Result}
}

// quizSummaryText counts the grades of a revealed question, all four even when
// zero; items without an answer are counted apart.
func quizSummaryText(items []predictions.QuizItemView) string {
	counts := map[string]int{}
	for _, item := range items {
		counts[quizMarkOf(item).Class]++
	}
	text := fmt.Sprintf("맞음 %d · 부분 정답 %d · 틀림 %d · 채점 안 됨 %d",
		counts[predictions.ResultCorrect], counts[predictions.ResultPartial],
		counts[predictions.ResultIncorrect], counts[predictions.ResultUngraded])
	if n := counts["none"]; n > 0 {
		text += fmt.Sprintf(" · 답 없음 %d", n)
	}
	return text
}

func quizDeadlineText(until, now time.Time) string {
	if now.After(until) {
		return "기한이 지났습니다. 지금 답하면 연습으로 저장되고 성적에는 들어가지 않습니다."
	}
	end := until.In(kst)
	day := end.Format("1/2")
	today := now.In(kst)
	switch end.Format(time.DateOnly) {
	case today.Format(time.DateOnly):
		day = "오늘"
	case today.AddDate(0, 0, 1).Format(time.DateOnly):
		day = "내일"
	}
	minutes := int(until.Sub(now) / time.Minute)
	var left string
	switch {
	case minutes == 0:
		left = "1분 미만"
	case minutes < 60:
		left = fmt.Sprintf("%d분", minutes)
	case minutes%60 == 0:
		left = fmt.Sprintf("%d시간", minutes/60)
	default:
		left = fmt.Sprintf("%d시간 %d분", minutes/60, minutes%60)
	}
	return fmt.Sprintf("%s %s까지 · %s 남음", day, end.Format("15:04"), left)
}
