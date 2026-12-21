package observe

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
)

// requestIDHeader carries the request id both ways. A client id of a plain
// token shape is kept; any other value is replaced by a generated one.
const requestIDHeader = "X-Request-Id"

var requestIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

var httpMethods = map[string]bool{
	http.MethodGet: true, http.MethodHead: true, http.MethodPost: true, http.MethodPut: true,
	http.MethodPatch: true, http.MethodDelete: true, http.MethodOptions: true,
}

// RouteFunc maps a request path to its fixed route label. MCPRoute and
// BoardRoute are the two profiles' maps.
type RouteFunc func(path string) string

// MCPRoute labels the MCP profile's main listener: /mcp and /healthz, and
// "other" for every other path.
func MCPRoute(path string) string {
	switch path {
	case routeMCP, routeHealthz:
		return path
	default:
		return labelOther
	}
}

// boardRoutes is every fixed board route, one label each (hk 9126): a page
// route must not fall into "other", or its latency and AT wait are lost. A new
// route is added here with its mux pattern.
var boardRoutes = map[string]bool{
	"/": true, "/symbol": true, "/symbol/chart": true, "/symbol/chart/data": true, "/symbol/chart/holdings": true,
	"/symbol/chart/risk-reward": true, "/symbol/chart/practice": true, "/symbol/chart/lines": true,
	"/symbol/chart/lines/retire": true, "/symbol/chart/positions": true,
	"/symbol/search": true, "/symbol/prices": true, "/symbol/context": true,
	"/symbol/first-screen": true, "/symbol/run": true, "/symbol/evidence": true, "/symbol/timeline": true,
	"/risk-reward-record": true, "/run-notice": true, "/latest-status": true,
	"/live-rsi": true, "/live-rsi/request": true,
	"/movers": true, "/movers/market-snapshot": true, "/movers/upbit-snapshot": true,
	"/kr-analysis": true, "/kr-analysis/run": true, "/kr-analysis/benchmark": true, "/kr-analysis/status": true,
	"/plans": true, "/signals": true, "/zones": true, "/patterns": true, "/fakeouts": true, "/industry": true, "/events": true,
	"/strategies": true, "/strategies/confirm": true, "/strategies/approve": true, "/strategies/pause": true,
	"/orders": true, "/collection-status": true,
	"/order-approvals": true, "/order-approvals/proposal": true, "/order-approvals/confirm": true,
	"/order-approvals/approve": true, "/order-approvals/deny": true, "/order-approvals/loss-cut-confirm": true,
	"/order-approvals/loss-cut-review": true,
	"/order-requests":                  true, "/order-requests/plans": true, "/order-requests/preview": true, "/order-requests/confirm": true,
	routeHealthz: true, routeMCP: true,
}

// BoardRoute labels the board profile's main listener by its route template.
// Every static asset shares the "/assets" label.
func BoardRoute(path string) string {
	switch {
	case boardRoutes[path]:
		return path
	case strings.HasPrefix(path, "/assets/"):
		return "/assets"
	default:
		return labelOther
	}
}

// Instrument wraps the main listener's handler. For each request it counts and
// times the request by its fixed route, records the response size, and
// recovers a panic into a 500 response. It reports a panic or a 5xx to Sentry
// with the request shape, which Sentry scrubs. When tracing is on, each
// request is also a Sentry transaction named by its route, except /healthz,
// and each Stage opened in the handler is a child span.
//
// Every response carries an X-Request-Id, and one with stages carries a
// Server-Timing header with their durations.
//
// It does not change what the handler answers, except that a panic becomes a
// 500 with no detail.
func Instrument(next http.Handler, m *Metrics, e *Errors, route RouteFunc) http.Handler {
	return &instrumented{next: next, metrics: m, errs: e, route: route}
}

// InstrumentBoard adds board request logs and latency summaries.
func InstrumentBoard(next http.Handler, m *Metrics, e *Errors, log *slog.Logger) http.Handler {
	return &instrumented{next: next, metrics: m, errs: e, route: BoardRoute, board: true, log: log}
}

type instrumented struct {
	next    http.Handler
	metrics *Metrics
	errs    *Errors
	route   RouteFunc
	board   bool
	log     *slog.Logger
}

func (h *instrumented) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	label := h.route(r.URL.Path)
	tr := &requestTrace{id: requestID(r.Header.Get(requestIDHeader)), metrics: h.metrics}
	w.Header().Set(requestIDHeader, tr.id)
	ctx := context.WithValue(r.Context(), traceKey{}, tr)
	if h.errs.tracing() && label != routeHealthz && !(h.board && label == "/events") {
		ctx, tr.tx = h.errs.startTransaction(ctx, transactionName(r.Method, label))
	}
	sw := &statusWriter{ResponseWriter: w, status: http.StatusOK, trace: tr}
	start := time.Now()
	var sampled sync.Once
	if h.board {
		ctx = withATTrace(ctx, tr)
		if label == "/events" {
			ctx = context.WithValue(ctx, firstEventKey{}, func() {
				sampled.Do(func() {
					h.boardSample(label, sw, tr, start)
					h.metrics.observeHTTP(label, sw.status, time.Since(start), sw.bytes)
				})
			})
		}
		defer func() {
			sampled.Do(func() {
				if sw.Header().Get("Content-Type") == "text/event-stream" {
					h.log.Info("board stream closed before first event", "request_id", tr.id, "route", label, "status", sw.status)
					return
				}
				h.boardSample(label, sw, tr, start)
			})
		}()
	}
	defer func() {
		rec := recover()
		switch {
		case rec == http.ErrAbortHandler:
			h.done(label, sw, tr, start)
			panic(rec)
		case rec != nil:
			if !sw.wrote {
				sw.commit(http.StatusInternalServerError)
				http.Error(sw, "internal error", http.StatusInternalServerError)
			}
			// The recovered value is not interpolated: it can carry anything the
			// handler was formatting, and no scrubber recognizes every credential
			// shape. The type is enough to triage.
			h.errs.CaptureError(r, fmt.Errorf("panic serving %s: %T", label, rec), map[string]string{"route": label})
		case sw.status >= 500:
			h.errs.CaptureError(r, fmt.Errorf("HTTP %d serving %s", sw.status, label), map[string]string{"route": label, "class": statusClass(sw.status)})
		}
		h.done(label, sw, tr, start)
	}()
	h.next.ServeHTTP(sw, r.WithContext(ctx))
}

// done finishes the request's transaction and counts the request.
func (h *instrumented) done(label string, sw *statusWriter, tr *requestTrace, start time.Time) {
	if tr.tx != nil {
		tr.tx.SetTag("route", label)
		tr.tx.SetTag("request_id", tr.id)
		tr.tx.SetData("http.response.status_code", sw.status)
		tr.tx.SetData("http.response.body.size", sw.bytes)
		tr.tx.Status = sentry.HTTPtoSpanStatus(sw.status)
		tr.tx.Finish()
	}
	if !h.board || sw.Header().Get("Content-Type") != "text/event-stream" {
		h.metrics.observeHTTP(label, sw.status, time.Since(start), sw.bytes)
	}
}

// requestID returns the client's id when it has a plain token shape, and a
// fresh random id otherwise.
func requestID(in string) string {
	if requestIDRE.MatchString(in) {
		return in
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b[:])
}

// transactionName is the method and the route label. The raw path is never
// part of it.
func transactionName(method, route string) string {
	return fixedOr(method, httpMethods) + " " + route
}

// statusWriter records the status the handler wrote and the bytes it sent.
// Unwrap and Flush keep http.ResponseController and streaming responses
// working.
type statusWriter struct {
	http.ResponseWriter
	status int
	wrote  bool
	bytes  int
	trace  *requestTrace
}

// commit records the status once, and sets Server-Timing from the stages
// that have ended. The handler writes only after its stages end, so the
// header lists them all.
func (w *statusWriter) commit(code int) {
	if w.wrote {
		return
	}
	w.wrote = true
	w.status = code
	if st := w.trace.serverTiming(); st != "" {
		w.Header().Set("Server-Timing", st)
	}
}

func (w *statusWriter) WriteHeader(code int) {
	w.commit(code)
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	w.commit(http.StatusOK)
	n, err := w.ResponseWriter.Write(b)
	w.bytes += n
	return n, err
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// Flush commits an implicit 200 in net/http, so the status is recorded as
// written before the flush goes through. A later panic can then no longer
// turn into a 500 for a response the client already received.
func (w *statusWriter) Flush() { _ = w.FlushError() }

func (w *statusWriter) FlushError() error {
	w.commit(http.StatusOK)
	return http.NewResponseController(w.ResponseWriter).Flush()
}
