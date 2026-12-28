package predictions

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Synthetic data only: prompts like "q1" and made-up prices and times.

var quizCutoff = time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)

const quizEvidenceJSON = `{"anchors":[{"bar_open_at":"2026-03-01T00:00:00Z","price":"100"}]}`

// quizItem is one item with a key; concept is used by identify keys too.
func quizItem(concept, kind, key string) QuizItem {
	return QuizItem{
		Concept: concept, Kind: kind, AnswerKey: json.RawMessage(key),
		Evidence: json.RawMessage(quizEvidenceJSON), Explanation: "x-" + kind,
	}
}

const (
	identifyKeyJSON = `{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-01T10:00:00Z","price":"200"},{"bar_open_at":"2026-03-01T20:00:00Z"}]}`
	planKeyJSON     = `{"entry":"100","stop":"98","tp1":"106","r":"3","decision":"enter","tolerance_pct":{"stop":"2"}}`
	choiceKeyJSON   = `{"options":["o1","o2","o3"],"correct":[2,0]}`
)

func testQuiz(items ...QuizItem) QuizQuestion {
	return QuizQuestion{
		Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", CutoffAt: quizCutoff, OutcomeUntil: quizCutoff.Add(48 * time.Hour),
		Mode: QuizResolved, Prompt: "q1", Items: items,
	}
}

// normalizedKey is the key as the store writes it.
func normalizedKey(t *testing.T, mode, kind, key string) json.RawMessage {
	t.Helper()
	q := testQuiz(quizItem("order_block", kind, key))
	q.Mode = mode
	out, err := q.Normalized()
	if err != nil {
		t.Fatalf("key %s: %v", key, err)
	}
	return out.Items[0].AnswerKey
}

// TestGradeQuizAnswer is the grading table: every kind, and partial wherever
// the kind has it. Keys and answers go through the same normalization as the
// stored rows.
func TestGradeQuizAnswer(t *testing.T) {
	identify := func(concept string, anchors ...string) string {
		return `{"concept":"` + concept + `","anchors":[` + strings.Join(anchors, ",") + `]}`
	}
	at := func(clock, price string) string {
		if price == "" {
			return `{"bar_open_at":"2026-03-01T` + clock + `:00Z"}`
		}
		return `{"bar_open_at":"2026-03-01T` + clock + `:00Z","price":"` + price + `"}`
	}
	second := at("20:00", "")
	shortPlan := `{"entry":"100","stop":"102","tp1":"96","tp2":"92","decision":"enter"}`
	cases := []struct {
		name, kind, key, answer, want string
	}{
		{"identify exact", QuizIdentify, identifyKeyJSON, identify("order_block", at("10:00", "200"), second), ResultCorrect},
		{"identify two bars early and late", QuizIdentify, identifyKeyJSON, identify("order_block", at("08:00", "200"), at("22:00", "")), ResultCorrect},
		{"identify three bars off", QuizIdentify, identifyKeyJSON, identify("order_block", at("13:00", "200"), second), ResultPartial},
		{"identify price at the default 0.5 percent", QuizIdentify, identifyKeyJSON, identify("order_block", at("10:00", "201"), second), ResultCorrect},
		{"identify price past 0.5 percent", QuizIdentify, identifyKeyJSON, identify("order_block", at("10:00", "201.01"), second), ResultPartial},
		{"identify price missing", QuizIdentify, identifyKeyJSON, identify("order_block", at("10:00", ""), second), ResultPartial},
		{"identify one anchor of two", QuizIdentify, identifyKeyJSON, identify("order_block", at("10:00", "200")), ResultPartial},
		{"identify no anchors", QuizIdentify, identifyKeyJSON, identify("order_block"), ResultPartial},
		{"identify extra anchors", QuizIdentify, identifyKeyJSON, identify("order_block", at("01:00", ""), at("10:00", "200"), second), ResultCorrect},
		{"identify other concept", QuizIdentify, identifyKeyJSON, identify("fvg", at("10:00", "200"), second), ResultIncorrect},
		{"identify key tolerance", QuizIdentify, `{"concept":"order_block","anchors":[` + at("10:00", "200") + `],"tolerance_pct":"2"}`, identify("order_block", at("10:00", "204")), ResultCorrect},

		{"level inside", QuizLevel, `{"field":"stop","price":"1000"}`, `{"field":"stop","price":"995"}`, ResultCorrect},
		{"level outside", QuizLevel, `{"field":"stop","price":"1000"}`, `{"field":"stop","price":"994.99"}`, ResultIncorrect},
		{"level own tolerance", QuizLevel, `{"field":"neckline","price":"1000","tolerance_pct":"0"}`, `{"field":"neckline","price":"1000.01"}`, ResultIncorrect},
		{"level zero tolerance exact", QuizLevel, `{"field":"box_top","price":"1000","tolerance_pct":"0"}`, `{"field":"box_top","price":"1000.0"}`, ResultCorrect},

		{"number exact", QuizNumber, `{"field":"r","value":"100"}`, `{"field":"r","value":"100"}`, ResultCorrect},
		{"number within tolerance", QuizNumber, `{"field":"quantity","value":"0.01","unit":"BTC"}`, `{"field":"quantity","value":"0.01005"}`, ResultCorrect},
		{"number past tolerance", QuizNumber, `{"field":"quantity","value":"0.01","unit":"BTC"}`, `{"field":"quantity","value":"0.01006"}`, ResultIncorrect},

		{"yes_no right", QuizYesNo, `{"value":false}`, `{"value":false}`, ResultCorrect},
		{"yes_no wrong", QuizYesNo, `{"value":false}`, `{"value":true}`, ResultIncorrect},

		{"choice any order", QuizChoice, choiceKeyJSON, `{"correct":[0,2]}`, ResultCorrect},
		{"choice subset", QuizChoice, choiceKeyJSON, `{"correct":[0]}`, ResultIncorrect},
		{"choice superset", QuizChoice, choiceKeyJSON, `{"correct":[0,1,2]}`, ResultIncorrect},

		{"plan all right", QuizPlan, planKeyJSON, `{"entry":"100.5","stop":"96.04","tp1":"106","r":"1.2","decision":"enter"}`, ResultCorrect},
		{"plan r of the key", QuizPlan, planKeyJSON, `{"entry":"100.4","stop":"98","tp1":"106","r":"3","decision":"enter"}`, ResultCorrect},
		{"plan r wrong", QuizPlan, planKeyJSON, `{"entry":"100","stop":"98","tp1":"106","r":"2","decision":"enter"}`, ResultPartial},
		{"plan r asked and left out", QuizPlan, planKeyJSON, `{"entry":"100","stop":"98","tp1":"106","decision":"enter"}`, ResultPartial},
		{"plan price off", QuizPlan, planKeyJSON, `{"entry":"101","stop":"98","tp1":"106","r":"3","decision":"enter"}`, ResultPartial},
		{"plan price missing", QuizPlan, planKeyJSON, `{"entry":"100","tp1":"106","r":"3","decision":"enter"}`, ResultPartial},
		{"plan other decision", QuizPlan, planKeyJSON, `{"entry":"100","stop":"98","tp1":"106","r":"3","decision":"wait"}`, ResultIncorrect},
		{"plan short with tp2", QuizPlan, shortPlan, `{"entry":"100","stop":"102","tp1":"96","tp2":"92","decision":"enter"}`, ResultCorrect},
		{"plan tp2 left out", QuizPlan, shortPlan, `{"entry":"100","stop":"102","tp1":"96","decision":"enter"}`, ResultPartial},
		{"plan unasked r stated wrong", QuizPlan, shortPlan, `{"entry":"100","stop":"102","tp1":"96","tp2":"92","r":"5","decision":"enter"}`, ResultPartial},

		{"outcome direction", QuizOutcomeGuess, `{"direction":"up"}`, `{"direction":"up"}`, ResultCorrect},
		{"outcome other direction", QuizOutcomeGuess, `{"direction":"up"}`, `{"direction":"range"}`, ResultIncorrect},
		{"outcome both", QuizOutcomeGuess, `{"direction":"down","first_hit":"stop"}`, `{"direction":"down","first_hit":"stop"}`, ResultCorrect},
		{"outcome direction only", QuizOutcomeGuess, `{"direction":"down","first_hit":"stop"}`, `{"direction":"down","first_hit":"target"}`, ResultPartial},
		{"outcome first hit only", QuizOutcomeGuess, `{"direction":"down","first_hit":"stop"}`, `{"direction":"up","first_hit":"stop"}`, ResultPartial},
		{"outcome first hit left out", QuizOutcomeGuess, `{"direction":"down","first_hit":"stop"}`, `{"direction":"down"}`, ResultPartial},
		{"outcome neither", QuizOutcomeGuess, `{"direction":"down","first_hit":"stop"}`, `{"direction":"up","first_hit":"none"}`, ResultIncorrect},
	}
	covered := map[string]bool{}
	for _, tc := range cases {
		key := normalizedKey(t, QuizResolved, tc.kind, tc.key)
		answer, err := NormalizedQuizAnswer(tc.kind, key, json.RawMessage(tc.answer))
		if err != nil {
			t.Errorf("%s: answer %s: %v", tc.name, tc.answer, err)
			continue
		}
		result, reason, ok := GradeQuizAnswer(tc.kind, "1h", QuizResolved, key, answer)
		if !ok || result != tc.want || reason == "" {
			t.Errorf("%s: grade = %q %q %v, want %q", tc.name, result, reason, ok, tc.want)
		}
		covered[tc.kind] = true
	}
	for _, kind := range QuizKinds {
		if kind != QuizFree && !covered[kind] {
			t.Errorf("no grading case for %s", kind)
		}
	}
}

func TestGradeQuizAnswerScalesBarsWithTheTimeframe(t *testing.T) {
	key := normalizedKey(t, QuizResolved, QuizIdentify, `{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-01T00:00:00Z"}]}`)
	answer := json.RawMessage(`{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-02T00:00:00Z"}]}`)
	for tf, want := range map[string]string{"15m": ResultPartial, "1h": ResultPartial, "4h": ResultPartial, "12h": ResultCorrect, "1d": ResultCorrect} {
		if got, _, _ := GradeQuizAnswer(QuizIdentify, tf, QuizResolved, key, answer); got != want {
			t.Errorf("%s, one day off = %s, want %s", tf, got, want)
		}
	}
}

func TestFreeAndLiveOutcomeAreNeverAutoGraded(t *testing.T) {
	free := normalizedKey(t, QuizResolved, QuizFree, `{"text":"t1"}`)
	if result, _, ok := GradeQuizAnswer(QuizFree, "1h", QuizResolved, free, json.RawMessage(`{"text":"t1"}`)); ok {
		t.Errorf("free graded %q", result)
	}
	live := normalizedKey(t, QuizLive, QuizOutcomeGuess, `{}`)
	if result, _, ok := GradeQuizAnswer(QuizOutcomeGuess, "1h", QuizLive, live, json.RawMessage(`{"direction":"up"}`)); ok {
		t.Errorf("live outcome_guess graded %q", result)
	}
	guessed := normalizedKey(t, QuizLive, QuizOutcomeGuess, `{"direction":"up"}`)
	if _, _, ok := GradeQuizAnswer(QuizOutcomeGuess, "1h", QuizLive, guessed, json.RawMessage(`{"direction":"up"}`)); ok {
		t.Error("a live key's direction was used to grade")
	}
}

func TestQuizQuestionNormalization(t *testing.T) {
	ok := testQuiz(
		quizItem("order_block", QuizIdentify, identifyKeyJSON),
		quizItem("risk_reward", QuizLevel, `{"field":"tp2","price":"12.5"}`),
		quizItem("fakeout", QuizYesNo, `{"value":true}`),
		quizItem("diamond", QuizChoice, choiceKeyJSON),
		quizItem("risk_reward", QuizPlan, planKeyJSON),
		quizItem("support_resistance", QuizFree, `{}`),
		quizItem("channel", QuizOutcomeGuess, `{"direction":"range","first_hit":"none"}`),
	)
	out, err := ok.Normalized()
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range map[int]string{
		0: `"tolerance_pct":"0.5"`,
		1: `{"field":"tp2","price":"12.5","tolerance_pct":"0.5"}`,
		3: `{"options":["o1","o2","o3"],"correct":[0,2]}`,
		4: `"tolerance_pct":{"entry":"0.5","stop":"2","tp1":"0.5"}`,
	} {
		if !strings.Contains(string(out.Items[i].AnswerKey), want) {
			t.Errorf("item %d key = %s, want %s", i+1, out.Items[i].AnswerKey, want)
		}
	}
	for _, item := range out.Items {
		if item.LectureTags == nil {
			t.Errorf("%s: nil lecture_tags would store NULL", item.Kind)
		}
	}
	// Times are stored in UTC whatever zone they came in.
	zoned := testQuiz(quizItem("order_block", QuizIdentify, `{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-01T19:00:00+09:00"}]}`))
	if out, err := zoned.Normalized(); err != nil || !strings.Contains(string(out.Items[0].AnswerKey), "2026-03-01T10:00:00Z") {
		t.Errorf("zoned anchor = %s, %v", out.Items[0].AnswerKey, err)
	}

	item := func(concept, kind, key string) func(*QuizQuestion) {
		return func(q *QuizQuestion) { q.Items = []QuizItem{quizItem(concept, kind, key)} }
	}
	bad := map[string]func(*QuizQuestion){
		"no author":              func(q *QuizQuestion) { q.Author = " " },
		"symbol":                 func(q *QuizQuestion) { q.Symbol = "btc" },
		"tf":                     func(q *QuizQuestion) { q.TF = "2h" },
		"mode":                   func(q *QuizQuestion) { q.Mode = "blind" },
		"no cutoff":              func(q *QuizQuestion) { q.CutoffAt = time.Time{} },
		"outcome before cutoff":  func(q *QuizQuestion) { q.OutcomeUntil = q.CutoffAt.Add(-time.Second) },
		"no prompt":              func(q *QuizQuestion) { q.Prompt = "" },
		"no items":               func(q *QuizQuestion) { q.Items = nil },
		"too many items":         func(q *QuizQuestion) { q.Items = make([]QuizItem, MaxQuizItems+1) },
		"concept":                item("Order Block", QuizYesNo, `{"value":true}`),
		"kind":                   item("fvg", "essay", `{}`),
		"repeated tag":           func(q *QuizQuestion) { q.Items[0].LectureTags = []int32{3, 3} },
		"tag zero":               func(q *QuizQuestion) { q.Items[0].LectureTags = []int32{0} },
		"no evidence":            func(q *QuizQuestion) { q.Items[0].Evidence = json.RawMessage(`{"anchors":[]}`) },
		"evidence field":         func(q *QuizQuestion) { q.Items[0].Evidence = json.RawMessage(`{"anchors":[],"note":"n"}`) },
		"key not an object":      item("fvg", QuizYesNo, `true`),
		"key unknown field":      item("fvg", QuizYesNo, `{"value":true,"extra":1}`),
		"yes_no without value":   item("fvg", QuizYesNo, `{}`),
		"identify concept":       item("fvg", QuizIdentify, identifyKeyJSON),
		"identify no anchors":    item("fvg", QuizIdentify, `{"concept":"fvg","anchors":[]}`),
		"identify hidden anchor": item("fvg", QuizIdentify, `{"concept":"fvg","anchors":[{"bar_open_at":"2026-03-02T00:00:00Z"}]}`),
		"tolerance":              item("fvg", QuizLevel, `{"field":"stop","price":"1","tolerance_pct":"101"}`),
		"level field":            item("fvg", QuizLevel, `{"field":"top","price":"1"}`),
		"level price":            item("fvg", QuizLevel, `{"field":"stop","price":"0"}`),
		"level number price":     item("fvg", QuizLevel, `{"field":"stop","price":1}`),
		"one option":             item("fvg", QuizChoice, `{"options":["a"],"correct":[0]}`),
		"same options":           item("fvg", QuizChoice, `{"options":["a","a"],"correct":[0]}`),
		"correct out of range":   item("fvg", QuizChoice, `{"options":["a","b"],"correct":[2]}`),
		"correct empty":          item("fvg", QuizChoice, `{"options":["a","b"],"correct":[]}`),
		"plan decision":          item("fvg", QuizPlan, `{"entry":"100","stop":"98","tp1":"106","decision":"buy"}`),
		"plan no stop":           item("fvg", QuizPlan, `{"entry":"100","tp1":"106","decision":"enter"}`),
		"plan geometry":          item("fvg", QuizPlan, `{"entry":"100","stop":"101","tp1":"106","decision":"enter"}`),
		"plan tp2 order":         item("fvg", QuizPlan, `{"entry":"100","stop":"98","tp1":"106","tp2":"105","decision":"enter"}`),
		"plan r":                 item("fvg", QuizPlan, `{"entry":"100","stop":"98","tp1":"106","r":"2","decision":"enter"}`),
		"plan stray tolerance":   item("fvg", QuizPlan, `{"entry":"100","stop":"98","tp1":"106","decision":"enter","tolerance_pct":{"tp2":"1"}}`),
		"free field":             item("fvg", QuizFree, `{"value":true}`),
		"outcome no direction":   item("fvg", QuizOutcomeGuess, `{}`),
		"outcome first hit":      item("fvg", QuizOutcomeGuess, `{"direction":"up","first_hit":"tp1"}`),
	}
	for name, change := range bad {
		q := testQuiz(quizItem("fvg", QuizYesNo, `{"value":true}`))
		change(&q)
		if _, err := q.Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestQuizAnswerValidation(t *testing.T) {
	level := normalizedKey(t, QuizResolved, QuizLevel, `{"field":"stop","price":"10"}`)
	choice := normalizedKey(t, QuizResolved, QuizChoice, choiceKeyJSON)
	for name, tc := range map[string]struct {
		kind   string
		key    json.RawMessage
		answer string
	}{
		"identify concept":    {QuizIdentify, nil, `{"concept":"Order Block","anchors":[]}`},
		"identify key field":  {QuizIdentify, nil, `{"concept":"fvg","anchors":[],"tolerance_pct":"9"}`},
		"level other field":   {QuizLevel, level, `{"field":"entry","price":"10"}`},
		"level no price":      {QuizLevel, level, `{"field":"stop"}`},
		"yes_no string":       {QuizYesNo, nil, `{"value":"yes"}`},
		"choice out of range": {QuizChoice, choice, `{"correct":[3]}`},
		"choice repeated":     {QuizChoice, choice, `{"correct":[1,1]}`},
		"plan decision":       {QuizPlan, nil, `{"entry":"1"}`},
		"plan price":          {QuizPlan, nil, `{"entry":"-1","decision":"pass"}`},
		"free empty":          {QuizFree, nil, `{"text":"  "}`},
		"outcome direction":   {QuizOutcomeGuess, nil, `{"first_hit":"stop"}`},
		"null":                {QuizYesNo, nil, `null`},
		"trailing object":     {QuizYesNo, nil, `{"value":true}{}`},
		"unknown kind":        {"essay", nil, `{}`},
	} {
		if _, err := NormalizedQuizAnswer(tc.kind, tc.key, json.RawMessage(tc.answer)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	a := QuizAnswer{AnsweredBy: AnsweredByOperator}
	if err := a.Validate(QuizIdentify); !errors.Is(err, ErrInvalid) {
		t.Errorf("identify without a rationale: %v", err)
	}
	a.Rationale = " \n\t"
	if err := a.Validate(QuizIdentify); !errors.Is(err, ErrInvalid) {
		t.Errorf("identify with a blank rationale: %v", err)
	}
	if err := a.Validate(QuizYesNo); err != nil {
		t.Errorf("yes_no without a rationale: %v", err)
	}
	a.AnsweredBy, a.Rationale = "claude", "r"
	if err := a.Validate(QuizIdentify); !errors.Is(err, ErrInvalid) {
		t.Errorf("answered_by claude: %v", err)
	}
	for name, g := range map[string]QuizGrade{
		"auto":   {AnswerID: 1, Grader: GraderAuto, Result: ResultCorrect},
		"result": {AnswerID: 1, Grader: GraderClaude, Result: "good"},
	} {
		if err := g.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("grade %s: %v", name, err)
		}
	}
}

// secretDetail is a stored question whose answer side holds marker values that
// must not show before the reveal.
func secretDetail(t *testing.T) QuizDetail {
	t.Helper()
	evidence := json.RawMessage(`{"anchors":[{"bar_open_at":"2026-02-11T00:00:00Z","price":"7111"}]}`)
	items := []QuizItem{
		{Concept: "liquidity_sweep", Kind: QuizIdentify, AnswerKey: json.RawMessage(`{"concept":"liquidity_sweep","anchors":[{"bar_open_at":"2026-02-12T00:00:00Z","price":"7222"}]}`)},
		{Concept: "head_shoulders", Kind: QuizLevel, AnswerKey: json.RawMessage(`{"field":"neckline","price":"7333"}`)},
		{Concept: "fakeout", Kind: QuizYesNo, AnswerKey: json.RawMessage(`{"value":true}`)},
		{Concept: "cup_handle", Kind: QuizChoice, AnswerKey: json.RawMessage(`{"options":["o1","o2"],"correct":[1]}`)},
		{Concept: "adam_eve", Kind: QuizPlan, AnswerKey: json.RawMessage(`{"entry":"7444","stop":"7400","tp1":"7532","tp2":"7600","r":"2","decision":"enter"}`)},
		{Concept: "trendline", Kind: QuizFree, AnswerKey: json.RawMessage(`{"text":"secretmodelanswer"}`)},
		{Concept: "channel", Kind: QuizOutcomeGuess, AnswerKey: json.RawMessage(`{"direction":"down","first_hit":"target"}`)},
	}
	for i := range items {
		items[i].Evidence, items[i].LectureTags, items[i].Explanation = evidence, []int32{4321}, "secretexplanation"
	}
	q, err := testQuiz(items...).Normalized()
	if err != nil {
		t.Fatal(err)
	}
	source := "secretsource"
	d := QuizDetail{Question: QuizQuestionRow{ID: 1, Symbol: q.Symbol, TF: q.TF, CutoffAt: q.CutoffAt, OutcomeUntil: q.OutcomeUntil, Mode: q.Mode, Prompt: q.Prompt, SourceRef: &source}}
	for i, item := range q.Items {
		d.Items = append(d.Items, QuizItemRow{Seq: i + 1, Concept: item.Concept, LectureTags: item.LectureTags, Kind: item.Kind,
			AnswerKey: item.AnswerKey, Evidence: item.Evidence, Explanation: item.Explanation})
	}
	return d
}

var quizSecrets = []string{
	"liquidity_sweep", "head_shoulders", "fakeout", "cup_handle", "adam_eve", "trendline", "channel\"",
	"2026-02-11", "2026-02-12", "7111", "7222", "7333", "7444", "7400", "7532", "7600",
	"secretmodelanswer", "secretexplanation", "secretsource", "4321",
	`"answer_key"`, `"evidence"`, `"explanation"`, `"source_ref"`, `"concept":`, `"lecture_tags"`, `"direction":`, `"result"`, `"grades"`,
}

func viewJSON(t *testing.T, d QuizDetail) string {
	t.Helper()
	out, err := json.Marshal(d.View())
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

func TestQuizViewHidesTheAnswerUntilReveal(t *testing.T) {
	d := secretDetail(t)
	before := viewJSON(t, d)
	for _, secret := range quizSecrets {
		if strings.Contains(before, secret) {
			t.Errorf("before the reveal the view holds %q: %s", secret, before)
		}
	}
	// The question side is there: what to answer, and the options.
	view := d.View()
	if view.Status != QuizOpen || len(view.Items) != 7 || view.Prompt != "q1" {
		t.Fatalf("view = %+v", view)
	}
	for i, want := range []QuizAsk{
		{Fields: []string{"concept", "anchors"}},
		{Fields: []string{"field", "price"}, Field: "neckline"},
		{Fields: []string{"value"}},
		{Fields: []string{"correct"}, Options: []string{"o1", "o2"}},
		{Fields: []string{"entry", "stop", "tp1", "tp2", "r", "decision"}},
		{Fields: []string{"text"}},
		{Fields: []string{"direction", "first_hit"}},
	} {
		got := view.Items[i].Ask
		if !slices.Equal(got.Fields, want.Fields) || got.Field != want.Field || !slices.Equal(got.Options, want.Options) {
			t.Errorf("item %d ask = %+v, want %+v", i+1, got, want)
		}
	}

	at := quizCutoff.Add(100 * time.Hour)
	d.RevealedAt = &at
	after := viewJSON(t, d)
	for _, secret := range quizSecrets {
		if secret == `"result"` || secret == `"grades"` || secret == `"direction":` {
			continue
		}
		if !strings.Contains(after, secret) {
			t.Errorf("after the reveal the view lacks %q", secret)
		}
	}
}

func TestQuizViewAfterRevealShowsCurrentGradesAndLeavesLateAnswersUngraded(t *testing.T) {
	d := secretDetail(t)
	at := quizCutoff.Add(100 * time.Hour)
	d.Answers = []QuizAnswerRow{
		{ID: 1, ItemSeq: 3, AnsweredBy: AnsweredByOperator, Answer: json.RawMessage(`{"value":true}`), CreatedAt: at.Add(-time.Hour)},
		{ID: 2, ItemSeq: 3, AnsweredBy: AnsweredByOperator, Answer: json.RawMessage(`{"value":true}`), CreatedAt: at.Add(time.Hour), AfterReveal: true},
	}
	if view := d.View(); view.Status != QuizAnswered || view.Items[2].Answers[0].Result != "" || view.Items[2].Answers[0].Grades != nil {
		t.Fatalf("before the reveal = %+v", view.Items[2])
	}
	if got := d.UnguessedOutcomes(); !slices.Equal(got, []int{7}) {
		t.Errorf("unguessed outcomes = %v, want [7]", got)
	}
	d.RevealedAt = &at
	d.Grades = []QuizGradeRow{
		{ID: 1, AnswerID: 1, Grader: GraderAuto, Result: ResultCorrect},
		{ID: 2, AnswerID: 1, Grader: GraderClaude, Result: ResultPartial},
	}
	answers := d.View().Items[2].Answers
	if len(answers) != 2 || answers[0].Result != ResultPartial || len(answers[0].Grades) != 2 {
		t.Errorf("the graded answer = %+v, want the later grade current", answers[0])
	}
	if answers[1].Result != ResultUngraded || answers[1].Grades != nil || !answers[1].AfterReveal {
		t.Errorf("the late answer = %+v, want ungraded", answers[1])
	}
	// A guess made after the reveal does not count as a guess.
	d.Answers = append(d.Answers, QuizAnswerRow{ID: 3, ItemSeq: 7, AfterReveal: true})
	if got := d.UnguessedOutcomes(); !slices.Equal(got, []int{7}) {
		t.Errorf("unguessed outcomes after a late guess = %v, want [7]", got)
	}
}

// The author of a quiz question is the writer's own lowercase service name. A
// placeholder (any case) and anything else are refused before the database.
func TestQuizAuthorIsTheWritersServiceName(t *testing.T) {
	for _, author := range []string{"muse", "dots", "gemini-2", "duet_v1", "claude", "ab", strings.Repeat("a", 31)} {
		q := testQuiz(quizItem("fvg", QuizYesNo, `{"value":true}`))
		q.Author = author
		if _, err := q.Normalized(); err != nil {
			t.Errorf("author %q: %v, want it accepted", author, err)
		}
	}
	placeholders := []string{"author", "AUTHOR", "Writer", "name", "Unknown"}
	others := []string{"Claude", "a", "1dots", "dots service", "dots.v1", "-dots", "", " ", strings.Repeat("a", 32)}
	for _, author := range append(append([]string{}, placeholders...), others...) {
		q := testQuiz(quizItem("fvg", QuizYesNo, `{"value":true}`))
		q.Author = author
		_, err := q.Normalized()
		if !errors.Is(err, ErrInvalid) {
			t.Errorf("author %q: err = %v, want ErrInvalid", author, err)
		}
	}
	for _, author := range placeholders {
		q := testQuiz(quizItem("fvg", QuizYesNo, `{"value":true}`))
		q.Author = author
		if _, err := q.Normalized(); err == nil || !strings.Contains(err.Error(), "placeholder") || !strings.Contains(err.Error(), "dots") {
			t.Errorf("author %q: err = %v, want the placeholder refusal naming a service", author, err)
		}
	}
}

// Migration 0027 adds the author rule for new rows without rewriting stored ones,
// and seeds the operator's eight corrections as append-only rows.
func TestQuizAuthorCorrectionMigration(t *testing.T) {
	up, err := migrationFiles.ReadFile("migrations/0027_quiz_author_corrections.sql")
	if err != nil {
		t.Fatal(err)
	}
	sql := string(up)
	for _, want := range []string{
		"quiz_questions_author_name",
		"NOT VALID",
		"'author', 'writer', 'name', 'unknown'",
		"CREATE TABLE factortrail.quiz_author_corrections",
		"quiz_author_corrections_append_only BEFORE UPDATE OR DELETE OR TRUNCATE",
		"ENABLE ALWAYS TRIGGER quiz_author_corrections_append_only",
		"(6, 'muse', '2026-12-17 08:38:10.473026+00'::timestamptz",
		"(23, 'dots', '2026-12-17 09:38:59.073946+00'::timestamptz",
		"q.author = 'AUTHOR'",
		"q.created_at = v.created_at",
		"q.cutoff_at = v.cutoff_at",
		"'operator', 'placeholder author, operator confirmed 2026-12-17'",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0027 migration lacks %q", want)
		}
	}
	down, err := migrationFiles.ReadFile("migrations/down/0027_quiz_author_corrections.sql")
	if err != nil || !strings.Contains(string(down), "DROP TABLE factortrail.quiz_author_corrections") ||
		!strings.Contains(string(down), "DROP CONSTRAINT quiz_questions_author_name") {
		t.Fatalf("0027 down migration = %q, %v", down, err)
	}
}

func TestQuizDeadlineMigrationEmbedded(t *testing.T) {
	for path, checks := range map[string][]string{
		"0043_quiz_answer_until.sql":      {"ADD COLUMN answer_until timestamptz,", "CHECK (answer_until > cutoff_at)", "CHECK (outcome_until IS NULL OR answer_until <= outcome_until)"},
		"down/0043_quiz_answer_until.sql": {"ACCESS EXCLUSIVE", "WHERE answer_until IS NOT NULL", "RAISE EXCEPTION", "DROP COLUMN answer_until"},
	} {
		script, err := migrationFiles.ReadFile("migrations/" + path)
		if err != nil {
			t.Fatal(err)
		}
		for _, check := range checks {
			if !strings.Contains(string(script), check) {
				t.Errorf("%s lacks %s", path, check)
			}
		}
	}
	for _, step := range []string{"", QuizDrillStop} {
		q := QuizQuestion{DrillStep: step}
		sql, args := quizQuestionInsert(q)
		if strings.Contains(sql, "answer_until") {
			t.Fatal(sql)
		}
		q.AnswerUntil = new(time.Now())
		with, values := quizQuestionInsert(q)
		if !strings.Contains(with, "answer_until") || len(values) != len(args)+1 || values[len(args)] != *q.AnswerUntil {
			t.Fatal(with)
		}
	}
}

func TestQuizStockDailyWindow(t *testing.T) {
	q := testQuiz(quizItem("channel", QuizOutcomeGuess, `{"direction":"up"}`))
	q.Symbol, q.TF = "NYSE:BRK.B", "1d"
	q.CutoffAt = time.Date(2026, 3, 2, 21, 0, 0, 0, time.UTC)
	q.OutcomeUntil = q.CutoffAt.AddDate(0, 0, 5)
	q.Items[0].Focus = &QuizFocus{From: q.CutoffAt.AddDate(0, 0, -1500), Until: q.CutoffAt}
	if _, err := q.Normalized(); err != nil {
		t.Fatal(err)
	}
	if (QuizQuestionRow{Symbol: q.Symbol, TF: q.TF, Mode: q.Mode, CutoffAt: q.CutoffAt, OutcomeUntil: q.OutcomeUntil}).QuizFirstHitReadsBars() {
		t.Fatal("a stock outcome must not request a first_hit window")
	}
	q.Items[0].Focus.From = q.Items[0].Focus.From.Add(-time.Second)
	if _, err := q.Normalized(); err == nil {
		t.Fatal("accepted focus older than 1500 days")
	}
	q.Items[0].Focus = &QuizFocus{From: q.CutoffAt, Until: q.CutoffAt.Add(time.Second)}
	if _, err := q.Normalized(); err == nil {
		t.Fatal("accepted focus ending after cutoff")
	}
}
