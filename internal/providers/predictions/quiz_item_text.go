package predictions

import (
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// normalizeText validates the item's question and hints and trims their outer
// spaces. On an identify item neither may name the answer. Another kind's text
// is not checked for the answer: the author is responsible.
func (item *QuizItem) normalizeText() error {
	if item.Question != nil {
		question, err := item.textLine("question", *item.Question)
		if err != nil {
			return err
		}
		item.Question = &question
	}
	if item.Hints == nil {
		return nil
	}
	if len(item.Hints) == 0 || len(item.Hints) > MaxQuizHints {
		return invalid("hints takes 1 to %d entries", MaxQuizHints)
	}
	hints := make([]string, len(item.Hints))
	for i, hint := range item.Hints {
		var err error
		if hints[i], err = item.textLine("hints entry "+strconv.Itoa(i+1), hint); err != nil {
			return err
		}
	}
	item.Hints = hints
	return nil
}

// textLine is one sentence of the item, named field in a refusal.
func (item *QuizItem) textLine(field, text string) (string, error) {
	// Before trimming: a line break at either end is refused, not removed.
	if strings.ContainsAny(text, "\n\v\f\r\u0085\u2028\u2029") {
		return "", invalid("%s must be on one line", field)
	}
	// The database stores no NUL; refuse it here, where the field is known.
	if strings.ContainsRune(text, 0) {
		return "", invalid("%s must not hold a NUL character", field)
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return "", invalid("%s must not be blank", field)
	}
	if utf8.RuneCountInString(text) > MaxQuizItemLine {
		return "", invalid("%s is at most %d characters", field, MaxQuizItemLine)
	}
	if item.Kind == QuizIdentify {
		folded := foldSpaces(text)
		for _, name := range quizAnswerNames(item.Concept) {
			foldedName := foldSpaces(name)
			if utf8.RuneCountInString(foldedName) >= 3 && strings.Contains(folded, foldedName) ||
				utf8.RuneCountInString(foldedName) < 3 && shortNameInText(text, foldedName) {
				return "", invalid("%s must not name the answer of an identify item (its concept id or Korean name)", field)
			}
		}
	}
	return text, nil
}

func shortNameInText(text, name string) bool {
	if name == "" {
		return false
	}
	words := strings.Fields(text)
	for _, word := range words {
		if strings.Contains(foldSpaces(word), name) {
			return true
		}
	}
	for start := range words {
		joined := ""
		for end := start; end < len(words); end++ {
			joined += foldSpaces(words[end])
			if end > start && joined == name {
				return true
			}
			if utf8.RuneCountInString(joined) >= utf8.RuneCountInString(name) {
				break
			}
		}
	}
	return false
}

// foldSpaces is text without its spaces, in lower case.
func foldSpaces(text string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return unicode.ToLower(r)
	}, text)
}
