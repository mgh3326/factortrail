package predictions

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// Synthetic data only (hk 9334): made-up values on the quiz's own shapes.

func numberItem(key string) QuizItem {
	return quizItem("risk_reward", QuizNumber, key)
}

// TestNumberKeyValidation: the number key's field vocabulary, decimal value,
// tolerance range (above 0 to 5, default 0.5) and optional unit.
func TestNumberKeyValidation(t *testing.T) {
	for _, field := range QuizNumberFields {
		out, err := testQuiz(numberItem(`{"field":"` + field + `","value":"12.5"}`)).Normalized()
		if err != nil {
			t.Errorf("field %q refused: %v", field, err)
			continue
		}
		var k numberKey
		if err := json.Unmarshal(out.Items[0].AnswerKey, &k); err != nil {
			t.Fatal(err)
		}
		if k.Field != field || k.Value != "12.5" || k.TolerancePct != DefaultTolerancePct {
			t.Errorf("field %q key = %+v", field, k)
		}
	}

	good := map[string]numberKey{
		`{"field":"quantity","value":"0.01","unit":"BTC"}`:                   {Field: "quantity", Value: "0.01", TolerancePct: "0.5", Unit: "BTC"},
		`{"field":"r","value":"2.5","tolerance_pct":"2"}`:                    {Field: "r", Value: "2.5", TolerancePct: "2"},
		`{"field":"quantity","value":"1","tolerance_pct":""}`:                {Field: "quantity", Value: "1", TolerancePct: DefaultTolerancePct},
		`{"field":"planned_loss","value":"1234.56","tolerance_pct":5}`:       {Field: "planned_loss", Value: "1234.56", TolerancePct: "5"},
		`{"field":"avg_price","value":"0","tolerance_pct":0.01}`:             {Field: "avg_price", Value: "0", TolerancePct: "0.01"},
		`{"field":"notional","value":"1000","tolerance_pct":null,"unit":""}`: {Field: "notional", Value: "1000", TolerancePct: "0.5"},
	}
	for raw, want := range good {
		out, err := testQuiz(numberItem(raw)).Normalized()
		if err != nil {
			t.Errorf("key %s refused: %v", raw, err)
			continue
		}
		var k numberKey
		if err := json.Unmarshal(out.Items[0].AnswerKey, &k); err != nil {
			t.Fatal(err)
		}
		if k != want {
			t.Errorf("key %s stored as %+v, want %+v", raw, k, want)
		}
	}

	bad := map[string]string{
		"unknown field":          `{"field":"price","value":"1"}`,
		"missing field":          `{"value":"1"}`,
		"bad decimal word":       `{"field":"quantity","value":"abc"}`,
		"bad decimal exponent":   `{"field":"quantity","value":"1e3"}`,
		"bad decimal negative":   `{"field":"quantity","value":"-1"}`,
		"bad decimal empty":      `{"field":"quantity","value":""}`,
		"bad decimal comma":      `{"field":"quantity","value":"1,000"}`,
		"bad decimal lead dot":   `{"field":"quantity","value":".5"}`,
		"tolerance zero":         `{"field":"quantity","value":"1","tolerance_pct":0}`,
		"tolerance zero text":    `{"field":"quantity","value":"1","tolerance_pct":"0"}`,
		"tolerance invalid text": `{"field":"quantity","value":"1","tolerance_pct":"abc"}`,
		"tolerance negative":     `{"field":"quantity","value":"1","tolerance_pct":-0.1}`,
		"tolerance above 5":      `{"field":"quantity","value":"1","tolerance_pct":"5.01"}`,
		"tolerance number >5":    `{"field":"quantity","value":"1","tolerance_pct":6}`,
		"tolerance bool":         `{"field":"quantity","value":"1","tolerance_pct":true}`,
		"unknown key field":      `{"field":"quantity","value":"1","extra":1}`,
		"unit too long":          `{"field":"quantity","value":"1","unit":"` + strings.Repeat("단", MaxQuizUnit+1) + `"}`,
		"unit two lines":         `{"field":"quantity","value":"1","unit":"BTC\nETH"}`,
		"not an object":          `"quantity"`,
	}
	for name, raw := range bad {
		if _, err := testQuiz(numberItem(raw)).Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s (%s) accepted: %v", name, raw, err)
		}
	}
}

// TestNumberAnswerValidation: an answer is {field, value}, with the key's field
// and a decimal value; it never compares with the key.
func TestNumberAnswerValidation(t *testing.T) {
	key := normalizedKey(t, QuizResolved, QuizNumber, `{"field":"quantity","value":"0.01","unit":"BTC"}`)
	out, err := NormalizedQuizAnswer(QuizNumber, key, json.RawMessage(`{"field":"quantity","value":"0.0105"}`))
	var a numberAnswer
	if err != nil || json.Unmarshal(out, &a) != nil || a != (numberAnswer{Field: "quantity", Value: "0.0105"}) {
		t.Fatalf("answer = %s, %v", out, err)
	}
	for name, raw := range map[string]string{
		"other field":       `{"field":"notional","value":"0.01"}`,
		"missing field":     `{"value":"0.01"}`,
		"bad decimal word":  `{"field":"quantity","value":"abc"}`,
		"bad decimal exp":   `{"field":"quantity","value":"1e2"}`,
		"bad decimal sign":  `{"field":"quantity","value":"-1"}`,
		"bad decimal empty": `{"field":"quantity","value":""}`,
		"unknown field":     `{"field":"quantity","value":"1","unit":"BTC"}`,
	} {
		if _, err := NormalizedQuizAnswer(QuizNumber, key, json.RawMessage(raw)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s (%s) accepted: %v", name, raw, err)
		}
	}
	row := QuizItemRow{Seq: 1, Kind: QuizNumber, AnswerKey: key}
	if got := quizAsk(row); !slices.Equal(got.Fields, []string{"field", "value"}) || got.Field != "quantity" || got.Unit != "BTC" {
		t.Errorf("ask = %+v", got)
	}
}

// TestNumberGradingAtAndPastTolerance: correct when the field matches and the
// value is within tolerance_pct (relative), incorrect otherwise.
func TestNumberGradingAtAndPastTolerance(t *testing.T) {
	key := normalizedKey(t, QuizResolved, QuizNumber, `{"field":"r","value":"100"}`)
	custom := normalizedKey(t, QuizResolved, QuizNumber, `{"field":"r","value":"100","tolerance_pct":"2"}`)
	answer := func(field, value string) json.RawMessage {
		raw, err := json.Marshal(numberAnswer{Field: field, Value: value})
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	cases := []struct {
		name, key, field, value, want string
	}{
		{"exact", string(key), "r", "100", ResultCorrect},
		{"at default tolerance below", string(key), "r", "99.5", ResultCorrect},
		{"at default tolerance above", string(key), "r", "100.5", ResultCorrect},
		{"just past default tolerance above", string(key), "r", "100.51", ResultIncorrect},
		{"just past default tolerance below", string(key), "r", "99.49", ResultIncorrect},
		{"at own tolerance", string(custom), "r", "102", ResultCorrect},
		{"just past own tolerance", string(custom), "r", "102.01", ResultIncorrect},
		{"other field exact value", string(key), "quantity", "100", ResultIncorrect},
		{"other field within tolerance", string(custom), "quantity", "100", ResultIncorrect},
	}
	for _, c := range cases {
		result, reason, ok := GradeQuizAnswer(QuizNumber, "1h", QuizResolved, json.RawMessage(c.key), answer(c.field, c.value))
		if !ok || result != c.want || reason == "" {
			t.Errorf("%s: grade = %q %q %v, want %q", c.name, result, reason, ok, c.want)
		}
	}
}
