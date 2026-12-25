package mcp

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// directChart is a synthetic chart API that counts its requests. Every asked
// bar is confirmed unless open names it: an open bar, answered as incomplete
// with values that are not its prices.
type directChart struct {
	mu      sync.Mutex
	queries []chartapi.Query
	open    map[time.Time]bool
	err     error
	// failed is the fill state of a failed kline fetch: every bar is then
	// answered incomplete with no values.
	failed chartapi.FillState
}

func chartStep(i chartapi.Interval) time.Duration {
	return map[chartapi.Interval]time.Duration{chartapi.Interval1m: time.Minute, chartapi.Interval1h: time.Hour,
		chartapi.Interval4h: 4 * time.Hour, chartapi.Interval1d: 24 * time.Hour}[i]
}

func (c *directChart) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queries = append(c.queries, q)
	if c.err != nil {
		return chartapi.Response{}, c.err
	}
	out := chartapi.Response{Fill: c.failed}
	for at := q.From; at.Before(q.To); at = at.Add(chartStep(q.Interval)) {
		bs := chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
			Bar: &chartapi.Bar{Open: "10", High: "11", Low: "9", Close: "10", Volume: "1.50"}}
		if c.open[at] {
			bs.Status = chartapi.StatusIncomplete
			bs.Bar = &chartapi.Bar{Open: "0.70701", High: "70702.5", Low: "0.70703", Close: "0.70704", Volume: "0.70705"}
		}
		if c.failed != "" {
			bs.Status, bs.Bar = chartapi.StatusIncomplete, nil
		}
		out.Bars = append(out.Bars, bs)
	}
	return out, nil
}

// barsAsked is each request's interval and bar count.
func (c *directChart) barsAsked() (intervals []chartapi.Interval, bars []int) {
	for _, q := range c.queries {
		intervals = append(intervals, q.Interval)
		bars = append(bars, int(q.To.Sub(q.From)/chartStep(q.Interval)))
	}
	return intervals, bars
}

var directCutoff = time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)

// directSymbols are the series with direct 1h and 4h bars.
var directSymbols = []string{"BINANCE:BTCUSDT", "UPBIT:BTCKRW"}

func TestBarsUntilReadsDirectCryptoBars(t *testing.T) {
	for _, symbol := range directSymbols {
		for _, tf := range []string{"1h", "4h"} {
			t.Run(symbol+" "+tf, func(t *testing.T) {
				step := predictions.Timeframes[tf]
				open := directCutoff.Add(-step)
				chart := &directChart{open: map[time.Time]bool{open: true}}
				s := predServer(t, Options{Predictions: &memStore{}, Chart: chart})
				tr := s.call(t, "chart_bars_until", map[string]any{"symbol": symbol, "tf": tf,
					"cutoff": directCutoff.Format(time.RFC3339), "count": 50})
				out := decodeChartBars(t, tr)
				intervals, bars := chart.barsAsked()
				if !slices.Equal(intervals, []chartapi.Interval{chartapi.Interval(tf)}) || bars[0] > 70 {
					t.Fatalf("requests = %v of %v bars, want one %s of at most 70", intervals, bars, tf)
				}
				if len(out.Bars) != 50 || out.SkippedUnknown != 1 || out.Bars[49].OpenAt.Equal(open) || out.Bars[49].Volume != "1.5" {
					t.Fatalf("bars = %d, skipped = %d, newest = %+v", len(out.Bars), out.SkippedUnknown, out.Bars[len(out.Bars)-1])
				}
				if strings.Contains(string(tr.StructuredContent), "0.707") {
					t.Fatal("the values of an open bar reached the tool answer")
				}
			})
		}
	}
	t.Run("refused", func(t *testing.T) {
		chart := &directChart{err: chartapi.ErrInvalid}
		s := predServer(t, Options{Predictions: &memStore{}, Chart: chart})
		tr := s.call(t, "chart_bars_until", map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "4h",
			"cutoff": directCutoff.Format(time.RFC3339), "count": 50})
		if !tr.IsError || !strings.HasPrefix(tr.text(), codeUpstream+" · ") {
			t.Fatalf("result = %q", tr.text())
		}
		if intervals, _ := chart.barsAsked(); !slices.Equal(intervals, []chartapi.Interval{chartapi.Interval4h}) {
			t.Fatalf("requests = %v", intervals)
		}
	})
}

func TestQuizSaveReadsDirectCryptoBars(t *testing.T) {
	anchor := directCutoff.Add(-12 * time.Hour)
	for _, tc := range []struct {
		tf       string
		interval chartapi.Interval
	}{{"1h", chartapi.Interval1h}, {"4h", chartapi.Interval4h}, {"12h", chartapi.Interval4h}} {
		for i, stillOpen := range []bool{false, true, false, true} {
			symbol := directSymbols[i/2]
			name := symbol + " " + tc.tf + " closed"
			if stillOpen {
				name = symbol + " " + tc.tf + " open bar"
			}
			t.Run(name, func(t *testing.T) {
				chart := &directChart{}
				if stillOpen {
					chart.open = map[time.Time]bool{anchor: true}
				}
				store := &comparisonQuizFixture{}
				h, err := NewHandler(Options{Profile: "retro", Quiz: store, Chart: chart})
				if err != nil {
					t.Fatal(err)
				}
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: "writer-a"})))
				}))
				t.Cleanup(srv.Close)
				s := &retroServer{mcp: srv, logs: &bytes.Buffer{}}
				args := syntheticQuizSave()
				args["symbol"] = symbol
				args["tf"], args["cutoff_at"] = tc.tf, directCutoff.Format(time.RFC3339)
				args["items"].([]map[string]any)[0]["evidence"] = map[string]any{"anchors": []map[string]any{{"bar_open_at": anchor.Format(time.RFC3339), "price": "9"}}}
				tr := s.call(t, "quiz_question_save", args)
				if stillOpen {
					if !tr.IsError || !strings.Contains(tr.text(), "no stored closed bar") || strings.Contains(tr.text(), "0.707") || len(store.questions) != 0 {
						t.Fatalf("save on an open bar = %q, saved = %d", tr.text(), len(store.questions))
					}
				} else if tr.IsError || len(store.questions) != 1 {
					t.Fatalf("save = %q", tr.text())
				}
				intervals, _ := chart.barsAsked()
				if len(intervals) == 0 || slices.ContainsFunc(intervals, func(i chartapi.Interval) bool { return i != tc.interval }) {
					t.Fatalf("requests = %v, want only %s", intervals, tc.interval)
				}
			})
		}
	}
}

func TestOutcomeRangeReadsDirectCryptoBars(t *testing.T) {
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		tf         string
		interval   chartapi.Interval
		sourceStep time.Duration
		parts      int // source bars to one bar of tf
	}{
		{"1h", chartapi.Interval1h, time.Hour, 1},
		{"4h", chartapi.Interval4h, 4 * time.Hour, 1},
		{"12h", chartapi.Interval4h, 4 * time.Hour, 3},
	} {
		for _, symbol := range directSymbols {
			t.Run(symbol+" "+tc.tf, func(t *testing.T) {
				// 1,101 or 1,200 source bars: more than one request holds.
				n := (1100 + tc.parts) / tc.parts
				if tc.parts == 3 {
					n = 400
				}
				until := from.Add(time.Duration(n*tc.parts) * tc.sourceStep)
				chart := &directChart{open: map[time.Time]bool{until.Add(-tc.sourceStep): true}}
				bars, err := storedQuizBarsRange(context.Background(), nil, chart, nil, symbol, tc.tf, from, until)
				if err != nil {
					t.Fatal(err)
				}
				intervals, asked := chart.barsAsked()
				if !slices.Equal(intervals, []chartapi.Interval{tc.interval, tc.interval}) || !slices.Equal(asked, []int{1000, n*tc.parts - 1000}) {
					t.Fatalf("requests = %v of %v bars", intervals, asked)
				}
				if len(bars) != n || bars[0] != (predictions.QuizBar{Low: "9", High: "11"}) || bars[n-1] != (predictions.QuizBar{}) {
					t.Fatalf("bars = %d, first = %+v, last = %+v", len(bars), bars[0], bars[len(bars)-1])
				}

				chart = &directChart{}
				one, err := storedQuizBar(context.Background(), nil, chart, nil, symbol, tc.tf, from)
				if err != nil || one != (predictions.QuizBar{Low: "9", High: "11"}) {
					t.Fatalf("bar = %+v, err = %v", one, err)
				}
				if intervals, asked = chart.barsAsked(); !slices.Equal(intervals, []chartapi.Interval{tc.interval}) || !slices.Equal(asked, []int{tc.parts}) {
					t.Fatalf("requests = %v of %v bars", intervals, asked)
				}

				chart = &directChart{err: chartapi.ErrInvalid}
				if _, err := storedQuizBarsRange(context.Background(), nil, chart, nil, symbol, tc.tf, from, until); err == nil || !strings.HasPrefix(err.Error(), codeUpstream) {
					t.Fatalf("refused range: err = %v", err)
				}
				if intervals, _ = chart.barsAsked(); !slices.Equal(intervals, []chartapi.Interval{tc.interval}) {
					t.Fatalf("refused range: requests = %v", intervals)
				}
			})
		}
	}
}

// lookupStore does with the reveal's bar lookup what predictions.Store does: a
// lookup error leaves nothing written, and any bars are graded and kept.
type lookupStore struct {
	tf          string
	from, until time.Time
	revealed    bool
}

func (s *lookupStore) RevealQuizQuestion(ctx context.Context, _ int64) (predictions.QuizDetail, bool, error) {
	if _, err := predictions.BarLookupFromContext(ctx)(ctx, "BINANCE:BTCUSDT", s.tf, s.from, s.until); err != nil {
		return predictions.QuizDetail{}, false, err
	}
	s.revealed = true
	return predictions.QuizDetail{}, true, nil
}

func TestFailedDirectFillStopsTheRevealAndTheSave(t *testing.T) {
	for _, tf := range []string{"1h", "4h", "12h"} {
		t.Run(tf, func(t *testing.T) {
			// Longer than a day of minutes, so the API has nothing stored to fold.
			store := &lookupStore{tf: tf, from: directCutoff, until: directCutoff.Add(10 * 24 * time.Hour)}
			chart := &directChart{failed: chartapi.FillRateLimited}
			if _, _, err := RevealQuiz(context.Background(), store, nil, chart, nil, 1); err == nil || !strings.HasPrefix(err.Error(), codeUpstream) || store.revealed {
				t.Fatalf("reveal: err = %v, written = %v", err, store.revealed)
			}
			// The same reveal goes through once the fetch does.
			chart.failed = ""
			if _, _, err := RevealQuiz(context.Background(), store, nil, chart, nil, 1); err != nil || !store.revealed {
				t.Fatalf("retried reveal: err = %v", err)
			}

			quiz := &comparisonQuizFixture{}
			h, err := NewHandler(Options{Profile: "retro", Quiz: quiz, Chart: &directChart{failed: chartapi.FillTimeout}})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{QuizWriter: "writer-a"})))
			}))
			t.Cleanup(srv.Close)
			args := syntheticQuizSave()
			args["tf"], args["cutoff_at"] = tf, directCutoff.Format(time.RFC3339)
			tr := (&retroServer{mcp: srv, logs: &bytes.Buffer{}}).call(t, "quiz_question_save", args)
			// A read failure is no fault of the writer's: it is not counted as a refusal.
			if !tr.IsError || !strings.HasPrefix(tr.text(), codeUpstream+" · ") || len(quiz.questions) != 0 || len(quiz.refused) != 0 {
				t.Fatalf("save = %q, saved = %d, refusals = %v", tr.text(), len(quiz.questions), quiz.refused)
			}
		})
	}
}
