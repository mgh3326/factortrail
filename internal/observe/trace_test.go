package observe_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/mgh3326/factortrail/internal/observe"
)

// newTracingReporter is newReporter with tracing on at the given rate.
func newTracingReporter(t *testing.T, rec *recorder, rate float64) *observe.Errors {
	t.Helper()
	e, err := observe.NewErrors(observe.SentryOptions{
		DSN:              synthDSN,
		Release:          "test-revision",
		Redact:           []string{synthPath, synthBase, synthEmail},
		TracesSampleRate: rate,
		Transport:        rec,
	})
	if err != nil || e == nil {
		t.Fatalf("NewErrors = %v, %v; want a reporter", e, err)
	}
	return e
}

// transactions returns the transaction events the recorder kept.
func transactions(rec *recorder) []*sentry.Event {
	var out []*sentry.Event
	for _, ev := range rec.sent() {
		if ev.Type == "transaction" {
			out = append(out, ev)
		}
	}
	return out
}

func spanNamed(ev *sentry.Event, op string) *sentry.Span {
	for _, s := range ev.Spans {
		if s.Op == op {
			return s
		}
	}
	return nil
}

func TestBoardRouteNamesLatestStatus(t *testing.T) {
	if got := observe.BoardRoute("/latest-status"); got != "/latest-status" {
		t.Fatalf("BoardRoute(/latest-status) = %q, want /latest-status", got)
	}
}

// The chart panel and its 30 s poll are board routes with their own labels,
// not "other" (hk 8880).
func TestBoardRouteNamesTheChartRoutes(t *testing.T) {
	for _, path := range []string{"/symbol/chart", "/symbol/chart/data"} {
		if got := observe.BoardRoute(path); got != path {
			t.Fatalf("BoardRoute(%s) = %q, want %s", path, got, path)
		}
	}
	if got := observe.BoardRoute("/symbol/chart/other"); got != "other" {
		t.Fatalf("BoardRoute(/symbol/chart/other) = %q, want other", got)
	}
}

// The chart's two AT reads are stages of their own in Server-Timing.
func TestChartReadStagesAreNamed(t *testing.T) {
	h := observe.Instrument(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, bars := observe.Start(r.Context(), observe.StageChartBars)
		bars.Query(11)
		bars.End()
		_, pivots := observe.Start(r.Context(), observe.StageChartPivots)
		pivots.Query(4)
		pivots.End()
		_, _ = w.Write([]byte("{}"))
	}), observe.NewMetrics(), nil, observe.BoardRoute)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-BTC", nil))
	timing := rr.Header().Get("Server-Timing")
	for _, want := range []string{"chart.bars;dur=", "chart.pivots;dur="} {
		if !strings.Contains(timing, want) {
			t.Fatalf("Server-Timing %q lacks %q", timing, want)
		}
	}
	if strings.Contains(timing, "other") {
		t.Fatalf("Server-Timing %q names a stage as other", timing)
	}
}

// The board profile serves /mcp for board_page; its calls carry a fixed route
// label and a fixed tool label.
func TestBoardRouteNamesMCPAndToolLabelIsFixed(t *testing.T) {
	if got := observe.BoardRoute("/mcp"); got != "/mcp" {
		t.Fatalf("BoardRoute(/mcp) = %q, want /mcp", got)
	}
	m := observe.NewMetrics()
	m.ObserveTool("board_page", time.Millisecond, false)
	m.ObserveTool("board_page", time.Millisecond, true)
	var b strings.Builder
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	b.WriteString(rec.Body.String())
	for _, want := range []string{
		`factortrail_mcp_tool_calls_total{result="ok",tool="board_page"} 1`,
		`factortrail_mcp_tool_calls_total{result="error",tool="board_page"} 1`,
	} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("metrics output lacks %s", want)
		}
	}
}

// boardHandler stands in for the board: an auth stage, one scoring read that
// returns three rows, and a render stage, then the response.
func boardHandler(scoringFails bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, auth := observe.Start(r.Context(), observe.StageAuth)
		auth.End()
		_, read := observe.Start(r.Context(), observe.StageScoringRun)
		if scoringFails {
			read.Query(0)
		} else {
			read.Query(3)
		}
		read.End()
		_, render := observe.Start(r.Context(), observe.StageRender)
		render.End()
		_, _ = w.Write([]byte("<html>ok</html>"))
	})
}

func TestBoardRequestIsATransactionWithStageSpansAndCounts(t *testing.T) {
	rec := &recorder{}
	e := newTracingReporter(t, rec, 1)
	m := observe.NewMetrics()
	h := observe.Instrument(boardHandler(false), m, e, observe.BoardRoute)

	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/symbol?market=kr&symbol="+synthQueryRE, nil)
	req.Header.Set("X-Request-Id", "req-abc-12345678")
	h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if got := rr.Header().Get("X-Request-Id"); got != "req-abc-12345678" {
		t.Fatalf("X-Request-Id = %q, want the client's id echoed", got)
	}
	timing := rr.Header().Get("Server-Timing")
	for _, want := range []string{"auth;dur=", "scoring.run;dur=", "render;dur="} {
		if !strings.Contains(timing, want) {
			t.Fatalf("Server-Timing %q lacks %q", timing, want)
		}
	}

	e.Flush(time.Second)
	txs := transactions(rec)
	if len(txs) != 1 {
		t.Fatalf("sent %d transactions, want 1", len(txs))
	}
	tx := txs[0]
	assertClean(t, "board transaction", tx)
	if tx.Transaction != "GET /symbol" {
		t.Fatalf("transaction name = %q, want the route template", tx.Transaction)
	}
	if tx.Tags["route"] != "/symbol" || tx.Tags["request_id"] != "req-abc-12345678" {
		t.Fatalf("tags = %v", tx.Tags)
	}
	for _, op := range []string{observe.StageAuth, observe.StageScoringRun, observe.StageRender} {
		if spanNamed(tx, op) == nil {
			t.Fatalf("transaction has no %q span: %d spans", op, len(tx.Spans))
		}
	}
	read := spanNamed(tx, observe.StageScoringRun)
	if got := fmt.Sprint(read.Data["queries"]) + "/" + fmt.Sprint(read.Data["rows"]); got != "1/3" {
		t.Fatalf("scoring span queries/rows = %s, want 1/3", got)
	}
	if got := fmt.Sprint(tx.Extra["http.response.status_code"]) + "/" + fmt.Sprint(tx.Extra["http.response.body.size"]); got != "200/15" {
		t.Fatalf("status/body size = %s, want 200/15", got)
	}

	body := scrape(t, m)
	for _, want := range []string{
		`factortrail_http_requests_total{class="2xx",route="/symbol"} 1`,
		`factortrail_request_stage_duration_seconds_count{stage="scoring.run"} 1`,
		`factortrail_request_stage_duration_seconds_count{stage="render"} 1`,
		`factortrail_http_response_size_bytes_count{route="/symbol"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics lack %q", want)
		}
	}
	assertClean(t, "metrics output", body)
}

func TestFailedReadCountsAsAQueryWithNoRows(t *testing.T) {
	rec := &recorder{}
	e := newTracingReporter(t, rec, 1)
	h := observe.Instrument(boardHandler(true), observe.NewMetrics(), e, observe.BoardRoute)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	e.Flush(time.Second)
	read := spanNamed(transactions(rec)[0], observe.StageScoringRun)
	if got := fmt.Sprint(read.Data["queries"]) + "/" + fmt.Sprint(read.Data["rows"]); got != "1/0" {
		t.Fatalf("queries/rows = %s, want 1/0", got)
	}
}

func TestUnknownStageIsLabelledOther(t *testing.T) {
	m := observe.NewMetrics()
	h := observe.Instrument(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, st := observe.Start(r.Context(), "scoring.tok-"+synthToken)
		st.End()
	}), m, nil, observe.BoardRoute)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	body := scrape(t, m)
	if !strings.Contains(body, `factortrail_request_stage_duration_seconds_count{stage="other"} 1`) {
		t.Fatalf("unknown stage not labelled other:\n%s", body)
	}
	assertClean(t, "metrics output", body)
}

func TestHealthzIsCountedButNotTraced(t *testing.T) {
	rec := &recorder{}
	e := newTracingReporter(t, rec, 1)
	m := observe.NewMetrics()
	h := observe.Instrument(boardHandler(false), m, e, observe.BoardRoute)
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	e.Flush(time.Second)
	if n := len(transactions(rec)); n != 0 {
		t.Fatalf("healthz sent %d transactions, want none", n)
	}
	if !strings.Contains(scrape(t, m), `factortrail_http_requests_total{class="2xx",route="/healthz"} 1`) {
		t.Fatal("healthz is not counted")
	}
}

func TestClientRequestIDIsReplacedWhenItIsNotATokenAndScrubbed(t *testing.T) {
	rec := &recorder{}
	e := newTracingReporter(t, rec, 1)
	h := observe.Instrument(boardHandler(false), observe.NewMetrics(), e, observe.BoardRoute)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Request-Id", "not a token "+synthToken)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	got := rr.Header().Get("X-Request-Id")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(got) {
		t.Fatalf("X-Request-Id = %q, want a generated 32-hex id", got)
	}
	e.Flush(time.Second)
	assertClean(t, "transaction", transactions(rec)[0])
}

func TestTracingOffKeepsServerTimingAndSendsNoTransactions(t *testing.T) {
	rec := &recorder{}
	e := newTracingReporter(t, rec, 0)
	h := observe.Instrument(boardHandler(false), observe.NewMetrics(), e, observe.BoardRoute)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/", nil))
	if !strings.Contains(rr.Header().Get("Server-Timing"), "render;dur=") {
		t.Fatal("Server-Timing is missing with tracing off")
	}
	e.Flush(time.Second)
	if n := len(transactions(rec)); n != 0 {
		t.Fatalf("sent %d transactions with tracing off", n)
	}
}

func TestStageIsNilOutsideARequest(t *testing.T) {
	ctx, st := observe.Start(context.Background(), observe.StageRender)
	if st != nil || observe.StageFrom(ctx) != nil {
		t.Fatal("a stage opened outside a request is not nil")
	}
	st.Query(5)
	st.End()
}

func TestNoServerTimingWithoutStages(t *testing.T) {
	h := observe.Instrument(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("plain"))
	}), observe.NewMetrics(), nil, observe.MCPRoute)
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(http.MethodPost, "/mcp", nil))
	if v := rr.Header().Get("Server-Timing"); v != "" {
		t.Fatalf("Server-Timing = %q with no stages", v)
	}
	if rr.Header().Get("X-Request-Id") == "" {
		t.Fatal("no X-Request-Id on a response without stages")
	}
}

func TestBoardLatencySummary(t *testing.T) {
	m := observe.NewMetrics()
	h := observe.InstrumentBoard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		observe.CacheUsed(r.Context(), time.Now().Add(-time.Minute))
		outer := observe.ATWait(r.Context())
		inner := observe.ATWait(r.Context())
		outer()
		inner()
		w.WriteHeader(http.StatusOK)
	}), m, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	for range 3 {
		rr := httptest.NewRecorder()
		h.ServeHTTP(rr, httptest.NewRequest("GET", "/orders?detail=1", nil))
		if id := rr.Header().Get("X-Request-ID"); !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(id) {
			t.Errorf("generated request ID = %q", id)
		}
	}

	rr := httptest.NewRecorder()
	m.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
	body := rr.Body.String()
	for _, component := range []string{"total", "at_wait", "local", "cache_age"} {
		for _, want := range []string{
			fmt.Sprintf(`factortrail_board_route_seconds_count{component="%s",route="/orders"} 3`, component),
			fmt.Sprintf(`factortrail_board_route_seconds{component="%s",route="/orders",quantile="0.5"}`, component),
			fmt.Sprintf(`factortrail_board_route_seconds{component="%s",route="/orders",quantile="0.95"}`, component),
		} {
			if !strings.Contains(body, want) {
				t.Errorf("metrics missing %s", want)
			}
		}
	}
}

func TestBoardStreamCountsOnlyFirstEvent(t *testing.T) {
	m := observe.NewMetrics()
	count := func() string {
		rr := httptest.NewRecorder()
		m.Handler().ServeHTTP(rr, httptest.NewRequest("GET", "/metrics", nil))
		return rr.Body.String()
	}
	total := `factortrail_board_route_seconds_count{component="total",route="/events"} 1`
	h := observe.InstrumentBoard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(data string) {
			fmt.Fprint(w, data)
			if err := http.NewResponseController(w).Flush(); err != nil {
				t.Fatal(err)
			}
		}
		send(": connected\n\n")
		send(": heartbeat\n\n")
		if strings.Contains(count(), `component="total",route="/events"`) {
			t.Error("comments counted as an event")
		}
		if r.URL.Query().Has("disconnect") {
			return
		}
		send("event: run\ndata: {}\n\n")
		observe.FirstEvent(r.Context())
		if !strings.Contains(count(), total) {
			t.Error("event missing while stream still open")
		}
		observe.FirstEvent(r.Context())
	}), m, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/events?disconnect", nil))
	if strings.Contains(count(), `component="total",route="/events"`) {
		t.Fatal("disconnect without an event counted as an event")
	}
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/events", nil))
	if !strings.Contains(count(), total) {
		t.Fatal("stream emitted more or fewer than one sample")
	}
}

func promSeriesValue(body, series string) (float64, bool) {
	prefix := series + " "
	for line := range strings.SplitSeq(body, "\n") {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64)
			if err != nil {
				return 0, false
			}
			return v, true
		}
	}
	return 0, false
}

func requirePromValue(t *testing.T, body, series string, want float64) {
	t.Helper()
	got, ok := promSeriesValue(body, series)
	if !ok || got != want {
		t.Errorf("%s = %v (present %v), want %v\n%s", series, got, ok, want, body)
	}
}

func requirePromAbsent(t *testing.T, body, series string) {
	t.Helper()
	if got, ok := promSeriesValue(body, series); ok {
		t.Errorf("%s present with %v, want no sample", series, got)
	}
}

// Every stream enters the three HTTP series once when it closes, with the
// final status, whole duration and all bytes written. The board summary still
// samples at the first event only.
func TestBoardStreamHTTPMetricsAtClose(t *testing.T) {
	const (
		connected = ": connected\n\n"
		heartbeat = ": heartbeat\n\n"
		event     = "event: run\ndata: {}\n\n"
		trailing  = ": trailing\n\n"
	)
	for _, tc := range []struct {
		name       string
		method     string
		write      func(t *testing.T, w http.ResponseWriter, r *http.Request, m *observe.Metrics)
		wantBytes  int
		wantSample bool
	}{
		{
			name:   "head",
			method: http.MethodHead,
			write: func(_ *testing.T, w http.ResponseWriter, _ *http.Request, _ *observe.Metrics) {
				w.Header().Set("Content-Type", "text/event-stream")
			},
			wantBytes: 0,
		},
		{
			name:   "comments and heartbeat only",
			method: http.MethodGet,
			write: func(_ *testing.T, w http.ResponseWriter, _ *http.Request, _ *observe.Metrics) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, connected)
				_ = http.NewResponseController(w).Flush()
				fmt.Fprint(w, heartbeat)
				_ = http.NewResponseController(w).Flush()
			},
			wantBytes: len(connected) + len(heartbeat),
		},
		{
			name:   "event then more data",
			method: http.MethodGet,
			write: func(t *testing.T, w http.ResponseWriter, r *http.Request, m *observe.Metrics) {
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, connected)
				_ = http.NewResponseController(w).Flush()
				fmt.Fprint(w, heartbeat)
				_ = http.NewResponseController(w).Flush()
				fmt.Fprint(w, event)
				_ = http.NewResponseController(w).Flush()
				observe.FirstEvent(r.Context())
				// Still open: the board summary has its first-event sample,
				// the HTTP series wait for the close.
				body := scrape(t, m)
				requirePromValue(t, body, `factortrail_board_route_seconds_count{component="total",route="/events"}`, 1)
				requirePromAbsent(t, body, `factortrail_http_requests_total{class="2xx",route="/events"}`)
				fmt.Fprint(w, trailing)
				_ = http.NewResponseController(w).Flush()
			},
			wantBytes:  len(connected) + len(heartbeat) + len(event) + len(trailing),
			wantSample: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := observe.NewMetrics()
			h := observe.InstrumentBoard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tc.write(t, w, r, m)
			}), m, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(tc.method, "/events", nil))

			body := scrape(t, m)
			requirePromValue(t, body, `factortrail_http_requests_total{class="2xx",route="/events"}`, 1)
			requirePromValue(t, body, `factortrail_http_request_duration_seconds_count{route="/events"}`, 1)
			requirePromValue(t, body, `factortrail_http_response_size_bytes_count{route="/events"}`, 1)
			requirePromValue(t, body, `factortrail_http_response_size_bytes_sum{route="/events"}`, float64(tc.wantBytes))
			if tc.wantSample {
				requirePromValue(t, body, `factortrail_board_route_seconds_count{component="total",route="/events"}`, 1)
			} else {
				requirePromAbsent(t, body, `factortrail_board_route_seconds_count{component="total",route="/events"}`)
			}
		})
	}
}

// A stream ending with http.ErrAbortHandler is still counted once, with the
// whole duration and every byte written before the panic.
func TestBoardStreamAbortHandlerCountedOnce(t *testing.T) {
	const event = "event: run\ndata: {}\n\n"
	m := observe.NewMetrics()
	h := observe.InstrumentBoard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, event)
		observe.FirstEvent(r.Context())
		panic(http.ErrAbortHandler)
	}), m, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	func() {
		defer func() {
			if rec := recover(); rec != http.ErrAbortHandler {
				t.Fatalf("recovered %v, want http.ErrAbortHandler", rec)
			}
		}()
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/events", nil))
	}()

	body := scrape(t, m)
	requirePromValue(t, body, `factortrail_http_requests_total{class="2xx",route="/events"}`, 1)
	requirePromValue(t, body, `factortrail_http_request_duration_seconds_count{route="/events"}`, 1)
	requirePromValue(t, body, `factortrail_http_response_size_bytes_count{route="/events"}`, 1)
	requirePromValue(t, body, `factortrail_http_response_size_bytes_sum{route="/events"}`, float64(len(event)))
	requirePromValue(t, body, `factortrail_board_route_seconds_count{component="total",route="/events"}`, 1)
}
