package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/plancontext"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

type retroBarsFixture struct {
	Retro
	read barsFunc
}

func (f retroBarsFixture) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	return f.read(ctx, q)
}

func setUpbitSource(t *testing.T, opts *Options, source string, reader barsFunc) {
	t.Helper()
	opts.Retro = retroBarsFixture{read: reader}
	if source == "direct" {
		opts.GetBars = reader
		opts.Retro = retroBarsFixture{read: func(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
			t.Error("AT HTTP called with the direct source configured")
			return nil, fmt.Errorf("unexpected AT HTTP read")
		}}
	}
}

func completeUpbitFixture(q *autotrader.GetBarsParams) autotrader.Result {
	step := predictions.Timeframes[string(q.Tf)]
	from := q.From.Time.Add(-9 * time.Hour)
	until := q.To.Time.AddDate(0, 0, 1).Add(-9 * time.Hour)
	open := from.Truncate(step)
	if open.Before(from) {
		open = open.Add(step)
	}
	first := open
	if q.Cursor != nil {
		offset, _ := strconv.Atoi(*q.Cursor)
		open = open.Add(time.Duration(offset) * step)
	}
	rows := make([]map[string]any, 0, *q.Limit)
	for ; open.Before(until) && len(rows) < *q.Limit; open = open.Add(step) {
		rows = append(rows, upbitRow(open, "100.5", false))
	}
	result := page(rows...)
	if open.Before(until) {
		result["next_cursor"] = strconv.Itoa(int(open.Sub(first) / step))
	}
	return result
}

func predictionFixture() *memStore {
	return &memStore{rows: []predictions.Row{{
		ID: 1, Mode: "live", Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h",
		TargetBarOpenAt: planOpen, Kind: "close_above", Level: "100", Probability: "0.75",
	}}}
}

// The fake reveal store uses the lookup supplied by RevealQuiz before writing,
// as the production reveal does for a resolved first_hit item.
type upbitQuizFixture struct{ comparisonQuizFixture }

func (s *upbitQuizFixture) RevealQuizQuestion(ctx context.Context, id int64) (predictions.QuizDetail, bool, error) {
	open := time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)
	bars, err := predictions.BarLookupFromContext(ctx)(ctx, "UPBIT:BTCKRW", "4h", open, open.Add(4*time.Hour))
	if err != nil || len(bars) != 1 {
		return predictions.QuizDetail{}, false, err
	}
	bar := bars[0]
	if bar.Low != "99" || bar.High != "101" {
		return predictions.QuizDetail{}, false, fmt.Errorf("unexpected bar range: %+v", bar)
	}
	return s.memQuiz.RevealQuizQuestion(ctx, id)
}

func TestUpbitConsumerReadClasses(t *testing.T) {
	nowFunc = func() time.Time { return planOpen.Add(2*time.Hour + time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	for _, source := range []string{"http", "direct"} {
		for _, class := range []string{"complete", "cut", "failed", "deadline"} {
			t.Run(source+"/"+class, func(t *testing.T) {
				quiz := &upbitQuizFixture{}
				quiz.questions = append(quiz.questions, &predictions.QuizDetail{Question: predictions.QuizQuestionRow{ID: 1}})
				plans := &memPlans{now: planOpen.Add(time.Hour)}
				opts := Options{Predictions: predictionFixture(), Quiz: quiz, TradePlans: plans}
				setUpbitSource(t, &opts, source, func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
					result := completeUpbitFixture(q)
					switch class {
					case "cut":
						result["unknowns"] = []autotrader.MinutesUnknown{{Field: "data", Reason: "incomplete_evidence"}}
					case "failed":
						result["unknowns"] = []autotrader.MinutesUnknown{{Field: "data", Reason: "unavailable"}}
					case "deadline":
						return nil, context.DeadlineExceeded
					}
					return result, nil
				})
				server := predServer(t, opts)
				complete := class == "complete"
				chartArgs := map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": planOpen.Format(time.RFC3339)}
				for _, name := range []string{"chart_bars_until", "chart_structure_until"} {
					tr := server.call(t, name, chartArgs)
					assertUpbitToolResult(t, name, tr, complete, codeUpstream)
				}

				args := syntheticQuizSave()
				args["author"], args["symbol"] = "writer-a", "UPBIT:BTCKRW"
				item := args["items"].([]map[string]any)[0]
				item["answer_key"].(map[string]any)["price"] = "100"
				item["evidence"].(map[string]any)["anchors"].([]map[string]any)[0]["price"] = "100"
				assertUpbitToolResult(t, "quiz_question_save", server.call(t, "quiz_question_save", args), complete, codeUpstream)
				wantQuestions := 1
				if complete {
					wantQuestions++
				}
				if len(quiz.questions) != wantQuestions {
					t.Errorf("quiz questions = %d, want %d", len(quiz.questions), wantQuestions)
				}
				tr := server.call(t, "quiz_reveal", map[string]any{"question_id": 1})
				assertUpbitToolResult(t, "quiz_reveal", tr, complete, codeStoreUnavailable)
				if (quiz.questions[0].RevealedAt != nil) != complete {
					t.Errorf("unexpected quiz reveal state: %v", quiz.questions[0].RevealedAt)
				}

				args = planArgs()
				args["symbol"] = "UPBIT:BTCKRW"
				tr = server.call(t, "trade_plan_record", args)
				if tr.IsError || len(plans.inserts) != 1 {
					t.Fatalf("plan record = %q, inserts = %d", tr.text(), len(plans.inserts))
				}
				var snapshot plancontext.Snapshot
				if err := json.Unmarshal(plans.inserts[0].Context, &snapshot); err != nil {
					t.Fatal(err)
				}
				if complete && (snapshot.Volume.Status != "ok" || snapshot.Volume.Source != "auto_trader") ||
					!complete && snapshot.Volume.Unavailable != plancontext.ReasonNoBars {
					t.Errorf("plan volume = %+v", snapshot.Volume)
				}

				predicted := decode[predictionScoresOut](t, server.call(t, "chart_prediction_scores", map[string]any{}))
				scored := decode[tradePlanScoresOut](t, server.call(t, "trade_plan_scores", map[string]any{}))
				if len(predicted.Predictions) != 1 || len(scored.Plans) != 1 {
					t.Fatalf("prediction and plan scores = %+v, %+v", predicted, scored)
				}
				prediction, plan := predicted.Predictions[0], scored.Plans[0]
				if complete {
					if prediction.Result != "hit" || plan.State != "open" || !plan.Entered {
						t.Errorf("complete prediction and plan = %+v, %+v", prediction, plan)
					}
				} else if prediction.Result != "unknown" || prediction.Reason != predictionscore.ReasonSourceError || prediction.TargetBar != nil ||
					plan.State != "unknown" || plan.Reason != predictionscore.ReasonSourceError || plan.Entered {
					t.Errorf("unread prediction and plan = %+v, %+v", prediction, plan)
				}
			})
		}
	}
}

func assertUpbitToolResult(t *testing.T, name string, result toolResult, complete bool, code string) {
	t.Helper()
	if result.IsError == complete || !complete && !strings.HasPrefix(result.text(), code+" · ") {
		t.Errorf("%s returned %q", name, result.text())
	}
}

func TestUpbitPredictionScoresRecoverAfterUnavailable(t *testing.T) {
	nowFunc = func() time.Time { return planOpen.Add(2 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	for _, source := range []string{"http", "direct"} {
		t.Run(source, func(t *testing.T) {
			reason := "unavailable"
			opts := Options{Predictions: predictionFixture()}
			setUpbitSource(t, &opts, source, func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
				if reason == "" {
					return completeUpbitFixture(q), nil
				}
				result := page()
				result["unknowns"] = []autotrader.MinutesUnknown{{Field: "data", Reason: reason}}
				return result, nil
			})
			server := predServer(t, opts)
			for _, tc := range []struct{ unknown, result, reason string }{
				{"unavailable", "unknown", predictionscore.ReasonSourceError},
				{"missing_data", "unknown", predictionscore.ReasonBarMissing},
				{"", "hit", "condition_met"},
			} {
				reason = tc.unknown
				out := decode[predictionScoresOut](t, server.call(t, "chart_prediction_scores", map[string]any{}))
				if got := out.Predictions[0]; got.Result != tc.result || got.Reason != tc.reason {
					t.Errorf("data %q => %s/%s, want %s/%s", reason, got.Result, got.Reason, tc.result, tc.reason)
				}
			}
		})
	}
}

func TestUpbitConsumerGolden(t *testing.T) {
	nowFunc = func() time.Time { return planOpen.Add(2 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	for _, source := range []string{"http", "direct"} {
		t.Run(source, func(t *testing.T) {
			opts := Options{Predictions: predictionFixture()}
			setUpbitSource(t, &opts, source, func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
				return completeUpbitFixture(q), nil
			})
			server := predServer(t, opts)
			chartArgs := map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": planOpen.Format(time.RFC3339)}
			for _, tc := range []struct {
				name string
				args map[string]any
				sha  string
			}{
				{"chart_bars_until", chartArgs, "6373eb93ccc6269326c32fb5c3b3cc0c9ef35b3e5fa20ecd0a57d92fdb603b46"},
				{"chart_structure_until", chartArgs, "0f53e755e49eff876253831c729d6d60f1fcc9b0fbc4ddb25110c8505419abdb"},
				{"chart_prediction_scores", map[string]any{}, "bee0566aa92b744ebf50fedfeee2670f07ff57829503179f89172e4bf0c3c192"},
			} {
				tr := server.call(t, tc.name, tc.args)
				if tr.IsError {
					t.Fatalf("%s: %s", tc.name, tr.text())
				}
				if got := fmt.Sprintf("%x", sha256.Sum256(tr.StructuredContent)); got != tc.sha {
					t.Errorf("%s output SHA-256 = %s, want %s", tc.name, got, tc.sha)
				}
			}
		})
	}
}

type cappedUpbitStore struct {
	t     *testing.T
	calls *int
}

func (s cappedUpbitStore) ReadGetBars(_ context.Context, q getbars.StoreQuery) (getbars.StoreData, error) {
	s.t.Helper()
	(*s.calls)++
	if q.TF != "1m" || !q.UpbitOnly {
		return getbars.StoreData{}, fmt.Errorf("expected Upbit-only minute read, got %+v", q)
	}
	minutes := int(q.Until.Sub(q.From) / time.Minute)
	if minutes >= q.Cap {
		s.t.Errorf("requested %d source minutes with cap %d", minutes, q.Cap)
	}
	data := getbars.StoreData{Minutes: make([]getbars.MinuteBar, min(minutes, q.Cap))}
	venue, price, volume, source := "upbit", "100", "1", "synthetic"
	for i := range data.Minutes {
		data.Minutes[i] = getbars.MinuteBar{
			Time: q.From.Add(time.Duration(i) * time.Minute), Venue: &venue, Open: &price, High: &price, Low: &price, Close: &price, Volume: &volume, Source: &source,
		}
	}
	return data, nil
}

func TestDenseUpbitWindowsStayBelowDirectCaps(t *testing.T) {
	ctx := context.Background()
	end := planOpen.Truncate(4 * time.Hour)
	calls := 0
	reader := getbars.Reader{Store: cappedUpbitStore{t: t, calls: &calls}, Now: func() time.Time { return end.AddDate(0, 0, 1) }}
	found, _, err := storedUpbitBars(ctx, reader, "KRW-BTC", "4h", 4*time.Hour, end, 500)
	if err != nil {
		t.Fatal(err)
	}
	bars := newestChartBars(found, 500)
	if len(bars) != 500 || !bars[0].OpenAt.Equal(end.Add(-500*4*time.Hour)) || !bars[499].CloseAt.Equal(end) {
		t.Fatalf("4h lookup returned %d bars, want 500 contiguous bars before %s", len(bars), end)
	}
	for i, bar := range bars {
		if !bar.OpenAt.Equal(end.Add(time.Duration(i-500)*4*time.Hour)) || bar.Partial {
			t.Fatalf("bar %d = %+v", i, bar)
		}
	}

	opens := make([]time.Time, 90*24)
	for i := range opens {
		opens[i] = end.Add(time.Duration(i-len(opens)) * time.Hour)
	}
	sym := predictionscore.Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	lookups := (predictionscore.Reader{AT: reader}).TargetBars(ctx, sym, "1h", opens)
	for _, open := range opens {
		if lookup := lookups[open]; lookup.Err != nil || lookup.Bar.Partial || !lookup.Bar.OpenAt.Equal(open) {
			t.Fatalf("90-day 1h lookup at %s = %+v", open, lookup)
		}
	}

	// A dense minute window must come from one direct snapshot.
	calls = 0
	day := time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC)
	rows, _, err := getbars.ReadUpbit(ctx, reader, "KRW-BTC", "1m", day, day.AddDate(0, 0, 2))
	if err != nil || len(rows) != 3*24*60 || calls != 1 {
		t.Fatalf("3-day 1m lookup = %d bars from %d reads, %v", len(rows), calls, err)
	}
}

func TestUpbitPlanReadHonorsLiveReserve(t *testing.T) {
	for _, source := range []string{"http", "direct"} {
		t.Run(source, func(t *testing.T) {
			published := time.Now().UTC().Truncate(time.Second)
			oldReserve := liveReserve
			liveReserve = predictions.LiveWindow - 2*time.Second
			t.Cleanup(func() { liveReserve = oldReserve })
			store := &memPlans{now: published}
			opts := Options{TradePlans: store}
			seen := make(chan time.Time, 1)
			setUpbitSource(t, &opts, source, func(ctx context.Context, _ *autotrader.GetBarsParams) (autotrader.Result, error) {
				deadline, _ := ctx.Deadline()
				seen <- deadline
				select {
				case <-ctx.Done():
					return nil, ctx.Err()
				case <-time.After(3 * time.Second):
					return nil, fmt.Errorf("reader outlasted live reserve")
				}
			})
			args := planArgs()
			args["symbol"] = "UPBIT:BTCKRW"
			args["published_at"] = published.Format(time.RFC3339)
			args["expires_at"] = published.Add(3 * time.Hour).Format(time.RFC3339)
			server := predServer(t, opts)
			result := server.call(t, "trade_plan_record", args)
			if result.IsError || len(store.inserts) != 1 {
				t.Fatalf("record = %s, inserts = %d", result.text(), len(store.inserts))
			}
			select {
			case got := <-seen:
				if want := published.Add(predictions.LiveWindow - liveReserve); !got.Equal(want) {
					t.Errorf("bar read deadline = %v, want %v", got, want)
				}
			default:
				t.Fatal("bar reader was never called")
			}
			var snapshot plancontext.Snapshot
			if err := json.Unmarshal(store.inserts[0].Context, &snapshot); err != nil || snapshot.Volume.Unavailable != plancontext.ReasonNoBars {
				t.Errorf("recorded context = %s, error = %v", store.inserts[0].Context, err)
			}
		})
	}
}

type retryQuizReveal struct {
	writes int
	bar    predictions.QuizBar
}

func (s *retryQuizReveal) RevealQuizQuestion(ctx context.Context, _ int64) (predictions.QuizDetail, bool, error) {
	if s.writes != 0 {
		return predictions.QuizDetail{}, false, nil
	}
	open := time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)
	bars, err := predictions.BarLookupFromContext(ctx)(ctx, "UPBIT:BTCKRW", "4h", open, open.Add(4*time.Hour))
	if err != nil || len(bars) != 1 {
		return predictions.QuizDetail{}, false, err
	}
	bar := bars[0]
	// Like firstHits, a successfully read empty range permits the reveal,
	// writing the outcome as ungraded.
	s.bar = bar
	s.writes++
	return predictions.QuizDetail{}, true, nil
}

func TestUpbitQuizRevealRetriesAfterCoverageFailure(t *testing.T) {
	for _, reason := range []string{"upstream_error", "unavailable"} {
		t.Run(reason, func(t *testing.T) {
			coverageFailed := true
			reader := barsFunc(func(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
				row := upbitRow(time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC), "100.5", false)
				result := page(row)
				if coverageFailed {
					row["coverage_reason"] = autotrader.CollectionUnproven
					result["unknowns"] = []autotrader.MinutesUnknown{{Field: "coverage", Reason: reason}}
				}
				return result, nil
			})
			store := &retryQuizReveal{}
			_, revealed, err := RevealQuiz(context.Background(), store, reader, nil, nil, 1)
			if err == nil || revealed || store.writes != 0 {
				t.Fatalf("failed coverage: revealed=%v writes=%d error=%v", revealed, store.writes, err)
			}
			coverageFailed = false
			_, revealed, err = RevealQuiz(context.Background(), store, reader, nil, nil, 1)
			if err != nil || !revealed || store.writes != 1 || store.bar.Low != "99" || store.bar.High != "101" {
				t.Fatalf("recovered coverage: revealed=%v writes=%d bar=%+v error=%v", revealed, store.writes, store.bar, err)
			}
		})
	}
}

func TestUpbitQuizRevealRetriesAfterUnattributedCandle(t *testing.T) {
	open := time.Date(2026, 3, 1, 4, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name                string
		unknown             time.Time
		confirmedOnNextPage bool
		wantRetry           bool
	}{
		{name: "required open", unknown: open, wantRetry: true},
		{name: "other open", unknown: open.Add(-4 * time.Hour)},
		{name: "same open confirmed later", unknown: open, confirmedOnNextPage: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unresolved := true
			reader := barsFunc(func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
				if !unresolved || q.Cursor != nil {
					return page(upbitRow(open, "100.5", false)), nil
				}
				unknown := upbitRow(tc.unknown, "100.5", false)
				unknown["venue"] = nil
				other := upbitRow(open, "200", false)
				other["venue"] = "binance"
				result := page(unknown, other)
				if tc.confirmedOnNextPage {
					result["next_cursor"] = "next"
				} else if !tc.wantRetry {
					result = page(unknown, other, upbitRow(open, "100.5", false))
				}
				return result, nil
			})
			store := &retryQuizReveal{}
			_, revealed, err := RevealQuiz(context.Background(), store, reader, nil, nil, 1)
			if tc.wantRetry {
				if err == nil || revealed || store.writes != 0 {
					t.Fatalf("unresolved venue: revealed=%v writes=%d error=%v", revealed, store.writes, err)
				}
				unresolved = false
				_, revealed, err = RevealQuiz(context.Background(), store, reader, nil, nil, 1)
			}
			if err != nil || !revealed || store.writes != 1 || store.bar.Low != "99" || store.bar.High != "101" {
				t.Fatalf("confirmed venue: revealed=%v writes=%d bar=%+v error=%v", revealed, store.writes, store.bar, err)
			}
		})
	}
}
