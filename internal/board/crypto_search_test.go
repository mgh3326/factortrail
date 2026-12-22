package board

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// venueRuns serves a different latest run per market, as AT does.
type venueRuns struct {
	*fixture
	byMarket map[string]at.ScoringRun
}

func (v venueRuns) LatestRun(_ context.Context, market string) ([]at.ScoringRunSummary, error) {
	if run, ok := v.byMarket[market]; ok {
		return []at.ScoringRunSummary{run.ScoringRunSummary}, nil
	}
	return []at.ScoringRunSummary{}, nil
}

func (v venueRuns) Run(_ context.Context, market, _ string) (at.ScoringRun, error) {
	return v.byMarket[market], nil
}

// fakeBinance counts the upstream reads of the search and serves klines from
// the recorded fixture through the real reader.
type fakeBinance struct {
	mu          sync.Mutex
	instruments []binancepublic.Instrument
	listCalls   int
	listErr     error
	klines      *binancepublic.Reader
	// onCall, when set, runs after the call is counted and before its result is
	// returned; a non-nil error fails the call.
	onCall func(ctx context.Context, call int) error
}

func (f *fakeBinance) SpotInstruments(ctx context.Context, _ string) ([]binancepublic.Instrument, error) {
	f.mu.Lock()
	f.listCalls++
	call := f.listCalls
	hook := f.onCall
	instruments, err := f.instruments, f.listErr
	f.mu.Unlock()
	if hook != nil {
		if hookErr := hook(ctx, call); hookErr != nil {
			return nil, hookErr
		}
	}
	return instruments, err
}

func (f *fakeBinance) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listCalls
}

func (f *fakeBinance) configure(instruments []binancepublic.Instrument, err error, hook func(context.Context, int) error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.instruments, f.listErr, f.onCall = instruments, err, hook
}

func (f *fakeBinance) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	return f.klines.ClosedUntil(ctx, symbol, tf, cutoff, count)
}

func (f *fakeBinance) ClosedRange(ctx context.Context, symbol, tf string, from, until time.Time) ([]binancepublic.Kline, error) {
	return f.klines.ClosedRange(ctx, symbol, tf, from, until)
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// klineFixtureReader answers every klines request with the recorded BTCUSDT 1h
// answer (five closed bars and the bar that opens at 2025-12-13T10:00Z) and
// remembers the requests.
func klineFixtureReader(t *testing.T) (*binancepublic.Reader, *[]*http.Request) {
	t.Helper()
	body, err := os.ReadFile("../providers/binancepublic/testdata/klines_btcusdt_1h.json")
	if err != nil {
		t.Fatal(err)
	}
	var seen []*http.Request
	rt := roundTrip(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r)
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	})
	return binancepublic.NewWithTransport(rt), &seen
}

func cryptoRun(market string, rows ...at.ScoringRow) at.ScoringRun {
	run := testRun(market)
	run.Boards["buy"] = rows
	return run
}

func cryptoSearchHandler(t *testing.T, binance *fakeBinance) http.Handler {
	t.Helper()
	source := venueRuns{fixture: &fixture{}, byMarket: map[string]at.ScoringRun{
		"upbit":   cryptoRun("upbit", at.ScoringRow{Symbol: "KRW-BTC", Name: "비트코인"}, at.ScoringRow{Symbol: "KRW-ETH", Name: "이더리움"}),
		"binance": cryptoRun("binance", at.ScoringRow{Symbol: "BTCUSDT", Name: "Bitcoin"}),
	}}
	h, err := New(source, WithBinance(binance))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestCryptoSearchOffersUpbitAndBinanceForOneQuery(t *testing.T) {
	b := &fakeBinance{instruments: []binancepublic.Instrument{
		{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}, {Symbol: "ETHUSDT", Base: "ETH", Quote: "USDT"}, {Symbol: "WBTCUSDT", Base: "WBTC", Quote: "USDT"},
	}}
	h := cryptoSearchHandler(t, b)
	// Either venue's tab searches both.
	for _, tab := range []string{"upbit", "binance"} {
		page := request(t, h, "GET", "/symbol/search?market="+tab+"&q=BTC", false, http.StatusOK)
		requireText(t, page, "BTC/KRW · 업비트 현물", "BTC/USDT · 바이낸스 현물",
			`href="/symbol?board=buy&amp;market=upbit&amp;name=%EB%B9%84%ED%8A%B8%EC%BD%94%EC%9D%B8&amp;symbol=KRW-BTC"`,
			`market=binance&amp;name=Bitcoin&amp;symbol=BTCUSDT"`)
		// The exact base matches come before a base that merely starts with BTC.
		if strings.Index(page, "BTC/USDT") > strings.Index(page, "WBTC/USDT") && strings.Contains(page, "WBTC/USDT") {
			t.Errorf("WBTC listed before BTC on the %s tab", tab)
		}
		rejectText(t, page, "ETH/KRW", "ETH/USDT")
	}
	// A Korean name finds the Upbit pair only; an exact code goes straight to its venue.
	for query, want := range map[string]url.Values{
		"%EC%9D%B4%EB%8D%94": {"market": {"upbit"}, "symbol": {"KRW-ETH"}},
		"BTCUSDT":            {"market": {"binance"}, "symbol": {"BTCUSDT"}},
		"KRW-BTC":            {"market": {"upbit"}, "symbol": {"KRW-BTC"}},
		"btc%2Fusdt":         {"market": {"binance"}, "symbol": {"BTCUSDT"}},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", "/symbol/search?market=upbit&q="+query, nil))
		loc, err := url.Parse(w.Header().Get("Location"))
		if w.Code != http.StatusSeeOther || err != nil || loc.Path != "/symbol" ||
			loc.Query().Get("market") != want.Get("market") || loc.Query().Get("symbol") != want.Get("symbol") {
			t.Errorf("search %q = %d %q, want redirect to %v", query, w.Code, w.Header().Get("Location"), want)
		}
	}
}

func TestCryptoSearchReadsBinanceOncePerDayNotPerSearch(t *testing.T) {
	b := &fakeBinance{instruments: []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}}
	h := cryptoSearchHandler(t, b)
	s := h.(boardHandler).board
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	for _, q := range []string{"B", "BT", "BTC", "BTC"} {
		request(t, h, "GET", "/symbol/search?market=upbit&q="+q, false, http.StatusOK)
	}
	if b.listCalls != 1 {
		t.Fatalf("Binance pair list read %d times for four searches, want 1", b.listCalls)
	}
	now = now.Add(23 * time.Hour)
	request(t, h, "GET", "/symbol/search?market=upbit&q=BTC", false, http.StatusOK)
	if b.listCalls != 1 {
		t.Fatalf("list re-read after 23h: %d", b.listCalls)
	}
	now = now.Add(2 * time.Hour)
	request(t, h, "GET", "/symbol/search?market=upbit&q=BTC", false, http.StatusOK)
	joinCatalogRead(t, s.catalog)
	if b.listCalls != 2 {
		t.Fatalf("list not re-read after a day: %d", b.listCalls)
	}
	// A failed refresh keeps the last good list.
	b.listErr, b.instruments = binancepublic.ErrUnavailable, nil
	now = now.Add(25 * time.Hour)
	page := request(t, h, "GET", "/symbol/search?market=upbit&q=BTC", false, http.StatusOK)
	requireText(t, page, "BTC/USDT · 바이낸스 현물")
	joinCatalogRead(t, s.catalog)
}

// joinCatalogRead waits until no Binance pair list read is in flight. It
// looks up the marker by name so the test compiles on a head without one.
func joinCatalogRead(t *testing.T, c *binanceCatalog) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !catalogReadIdle(c) {
		if time.Now().After(deadline) {
			t.Fatal("a Binance pair list read never finished")
		}
		time.Sleep(time.Millisecond)
	}
}

func catalogReadIdle(c *binanceCatalog) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := reflect.ValueOf(c).Elem().FieldByName("reading")
	return !v.IsValid() || v.IsNil()
}

type catalogCtxKey struct{}

func TestBinanceCatalogStaleHeldListServesWhileReadBlocked(t *testing.T) {
	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	held := []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}
	fresh := []binancepublic.Instrument{{Symbol: "ETHUSDT", Base: "ETH", Quote: "USDT"}}
	f := &fakeBinance{instruments: held}
	c := &binanceCatalog{src: f}
	t0 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	if got := c.instruments(context.Background(), t0); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("initial read = %+v, want BTCUSDT", got)
	}
	started := make(chan struct{}, 2)
	f.configure(fresh, nil, func(ctx context.Context, call int) error {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	t25 := t0.Add(25 * time.Hour)
	search := func() []binancepublic.Instrument {
		t.Helper()
		done := make(chan []binancepublic.Instrument, 1)
		go func() { done <- c.instruments(context.Background(), t25) }()
		select {
		case got := <-done:
			return got
		case <-time.After(2 * time.Second):
			t.Fatal("a search waited behind the blocked read instead of serving the held list")
			return nil
		}
	}
	if got := search(); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("first stale search = %+v, want held BTCUSDT", got)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("refresh read did not start behind the held list")
	}
	if got := search(); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("second stale search = %+v, want held BTCUSDT", got)
	}
	if calls := f.calls(); calls != 2 {
		t.Fatalf("reads while blocked = %d, want initial plus one refresh", calls)
	}
	release()
	joinCatalogRead(t, c)
	if got := c.instruments(context.Background(), t25); len(got) != 1 || got[0].Symbol != "ETHUSDT" {
		t.Fatalf("search after release = %+v, want refreshed ETHUSDT", got)
	}
	if calls := f.calls(); calls != 2 {
		t.Fatalf("reads after release = %d, want 2", calls)
	}
}

// waitSignalCtx reports on waiting the first time a search asks for Done,
// which instruments does only when it enters the select that waits on the
// shared read. context.WithoutCancel gives the read a context whose Done is
// nil, and WithTimeout inspects that wrapper rather than this parent, so the
// read never calls this context's Done; only the search's wait select signals.
// Done returns nil, so the select ends only when the read finishes.
type waitSignalCtx struct {
	context.Context
	waiting chan struct{}
	once    sync.Once
}

func (c *waitSignalCtx) Done() <-chan struct{} {
	c.once.Do(func() { close(c.waiting) })
	return nil
}

func TestBinanceCatalogNoListSharesOneBlockedRead(t *testing.T) {
	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	started := make(chan struct{}, 1)
	items := []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}
	f := &fakeBinance{instruments: items}
	f.configure(items, nil, func(ctx context.Context, call int) error {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	c := &binanceCatalog{src: f}
	t0 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	firstWaiting := make(chan struct{})
	first := make(chan []binancepublic.Instrument, 1)
	go func() {
		first <- c.instruments(&waitSignalCtx{Context: context.Background(), waiting: firstWaiting}, t0)
	}()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("first search did not start the read")
	}
	secondWaiting := make(chan struct{})
	second := make(chan []binancepublic.Instrument, 1)
	go func() {
		second <- c.instruments(&waitSignalCtx{Context: context.Background(), waiting: secondWaiting}, t0)
	}()
	select {
	case <-firstWaiting:
	case <-time.After(2 * time.Second):
		t.Fatal("first search did not wait on the running read")
	}
	select {
	case <-secondWaiting:
	case <-time.After(2 * time.Second):
		t.Fatal("second search did not wait on the running read")
	}
	release()
	for name, ch := range map[string]chan []binancepublic.Instrument{"first": first, "second": second} {
		select {
		case got := <-ch:
			if len(got) != 1 || got[0].Symbol != "BTCUSDT" {
				t.Fatalf("%s search = %+v, want the read's BTCUSDT", name, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s search did not get the shared read's result", name)
		}
	}
	if calls := f.calls(); calls != 1 {
		t.Fatalf("reads = %d for two concurrent searches, want 1", calls)
	}
}

func TestBinanceCatalogReadContinuesAfterSearcherCancels(t *testing.T) {
	gate := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(gate) }) }
	t.Cleanup(release)
	started := make(chan struct{}, 1)
	items := []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}
	f := &fakeBinance{instruments: items}
	f.configure(items, nil, func(ctx context.Context, call int) error {
		select {
		case started <- struct{}{}:
		default:
		}
		if got := ctx.Value(catalogCtxKey{}); got != "kept" {
			return errors.New("read context lost the request values")
		}
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > 10*time.Second || time.Until(deadline) < 5*time.Second {
			return errors.New("read context does not carry its own 10-second limit")
		}
		select {
		case <-gate:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	c := &binanceCatalog{src: f}
	now := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	ctx, cancel := context.WithCancel(context.WithValue(context.Background(), catalogCtxKey{}, "kept"))
	defer cancel()
	result := make(chan []binancepublic.Instrument, 1)
	go func() { result <- c.instruments(ctx, now) }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("search did not start the read")
	}
	cancel()
	select {
	case got := <-result:
		if len(got) != 0 {
			t.Fatalf("cancelled search got %d pairs, want none", len(got))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("search did not return when its context ended")
	}
	release()
	joinCatalogRead(t, c)
	if got := c.instruments(context.Background(), now); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("next search = %+v, want the read's BTCUSDT", got)
	}
	if calls := f.calls(); calls != 1 {
		t.Fatalf("reads = %d, want 1 (the next search reused the finished read)", calls)
	}
}

func TestBinanceCatalogRetryWaitsTenMinutesAfterFailure(t *testing.T) {
	held := []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}
	refreshed := []binancepublic.Instrument{{Symbol: "ETHUSDT", Base: "ETH", Quote: "USDT"}}
	f := &fakeBinance{instruments: held}
	c := &binanceCatalog{src: f}
	t0 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	if got := c.instruments(context.Background(), t0); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("initial read = %+v, want BTCUSDT", got)
	}
	f.configure(nil, binancepublic.ErrUnavailable, nil)
	t25 := t0.Add(25 * time.Hour)
	if got := c.instruments(context.Background(), t25); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("stale search = %+v, want held BTCUSDT", got)
	}
	joinCatalogRead(t, c)
	if calls := f.calls(); calls != 2 {
		t.Fatalf("reads after failed refresh = %d, want 2", calls)
	}
	beforeRetry := t25.Add(binanceCatalogRetry - time.Second)
	if got := c.instruments(context.Background(), beforeRetry); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("search before retry time = %+v, want held BTCUSDT", got)
	}
	if !catalogReadIdle(c) {
		t.Fatal("a read started before the 10-minute retry time")
	}
	if calls := f.calls(); calls != 2 {
		t.Fatalf("reads before retry time = %d, want 2", calls)
	}
	f.configure(refreshed, nil, nil)
	atRetry := t25.Add(binanceCatalogRetry)
	if got := c.instruments(context.Background(), atRetry); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("search at retry time = %+v, want held BTCUSDT while the refresh starts", got)
	}
	joinCatalogRead(t, c)
	if calls := f.calls(); calls != 3 {
		t.Fatalf("reads at retry time = %d, want 3", calls)
	}
	if got := c.instruments(context.Background(), atRetry); len(got) != 1 || got[0].Symbol != "ETHUSDT" {
		t.Fatalf("search after refresh = %+v, want refreshed ETHUSDT", got)
	}
}

func TestBinanceCatalogPanickingReadReleasesWaiter(t *testing.T) {
	items := []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}
	f := &fakeBinance{instruments: items}
	c := &binanceCatalog{src: f}
	t0 := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	f.configure(items, nil, func(ctx context.Context, call int) error {
		panic("binance SpotInstruments panic")
	})
	waiter := make(chan struct {
		items []binancepublic.Instrument
		panic any
	}, 1)
	go func() {
		var out struct {
			items []binancepublic.Instrument
			panic any
		}
		defer func() {
			out.panic = recover()
			waiter <- out
		}()
		out.items = c.instruments(context.Background(), t0)
	}()
	select {
	case out := <-waiter:
		if out.panic != nil {
			t.Fatalf("the read panic escaped: %v", out.panic)
		}
		if len(out.items) != 0 {
			t.Fatalf("waiter got %d pairs from a panicking read, want none", len(out.items))
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter was not released when the read panicked")
	}
	if got := c.instruments(context.Background(), t0); len(got) != 0 {
		t.Fatalf("search in the retry window = %+v, want none", got)
	}
	if calls := f.calls(); calls != 1 {
		t.Fatalf("reads after panicking read and retry-window search = %d, want 1", calls)
	}
	f.configure(items, nil, nil)
	atRetry := t0.Add(binanceCatalogRetry)
	if got := c.instruments(context.Background(), atRetry); len(got) != 1 || got[0].Symbol != "BTCUSDT" {
		t.Fatalf("search after retry = %+v, want the read's BTCUSDT", got)
	}
	if calls := f.calls(); calls != 2 {
		t.Fatalf("reads after retry = %d, want 2", calls)
	}
}

func TestKRSearchIsUnchangedByCryptoVenues(t *testing.T) {
	b := &fakeBinance{instruments: []binancepublic.Instrument{{Symbol: "BTCUSDT", Base: "BTC", Quote: "USDT"}}}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930", Name: "삼성전자"}}
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, WithBinance(b))
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/symbol/search?market=kr&q=%EC%82%BC%EC%84%B1", nil))
	if w.Code != http.StatusSeeOther || !strings.Contains(w.Header().Get("Location"), "symbol=005930") || b.listCalls != 0 {
		t.Fatalf("kr search = %d %q, binance reads %d", w.Code, w.Header().Get("Location"), b.listCalls)
	}
}

// --- chart ------------------------------------------------------------------

// atNeverAsked is the AT chart source of a test that must not call AT.
type atNeverAsked struct {
	t     *testing.T
	calls int
}

func (a *atNeverAsked) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	a.calls++
	a.t.Errorf("regular chart reader called with %q", q.Symbol)
	return chartseries.Result{}, context.Canceled
}

func binanceChartHandler(t *testing.T, extra ...Option) (http.Handler, *[]*http.Request, *atNeverAsked) {
	t.Helper()
	reader, seen := klineFixtureReader(t)
	now := time.Date(2025, 12, 13, 10, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	never := &atNeverAsked{t: t}
	h, err := New(&fixture{}, append([]Option{WithChart(never), WithBinance(&fakeBinance{klines: reader})}, extra...)...)
	if err != nil {
		t.Fatal(err)
	}
	return h, seen, never
}

func TestBinanceChartDataComesFromSpotKlinesNotAT(t *testing.T) {
	h, seen, never := binanceChartHandler(t)
	body := request(t, h, "GET", "/symbol/chart?market=binance&symbol=BTCUSDT&tf=1h", false, http.StatusOK)
	d := chartJSON(t, body)
	if never.calls != 0 {
		t.Fatalf("AT called %d times for a Binance chart", never.calls)
	}
	if len(*seen) != 2 {
		t.Fatalf("klines requests = %d, want display and indicator warm-up", len(*seen))
	}
	q := (*seen)[0].URL
	if q.Host != "api.binance.com" || q.Path != "/api/v3/klines" || q.Query().Get("symbol") != "BTCUSDT" || q.Query().Get("interval") != "1h" {
		t.Errorf("klines request = %v", q)
	}
	warmup := (*seen)[1].URL
	firstOpen := strconv.FormatInt(d.FirstT*1000, 10)
	if warmup.Host != q.Host || warmup.Query().Get("interval") != "1h" || warmup.Query().Get("endTime") != firstOpen {
		t.Errorf("warm-up request = %v, want spot klines ending before the first display candle", warmup)
	}
	if d.Market != "binance" || d.Symbol != "BTCUSDT" || d.TF != "1h" || d.Currency != "USDT" || d.StepSec != 3600 {
		t.Errorf("chart identity = %+v", d)
	}
	if !strings.Contains(d.Source, "바이낸스 현물") {
		t.Errorf("source = %q", d.Source)
	}
	// Five closed bars; the 10:00 bar opens at the cutoff and is not drawn.
	if len(d.Bars) != 5 {
		t.Fatalf("bars = %d, want 5: %+v", len(d.Bars), d.Bars)
	}
	first, last := d.Bars[0], d.Bars[4]
	if first.T != 1765602000 || first.S != "ok" || first.O != "90371.81000000" || first.H != "90387.51000000" || first.L != "90269.00000000" || first.C != "90342.91000000" {
		t.Errorf("first bar = %+v", first)
	}
	if last.T != 1765616400 || last.C != "90422.57000000" {
		t.Errorf("last bar = %+v", last)
	}
	if d.LastT != last.T || d.FirstT != first.T {
		t.Errorf("slot range = %d..%d", d.FirstT, d.LastT)
	}
	// This short fixture cannot form a confirmed channel or Fibonacci leg.
	if d.Chan != nil || len(d.Fib) != 0 {
		t.Errorf("pivots=%d channel=%v fib=%d", len(d.Pivots), d.Chan, len(d.Fib))
	}
	requireText(t, body, "봉 출처 · 바이낸스 현물 공개 시세", "확정 피벗으로 채널을 구성할 수 없습니다", "BTCUSDT · 바이낸스 현물 차트")
	rejectText(t, body, "AT 저장 봉")
}

func TestBinanceChartReadErrorShowsReasonAndNeverFallsBackToAT(t *testing.T) {
	reader := binancepublic.NewWithTransport(roundTrip(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 503, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: nil}, nil
	}))
	never := &atNeverAsked{t: t}
	h, err := New(&fixture{}, WithChart(never), WithBinance(&fakeBinance{klines: reader}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/symbol/chart?market=binance&symbol=BTCUSDT&tf=1h", false, http.StatusOK)
	requireText(t, body, "바이낸스 현물 봉을 불러오지 못했습니다")
	rejectText(t, body, binanceNoPivotNote)
	if never.calls != 0 {
		t.Fatalf("AT called %d times", never.calls)
	}
}

func TestBinanceChartIsOffWithoutTheBinanceSource(t *testing.T) {
	h, err := New(&fixture{}, WithChart(&atNeverAsked{t: t}))
	if err != nil {
		t.Fatal(err)
	}
	request(t, h, "GET", "/symbol/chart?market=binance&symbol=BTCUSDT&tf=1h", false, http.StatusNotFound)
}

// --- keys -------------------------------------------------------------------

func TestChartLinesAndPlansAreKeyedByVenueAndSymbol(t *testing.T) {
	if got, want := predictionscore.BoardSymbol("binance", "BTCUSDT"), "BINANCE:BTCUSDT"; got != want {
		t.Fatalf("binance key = %q, want %q", got, want)
	}
	if got, want := predictionscore.BoardSymbol("upbit", "KRW-BTC"), "UPBIT:BTCKRW"; got != want {
		t.Fatalf("upbit key = %q, want %q", got, want)
	}
	lines := &memLines{}
	h, _, _ := binanceChartHandler(t, WithChartLines(lines))
	// One line on the Binance chart, drawn on its first bar.
	form := url.Values{"market": {"binance"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}, "kind": {"horizontal"}, "t1": {"1765602000"}, "p1": {"90300"}}
	if w := postChart(h, "/symbol/chart/lines", form, true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("save binance line = %d %s", w.Code, w.Body.String())
	}
	// And one under the Upbit key, as the Upbit chart would have saved it.
	lines.rows = append(lines.rows, predictions.LineRow{ID: 2, CreatedAt: nowFunc(), Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: "horizontal",
		Anchors: []predictions.Anchor{{At: time.Unix(1765602000, 0).UTC(), Price: "130000000"}}})
	if len(lines.rows) != 2 || lines.rows[0].Symbol != "BINANCE:BTCUSDT" {
		t.Fatalf("saved rows = %+v", lines.rows)
	}
	binanceChart := request(t, h, "GET", "/symbol/chart?market=binance&symbol=BTCUSDT&tf=1h", false, http.StatusOK)
	requireText(t, binanceChart, `data-line-id="1"`)
	rejectText(t, binanceChart, `data-line-id="2"`)
	// The Upbit line cannot be retired from the Binance chart.
	retire := url.Values{"market": {"binance"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}, "id": {"2"}}
	if w := postChart(h, "/symbol/chart/lines/retire", retire, true, sameOriginHeader); w.Code != http.StatusNotFound {
		t.Fatalf("retire across venues = %d", w.Code)
	}
	if lines.rows[1].RetiredAt != nil {
		t.Fatal("the Upbit line was retired from the Binance chart")
	}
	for _, f := range lines.filters {
		if f.Symbol != "BINANCE:BTCUSDT" {
			t.Errorf("lines of %q read on the Binance chart", f.Symbol)
		}
	}
}

// The line post keeps its 4 KiB body cap and its same-origin check ahead of
// any form read, for the binance market as for the others.
func TestChartLinePostBodyCapAndOriginComeBeforeFormParsing(t *testing.T) {
	h, _, _ := binanceChartHandler(t, WithChartLines(&memLines{}))
	form := url.Values{"market": {"binance"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}, "kind": {"horizontal"}, "label": {strings.Repeat("x", maxLineForm*2)}}
	if w := postChart(h, "/symbol/chart/lines", form, true, sameOriginHeader); w.Code != http.StatusBadRequest {
		t.Errorf("oversized same-origin post = %d, want 400 from the body cap", w.Code)
	}
	if w := postChart(h, "/symbol/chart/lines", form, true, "http://evil.example"); w.Code != http.StatusNotFound {
		t.Errorf("oversized cross-origin post = %d, want 404", w.Code)
	}
	// Without a Binance source the binance market is not available for lines.
	off, err := New(&fixture{}, WithChart(&atNeverAsked{t: t}), WithChartLines(&memLines{}))
	if err != nil {
		t.Fatal(err)
	}
	small := url.Values{"market": {"binance"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}, "kind": {"horizontal"}, "t1": {"1765602000"}, "p1": {"90300"}}
	if w := postChart(off, "/symbol/chart/lines", small, true, sameOriginHeader); w.Code != http.StatusNotFound {
		t.Errorf("binance line post without the binance source = %d, want 404", w.Code)
	}
}
