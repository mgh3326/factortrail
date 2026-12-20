package board

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
)

func TestKRChartLoadsBrokerHoldingsSeparately(t *testing.T) {
	upstream := newChartUpstream(t)
	var status, requests atomic.Int32
	status.Store(http.StatusOK)
	started, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	upstream.Server.Override = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/holdings" || r.URL.RawQuery != "market=kr" {
			t.Errorf("unexpected AT request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if requests.Add(1) == 1 {
			close(started)
			<-release
		}
		code := status.Load()
		w.WriteHeader(int(code))
		if code == http.StatusOK {
			fmt.Fprint(w, `{"market":"kr","read_at":"2026-01-02T07:52:00+09:00","cache_age_seconds":null,"accounts":[
				{"account":"private-123456789","status":"ok","positions":[{"symbol":"005930","quantity":"12","average_cost":"189400.00"},{"symbol":"000660","quantity":"0","average_cost":"45000"}]},
				{"account":"private-987654321","status":"ok","positions":[{"symbol":"005930","quantity":"1","average_cost":"184000"}]},
				{"account":"private-9988776655","status":"error","error_class":"timeout","positions":[{"symbol":"005930","quantity":"1","average_cost":"100"}]}
			]}`)
		}
	}

	h := chartHandler(t, upstream, WithHoldings(chartProvider(t, upstream)))
	operator := auth.Identity{Email: "operator@example.com"}
	do := func(path string, identity auth.Identity) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("HX-Request", "true")
		r = r.WithContext(auth.WithIdentity(r.Context(), identity))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	const holdingsPath = "/symbol/chart/holdings?symbol="
	gotLines := make(chan *httptest.ResponseRecorder, 1)
	go func() { gotLines <- do(holdingsPath+"005930", operator) }()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("holdings endpoint never called AT")
	}
	bars := make(chan *httptest.ResponseRecorder, 1)
	go func() { bars <- do("/symbol/chart?market=kr&symbol=005930&tf=1h", operator) }()
	select {
	case w := <-bars:
		requireText(t, w.Body.String(), `data-holdings-url="/symbol/chart/holdings?symbol=005930"`)
		if w.Code != http.StatusOK || len(chartJSON(t, w.Body.String()).Bars) == 0 || requests.Load() != 1 {
			t.Fatal("chart did not render independently of the pending AT holdings request")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("chart blocked on AT holdings")
	}
	poll := do("/symbol/chart/data?market=kr&symbol=005930&tf=1h", operator)
	if poll.Code != http.StatusOK || requests.Load() != 1 {
		t.Fatal("bar poll triggered its own holdings read")
	}
	unblock()
	parse := func(w *httptest.ResponseRecorder) []chartHoldingLine {
		t.Helper()
		var lines []chartHoldingLine
		if err := json.Unmarshal(w.Body.Bytes(), &lines); w.Code != http.StatusOK || err != nil || lines == nil {
			t.Fatalf("holdings endpoint = %d %s", w.Code, w.Body.String())
		}
		return lines
	}
	lines := parse(<-gotLines)
	if len(lines) != 2 || lines[0] != (chartHoldingLine{Price: 189400, Label: "평단 189,400 · 12주 · 07:52 기준 · 계좌 1"}) ||
		lines[1] != (chartHoldingLine{Price: 184000, Label: "평단 184,000 · 1주 · 07:52 기준 · 계좌 2"}) {
		t.Fatalf("holding lines = %+v", lines)
	}
	if lines := parse(do(holdingsPath+"000660", operator)); len(lines) != 0 {
		t.Fatalf("lines = %+v for a symbol without a holding", lines)
	}
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		status.Store(int32(code))
		if lines := parse(do(holdingsPath+"005930", operator)); len(lines) != 0 {
			t.Fatalf("lines = %+v with upstream status %d", lines, code)
		}
	}
	before := requests.Load()
	service := do(holdingsPath+"005930", auth.Identity{Service: "board-reader"})
	if service.Code != http.StatusNotFound || requests.Load() != before {
		t.Fatal("service identity could access the private holdings endpoint")
	}
}
