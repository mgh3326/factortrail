package observe

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// wrapperCase is one of the two request wrappers that both follow the
// /healthz reporting rule.
type wrapperCase struct {
	name string
	wrap func(http.Handler, *Metrics, *Errors) http.Handler
}

var healthzWrappers = []wrapperCase{
	{"Instrument", func(h http.Handler, m *Metrics, e *Errors) http.Handler {
		return Instrument(h, m, e, MCPRoute)
	}},
	{"InstrumentBoard", func(h http.Handler, m *Metrics, e *Errors) http.Handler {
		return InstrumentBoard(h, m, e, slog.New(slog.DiscardHandler))
	}},
}

// statusSequence answers the statuses in order, one per request, then 200.
func statusSequence(statuses ...int) http.HandlerFunc {
	var i int
	return func(w http.ResponseWriter, _ *http.Request) {
		status := http.StatusOK
		if i < len(statuses) {
			status = statuses[i]
		}
		i++
		w.WriteHeader(status)
	}
}

func TestHealthzFiveXXIsReportedFromTheThirdInARow(t *testing.T) {
	for _, w := range healthzWrappers {
		t.Run(w.name, func(t *testing.T) {
			e, s, _ := newIssueTestReporter(t)
			h := w.wrap(statusSequence(503, 503, 200, 503, 503, 503), NewMetrics(), e)
			// The 200 on answer 3 resets the run, so the 5xx answers 1-2 and 4-5
			// are not reported; answer 6 is the third 5xx in a row and the first report.
			wantAfter := []int{0, 0, 0, 0, 0, 1}
			for i, want := range wantAfter {
				h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
				e.Flush(time.Second)
				if got := len(s.sent()); got != want {
					t.Fatalf("after answer %d: %d events, want %d", i+1, got, want)
				}
			}
		})
	}
}

func TestHealthzFiveXXRunKeepsReportingOnceItStarts(t *testing.T) {
	// Each 5xx from the third in a row is reported; the issue bound and its
	// suppressed count still apply, so only the first few go out.
	e, s, _ := newIssueTestReporter(t)
	h := Instrument(statusSequence(503, 503, 503, 503), NewMetrics(), e, MCPRoute)
	for range 4 {
		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
	}
	e.Flush(time.Second)
	if got := len(s.sent()); got != 2 {
		t.Fatalf("4 failures in a row: %d events, want 2 (answers 3 and 4)", got)
	}
}

func TestOtherRouteFiveXXAndHealthzPanicAreEachReportedAtOnce(t *testing.T) {
	for _, w := range healthzWrappers {
		t.Run(w.name, func(t *testing.T) {
			e, s, _ := newIssueTestReporter(t)
			h := w.wrap(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/healthz" {
					panic("synthetic panic value")
				}
				rw.WriteHeader(http.StatusServiceUnavailable)
			}), NewMetrics(), e)

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/nope", nil))
			e.Flush(time.Second)
			if got := len(s.sent()); got != 1 {
				t.Fatalf("one 503 on another route: %d events, want 1", got)
			}

			h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/healthz", nil))
			e.Flush(time.Second)
			if got := len(s.sent()); got != 2 {
				t.Fatalf("one /healthz panic after that: %d events, want 2", got)
			}
		})
	}
}
