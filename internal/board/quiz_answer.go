package board

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The answer sheet of an unrevealed question (hk 9318). Forms are built from
// predictions.QuizView, which holds no key before the reveal, and an answer is
// saved with the store call quiz_answer_record makes.

// quizAnswerBytes bounds one posted answer: two texts of MaxQuizText bytes,
// percent-encoded, and the picked bars.
const quizAnswerBytes = 64 << 10

type quizValue struct {
	Value, Text string
	Checked     bool
}

type quizPickedBar struct {
	T           int64
	Time, Price string
}

// quizForm is one item's form, filled with the operator's current answer.
type quizForm struct {
	Seq            int
	Kind, KindText string
	Saved          bool
	Late           bool
	Scored         []quizRow
	Focus          string // the public range and reference prices
	Line           string // the question line: the item's own question, else the kind's
	Hints          []string
	Missing        string // quizMissing: empty when the item is answered
	State          string // Missing, or that the item is answered
	Current        bool   // the item the page opens on

	Values             []quizValue // yes_no and choice options, plan decisions, outcome directions
	FirstHits          []quizValue // outcome_guess, when the item asks
	FirstHitPrices     string      // declared entry, stop and target before reveal
	FieldText          string      // level and number
	Price              string      // level
	Unit               string      // number
	Value              string      // number
	Entry              string      // plan
	Stop               string
	TP1, TP2           string
	R, R2, PlanWarning string
	IsStop             bool
	Concept            string // identify
	Rationale          string
	Bars               []quizPickedBar
	AnswerText         string // free
}

// quizStoredAnswer reads any stored answer; each kind fills its own fields.
type quizStoredAnswer struct {
	Concept   string                   `json:"concept"`
	Anchors   []predictions.QuizAnchor `json:"anchors"`
	Field     string                   `json:"field"`
	Price     string                   `json:"price"`
	Value     json.RawMessage          `json:"value"`
	Correct   []int                    `json:"correct"`
	Entry     string                   `json:"entry"`
	Stop      string                   `json:"stop"`
	TP1       string                   `json:"tp1"`
	TP2       string                   `json:"tp2"`
	R         string                   `json:"r"`
	Decision  string                   `json:"decision"`
	Text      string                   `json:"text"`
	Direction string                   `json:"direction"`
	FirstHit  string                   `json:"first_hit"`
}

// quizLatestAnswer is the item's current answer: the last one made before the
// reveal.
func quizLatestAnswer(item predictions.QuizItemView) (predictions.QuizAnswerView, bool) {
	for i := len(item.Answers) - 1; i >= 0; i-- {
		if !item.Answers[i].AfterReveal {
			return item.Answers[i], true
		}
	}
	return predictions.QuizAnswerView{}, false
}

// quizScoredAnswer is the latest answer that counts. The form and the
// to-do list also accept practice, so they still use the latest saved answer.
func quizScoredAnswer(item predictions.QuizItemView) (predictions.QuizAnswerView, bool) {
	for i := len(item.Answers) - 1; i >= 0; i-- {
		a := item.Answers[i]
		if !a.AfterReveal && (a.Late == nil || !*a.Late) {
			return a, true
		}
	}
	return predictions.QuizAnswerView{}, false
}

func quizValues(table map[string]string, chosen string, keys ...string) []quizValue {
	out := make([]quizValue, 0, len(keys))
	for _, k := range keys {
		out = append(out, quizValue{Value: k, Text: quizText(table, k), Checked: k == chosen})
	}
	return out
}

func quizForms(view predictions.QuizView) []quizForm {
	items := view.Items
	out := make([]quizForm, 0, len(items))
	for _, item := range items {
		f := quizForm{Seq: item.Seq, Kind: item.Kind, KindText: quizText(quizKindText, item.Kind),
			Focus: quizFocusText(item.Focus), Line: cmp.Or(item.Question, quizLine(item)), Hints: item.Hints, Missing: quizMissing(item)}
		f.State = quizStateText(f.Missing)
		var a quizStoredAnswer
		answer, saved := quizLatestAnswer(item)
		if saved && json.Unmarshal(answer.Answer, &a) == nil {
			f.Saved = true
			f.Late = answer.Late != nil && *answer.Late
			if f.Late {
				if scored, ok := quizScoredAnswer(item); ok {
					f.Scored = quizAnswerRows(view, item, scored)
				}
			}
			if answer.Rationale != nil {
				f.Rationale = *answer.Rationale
			}
		}
		switch item.Kind {
		case predictions.QuizYesNo:
			chosen := ""
			var yes bool
			if len(a.Value) > 0 && json.Unmarshal(a.Value, &yes) == nil {
				chosen = strconv.FormatBool(yes)
			}
			f.Values = quizValues(map[string]string{"true": "예", "false": "아니요"}, chosen, "true", "false")
		case predictions.QuizChoice:
			for i, option := range item.Ask.Options {
				f.Values = append(f.Values, quizValue{Value: strconv.Itoa(i),
					Text: fmt.Sprintf("%d번 %s", i+1, option), Checked: slices.Contains(a.Correct, i)})
			}
		case predictions.QuizLevel:
			f.FieldText, f.Price = quizText(quizFieldText, item.Ask.Field), a.Price
			f.IsStop = item.Ask.Field == "stop"
		case predictions.QuizNumber:
			f.FieldText, f.Unit = quizAskText(item.Ask.Field), item.Ask.Unit
			_ = json.Unmarshal(a.Value, &f.Value)
		case predictions.QuizPlan:
			f.Entry, f.Stop, f.TP1, f.TP2 = a.Entry, a.Stop, a.TP1, a.TP2
			f.R, f.R2, f.PlanWarning = (quizPlanKey{Entry: a.Entry, Stop: a.Stop, TP1: a.TP1, TP2: a.TP2}).rewards()
			f.Values = quizValues(quizDecisionText, a.Decision, "enter", "wait", "pass")
		case predictions.QuizIdentify:
			f.Concept = a.Concept
			for _, anchor := range a.Anchors {
				f.Bars = append(f.Bars, quizPickedBar{T: anchor.BarOpenAt.Unix(), Time: quizOpenLabel(view, anchor.BarOpenAt), Price: anchor.Price})
			}
		case predictions.QuizFree:
			f.AnswerText = a.Text
		case predictions.QuizOutcomeGuess:
			f.Values = quizValues(quizDirectionText, a.Direction, "up", "down", "range")
			var levels predictions.QuizFirstHitLevels
			if len(item.FirstHit) > 0 && json.Unmarshal(item.FirstHit, &levels) == nil && levels.Entry != "" {
				f.FirstHitPrices = "진입 " + quizPrice(levels.Entry) + " · 손절 " + quizPrice(levels.Stop) + " · 목표 " + quizPrice(levels.Target)
			}
			if slices.Contains(item.Ask.Fields, "first_hit") {
				f.FirstHits = quizValues(quizFirstHitText, a.FirstHit, "target", "stop", "none")
			}
		}
		out = append(out, f)
	}
	return out
}

// quizNumber drops the separators a phone user may type into a price.
func quizNumber(s string) string {
	return strings.NewReplacer(",", "", " ", "").Replace(strings.TrimSpace(s))
}

// quizFormAnswer is the posted form as the answer JSON of the item's kind. The
// store validates it.
func quizFormAnswer(item predictions.QuizItemView, form url.Values) (json.RawMessage, error) {
	set := func(m map[string]any, name, value string) {
		if value != "" {
			m[name] = value
		}
	}
	answer := map[string]any{}
	switch item.Kind {
	case predictions.QuizYesNo:
		if v, err := strconv.ParseBool(form.Get("value")); err == nil {
			answer["value"] = v
		}
	case predictions.QuizChoice:
		picked := []int{}
		for _, text := range form["correct"] {
			n, err := strconv.Atoi(text)
			if err != nil {
				return nil, predictions.ErrInvalid
			}
			picked = append(picked, n)
		}
		answer["correct"] = picked
	case predictions.QuizLevel:
		answer["field"], answer["price"] = item.Ask.Field, quizNumber(form.Get("price"))
	case predictions.QuizNumber:
		answer["field"], answer["value"] = item.Ask.Field, quizNumber(form.Get("value"))
	case predictions.QuizPlan:
		for _, name := range []string{"entry", "stop", "tp1", "tp2"} {
			set(answer, name, quizNumber(form.Get(name)))
		}
		set(answer, "decision", form.Get("decision"))
		if !slices.Contains(item.Ask.Fields, "r") {
			break
		}
		// The key asks for R: it is the one the page shows, from these prices.
		// The prices are checked first, so only plain decimals are divided.
		raw, err := json.Marshal(answer)
		if err != nil {
			return nil, err
		}
		if _, err := predictions.NormalizedQuizAnswer(item.Kind, nil, raw); err != nil {
			return nil, err
		}
		text := func(name string) string { s, _ := answer[name].(string); return s }
		if r := (quizPlanKey{Entry: text("entry"), Stop: text("stop"), TP1: text("tp1")}).reward(); r != "" && r != "0" {
			set(answer, "r", r)
		}
	case predictions.QuizIdentify:
		concept := form.Get("concept")
		if concept == "other" {
			concept = strings.TrimSpace(form.Get("concept_other"))
		}
		prices := form["bar_price"]
		anchors := []predictions.QuizAnchor{}
		for i, text := range form["bar"] {
			t, err := strconv.ParseInt(text, 10, 64)
			if err != nil || t <= 0 || len(prices) != len(form["bar"]) {
				return nil, predictions.ErrInvalid
			}
			anchors = append(anchors, predictions.QuizAnchor{BarOpenAt: time.Unix(t, 0).UTC(), Price: quizNumber(prices[i])})
		}
		if len(anchors) > predictions.MaxQuizAnchors {
			return nil, predictions.ErrInvalid
		}
		answer["concept"], answer["anchors"] = concept, anchors
	case predictions.QuizFree:
		answer["text"] = form.Get("text")
	case predictions.QuizOutcomeGuess:
		set(answer, "direction", form.Get("direction"))
		set(answer, "first_hit", form.Get("first_hit"))
	}
	return json.Marshal(answer)
}

// quizInvalidText says in Korean what the store refused, by kind.
var quizInvalidText = map[string]string{
	predictions.QuizYesNo:        "예 또는 아니요를 고르세요.",
	predictions.QuizChoice:       "보기를 하나 이상 고르세요.",
	predictions.QuizLevel:        "가격은 0보다 큰 숫자로 입력하세요.",
	predictions.QuizNumber:       "숫자는 0 이상의 소수(예: 12.5)로 입력하세요.",
	predictions.QuizPlan:         "가격은 0보다 큰 숫자로, 결정은 진입·대기·패스 중 하나로 입력하세요.",
	predictions.QuizIdentify:     "개념(영문 소문자·숫자·_), 고른 이유(4000바이트까지), 봉(20개까지)과 가격을 확인하세요.",
	predictions.QuizFree:         "답을 4000바이트까지 입력하세요.",
	predictions.QuizOutcomeGuess: "방향을 고르세요.",
}

const quizRevealedText = "이미 공개한 문제라 답을 바꿀 수 없습니다."

// quizSaveState is what a saved answer makes of its item, by quizMissing.
type quizSaveState struct {
	Answered bool   `json:"answered"`
	State    string `json:"state"`
}

// quizSaved answers one save: saved or not, with the line the page shows and,
// after a save, the item's state.
func quizSaved(w http.ResponseWriter, status int, message string, state ...quizSaveState) {
	reply := struct {
		Saved   bool   `json:"saved"`
		Message string `json:"message"`
		*quizSaveState
	}{Saved: status == http.StatusOK, Message: message}
	if len(state) > 0 {
		reply.quizSaveState = &state[0]
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(reply)
}

func (s server) quizAnswer(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		quizSaved(w, http.StatusForbidden, "다른 사이트에서 답을 저장할 수 없습니다.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, quizAnswerBytes)
	if err := r.ParseForm(); err != nil {
		quizSaved(w, http.StatusBadRequest, "답 양식을 읽을 수 없습니다.")
		return
	}
	detail, ok := s.quizQuestion(w, r)
	if !ok {
		return
	}
	view := detail.View()
	if view.RevealedAt != nil {
		quizSaved(w, http.StatusConflict, quizRevealedText)
		return
	}
	seq, _ := strconv.Atoi(r.PostForm.Get("item"))
	i := slices.IndexFunc(view.Items, func(item predictions.QuizItemView) bool { return item.Seq == seq })
	if i < 0 {
		quizSaved(w, http.StatusNotFound, "없는 문항입니다.")
		return
	}
	item := view.Items[i]
	answer := predictions.QuizAnswer{QuestionID: view.ID, ItemSeq: seq, AnsweredBy: predictions.AnsweredByOperator,
		Rationale: strings.TrimSpace(r.PostForm.Get("rationale"))}
	var err error
	var row predictions.QuizAnswerRow
	if answer.Answer, err = quizFormAnswer(item, r.PostForm); err == nil {
		row, err = s.quiz.InsertQuizAnswer(r.Context(), answer)
	}
	var rejected *predictions.Rejected
	switch {
	case errors.Is(err, predictions.ErrInvalid) || errors.As(err, &rejected):
		quizSaved(w, http.StatusBadRequest, quizInvalidText[item.Kind])
	case err != nil:
		quizSaved(w, http.StatusServiceUnavailable, "답을 저장하지 못했습니다. 잠시 뒤 다시 저장하세요.")
	case row.AfterReveal:
		// A reveal landed between the read above and the insert.
		quizSaved(w, http.StatusConflict, quizRevealedText)
	default:
		item.Answers = append(item.Answers, predictions.QuizAnswerView{QuizAnswerRow: row})
		missing := quizMissing(item)
		message := "저장됨 " + row.CreatedAt.In(kst).Format("15:04:05") + " KST"
		if row.Late != nil && *row.Late {
			message += " · 연습(늦음)"
			if scored, ok := quizScoredAnswer(item); ok {
				message += " · 성적에 반영할 답"
				for _, field := range quizAnswerRows(view, item, scored) {
					message += " · " + field.Name + " " + field.Value
				}
			}
		}
		quizSaved(w, http.StatusOK, message,
			quizSaveState{missing == "", quizStateText(missing)})
	}
}

type quizRevealPage struct {
	ID     int64
	Prompt string
	Items  []quizForm
	// Unguessed are the outcome_guess items with no answer, as quiz_reveal warns.
	Unguessed []int
	Pending   string // quizPending
}

// quizRevealConfirm asks before the reveal, showing what is stored so far.
func (s server) quizRevealConfirm(w http.ResponseWriter, r *http.Request) {
	detail, ok := s.quizQuestion(w, r)
	if !ok {
		return
	}
	view := detail.View()
	if view.RevealedAt != nil {
		http.Redirect(w, r, fmt.Sprintf("/quiz/%d", view.ID), http.StatusSeeOther)
		return
	}
	w.Header().Set("Referrer-Policy", "same-origin")
	s.render(w, r, "quiz-reveal", quizRevealPage{
		ID: view.ID, Prompt: view.Prompt, Items: quizForms(view), Unguessed: detail.UnguessedOutcomes(),
		Pending: quizPending(view),
	}, http.StatusOK)
}

func (s server) quizRevealAct(w http.ResponseWriter, r *http.Request) {
	if !sameOrigin(r) {
		http.Error(w, "다른 사이트에서 문제를 공개할 수 없습니다.", http.StatusForbidden)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	reveal := s.quizReveal
	if reveal == nil {
		reveal = s.quiz.RevealQuizQuestion
	}
	// A closed tab must not cancel a reveal the operator has confirmed.
	_, _, err = reveal(context.WithoutCancel(r.Context()), id)
	var missing *predictions.MissingQuizBarReaderError
	switch {
	case errors.Is(err, predictions.ErrQuizNotFound):
		http.NotFound(w, r)
	case errors.As(err, &missing):
		http.Error(w, fmt.Sprintf("문제를 공개하지 못했습니다. %s 봉을 읽으려면 %s reader를 설정하세요.", missing.Exchange, missing.Reader()), http.StatusServiceUnavailable)
	case err != nil:
		http.Error(w, "문제를 공개하지 못했습니다. 잠시 뒤 문제 화면에서 다시 시도하세요.", http.StatusServiceUnavailable)
	default:
		http.Redirect(w, r, fmt.Sprintf("/quiz/%d", id), http.StatusSeeOther)
	}
}

var (
	quizResultText = map[string]string{
		predictions.ResultCorrect: "맞음", predictions.ResultPartial: "부분 정답",
		predictions.ResultIncorrect: "틀림", predictions.ResultUngraded: "채점 안 됨",
	}
	quizGraderText = map[string]string{
		predictions.GraderAuto: "자동 채점", predictions.GraderClaude: "Claude 채점", predictions.GraderOperator: "운영자 채점",
	}
)

type quizGradeView struct{ Result, Class, Reason, Grader string }

// quizGrade is the current grade of an answer of a revealed question.
func quizGrade(a predictions.QuizAnswerView) *quizGradeView {
	g := &quizGradeView{Result: quizText(quizResultText, a.Result), Class: a.Result}
	if n := len(a.Grades); n > 0 {
		last := a.Grades[n-1]
		g.Grader = quizText(quizGraderText, last.Grader)
		if last.Reason != nil {
			g.Reason = *last.Reason
		}
	}
	return g
}

// quizAnswerRows reads the operator's answer as Korean lines.
func quizAnswerRows(view predictions.QuizView, item predictions.QuizItemView, answer predictions.QuizAnswerView) []quizRow {
	var a quizStoredAnswer
	if json.Unmarshal(answer.Answer, &a) != nil {
		return []quizRow{{"답", "저장된 답을 읽을 수 없습니다."}}
	}
	var rows []quizRow
	add := func(name, value string) {
		if value != "" {
			rows = append(rows, quizRow{name, value})
		}
	}
	price := func(name, value string) {
		if value != "" {
			add(name, quizPrice(value))
		}
	}
	switch item.Kind {
	case predictions.QuizIdentify:
		add("개념", quizText(quizConceptText, a.Concept))
		for i, anchor := range a.Anchors {
			value := quizOpenLabel(view, anchor.BarOpenAt)
			if anchor.Price != "" {
				value += " · " + quizPrice(anchor.Price)
			}
			add(fmt.Sprintf("위치 %d", i+1), value)
		}
	case predictions.QuizLevel:
		price(quizText(quizFieldText, a.Field), a.Price)
	case predictions.QuizNumber:
		var got string
		_ = json.Unmarshal(a.Value, &got)
		add(quizText(quizFieldText, a.Field), quizUnitValue(got, item.Ask.Unit))
		var k struct {
			Value string `json:"value"`
		}
		if json.Unmarshal(item.AnswerKey, &k) == nil && k.Value != "" && got != "" {
			if diff, pct := quizNumberDiff(got, k.Value); diff != "" {
				if pct != "" {
					pct = " (" + pct + ")"
				}
				add("차이", diff+pct)
			}
		}
	case predictions.QuizYesNo:
		var yes bool
		if len(a.Value) > 0 && json.Unmarshal(a.Value, &yes) == nil {
			add("답", map[bool]string{true: "예", false: "아니요"}[yes])
		}
	case predictions.QuizChoice:
		for _, i := range a.Correct {
			if i >= 0 && i < len(item.Ask.Options) {
				add(fmt.Sprintf("고른 %d번", i+1), item.Ask.Options[i])
			}
		}
	case predictions.QuizPlan:
		add("결정", quizText(quizDecisionText, a.Decision))
		price("진입", a.Entry)
		price("손절", a.Stop)
		price("1차 목표", a.TP1)
		price("2차 목표", a.TP2)
		add("손익비(R)", a.R)
	case predictions.QuizFree:
		add("서술", a.Text)
	case predictions.QuizOutcomeGuess:
		add("방향", quizText(quizDirectionText, a.Direction))
		add("먼저 닿는 곳", quizText(quizFirstHitText, a.FirstHit))
	}
	if answer.Rationale != nil {
		add("이유", *answer.Rationale)
	}
	return rows
}

// quizNumberDiff is got minus want and, when want is not zero, the difference
// as a percentage of want. Both are signed decimals to two places; empty when
// a value cannot be read.
func quizNumberDiff(got, want string) (diff, pct string) {
	g, ok1 := new(big.Rat).SetString(got)
	w, ok2 := new(big.Rat).SetString(want)
	if !ok1 || !ok2 || strings.ContainsAny(got+want, "eE") {
		return "", ""
	}
	signed := func(r *big.Rat, prec int) string {
		text := trimDecimal(r.FloatString(prec))
		if r.Sign() > 0 {
			return "+" + text
		}
		return text
	}
	// The exact difference has as many places as the values with the most.
	places := func(s string) int {
		if _, fraction, ok := strings.Cut(s, "."); ok {
			return len(fraction)
		}
		return 0
	}
	d := new(big.Rat).Sub(g, w)
	diff = signed(d, max(2, places(got), places(want)))
	if w.Sign() == 0 {
		return diff, ""
	}
	p := new(big.Rat).Quo(new(big.Rat).Mul(d, big.NewRat(100, 1)), w)
	return diff, signed(p, 2) + "%"
}

// quizScore counts the current grade of each item's answer.
func quizScore(items []predictions.QuizItemView) string {
	counts := map[string]int{}
	for _, item := range items {
		result := ""
		if answer, ok := quizScoredAnswer(item); ok {
			result = answer.Result
		}
		counts[result]++
	}
	parts := []string{fmt.Sprintf("맞음 %d/%d", counts[predictions.ResultCorrect], len(items))}
	for _, p := range []struct{ result, name string }{
		{predictions.ResultPartial, "부분 정답"}, {predictions.ResultIncorrect, "틀림"},
		{predictions.ResultUngraded, "채점 안 됨"}, {"", "답 없음"},
	} {
		if n := counts[p.result]; n > 0 {
			parts = append(parts, fmt.Sprintf("%s %d", p.name, n))
		}
	}
	return strings.Join(parts, " · ")
}
