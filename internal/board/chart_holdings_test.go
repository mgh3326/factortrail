package board

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/mgh3326/factortrail/internal/auth"
)

func TestKRChartBrokerHoldingLines(t *testing.T) {
	upstream := newChartUpstream(t)
	var status, requests atomic.Int32
	status.Store(http.StatusOK)
	upstream.Server.Override = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/holdings" || r.URL.RawQuery != "market=kr" {
			t.Errorf("unexpected AT request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests.Add(1)
		w.WriteHeader(int(status.Load()))
		if status.Load() == http.StatusOK {
			fmt.Fprint(w, `{"market":"kr","read_at":"2026-01-02T07:52:00+09:00","cache_age_seconds":4,"accounts":[
				{"account":"private-123456789","status":"ok","positions":[{"symbol":"005930","quantity":"12","average_cost":"189400.00"},{"symbol":"000660","quantity":"0","average_cost":"45000"}]},
				{"account":"private-987654321","status":"ok","positions":[{"symbol":"005930","quantity":"1","average_cost":"184000"}]},
				{"account":"private-9988776655","status":"error","error_class":"timeout","positions":[{"symbol":"005930","quantity":"1","average_cost":"100"}]}
			]}`)
		}
	}
	h := chartHandler(t, upstream, WithHoldings(chartProvider(t, upstream)))
	do := func(path, symbol string, identity auth.Identity) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, path+"?market=kr&symbol="+symbol+"&tf=1h", nil)
		r.Header.Set("HX-Request", "true")
		r = r.WithContext(auth.WithIdentity(r.Context(), identity))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("chart status = %d, body = %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	operator := auth.Identity{Email: "operator@example.com"}
	data := chartJSON(t, do("/symbol/chart", "005930", operator))
	lines := data.HoldingLines
	if len(lines) != 2 || lines[0] != (chartHoldingLine{Price: 189400, Label: "평단 189,400 · 12주 · 07:52 기준 · 계좌 1"}) ||
		lines[1] != (chartHoldingLine{Price: 184000, Label: "평단 184,000 · 1주 · 07:52 기준 · 계좌 2"}) {
		t.Fatalf("holding lines = %+v", lines)
	}
	const pollPath = "/symbol/chart/data"
	assertPoll := func(statusCode int, symbol string, identity auth.Identity, count int) {
		t.Helper()
		status.Store(int32(statusCode))
		body := do(pollPath, symbol, identity)
		var poll chartPoll
		if err := json.Unmarshal([]byte(body), &poll); err != nil || poll.Data == nil ||
			len(poll.Data.Bars) == 0 || len(poll.Data.HoldingLines) != count {
			t.Fatalf("poll error=%v data=%+v", err, poll.Data)
		}
	}
	assertPoll(http.StatusOK, "005930", operator, 2)
	assertPoll(http.StatusOK, "000660", operator, 0)
	assertPoll(http.StatusServiceUnavailable, "005930", operator, 0)
	assertPoll(http.StatusNotFound, "005930", operator, 0)
	before := requests.Load()
	assertPoll(http.StatusOK, "005930", auth.Identity{Service: "board-reader"}, 0)
	if requests.Load() != before {
		t.Fatal("service identity triggered a private holdings read")
	}
}
