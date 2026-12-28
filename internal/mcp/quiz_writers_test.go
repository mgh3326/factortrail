package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type comparisonQuizFixture struct {
	memQuiz
	saved             predictions.QuizQuestion
	refused           []string
	refusedRequestIDs []*int64
	request           predictions.QuizRequestSpec
	rating            predictions.QuizRating
	stats             predictions.QuizWriterFilter
}

func (m *comparisonQuizFixture) SaveQuizQuestion(ctx context.Context, q predictions.QuizQuestion) (predictions.QuizDetail, error) {
	m.saved = q
	return m.memQuiz.SaveQuizQuestion(ctx, q)
}

func (m *comparisonQuizFixture) RecordQuizSaveRefusal(_ context.Context, author string, requestID *int64) error {
	m.refused = append(m.refused, author)
	m.refusedRequestIDs = append(m.refusedRequestIDs, requestID)
	return nil
}

func (m *comparisonQuizFixture) RateQuizQuestion(_ context.Context, r predictions.QuizRating) (int64, error) {
	m.rating = r
	return 8, r.Validate()
}

func (m *comparisonQuizFixture) CreateQuizRequest(_ context.Context, in predictions.QuizRequestSpec) (predictions.QuizRequest, error) {
	m.request = in
	return predictions.QuizRequest{ID: 7, QuizRequestSpec: in}, nil
}

func (m *comparisonQuizFixture) ListQuizRequests(context.Context, int) ([]predictions.QuizRequest, error) {
	return []predictions.QuizRequest{{ID: 7, QuizRequestSpec: m.request}}, nil
}

func (m *comparisonQuizFixture) QuizWriterStats(_ context.Context, f predictions.QuizWriterFilter) ([]predictions.QuizWriterStats, error) {
	m.stats = f
	return []predictions.QuizWriterStats{{Author: "writer-a", Written: 1}}, f.Validate()
}

func syntheticQuizSave() map[string]any {
	return map[string]any{
		"symbol": "BINANCE:BTCUSDT", "tf": "4h", "mode": "resolved", "prompt": "q1",
		"cutoff_at": "2026-03-01T04:00:00Z", "outcome_until": "2026-03-02T00:00:00Z",
		"items": []map[string]any{{
			"concept": "support_resistance", "kind": "level", "answer_key": map[string]any{"field": "entry", "price": "11"},
			"evidence": map[string]any{"anchors": []map[string]any{{"bar_open_at": "2026-03-01T00:00:00Z", "price": "9"}}},
		}},
	}
}

func TestMCPMappedQuizWriterCanSaveAndCannotUseOperatorTools(t *testing.T) {
	store := &comparisonQuizFixture{}
	h, err := NewHandler(Options{Profile: "retro", Quiz: store, Chart: structureChartSource{}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: "writer-a"})
		h.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(srv.Close)
	s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
	names := toolNamesOf(t, s)
	if !slices.Equal(names, []string{"quiz_archive", "quiz_question_save", "quiz_request_create", "quiz_request_list"}) {
		t.Fatalf("writer tools = %v", names)
	}
	if _, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "quiz_reveal", "arguments": idArgs}); rpcErr == nil {
		t.Fatal("writer reached quiz_reveal")
	}
	args := syntheticQuizSave()
	args["request_id"] = 7
	out := decode[predictions.QuizView](t, s.call(t, "quiz_question_save", args))
	if out.ID != 1 || out.Author != "" || store.saved.Author != "writer-a" || store.saved.RequestID == nil || *store.saved.RequestID != 7 {
		t.Fatalf("view = %+v, saved = %+v", out, store.saved)
	}
	args["author"] = "writer-b"
	if tr := s.call(t, "quiz_question_save", args); !tr.IsError || !strings.HasPrefix(tr.text(), codeRejected+" · ") {
		t.Fatalf("mismatched author accepted: %s", tr.text())
	}
	if !slices.Equal(store.refused, []string{"writer-a"}) || len(store.questions) != 1 {
		t.Fatalf("refusals = %v, questions = %d", store.refused, len(store.questions))
	}
	archive := map[string]any{"question_ids": []int64{out.ID}, "action": "archived", "reason": "repeat", "actor": "writer-b"}
	if tr := s.call(t, "quiz_archive", archive); !tr.IsError || !strings.HasPrefix(tr.text(), codeRejected+" · ") {
		t.Fatalf("mismatched archive actor accepted: %s", tr.text())
	}
	delete(archive, "actor")
	result := decode[quizArchiveOut](t, s.call(t, "quiz_archive", archive))
	if len(result.Results) != 1 || result.Results[0].Status != "written" {
		t.Fatalf("verified writer archive = %+v", result)
	}
}

func TestMCPQuizSaveCountsSchemaAndDomainRefusalsOnce(t *testing.T) {
	store := &comparisonQuizFixture{}
	h, err := NewHandler(Options{Profile: "retro", Quiz: store, Chart: structureChartSource{}})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: "writer-a"})))
	}))
	t.Cleanup(srv.Close)
	s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
	bad := syntheticQuizSave()
	bad["request_id"] = 7
	bad["items"] = []any{}
	if tr := s.call(t, "quiz_question_save", bad); !tr.IsError {
		t.Fatal("schema accepted an empty item list")
	}
	mismatch := syntheticQuizSave()
	mismatch["request_id"], mismatch["author"] = 7, "writer-b"
	if tr := s.call(t, "quiz_question_save", mismatch); !tr.IsError {
		t.Fatal("accepted a mismatched author")
	}
	if !slices.Equal(store.refused, []string{"writer-a", "writer-a"}) ||
		len(store.refusedRequestIDs) != 2 || store.refusedRequestIDs[0] == nil || *store.refusedRequestIDs[0] != 7 ||
		store.refusedRequestIDs[1] == nil || *store.refusedRequestIDs[1] != 7 {
		t.Fatalf("refusals = %v, request IDs = %v", store.refused, store.refusedRequestIDs)
	}
}

func TestMCPQuizMalformedArgumentsCountForVerifiedWriter(t *testing.T) {
	store := &comparisonQuizFixture{}
	h, err := NewHandler(Options{Profile: "retro", Quiz: store})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: "writer-a"})))
	}))
	t.Cleanup(srv.Close)
	s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
	result, wireErr := s.rpc(t, "tools/call", map[string]any{"name": "quiz_question_save", "arguments": []any{}})
	var tr toolResult
	if wireErr != nil || json.Unmarshal(result, &tr) != nil || !tr.IsError ||
		!slices.Equal(store.refused, []string{"writer-a"}) || len(store.refusedRequestIDs) != 1 || store.refusedRequestIDs[0] != nil {
		t.Fatalf("result = %s, wire error = %s, refusals = %v", result, wireErr, store.refused)
	}
}

func TestQuiz12hBarAlignmentMatchesChartAndRetro(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	cutoff := start.Add(24 * time.Hour)
	var data []map[string]any
	for i := range 6 {
		row := upbitRow(start.Add(time.Duration(i)*4*time.Hour), "10", false)
		row["open_price"], row["high_price"], row["low_price"] = "10", "11", "9"
		data = append(data, row)
	}
	for _, tc := range []struct {
		name  string
		chart chartapi.Source
		retro Retro
	}{
		{name: "chart", chart: structureChartSource{}},
		{name: "retro", retro: &fakeRetro{get: func(q *autotrader.GetBarsParams) autotrader.Result {
			if string(q.Tf) != "4h" {
				t.Errorf("unexpected retro interval %s", q.Tf)
			}
			return page(data...)
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &comparisonQuizFixture{}
			s := predServer(t, Options{Quiz: store, Predictions: &memStore{}, Chart: tc.chart, Retro: tc.retro})
			for _, hour := range []int{0, 4, 8, 12} {
				args := syntheticQuizSave()
				args["author"], args["symbol"], args["tf"], args["cutoff_at"] = "writer-a", "UPBIT:BTCKRW", "12h", cutoff.Format(time.RFC3339)
				item := args["items"].([]map[string]any)[0]
				item["evidence"].(map[string]any)["anchors"].([]map[string]any)[0]["bar_open_at"] = start.Add(time.Duration(hour) * time.Hour).Format(time.RFC3339)
				result := s.call(t, "quiz_question_save", args)
				if result.IsError != (hour == 4 || hour == 8) {
					t.Errorf("anchor at hour %d: %s", hour, result.text())
				}
			}
			if tr := s.call(t, "chart_bars_until", map[string]any{
				"symbol": "UPBIT:BTCKRW", "tf": "12h", "cutoff": cutoff.Format(time.RFC3339), "count": 2,
			}); !tr.IsError {
				t.Fatal("chart_bars_until must retain main's timeframe contract")
			}
		})
	}
}

func TestMCPQuizSaveRefusesUnverifiedBars(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		edit       func(map[string]any)
		chart      structureChartSource
	}{
		{"level outside range", "level price", func(a map[string]any) {
			a["items"].([]map[string]any)[0]["answer_key"] = map[string]any{"field": "entry", "price": "11.01"}
		}, structureChartSource{}},
		{"anchor without complete bar", "no stored closed bar", func(_ map[string]any) {}, structureChartSource{incomplete: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}},
		{"bar that has not closed", "no stored closed bar", func(a map[string]any) { a["cutoff_at"] = "2026-03-01T03:59:59Z" }, structureChartSource{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &comparisonQuizFixture{}
			s := predServer(t, Options{Quiz: store, Chart: tc.chart})
			args := syntheticQuizSave()
			args["author"] = "writer-b"
			tc.edit(args)
			result := s.call(t, "quiz_question_save", args)
			if !result.IsError || !strings.Contains(result.text(), tc.want) || !slices.Equal(store.refused, []string{"writer-b"}) || len(store.questions) != 0 {
				t.Fatalf("result = %q, refusals = %v, questions = %d", result.text(), store.refused, len(store.questions))
			}
		})
	}
}

func TestMCPQuizRequestRateAndStatsTools(t *testing.T) {
	store := &comparisonQuizFixture{}
	s := predServer(t, Options{Quiz: store})
	created := decode[predictions.QuizRequest](t, s.call(t, "quiz_request_create", map[string]any{
		"market": "upbit", "concepts": []string{"fakeout"}, "count": 3, "deadline": "2099-04-04T00:00:00Z",
		"date_from": "2026-04-01T00:00:00Z", "date_to": "2026-04-02T00:00:00Z",
	}))
	list := decode[struct{ Requests []predictions.QuizRequest }](t, s.call(t, "quiz_request_list", map[string]any{}))
	rated := decode[quizCreatedID](t, s.call(t, "quiz_question_rate", map[string]any{
		"question_id": 2, "rater": "assistant-a", "clarity": 4, "usefulness": 5, "key_correct": "partly", "difficulty": "hard", "note": "검토",
	}))
	stats := decode[struct{ Writers []predictions.QuizWriterStats }](t, s.call(t, "quiz_writer_stats", map[string]any{
		"from": "2026-04-01T00:00:00Z", "to": "2026-04-03T00:00:00Z", "request_id": created.ID,
	}))
	if created.ID != 7 || created.Count != 3 || len(list.Requests) != 1 || list.Requests[0].ID != 7 ||
		rated.ID != 8 || store.rating.Note != "검토" || len(stats.Writers) != 1 || stats.Writers[0].Written != 1 ||
		store.stats.RequestID == nil || *store.stats.RequestID != created.ID {
		t.Fatalf("request = %+v, list = %+v, rating = %+v, stats = %+v", created, list, store.rating, stats)
	}
}

func TestQuizQuestionSaveSchemaShowsLectureMapInBothFields(t *testing.T) {
	s := predServer(t, Options{Quiz: &comparisonQuizFixture{}})
	result, rpcErr := s.rpc(t, "tools/list", map[string]any{})
	if rpcErr != nil {
		t.Fatal(string(rpcErr))
	}
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			InputSchema struct {
				Properties map[string]struct {
					Items struct {
						Properties map[string]struct {
							Description string `json:"description"`
						} `json:"properties"`
					} `json:"items"`
				} `json:"properties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	for _, tool := range list.Tools {
		if tool.Name != "quiz_question_save" {
			continue
		}
		fields := tool.InputSchema.Properties["items"].Items.Properties
		for _, field := range []string{"concept", "lecture_tags"} {
			for _, entry := range []string{"liquidity_sweep 4", "trendline 5,6", "channel 5,6", "order_block 7,8",
				"fvg 9,10", "general chart patterns 11", "cup_handle 12", "diamond 13", "adam_eve/double 14",
				"fakeout 15", "trap 16", "top-down 17", "chart hygiene 18", "risk_reward 19", "stop and 1% risk 20"} {
				if !strings.Contains(fields[field].Description, entry) {
					t.Errorf("%s description is missing %q", field, entry)
				}
			}
		}
		return
	}
	t.Fatal("quiz_question_save is missing")
}

type unavailableQuizChart struct{ err error }

func (c unavailableQuizChart) Bars(context.Context, chartapi.Query) (chartapi.Response, error) {
	return chartapi.Response{}, c.err
}

func TestMCPQuizSaveCountsUnsupportedSymbolsButNotReaderFailures(t *testing.T) {
	for _, tc := range []struct {
		name, symbol, code string
		chart              chartapi.Source
		refused            bool
	}{
		{"unsupported market", "NYSE:ABC", codeUnsupportedSymbol, structureChartSource{}, true},
		{"unsupported quote", "BINANCE:ETHBTC", codeUnsupportedSymbol, structureChartSource{}, true},
		{"chart series not found", "BINANCE:BTCUSDT", codeUnsupportedSymbol, unavailableQuizChart{chartapi.ErrUnsupported}, true},
		{"no stored reader", "BINANCE:BTCUSDT", codeNotConfigured, nil, false},
		{"reader unavailable", "BINANCE:BTCUSDT", codeUpstream, unavailableQuizChart{chartapi.ErrUnavailable}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &comparisonQuizFixture{}
			h, err := NewHandler(Options{Profile: "retro", Quiz: store, Chart: tc.chart})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: "writer-a"})))
			}))
			t.Cleanup(srv.Close)
			s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
			args := syntheticQuizSave()
			args["symbol"], args["request_id"] = tc.symbol, 7
			tr := s.call(t, "quiz_question_save", args)
			if !tr.IsError || !strings.HasPrefix(tr.text(), tc.code+" · ") {
				t.Fatalf("save returned %q, want %s", tr.text(), tc.code)
			}
			if tc.refused {
				if !slices.Equal(store.refused, []string{"writer-a"}) || len(store.refusedRequestIDs) != 1 ||
					store.refusedRequestIDs[0] == nil || *store.refusedRequestIDs[0] != 7 {
					t.Fatalf("refusals = %v, request IDs = %v", store.refused, store.refusedRequestIDs)
				}
			} else if len(store.refused) != 0 {
				t.Fatalf("reader failure was counted as refusal: %v", store.refused)
			}
		})
	}
}

func TestQuizMCPRatingUsesBoardOperatorKey(t *testing.T) {
	store := &comparisonQuizFixture{}
	h, err := NewHandler(Options{Profile: "retro", Quiz: store})
	if err != nil {
		t.Fatal(err)
	}
	const email = "Operator@example.com"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: email})))
	}))
	t.Cleanup(srv.Close)
	s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
	args := map[string]any{"question_id": 2, "rater": "operator", "clarity": 5, "key_correct": "yes", "usefulness": 5, "difficulty": "right"}
	decode[quizCreatedID](t, s.call(t, "quiz_question_rate", args))
	if got, want := store.rating.Rater, predictions.QuizOperatorRaterKey(email); got != want {
		t.Fatalf("rater = %q, board key = %q", got, want)
	}
	args["rater"] = store.rating.Rater
	if tr := s.call(t, "quiz_question_rate", args); !tr.IsError {
		t.Fatal("accepted a caller-supplied operator key")
	}
	args["rater"] = "assistant-a"
	decode[quizCreatedID](t, s.call(t, "quiz_question_rate", args))
	if store.rating.Rater != "assistant-a" {
		t.Fatalf("assistant rater = %q", store.rating.Rater)
	}
}

func TestQuizRequestAndStatsRejectSubMicrosecondBounds(t *testing.T) {
	s := predServer(t, Options{Quiz: &comparisonQuizFixture{}})
	in := map[string]any{"market": "upbit", "concepts": []string{"fakeout"}, "count": 1, "deadline": "2099-04-04T00:00:00Z",
		"date_from": "2026-04-01T00:00:00.000000001Z", "date_to": "2026-04-02T00:00:00Z"}
	if tr := s.call(t, "quiz_request_create", in); !tr.IsError {
		t.Fatal("request accepted a sub-microsecond bound")
	}
	filter := map[string]any{"from": "2026-04-01T00:00:00.000000001Z", "to": "2026-04-02T00:00:00Z"}
	if tr := s.call(t, "quiz_writer_stats", filter); !tr.IsError {
		t.Fatal("stats accepted a sub-microsecond bound")
	}
}

func TestQuiz12hRejectsMissingOrPartialStoredConstituent(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		chart chartapi.Source
		retro Retro
	}{
		{name: "chart missing minute", chart: structureChartSource{incomplete: start.Add(4 * time.Hour)}},
		{name: "retro partial candle", retro: &fakeRetro{get: func(_ *autotrader.GetBarsParams) autotrader.Result {
			middle := upbitRow(start.Add(4*time.Hour), "100", false)
			middle["coverage_reason"] = autotrader.CollectionUnproven
			return page(upbitRow(start, "100", false), middle, upbitRow(start.Add(8*time.Hour), "100", false))
		}}},
		{name: "retro missing candle", retro: &fakeRetro{get: func(_ *autotrader.GetBarsParams) autotrader.Result {
			return page(upbitRow(start, "100", false), upbitRow(start.Add(8*time.Hour), "100", false))
		}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := &comparisonQuizFixture{}
			s := predServer(t, Options{Quiz: store, Chart: tc.chart, Retro: tc.retro})
			args := syntheticQuizSave()
			args["author"], args["symbol"], args["tf"], args["cutoff_at"] = "writer-a", "UPBIT:BTCKRW", "12h", start.Add(12*time.Hour).Format(time.RFC3339)
			if tr := s.call(t, "quiz_question_save", args); !tr.IsError || !strings.Contains(tr.text(), "no stored closed bar") {
				t.Fatalf("incomplete 12h save: %s", tr.text())
			}
		})
	}
}

// A 4h part without a trade adds nothing to a 12h bar: the quiz page draws the
// bar from the other two, so a writer can cite it. A bar of only such parts has
// no price to cite.
func TestQuiz12hCitesABarWithATradeFreePart(t *testing.T) {
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	quiet := func(parts ...int) slotAPI {
		status := map[time.Time]chartapi.Status{}
		for _, part := range parts {
			status[start.Add(time.Duration(part)*4*time.Hour)] = chartapi.StatusNoTrade
		}
		return slotAPI{status: status}
	}
	for _, tc := range []struct {
		name  string
		chart slotAPI
		want  predictions.QuizBar
	}{
		{"one part", quiet(1), predictions.QuizBar{Low: "99", High: "101"}},
		{"every part", quiet(0, 1, 2), predictions.QuizBar{NoTrade: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bar, err := storedQuizBar(context.Background(), nil, tc.chart, nil, "UPBIT:BTCKRW", "12h", start)
			if err != nil || bar != tc.want {
				t.Fatalf("bar = %+v, %v; want %+v", bar, err, tc.want)
			}
			bars, err := storedQuizBarsRange(context.Background(), nil, tc.chart, nil, "UPBIT:BTCKRW", "12h", start, start.Add(12*time.Hour))
			if err != nil || len(bars) != 1 || bars[0] != tc.want {
				t.Fatalf("range = %+v, %v; want %+v", bars, err, tc.want)
			}
		})
	}
}

func dailyStockArgs(symbol string, friday, monday, cutoff time.Time) map[string]any {
	args := quizSaveArgs()
	args["symbol"], args["tf"], args["cutoff_at"] = symbol, "1d", cutoff.Format(time.RFC3339)
	items := args["items"].([]any)
	for _, raw := range items {
		item := raw.(map[string]any)
		item["evidence"] = map[string]any{"anchors": []any{map[string]any{"bar_open_at": friday.Format(time.RFC3339), "price": "7111"}}}
	}
	items[0].(map[string]any)["answer_key"].(map[string]any)["anchors"] = []any{map[string]any{"bar_open_at": monday.Format(time.RFC3339), "price": "7222"}}
	items[0].(map[string]any)["focus"] = map[string]any{"from": friday.Format(time.RFC3339), "until": args["cutoff_at"]}
	return args
}

func stockQuizDay(open time.Time, venue string) chartseries.Bar {
	return chartseries.Bar{Row: chartseries.Row{At: open, Venue: venue, Low: "7000", High: "7400"}, End: open.Add(6*time.Hour + 30*time.Minute), Complete: true}
}

func TestQuizStockDaily(t *testing.T) {
	for _, tc := range []struct {
		symbol, market, ticker, venue string
		hour, minute                  int
	}{
		{"KRX:005930", "kr", "005930", "KRX", 0, 0},
		{"NASDAQ:AAPL", "us", "AAPL", "NASD", 14, 30},
	} {
		t.Run(tc.symbol, func(t *testing.T) {
			friday := time.Date(2026, 2, 20, tc.hour, tc.minute, 0, 0, time.UTC)
			monday := friday.AddDate(0, 0, 3)
			bars := []chartseries.Bar{stockQuizDay(friday, tc.venue), stockQuizDay(monday, tc.venue)}
			cutoff := bars[1].End
			reads := 0
			reader := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
				reads++
				if q.Market != tc.market || q.Symbol != tc.ticker || q.TF != "1d" || !q.AsOf.Equal(cutoff) || q.Until.After(cutoff) {
					t.Fatalf("unexpected daily read: %+v", q)
				}
				return chartseries.Result{Bars: bars}, nil
			})
			store := &comparisonQuizFixture{}
			s := predServer(t, Options{Quiz: store, StoredChart: reader})
			noSecret(t, "save", s.call(t, "quiz_question_save", dailyStockArgs(tc.symbol, friday, monday, cutoff)))
			if reads == 0 {
				t.Fatal("save skipped the stock reader")
			}
			before := reads
			get := s.call(t, "quiz_get", idArgs)
			noSecret(t, "get", get)
			if !strings.Contains(get.text(), tc.symbol) {
				t.Fatal(get.text())
			}
			for seq, answer := range map[int]map[string]any{
				1: {"concept": "liquidity_sweep", "anchors": []any{map[string]any{"bar_open_at": monday.AddDate(0, 0, -1).Format(time.RFC3339), "price": "7222"}}},
				2: {"field": "neckline", "price": "7333"},
				4: {"direction": "down"},
			} {
				if tr := s.call(t, "quiz_answer_record", answerArgs(seq, answer)); tr.IsError {
					t.Fatal(tr.text())
				}
			}
			out := decode[quizRevealOut](t, s.call(t, "quiz_reveal", idArgs))
			if out.Question.Status != "revealed" || reads != before {
				t.Fatalf("status %s, reads %d -> %d", out.Question.Status, before, reads)
			}
			for _, i := range []int{0, 1, 3} {
				grades := out.Question.Items[i].Answers[0].Grades
				if len(grades) != 1 || grades[0].Result != "correct" || grades[0].Grader != "auto" {
					t.Errorf("item %d grades = %+v", i+1, grades)
				}
			}
		})
	}
}

func TestQuizStockRefusals(t *testing.T) {
	open := time.Date(2026, 2, 23, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ name, code, reason string }{
		{"hour", codeUnsupportedSymbol, "1d"},
		{"four hours", codeUnsupportedSymbol, "1d"},
		{"still open", codeInvalidArgument, "no stored"},
		{"missing", codeInvalidArgument, "no stored"},
		{"incomplete", codeInvalidArgument, "no stored"},
		{"wrong open", codeInvalidArgument, "no stored"},
		{"wrong venue", codeInvalidArgument, "no stored"},
		{"evidence price", codeInvalidArgument, "outside"},
		{"identify price", codeInvalidArgument, "outside"},
		{"zone high", codeInvalidArgument, "outside"},
		{"declaration", codeInvalidArgument, "first_hit"},
		{"key first hit", codeInvalidArgument, "first_hit"},
		{"bad code", codeUnsupportedSymbol, ""},
		{"bad dot", codeUnsupportedSymbol, ""},
		{"unconfigured", codeNotConfigured, ""},
		{"failed", codeUpstream, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bar := stockQuizDay(open, "KRX")
			args := dailyStockArgs("KRX:005930", open, open, bar.End)
			items := args["items"].([]any)
			key := func(i int) map[string]any { return items[i].(map[string]any)["answer_key"].(map[string]any) }
			store := &comparisonQuizFixture{}
			opts := Options{Quiz: store, Chart: structureChartSource{}, StoredChart: storedChartFunc(func(_ context.Context, _ chartseries.Request) (chartseries.Result, error) {
				if tc.name == "failed" {
					return chartseries.Result{}, errors.New("reader failure")
				}
				if tc.name == "missing" {
					return chartseries.Result{}, nil
				}
				return chartseries.Result{Bars: []chartseries.Bar{bar}}, nil
			})}
			switch tc.name {
			case "hour":
				args["tf"] = "1h"
			case "four hours":
				args["tf"] = "4h"
			case "still open":
				bar.End = bar.End.Add(time.Second)
			case "incomplete":
				bar.Complete = false
			case "wrong open":
				bar.At = bar.At.Add(time.Second)
			case "wrong venue":
				bar.Venue = "NXT"
			case "evidence price":
				items[0].(map[string]any)["evidence"].(map[string]any)["anchors"].([]any)[0].(map[string]any)["price"] = "6999"
			case "zone high":
				a := items[0].(map[string]any)["evidence"].(map[string]any)["anchors"].([]any)[0].(map[string]any)
				a["kind"], a["price_high"] = "zone", "7401"
			case "identify price":
				key(0)["anchors"].([]any)[0].(map[string]any)["price"] = "7401"
			case "declaration":
				items[3].(map[string]any)["first_hit"] = map[string]any{"entry": "7200", "stop": "7000", "target": "7400"}
			case "key first hit":
				key(3)["first_hit"] = "stop"
			case "bad code":
				args["symbol"] = "KRX:12345"
			case "bad dot":
				args["symbol"] = "NYSE:BRK-B"
			case "unconfigured":
				opts.StoredChart = nil
			}
			tr := predServer(t, opts).call(t, "quiz_question_save", args)
			if !tr.IsError || !strings.HasPrefix(tr.text(), tc.code) || !strings.Contains(tr.text(), tc.reason) || len(store.questions) != 0 {
				t.Fatalf("result %s, saved %d", tr.text(), len(store.questions))
			}
		})
	}
}
