package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// QuizStore is the Factortrail-owned chart quiz (hk 9182). The quiz_ tools
// are listed only when Options.Quiz is set. Questions leave these tools only as
// QuizDetail.View, which holds no answer before the reveal.
type QuizStore interface {
	ChangeQuizArchive(context.Context, predictions.QuizArchiveChange) ([]predictions.QuizArchiveResult, error)
	SaveQuizQuestion(context.Context, predictions.QuizQuestion) (predictions.QuizDetail, error)
	QuizQuestionByID(context.Context, int64) (predictions.QuizDetail, error)
	ListQuizQuestions(context.Context, predictions.QuizFilter) ([]predictions.QuizSummary, error)
	InsertQuizAnswer(context.Context, predictions.QuizAnswer) (predictions.QuizAnswerRow, error)
	RevealQuizQuestion(context.Context, int64) (predictions.QuizDetail, bool, error)
	InsertQuizGrade(context.Context, predictions.QuizGrade) (predictions.QuizGradeRow, error)
}

func quizTools(store QuizStore, retro GetBarsReader, chart chartapi.Source, klines KlineReader, stored chartseries.Source) []tool {
	comparison, _ := store.(quizComparisonStore)
	tools := []tool{
		{"quiz_archive", func(s *gmcp.Server, _ Retro) { registerQuizArchive(s, store) }},
		{"quiz_question_save", func(s *gmcp.Server, _ Retro) {
			registerQuizQuestionSave(s, store, comparison, retro, chart, klines, stored)
		}},
		{"quiz_answer_record", func(s *gmcp.Server, _ Retro) { registerQuizAnswerRecord(s, store) }},
		{"quiz_reveal", func(s *gmcp.Server, _ Retro) { registerQuizReveal(s, store, retro, chart, klines) }},
		{"quiz_grade_record", func(s *gmcp.Server, _ Retro) { registerQuizGradeRecord(s, store) }},
		{"quiz_list", func(s *gmcp.Server, _ Retro) { registerQuizList(s, store) }},
		{"quiz_get", func(s *gmcp.Server, _ Retro) { registerQuizGet(s, store) }},
	}
	if comparison != nil {
		tools = append(tools, quizComparisonTools(comparison)...)
	}
	return tools
}

func quizStoreError(err error) error {
	var rejected *predictions.Rejected
	var refusal *predictions.QuizArchiveRefusal
	if errors.As(err, &refusal) {
		if errors.As(refusal.Cause, &rejected) {
			return toolErr(codeRejected, fmt.Sprintf("question_id %d: %s", refusal.QuestionID, rejected.Constraint))
		}
		return toolErr(codeNotFound, fmt.Sprintf("question_id %d: no such quiz question", refusal.QuestionID))
	}
	switch {
	case errors.As(err, &rejected):
		name := rejected.Constraint
		for _, prefix := range []string{"quiz_questions_", "quiz_items_", "quiz_answers_", "quiz_grades_", "quiz_author_corrections_"} {
			name = strings.TrimPrefix(name, prefix)
		}
		return toolErr(codeRejected, name)
	case errors.Is(err, predictions.ErrQuizNotFound):
		return toolErr(codeNotFound, "no such quiz question, item or answer")
	case errors.Is(err, predictions.ErrInvalid):
		return toolErr(codeInvalidArgument, strings.TrimPrefix(err.Error(), predictions.ErrInvalid.Error()+": "))
	default:
		return toolErr(codeStoreUnavailable, "the quiz store did not answer")
	}
}

type quizItemIn struct {
	Focus       *predictions.QuizFocus `json:"focus,omitempty"`
	Concept     string                 `json:"concept"`
	LectureTags []int32                `json:"lecture_tags,omitempty"`
	Kind        string                 `json:"kind"`
	AnswerKey   json.RawMessage        `json:"answer_key"`
	Evidence    json.RawMessage        `json:"evidence"`
	Explanation string                 `json:"explanation,omitempty"`
	FirstHit    json.RawMessage        `json:"first_hit,omitempty"`
	Question    *string                `json:"question,omitempty"`
	Hints       []string               `json:"hints,omitempty"`
}

type quizSaveIn struct {
	Replaces     *int64       `json:"replaces,omitempty"`
	Author       *string      `json:"author,omitempty"`
	RequestID    *int64       `json:"request_id,omitempty"`
	Symbol       string       `json:"symbol"`
	TF           string       `json:"tf"`
	CutoffAt     string       `json:"cutoff_at"`
	OutcomeUntil string       `json:"outcome_until"`
	AnswerUntil  *string      `json:"answer_until,omitempty"`
	Mode         string       `json:"mode"`
	Prompt       string       `json:"prompt"`
	SourceRef    string       `json:"source_ref,omitempty"`
	RoundKey     string       `json:"round_key,omitempty"`
	DrillStep    string       `json:"drill_step,omitempty"`
	Items        []quizItemIn `json:"items"`
}

const conceptPattern = `^[a-z][a-z0-9_]{1,40}$`

func conceptProp(desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", Pattern: conceptPattern, Description: desc}
}

func textProp(max int, desc string) *jsonschema.Schema {
	return &jsonschema.Schema{Type: "string", MaxLength: intPtr(max), Description: desc}
}

func quizIDProp(desc string) *jsonschema.Schema {
	min := 1.0
	return &jsonschema.Schema{Type: "integer", Minimum: &min, Description: desc}
}

const quizShapes = "answer_key by kind, and the answer the operator gives (prices and r are decimal strings, bar_open_at is RFC3339): " +
	"identify {concept, anchors:[{bar_open_at, price?}], tolerance_pct?}, concept equal to the item's and anchors on bars that have closed by cutoff_at on BINANCE and UPBIT, or bars that open before cutoff_at on other exchanges (stocks also require stored close_at <= cutoff_at), tolerance_pct a number from above 0 to 5 (default 0.5); answer {concept, anchors} with a rationale. Auto grade: correct when the concept matches and every key anchor has an answer anchor within 2 bars and, when the key anchor has a price, within tolerance_pct of it; partial when only the concept matches; else incorrect. " +
	"level {field, price, tolerance_pct?}, field entry, stop, target, invalidation, box_top, box_bottom, neckline, tp1 or tp2, tolerance_pct a number from above 0 to 5 (default 0.5; the legacy string \"0\" is exact); answer {field, price}; correct within tolerance. " +
	"number {field, value, tolerance_pct?, unit?}, field quantity, notional, exposure_pct, loss_pct, avg_price, planned_loss or r, value a decimal string, tolerance_pct a number from above 0 to 5 (default 0.5), unit an optional one-line label; answer {field, value} with the same field; auto grade correct when the field matches and the value is within tolerance_pct of the key's value, incorrect otherwise. " +
	"yes_no {value}; answer {value}. " +
	"choice {options:[text,...], correct:[index,...]}, indexes from 0; answer {correct}; exact. " +
	"plan {entry, stop, tp1, tp2?, r?, decision, tolerance_pct?:{entry?, stop?, tp1?, tp2?}}, decision enter, wait or pass, prices ordered as a long or a short; answer {entry, stop, tp1, tp2?, r?, decision}. Auto grade: incorrect when the decision differs; correct when every price of the key is within its tolerance and a stated r is within 0.1 of |tp1-entry|/|entry-stop| of the key's plan or of the answer's own; else partial. A key with r asks for it. " +
	"free {} or {text} (a model answer), for reasons for and against and the like; answer {text}; never auto-graded, only a claude grade. " +
	"outcome_guess {direction, first_hit?}, direction up, down or range, first_hit target, stop or none; answer the same shape, asked before the reveal. For stocks only direction is supported. On crypto an item may declare first_hit {entry, stop, target} (prices, ordered as a long or a short, stop first): then the answer's first_hit is asked, and the key holds no first_hit. At the reveal the stored bars of the window decide it: the entry fills first, then whichever of stop or target the bars reach first, a bar reaching both is stop, neither is none; a window with a missing bar leaves the part ungraded. Auto-graded for mode resolved only; for live leave direction out when it is not known yet and grade later with quiz_grade_record."

const quizLectureMap = "Concept to lecture numbers: liquidity_sweep 4; trendline 5,6; channel 5,6; " +
	"order_block 7,8; fvg 9,10; general chart patterns 11; cup_handle 12; diamond 13; " +
	"adam_eve/double 14; fakeout 15; trap 16; top-down 17; chart hygiene 18; risk_reward 19; stop and 1% risk 20; " +
	"position sizing 21; setup selection and journal 22; review and discipline 23."

func registerQuizQuestionSave(s *gmcp.Server, store QuizStore, comparison quizComparisonStore, retro GetBarsReader, chart chartapi.Source, klines KlineReader, stored chartseries.Source) {
	no := false
	anchor := closedObject([]string{"bar_open_at"}, map[string]*jsonschema.Schema{
		"bar_open_at": rfc3339Prop("Open time of the bar."),
		"price":       decimalProp("Price on that bar, where the price matters. For a zone, its bottom."),
		"price_high":  decimalProp("Top of a zone that starts at price: at least price, and refused without it."),
		"kind":        enumProp("What the spot is; give one on every anchor. zone needs price and price_high; level, entry, stop, target and wick need price.", predictions.QuizAnchorKinds...),
		"label":       textProp(predictions.MaxQuizLabel, "Short Korean name of the spot, shown to the operator; give one on every anchor. One line."),
	})
	firstHit := closedObject([]string{"entry", "stop", "target"}, map[string]*jsonschema.Schema{
		"entry":  decimalProp("Entry price: the position fills when a bar's range reaches it."),
		"stop":   decimalProp("Stop price."),
		"target": decimalProp("Target price."),
	})
	item := closedObject([]string{"concept", "kind", "answer_key", "evidence"}, map[string]*jsonschema.Schema{
		"concept": conceptProp("One technical-analysis concept, for example order_block, fvg, liquidity_sweep, trendline, channel, fakeout, diamond, adam_eve, cup_handle, head_shoulders, support_resistance or risk_reward. " + quizLectureMap),
		"lecture_tags": {Type: "array", MaxItems: intPtr(predictions.MaxQuizTags), Description: "Lecture numbers the item belongs to; may be empty. " + quizLectureMap,
			Items: intProp("Lecture number.", 1, predictions.MaxQuizLectureTag)},
		"kind":       enumProp("Item kind.", predictions.QuizKinds...),
		"answer_key": {Type: "object", Description: "The key, shaped by kind."},
		"evidence": closedObject([]string{"anchors"}, map[string]*jsonschema.Schema{
			"anchors": {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(predictions.MaxQuizAnchors), Items: anchor,
				Description: "Where on the chart the key is justified. Give every anchor a kind and a short Korean label; mark an order block or FVG box as kind zone, from price to price_high."},
		}),
		"explanation": textProp(predictions.MaxQuizText, "Why the key is right; shown after the reveal."),
		"first_hit":   firstHit,
		// No length bounds here: the save refuses a bad value itself, naming
		// the item and the field.
		"question": {Type: "string", Description: fmt.Sprintf("This item's question sentence, shown in place of the page's fixed line: 1 to %d characters on one line. Readable before the reveal, so it must not state the answer.", predictions.MaxQuizItemLine)},
		"hints": {Type: "array", Items: &jsonschema.Schema{Type: "string"},
			Description: fmt.Sprintf("1 to %d hints, each 1 to %d characters on one line. Readable before the reveal, so none may state the answer; the page shows them only when the reader asks. Leave the field out for none.", predictions.MaxQuizHints, predictions.MaxQuizItemLine)},
		"focus": closedObject([]string{"from", "until"}, map[string]*jsonschema.Schema{
			"from":  rfc3339Prop("Public chart window start (inclusive)."),
			"until": rfc3339Prop("Public chart window end (exclusive), up to cutoff_at for stocks or the last closed bar boundary for crypto."),
			"reference_prices": {Type: "array", MaxItems: intPtr(predictions.MaxQuizFocusPrices),
				Items: decimalProp("A positive reference price given to the operator as part of the question.")},
		}),
	})
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_question_save",
		Description: "Save one quiz question built from a real chart, with its items, in one transaction, and return it as the operator may see it. " +
			"To mark a basic concept drill step, save a separate question with exactly one item. Set drill_step=shape for an identify item, stop for a level item with answer_key.field=stop, or tp1 for a level item with answer_key.field=tp1. Use the same item concept for all three separate questions. Accepted drill concepts: " + strings.Join(predictions.QuizDrillConcepts(), ", ") + ". " +
			"Each item names one concept and the evidence for it; items are numbered from 1 in the order given (item_seq). The operator answers, then quiz_reveal shows the key. " +
			"Give every evidence anchor a kind (bar, wick, level, zone, entry, stop or target) and a short Korean label (at most 60 characters, one line), so each spot on the chart can be numbered and explained. Use kind zone, price to price_high, for an order block or FVG box. These fields belong to evidence anchors, not to identify key anchors. " +
			"Before the reveal the concept, lecture_tags, answer_key, evidence, explanation and source_ref are never returned, so the prompt or the item's question must say what every item other than identify asks; do not repeat this call's arguments to the operator. " +
			"An item may carry its own question and up to three hints. Both are readable before the reveal; neither may state the answer; hints are shown only when the reader asks. On an identify item a question or hint naming the item's concept id or its Korean name is refused; no other kind is checked, so that is the author's responsibility. With replaces, only what this save gives is stored: nothing is copied from the old question. " +
			"Keep the prompt short. Put each item's public time range and reference prices in focus instead of listing them in the prompt. Focus is shown before the reveal; never put answer locations or prices there. " +
			"cutoff_at ends the data the operator may see: read it with chart_bars_until(cutoff=cutoff_at); all cited bars must have closed by cutoff_at, which must not be in the future. outcome_until ends the window the key is judged on, at or after cutoff_at; for mode resolved it must not be in the future (read those bars to write the key). For 12h questions read chart_bars_until with tf=4h. Cite the 00:00 or 12:00 UTC open; it is verified from its three stored 4h bars. " +
			"For stocks use only 1d, cite the exact bar_open_at returned by chart_bars_until, and omit first_hit from both item and key. Stock focus.until can reach cutoff_at, with up to 1500 days of history. " +
			"Crypto cutoffs in the sealed test window are saved with sealed_window and a note. Rows are append-only. " + quizShapes,
		InputSchema: closedObject(
			[]string{"symbol", "tf", "cutoff_at", "outcome_until", "mode", "prompt", "items"},
			map[string]*jsonschema.Schema{
				"author":        {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxAuthor), Description: "Writer name, for example writer-a. Required unless supplied by the verified Access audience mapping."},
				"replaces":      quizIDProp("Archive this existing question in the same save, with the new question as its replacement."),
				"request_id":    quizIDProp("Shared request this question answers."),
				"symbol":        strProp("EXCHANGE:TICKER, UPBIT:BTCKRW, BINANCE:BTCUSDT, KRX:<6-character code>, NASDAQ:<symbol>, NYSE:<symbol> or AMEX:<symbol> (dot form, e.g. NYSE:BRK.B)."),
				"tf":            enumProp("Bar timeframe of the question. Stocks support 1d only.", "15m", "1h", "4h", "12h", "1d"),
				"cutoff_at":     rfc3339Prop("The data the operator may see ends here."),
				"answer_until":  rfc3339Prop("답 기한은 저장 시에만 지정하며 cutoff_at과 저장 시각보다 늦고 outcome_until 이하여야 합니다."),
				"outcome_until": rfc3339Prop("End of the window the key is judged on."),
				"mode":          enumProp("resolved: the outcome window is over. live: it is not.", predictions.QuizResolved, predictions.QuizLive),
				"prompt":        {Type: "string", MinLength: intPtr(1), MaxLength: intPtr(predictions.MaxQuizText), Description: "What the operator is asked."},
				"source_ref":    textProp(predictions.MaxSourceRef, "Where the question came from, for example a pattern event or practice record id."),
				"round_key":     textProp(predictions.MaxRoundKey, "Groups the questions of one session."),
				"drill_step":    enumProp("Optional basic drill step. Supply exactly one matching item.", predictions.QuizDrillShape, predictions.QuizDrillStop, predictions.QuizDrillTP1),
				"items":         {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(predictions.MaxQuizItems), Items: item, Description: "The items asked."},
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizSaveIn) (*gmcp.CallToolResult, any, error) {
		author, err := quizWriterAuthor(ctx, in.Author)
		if err != nil {
			return nil, nil, err
		}
		cutoff, err := time.Parse(time.RFC3339, in.CutoffAt)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "cutoff_at must be RFC3339")
		}
		until, err := time.Parse(time.RFC3339, in.OutcomeUntil)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "outcome_until must be RFC3339")
		}
		q := predictions.QuizQuestion{
			Author: author, Replaces: in.Replaces, RequestID: in.RequestID, Symbol: in.Symbol, TF: in.TF, CutoffAt: cutoff, OutcomeUntil: until,
			Mode: in.Mode, Prompt: in.Prompt, SourceRef: in.SourceRef, RoundKey: in.RoundKey, DrillStep: in.DrillStep,
		}
		if in.AnswerUntil != nil {
			deadline, err := time.Parse(time.RFC3339, *in.AnswerUntil)
			if err != nil {
				return nil, nil, toolErr(codeInvalidArgument, "answer_until은 시간대가 포함된 RFC 3339 시각이어야 합니다.")
			}
			q.AnswerUntil = &deadline
		}
		for _, item := range in.Items {
			q.Items = append(q.Items, predictions.QuizItem{
				Concept: item.Concept, LectureTags: item.LectureTags, Kind: item.Kind,
				AnswerKey: item.AnswerKey, Evidence: item.Evidence, Explanation: item.Explanation, FirstHit: item.FirstHit, Focus: item.Focus,
				Question: item.Question, Hints: item.Hints,
			})
		}
		if comparison != nil || predictions.IsQuizStock(q.Symbol) {
			sym, err := parseQuizSymbol(q.Symbol, q.TF)
			if err != nil {
				return nil, nil, err
			}
			// The check takes its own normalized copy. The store normalizes the
			// caller's question once, so a declaration written back into evidence
			// here would be refused a second time.
			checked, err := q.Normalized()
			if err != nil {
				return nil, nil, quizStoreError(err)
			}
			barCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			if err := checkQuizStoredBars(barCtx, checked, sym, retro, chart, klines, stored); err != nil {
				if errors.Is(err, predictions.ErrInvalid) {
					return nil, nil, quizStoreError(err)
				}
				return nil, nil, err
			}
		}
		detail, err := store.SaveQuizQuestion(ctx, q)
		if err != nil {
			return nil, nil, writeUnsaved(quizStoreError(err), quizSaveReadTool(ctx))
		}
		return nil, detail.View(), nil
	})
	if comparison != nil {
		s.AddReceivingMiddleware(countQuizSaveRefusals(comparison))
	}
}

type quizAnswerIn struct {
	QuestionID int64           `json:"question_id"`
	ItemSeq    int             `json:"item_seq"`
	AnsweredBy string          `json:"answered_by"`
	Answer     json.RawMessage `json:"answer"`
	Rationale  string          `json:"rationale,omitempty"`
}

func registerQuizAnswerRecord(s *gmcp.Server, store QuizStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_answer_record",
		Description: "Record the operator's answer to one item. answer has the shape quiz_get's ask.fields names for the item: identify {concept, anchors:[{bar_open_at, price?}]}, level {field, price}, number {field, value}, yes_no {value}, choice {correct:[index,...]}, plan {entry, stop, tp1, tp2?, r?, decision}, free {text}, outcome_guess {direction, first_hit?}. " +
			"rationale is the operator's reason, in their words; an identify answer needs one. An item may be answered again; every answer is kept and every one made before the reveal is graded. " +
			"서버 저장 시각이 answer_until을 넘으면 late=true로 표시하고 공개 때 채점하되 성적에서 제외합니다. 기한과 같은 시각은 late=false입니다. " +
			"An answer made after the reveal is kept with after_reveal true and never scored. The reply says nothing about whether the answer is right.",
		InputSchema: closedObject(
			[]string{"question_id", "item_seq", "answered_by", "answer"},
			map[string]*jsonschema.Schema{
				"question_id": quizIDProp("The question."),
				"item_seq":    intProp("The item's seq.", 1, predictions.MaxQuizItems),
				"answered_by": enumProp("operator, or claude_for_operator when claude records what the operator said.", predictions.AnsweredByOperator, predictions.AnsweredByClaudeForOperator),
				"answer":      {Type: "object", Description: "The answer, shaped by the item's kind."},
				"rationale":   textProp(predictions.MaxQuizText, "The operator's reason."),
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizAnswerIn) (*gmcp.CallToolResult, any, error) {
		row, err := store.InsertQuizAnswer(ctx, predictions.QuizAnswer{
			QuestionID: in.QuestionID, ItemSeq: in.ItemSeq, AnsweredBy: in.AnsweredBy, Answer: in.Answer, Rationale: in.Rationale,
		})
		if err != nil {
			return nil, nil, writeUnsaved(quizStoreError(err), "quiz_get")
		}
		return nil, row, nil
	})
}

type quizIDIn struct {
	QuestionID int64 `json:"question_id"`
}

func quizIDSchema() *jsonschema.Schema {
	return closedObject([]string{"question_id"}, map[string]*jsonschema.Schema{"question_id": quizIDProp("The question.")})
}

// QuizRevealStore writes a question's one reveal and its automatic grades.
type QuizRevealStore interface {
	RevealQuizQuestion(context.Context, int64) (predictions.QuizDetail, bool, error)
}

// RevealQuiz is the one reveal path: quiz_reveal and the board's reveal button
// both call it. The stored bars that decide first_hit parts come from the same
// readers as the save-time bar check, read within one bounded window.
func RevealQuiz(ctx context.Context, store QuizRevealStore, retro GetBarsReader, chart chartapi.Source, klines KlineReader, id int64) (predictions.QuizDetail, bool, error) {
	barCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	barCtx = predictions.WithBarLookup(barCtx, func(ctx context.Context, symbol, tf string, from, until time.Time) ([]predictions.QuizBar, error) {
		return storedQuizBarsRange(ctx, retro, chart, klines, symbol, tf, from, until)
	})
	return store.RevealQuizQuestion(barCtx, id)
}

type quizRevealOut struct {
	AlreadyRevealed bool                 `json:"already_revealed"`
	Warnings        []string             `json:"warnings"`
	Question        predictions.QuizView `json:"question"`
}

func registerQuizReveal(s *gmcp.Server, store QuizStore, retro GetBarsReader, chart chartapi.Source, klines KlineReader) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_reveal",
		Description: "Reveal one question, for good: write its reveal, grade every answer made before it and return the keys, evidence, explanations and grades. " +
			"Call it only when the operator has finished answering: a later answer is never scored. A missing outcome_guess answer is reported in warnings and does not stop the reveal. " +
			"Stock questions need no outcome bars for grading. Free items are not auto-graded, and rationale text never is: record a claude grade for them with quiz_grade_record. Calling it again changes nothing.",
		InputSchema: quizIDSchema(),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizIDIn) (*gmcp.CallToolResult, any, error) {
		detail, revealedNow, err := RevealQuiz(ctx, store, retro, chart, klines, in.QuestionID)
		if err != nil {
			var missing *predictions.MissingQuizBarReaderError
			if errors.As(err, &missing) {
				return nil, nil, toolErr(codeNotConfigured, missing.Error())
			}
			return nil, nil, writeUnsaved(quizStoreError(err), "quiz_get")
		}
		out := quizRevealOut{AlreadyRevealed: !revealedNow, Warnings: []string{}, Question: detail.View()}
		for _, seq := range detail.UnguessedOutcomes() {
			out.Warnings = append(out.Warnings, fmt.Sprintf("%d번 문항(outcome_guess)에는 공개 전에 받은 예상이 없습니다", seq))
		}
		return nil, out, nil
	})
}

type quizGradeIn struct {
	AnswerID int64  `json:"answer_id"`
	Grader   string `json:"grader"`
	Result   string `json:"result"`
	Reason   string `json:"reason,omitempty"`
}

func registerQuizGradeRecord(s *gmcp.Server, store QuizStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_grade_record",
		Description: "Add a grade to one answer of a revealed question, for example claude's judgement of the rationale or of a free item. " +
			"Grades are never edited: the latest one of an answer is current, over the automatic one. " +
			"Refused before the reveal, for an answer made after it (except ungraded), and on a free item for any grader but claude.",
		InputSchema: closedObject(
			[]string{"answer_id", "grader", "result"},
			map[string]*jsonschema.Schema{
				"answer_id": quizIDProp("The answer's id."),
				"grader":    enumProp("Who judged.", predictions.GraderClaude, predictions.GraderOperator),
				"result":    enumProp("The grade.", predictions.ResultCorrect, predictions.ResultPartial, predictions.ResultIncorrect, predictions.ResultUngraded),
				"reason":    textProp(predictions.MaxQuizText, "Why, in Korean: the operator reads it."),
			}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizGradeIn) (*gmcp.CallToolResult, any, error) {
		row, err := store.InsertQuizGrade(ctx, predictions.QuizGrade{AnswerID: in.AnswerID, Grader: in.Grader, Result: in.Result, Reason: in.Reason})
		if err != nil {
			return nil, nil, writeUnsaved(quizStoreError(err), "quiz_get")
		}
		return nil, row, nil
	})
}

type quizListIn struct {
	Archived   bool   `json:"archived,omitempty"`
	RoundKey   string `json:"round_key,omitempty"`
	Concept    string `json:"concept,omitempty"`
	LectureTag *int   `json:"lecture_tag,omitempty"`
	Status     string `json:"status,omitempty"`
	Limit      *int   `json:"limit,omitempty"`
}

type quizListOut struct {
	Count     int                       `json:"count"`
	Questions []predictions.QuizSummary `json:"questions"`
}

func registerQuizList(s *gmcp.Server, store QuizStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_list",
		Description: "List quiz questions, newest first, with their status (open, answered, revealed) and item counts; the items themselves come from quiz_get. " +
			"status answered means answered and not revealed yet. concept and lecture_tag match questions with such an item, revealed or not, so the filter itself tells what an unrevealed question holds: do not tell the operator which filter found it.",
		InputSchema: closedObject(nil, map[string]*jsonschema.Schema{
			"archived":    {Type: "boolean", Description: "True lists archived questions only. Default false lists active questions only."},
			"round_key":   textProp(predictions.MaxRoundKey, "Revealed questions of one session."),
			"concept":     conceptProp("Questions with an item of this concept."),
			"lecture_tag": intProp("Questions with an item of this lecture number.", 1, predictions.MaxQuizLectureTag),
			"status":      enumProp("Status filter.", predictions.QuizAnswered, predictions.QuizRevealed),
			"limit":       intProp("Questions to return, 1 to 200. Default 50.", 1, predictions.MaxListLimit),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizListIn) (*gmcp.CallToolResult, any, error) {
		f := predictions.QuizFilter{Archived: in.Archived, RoundKey: in.RoundKey, Concept: in.Concept, Status: in.Status}
		if in.LectureTag != nil {
			f.LectureTag = *in.LectureTag
		}
		if in.Limit != nil {
			f.Limit = *in.Limit
		}
		list := store.ListQuizQuestions
		if blind, ok := store.(interface {
			ListBlindQuizQuestions(context.Context, predictions.QuizFilter) ([]predictions.QuizSummary, error)
		}); ok {
			list = blind.ListBlindQuizQuestions
		}
		questions, err := list(ctx, f)
		if err != nil {
			return nil, nil, quizStoreError(err)
		}
		for i := range questions {
			questions[i] = questions[i].Blind()
		}
		return nil, quizListOut{Count: len(questions), Questions: questions}, nil
	})
}

func registerQuizGet(s *gmcp.Server, store QuizStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_get",
		Description: "One quiz question with its items and recorded answers. Before the reveal an item shows its seq, kind, ask (what an answer holds) and, when saved, its focus, question and hints: no concept, lecture_tags, answer_key, evidence or explanation, and no source_ref. " +
			"After quiz_reveal it shows everything, with each answer's grades and current result.",
		InputSchema: quizIDSchema(),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizIDIn) (*gmcp.CallToolResult, any, error) {
		detail, err := store.QuizQuestionByID(ctx, in.QuestionID)
		if err != nil {
			return nil, nil, quizStoreError(err)
		}
		return nil, detail.View(), nil
	})
}
