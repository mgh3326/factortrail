package board

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// numberDetail is a 1h question with two number items: one with a unit, one
// without, and a custom tolerance. The key values are markers until reveal.
func numberDetail() predictions.QuizDetail {
	evidence := json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(20) + `","price":"100","kind":"bar","label":"secret 근거"}]}`)
	item := func(seq int, field, value, tolerance, unit string) predictions.QuizItemRow {
		key := `{"field":"` + field + `","value":"` + value + `","tolerance_pct":"` + tolerance + `"`
		if unit != "" {
			key += `,"unit":"` + unit + `"`
		}
		key += `}`
		return predictions.QuizItemRow{Seq: seq, Concept: "risk_reward", Kind: predictions.QuizNumber,
			AnswerKey: json.RawMessage(key), Evidence: evidence, Explanation: "secret 숫자 설명"}
	}
	return predictions.QuizDetail{
		Question: predictions.QuizQuestionRow{ID: 9, Author: "secret-writer", Symbol: "UPBIT:BTCKRW", TF: "1h",
			CutoffAt: quizCutoff, OutcomeUntil: quizUntil, Mode: predictions.QuizResolved, Prompt: "문제 본문입니다"},
		Items: []predictions.QuizItemRow{
			item(1, "notional", "1000", "0.5", "USDT"),
			item(2, "r", "2.5", "2", ""),
		},
	}
}

func newNumberSheet(t *testing.T) *sheet {
	t.Helper()
	store := &sheetStore{detail: numberDetail()}
	h, err := New(&fixture{}, WithQuiz(store))
	if err != nil {
		t.Fatal(err)
	}
	return &sheet{t, store, h}
}

// TestQuizBoardNumberForm: a number item has an input with its unit, saves
// {field, value}, refuses bad decimals in Korean, and holds no key before reveal.
func TestQuizBoardNumberForm(t *testing.T) {
	s := newNumberSheet(t)
	page := s.page("/quiz/9")
	for _, want := range []string{
		`data-kind="number" data-seq="1"`, `data-kind="number" data-seq="2"`,
		"명목 금액 (USDT)", `<input type="text" name="value" inputmode="decimal" value="">`,
		"손익비(R) <input", `1번 · 숫자`, `2번 · 숫자`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("answer sheet lacks %q", want)
		}
	}
	_, main, _ := strings.Cut(page, "<main>")
	for _, secret := range []string{"1000", "2.5", "허용 오차", "secret"} {
		if strings.Contains(main, secret) {
			t.Errorf("unrevealed number sheet holds %q", secret)
		}
	}

	for form, stored := range map[string]string{
		"item=1&value=1,005": `{"field":"notional","value":"1005"}`,
		"item=2&value=2.56":  `{"field":"r","value":"2.56"}`,
	} {
		code, reply := s.save(form)
		if code != http.StatusOK || !reply.Saved || !strings.HasPrefix(reply.Message, "저장됨 ") {
			t.Fatalf("save %q = %d %+v", form, code, reply)
		}
		if row := s.stored(); string(row.Answer) != stored || row.AnsweredBy != predictions.AnsweredByOperator {
			t.Errorf("%q stored %s by %s", form, row.Answer, row.AnsweredBy)
		}
	}
	// The page shows the stored answer in the input.
	page = s.page("/quiz/9")
	if !strings.Contains(page, `name="value" inputmode="decimal" value="1005"`) {
		t.Errorf("sheet does not show the stored number: %s", page)
	}
	for _, form := range []string{"item=1&value=", "item=1&value=abc", "item=1&value=-1", "item=1&value=1e3"} {
		code, reply := s.save(form)
		if code != http.StatusBadRequest || reply.Saved || !strings.Contains(reply.Message, "숫자") {
			t.Errorf("save %q = %d %+v, want 400 with a Korean message", form, code, reply)
		}
	}
	if n := len(s.store.detail.Answers); n != 2 {
		t.Errorf("%d refused number answers were stored", n-2)
	}
}

// TestQuizBoardNumberReveal: after reveal the page shows the key, the stored
// answer and the difference, with the automatic grade.
func TestQuizBoardNumberReveal(t *testing.T) {
	s := newNumberSheet(t)
	for _, form := range []string{"item=1&value=1005", "item=2&value=2.56"} {
		if code, _ := s.save(form); code != http.StatusOK {
			t.Fatalf("%s refused", form)
		}
	}
	if w := s.do("POST", "/quiz/9/reveal", "", "https://board.example", &quizOperator); w.Code != http.StatusSeeOther {
		t.Fatalf("reveal = %d %s", w.Code, w.Body.String())
	}
	body := s.page("/quiz/9")
	items := strings.Split(body, `<div class="quiz-compare">`)
	if len(items) != 3 {
		t.Fatalf("revealed page has %d items: %s", len(items)-1, body)
	}
	for seq, wants := range map[int][]string{
		1: {"<dt>명목 금액</dt><dd>1,000 USDT</dd>", "<dt>허용 오차</dt><dd>0.5%</dd>",
			`<dl class="quiz-mine"><dt>명목 금액</dt><dd>1,005 USDT</dd><dt>차이</dt><dd>+5 (+0.5%)</dd></dl>`,
			"채점: 맞음", "숫자가 허용 오차 0.5% 안", "자동 채점"},
		2: {"<dt>R</dt><dd>2.5</dd>", "<dt>허용 오차</dt><dd>2%</dd>",
			`<dl class="quiz-mine"><dt>R</dt><dd>2.56</dd><dt>차이</dt><dd>+0.06 (+2.4%)</dd></dl>`,
			"채점: 틀림", "숫자가 허용 오차 2% 밖"},
	} {
		for _, want := range wants {
			if !strings.Contains(items[seq], want) {
				t.Errorf("item %d lacks %q: %s", seq, want, items[seq])
			}
		}
	}
}
