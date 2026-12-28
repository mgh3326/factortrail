package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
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
				// The refused save wrote nothing; the refusal record is the write that may have
				// landed. No tool shows that row: quiz_writer_stats only aggregates refusals.
				var failed gmcp.CallToolResult
				failed.SetError(writeUnsaved(quizStoreError(err), ""))
				return &failed, nil
			}
			return result, err
		}
	}
}

// quizSaveReadTool is the read tool a failed quiz_question_save names. The
// writer surface (writerSrv) lists no read tool that shows the questions it
// saved, so a quiz writer gets "" and the no-read-tool wording.
func quizSaveReadTool(ctx context.Context) string {
	if id, _ := auth.IdentityFrom(ctx); id.QuizWriter != "" {
		return ""
	}
	return "quiz_list"
}

func parseQuizSymbol(symbol, tf string) (chartSymbol, error) {
	if !predictions.IsQuizStock(symbol) {
		return parseChartSymbol(symbol)
	}
	sym, err := parseChartUntilSymbol(symbol)
	if err != nil {
		return chartSymbol{}, toolErr(codeUnsupportedSymbol, "주식은 KRX 6자리 코드 또는 NASDAQ, NYSE, AMEX 종목 코드(예: NYSE:BRK.B)를 사용하세요.")
	}
	if tf != "1d" {
		return chartSymbol{}, toolErr(codeUnsupportedSymbol, "주식 퀴즈는 1d만 지원합니다.")
	}
	return sym, nil
}

func checkQuizStoredBars(ctx context.Context, q predictions.QuizQuestion, sym chartSymbol, retro GetBarsReader, chart chartapi.Source, klines KlineReader, stored chartseries.Source) error {
	if market, venue := stockRoute(sym.Exchange); market != "" {
		return q.CheckQuizBars(ctx, func(ctx context.Context, open time.Time) (predictions.QuizBar, error) {
			// Budget one daily bar per calendar day. Only stored timestamps
			// determine whether the cited bar exists and has closed.
			count := max(1, int(q.CutoffAt.Sub(open)/(24*time.Hour))+1)
			bars, _, err := storedBarsUntil(ctx, stored, sym, market, venue, q.TF, open, q.CutoffAt, count)
			if err != nil && !errors.Is(err, errNoStoredBars) {
				return predictions.QuizBar{}, err
			}
			for _, b := range bars {
				if b.OpenAt.Equal(open) {
					return predictions.QuizBar{Low: b.Low, High: b.High}, nil
				}
			}
			return predictions.QuizBar{}, nil
		})
	}
	step := predictions.QuizTimeframes[q.TF]
	if chart != nil {
		if _, err := chartapi.Route(sym.Exchange, sym.Ticker); err != nil {
			return toolErr(codeUnsupportedSymbol, "the chart API does not store this series")
		}
	} else if !quizReaderSet(sym, retro, klines) {
		return toolErr(codeNotConfigured, "a stored chart reader is required to verify quiz bars")
	}

	return q.CheckQuizBars(ctx, func(ctx context.Context, open time.Time) (predictions.QuizBar, error) {
		if open.Add(step).After(q.CutoffAt) || ((chart != nil || q.TF == "12h") && !open.Truncate(step).Equal(open)) {
			return predictions.QuizBar{}, nil
		}
		bar, err := storedQuizBar(ctx, retro, chart, klines, q.Symbol, q.TF, open)
		if errors.Is(err, chartapi.ErrUnsupported) {
			return predictions.QuizBar{}, toolErr(codeUnsupportedSymbol, "the chart API does not store this series")
		}
		return bar, err
	})
}

// quizReaderSet says whether the stored reader of sym's exchange is configured.
func quizReaderSet(sym chartSymbol, retro GetBarsReader, klines KlineReader) bool {
	if sym.Exchange == "UPBIT" {
		return retro != nil
	}
	return klines != nil
}

// storedQuizBars reads up to count closed bars of sourceStep that closed at or
// before cutoff from the readers chart_bars_until uses when no chart API is
// configured: the AT stored bars for UPBIT and the Binance public klines for
// BINANCE. Its caller has already checked that the symbol's reader is set.
func storedQuizBars(ctx context.Context, retro GetBarsReader, klines KlineReader, sym chartSymbol, sourceTF string, sourceStep time.Duration, cutoff time.Time, count int) (map[time.Time]chartBarOut, error) {
	if sym.Exchange == "UPBIT" {
		bars, _, err := storedUpbitBars(ctx, retro, sym.ATSymbol, sourceTF, sourceStep, cutoff, count)
		if err != nil {
			return nil, err
		}
		for open := cutoff.Add(-time.Duration(count) * sourceStep); open.Before(cutoff); open = open.Add(sourceStep) {
			if bars[open.UTC()].coverageReadFailed {
				return nil, toolErr(codeUpstream, "stored quiz bars could not be read")
			}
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
// price range: from the chart API when one is configured, else from the AT
// stored bars for UPBIT and the Binance public klines for BINANCE. A 12h bar is
// folded as the quiz page folds it. A symbol the stored readers do not serve,
// and a bar a configured reader does not hold, give an empty range. A series
// the chart API does not store is chartapi.ErrUnsupported; a reader that is not
// configured for the symbol's exchange and a failed read are errors.
func storedQuizBar(ctx context.Context, retro GetBarsReader, chart chartapi.Source, klines KlineReader, symbol, tf string, open time.Time) (predictions.QuizBar, error) {
	sym, err := parseChartSymbol(symbol)
	if err != nil {
		return predictions.QuizBar{}, nil
	}
	step := predictions.QuizTimeframes[tf]
	sourceTF, sourceStep := predictions.QuizSource(tf)
	end := open.Add(step)
	var answers map[time.Time]chartapi.Answer
	if chart != nil {
		series, err := chartapi.Route(sym.Exchange, sym.Ticker)
		if err != nil {
			return predictions.QuizBar{}, nil
		}
		answers, err = chartapi.Window(ctx, chart, series, sourceStep, open, end)
		if errors.Is(err, chartapi.ErrUnsupported) {
			return predictions.QuizBar{}, err
		}
		if err != nil {
			return predictions.QuizBar{}, toolErr(codeUpstream, "stored quiz bars could not be read")
		}
	} else {
		if !quizReaderSet(sym, retro, klines) {
			return predictions.QuizBar{}, &predictions.MissingQuizBarReaderError{Exchange: sym.Exchange}
		}
		bars, err := storedQuizBars(ctx, retro, klines, sym, sourceTF, sourceStep, end, int(step/sourceStep))
		if err != nil {
			return predictions.QuizBar{}, err
		}
		answers = make(map[time.Time]chartapi.Answer, len(bars))
		for at, bar := range bars {
			if !bar.Partial && bar.MissingReason == "" {
				answers[at] = quizRangeAnswer(at, predictions.QuizBar{Low: bar.Low, High: bar.High})
			}
		}
	}
	return foldQuizBar(open, step, sourceStep, answers), nil
}

// quizRangeAnswer is a stored price range as the answer chartapi.Fold reads.
func quizRangeAnswer(open time.Time, bar predictions.QuizBar) chartapi.Answer {
	out := chartapi.Answer{Open: open, Outcome: chartapi.Confirmed}
	if bar.NoTrade {
		out.Outcome = chartapi.NoTrade
	}
	out.Bar.Low, out.Bar.High = bar.Low, bar.High
	return out
}

// foldQuizBar is chartapi.Fold as a price range: empty unless the bar is known.
func foldQuizBar(open time.Time, step, sourceStep time.Duration, answers map[time.Time]chartapi.Answer) predictions.QuizBar {
	answer := chartapi.Fold(open, step, sourceStep, answers)
	switch {
	case answer.Err != nil:
	case answer.Outcome == chartapi.Confirmed:
		return predictions.QuizBar{Low: answer.Bar.Low, High: answer.Bar.High}
	case answer.Outcome == chartapi.NoTrade:
		return predictions.QuizBar{NoTrade: true}
	}
	return predictions.QuizBar{}
}

// storedQuizBarsRange makes one source read for the question's complete
// outcome window and returns one slot per requested timeframe bar.
func storedQuizBarsRange(ctx context.Context, retro GetBarsReader, chart chartapi.Source, klines KlineReader, symbol, tf string, from, until time.Time) ([]predictions.QuizBar, error) {
	sym, err := parseChartSymbol(symbol)
	if err != nil {
		return nil, nil
	}
	step := predictions.QuizTimeframes[tf]
	sourceTF, sourceStep := predictions.QuizSource(tf)
	if step <= 0 || !from.Before(until) || !from.Truncate(step).Equal(from) || !until.Truncate(step).Equal(until) {
		return nil, nil
	}
	var source map[time.Time]chartapi.Answer
	if chart != nil {
		series, err := chartapi.Route(sym.Exchange, sym.Ticker)
		if err != nil {
			return nil, nil
		}
		maxSpan := chartapi.MaxSpan(series, sourceStep)
		if maxSpan == 0 {
			return nil, nil
		}
		source = make(map[time.Time]chartapi.Answer, int(until.Sub(from)/sourceStep))
		for chunkFrom := from; chunkFrom.Before(until); {
			chunkUntil := chunkFrom.Add(maxSpan)
			if chunkUntil.After(until) {
				chunkUntil = until
			}
			answers, err := chartapi.Window(ctx, chart, series, sourceStep, chunkFrom, chunkUntil)
			if errors.Is(err, chartapi.ErrUnsupported) {
				return nil, nil
			}
			if err != nil {
				return nil, toolErr(codeUpstream, "stored quiz bars could not be read")
			}
			maps.Copy(source, answers)
			chunkFrom = chunkUntil
		}
	} else {
		if !quizReaderSet(sym, retro, klines) {
			return nil, &predictions.MissingQuizBarReaderError{Exchange: sym.Exchange}
		}
		source = make(map[time.Time]chartapi.Answer, int(until.Sub(from)/sourceStep))
		if sym.Exchange == "UPBIT" {
			rows, err := readUpbitQuizRange(ctx, retro, sym.ATSymbol, sourceTF, from, until)
			if err != nil {
				return nil, err
			}
			for open, bar := range rows {
				source[open] = quizRangeAnswer(open, bar)
			}
		} else {
			for chunkFrom := from; chunkFrom.Before(until); {
				chunkUntil := chunkFrom.Add(time.Duration(binancepublic.MaxCount) * sourceStep)
				if chunkUntil.After(until) {
					chunkUntil = until
				}
				count := int(chunkUntil.Sub(chunkFrom) / sourceStep)
				rows, err := readBinanceQuizBars(ctx, klines, sym.Ticker, sourceTF, chunkFrom, chunkUntil, count)
				if err != nil {
					return nil, toolErr(codeUpstream, "stored quiz bars could not be read")
				}
				for _, row := range rows {
					open := row.Open.UTC()
					if !open.Before(chunkFrom) && open.Before(chunkUntil) {
						source[open] = quizRangeAnswer(open, predictions.QuizBar{Low: row.L, High: row.H})
					}
				}
				chunkFrom = chunkUntil
			}
		}
	}
	result := make([]predictions.QuizBar, 0, int(until.Sub(from)/step))
	for open := from; open.Before(until); open = open.Add(step) {
		result = append(result, foldQuizBar(open, step, sourceStep, source))
	}
	return result, nil
}

func readUpbitQuizRange(ctx context.Context, reader GetBarsReader, symbol, tf string, from, until time.Time) (map[time.Time]predictions.QuizBar, error) {
	fromDay, toDay := kstDate(from), kstDate(until.Add(-time.Nanosecond))
	maxDays := getbars.WindowDays(tf)
	if maxDays < 1 {
		return nil, nil
	}
	out := make(map[time.Time]predictions.QuizBar)
	for day := fromDay; !day.After(toDay); {
		chunkTo := day.AddDate(0, 0, maxDays-1)
		if chunkTo.After(toDay) {
			chunkTo = toDay
		}
		rows, unattributed, err := getbars.ReadUpbit(ctx, reader, symbol, tf, day, chunkTo)
		if err != nil {
			return nil, toolErr(codeUpstream, "AT bars could not be read")
		}
		for open := range unattributed {
			if !open.Before(from) && open.Before(until) {
				return nil, toolErr(codeUpstream, "AT bars could not be read")
			}
		}
		for _, row := range rows {
			open := row.Time.UTC()
			if open.Before(from) || !open.Before(until) || row.CoverageReadFailed {
				if row.CoverageReadFailed && !open.Before(from) && open.Before(until) {
					return nil, toolErr(codeUpstream, "AT bars could not be read")
				}
				continue
			}
			if row.OpenPrice == nil || row.HighPrice == nil || row.LowPrice == nil || row.ClosePrice == nil {
				if row.CoverageReason != nil && *row.CoverageReason == autotrader.NoTradeMinutes {
					out[open] = predictions.QuizBar{NoTrade: true}
				}
				continue
			}
			if row.CoverageReason != nil && *row.CoverageReason == autotrader.CollectionUnproven {
				continue
			}
			out[open] = predictions.QuizBar{Low: string(*row.LowPrice), High: string(*row.HighPrice)}
		}
		day = chunkTo.AddDate(0, 0, 1)
	}
	return out, nil
}

func readBinanceQuizBars(ctx context.Context, reader KlineReader, symbol, tf string, from, until time.Time, count int) ([]binancepublic.Kline, error) {
	if ranged, ok := reader.(interface {
		ClosedRange(context.Context, string, string, time.Time, time.Time) ([]binancepublic.Kline, error)
	}); ok {
		return ranged.ClosedRange(ctx, symbol, tf, from, until)
	}
	return reader.ClosedUntil(ctx, symbol, tf, until, count)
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
			// No read tool shows a rating row: quiz_writer_stats only aggregates them.
			return nil, quizCreatedID{}, writeUnsaved(quizStoreError(err), "")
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
			return nil, row, writeUnsaved(quizStoreError(err), "quiz_request_list")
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
