package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/bracketplans"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// errUnknownStore is a store failure whose reason no tool may show.
var errUnknownStore = errors.New("connection detail that must not leak")

// unknownStore fails every call of every store interface with errUnknownStore.
// One value serves all the Options store fields, so the quiz comparison
// methods come with the quiz store, as they do in production.
type unknownStore struct{}

func (unknownStore) Insert(context.Context, predictions.Prediction) (predictions.Row, error) {
	return predictions.Row{}, errUnknownStore
}

func (unknownStore) List(context.Context, predictions.Filter) ([]predictions.Row, error) {
	return nil, errUnknownStore
}

func (unknownStore) InsertLine(context.Context, predictions.Line) (predictions.LineRow, error) {
	return predictions.LineRow{}, errUnknownStore
}

func (unknownStore) ListLines(context.Context, predictions.LineFilter) ([]predictions.LineRow, error) {
	return nil, errUnknownStore
}

func (unknownStore) RetireLine(context.Context, int64) (predictions.LineRow, error) {
	return predictions.LineRow{}, errUnknownStore
}

func (unknownStore) InsertPlan(context.Context, predictions.TradePlan) (predictions.PlanRow, error) {
	return predictions.PlanRow{}, errUnknownStore
}

func (unknownStore) ListPlans(context.Context, predictions.PlanFilter) ([]predictions.PlanRow, error) {
	return nil, errUnknownStore
}

func (unknownStore) ChangeQuizArchive(context.Context, predictions.QuizArchiveChange) ([]predictions.QuizArchiveResult, error) {
	return nil, errUnknownStore
}

func (unknownStore) SaveQuizQuestion(context.Context, predictions.QuizQuestion) (predictions.QuizDetail, error) {
	return predictions.QuizDetail{}, errUnknownStore
}

func (unknownStore) QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error) {
	return predictions.QuizDetail{}, errUnknownStore
}

func (unknownStore) ListQuizQuestions(context.Context, predictions.QuizFilter) ([]predictions.QuizSummary, error) {
	return nil, errUnknownStore
}

func (unknownStore) InsertQuizAnswer(context.Context, predictions.QuizAnswer) (predictions.QuizAnswerRow, error) {
	return predictions.QuizAnswerRow{}, errUnknownStore
}

func (unknownStore) RevealQuizQuestion(context.Context, int64) (predictions.QuizDetail, bool, error) {
	return predictions.QuizDetail{}, false, errUnknownStore
}

func (unknownStore) InsertQuizGrade(context.Context, predictions.QuizGrade) (predictions.QuizGradeRow, error) {
	return predictions.QuizGradeRow{}, errUnknownStore
}

func (unknownStore) RateQuizQuestion(context.Context, predictions.QuizRating) (int64, error) {
	return 0, errUnknownStore
}

func (unknownStore) CreateQuizRequest(context.Context, predictions.QuizRequestSpec) (predictions.QuizRequest, error) {
	return predictions.QuizRequest{}, errUnknownStore
}

func (unknownStore) ListQuizRequests(context.Context, int) ([]predictions.QuizRequest, error) {
	return nil, errUnknownStore
}

func (unknownStore) QuizWriterStats(context.Context, predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error) {
	return nil, errUnknownStore
}

func (unknownStore) RecordQuizSaveRefusal(context.Context, string, *int64) error {
	return errUnknownStore
}

func (unknownStore) ReadTradeJournalList(context.Context, string, bool, func([]predictions.TradeJournalEntry, []predictions.TradeJournalNonEntry) []int64) (map[int64]predictions.TradeJournalAssessment, error) {
	return nil, errUnknownStore
}

func (unknownStore) InsertTradeJournalAssessment(context.Context, predictions.TradeJournalAssessment) (predictions.TradeJournalAssessment, error) {
	return predictions.TradeJournalAssessment{}, errUnknownStore
}

func (unknownStore) InsertAssistantTopDownPractice(context.Context, predictions.TopDownPracticeRow, string) (predictions.TopDownRecord, error) {
	return predictions.TopDownRecord{}, errUnknownStore
}

func (unknownStore) ListTopDownRecords(context.Context, predictions.TopDownFilter) ([]predictions.TopDownRecord, error) {
	return nil, errUnknownStore
}

func (unknownStore) InsertTopDownReview(context.Context, string, predictions.TopDownReview) (predictions.TopDownReview, error) {
	return predictions.TopDownReview{}, errUnknownStore
}

func (unknownStore) LatestTopDownReviews(context.Context, []int64) (map[int64]predictions.TopDownReview, error) {
	return nil, errUnknownStore
}

func (unknownStore) SaveCriterion(context.Context, predictions.CriterionDraft) (predictions.CriterionVersion, error) {
	return predictions.CriterionVersion{}, errUnknownStore
}

func (unknownStore) GetCriterion(context.Context, string, int) (predictions.CriterionVersion, error) {
	return predictions.CriterionVersion{}, errUnknownStore
}

func (unknownStore) ListCriteria(context.Context) ([]predictions.CriterionVersion, error) {
	return nil, errUnknownStore
}

func (unknownStore) SetCriterionState(context.Context, string, string) (predictions.CriterionVersion, error) {
	return predictions.CriterionVersion{}, errUnknownStore
}

func (unknownStore) SaveBracketPlan(context.Context, string, int, bracketplans.Terms, string) (bracketplans.Review, error) {
	return bracketplans.Review{}, errUnknownStore
}

func (unknownStore) ApproveBracketPlan(context.Context, string, int, string, string, string) (bracketplans.Approval, error) {
	return bracketplans.Approval{}, errUnknownStore
}

func (unknownStore) CancelBracketPlan(context.Context, string, string) error {
	return errUnknownStore
}

func (unknownStore) ListBracketPlans(context.Context, string, time.Time) ([]bracketplans.Plan, error) {
	return nil, errUnknownStore
}

func (unknownStore) ListPositions(context.Context, predictions.PositionFilter) ([]predictions.PositionEventRow, error) {
	return nil, errUnknownStore
}

// unknownStoreServer serves every store as unknownStore, with an operator
// identity for the bracket tools and one operator address for the journal and
// top-down tools. klines serves the bars that the trade plan and top-down
// tools read before they reach the store.
func unknownStoreServer(t *testing.T, klines KlineReader) *retroServer {
	t.Helper()
	return unknownStoreServerAs(t, klines, auth.Identity{Email: "op@example.com"})
}

// unknownStoreServerAs is unknownStoreServer for one caller identity; a quiz
// writer identity is served the writer tool surface.
func unknownStoreServerAs(t *testing.T, klines KlineReader, id auth.Identity) *retroServer {
	t.Helper()
	store := unknownStore{}
	h, err := NewHandler(Options{
		Profile: "retro", Version: "test",
		Predictions: store, Lines: store, TradePlans: store, Quiz: store, Journal: store,
		TopDown: store, Criteria: store, BracketPlans: store, Positions: store,
		Klines: klines, Chart: structureChartSource{}, OperatorEmails: []string{"op@example.com"},
	})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(auth.WithIdentity(r.Context(), id))
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return &retroServer{mcp: srv, logs: &bytes.Buffer{}}
}

// listedReadOnly maps every listed tool to whether it carries the read-only hint.
func listedReadOnly(t *testing.T, s *retroServer) map[string]bool {
	t.Helper()
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatal(string(rpcErr))
	}
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, tl := range list.Tools {
		out[tl.Name] = tl.Annotations.ReadOnlyHint
	}
	return out
}

// writingTool is one tool without the read-only hint: the arguments that reach
// its store call, the read tool that shows the row it writes ("" when no read
// tool does), and the bars or clock its store call needs.
type writingTool struct {
	args     func() map[string]any
	readTool string
	klines   KlineReader
	setup    func(*testing.T)
}

// writingTools is every tool without the read-only hint that uses a store. A
// writing tool added later must be listed here, or the test below fails.
var writingTools = map[string]writingTool{
	"quiz_archive": {args: func() map[string]any {
		return map[string]any{"question_ids": []int64{1}, "action": "archived", "reason": "repeat", "actor": "writer-a"}
	}},
	"chart_prediction_record": {args: liveArgs, readTool: "chart_prediction_list"},
	"chart_line_save":         {args: trendArgs, readTool: "chart_line_list"},
	"chart_line_retire":       {args: func() map[string]any { return map[string]any{"id": 1} }, readTool: "chart_line_list"},
	"trade_plan_record":       {args: planArgs, readTool: "trade_plan_list", klines: planKlines()},
	"journal_assessment_save": {args: assessmentArgs, readTool: "journal_list"},
	"quiz_question_save": {args: func() map[string]any {
		args := syntheticQuizSave()
		args["author"] = "writer-a"
		return args
	}, readTool: "quiz_list"},
	"quiz_answer_record": {args: func() map[string]any {
		return answerArgs(2, map[string]any{"field": "neckline", "price": "1"})
	}, readTool: "quiz_get"},
	"quiz_reveal": {args: func() map[string]any { return map[string]any{"question_id": 1} }, readTool: "quiz_get"},
	"quiz_grade_record": {args: func() map[string]any {
		return map[string]any{"answer_id": 1, "grader": "claude", "result": "correct"}
	}, readTool: "quiz_get"},
	// No read tool shows a rating row: quiz_writer_stats only aggregates them.
	"quiz_question_rate": {args: func() map[string]any {
		return map[string]any{"question_id": 2, "rater": "assistant-a", "clarity": 4, "usefulness": 5, "key_correct": "partly", "difficulty": "hard"}
	}},
	"quiz_request_create": {args: func() map[string]any {
		return map[string]any{
			"market": "upbit", "concepts": []string{"fakeout"}, "count": 3, "deadline": "2099-04-04T00:00:00Z",
			"date_from": "2026-04-01T00:00:00Z", "date_to": "2026-04-02T00:00:00Z",
		}
	}, readTool: "quiz_request_list"},
	"chart_practice_topdown_record": {
		args: func() map[string]any {
			return topDownArgs(time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC))
		},
		readTool: "chart_practice_topdown_list",
		klines:   madeKlines{until: tdNow},
		setup:    fixTopDownClock,
	},
	"chart_practice_review": {args: func() map[string]any {
		return map[string]any{"practice_id": 1, "stop_reason": predictions.TopDownStopReasons[0], "lesson": "wait for the close"}
	}, readTool: "chart_practice_topdown_list"},
	"criterion_save":      {args: criterionArgs, readTool: "criterion_get"},
	"criterion_set_state": {args: func() map[string]any { return map[string]any{"key": "kr-fakeout", "state": "active"} }, readTool: "criterion_get"},
	"bracket_plan_create": {args: func() map[string]any {
		return map[string]any{
			"plan_id": "7a0bc181-5a55-40e6-b895-c4c32a868403", "account": "kis_live", "market": "kr", "venue": "KRX", "symbol": "005930",
			"side": "buy", "quantity": "3", "entry": map[string]any{"type": "limit", "trigger": "none", "price": "100"},
			"stop_price": "99", "target_price": "101", "valid_until": time.Now().Add(time.Hour).Format(time.RFC3339),
		}
	}, readTool: "bracket_plan_list"},
	"bracket_plan_approve": {args: func() map[string]any {
		return map[string]any{"plan_id": "7a0bc181-5a55-40e6-b895-c4c32a868403", "plan_version": 1, "plan_sha256": strings.Repeat("0", 64)}
	}, readTool: "bracket_plan_list"},
	"bracket_plan_cancel": {args: func() map[string]any {
		return map[string]any{"plan_id": "7a0bc181-5a55-40e6-b895-c4c32a868403"}
	}, readTool: "bracket_plan_list"},
}

// noStoreTools are tools without the read-only hint that use no store. Each
// names why. The test checks only the listed ones.
var noStoreTools = map[string]string{
	"latest_symbol": "reads the latest-price API, not a store; listed only when Options.Latest is set, which this test does not set",
}

// TestWritingToolsSayWhatMayHaveBeenSaved holds every tool without the
// read-only hint to the write sentence: with a store that fails for an unknown
// reason, the message names a registered read tool, or says not to retry blindly
// when none shows the row. A writing tool added without an entry fails here.
func TestWritingToolsSayWhatMayHaveBeenSaved(t *testing.T) {
	listed := listedReadOnly(t, unknownStoreServer(t, nil))
	for name, readOnly := range listed {
		if readOnly {
			continue
		}
		if _, ok := writingTools[name]; ok {
			continue
		}
		if _, ok := noStoreTools[name]; ok {
			continue
		}
		t.Errorf("%s is registered without the read-only hint and is in neither writingTools nor noStoreTools", name)
	}
	for name, w := range writingTools {
		readOnly, ok := listed[name]
		if !ok || readOnly {
			t.Errorf("%s is not listed as a writing tool", name)
			continue
		}
		if w.setup != nil {
			w.setup(t)
		}
		s := unknownStoreServer(t, w.klines)
		tr := s.call(t, name, w.args())
		text := tr.text()
		if !tr.IsError {
			t.Errorf("%s accepted the call with a failing store: %s", name, text)
			continue
		}
		if strings.Contains(text, "connection detail") {
			t.Errorf("%s leaked the store reason: %q", name, text)
		}
		if strings.HasPrefix(name, "bracket_") {
			// The bracket tools answer in Korean with no closed code.
			const note = "쓰기가 저장됐을 수 있습니다. 재시도 전에 bracket_plan_list로 확인하세요."
			if !strings.HasSuffix(text, note) {
				t.Errorf("%s message = %q, want it to end with %q", name, text, note)
			}
			continue
		}
		if !strings.HasPrefix(text, codeStoreUnavailable+" · ") {
			t.Errorf("%s lost its code: %q", name, text)
		}
		if w.readTool == "" {
			if want := "the write may have been saved; do not retry blindly"; !strings.HasSuffix(text, want) {
				t.Errorf("%s has no read tool but the message is %q, want it to end with %q", name, text, want)
			}
			continue
		}
		if readOnly, ok := listed[w.readTool]; !ok || !readOnly {
			t.Errorf("%s names %s, which is not a registered read tool", name, w.readTool)
		}
		if want := "the write may have been saved; check with " + w.readTool + " before retrying"; !strings.HasSuffix(text, want) {
			t.Errorf("%s message = %q, want it to end with %q", name, text, want)
		}
	}
}

// TestReadToolMessagesAreUnchanged holds the read tools to the messages they
// gave before the write sentence existed.
func TestReadToolMessagesAreUnchanged(t *testing.T) {
	s := unknownStoreServer(t, nil)
	for name, args := range map[string]map[string]any{
		"chart_prediction_list": {},
		"chart_line_list":       {},
		"trade_plan_list":       {},
		"journal_list":          {},
		"quiz_list":             {},
		"quiz_get":              {"question_id": 1},
		"criterion_list":        {},
		"bracket_plan_list":     {},
	} {
		want := map[string]string{
			"chart_prediction_list": "store_unavailable · the prediction store did not answer",
			"chart_line_list":       "store_unavailable · the line store did not answer",
			"trade_plan_list":       "store_unavailable · the prediction store did not answer",
			"journal_list":          "store_unavailable · the prediction store did not answer",
			"quiz_list":             "store_unavailable · the quiz store did not answer",
			"quiz_get":              "store_unavailable · the quiz store did not answer",
			"criterion_list":        "store_unavailable",
			"bracket_plan_list":     "브래킷 계획 요청을 처리하지 못했습니다.",
		}[name]
		if got := s.call(t, name, args).text(); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}

// TestRefusedQuizSaveNamesTheRefusalRecord holds the refusal record that a
// refused quiz_question_save writes to the no-read-tool wording: the refusal row
// may have landed, but no tool shows it (quiz_writer_stats only aggregates).
func TestRefusedQuizSaveNamesTheRefusalRecord(t *testing.T) {
	s := unknownStoreServer(t, nil)
	args := syntheticQuizSave()
	args["author"] = "writer-a"
	args["cutoff_at"] = "yesterday"
	tr := s.call(t, "quiz_question_save", args)
	want := "store_unavailable · the quiz store did not answer; the write may have been saved; do not retry blindly"
	if tr.text() != want {
		t.Errorf("refused save with a failing refusal record = %q, want %q", tr.text(), want)
	}
}

// TestQuizWriterSaveNamesNoReadTool holds the quiz writer surface to the
// no-read-tool wording: writers are served quiz_question_save without quiz_list,
// so a failed save must not tell them to check a tool they cannot call.
func TestQuizWriterSaveNamesNoReadTool(t *testing.T) {
	s := unknownStoreServerAs(t, nil, auth.Identity{QuizWriter: "writer-a"})
	listed := listedReadOnly(t, s)
	if _, ok := listed["quiz_list"]; ok {
		t.Fatal("the writer surface lists quiz_list")
	}
	if _, ok := listed["quiz_question_save"]; !ok {
		t.Fatal("the writer surface does not list quiz_question_save")
	}
	args := syntheticQuizSave()
	args["author"] = "writer-a"
	tr := s.call(t, "quiz_question_save", args)
	want := "store_unavailable · the quiz store did not answer; the write may have been saved; do not retry blindly"
	if tr.text() != want {
		t.Errorf("writer save with a failing store = %q, want %q", tr.text(), want)
	}
}
