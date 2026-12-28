package quizprefill

import (
	"context"
	"errors"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

var cutoff = time.Date(2026, 5, 20, 13, 0, 0, 0, time.UTC)

func question(id int64, symbol, tf string) predictions.QuizDetail {
	return predictions.QuizDetail{Question: predictions.QuizQuestionRow{ID: id, Symbol: symbol, TF: tf, CutoffAt: cutoff}}
}

type fakeQuestions struct {
	details []predictions.QuizDetail
}

func (f fakeQuestions) ListQuizQuestions(_ context.Context, filter predictions.QuizFilter) ([]predictions.QuizSummary, error) {
	if filter != (predictions.QuizFilter{Limit: predictions.MaxListLimit}) {
		return nil, errors.New("wrong list filter")
	}
	rows := make([]predictions.QuizSummary, len(f.details))
	for i, d := range f.details {
		rows[i].ID = d.Question.ID
	}
	return rows, nil
}

func (f fakeQuestions) QuizQuestionByID(_ context.Context, id int64) (predictions.QuizDetail, error) {
	for _, d := range f.details {
		if d.Question.ID == id {
			return d, nil
		}
	}
	return predictions.QuizDetail{}, errors.New("unknown question")
}

type barsFunc func(context.Context, chartapi.Query) (chartapi.Response, error)

func (f barsFunc) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	return f(ctx, q)
}

func bars(q chartapi.Query, missing int) chartapi.Response {
	resp := chartapi.Response{WriteMode: "write", Fill: chartapi.FillNone}
	if missing > 0 {
		resp.Fill = chartapi.FillSkipped
	}
	step := time.Minute
	if q.Interval == chartapi.Interval1d {
		step = 24 * time.Hour
	}
	for at := q.From; at.Before(q.To); at = at.Add(step) {
		status := chartapi.StatusConfirmed
		if missing > 0 {
			missing--
			status = chartapi.StatusNotCollected
		}
		resp.Bars = append(resp.Bars, chartapi.BarStatus{Time: at, Status: status})
	}
	return resp
}

type fixture struct {
	runner   Runner
	waits    []time.Duration
	queries  []chartapi.Query
	progress int
}

func newFixture(t *testing.T, f barsFunc, details ...predictions.QuizDetail) *fixture {
	t.Helper()
	if len(details) == 0 {
		details = append(details, question(1, "UPBIT:BTCKRW", "15m"))
	}
	x := &fixture{}
	var active atomic.Int32
	x.runner = Runner{
		Questions: fakeQuestions{details},
		Source: barsFunc(func(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
			n := active.Add(1)
			defer active.Add(-1)
			if n != 1 {
				t.Error("overlapping chart requests")
				return chartapi.Response{}, errors.New("concurrent request")
			}
			if ctx.Err() != nil {
				t.Error("started a request after cancellation")
			}
			x.queries = append(x.queries, q)
			return f(ctx, q)
		}),
		Now: func() time.Time { return cutoff.Add(24 * time.Hour) },
		Wait: func(ctx context.Context, d time.Duration) error {
			x.waits = append(x.waits, d)
			return ctx.Err()
		},
		Progress: func(string, chartapi.Interval) { x.progress++ },
	}
	return x
}

func (x *fixture) run(t *testing.T, ctx context.Context, opts Options) Report {
	t.Helper()
	r, err := x.runner.Run(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range r.Series {
		total := s.Stored + s.Filled + s.Unfinished + s.Failed + s.Skipped + s.NotReached
		if s.ToFill != nil {
			total += *s.ToFill
		}
		if total != s.Windows {
			t.Fatalf("window counts do not add up: %+v", s)
		}
	}
	return r
}

var options = Options{Pause: 5 * time.Second, MaxWindows: 200}

func TestPlanUnionsQuizRangesAndUsesUTCWindows(t *testing.T) {
	daily := question(4, "UPBIT:BTCKRW", "1d")
	daily.Question.CutoffAt = time.Unix(20_010*86_400, 0).UTC()
	earlier := question(2, "UPBIT:BTCKRW", "15m")
	earlier.Question.CutoffAt = cutoff.Add(-100 * time.Hour)
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if !q.NoFill {
			t.Error("dry run sent a filling request")
		}
		return bars(q, 1), nil
	},
		question(1, "UPBIT:BTCKRW", "15m"),
		earlier,
		daily,
		question(5, "BINANCE:BTCUSDT", "15m"),
		question(6, "NASDAQ:AAPL", "1h"),
		question(8, "KRX:005930", "1d"),
		question(7, "BINANCE:BTCUSDT", "1w"),
	)
	opts := options
	opts.DryRun = true
	r := f.run(t, context.Background(), opts)
	if len(r.Series) != 3 || r.Questions != 7 || r.SkippedQuestions != 3 || r.Truncated ||
		r.Series[0].Symbol != "BINANCE:BTCUSDT" || r.Series[1].Symbol != "UPBIT:BTCKRW" ||
		r.Series[1].Interval != chartapi.Interval1d || r.Series[2].Interval != chartapi.Interval1m {
		t.Fatalf("report = %+v", r)
	}
	for _, s := range r.Series {
		if *s.ToFill != s.Windows {
			t.Fatalf("dry run series = %+v", s)
		}
	}
	// The earlier question's history starts earlier, the other one ends later.
	wantFrom := earlier.Question.CutoffAt.Add(-520 * 15 * time.Minute)
	wantEnd := cutoff
	dayEnd := daily.Question.CutoffAt
	dayFrom := dayEnd.Add(-520 * 24 * time.Hour)
	seenDaily := dayEnd
	for _, q := range f.queries {
		if q.Venue != "upbit" {
			continue
		}
		if q.Interval == chartapi.Interval1d {
			if q.To != seenDaily || q.From.Before(dayFrom) || q.To.Sub(q.From) > chartapi.MaxSpan(chartapi.Series{Market: q.Market, Venue: q.Venue}, 24*time.Hour) ||
				q.From != dayFrom && int64(q.From.Unix())%int64(chartapi.MaxSpan(chartapi.Series{Market: q.Market, Venue: q.Venue}, 24*time.Hour)/time.Second) != 0 {
				t.Fatalf("daily window = %+v", q)
			}
			seenDaily = q.From
			continue
		}
		if q.To != wantEnd || q.From.Before(wantFrom) || q.To.Sub(q.From) > 24*time.Hour ||
			q.From != wantFrom && q.From != q.From.Truncate(24*time.Hour) {
			t.Fatalf("non-contiguous, overlapping or misaligned minute window = %+v, want end %s", q, wantEnd)
		}
		wantEnd = q.From
	}
	if wantEnd != wantFrom || seenDaily != dayFrom || len(f.waits) != 0 || f.progress != 0 {
		t.Fatalf("reached %s and %s; waits %v; progress %d", wantEnd, seenDaily, f.waits, f.progress)
	}
	if r.Series[1].Windows != 2 {
		t.Fatalf("daily windows = %d, want 2", r.Series[1].Windows)
	}
}

func TestPlanKeepsDisjointWindowsAndReportsListLimit(t *testing.T) {
	c := cutoff.Truncate(24 * time.Hour)
	spans := []span{
		{c.Add(time.Hour), c.Add(2 * time.Hour)},
		{c.Add(3 * time.Hour), c.Add(4 * time.Hour)},
	}
	if got := splitWindows(slices.Clone(spans), 24*time.Hour); !slices.Equal(got, []span{spans[1], spans[0]}) {
		t.Fatalf("disjoint windows = %v", got)
	}
	details := make([]predictions.QuizDetail, predictions.MaxListLimit)
	for i := range details {
		details[i] = question(int64(i+1), "NASDAQ:AAPL", "1h")
	}
	f := newFixture(t, func(context.Context, chartapi.Query) (chartapi.Response, error) {
		t.Fatal("unsupported questions reached chart source")
		return chartapi.Response{}, nil
	}, details...)
	r := f.run(t, context.Background(), options)
	if !r.Truncated || r.Questions != len(details) || r.SkippedQuestions != len(details) || len(r.Series) != 0 {
		t.Fatalf("report = %+v", r)
	}
}

func TestStoredAndNonWriteSeries(t *testing.T) {
	for _, mode := range []string{"write", "dry", "shadow", "private upstream mode"} {
		t.Run(mode, func(t *testing.T) {
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if !q.NoFill {
					t.Error("unexpected fill")
				}
				resp := bars(q, 0)
				if mode != "write" && q.To != cutoff {
					resp = bars(q, 1)
				}
				resp.WriteMode = mode
				return resp, nil
			})
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			wantCalls, wantStored, modeOut := s.Windows, s.Windows, mode
			if mode != "write" {
				wantCalls, wantStored = 2, 1
			}
			if mode == "private upstream mode" {
				modeOut = ""
			}
			if s.Stored != wantStored || s.WriteMode != modeOut || len(f.queries) != wantCalls ||
				len(f.waits) != 0 || f.progress != 0 || r.Stopped != "" || r.Failed() {
				t.Fatalf("report = %+v, calls = %d, waits = %v", r, len(f.queries), f.waits)
			}
		})
	}
}

func TestFillsChecksAndResumesAtLimit(t *testing.T) {
	remaining := map[time.Time]int{
		cutoff: 3, cutoff.Truncate(24 * time.Hour): 3, cutoff.Truncate(24 * time.Hour).Add(-24 * time.Hour): 3,
	}
	var steps []string
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if q.NoFill {
			steps = append(steps, "probe")
			return bars(q, remaining[q.To]), nil
		}
		steps = append(steps, "fill")
		remaining[q.To] = 0
		return chartapi.Response{Fill: chartapi.FillOK, WriteMode: "write", Inserted: 3}, nil
	})
	opts := options
	opts.MaxWindows = 1
	wait := f.runner.Wait
	f.runner.Wait = func(ctx context.Context, d time.Duration) error {
		steps = append(steps, "pause")
		return wait(ctx, d)
	}
	for i := 0; i < 2; i++ {
		f.queries, f.waits, f.progress, steps = nil, nil, 0, nil
		r := f.run(t, context.Background(), opts)
		s := r.Series[0]
		if s.Filled != 1 || s.Stored != i || s.Inserted != 3 || s.Unstored != 0 ||
			r.Stopped != "max_windows" || r.Failed() || f.progress != 1 || !slices.Equal(f.waits, []time.Duration{opts.Pause}) {
			t.Fatalf("run %d = %+v, waits = %v, progress = %d", i, r, f.waits, f.progress)
		}
		wantTo := cutoff
		if i == 1 {
			wantTo = cutoff.Truncate(24 * time.Hour)
		}
		if len(f.queries) != i+3 || f.queries[i].To != wantTo {
			t.Fatalf("requests = %+v", f.queries)
		}
		if !slices.Equal(steps[i:], []string{"probe", "fill", "pause", "probe"}) {
			t.Fatalf("execution order = %v", steps)
		}
		probe := f.queries[i]
		fill := probe
		fill.NoFill = false
		if !probe.NoFill || !slices.Equal(f.queries[i:], []chartapi.Query{probe, fill, probe}) {
			t.Fatalf("request order = %+v", f.queries)
		}
	}
}

func TestUnstoredAndUnfinishedWindows(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		resp                 chartapi.Response
		unstored, unfinished int
	}{
		{"ok with no-trade minutes still not collected", chartapi.Response{Fill: chartapi.FillOK, Inserted: 1}, 2, 0},
		{"partial", chartapi.Response{Fill: chartapi.FillPartial, Inserted: 1}, 0, 1},
		{"continuing", chartapi.Response{Fill: chartapi.FillOK, Continuing: true, Inserted: 1}, 0, 1},
		{"timeout while still running", chartapi.Response{Fill: chartapi.FillTimeout, Continuing: true, Inserted: 1}, 0, 1},
		{"rate limited but still queued", chartapi.Response{Fill: chartapi.FillRateLimited, Continuing: true, Inserted: 1}, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := true
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if q.To != cutoff {
					return bars(q, 0), nil
				}
				if !q.NoFill {
					before = false
					return tc.resp, nil
				}
				if before {
					return bars(q, 3), nil
				}
				return bars(q, 2), nil
			})
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			if r.Failed() || r.Stopped != "" || s.Unstored != tc.unstored || s.Filled != 1-tc.unfinished ||
				s.Unfinished != tc.unfinished || s.Stored != s.Windows-1 || s.Inserted != 1 || f.progress != 1 ||
				!slices.Equal(f.waits, []time.Duration{options.Pause}) {
				t.Fatalf("report = %+v; waits = %v", r, f.waits)
			}
		})
	}
}

func TestRetriesFailureStatesAndErrors(t *testing.T) {
	for _, tc := range []struct {
		name string
		resp chartapi.Response
		err  error
	}{
		{"rate_limited", chartapi.Response{Fill: chartapi.FillRateLimited}, nil},
		{"busy", chartapi.Response{Fill: chartapi.FillBusy}, nil},
		{"timeout", chartapi.Response{Fill: chartapi.FillTimeout}, nil},
		{"write error while still running", chartapi.Response{Fill: chartapi.FillTimeout, Continuing: true, WriteError: true}, nil},
		{"error", chartapi.Response{Fill: chartapi.FillErrorState}, nil},
		{"unavailable", chartapi.Response{Fill: chartapi.FillUnavailable}, nil},
		{"write error", chartapi.Response{Fill: chartapi.FillOK, WriteError: true}, nil},
		{"transport error", chartapi.Response{}, errors.New("private upstream error")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if q.To != cutoff {
					return bars(q, 0), nil
				}
				if q.NoFill {
					return bars(q, 1), nil
				}
				return tc.resp, tc.err
			})
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			if !r.Failed() || r.Stopped != "" || s.Failed != 1 || s.Stored != s.Windows-1 ||
				len(f.queries) != s.Windows+5 || f.progress != 1 ||
				!slices.Equal(f.waits, []time.Duration{options.Pause, retryPause, options.Pause}) {
				t.Fatalf("report = %+v, calls = %d, waits = %v", r, len(f.queries), f.waits)
			}
			probe := f.queries[0]
			fill := probe
			fill.NoFill = false
			if !probe.NoFill || !slices.Equal(f.queries[:6], []chartapi.Query{probe, fill, probe, probe, fill, probe}) {
				t.Fatalf("requests = %+v", f.queries[:6])
			}
		})
	}
}

func TestFillRequestTimeoutThenCompleteCountsFilled(t *testing.T) {
	for _, tc := range []struct {
		name  string
		resp  chartapi.Response
		err   error
		saved time.Duration // the pause during which the bars are saved
		waits []time.Duration
	}{
		{"timeout state, saved before the retry", chartapi.Response{Fill: chartapi.FillTimeout}, nil,
			retryPause, []time.Duration{options.Pause, retryPause}},
		{"request timeout, saved before the retry", chartapi.Response{}, context.DeadlineExceeded,
			retryPause, []time.Duration{options.Pause, retryPause}},
		{"timeout state, saved before the check", chartapi.Response{Fill: chartapi.FillTimeout}, nil,
			options.Pause, []time.Duration{options.Pause}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			missing := 1
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if q.To != cutoff {
					return bars(q, 0), nil
				}
				if !q.NoFill {
					return tc.resp, tc.err
				}
				return bars(q, missing), nil
			})
			wait := f.runner.Wait
			f.runner.Wait = func(ctx context.Context, d time.Duration) error {
				if d == tc.saved {
					missing = 0
				}
				return wait(ctx, d)
			}
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			if r.Failed() || s.Filled != 1 || s.Stored != s.Windows-1 || s.Failed != 0 || f.progress != 1 || !slices.Equal(f.waits, tc.waits) {
				t.Fatalf("report = %+v, waits = %v", r, f.waits)
			}
		})
	}
}

func TestStillRunningFillsDoNotStopTheRun(t *testing.T) {
	for _, tc := range []struct {
		name       string
		continuing bool
		stopped    string
	}{{"still running", true, ""}, {"terminal timeout", false, "failures"}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if q.NoFill {
					return bars(q, 1), nil
				}
				return chartapi.Response{Fill: chartapi.FillTimeout, Continuing: tc.continuing}, nil
			})
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			unfinished, failed := s.Windows, 0
			if !tc.continuing {
				unfinished, failed = 0, 3
			}
			if r.Stopped != tc.stopped || r.Failed() == tc.continuing || s.Windows <= 3 ||
				s.Unfinished != unfinished || s.Failed != failed || f.progress != unfinished+failed {
				t.Fatalf("report = %+v", r)
			}
		})
	}
}

func TestThreeConsecutiveFailuresStopAndStoredResets(t *testing.T) {
	var visited []time.Time
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if !q.NoFill {
			t.Error("probe failure led to a filling request")
		}
		if len(visited) == 0 || visited[len(visited)-1] != q.To {
			visited = append(visited, q.To)
		}
		if len(visited) == 3 {
			return bars(q, 0), nil
		}
		return chartapi.Response{}, errors.New("private probe error")
	})
	r := f.run(t, context.Background(), options)
	s := r.Series[0]
	if r.Stopped != "failures" || !r.Failed() || s.Failed != 5 || s.Stored != 1 || s.NotReached != s.Windows-6 ||
		len(f.queries) != 11 || len(f.waits) != 5 || f.progress != 0 {
		t.Fatalf("report = %+v, calls = %d, waits = %v", r, len(f.queries), f.waits)
	}
	for _, wait := range f.waits {
		if wait != retryPause {
			t.Errorf("wait = %s", wait)
		}
	}
}

func TestCancelDuringFillPreventsVerificationAndRetry(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if q.NoFill {
			return bars(q, 1), nil
		}
		cancel()
		return chartapi.Response{Fill: chartapi.FillOK, Inserted: 1}, nil
	})
	r := f.run(t, ctx, options)
	s := r.Series[0]
	if !r.Failed() || r.Stopped != "cancelled" || s.NotReached != s.Windows || s.Inserted != 1 || len(f.queries) != 2 || f.progress != 1 {
		t.Fatalf("report = %+v, calls = %d", r, len(f.queries))
	}
}

// formingLast answers a window complete but for its newest slot, still forming.
func formingLast(q chartapi.Query) chartapi.Response {
	resp := bars(q, 0)
	resp.Bars[len(resp.Bars)-1].Status = chartapi.StatusForming
	return resp
}

// A stored row that was never closed stays forming. Fillwire counts it as held,
// so it answers the filling request with none and leaves the row as it is.
func TestStaleFormingGapIsFilledAndCountsUnstored(t *testing.T) {
	for _, state := range []chartapi.FillState{chartapi.FillNone, chartapi.FillOK} {
		t.Run(string(state), func(t *testing.T) {
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if q.To != cutoff {
					return bars(q, 0), nil
				}
				if !q.NoFill {
					return chartapi.Response{Fill: state, WriteMode: "write"}, nil
				}
				return formingLast(q), nil
			})
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			if r.Failed() || r.Stopped != "" || s.Filled != 1 || s.Unstored != 1 || s.Stored != s.Windows-1 || f.progress != 1 {
				t.Fatalf("report = %+v, progress = %d", r, f.progress)
			}
			dry := options
			dry.DryRun = true
			if r := f.run(t, context.Background(), dry); *r.Series[0].ToFill != 1 {
				t.Fatalf("dry run = %+v", r)
			}
		})
	}
}

func TestJustEndedSlotInsideSettleMarginIsNotAskedFor(t *testing.T) {
	for _, tc := range []struct {
		name    string
		now     time.Time
		filling int
	}{
		{"inside the margin", cutoff.Add(time.Second), 0},
		{"past the deadline", cutoff.Add(2 * time.Second), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				if q.To != cutoff {
					return bars(q, 0), nil
				}
				if !q.NoFill {
					return chartapi.Response{Fill: chartapi.FillOK, WriteMode: "write"}, nil
				}
				return formingLast(q), nil
			})
			f.runner.Now = func() time.Time { return tc.now }
			r := f.run(t, context.Background(), options)
			s := r.Series[0]
			if s.Filled != tc.filling || s.Unstored != tc.filling || s.Stored != s.Windows-tc.filling || f.progress != tc.filling {
				t.Fatalf("report = %+v, progress = %d", r, f.progress)
			}
		})
	}
}

func TestMissingCountsOnlyPastSettledSlots(t *testing.T) {
	midnight := cutoff.Truncate(24 * time.Hour)
	const C, N, F = chartapi.StatusConfirmed, chartapi.StatusNoTrade, chartapi.StatusForming
	for _, tc := range []struct {
		name     string
		interval chartapi.Interval
		now      time.Time
		// statuses of the slots before midnight, oldest first; "" is absent.
		slots []chartapi.Status
		want  int
	}{
		{"confirmed and no_trade are present", chartapi.Interval1m, midnight.Add(time.Hour), []chartapi.Status{C, N, C}, 0},
		{"stale forming is missing", chartapi.Interval1m, midnight.Add(time.Hour), []chartapi.Status{C, F, C}, 1},
		{"absent is missing", chartapi.Interval1m, midnight.Add(time.Hour), []chartapi.Status{C, "", N}, 1},
		{"just ended forming is not expected", chartapi.Interval1m, midnight.Add(time.Second), []chartapi.Status{C, C, F}, 0},
		{"just ended bar does not offset a gap", chartapi.Interval1m, midnight.Add(time.Second), []chartapi.Status{C, "", C}, 1},
		{"deadline reached", chartapi.Interval1m, midnight.Add(2 * time.Second), []chartapi.Status{C, C, F}, 1},
		{"day is final at its close", chartapi.Interval1d, midnight, []chartapi.Status{C, C, F}, 1},
		{"day still open", chartapi.Interval1d, midnight.Add(-time.Second), []chartapi.Status{C, C, F}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := time.Minute
			if tc.interval == chartapi.Interval1d {
				step = 24 * time.Hour
			}
			q := chartapi.Query{From: midnight.Add(-time.Duration(len(tc.slots)) * step), To: midnight, Interval: tc.interval}
			var resp chartapi.Response
			for i, status := range tc.slots {
				if status != "" {
					at := q.From.Add(time.Duration(i) * step)
					// A bar sent twice counts once.
					resp.Bars = append(resp.Bars, chartapi.BarStatus{Time: at, Status: status}, chartapi.BarStatus{Time: at, Status: status})
				}
			}
			if missing := missingClosed(q, resp, tc.now); missing != tc.want {
				t.Fatalf("missing = %d, want %d", missing, tc.want)
			}
		})
	}
}

// threeSeries plans two symbols and both intervals, so that a resume position
// has series before and after it.
func threeSeries() []predictions.QuizDetail {
	return []predictions.QuizDetail{
		question(1, "UPBIT:BTCKRW", "15m"), question(2, "UPBIT:BTCKRW", "1d"), question(3, "BINANCE:BTCUSDT", "15m"),
	}
}

// planned lists every window of the plan in the order a run works on them.
func planned(t *testing.T, details ...predictions.QuizDetail) []Token {
	t.Helper()
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		return bars(q, 0), nil
	}, details...)
	f.run(t, context.Background(), options)
	tokens := make([]Token, len(f.queries))
	for i, q := range f.queries {
		tokens[i] = queryToken(q)
	}
	return tokens
}

func queryToken(q chartapi.Query) Token {
	symbol := "BINANCE:" + q.Symbol
	if q.Venue == "upbit" {
		symbol = "UPBIT:BTCKRW"
	}
	return Token{Symbol: symbol, Interval: q.Interval, From: q.From}
}

func parse(t *testing.T, text string) Token {
	t.Helper()
	token, err := ParseToken(text)
	if err != nil {
		t.Fatalf("token %q: %v", text, err)
	}
	return token
}

func skippedWindows(r Report) (n int) {
	for _, s := range r.Series {
		n += s.Skipped
	}
	return n
}

func TestBoundedRunsReachEveryWindowPastUnstoredMinutes(t *testing.T) {
	want := planned(t, threeSeries()...)
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if q.NoFill {
			return bars(q, 1), nil // every window keeps one bar unstored
		}
		return chartapi.Response{Fill: chartapi.FillOK, WriteMode: "write"}, nil
	}, threeSeries()...)
	opts := options
	opts.MaxWindows = 1
	var reached []Token
	for {
		f.queries = nil
		r := f.run(t, context.Background(), opts)
		if len(f.queries) != 3 || f.queries[1].NoFill || r.Failed() || r.Stopped != "max_windows" || skippedWindows(r) != len(reached) {
			t.Fatalf("run %d = %+v, requests = %+v", len(reached), r, f.queries)
		}
		reached = append(reached, queryToken(f.queries[1]))
		if r.Next == "" {
			break
		}
		if len(reached) >= len(want) {
			t.Fatalf("still going after %d windows: next = %q", len(reached), r.Next)
		}
		opts.Resume = parse(t, r.Next)
	}
	if len(want) < 4 || !slices.Equal(reached, want) {
		t.Fatalf("reached %v, want %v", reached, want)
	}
}

func TestNextNamesTheFirstFailingWindow(t *testing.T) {
	want := planned(t, threeSeries()...)
	// Window 0 fails alone, 1 is stored, 2, 3 and 4 fail in a row.
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if i := slices.Index(want, queryToken(q)); i == 0 || i > 1 {
			return chartapi.Response{}, errors.New("private probe error")
		}
		return bars(q, 0), nil
	}, threeSeries()...)
	r := f.run(t, context.Background(), options)
	if r.Stopped != "failures" || r.Next != want[2].String() {
		t.Fatalf("report = %+v, want next %s", r, want[2])
	}
	opts := options
	opts.Resume = parse(t, r.Next)
	f.queries = nil
	r = f.run(t, context.Background(), opts)
	if r.Stopped != "failures" || r.Next != want[2].String() || skippedWindows(r) != 2 || queryToken(f.queries[0]) != want[2] {
		t.Fatalf("resumed = %+v", r)
	}
}

func TestNextNamesTheWindowBeingWorkedOnAtCancel(t *testing.T) {
	want := planned(t, threeSeries()...)
	secondSeries := slices.IndexFunc(want, func(w Token) bool { return w.Symbol == "UPBIT:BTCKRW" })
	// Inside a series, and on the first window after a series boundary.
	for _, at := range []int{1, secondSeries} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
			if queryToken(q) != want[at] {
				return bars(q, 0), nil
			}
			if q.NoFill {
				return bars(q, 1), nil
			}
			cancel()
			return chartapi.Response{Fill: chartapi.FillOK}, nil
		}, threeSeries()...)
		r := f.run(t, ctx, options)
		if r.Stopped != "cancelled" || r.Next != want[at].String() {
			t.Fatalf("report = %+v, want next %s", r, want[at])
		}
		// Cancel between windows: the next one is the first not finished with.
		ctx, cancel = context.WithCancel(context.Background())
		defer cancel()
		f = newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
			if q.NoFill && queryToken(q) != want[at-1] {
				return bars(q, 0), nil
			}
			if q.NoFill {
				return bars(q, 1), nil
			}
			return chartapi.Response{Fill: chartapi.FillOK, WriteMode: "write"}, nil
		}, threeSeries()...)
		f.runner.Progress = func(string, chartapi.Interval) { cancel() }
		r = f.run(t, ctx, options)
		if r.Stopped != "cancelled" || r.Next != want[at-1].String() {
			t.Fatalf("report = %+v, want next %s", r, want[at-1])
		}
	}
}

func TestCancelBeforeAnyWindowKeepsTheResumeToken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	f := newFixture(t, func(context.Context, chartapi.Query) (chartapi.Response, error) {
		t.Fatal("asked after cancellation")
		return chartapi.Response{}, nil
	})
	opts := options
	if r := f.run(t, ctx, opts); r.Stopped != "cancelled" || r.Next != "" {
		t.Fatalf("report = %+v", r)
	}
	opts.Resume = Token{Symbol: "UPBIT:BTCKRW", Interval: chartapi.Interval1m, From: cutoff.Truncate(24 * time.Hour)}
	if r := f.run(t, ctx, opts); r.Stopped != "cancelled" || r.Next != opts.Resume.String() {
		t.Fatalf("report = %+v", r)
	}
}

// New questions change the plan, so a token may name a window that left it.
func TestResumeAtAWindowThatLeftThePlan(t *testing.T) {
	want := planned(t, threeSeries()...)
	first := func(symbol string, interval chartapi.Interval) int {
		return slices.IndexFunc(want, func(w Token) bool { return w.Symbol == symbol && w.Interval == interval })
	}
	upbit := first("UPBIT:BTCKRW", chartapi.Interval1m)
	daily := first("UPBIT:BTCKRW", chartapi.Interval1d)
	moved := want[upbit+2]
	moved.From = moved.From.Add(time.Hour)
	for _, tc := range []struct {
		name  string
		token Token
		start int
	}{
		{"window start moved", moved, upbit + 2},
		{"series not planned", Token{Symbol: "BINANCE:ETHUSDT", Interval: chartapi.Interval1m, From: cutoff}, daily},
		{"older than its series", Token{Symbol: "BINANCE:BTCUSDT", Interval: chartapi.Interval1m, From: time.Unix(0, 0).UTC()}, daily},
		{"past the last series", Token{Symbol: "UPBIT:ETHKRW", Interval: chartapi.Interval1m, From: cutoff}, len(want)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
				return bars(q, 0), nil
			}, threeSeries()...)
			opts := options
			opts.Resume = parse(t, tc.token.String())
			r := f.run(t, context.Background(), opts)
			if r.Stopped != "" || r.Next != "" || skippedWindows(r) != tc.start || len(f.queries) != len(want)-tc.start {
				t.Fatalf("report = %+v, requests = %d, want start %d", r, len(f.queries), tc.start)
			}
			if len(f.queries) != 0 && queryToken(f.queries[0]) != want[tc.start] {
				t.Fatalf("started at %v, want %v", queryToken(f.queries[0]), want[tc.start])
			}
		})
	}
}

func TestParseToken(t *testing.T) {
	const text = "UPBIT:BTCKRW/1m/2026-05-20T00:00:00Z"
	want := Token{Symbol: "UPBIT:BTCKRW", Interval: chartapi.Interval1m, From: time.Date(2026, 5, 20, 0, 0, 0, 0, time.UTC)}
	if got := parse(t, text); got != want || got.String() != text {
		t.Fatalf("token = %+v", got)
	}
	for _, bad := range []string{
		"", "next", "UPBIT:BTCKRW", "UPBIT:BTCKRW/1m", text + "/x", " " + text,
		"NASDAQ:AAPL/1m/2026-05-20T00:00:00Z", "/1m/2026-05-20T00:00:00Z",
		"UPBIT:BTCKRW/1h/2026-05-20T00:00:00Z", "UPBIT:BTCKRW/1m/2026-05-20",
		"UPBIT:BTCKRW/1m/2026-05-20T00:00:00+09:00", "UPBIT:BTCKRW/1m/2026-05-20T00:00:00.5Z",
	} {
		if got, err := ParseToken(bad); err == nil {
			t.Errorf("%q was read as %+v", bad, got)
		}
	}
}

func TestQuizPrefillSkipsAQuestionArchivedAfterListing(t *testing.T) {
	archived := question(2, "BINANCE:ETHUSDT", "15m")
	archived.Archive = &predictions.QuizArchiveState{Reason: "repeat"}
	f := newFixture(t, func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		return bars(q, 0), nil
	}, question(1, "UPBIT:BTCKRW", "15m"), archived)
	report := f.run(t, t.Context(), options)
	if len(report.Series) != 1 || report.Series[0].Symbol != "UPBIT:BTCKRW" || report.SkippedQuestions != 1 {
		t.Fatalf("prefill planned the archived question: %+v", report)
	}
}

// A Binance or Upbit 1h, 4h or 12h chart reads bars nothing stores, so there
// is nothing to fill: no window, and a count of its own. Their 15m still fills
// minutes.
func TestPlanSkipsCryptoHourQuestionsAsNeedingNoFill(t *testing.T) {
	stored := func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		if q.Interval != chartapi.Interval1m {
			t.Errorf("asked %s bars", q.Interval)
		}
		return bars(q, 0), nil
	}
	for _, symbol := range []string{"BINANCE:BTCUSDT", "UPBIT:BTCKRW"} {
		for _, tf := range []string{"1h", "4h", "12h"} {
			f := newFixture(t, stored, question(1, symbol, tf))
			r := f.run(t, t.Context(), options)
			if r.NoFillQuestions != 1 || r.SkippedQuestions != 0 || len(r.Series) != 0 || len(f.queries) != 0 {
				t.Fatalf("%s %s: report = %+v, requests = %d", symbol, tf, r, len(f.queries))
			}
		}
		f := newFixture(t, stored, question(1, symbol, "15m"))
		r := f.run(t, t.Context(), options)
		if r.NoFillQuestions != 0 || len(r.Series) != 1 || r.Series[0].Interval != chartapi.Interval1m || r.Series[0].Windows == 0 || len(f.queries) == 0 {
			t.Fatalf("%s 15m: report = %+v", symbol, r)
		}
	}
}
