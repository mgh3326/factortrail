package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memQuiz is an in-memory QuizStore. It validates, grades and builds rows with
// the store's own functions; what only the database enforces is stated here
// (the database tests of the predictions package prove the database side).
type memQuiz struct {
	questions []*predictions.QuizDetail
	drillStep string
	filters   []predictions.QuizFilter
	grades    []predictions.QuizGrade
	answers   int64
	ticks     int
	failure   error
	firstHits map[int]predictions.QuizFirstHitDecision
}

func (m *memQuiz) now() time.Time {
	m.ticks++
	return time.Date(2026, 3, 10, 0, 0, m.ticks, 0, time.UTC)
}

func (m *memQuiz) SaveQuizQuestion(_ context.Context, q predictions.QuizQuestion) (predictions.QuizDetail, error) {
	if m.failure != nil {
		return predictions.QuizDetail{}, m.failure
	}
	q, err := q.Normalized()
	if err != nil {
		return predictions.QuizDetail{}, err
	}
	d := &predictions.QuizDetail{Question: predictions.QuizQuestionRow{
		ID: int64(len(m.questions) + 1), CreatedAt: m.now(), Author: q.Author, Symbol: q.Symbol, TF: q.TF,
		CutoffAt: q.CutoffAt, AnswerUntil: q.AnswerUntil, OutcomeUntil: q.OutcomeUntil, Mode: q.Mode, Prompt: q.Prompt,
		SourceRef: &q.SourceRef, RoundKey: &q.RoundKey,
	}}
	for i, item := range q.Items {
		d.Items = append(d.Items, predictions.QuizItemRow{Seq: i + 1, Concept: item.Concept, LectureTags: item.LectureTags,
			Kind: item.Kind, AnswerKey: item.AnswerKey, Evidence: item.Evidence, Explanation: item.Explanation, FirstHit: item.FirstHit, Focus: item.Focus,
			Hints: item.Hints})
		if item.Question != nil {
			d.Items[i].Question = *item.Question
		}
	}
	m.questions = append(m.questions, d)
	m.drillStep = q.DrillStep
	return *d, nil
}

func (m *memQuiz) find(id int64) (*predictions.QuizDetail, error) {
	if m.failure != nil {
		return nil, m.failure
	}
	if id < 1 || id > int64(len(m.questions)) {
		return nil, predictions.ErrQuizNotFound
	}
	return m.questions[id-1], nil
}

func (m *memQuiz) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	d, err := m.find(id)
	if err != nil {
		return predictions.QuizDetail{}, err
	}
	return *d, nil
}

func (m *memQuiz) ChangeQuizArchive(_ context.Context, c predictions.QuizArchiveChange) ([]predictions.QuizArchiveResult, error) {
	var rows []*predictions.QuizDetail
	for _, id := range c.QuestionIDs {
		d, err := m.find(id)
		if err != nil {
			return nil, &predictions.QuizArchiveRefusal{QuestionID: id, Cause: err}
		}
		rows = append(rows, d)
	}
	var results []predictions.QuizArchiveResult
	for _, d := range rows {
		result := predictions.QuizArchiveResult{QuestionID: d.Question.ID, Status: "unchanged"}
		if (d.Archive != nil) != (c.Action == predictions.QuizArchived) {
			result.Status = "written"
			d.Archive = nil
			if c.Action == predictions.QuizArchived {
				d.Archive = &predictions.QuizArchiveState{Reason: c.Reason}
			}
		}
		results = append(results, result)
	}
	return results, nil
}

func (m *memQuiz) ListQuizQuestions(_ context.Context, f predictions.QuizFilter) ([]predictions.QuizSummary, error) {
	if m.failure != nil {
		return nil, m.failure
	}
	m.filters = append(m.filters, f)
	out := []predictions.QuizSummary{}
	for _, d := range m.questions {
		if (d.Archive != nil) != f.Archived {
			continue
		}
		q := predictions.QuizSummary{ID: d.Question.ID, Prompt: d.Question.Prompt, AnswerUntil: d.Question.AnswerUntil, Archive: d.Archive, Status: d.Status(), ItemCount: len(d.Items)}
		for _, item := range d.Items {
			var levels predictions.QuizFirstHitLevels
			if len(item.FirstHit) > 0 && json.Unmarshal(item.FirstHit, &levels) == nil {
				levels.Seq = item.Seq
				q.FirstHitLevels = append(q.FirstHitLevels, levels)
			}
		}
		out = append(out, q)
	}
	return out, nil
}

func (m *memQuiz) InsertQuizAnswer(_ context.Context, a predictions.QuizAnswer) (predictions.QuizAnswerRow, error) {
	d, err := m.find(a.QuestionID)
	if err != nil {
		return predictions.QuizAnswerRow{}, err
	}
	if a.ItemSeq < 1 || a.ItemSeq > len(d.Items) {
		return predictions.QuizAnswerRow{}, predictions.ErrQuizNotFound
	}
	item := d.Items[a.ItemSeq-1]
	if err := a.Validate(item.Kind); err != nil {
		return predictions.QuizAnswerRow{}, err
	}
	answer, err := predictions.NormalizedQuizAnswer(item.Kind, item.AnswerKey, a.Answer)
	if err != nil {
		return predictions.QuizAnswerRow{}, err
	}
	m.answers++
	row := predictions.QuizAnswerRow{ID: m.answers, QuestionID: a.QuestionID, ItemSeq: a.ItemSeq, CreatedAt: m.now(),
		AnsweredBy: a.AnsweredBy, Answer: answer, Rationale: &a.Rationale, AfterReveal: d.RevealedAt != nil}
	if until := d.Question.AnswerUntil; until != nil {
		row.Late = new(row.CreatedAt.After(*until))
	}
	d.Answers = append(d.Answers, row)
	return row, nil
}

func (m *memQuiz) RevealQuizQuestion(_ context.Context, id int64) (predictions.QuizDetail, bool, error) {
	d, err := m.find(id)
	if err != nil {
		return predictions.QuizDetail{}, false, err
	}
	if d.RevealedAt != nil {
		return *d, false, nil
	}
	at := m.now()
	d.RevealedAt = &at
	for i := range d.Items {
		if decision, ok := m.firstHits[d.Items[i].Seq]; ok {
			decision := decision
			d.Items[i].FirstHitDecision = &decision
		}
	}
	for _, a := range d.Answers {
		item := d.Items[a.ItemSeq-1]
		if result, reason, ok := predictions.GradeQuizAnswer(item.Kind, d.Question.TF, d.Question.Mode, item.AnswerKey, a.Answer); ok {
			d.Grades = append(d.Grades, predictions.QuizGradeRow{ID: int64(len(d.Grades) + 1), QuestionID: id, ItemSeq: a.ItemSeq,
				AnswerID: a.ID, CreatedAt: m.now(), Grader: predictions.GraderAuto, Result: result, Reason: &reason})
		}
	}
	return *d, true, nil
}

func (m *memQuiz) InsertQuizGrade(_ context.Context, g predictions.QuizGrade) (predictions.QuizGradeRow, error) {
	if m.failure != nil {
		return predictions.QuizGradeRow{}, m.failure
	}
	if err := g.Validate(); err != nil {
		return predictions.QuizGradeRow{}, err
	}
	m.grades = append(m.grades, g)
	return predictions.QuizGradeRow{ID: 1, AnswerID: g.AnswerID, Grader: g.Grader, Result: g.Result}, nil
}

var quizToolNames = []string{"quiz_answer_record", "quiz_archive", "quiz_get", "quiz_grade_record", "quiz_list", "quiz_question_save", "quiz_reveal"}

func TestQuizToolsAreListedOnlyWithAQuizStore(t *testing.T) {
	without := toolNamesOf(t, predServer(t, Options{Predictions: &memStore{}}))
	for _, n := range without {
		if strings.HasPrefix(n, "quiz_") {
			t.Errorf("tool %s is listed without a quiz store", n)
		}
	}
	with := toolNamesOf(t, predServer(t, Options{Predictions: &memStore{}, Quiz: &memQuiz{}}))
	var added []string
	for _, n := range with {
		if !slices.Contains(without, n) {
			added = append(added, n)
		}
	}
	if !slices.Equal(added, quizToolNames) {
		t.Errorf("added tools = %v, want %v", added, quizToolNames)
	}
	s := predServer(t, Options{Predictions: &memStore{}})
	if _, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "quiz_get", "arguments": map[string]any{"question_id": 1}}); rpcErr == nil {
		t.Error("quiz_get was callable without a store")
	}
}

func quizSaveArgs() map[string]any {
	evidence := map[string]any{"anchors": []any{map[string]any{"bar_open_at": "2026-02-11T00:00:00Z", "price": "7111"}}}
	item := func(concept, kind string, key map[string]any) map[string]any {
		return map[string]any{"concept": concept, "kind": kind, "answer_key": key, "evidence": evidence,
			"explanation": "secretexplanation", "lecture_tags": []any{4321}}
	}
	return map[string]any{
		"author": "claude", "symbol": "UPBIT:BTCKRW", "tf": "4h", "mode": "resolved", "prompt": "q1",
		"cutoff_at": "2026-03-01T00:00:00Z", "outcome_until": "2026-03-05T00:00:00Z", "round_key": "r1", "source_ref": "secretsource",
		"items": []any{
			item("liquidity_sweep", "identify", map[string]any{"concept": "liquidity_sweep",
				"anchors": []any{map[string]any{"bar_open_at": "2026-02-12T00:00:00Z", "price": "7222"}}}),
			item("head_shoulders", "level", map[string]any{"field": "neckline", "price": "7333"}),
			item("support_resistance", "free", map[string]any{"text": "secretmodelanswer"}),
			item("channel", "outcome_guess", map[string]any{"direction": "down"}),
		},
	}
}

var quizSecretText = []string{
	"liquidity_sweep", "head_shoulders", "support_resistance", "2026-02-11", "2026-02-12", "7111", "7222", "7333",
	"secretexplanation", "secretmodelanswer", "secretsource", "4321", "answer_key", `\"evidence\"`, `"evidence"`,
}

// noSecret reports every answer-side marker in a tool reply, whether it came as
// structured content or as text.
func noSecret(t *testing.T, when string, tr toolResult) {
	t.Helper()
	if tr.IsError {
		t.Fatalf("%s: %s", when, tr.text())
	}
	all := string(tr.StructuredContent) + tr.text()
	for _, secret := range quizSecretText {
		if strings.Contains(all, secret) {
			t.Errorf("%s holds %q: %s", when, secret, all)
		}
	}
}

func answerArgs(item int, answer map[string]any) map[string]any {
	return map[string]any{"question_id": 1, "item_seq": item, "answered_by": "claude_for_operator", "answer": answer, "rationale": "why"}
}

var idArgs = map[string]any{"question_id": 1}

type quizViewOut struct {
	Status string `json:"status"`
	Items  []struct {
		Seq              int                               `json:"seq"`
		Concept          string                            `json:"concept"`
		Key              json.RawMessage                   `json:"answer_key"`
		FirstHitDecision *predictions.QuizFirstHitDecision `json:"first_hit_decision"`
		Answers          []struct {
			ID          int64  `json:"id"`
			AfterReveal bool   `json:"after_reveal"`
			Result      string `json:"result"`
			Grades      []struct {
				Grader string `json:"grader"`
				Result string `json:"result"`
				Reason string `json:"reason"`
			} `json:"grades"`
		} `json:"answers"`
	} `json:"items"`
}

func decode[T any](t *testing.T, tr toolResult) T {
	t.Helper()
	if tr.IsError {
		t.Fatalf("tool error: %s", tr.text())
	}
	var out T
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatalf("decode %s: %v", tr.StructuredContent, err)
	}
	return out
}

func TestQuizGetHidesTheKeyUntilReveal(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	noSecret(t, "quiz_question_save", s.call(t, "quiz_question_save", quizSaveArgs()))
	noSecret(t, "quiz_get before any answer", s.call(t, "quiz_get", idArgs))
	noSecret(t, "quiz_answer_record", s.call(t, "quiz_answer_record", answerArgs(2, map[string]any{"field": "neckline", "price": "1"})))
	noSecret(t, "quiz_get after an answer", s.call(t, "quiz_get", idArgs))
	noSecret(t, "quiz_list", s.call(t, "quiz_list", map[string]any{}))
	// A refused answer does not echo the key either.
	bad := s.call(t, "quiz_answer_record", answerArgs(2, map[string]any{"field": "stop", "price": "1"}))
	if !bad.IsError || !strings.HasPrefix(bad.text(), "invalid_argument · ") || strings.Contains(bad.text(), "7333") {
		t.Errorf("wrong field = %q", bad.text())
	}

	type revealOut struct {
		AlreadyRevealed bool        `json:"already_revealed"`
		Warnings        []string    `json:"warnings"`
		Question        quizViewOut `json:"question"`
	}
	tr := s.call(t, "quiz_reveal", idArgs)
	out := decode[revealOut](t, tr)
	if out.AlreadyRevealed || out.Question.Status != "revealed" {
		t.Errorf("reveal = %+v", out)
	}
	// The guess was never made: a warning, not a refusal.
	if len(out.Warnings) != 1 || !strings.Contains(out.Warnings[0], "4번 문항") {
		t.Errorf("warnings = %v", out.Warnings)
	}
	for _, want := range []string{"liquidity_sweep", "7222", "7333", "secretexplanation", "secretmodelanswer", "secretsource", "answer_key", "evidence"} {
		if !strings.Contains(string(tr.StructuredContent), want) {
			t.Errorf("the reveal lacks %q", want)
		}
	}
	grades := out.Question.Items[1].Answers[0].Grades
	if len(grades) != 1 || grades[0].Grader != "auto" || grades[0].Result != "incorrect" || grades[0].Reason == "" {
		t.Errorf("auto grade = %+v", grades)
	}
	after := decode[quizViewOut](t, s.call(t, "quiz_get", idArgs))
	if after.Status != "revealed" || after.Items[0].Concept != "liquidity_sweep" || len(after.Items[0].Key) == 0 {
		t.Errorf("quiz_get after the reveal = %+v", after)
	}
	if again := decode[revealOut](t, s.call(t, "quiz_reveal", idArgs)); !again.AlreadyRevealed {
		t.Error("a second reveal did not say already_revealed")
	}
}

func TestQuizAnswerAfterRevealIsUngraded(t *testing.T) {
	s := predServer(t, Options{Quiz: &memQuiz{}})
	s.call(t, "quiz_question_save", quizSaveArgs())
	right := map[string]any{"field": "neckline", "price": "7333"}
	s.call(t, "quiz_answer_record", answerArgs(2, right))
	s.call(t, "quiz_reveal", idArgs)
	row := decode[predictions.QuizAnswerRow](t, s.call(t, "quiz_answer_record", answerArgs(2, right)))
	if !row.AfterReveal {
		t.Errorf("late answer = %+v, want after_reveal", row)
	}
	answers := decode[quizViewOut](t, s.call(t, "quiz_get", idArgs)).Items[1].Answers
	if len(answers) != 2 || answers[0].Result != "correct" {
		t.Fatalf("answers = %+v", answers)
	}
	if answers[1].Result != "ungraded" || len(answers[1].Grades) != 0 || !answers[1].AfterReveal {
		t.Errorf("late answer = %+v, want ungraded with no grade", answers[1])
	}
}

func TestQuizGradeAndListPassThrough(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	row := decode[predictions.QuizGradeRow](t, s.call(t, "quiz_grade_record", map[string]any{"answer_id": 3, "grader": "claude", "result": "partial", "reason": "r"}))
	if row.AnswerID != 3 || len(store.grades) != 1 || store.grades[0] != (predictions.QuizGrade{AnswerID: 3, Grader: "claude", Result: "partial", Reason: "r"}) {
		t.Errorf("grade = %+v %+v", row, store.grades)
	}
	tr := s.call(t, "quiz_list", map[string]any{"round_key": "r1", "concept": "fvg", "lecture_tag": 7, "status": "answered", "limit": 5})
	if tr.IsError {
		t.Fatal(tr.text())
	}
	want := predictions.QuizFilter{RoundKey: "r1", Concept: "fvg", LectureTag: 7, Status: "answered", Limit: 5}
	if len(store.filters) != 1 || store.filters[0] != want {
		t.Errorf("filters = %+v, want %+v", store.filters, want)
	}
}

func TestQuizToolErrorsAreClosedCodes(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	missing := s.call(t, "quiz_get", map[string]any{"question_id": 9})
	if !missing.IsError || !strings.HasPrefix(missing.text(), "not_found · ") {
		t.Errorf("missing question = %q", missing.text())
	}
	args := quizSaveArgs()
	args["items"].([]any)[1].(map[string]any)["answer_key"] = map[string]any{"field": "nowhere", "price": "1"}
	if tr := s.call(t, "quiz_question_save", args); !tr.IsError || !strings.HasPrefix(tr.text(), "invalid_argument · item 2: ") {
		t.Errorf("bad key = %q", tr.text())
	}
	args = quizSaveArgs()
	args["cutoff_at"] = "yesterday"
	if tr := s.call(t, "quiz_question_save", args); !tr.IsError || !strings.HasPrefix(tr.text(), "invalid_argument · ") {
		t.Errorf("bad cutoff = %q", tr.text())
	}
	// Schema refusals: unknown arguments, a kind that does not exist, and
	// grader auto, which only the server writes.
	for name, call := range map[string]toolResult{
		"unknown argument": s.call(t, "quiz_get", map[string]any{"question_id": 1, "full": true}),
		"auto grader":      s.call(t, "quiz_grade_record", map[string]any{"answer_id": 1, "grader": "auto", "result": "correct"}),
	} {
		if !call.IsError {
			t.Errorf("%s was accepted: %s", name, call.StructuredContent)
		}
	}
	if len(store.questions) != 0 || len(store.grades) != 0 {
		t.Errorf("a refused call wrote: %d questions, %d grades", len(store.questions), len(store.grades))
	}

	for err, want := range map[error]string{
		&predictions.Rejected{Constraint: "quiz_grades_after_reveal"}: "rejected · after_reveal",
		&predictions.Rejected{Constraint: "quiz_grades_not_revealed"}: "rejected · not_revealed",
		&predictions.Rejected{Constraint: "quiz_questions_cutoff"}:    "rejected · cutoff",
		errors.New("connection detail that must not leak"):            "store_unavailable · the quiz store did not answer; the write may have been saved; check with quiz_get before retrying",
	} {
		store.failure = err
		tr := s.call(t, "quiz_grade_record", map[string]any{"answer_id": 1, "grader": "claude", "result": "correct"})
		if !tr.IsError || tr.text() != want {
			t.Errorf("%v = %q, want %q", err, tr.text(), want)
		}
	}
}

func TestQuizSaveDrillSteps(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatal(string(rpcErr))
	}
	var list struct {
		Tools []struct {
			Name, Description string
		}
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	saveTool := slices.IndexFunc(list.Tools, func(tool struct{ Name, Description string }) bool {
		return tool.Name == "quiz_question_save"
	})
	if saveTool < 0 {
		t.Fatal("missing quiz_question_save tool")
	}
	for _, text := range []string{"exactly one item", "drill_step=shape", "answer_key.field=stop", "answer_key.field=tp1"} {
		if !strings.Contains(list.Tools[saveTool].Description, text) {
			t.Errorf("quiz_question_save description is missing %q", text)
		}
	}
	for _, tc := range []struct {
		step, field string
	}{
		{step: "shape"},
		{step: "stop", field: "stop"},
		{step: "tp1", field: "tp1"},
	} {
		t.Run(tc.step, func(t *testing.T) {
			args := quizSaveArgs()
			args["drill_step"] = tc.step
			if tr := s.call(t, "quiz_question_save", args); !tr.IsError {
				t.Fatal("a drill step with multiple items was accepted")
			}
			items := args["items"].([]any)
			if tc.field == "" {
				args["items"] = items[:1]
			} else {
				args["items"] = items[1:2]
				items[1].(map[string]any)["concept"] = "liquidity_sweep"
			}
			if tc.field != "" {
				if tr := s.call(t, "quiz_question_save", args); !tr.IsError {
					t.Fatal("a drill step with a different level field was accepted")
				}
				items[1].(map[string]any)["answer_key"].(map[string]any)["field"] = tc.field
			}
			if tr := s.call(t, "quiz_question_save", args); tr.IsError {
				t.Fatalf("save drill step: %s", tr.text())
			}
			d := store.questions[len(store.questions)-1]
			if store.drillStep != tc.step || len(d.Items) != 1 {
				t.Errorf("saved step = %q, items = %d", store.drillStep, len(d.Items))
			}
		})
	}
}

func TestQuizSaveDrillRejectsConceptOutsideBoard(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	args := quizSaveArgs()
	items := args["items"].([]any)
	item := items[1].(map[string]any)
	item["concept"] = "diamond"
	item["answer_key"].(map[string]any)["field"] = "stop"
	args["items"] = items[1:2]
	args["drill_step"] = "stop"
	tr := s.call(t, "quiz_question_save", args)
	if !tr.IsError || !strings.Contains(tr.text(), "drill_step concept") || len(store.questions) != 0 {
		t.Fatalf("unsupported drill save = %q, saved %d questions", tr.text(), len(store.questions))
	}
}

func TestQuizAnswerUntil(t *testing.T) {
	store := &memQuiz{}
	s := predServer(t, Options{Quiz: store})
	args := quizSaveArgs()
	args["mode"] = "live"
	args["outcome_until"] = "2099-01-02T04:00:00Z"
	for _, tc := range []struct{ at, limit string }{
		{"2026-02-28T00:00:00Z", "cutoff_at"},
		{"2026-03-01T00:00:00Z", "cutoff_at"},
		{"2026-03-02T00:00:00Z", "저장 시각"},
		{"2099-01-02T13:00:01+09:00", "outcome_until"},
		{"2099-01-02T13:00:00", "answer_until"},
		{"2099-01-02T04:00:00.0000009Z", "outcome_until"},
	} {
		args["answer_until"] = tc.at
		got := s.call(t, "quiz_question_save", args)
		if !got.IsError || !strings.Contains(got.text(), tc.limit) || len(store.questions) != 0 {
			t.Errorf("%s: %s, saved %d", tc.at, got.text(), len(store.questions))
		}
	}
	args["answer_until"] = args["outcome_until"]
	noSecret(t, "save", s.call(t, "quiz_question_save", args))
	for name, in := range map[string]map[string]any{"quiz_get": idArgs, "quiz_list": {}} {
		got := s.call(t, name, in)
		noSecret(t, name, got)
		if !strings.Contains(string(got.StructuredContent), `"answer_until":"2099-01-02T04:00:00Z"`) {
			t.Errorf("%s: %s", name, got.text())
		}
	}
	record := func() predictions.QuizAnswerRow {
		return decode[predictions.QuizAnswerRow](t, s.call(t, "quiz_answer_record", answerArgs(2, map[string]any{"field": "neckline", "price": "1"})))
	}
	if a := record(); a.Late == nil || *a.Late {
		t.Fatalf("in time: %+v", a)
	}
	store.questions[0].Question.AnswerUntil = new(store.now())
	if a := record(); a.Late == nil || !*a.Late {
		t.Fatalf("late: %+v", a)
	}
	got := s.call(t, "quiz_get", idArgs)
	noSecret(t, "get", got)
	if !strings.Contains(string(got.StructuredContent), `"late":true`) {
		t.Fatal(got.text())
	}
	plain := predServer(t, Options{Quiz: &memQuiz{}})
	for _, tr := range []toolResult{plain.call(t, "quiz_question_save", quizSaveArgs()), plain.call(t, "quiz_answer_record", answerArgs(2, map[string]any{"field": "neckline", "price": "1"})), plain.call(t, "quiz_get", idArgs), plain.call(t, "quiz_list", map[string]any{})} {
		noSecret(t, "plain", tr)
		if strings.Contains(string(tr.StructuredContent), "answer_until") || strings.Contains(string(tr.StructuredContent), `"late"`) {
			t.Fatal(tr.text())
		}
	}
}
