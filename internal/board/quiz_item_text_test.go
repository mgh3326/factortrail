package board

import (
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizWithText is quizAllKinds with a question and hints on item 2.
func quizWithText(question string, hints ...string) predictions.QuizDetail {
	d := quizAllKinds()
	d.Items[1].Question, d.Items[1].Hints = question, hints
	return d
}

// between is body from the first from to the next until.
func between(t *testing.T, body, from, until string) string {
	t.Helper()
	_, rest, ok := strings.Cut(body, from)
	if !ok {
		t.Fatalf("page lacks %q", from)
	}
	got, _, ok := strings.Cut(rest, until)
	if !ok {
		t.Fatalf("page lacks %q after %q", until, from)
	}
	return got
}

func TestQuizQuestionPageShowsTheItemsQuestionAndHints(t *testing.T) {
	const fixed = `<p class="quiz-line">손절 가격을 얼마로 정하시겠습니까?</p>`
	plain := quizPageBody(t, quizAllKinds(), nil)
	// The bytes of an item without either are those of before the two fields.
	if !strings.Contains(plain, fixed+"\n      \n      \n") || strings.Contains(plain, "quiz-hints") || strings.Contains(plain, "힌트") {
		t.Errorf("an item without text: %q", between(t, plain, `data-seq="2" autocomplete`, `</fieldset>`))
	}

	body := quizPageBody(t, quizWithText("어느 가격에서 생각이 틀립니까?", "첫째 힌트", "둘째 힌트", "셋째 힌트"), nil)
	item := between(t, body, `data-seq="2" autocomplete`, `</fieldset>`)
	want := `<p class="quiz-line">어느 가격에서 생각이 틀립니까?</p>
      <details class="quiz-hints">
    <summary>힌트 보기 (3개)</summary>
    <ol><li>첫째 힌트</li><li>둘째 힌트</li><li>셋째 힌트</li></ol>
  </details>`
	if !strings.Contains(item, want) || strings.Contains(item, "손절 가격을 얼마로") || strings.Count(body, `class="quiz-hints"`) != 1 {
		t.Errorf("item 2 = %q", item)
	}

	// Each works without the other.
	onlyQuestion := quizPageBody(t, quizWithText("질문만"), nil)
	if !strings.Contains(onlyQuestion, `<p class="quiz-line">질문만</p>`) || strings.Contains(onlyQuestion, "quiz-hints") {
		t.Error("a question without hints")
	}
	onlyHints := quizPageBody(t, quizWithText("", "힌트만"), nil)
	if !strings.Contains(onlyHints, fixed) || !strings.Contains(onlyHints, "힌트 보기 (1개)") {
		t.Error("hints without a question")
	}

	escaped := quizPageBody(t, quizWithText(`<img src=x onerror=alert(1)>`, `</li></ol></details><script>alert(2)</script>`), nil)
	if strings.Contains(escaped, "<img src=x") || strings.Contains(escaped, "<script>alert") ||
		!strings.Contains(escaped, "&lt;img src=x onerror=alert(1)&gt;") || !strings.Contains(escaped, "&lt;script&gt;alert(2)&lt;/script&gt;") {
		t.Error("the question or a hint is not escaped")
	}
}

func TestQuizRevealedPageShowsTheItemsQuestionAndHints(t *testing.T) {
	plain := quizPageBody(t, revealed(quizAllKinds()), nil)
	if strings.Contains(plain, "quiz-hints") || strings.Contains(plain, "quiz-item-question") {
		t.Error("items without text show a question or hints")
	}
	body := quizPageBody(t, revealed(quizWithText("<b>어느 가격</b>입니까?", "첫째 힌트", "<i>둘째</i>")), nil)
	section := func(body, seq string) string {
		return between(t, body, `aria-label="`+seq+`번 정답과 내 답"`, "</section>")
	}
	item := section(body, "2")
	want := `</div>
  <p class="quiz-item-question">&lt;b&gt;어느 가격&lt;/b&gt;입니까?</p>
  <details class="quiz-hints">
    <summary>힌트 보기 (2개)</summary>
    <ol><li>첫째 힌트</li><li>&lt;i&gt;둘째&lt;/i&gt;</li></ol>
  </details>
`
	if !strings.Contains(item, want) || strings.Count(body, `class="quiz-hints"`) != 1 || strings.Count(body, `class="quiz-item-question"`) != 1 {
		t.Errorf("item 2 = %q", item)
	}
	for _, seq := range []string{"1", "3", "4", "5", "6", "7"} {
		if section(body, seq) != section(plain, seq) {
			t.Errorf("item %s without text changed", seq)
		}
	}
}
