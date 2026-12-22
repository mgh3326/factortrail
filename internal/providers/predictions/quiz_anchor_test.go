package predictions

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// Synthetic data only: made-up prices and times.

// evidenceQuiz is one yes_no item whose evidence holds the anchors given.
func evidenceQuiz(anchors string) QuizQuestion {
	item := quizItem("fvg", QuizYesNo, `{"value":true}`)
	item.Evidence = json.RawMessage(`{"anchors":[` + anchors + `]}`)
	return testQuiz(item)
}

// anchorJSON is one anchor on a fixed bar with the other fields given.
func anchorJSON(fields string) string {
	return `{"bar_open_at":"2026-03-01T00:00:00Z"` + fields + `}`
}

func TestQuizEvidenceAnchorFields(t *testing.T) {
	longest := strings.Repeat("가", MaxQuizLabel)
	for name, fields := range map[string]string{
		"zone":                `,"price":"100","price_high":"105.5","kind":"zone","label":"상승 FVG 박스"`,
		"zone of one price":   `,"price":"100","price_high":"100.0","kind":"zone"`,
		"price_high, no kind": `,"price":"100","price_high":"101"`,
		"bar without a price": `,"kind":"bar","label":"기준 봉"`,
		"wick":                `,"price":"100","kind":"wick"`,
		"level":               `,"price":"100","kind":"level"`,
		"entry":               `,"price":"100","kind":"entry","label":"① 진입"`,
		"stop":                `,"price":"100","kind":"stop"`,
		"target":              `,"price":"100","kind":"target"`,
		"label alone":         `,"label":"` + longest + `"`,
	} {
		out, err := evidenceQuiz(anchorJSON(fields)).Normalized()
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		// Every field is stored as written.
		if want, got := `{"anchors":[`+anchorJSON(fields)+`]}`, string(out.Items[0].Evidence); got != want {
			t.Errorf("%s: evidence = %s, want %s", name, got, want)
		}
	}

	for name, tc := range map[string]struct{ fields, want string }{
		"price_high without price": {`,"price_high":"101"`, "price_high needs a price"},
		"price_high below price":   {`,"price":"100","price_high":"99.99"`, "must not be below its price"},
		"price_high zero":          {`,"price":"100","price_high":"0"`, "price_high must be a positive decimal string"},
		"price_high not a number":  {`,"price":"100","price_high":"high"`, "price_high must be a positive decimal string"},
		"unknown kind":             {`,"kind":"box"`, "kind must be one of bar, wick, level, zone, entry, stop, target"},
		"zone without price_high":  {`,"price":"100","kind":"zone"`, "kind zone needs price and price_high"},
		"zone without prices":      {`,"kind":"zone"`, "kind zone needs price and price_high"},
		"wick without price":       {`,"kind":"wick"`, "kind wick needs a price"},
		"level without price":      {`,"kind":"level"`, "kind level needs a price"},
		"entry without price":      {`,"kind":"entry"`, "kind entry needs a price"},
		"stop without price":       {`,"kind":"stop"`, "kind stop needs a price"},
		"target without price":     {`,"kind":"target"`, "kind target needs a price"},
		"label too long":           {`,"label":"` + longest + `가"`, "one line of at most 60 characters"},
		"label with newline":       {`,"label":"a\nb"`, "one line"},
		"label with return":        {`,"label":"a\rb"`, "one line"},
		"label with separator":     {`,"label":"a` + "\u2028" + `b"`, "one line"},
		"unknown field":            {`,"colour":"red"`, "evidence is {anchors:"},
	} {
		_, err := evidenceQuiz(anchorJSON(tc.fields)).Normalized()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}

	// The bar and price rules of every anchor still hold for evidence.
	for name, anchor := range map[string]string{
		"no bar":    `{"kind":"bar"}`,
		"bad price": anchorJSON(`,"price":"-1"`),
	} {
		if _, err := evidenceQuiz(anchor).Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	tooMany := strings.TrimSuffix(strings.Repeat(anchorJSON("")+",", MaxQuizAnchors+1), ",")
	if _, err := evidenceQuiz(tooMany).Normalized(); !errors.Is(err, ErrInvalid) {
		t.Errorf("%d anchors: err = %v", MaxQuizAnchors+1, err)
	}
}

func TestQuizEvidenceReadsBack(t *testing.T) {
	const old = `{"anchors":[{"bar_open_at":"2026-03-01T00:00:00Z","price":"100"},{"bar_open_at":"2026-03-01T01:00:00Z"}]}`
	const labelled = `{"anchors":[{"bar_open_at":"2026-03-01T00:00:00Z","price":"100","price_high":"105","kind":"zone","label":"오더블록"}]}`
	// An anchor without the new fields is stored as before.
	item := quizItem("fvg", QuizYesNo, `{"value":true}`)
	item.Evidence = json.RawMessage(old)
	out, err := testQuiz(item).Normalized()
	if err != nil || string(out.Items[0].Evidence) != old {
		t.Fatalf("evidence = %s, %v, want %s", out.Items[0].Evidence, err, old)
	}

	now := time.Now()
	for _, stored := range []string{old, labelled} {
		d := QuizDetail{Items: []QuizItemRow{{Seq: 1, Kind: QuizYesNo, Evidence: json.RawMessage(stored)}}}
		if got := d.View().Items[0].Evidence; got != nil {
			t.Errorf("evidence before the reveal = %s", got)
		}
		d.RevealedAt = &now
		if got := string(d.View().Items[0].Evidence); got != stored {
			t.Errorf("evidence after the reveal = %s, want %s", got, stored)
		}
	}
}

func TestIdentifyAnswerIgnoresEvidenceFields(t *testing.T) {
	key := normalizedKey(t, QuizResolved, QuizIdentify, identifyKeyJSON)
	plain := `{"concept":"order_block","anchors":[{"bar_open_at":"2026-03-01T10:00:00Z","price":"200"},{"bar_open_at":"2026-03-01T20:00:00Z"}]}`
	want, err := NormalizedQuizAnswer(QuizIdentify, key, json.RawMessage(plain))
	if err != nil || string(want) != plain {
		t.Fatalf("plain answer = %s, %v", want, err)
	}
	for name, fields := range map[string]string{
		"valid":   `,"price_high":"300","kind":"zone","label":"박스"`,
		"invalid": `,"price_high":1,"kind":"box","label":"a\nb"`,
	} {
		answer := strings.ReplaceAll(plain, `00Z"`, `00Z"`+fields)
		got, err := NormalizedQuizAnswer(QuizIdentify, key, json.RawMessage(answer))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s fields: answer = %s, %v, want %s", name, got, err, want)
			continue
		}
		if result, _, _ := GradeQuizAnswer(QuizIdentify, "1h", QuizResolved, key, got); result != ResultCorrect {
			t.Errorf("%s fields: grade = %s", name, result)
		}
	}
	// Any other field is refused as before.
	if _, err := NormalizedQuizAnswer(QuizIdentify, key, json.RawMessage(strings.ReplaceAll(plain, `00Z"`, `00Z","colour":"red"`))); !errors.Is(err, ErrInvalid) {
		t.Errorf("unknown field: err = %v", err)
	}
	// The fields belong to evidence: a key anchor does not take them.
	q := testQuiz(quizItem("order_block", QuizIdentify, strings.Replace(identifyKeyJSON, `"price":"200"`, `"price":"200","kind":"level"`, 1)))
	if _, err := q.Normalized(); !errors.Is(err, ErrInvalid) {
		t.Errorf("key anchor with kind: err = %v", err)
	}
}

// The bar, price and count rules hold wherever an anchor is read: evidence, an
// identify key and an identify answer.
func TestQuizAnchorRulesOnEveryPath(t *testing.T) {
	key := normalizedKey(t, QuizResolved, QuizIdentify, identifyKeyJSON)
	paths := map[string]func(anchors string) (json.RawMessage, error){
		"evidence": func(anchors string) (json.RawMessage, error) {
			out, err := evidenceQuiz(anchors).Normalized()
			if err != nil {
				return nil, err
			}
			return out.Items[0].Evidence, nil
		},
		"identify key": func(anchors string) (json.RawMessage, error) {
			out, err := testQuiz(quizItem("order_block", QuizIdentify, `{"concept":"order_block","anchors":[`+anchors+`]}`)).Normalized()
			if err != nil {
				return nil, err
			}
			return out.Items[0].AnswerKey, nil
		},
		"identify answer": func(anchors string) (json.RawMessage, error) {
			return NormalizedQuizAnswer(QuizIdentify, key, json.RawMessage(`{"concept":"order_block","anchors":[`+anchors+`]}`))
		},
	}
	for path, normalize := range paths {
		for name, tc := range map[string]struct{ anchors, want string }{
			"no bar_open_at":     {`{"price":"100"}`, "needs bar_open_at"},
			"fraction of second": {`{"bar_open_at":"2026-03-01T00:00:00.5Z"}`, "whole seconds"},
			"negative price":     {anchorJSON(`,"price":"-1"`), "price must be a positive decimal string"},
			"too many":           {strings.TrimSuffix(strings.Repeat(anchorJSON("")+",", MaxQuizAnchors+1), ","), "at most 20 anchors"},
		} {
			if _, err := normalize(tc.anchors); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("%s, %s: err = %v, want %q", path, name, err, tc.want)
			}
		}
		out, err := normalize(`{"bar_open_at":"2026-03-01T09:00:00+09:00"}`)
		if err != nil || !strings.Contains(string(out), `"2026-03-01T00:00:00Z"`) {
			t.Errorf("%s, zoned time = %s, %v", path, out, err)
		}
	}
}

// TestIdentifyKeyAnchorClosedBarOnAroundTheClockMarkets: on BINANCE and UPBIT
// an identify key anchor must be on a bar that has closed by cutoff_at; other
// exchanges keep the open-before-cutoff rule.
func TestIdentifyKeyAnchorClosedBarOnAroundTheClockMarkets(t *testing.T) {
	utc := time.UTC
	kst := time.FixedZone("KST", 9*3600)
	cases := []struct {
		name   string
		symbol string
		cutoff time.Time
		anchor string
		wantOK bool
	}{
		{"BINANCE open bar refused", "BINANCE:BTCUSDT", time.Date(2026, 3, 2, 10, 30, 0, 0, utc), "2026-03-02T10:00:00Z", false},
		{"BINANCE closed bar", "BINANCE:BTCUSDT", time.Date(2026, 3, 2, 10, 30, 0, 0, utc), "2026-03-02T09:00:00Z", true},
		{"BINANCE bar closes at cutoff", "BINANCE:BTCUSDT", time.Date(2026, 3, 2, 11, 0, 0, 0, utc), "2026-03-02T10:00:00Z", true},
		{"UPBIT open bar refused", "UPBIT:BTCKRW", time.Date(2026, 3, 2, 10, 30, 0, 0, utc), "2026-03-02T10:00:00Z", false},
		{"KRX session bar before cutoff", "KRX:005930", time.Date(2026, 3, 2, 15, 30, 0, 0, kst), "2026-03-02T15:00:00+09:00", true},
	}
	for _, tc := range cases {
		q := testQuiz(quizItem("order_block", QuizIdentify, `{"concept":"order_block","anchors":[{"bar_open_at":"`+tc.anchor+`"}]}`))
		q.Symbol, q.TF, q.CutoffAt = tc.symbol, "1h", tc.cutoff
		_, err := q.Normalized()
		if tc.wantOK && err != nil {
			t.Errorf("%s: accepted anchor refused: %v", tc.name, err)
		}
		if !tc.wantOK && (!errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "closed by cutoff_at")) {
			t.Errorf("%s: err = %v, want invalid saying the bar must have closed by cutoff_at", tc.name, err)
		}
	}
}
