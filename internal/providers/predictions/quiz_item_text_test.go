package predictions

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// textQuiz is dbQuiz with question and hints on item seq.
func textQuiz(seq int, question *string, hints []string) QuizQuestion {
	q := dbQuiz()
	q.Items[seq-1].Question, q.Items[seq-1].Hints = question, hints
	return q
}

func TestQuizItemTextRefusals(t *testing.T) {
	long := strings.Repeat("가", MaxQuizItemLine+1)
	for name, c := range map[string]struct {
		question *string
		hints    []string
		field    string
	}{
		"empty question":               {question: new(""), field: "question"},
		"blank question":               {question: new("  \t\u3000 "), field: "question"},
		"question with a newline":      {question: new("a\nb"), field: "question"},
		"question ending in newline":   {question: new("a\n"), field: "question"},
		"question with a CR":           {question: new("a\rb"), field: "question"},
		"question with a U+2028":       {question: new("a\u2028b"), field: "question"},
		"over-long question":           {question: &long, field: "question"},
		"question with a NUL":          {question: new("a\x00b"), field: "question"},
		"hint with a NUL":              {hints: []string{"a\x00"}, field: "hints entry 1"},
		"empty hints list":             {hints: []string{}, field: "hints"},
		"four hints":                   {hints: []string{"a", "b", "c", "d"}, field: "hints"},
		"empty hint":                   {hints: []string{"a", ""}, field: "hints entry 2"},
		"blank hint":                   {hints: []string{"   "}, field: "hints entry 1"},
		"hint with a newline":          {hints: []string{"a", "b", "c\nd"}, field: "hints entry 3"},
		"hint starting with a newline": {hints: []string{"\nc"}, field: "hints entry 1"},
		"over-long hint":               {hints: []string{long}, field: "hints entry 1"},
	} {
		q := textQuiz(2, c.question, c.hints)
		// The store validates before it touches its pool, which this one does
		// not have: a refused save writes nothing.
		_, err := (&Store{}).SaveQuizQuestion(t.Context(), q)
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "item 2: "+c.field+" ") {
			t.Errorf("%s: err = %v, want item 2 and %s", name, err, c.field)
		}
	}
}

func TestQuizItemTextTrimsOnlyOuterSpaces(t *testing.T) {
	longest := strings.Repeat("가", MaxQuizItemLine)
	question, hints := "  어디에서  손절합니까?  ", []string{" " + longest + " ", "둘\t셋", "c"}
	got, err := textQuiz(2, &question, hints).Normalized()
	if err != nil {
		t.Fatal(err)
	}
	item := got.Items[1]
	if *item.Question != "어디에서  손절합니까?" || !slices.Equal(item.Hints, []string{longest, "둘\t셋", "c"}) {
		t.Errorf("stored %q and %q", *item.Question, item.Hints)
	}
	if question != "  어디에서  손절합니까?  " || hints[0] != " "+longest+" " {
		t.Error("the caller's values changed")
	}
	// A second pass, as the MCP save makes, changes nothing.
	again, err := got.Normalized()
	if err != nil || *again.Items[1].Question != *item.Question || !slices.Equal(again.Items[1].Hints, item.Hints) {
		t.Errorf("second pass: %+v, %v", again.Items, err)
	}
}

func TestQuizItemTextNamesNoIdentifyAnswer(t *testing.T) {
	// Item 1 of dbQuiz identifies order_block, shown as "오더 블록".
	for _, text := range []string{
		"order_block을 찾으세요", "ORDER_Block", "O r d e r _ B l o c k", "order _ block",
		"오더 블록은 어디입니까?", "오더블록", "오  더 블 록",
	} {
		for field, q := range map[string]QuizQuestion{
			"question":      textQuiz(1, &text, nil),
			"hints entry 2": textQuiz(1, nil, []string{"첫째", text}),
		} {
			_, err := q.Normalized()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "item 1: "+field+" ") {
				t.Errorf("identify %s %q: err = %v", field, text, err)
			}
		}
		// The same words on an item of another kind, even of the same concept,
		// are the author's to judge.
		q := textQuiz(2, &text, []string{text})
		q.Items[1].Concept = "order_block"
		if _, err := q.Normalized(); err != nil {
			t.Errorf("level item with %q: %v", text, err)
		}
	}
	// A concept without a Korean name is still refused by its id.
	q := textQuiz(1, new("Cup_Handle 모양"), nil)
	q.Items[0].Concept = "cup_handle"
	q.Items[0].AnswerKey = json.RawMessage(strings.Replace(string(q.Items[0].AnswerKey), "order_block", "cup_handle", 1))
	if _, err := q.Normalized(); err == nil || !strings.Contains(err.Error(), "question must not name") {
		t.Errorf("concept without a Korean name: %v", err)
	}
	if _, err := textQuiz(1, new("이 구간에서 반응한 자리는 어디입니까?"), []string{"주문이 몰린 봉"}).Normalized(); err != nil {
		t.Errorf("text without the answer: %v", err)
	}
}

// identifyQuiz is textQuiz whose identify item asks for concept.
func identifyQuiz(concept string, question *string, hints []string) QuizQuestion {
	q := textQuiz(1, question, hints)
	q.Items[0].Concept = concept
	q.Items[0].AnswerKey = json.RawMessage(strings.Replace(string(q.Items[0].AnswerKey), "order_block", concept, 1))
	return q
}

// The answer form and the revealed page name a concept from a wider table than
// the concept drill's; every one of those names gives the answer away too.
func TestQuizItemTextRefusesEveryShownName(t *testing.T) {
	for _, c := range []struct{ concept, text string }{
		{"cup_handle", "컵앤핸들 자리를 찾으세요"},
		{"head_shoulders", "헤드 앤 숄더"},
		{"double_bottom", "이중바닥"},
		{"trap", "트랩 자리"},
		{"trap", "함정 자리"},
		{"double", "이중 바닥을 보세요"},
		{"double", "이중 천장"},
		{"double", "이중 바닥·천장"},
		{"fvg", "공정가치갭"},
		{"order_block", "오더블록"},
		{"support", "지지선"},
	} {
		_, err := identifyQuiz(c.concept, nil, []string{c.text}).Normalized()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "hints entry 1 must not name") {
			t.Errorf("identify %s with %q: %v", c.concept, c.text, err)
		}
		q := textQuiz(2, &c.text, nil)
		q.Items[1].Concept = c.concept
		if _, err := q.Normalized(); err != nil {
			t.Errorf("level %s with %q: %v", c.concept, c.text, err)
		}
	}
	for concept, name := range QuizConceptNames() {
		if _, err := identifyQuiz(concept, &name, nil).Normalized(); err == nil || !strings.Contains(err.Error(), "question must not name") {
			t.Errorf("identify %s accepted its shown name %q: %v", concept, name, err)
		}
		// A name that joins two words needs its parts listed.
		if strings.ContainsAny(name, "(·/,") && len(quizConceptNameParts[concept]) == 0 {
			t.Errorf("%s: the parts of %q are not listed", concept, name)
		}
	}
}

func TestQuizItemTextShortNamesUseWholeWords(t *testing.T) {
	tests := []struct {
		concept string
		text    string
		refused bool
	}{
		{concept: "support", text: "지지선을 찾으세요", refused: true},
		{concept: "support", text: "강한지지 구간", refused: true},
		{concept: "support", text: "지 지", refused: true},
		{concept: "support", text: "어디까지 지켜봅니까?"},
		{concept: "support", text: "지 지선"},
		{concept: "resistance", text: "저항을 찾으세요", refused: true},
		{concept: "resistance", text: "저 항", refused: true},
		{concept: "resistance", text: "저 항목을 봅니다."},
		{concept: "fakeout", text: "거 짓돌파를 찾으세요", refused: true},
	}
	for _, tc := range tests {
		for _, field := range []string{"question", "hints"} {
			t.Run(tc.concept+"/"+tc.text+"/"+field, func(t *testing.T) {
				var question *string
				var hints []string
				if field == "question" {
					question = &tc.text
				} else {
					hints = []string{tc.text}
				}
				q := identifyQuiz(tc.concept, question, hints)
				_, err := (&Store{}).SaveQuizQuestion(t.Context(), q)
				if got := errors.Is(err, ErrInvalid); got != tc.refused {
					t.Errorf("SaveQuizQuestion error = %v, refused = %t; want %t", err, got, tc.refused)
				}
			})
		}
	}
}

func TestQuizItemInsertNamesTextColumnsOnlyWithText(t *testing.T) {
	plain := dbQuiz().Items[0]
	sql, args := quizItemInsert(1, 1, plain, "null")
	if sql != insertQuizItemSQL || strings.Contains(sql, "question,") || strings.Contains(sql, "hints") || len(args) != 9 {
		t.Errorf("an item without text: %d args, %s", len(args), sql)
	}
	for name, item := range map[string]QuizItem{
		"question": {Question: new("q")},
		"hints":    {Hints: []string{"h"}},
	} {
		sql, args := quizItemInsert(1, 1, item, "null")
		if !strings.Contains(sql, "explanation, question, hints)") || !strings.HasSuffix(sql, "$8::text, $10::text, $11::text[])") || len(args) != 11 {
			t.Errorf("%s: %d args, %s", name, len(args), sql)
		}
	}
}

func TestQuizItemTextIsShownBeforeTheReveal(t *testing.T) {
	q := dbQuiz()
	detail := QuizDetail{Question: QuizQuestionRow{ID: 1, CutoffAt: time.Now()}}
	for i, item := range q.Items[:2] {
		row := QuizItemRow{Seq: i + 1, Concept: item.Concept, LectureTags: item.LectureTags, Kind: item.Kind,
			AnswerKey: item.AnswerKey, Evidence: item.Evidence, Explanation: "secret"}
		if i == 0 {
			row.Question, row.Hints = "어디입니까?", []string{"하나", "둘", "셋"}
		}
		detail.Items = append(detail.Items, row)
	}
	items := func(detail QuizDetail) []map[string]json.RawMessage {
		raw, err := json.Marshal(detail.View())
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Items []map[string]json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		return out.Items
	}
	before := items(detail)
	for _, item := range before {
		for _, key := range []string{"answer_key", "evidence", "concept", "lecture_tags", "explanation"} {
			if _, ok := item[key]; ok {
				t.Errorf("unrevealed item holds %s", key)
			}
		}
	}
	at := time.Now()
	revealedDetail := detail
	revealedDetail.RevealedAt = &at
	for name, got := range map[string][]map[string]json.RawMessage{"before": before, "after": items(revealedDetail)} {
		if string(got[0]["question"]) != `"어디입니까?"` || string(got[0]["hints"]) != `["하나","둘","셋"]` {
			t.Errorf("%s the reveal: question %s, hints %s", name, got[0]["question"], got[0]["hints"])
		}
		for _, key := range []string{"question", "hints"} {
			if _, ok := got[1][key]; ok {
				t.Errorf("%s the reveal: an item without text has %s", name, key)
			}
		}
	}
}
