package mcp

import (
	"context"
	"encoding/json"
	"math/big"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type quizComparisonStore interface {
	RateQuizQuestion(context.Context, predictions.QuizRating) (int64, error)
	CreateQuizRequest(context.Context, predictions.QuizRequestSpec) (predictions.QuizRequest, error)
	ListQuizRequests(context.Context, int) ([]predictions.QuizRequest, error)
	QuizWriterStats(context.Context, predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error)
	RecordQuizSaveRefusal(context.Context, string, *int64) error
}

func quizWriterAuthor(ctx context.Context, supplied *string) (string, error) {
	identity, _ := auth.IdentityFrom(ctx)
	if writer := identity.QuizWriter; writer != "" {
		if supplied != nil && *supplied != writer {
			return writer, toolErr(codeRejected, "author does not match the verified writer")
		}
		return writer, nil
	}
	if supplied == nil || strings.TrimSpace(*supplied) == "" {
		return "", toolErr(codeInvalidArgument, "author is required")
	}
	return *supplied, nil
}

type quizSaveEnteredKey struct{}

// The SDK returns schema and decoding errors before entering the typed
// handler. That handler counts its own domain refusals.
func countQuizSchemaRefusals(store quizComparisonStore) gmcp.Middleware {
	return func(next gmcp.MethodHandler) gmcp.MethodHandler {
		return func(ctx context.Context, method string, req gmcp.Request) (gmcp.Result, error) {
			call, ok := req.(*gmcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil || call.Params.Name != "quiz_question_save" {
				return next(ctx, method, req)
			}
			entered := false
			result, err := next(context.WithValue(ctx, quizSaveEnteredKey{}, &entered), method, req)
			out, ok := result.(*gmcp.CallToolResult)
			if entered || err != nil || !ok || !out.IsError {
				return result, err
			}
			var args struct {
				Author    json.RawMessage `json:"author"`
				RequestID json.RawMessage `json:"request_id"`
			}
			if json.Unmarshal(call.Params.Arguments, &args) != nil && len(call.Params.Arguments) != 0 {
				return result, err
			}
			var supplied *string
			_ = json.Unmarshal(args.Author, &supplied)
			author, _ := quizWriterAuthor(ctx, supplied)
			if strings.TrimSpace(author) == "" || len(author) > predictions.MaxAuthor {
				return result, err
			}
			var requestID *int64
			if json.Unmarshal(args.RequestID, &requestID) != nil || (requestID != nil && *requestID < 1) {
				requestID = nil
			}
			if err := store.RecordQuizSaveRefusal(ctx, author, requestID); err != nil {
				return nil, quizStoreError(err)
			}
			return result, err
		}
	}
}

func checkQuizStoredBars(ctx context.Context, q predictions.QuizQuestion, retro Retro, chart chartapi.Source) error {
	sym, err := parseChartSymbol(q.Symbol)
	if err != nil {
		return err
	}
	step := predictions.QuizTimeframes[q.TF]
	var series chartapi.Series
	if chart != nil {
		series, err = chartapi.Route(sym.Exchange, sym.Ticker)
		if err != nil {
			return toolErr(codeUnsupportedSymbol, "the chart API does not store this series")
		}
	} else if sym.Exchange != "UPBIT" || retro == nil {
		return toolErr(codeNotConfigured, "a stored chart reader is required to verify quiz bars")
	}

	return q.CheckQuizBars(ctx, func(ctx context.Context, open time.Time) (predictions.QuizBar, error) {
		end := open.Add(step)
		if end.After(q.CutoffAt) || (q.TF == "12h" && !open.Truncate(step).Equal(open)) {
			return predictions.QuizBar{}, nil
		}
		if chart != nil {
			if !open.Truncate(step).Equal(open) {
				return predictions.QuizBar{}, nil
			}
			bars, err := chartapi.Window(ctx, chart, series, step, open, end)
			if err != nil {
				return predictions.QuizBar{}, toolErr(codeUpstream, "stored quiz bars could not be read")
			}
			if answer := bars[open]; answer.Outcome == chartapi.Confirmed {
				return predictions.QuizBar{Low: answer.Bar.Low, High: answer.Bar.High}, nil
			}
			return predictions.QuizBar{}, nil
		}
		_, rows, _, err := loadBarsUntil(ctx, retro, nil, nil, nil, sym, q.TF, step, end, 1)
		if err != nil {
			return predictions.QuizBar{}, err
		}
		if len(rows) == 1 && rows[0].OpenAt.Equal(open) && !rows[0].CloseAt.After(end) && !rows[0].Partial {
			return predictions.QuizBar{Low: rows[0].Low, High: rows[0].High}, nil
		}
		return predictions.QuizBar{}, nil
	})
}

// upbit12hBarsUntil folds complete UTC half-days from stored 4h bars.
func upbit12hBarsUntil(ctx context.Context, retro Retro, symbol string, cutoff time.Time, count int) ([]chartBarOut, int, error) {
	const step = 4 * time.Hour
	const span = 3 * step
	cutoff = cutoff.Truncate(span)
	// The 4h feed can skip missing candles. Check all three expected opens
	// explicitly before using a half-day.
	rows, _, err := upbitBarsUntil(ctx, retro, symbol, "4h", step, cutoff, 3*count)
	if err != nil {
		return nil, 0, err
	}
	bars := make([]chartBarOut, 0, count)
	skipped := 0
	if len(rows) == 0 {
		return bars, 0, nil
	}
	byOpen := make(map[time.Time]chartBarOut, len(rows))
	for _, row := range rows {
		byOpen[row.OpenAt] = row
	}
	for start := cutoff.Add(-time.Duration(count) * span); start.Before(cutoff); start = start.Add(span) {
		bar, ok := foldUpbit12h(byOpen, start)
		if !ok {
			skipped++
			continue
		}
		bars = append(bars, bar)
	}
	return bars, skipped, nil
}

func foldUpbit12h(byOpen map[time.Time]chartBarOut, start time.Time) (chartBarOut, bool) {
	const step = 4 * time.Hour
	var low, high *big.Rat
	out := chartBarOut{OpenAt: start, CloseAt: start.Add(3 * step)}
	volume := new(big.Rat)
	haveVolume := true
	volumeScale := 0
	for i := range 3 {
		row, ok := byOpen[start.Add(time.Duration(i)*step)]
		l, haveLow := new(big.Rat).SetString(row.Low)
		h, haveHigh := new(big.Rat).SetString(row.High)
		if !ok || row.Partial || !haveLow || !haveHigh || l.Cmp(h) > 0 {
			return chartBarOut{}, false
		}
		if i == 0 {
			out.Open = row.Open
		}
		out.Close = row.Close
		if low == nil || l.Cmp(low) < 0 {
			low, out.Low = l, row.Low
		}
		if high == nil || h.Cmp(high) > 0 {
			high, out.High = h, row.High
		}
		if v, ok := new(big.Rat).SetString(row.Volume); ok {
			volume.Add(volume, v)
			if _, fraction, ok := strings.Cut(row.Volume, "."); ok {
				volumeScale = max(volumeScale, len(fraction))
			}
		} else {
			haveVolume = false
		}
	}
	if haveVolume {
		out.Volume = volume.FloatString(volumeScale)
	}
	return out, true
}

func quizComparisonTools(store quizComparisonStore) []tool {
	return []tool{
		{"quiz_question_rate", func(s *gmcp.Server, _ Retro) { registerQuizRate(s, store) }},
		{"quiz_request_create", func(s *gmcp.Server, _ Retro) { registerQuizRequestCreate(s, store) }},
		{"quiz_request_list", func(s *gmcp.Server, _ Retro) { registerQuizRequestList(s, store) }},
		{"quiz_writer_stats", func(s *gmcp.Server, _ Retro) { registerQuizWriterStats(s, store) }},
	}
}

type quizCreatedID struct {
	ID int64 `json:"id"`
}

func registerQuizRate(s *gmcp.Server, store quizComparisonStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_question_rate", Description: "Append a quality rating after reveal. Only the latest rating per question and rater counts.",
		InputSchema: closedObject([]string{"question_id", "rater", "clarity", "key_correct", "usefulness", "difficulty"}, map[string]*jsonschema.Schema{
			"question_id": quizIDProp("Revealed question."),
			"rater":       textProp(predictions.MaxAuthor, "Operator or assistant name."),
			"clarity":     intProp("Clarity.", 1, 5),
			"key_correct": enumProp("Is the answer key correct?", "yes", "no", "partly"),
			"usefulness":  intProp("Usefulness.", 1, 5),
			"difficulty":  enumProp("Difficulty.", "easy", "right", "hard"),
			"note":        textProp(predictions.MaxQuizRatingNote, "Optional note."),
		}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in predictions.QuizRating) (*gmcp.CallToolResult, quizCreatedID, error) {
		id, err := store.RateQuizQuestion(ctx, in)
		if err != nil {
			return nil, quizCreatedID{}, quizStoreError(err)
		}
		return nil, quizCreatedID{ID: id}, nil
	})
}

type quizRequestIn struct {
	Concepts []string `json:"concepts"`
	Market   string   `json:"market"`
	DateFrom string   `json:"date_from"`
	DateTo   string   `json:"date_to"`
	Count    int      `json:"count"`
	Deadline string   `json:"deadline"`
}

func registerQuizRequestCreate(s *gmcp.Server, store quizComparisonStore) {
	no := false
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_request_create", Description: "Create a shared specification for quiz writers. Cutoff dates are start-inclusive and end-exclusive.",
		InputSchema: closedObject([]string{"concepts", "market", "date_from", "date_to", "count", "deadline"}, map[string]*jsonschema.Schema{
			"concepts":  {Type: "array", MinItems: intPtr(1), MaxItems: intPtr(predictions.MaxQuizItems), Items: conceptProp("Requested concept.")},
			"market":    enumProp("Market.", "binance", "upbit"),
			"date_from": rfc3339Prop("First allowed cutoff."),
			"date_to":   rfc3339Prop("Exclusive cutoff boundary."),
			"count":     intProp("Target question count per writer.", 1, predictions.MaxListLimit),
			"deadline":  rfc3339Prop("Submission deadline."),
		}),
		Annotations: &gmcp.ToolAnnotations{DestructiveHint: &no, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in quizRequestIn) (*gmcp.CallToolResult, predictions.QuizRequest, error) {
		from, e1 := time.Parse(time.RFC3339, in.DateFrom)
		to, e2 := time.Parse(time.RFC3339, in.DateTo)
		deadline, e3 := time.Parse(time.RFC3339, in.Deadline)
		if e1 != nil || e2 != nil || e3 != nil {
			return nil, predictions.QuizRequest{}, toolErr(codeInvalidArgument, "date_from, date_to and deadline must be RFC3339")
		}
		row, err := store.CreateQuizRequest(ctx, predictions.QuizRequestSpec{
			Concepts: in.Concepts, Market: in.Market, DateFrom: from, DateTo: to, Count: in.Count, Deadline: deadline,
		})
		if err != nil {
			return nil, row, quizStoreError(err)
		}
		return nil, row, nil
	})
}

func registerQuizRequestList(s *gmcp.Server, store quizComparisonStore) {
	no := false
	type input struct {
		Limit int `json:"limit,omitempty"`
	}
	type output struct {
		Requests []predictions.QuizRequest `json:"requests"`
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_request_list", Description: "List shared specifications, newest first.",
		InputSchema: closedObject(nil, map[string]*jsonschema.Schema{
			"limit": intProp("Maximum number of requests. Default 50.", 1, predictions.MaxListLimit),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in input) (*gmcp.CallToolResult, output, error) {
		rows, err := store.ListQuizRequests(ctx, in.Limit)
		if err != nil {
			return nil, output{}, quizStoreError(err)
		}
		return nil, output{Requests: rows}, nil
	})
}

func registerQuizWriterStats(s *gmcp.Server, store quizComparisonStore) {
	no := false
	type input struct {
		From      string `json:"from"`
		To        string `json:"to"`
		RequestID *int64 `json:"request_id,omitempty"`
	}
	type output struct {
		Writers []predictions.QuizWriterStats `json:"writers"`
	}
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "quiz_writer_stats", Description: "Compare revealed quiz questions and attributable refusals by save/refusal time in [from, to), optionally for one shared request.",
		InputSchema: closedObject([]string{"from", "to"}, map[string]*jsonschema.Schema{
			"from":       rfc3339Prop("Inclusive start."),
			"to":         rfc3339Prop("Exclusive end."),
			"request_id": quizIDProp("Shared request filter."),
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in input) (*gmcp.CallToolResult, output, error) {
		from, e1 := time.Parse(time.RFC3339, in.From)
		to, e2 := time.Parse(time.RFC3339, in.To)
		if e1 != nil || e2 != nil {
			return nil, output{}, toolErr(codeInvalidArgument, "from and to must be RFC3339")
		}
		rows, err := store.QuizWriterStats(ctx, predictions.QuizWriterFilter{From: from, To: to, RequestID: in.RequestID})
		if err != nil {
			return nil, output{}, quizStoreError(err)
		}
		return nil, output{Writers: rows}, nil
	})
}
