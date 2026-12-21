package mcp

import (
	"context"
	"encoding/json"
	"errors"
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

// Count both SDK rejections and save validation errors at the call boundary.
func countQuizSaveRefusals(store quizComparisonStore) gmcp.Middleware {
	return func(next gmcp.MethodHandler) gmcp.MethodHandler {
		return func(ctx context.Context, method string, req gmcp.Request) (gmcp.Result, error) {
			call, ok := req.(*gmcp.CallToolRequest)
			if method != "tools/call" || !ok || call.Params == nil || call.Params.Name != "quiz_question_save" {
				return next(ctx, method, req)
			}
			result, err := next(ctx, method, req)
			out, ok := result.(*gmcp.CallToolResult)
			if err != nil || !ok || !out.IsError {
				return result, err
			}
			if len(out.Content) > 0 {
				if msg, ok := out.Content[0].(*gmcp.TextContent); ok {
					code, _, _ := strings.Cut(msg.Text, " · ")
					switch code {
					case codeNotConfigured, codeUpstream, codeStoreUnavailable:
						return result, err
					}
				}
			}
			identity, _ := auth.IdentityFrom(ctx)
			author := identity.QuizWriter
			var args struct {
				Author    json.RawMessage `json:"author"`
				RequestID json.RawMessage `json:"request_id"`
			}
			var requestID *int64
			if json.Unmarshal(call.Params.Arguments, &args) == nil {
				if author == "" {
					_ = json.Unmarshal(args.Author, &author)
				}
				if json.Unmarshal(args.RequestID, &requestID) != nil || (requestID != nil && *requestID < 1) {
					requestID = nil
				}
			}
			if strings.TrimSpace(author) == "" || len(author) > predictions.MaxAuthor {
				return result, err
			}
			if err := store.RecordQuizSaveRefusal(ctx, author, requestID); err != nil {
				var failed gmcp.CallToolResult
				failed.SetError(quizStoreError(err))
				return &failed, nil
			}
			return result, err
		}
	}
}

func checkQuizStoredBars(ctx context.Context, q predictions.QuizQuestion, retro Retro, chart chartapi.Source, klines KlineReader) error {
	sym, err := parseChartSymbol(q.Symbol)
	if err != nil {
		return err
	}
	step := predictions.QuizTimeframes[q.TF]
	sourceTF, sourceStep := q.TF, step
	if q.TF == "12h" {
		sourceTF, sourceStep = "4h", 4*time.Hour
	}
	var series chartapi.Series
	if chart != nil {
		series, err = chartapi.Route(sym.Exchange, sym.Ticker)
		if err != nil {
			return toolErr(codeUnsupportedSymbol, "the chart API does not store this series")
		}
	} else if (sym.Exchange == "UPBIT" && retro == nil) || (sym.Exchange != "UPBIT" && klines == nil) {
		return toolErr(codeNotConfigured, "a stored chart reader is required to verify quiz bars")
	}

	return q.CheckQuizBars(ctx, func(ctx context.Context, open time.Time) (predictions.QuizBar, error) {
		end := open.Add(step)
		if end.After(q.CutoffAt) || ((chart != nil || q.TF == "12h") && !open.Truncate(step).Equal(open)) {
			return predictions.QuizBar{}, nil
		}
		count := int(step / sourceStep)
		if chart != nil {
			bars, err := chartapi.Window(ctx, chart, series, sourceStep, open, end)
			if errors.Is(err, chartapi.ErrUnsupported) {
				return predictions.QuizBar{}, toolErr(codeUnsupportedSymbol, "the chart API does not store this series")
			}
			if err != nil {
				return predictions.QuizBar{}, toolErr(codeUpstream, "stored quiz bars could not be read")
			}
			return quizCitedChartRange(open, end, sourceStep, bars, true)
		}
		bars, err := storedQuizBars(ctx, retro, klines, sym, sourceTF, sourceStep, end, count)
		if err != nil {
			return predictions.QuizBar{}, err
		}
		return quizCitedRange(open, end, sourceStep, func(at time.Time) (string, string, bool) {
			bar, ok := bars[at]
			return bar.Low, bar.High, ok && !bar.Partial && bar.MissingReason == ""
		}), nil
	})
}

// storedQuizBars reads up to count closed bars of sourceStep that closed at or
// before cutoff from the readers chart_bars_until uses when no chart API is
// configured: the AT stored bars for UPBIT and the Binance public klines for
// BINANCE. Its caller has already checked that the symbol's reader is set.
func storedQuizBars(ctx context.Context, retro Retro, klines KlineReader, sym chartSymbol, sourceTF string, sourceStep time.Duration, cutoff time.Time, count int) (map[time.Time]chartBarOut, error) {
	if sym.Exchange == "UPBIT" {
		bars, _, incomplete, err := storedUpbitBars(ctx, retro, sym.ATSymbol, sourceTF, sourceStep, cutoff, count)
		if err != nil {
			return nil, err
		}
		if incomplete && missingRequiredUpbitOpens(bars, cutoff, sourceStep, count) {
			return nil, toolErr(codeUpstream, "stored quiz bars could not be read")
		}
		return bars, nil
	}
	rows, err := klines.ClosedUntil(ctx, sym.Ticker, sourceTF, cutoff, count)
	if err != nil {
		return nil, toolErr(codeUpstream, "stored quiz bars could not be read")
	}
	bars := make(map[time.Time]chartBarOut, len(rows))
	for _, k := range rows {
		open := k.Open.UTC()
		bars[open] = chartBarOut{OpenAt: open, CloseAt: k.Close.UTC(), Open: k.O, High: k.H, Low: k.L, Close: k.C, Volume: k.BaseVolume}
	}
	return bars, nil
}

// storedQuizBar is the stored bar of symbol and tf that opens at open, as its
// price range. It reads the same stored bars as checkQuizStoredBars: the chart
// API when one is configured, else the AT stored bars for UPBIT and the
// Binance public klines for BINANCE; 12h is cited from 4h bars. A symbol or
// series the stored readers do not serve, and a bar a configured reader does
// not hold, give an empty range; a reader that is not configured for the
// symbol's exchange and a failed read are errors.
func storedQuizBar(ctx context.Context, retro Retro, chart chartapi.Source, klines KlineReader, symbol, tf string, open time.Time) (predictions.QuizBar, error) {
	sym, err := parseChartSymbol(symbol)
	if err != nil {
		return predictions.QuizBar{}, nil
	}
	step := predictions.QuizTimeframes[tf]
	sourceTF, sourceStep := tf, step
	if tf == "12h" {
		sourceTF, sourceStep = "4h", 4*time.Hour
	}
	end := open.Add(step)
	if chart != nil {
		series, err := chartapi.Route(sym.Exchange, sym.Ticker)
		if err != nil {
			return predictions.QuizBar{}, nil
		}
		bars, err := chartapi.Window(ctx, chart, series, sourceStep, open, end)
		if errors.Is(err, chartapi.ErrUnsupported) {
			return predictions.QuizBar{}, nil
		}
		if err != nil {
			return predictions.QuizBar{}, toolErr(codeUpstream, "stored quiz bars could not be read")
		}
		return quizCitedChartRange(open, end, sourceStep, bars, false)
	}
	if (sym.Exchange == "UPBIT" && retro == nil) || (sym.Exchange != "UPBIT" && klines == nil) {
		return predictions.QuizBar{}, toolErr(codeNotConfigured, "the stored bar reader for "+sym.Exchange+" is not configured")
	}
	bars, err := storedQuizBars(ctx, retro, klines, sym, sourceTF, sourceStep, end, int(step/sourceStep))
	if err != nil {
		return predictions.QuizBar{}, err
	}
	return quizCitedRange(open, end, sourceStep, func(at time.Time) (string, string, bool) {
		bar, ok := bars[at]
		return bar.Low, bar.High, ok && !bar.Partial && bar.MissingReason == ""
	}), nil
}

func quizCitedChartRange(open, end time.Time, step time.Duration, answers map[time.Time]chartapi.Answer, strictIncomplete bool) (predictions.QuizBar, error) {
	var out predictions.QuizBar
	var low, high *big.Rat
	lowText, highText := "", ""
	for at := open; at.Before(end); at = at.Add(step) {
		answer, ok := answers[at]
		if !ok || answer.Err != nil {
			return predictions.QuizBar{}, toolErr(codeUpstream, "stored quiz bars could not be read")
		}
		if answer.Outcome == chartapi.Incomplete {
			if strictIncomplete {
				return predictions.QuizBar{}, toolErr(codeUpstream, "stored quiz bars could not be read")
			}
			return predictions.QuizBar{}, nil
		}
		if answer.Outcome != chartapi.Confirmed {
			return predictions.QuizBar{}, nil
		}
		lowText, highText = answer.Bar.Low, answer.Bar.High
		l, haveLow := new(big.Rat).SetString(lowText)
		h, haveHigh := new(big.Rat).SetString(highText)
		if !haveLow || !haveHigh || l.Cmp(h) > 0 {
			return predictions.QuizBar{}, nil
		}
		if low == nil || l.Cmp(low) < 0 {
			low, out.Low = l, lowText
		}
		if high == nil || h.Cmp(high) > 0 {
			high, out.High = h, highText
		}
	}
	return out, nil
}

func quizCitedRange(open, end time.Time, step time.Duration, lookup func(time.Time) (string, string, bool)) predictions.QuizBar {
	var out predictions.QuizBar
	var low, high *big.Rat
	for at := open; at.Before(end); at = at.Add(step) {
		lowText, highText, ok := lookup(at)
		l, haveLow := new(big.Rat).SetString(lowText)
		h, haveHigh := new(big.Rat).SetString(highText)
		if !ok || !haveLow || !haveHigh || l.Cmp(h) > 0 {
			return predictions.QuizBar{}
		}
		if low == nil || l.Cmp(low) < 0 {
			low, out.Low = l, lowText
		}
		if high == nil || h.Cmp(high) > 0 {
			high, out.High = h, highText
		}
	}
	return out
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
		in.Rater = strings.TrimSpace(in.Rater)
		switch key := strings.ToLower(in.Rater); {
		case key == predictions.GraderOperator:
			identity, _ := auth.IdentityFrom(ctx)
			if identity.Email == "" {
				return nil, quizCreatedID{}, toolErr(codeRejected, "an operator rating needs a verified operator email")
			}
			in.Rater = predictions.QuizOperatorRaterKey(identity.Email)
		case strings.HasPrefix(key, "operator"):
			return nil, quizCreatedID{}, toolErr(codeInvalidArgument, "operator rater names are reserved")
		}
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

func parseQuizInstant(value string) (time.Time, error) {
	at, err := time.Parse(time.RFC3339, value)
	if err == nil && !at.Equal(at.Truncate(time.Microsecond)) {
		return time.Time{}, errors.New("timestamp must be representable at microsecond precision")
	}
	return at, err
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
		from, e1 := parseQuizInstant(in.DateFrom)
		to, e2 := parseQuizInstant(in.DateTo)
		deadline, e3 := parseQuizInstant(in.Deadline)
		if e1 != nil || e2 != nil || e3 != nil {
			return nil, predictions.QuizRequest{}, toolErr(codeInvalidArgument, "date_from, date_to and deadline must be RFC3339 at microsecond precision")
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
		from, e1 := parseQuizInstant(in.From)
		to, e2 := parseQuizInstant(in.To)
		if e1 != nil || e2 != nil {
			return nil, output{}, toolErr(codeInvalidArgument, "from and to must be RFC3339 at microsecond precision")
		}
		rows, err := store.QuizWriterStats(ctx, predictions.QuizWriterFilter{From: from, To: to, RequestID: in.RequestID})
		if err != nil {
			return nil, output{}, quizStoreError(err)
		}
		return nil, output{Writers: rows}, nil
	})
}
