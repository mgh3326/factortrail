package board

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// afterCutoffBars marks every bar from the cutoff on with a price of its own.
type afterCutoffBars struct{ quizBarSource }

func (f *afterCutoffBars) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	out, err := f.quizBarSource.Bars(ctx, q)
	for i, bar := range out.Bars {
		if bar.Bar != nil && !bar.Time.Before(quizCutoff) {
			late := *bar.Bar
			late.High = "888888.5"
			out.Bars[i].Bar = &late
		}
	}
	return out, err
}

// quizUniqueKeys is a question whose every hidden value is a string found
// nowhere else.
func quizUniqueKeys() predictions.QuizDetail {
	evidence := func(n string) json.RawMessage {
		return json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(30) + `","price":"77790` + n + `.25","kind":"level","label":"label713-` + n + `"}]}`)
	}
	item := func(seq int, kind, key string) predictions.QuizItemRow {
		n := fmt.Sprint(seq)
		return predictions.QuizItemRow{Seq: seq, Concept: "concept713_" + n, Kind: kind, AnswerKey: json.RawMessage(key),
			Evidence: evidence(n), Explanation: "explain713-" + n}
	}
	d := quizAllKinds()
	d.Items = []predictions.QuizItemRow{
		item(1, predictions.QuizIdentify, `{"concept":"concept713_1","anchors":[{"bar_open_at":"`+quizAt(30)+`","price":"713301.25"}],"tolerance_pct":"0.5"}`),
		item(2, predictions.QuizLevel, `{"field":"stop","price":"713302.25","tolerance_pct":"0.5"}`),
		item(3, predictions.QuizPlan, `{"entry":"713303.25","stop":"713304.25","tp1":"713305.25","tp2":"713306.25","decision":"enter","tolerance_pct":{}}`),
		item(4, predictions.QuizNumber, `{"field":"quantity","value":"713307.25","tolerance_pct":"0.5"}`),
		item(5, predictions.QuizFree, `{"text":"model713-answer"}`),
	}
	return d
}

// Before the reveal neither the page, its reveal sheet nor the confirm page
// holds a key, an explanation, evidence, a grade or a bar after the cutoff.
func TestQuizQuestionPageHidesStoredFirstHitDecisionBeforeReveal(t *testing.T) {
	d := quizAllKinds()
	d.Items[6].FirstHitDecision = &predictions.QuizFirstHitDecision{Hit: "target"}
	body := quizPageBody(t, d, nil)
	for _, hidden := range []string{"first_hit_decision", "목표가에 먼저 닿았습니다.", "손절가에 먼저 닿았습니다.", "진입한 뒤 손절가나 목표가에 닿지 않았거나, 진입가에 닿지 않았습니다."} {
		if strings.Contains(body, hidden) {
			t.Errorf("unrevealed page holds %q", hidden)
		}
	}
}

func TestQuizQuestionPageHidesKeysBeforeTheReveal(t *testing.T) {
	store := &sheetStore{detail: quizUniqueKeys()}
	// A grade written before the reveal stays hidden with the rest.
	reason := "grade713-reason"
	store.detail.Answers = []predictions.QuizAnswerRow{{ID: 1, ItemSeq: 2, Answer: json.RawMessage(`{"field":"stop","price":"91000"}`)}}
	store.detail.Grades = []predictions.QuizGradeRow{{AnswerID: 1, ItemSeq: 2, Grader: predictions.GraderAuto, Result: predictions.ResultIncorrect, Reason: &reason}}
	h, err := New(&fixture{}, WithQuiz(store), WithQuizBars(&afterCutoffBars{}))
	if err != nil {
		t.Fatal(err)
	}
	s := &sheet{t, store, h}
	page, confirm := s.page("/quiz/9"), s.page("/quiz/9/reveal")
	if !strings.Contains(page, `<dialog class="quiz-sheet"`) {
		t.Fatal("no reveal sheet")
	}
	for name, body := range map[string]string{"page": page, "confirm page": confirm} {
		for _, hidden := range []string{
			"713301.25", "713302.25", "713303.25", "713304.25", "713305.25", "713306.25", "713307.25", "model713", "concept713",
			"explain713", "label713", "777901.25", "777902.25", "777903.25", "777904.25", "777905.25", "grade713", "888888.5", "채점",
		} {
			if strings.Contains(body, hidden) {
				t.Errorf("unrevealed %s holds %q", name, hidden)
			}
		}
	}
	for _, bar := range quizSeed(t, quizUniqueKeys(), &afterCutoffBars{}).Bars {
		if !barTime(bar).Before(quizCutoff) {
			t.Errorf("unrevealed seed holds a bar at %s", barTime(bar))
		}
	}
	// The same chart and page show the marked bars and keys once revealed, so
	// the marks are ones that would be seen.
	if chart := quizChartBody(t, revealed(quizUniqueKeys()), &afterCutoffBars{}); !strings.Contains(chart, "888888.5") || !strings.Contains(chart, "713303.25") {
		t.Error("the revealed chart lacks the marked bars and plan")
	}
	if body := quizPageBody(t, revealed(quizUniqueKeys()), &afterCutoffBars{}); !strings.Contains(body, "713,303.25") {
		t.Error("the revealed page lacks the keys")
	}
}

func TestQuizAnsweredRule(t *testing.T) {
	item := func(kind, field, answer, rationale string) predictions.QuizItemView {
		out := predictions.QuizItemView{Seq: 1, Kind: kind, Ask: predictions.QuizAsk{Field: field}}
		if kind == predictions.QuizOutcomeGuess {
			out.Ask.Fields = []string{"direction"}
			if field == "first_hit" {
				out.Ask.Fields = append(out.Ask.Fields, "first_hit")
			}
		}
		if answer != "" {
			row := predictions.QuizAnswerRow{Answer: json.RawMessage(answer)}
			if rationale != "" {
				row.Rationale = &rationale
			}
			out.Answers = []predictions.QuizAnswerView{{QuizAnswerRow: row}}
		}
		return out
	}
	anchors := `"anchors":[{"bar_open_at":"2026-05-19T06:00:00Z"}]`
	for name, c := range map[string]struct {
		kind, field, answer, rationale, want string
	}{
		"identify":                      {predictions.QuizIdentify, "", `{"concept":"fvg",` + anchors + `}`, "갭", ""},
		"identify without a bar":        {predictions.QuizIdentify, "", `{"concept":"fvg"}`, "갭", "봉 1개 이상 필요"},
		"identify without a reason":     {predictions.QuizIdentify, "", `{"concept":"fvg",` + anchors + `}`, "", "고른 이유 필요"},
		"identify without a concept":    {predictions.QuizIdentify, "", `{` + anchors + `}`, "갭", "개념 필요"},
		"identify unanswered":           {predictions.QuizIdentify, "", "", "", "개념·고른 이유·봉 1개 이상 필요"},
		"level":                         {predictions.QuizLevel, "stop", `{"field":"stop","price":"92"}`, "", ""},
		"level unanswered":              {predictions.QuizLevel, "stop", "", "", "손절가 필요"},
		"number":                        {predictions.QuizNumber, "quantity", `{"field":"quantity","value":"3"}`, "", ""},
		"number unanswered":             {predictions.QuizNumber, "quantity", "", "", "수량 값 필요"},
		"yes":                           {predictions.QuizYesNo, "", `{"value":true}`, "", ""},
		"no":                            {predictions.QuizYesNo, "", `{"value":false}`, "", ""},
		"yes_no unanswered":             {predictions.QuizYesNo, "", "", "", "예·아니요 선택 필요"},
		"choice":                        {predictions.QuizChoice, "", `{"correct":[0]}`, "", ""},
		"choice unanswered":             {predictions.QuizChoice, "", "", "", "보기 선택 필요"},
		"free":                          {predictions.QuizFree, "", `{"text":"서술"}`, "", ""},
		"free unanswered":               {predictions.QuizFree, "", "", "", "서술 필요"},
		"outcome":                       {predictions.QuizOutcomeGuess, "", `{"direction":"down"}`, "", ""},
		"outcome unanswered":            {predictions.QuizOutcomeGuess, "", "", "", "방향 선택 필요"},
		"outcome with first hit":        {predictions.QuizOutcomeGuess, "first_hit", `{"direction":"down","first_hit":"stop"}`, "", ""},
		"outcome without the first hit": {predictions.QuizOutcomeGuess, "first_hit", `{"direction":"down"}`, "", "먼저 닿는 곳 선택 필요"},
		"plan unanswered":               {predictions.QuizPlan, "", "", "", "결정을 고르면 답함"},
		"plan wait":                     {predictions.QuizPlan, "", `{"decision":"wait"}`, "", ""},
		"plan wait with prices":         {predictions.QuizPlan, "", `{"decision":"wait","entry":"100","stop":"95","tp1":"110"}`, "", ""},
		"plan pass":                     {predictions.QuizPlan, "", `{"decision":"pass"}`, "", ""},
		"plan pass with prices":         {predictions.QuizPlan, "", `{"decision":"pass","entry":"100","stop":"95","tp1":"110"}`, "", ""},
		"plan enter":                    {predictions.QuizPlan, "", `{"decision":"enter","entry":"100","stop":"95","tp1":"110"}`, "", ""},
		"plan enter without prices":     {predictions.QuizPlan, "", `{"decision":"enter"}`, "", "진입가·손절가·1차 목표 필요"},
		"plan enter without a stop":     {predictions.QuizPlan, "", `{"decision":"enter","entry":"100","tp1":"110","tp2":"120"}`, "", "손절가 필요"},
		"plan enter without a target":   {predictions.QuizPlan, "", `{"decision":"enter","entry":"100","stop":"95"}`, "", "1차 목표 필요"},
		"plan without a decision":       {predictions.QuizPlan, "", `{"entry":"100","stop":"95","tp1":"110"}`, "", "결정을 고르면 답함"},
	} {
		if got := quizMissing(item(c.kind, c.field, c.answer, c.rationale)); got != c.want {
			t.Errorf("%s: missing = %q, want %q", name, got, c.want)
		}
	}
	// An answer given after the reveal is not the current one.
	late := item(predictions.QuizYesNo, "", `{"value":true}`, "")
	late.Answers[0].AfterReveal = true
	if quizMissing(late) == "" {
		t.Error("an answer after the reveal counts as answered")
	}
}

// A saved answer's reply says what it makes of the item, by the same rule.
func TestQuizSaveReplyCarriesTheItemState(t *testing.T) {
	s := newSheet(t)
	for form, want := range map[string]quizSaveState{
		"item=3&decision=enter":                           {false, "진입가·손절가·1차 목표 필요"},
		"item=3&decision=enter&entry=100&stop=95&tp1=110": {true, "답함"},
		"item=3&decision=pass":                            {true, "답함"},
		"item=1&concept=fvg&rationale=x":                  {false, "봉 1개 이상 필요"},
	} {
		w := s.do("POST", "/quiz/9/answer", form, "https://board.example", &quizOperator)
		var got quizSaveState
		if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK || got != want {
			t.Errorf("%s = %d %s, want %+v", form, w.Code, w.Body.String(), want)
		}
	}
	// A refused save says nothing of the state.
	if w := s.do("POST", "/quiz/9/answer", "item=2&price=x", "https://board.example", &quizOperator); strings.Contains(w.Body.String(), `"state"`) {
		t.Errorf("refused save = %s", w.Body.String())
	}
}

func TestQuizQuestionLines(t *testing.T) {
	line := func(kind, field string) string {
		return quizLine(predictions.QuizItemView{Kind: kind, Ask: predictions.QuizAsk{Field: field}})
	}
	for _, c := range []struct{ kind, field, want string }{
		{predictions.QuizIdentify, "", "개념을 고르고 이유를 적은 뒤, 차트에서 해당하는 봉을 고르세요."},
		{predictions.QuizYesNo, "", "문제 글의 물음에 예 또는 아니요로 답하세요."},
		{predictions.QuizChoice, "", "맞는 보기를 모두 고르세요."},
		{predictions.QuizPlan, "", "진입·손절·1·2차 목표 가격과 결정(진입·대기·패스)을 정하세요."},
		{predictions.QuizFree, "", "문제 글의 물음에 대한 답을 적으세요."},
		{predictions.QuizOutcomeGuess, "", "문제 시점 뒤의 흐름을 예상해 고르세요."},
		{predictions.QuizLevel, "stop", "손절 가격을 얼마로 정하시겠습니까?"},
		{predictions.QuizLevel, "neckline", "넥라인 가격을 얼마로 정하시겠습니까?"},
		{predictions.QuizNumber, "quantity", "수량은 얼마입니까?"},
		{predictions.QuizNumber, "loss_pct", "손실 비율은 몇 %입니까?"},
	} {
		if got := line(c.kind, c.field); got != c.want {
			t.Errorf("%s %s = %q, want %q", c.kind, c.field, got, c.want)
		}
	}
	// Every field a level or number item may ask for has its own line.
	for kind, fields := range map[string][]string{predictions.QuizLevel: predictions.QuizLevelFields, predictions.QuizNumber: predictions.QuizNumberFields} {
		for _, field := range fields {
			if line(kind, field) == "" {
				t.Errorf("no line for %s %s", kind, field)
			}
		}
	}
}

var (
	quizStepRE  = regexp.MustCompile(`<button type="button" class="quiz-step" data-step="(\d+)" aria-pressed="(true|false)"( data-done)?( hidden)?>`)
	quizSheetRE = regexp.MustCompile(`<p class="quiz-sheet-unanswered"( hidden)?>⚠ 아직 답하지 않은 문항: <span>([^<]*)</span></p>`)
)

// quizItems is a question of n yes/no items, the first of them answered.
func quizItems(n, answered int) *sheetStore {
	d := quizAllKinds()
	d.Items = nil
	for seq := 1; seq <= n; seq++ {
		d.Items = append(d.Items, predictions.QuizItemRow{Seq: seq, Concept: "fvg", Kind: predictions.QuizYesNo, AnswerKey: json.RawMessage(`{"value":true}`)})
		if seq <= answered {
			d.Answers = append(d.Answers, predictions.QuizAnswerRow{ID: int64(seq), ItemSeq: seq, Answer: json.RawMessage(`{"value":true}`)})
		}
	}
	return &sheetStore{detail: d}
}

func TestQuizQuestionPageStepCells(t *testing.T) {
	seqs := func(from, to int) (out []string) {
		for i := from; i <= to; i++ {
			out = append(out, fmt.Sprint(i))
		}
		return out
	}
	for _, c := range []struct {
		items, answered       int
		current, count, sheet string
		shown                 []string
		many, named           bool
	}{
		{1, 0, "1", "1문항 중 0개 답함", "1번", seqs(1, 1), false, true},
		{6, 2, "3", "6문항 중 2개 답함", "3번, 4번, 5번, 6번", seqs(1, 6), false, false},
		{7, 0, "1", "7문항 중 0개 답함", "1번, 2번, 3번, 4번, 5번, 6번, 7번", seqs(1, 5), true, false},
		{7, 7, "1", "7문항 중 7개 답함", "", seqs(1, 5), true, false},
		{20, 9, "10", "20문항 중 9개 답함", "10번, 11번, 12번, 13번, 14번, 15번, 16번, 17번, 18번, 19번, 20번", seqs(8, 12), true, false},
		{20, 19, "20", "20문항 중 19개 답함", "20번", seqs(16, 20), true, false},
	} {
		h, err := New(&fixture{}, WithQuiz(quizItems(c.items, c.answered)))
		if err != nil {
			t.Fatal(err)
		}
		body := (&sheet{t: t, h: h}).page("/quiz/9")
		steps := quizStepRE.FindAllStringSubmatch(body, -1)
		if len(steps) != c.items {
			t.Fatalf("%d items: %d cells", c.items, len(steps))
		}
		var shown []string
		for i, step := range steps {
			if step[4] == "" {
				shown = append(shown, step[1])
			}
			if (step[2] == "true") != (step[1] == c.current) || (step[3] != "") != (i < c.answered) {
				t.Errorf("%d items: cell %s current=%s done=%q", c.items, step[1], step[2], step[3])
			}
		}
		if !slices.Equal(shown, c.shown) {
			t.Errorf("%d items: shown %v, want %v", c.items, shown, c.shown)
		}
		for text, want := range map[string]bool{
			`data-move="-1"`: c.many, `data-move="1"`: c.many,
			fmt.Sprintf(`<span class="quiz-step-count">%s/%d</span>`, c.current, c.items): c.many,
			`<span class="quiz-step-name">예·아니요</span>`:                                   c.named,
			`<strong class="quiz-count" role="status">` + c.count + `</strong>`:           true,
		} {
			if strings.Contains(body, text) != want {
				t.Errorf("%d items: %q present = %v", c.items, text, !want)
			}
		}
		listed := quizSheetRE.FindStringSubmatch(body)
		if listed == nil || listed[2] != c.sheet || (listed[1] != "") != (c.sheet == "") {
			t.Errorf("%d items: sheet lists %q", c.items, listed)
		}
		// Without the script every form shows: nothing but the step cells is hidden.
		if strings.Count(body, `<div class="quiz-slot" data-seq="`) != c.items || strings.Contains(body, `class="quiz-slot" hidden`) {
			t.Errorf("%d items: slots are not all shown", c.items)
		}
	}
}

func TestQuizQuestionPageHeadShowsKSTAndTheBadge(t *testing.T) {
	head := func(body string) string {
		_, rest, ok := strings.Cut(body, `<header class="quiz-head">`)
		out, _, end := strings.Cut(rest, "</header>")
		if !ok || !end {
			t.Fatal("no head")
		}
		return html.UnescapeString(out)
	}
	for badge, detail := range map[string]predictions.QuizDetail{"공개 전": quizAllKinds(), "공개됨": revealed(quizAllKinds())} {
		got := head(quizPageBody(t, detail, &quizBarSource{}))
		// The cutoff is 12:00 UTC.
		for _, want := range []string{"UPBIT:BTCKRW · 1시간봉 · 문제 시점 ", ">2026-05-20 21:00 KST</time>", badge + "</span>", "퀴즈 문제 9</h1>"} {
			if !strings.Contains(got, want) {
				t.Errorf("head lacks %q: %s", want, got)
			}
		}
		if strings.Contains(got, "UTC") {
			t.Errorf("head shows UTC: %s", got)
		}
	}
}

func TestQuizRevealedPageCountsAndComparesEveryItem(t *testing.T) {
	s := newSheet(t)
	for _, form := range []string{
		"item=2&price=92.222",                             // right
		"item=3&entry=100&stop=90&tp1=110&decision=enter", // partly
		"item=4&value=true",                               // wrong
		"item=6&text=내+서술",                                // not graded
	} {
		if code, _ := s.save(form); code != http.StatusOK {
			t.Fatalf("save %q = %d", form, code)
		}
	}
	if w := s.do("POST", "/quiz/9/reveal", "", "https://board.example", &quizOperator); w.Code != http.StatusSeeOther {
		t.Fatalf("reveal = %d", w.Code)
	}
	body := s.page("/quiz/9")
	if want := "채점 완료 · 맞음 1 · 부분 정답 1 · 틀림 1 · 채점 안 됨 1 · 답 없음 3"; !strings.Contains(body, want) {
		t.Errorf("counts lack %q", want)
	}
	items := strings.Split(body, `<section class="quiz-item `)[1:]
	if len(items) != 7 {
		t.Fatalf("items = %d", len(items))
	}
	for i, want := range [][]string{
		0: {"quiz-item-none", `<span class="quiz-mark quiz-mark-none">답 없음</span>`, "<dt>개념</dt><dd>오더블록</dd>", "답하지 않았습니다.",
			"secret 매수 박스", "2026-05-19 15:00 KST · 95 ~ 105", "secret 첫째 설명"},
		1: {"quiz-item-correct", "맞음</span>", `<dl class="quiz-key"><dt>손절가</dt><dd>92.222</dd>`, `<dl class="quiz-mine"><dt>손절가</dt><dd>92.222</dd></dl>`,
			"채점: 맞음", "secret 지지선", "2026-05-20 01:00 KST · 92.222"},
		2: {"quiz-item-partial", "부분 정답</span>", "<dt>손절</dt><dd>95</dd>", "<dt>손절</dt><dd>90</dd>", "채점: 부분 정답", "secret 손절", "secret 목표"},
		3: {"quiz-item-incorrect", "틀림</span>", "<dt>정답</dt><dd>아니요</dd>", `<dl class="quiz-mine"><dt>답</dt><dd>예</dd></dl>`, "secret 꼬리", "secret 봉"},
		4: {"quiz-item-none", "답하지 않았습니다.", "근거 봉 2026-05-20 13:00 KST"},
		5: {"quiz-item-ungraded", "채점 안 됨</span>", "<dt>서술</dt><dd>내 서술</dd>", "secret 모범 답"},
		6: {"quiz-item-none", "답하지 않았습니다.", "<dt>방향</dt>", "secret 일곱째 설명"},
	} {
		for _, text := range append(want, `<div><h3>정답</h3>`, `<div><h3>내 답</h3>`) {
			if !strings.Contains(items[i], text) {
				t.Errorf("item %d lacks %q", i+1, text)
			}
		}
	}
	// The stored evidence is read out in words, never as JSON.
	_, main, _ := strings.Cut(body, "<main>")
	for _, raw := range []string{"bar_open_at", "price_high", `"anchors"`, `"kind"`, `"price"`, "<pre"} {
		if strings.Contains(main, raw) {
			t.Errorf("revealed page holds stored JSON %q", raw)
		}
	}
	// The rating form is folded at the end, and nothing asks for an answer.
	last := items[len(items)-1]
	if !strings.Contains(last, `<details class="quiz-rating">`) || strings.Contains(body, `class="quiz-bar"`) || strings.Contains(body, "<dialog") {
		t.Error("the rating is not folded at the end, or the reveal bar stays")
	}
}

func TestQuizSecondRevealChangesNothing(t *testing.T) {
	s := newSheet(t)
	s.save("item=4&value=false")
	var pages []string
	for i := range 2 {
		w := s.do("POST", "/quiz/9/reveal", "", "https://board.example", &quizOperator)
		if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/quiz/9" {
			t.Fatalf("reveal %d = %d to %q", i+1, w.Code, w.Header().Get("Location"))
		}
		pages = append(pages, s.page("/quiz/9"))
	}
	if s.store.reveals != 1 || len(s.store.detail.Grades) != 1 || pages[0] != pages[1] {
		t.Errorf("reveals = %d, grades = %d, same page = %v", s.store.reveals, len(s.store.detail.Grades), pages[0] == pages[1])
	}
}

func TestQuizPriceUnit(t *testing.T) {
	for symbol, want := range map[string]string{
		"BINANCE:BTCUSDT": "USDT", "UPBIT:BTCKRW": "KRW", "KRX:005930": "KRW",
		"UPBIT:ETHUSDT": "USDT", "UPBIT:ETHBTC": "BTC",
		"BINANCE:ETHBTC": "", "NASDAQ:TSLA": "", "UPBIT:BTCEUR": "",
	} {
		if got := quizPriceUnit(symbol); got != want {
			t.Errorf("quizPriceUnit(%q) = %q, want %q", symbol, got, want)
		}
	}
	detail := quizAllKinds()
	detail.Question.Symbol = "BINANCE:BTCUSDT"
	body := quizPageBody(t, detail, nil)
	for _, field := range []struct{ label, name string }{
		{"손절가", "price"}, {"진입가", "entry"}, {"손절가", "stop"}, {"1차 목표", "tp1"}, {"2차 목표", "tp2"},
	} {
		want := fmt.Sprintf(`%s (USDT) <input type="text" name="%s"`, field.label, field.name)
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
}

// Before the reveal the page holds the four structure chips, off, with the
// layers URL, and the three rule cards, closed (hk 10755). A revealed question
// and one without a chart hold none of them.
func TestQuizQuestionPageStructureChipsAndRuleCards(t *testing.T) {
	const url = `data-chart-url="/quiz/9/chart?revealed=0" data-layers-url="/quiz/9/layers?revealed=0">`
	marks := []string{`data-layers-url`, `class="quiz-layers"`, `quiz-layer-status`, `<details class="quiz-rules"`, `그리는 기준`}
	body := quizPageBody(t, quizAllKinds(), &quizBarSource{})
	// In order: the chips between the chart and the tapped bar's values, the
	// cards after the chart's foot and before the answers.
	rest := body
	for _, want := range []string{
		url,
		`<div class="quiz-chart-stage">`,
		`<div class="quiz-layers" role="group" aria-label="차트에 겹쳐 볼 기준">`,
		`data-layer="structure" aria-pressed="false">구조</button>`,
		`data-layer="neckline" aria-pressed="false">넥라인</button>`,
		`data-layer="ob" aria-pressed="false">오더 블록</button>`,
		`data-layer="confirm" aria-pressed="false">확인선</button>`,
		`role="status" hidden></p>`,
		`<div class="quiz-bar-info" hidden>`,
		`<div class="quiz-chart-foot">`,
		`<details class="quiz-rules">`,
		`<summary>그리는 기준 · 규칙 카드 3장</summary>`,
		`<h2>거짓 돌파</h2><p>꼬리가 직전 저점 아래로 내려갔지만 종가는 저점 위로 마감한 봉을 표시합니다.</p>`,
		`<h2>손익비 R</h2><p>위험 = |진입가 − 손절가|, 보상 = |1차 목표 − 진입가|. R = 보상 ÷ 위험. 1단위 가격 기준, 수수료 제외.</p>`,
		`<h2>2차 목표 R</h2><p>2차 목표까지의 R도 같은 위험으로 나눠 적습니다. 2차 목표는 1차 목표보다 더 멀어야 합니다.</p>`,
		`</details>`,
		`<div class="quiz-side">`,
	} {
		_, after, ok := strings.Cut(rest, want)
		if !ok {
			t.Fatalf("unrevealed page lacks %q in its place", want)
		}
		rest = after
	}
	if n := strings.Count(body, `class="quiz-layer"`); n != 4 {
		t.Errorf("chips = %d", n)
	}
	unserved := quizAllKinds()
	unserved.Question.Symbol = "NASDAQ:TSLA"
	for name, c := range map[string]struct {
		body, has string
	}{
		"revealed":                 {quizPageBody(t, revealed(quizAllKinds()), &quizBarSource{}), `data-chart-url="/quiz/9/chart?revealed=1">`},
		"no chart source":          {quizPageBody(t, quizAllKinds(), nil), quizChartNoSource},
		"symbol the chart refuses": {quizPageBody(t, unserved, &quizBarSource{}), quizChartUnserved},
	} {
		if !strings.Contains(c.body, c.has) {
			t.Errorf("%s: page lacks %q, so it is not that state", name, c.has)
		}
		for _, mark := range marks {
			if strings.Contains(c.body, mark) {
				t.Errorf("%s: page holds %q", name, mark)
			}
		}
	}
}
