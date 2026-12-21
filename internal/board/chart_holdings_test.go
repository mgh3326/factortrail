package board

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestKRChartLoadsBrokerHoldingsSeparately(t *testing.T) {
	upstream := newChartUpstream(t)
	var status, requests atomic.Int32
	var complete atomic.Bool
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
		if code != http.StatusOK {
			return
		}
		if complete.Load() {
			fmt.Fprint(w, `{"market":"kr","read_at":"2026-01-02T07:52:00+09:00","cache_age_seconds":12.5,"accounts":[{"account":"kis_live","status":"ok","positions":[]}]}`)
			return
		}
		fmt.Fprint(w, `{"market":"kr","read_at":"2026-01-02T07:52:00+09:00","cache_age_seconds":null,"accounts":[
				{"account":"private-123456789","status":"ok","positions":[{"symbol":"005930","quantity":"12","average_cost":"189400.00"},{"symbol":"000660","quantity":"0","average_cost":"45000"}]},
				{"account":"manual","status":"error","error_class":"price_unavailable","positions":[{"symbol":"005930","quantity":"1","average_cost":"184000"}]},
				{"account":"private-9988776655","status":"error","error_class":"timeout","positions":[{"symbol":"005930","quantity":"1","average_cost":"100"}]}
			]}`)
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
	const holdingsPath = "/symbol/chart/holdings?market=kr&symbol="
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
		requireText(t, w.Body.String(), `data-holdings-url="/symbol/chart/holdings?market=kr&amp;symbol=005930"`, `class="muted chart-holdings-status"`)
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
	type response struct {
		Lines   []chartHoldingLine `json:"lines"`
		State   string             `json:"state"`
		Message string             `json:"message"`
	}
	parse := func(w *httptest.ResponseRecorder) response {
		t.Helper()
		var got response
		if err := json.Unmarshal(w.Body.Bytes(), &got); w.Code != http.StatusOK || err != nil || got.Lines == nil {
			t.Fatalf("holdings endpoint = %d %s", w.Code, w.Body.String())
		}
		return got
	}
	got := parse(<-gotLines)
	if got.State != "partial" || !strings.Contains(got.Message, "07:52 조회") || !strings.Contains(got.Message, "캐시 경과 시간 알 수 없음") ||
		len(got.Lines) != 2 || got.Lines[0] != (chartHoldingLine{Price: 189400, Label: "평단 189,400 · 12주 · 계좌 1"}) ||
		got.Lines[1] != (chartHoldingLine{Price: 184000, Label: "평단 184,000 · 1주 · 계좌 2 · 수동 기록"}) {
		t.Fatalf("holdings response = %+v", got)
	}
	if got := parse(do(holdingsPath+"000660", operator)); len(got.Lines) != 0 || got.State != "partial" {
		t.Fatalf("response = %+v for a symbol with no holding in available accounts", got)
	}
	complete.Store(true)
	if got := parse(do(holdingsPath+"000660", operator)); len(got.Lines) != 0 ||
		got.State != "complete" || !strings.Contains(got.Message, "캐시 경과 12.5초") {
		t.Fatalf("response = %+v for a successful read with no matching holding", got)
	}
	if got := parse(do("/symbol/chart/holdings?symbol=000660", operator)); got.State != "complete" {
		t.Fatalf("legacy KR holdings URL did not retain its default: %+v", got)
	}
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		status.Store(int32(code))
		if got := parse(do(holdingsPath+"005930", operator)); len(got.Lines) != 0 || got.State != "unavailable" {
			t.Fatalf("response = %+v with upstream status %d", got, code)
		}
	}
	before := requests.Load()
	service := do(holdingsPath+"005930", auth.Identity{Service: "board-reader"})
	if service.Code != http.StatusNotFound || requests.Load() != before {
		t.Fatal("service identity could access the private holdings endpoint")
	}
}

type fixedHoldingsReader struct{}

func (fixedHoldingsReader) ReadHoldings(_ context.Context, market string) (autotrader.Holdings, error) {
	return autotrader.Holdings{Market: market, ReadAt: time.Now(), Accounts: []autotrader.HoldingAccount{}}, nil
}

func TestChartHoldingsMarketsSymbolsAndUnavailableState(t *testing.T) {
	upstream := newChartUpstream(t)
	var requested []string
	futuresAvailable := false
	upstream.Server.Override = func(w http.ResponseWriter, r *http.Request) {
		market := r.URL.Query().Get("market")
		requested = append(requested, market)
		if r.URL.Path != "/trading/api/holdings" {
			t.Errorf("unexpected AT path %s", r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if market == "crypto_futures" {
			if !futuresAvailable {
				w.WriteHeader(http.StatusUnprocessableEntity)
				return
			}
			fmt.Fprint(w, `{"market":"crypto_futures","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[{"account":"binance","status":"ok","positions":[{"symbol":"BTCUSDT","side":"short","quantity":"0.12500000","average_cost":"98765.432100"}]}]}`)
			return
		}
		body := map[string]string{
			"us":     `{"market":"us","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[{"account":"manual","status":"ok","positions":[{"symbol":"BRK.B","quantity":"9007199254740993.0100","average_cost":"1234567.8900"},{"symbol":"MISSING","quantity":"1","average_cost":null}]},{"account":"manual","status":"ok","positions":[{"symbol":"BRK.B","quantity":"1","average_cost":null},{"symbol":"NAN","quantity":"NaN","average_cost":"10"}]}]}`,
			"crypto": `{"market":"crypto","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[{"account":"upbit","status":"ok","positions":[{"symbol":"KRW-BTC","quantity":"1.00000000","average_cost":"98765.432100"},{"symbol":"BTCUSDT","quantity":"0.5","average_cost":"56789"}]}]}`,
		}[market]
		fmt.Fprint(w, body)
	}
	h := chartHandler(t, upstream, WithHoldings(chartProvider(t, upstream)))
	operator := auth.Identity{Email: "operator@example.com"}
	do := func(path string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("HX-Request", "true")
		r = r.WithContext(auth.WithIdentity(r.Context(), operator))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	parse := func(w *httptest.ResponseRecorder) chartHoldingsResponse {
		t.Helper()
		var got chartHoldingsResponse
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil {
			t.Fatalf("response = %d %s", w.Code, w.Body.String())
		}
		return got
	}
	for _, tc := range []struct{ path, market, state, label string }{
		{"/symbol/chart/holdings?market=us&symbol=BRK.B", "us", "partial", "평단 1,234,567.89 · 9,007,199,254,740,993.01주 · 계좌 1 · 수동 기록"},
		{"/symbol/chart/holdings?market=upbit&symbol=KRW-BTC", "crypto", "complete", "평단 98,765.4321 · 1주"},
	} {
		got := parse(do(tc.path))
		if requested[len(requested)-1] != tc.market || got.State != tc.state || len(got.Lines) != 1 || got.Lines[0].Label != tc.label {
			t.Fatalf("%s requested=%v response=%+v", tc.path, requested, got)
		}
	}
	classShares := parse(do("/symbol/chart/holdings?market=us&symbol=BRK-B"))
	if classShares.State != "partial" || len(classShares.Lines) != 1 {
		t.Fatalf("US class-share alias response = %+v", classShares)
	}
	binanceSpot := parse(do("/symbol/chart/holdings?market=binance&symbol=BTCUSDT"))
	if requested[len(requested)-1] != "crypto" || binanceSpot.State != "complete" || len(binanceSpot.Lines) != 1 {
		t.Fatalf("Binance spot response = %+v, requests=%v", binanceSpot, requested)
	}
	missing := parse(do("/symbol/chart/holdings?market=us&symbol=MISSING"))
	if missing.State != "partial" || len(missing.Lines) != 0 || !strings.Contains(missing.Message, "평단선으로 표시할 수 없는") {
		t.Fatalf("missing-average response = %+v", missing)
	}
	nan := parse(do("/symbol/chart/holdings?market=us&symbol=NAN"))
	if nan.State != "partial" || len(nan.Lines) != 0 || !strings.Contains(nan.Message, "평단선으로 표시할 수 없는") {
		t.Fatalf("NaN holding response = %+v", nan)
	}
	futures := parse(do("/symbol/chart/holdings?market=binance&product=futures&symbol=BTCUSDT"))
	if requested[len(requested)-1] != "crypto_futures" || futures.State != "unavailable" || len(futures.Lines) != 0 {
		t.Fatalf("futures 422 response = %+v, requests=%v", futures, requested)
	}
	futuresAvailable = true
	futures = parse(do("/symbol/chart/holdings?market=binance&product=futures&symbol=BTCUSDT"))
	if requested[len(requested)-1] != "crypto_futures" || futures.State != "complete" || len(futures.Lines) != 1 || !strings.Contains(futures.Lines[0].Label, "숏") {
		t.Fatalf("futures side response = %+v, requests=%v", futures, requested)
	}
	page := do("/symbol/chart?market=us&symbol=BRK.B&tf=1d")
	requireText(t, page.Body.String(), `data-holdings-url="/symbol/chart/holdings?market=us&amp;symbol=BRK.B"`)
	page = do("/symbol/chart?market=upbit&symbol=KRW-BTC&tf=1d")
	requireText(t, page.Body.String(), `data-holdings-url="/symbol/chart/holdings?market=upbit&amp;symbol=KRW-BTC"`)
	if got := chartProductLink("binance", "futures", "BTCUSDT", "1h"); !strings.Contains(got, "product=futures") {
		t.Fatalf("futures board chart link = %q", got)
	}
}

func TestFuturesHoldingLineShowsPositionSideAndMissingAverageIsVisible(t *testing.T) {
	side := "short"
	result := autotrader.Holdings{Market: "crypto_futures", Accounts: []autotrader.HoldingAccount{{
		Status: "ok", Positions: []autotrader.HoldingPosition{{Symbol: "BTCUSDT", Side: &side, Quantity: stringPtr("0.12500000"), AverageCost: stringPtr("98765.432100")}},
	}}}
	lines := holdingLines(result, "BTCUSDT")
	if len(lines) != 1 || lines[0].Label != "평단 98,765.4321 · 0.125주 · 숏" {
		t.Fatalf("futures lines = %+v", lines)
	}
	result.Accounts[0].Positions[0].AverageCost = nil
	if lines := holdingLines(result, "BTCUSDT"); len(lines) != 0 || !hasUnplottableHolding(result, "BTCUSDT") {
		t.Fatalf("missing average cost was not identified: lines=%+v", lines)
	}
}

func TestFuturesProductSurvivesChartLineRerender(t *testing.T) {
	reader, _ := klineFixtureReader(t)
	run := cryptoRun("binance", autotrader.ScoringRow{Symbol: "BTCUSDT", Name: "Bitcoin"})
	upstream := newChartUpstream(t)
	lines := &memLines{}
	h, err := New(&fixture{run: run}, WithChart(upstream), WithBinance(&fakeBinance{klines: reader}),
		WithHoldings(fixedHoldingsReader{}), WithChartLines(lines), WithPositions(&memPositions{}, seededMinutes("")))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, "op@example.com")
	path := "/symbol/chart?market=binance&product=futures&symbol=BTCUSDT&tf=1h"
	page := request(t, h, http.MethodGet, path, true, http.StatusOK)
	requireText(t, page,
		`data-holdings-url="/symbol/chart/holdings?market=binance&amp;product=futures&amp;symbol=BTCUSDT"`,
		`href="/symbol/chart?market=binance&amp;product=futures&amp;symbol=BTCUSDT&amp;tf=4h"`,
		`href="/symbol/chart?market=binance&amp;practice=1&amp;product=futures&amp;symbol=BTCUSDT&amp;tf=1h"`,
		`name="product" value="futures"`,
	)
	if got := topDownURL("binance", "BTCUSDT", "1h", "setup", "futures"); !strings.Contains(got, "product=futures") {
		t.Fatalf("futures top-down URL = %q", got)
	}
	form := url.Values{"market": {"binance"}, "product": {"futures"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}}
	reply := postChart(h, "/symbol/chart/lines", form, true, sameOriginHeader)
	if reply.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid line response = %d %s", reply.Code, reply.Body.String())
	}
	requireText(t, reply.Body.String(), `data-holdings-url="/symbol/chart/holdings?market=binance&amp;product=futures&amp;symbol=BTCUSDT"`)
	validLine := url.Values{"market": {"binance"}, "product": {"futures"}, "symbol": {"BTCUSDT"}, "tf": {"1h"},
		"kind": {"horizontal"}, "t1": {unix(2)}, "p1": {"50000"}}
	redirect := postChart(h, "/symbol/chart/lines", validLine, false, sameOriginHeader)
	if redirect.Code != http.StatusSeeOther || redirect.Header().Get("Location") != "/symbol/chart?market=binance&product=futures&symbol=BTCUSDT&tf=1h" || len(lines.rows) != 1 {
		t.Fatalf("plain futures line save response = %d %q lines=%d", redirect.Code, redirect.Header().Get("Location"), len(lines.rows))
	}
	positionForm := url.Values{"action": {"open"}, "market": {"binance"}, "product": {"futures"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}}
	positionReply := postChart(h, "/symbol/chart/positions", positionForm, true, sameOriginHeader)
	if positionReply.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid position response = %d %s", positionReply.Code, positionReply.Body.String())
	}
	requireText(t, positionReply.Body.String(), `data-holdings-url="/symbol/chart/holdings?market=binance&amp;product=futures&amp;symbol=BTCUSDT"`)
}
