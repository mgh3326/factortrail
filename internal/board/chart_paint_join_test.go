package board

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// joinChartSource separates the chart API read from the stored reader so a
// test can block the API while stored bars are available.
type joinChartSource struct {
	mu          sync.Mutex
	apiCalls    int
	storedCalls int
	api         func(context.Context, chartseries.Request) (chartseries.Result, error)
	stored      func(context.Context, chartseries.Request) (chartseries.Result, error)
}

func (s *joinChartSource) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	s.mu.Lock()
	s.apiCalls++
	s.mu.Unlock()
	return s.api(ctx, q)
}

func (s *joinChartSource) ReadStoredChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	s.mu.Lock()
	s.storedCalls++
	s.mu.Unlock()
	return s.stored(ctx, q)
}

func (s *joinChartSource) counts() (api, stored int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.apiCalls, s.storedCalls
}

func firstPaintBars(source string) chartseries.Result {
	base := time.Date(2026, 1, 2, 9, 0, 0, 0, time.UTC)
	var bars []chartseries.Bar
	for i := range 3 {
		at := base.Add(time.Duration(i) * time.Hour)
		bars = append(bars, chartseries.Bar{
			Row:      chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "110", Low: "90", Close: "105"},
			End:      at.Add(time.Hour),
			Complete: true,
		})
	}
	return chartseries.Result{Source: source, Bars: bars}
}

// paintAPI blocks the chart API until released.
type paintAPI struct {
	gate    chan struct{}
	started chan struct{}
	calls   atomic.Int32
	release sync.Once
}

func newPaintAPI() *paintAPI {
	return &paintAPI{gate: make(chan struct{}), started: make(chan struct{}, 1)}
}

func (a *paintAPI) read(ctx context.Context, _ chartseries.Request) (chartseries.Result, error) {
	a.calls.Add(1)
	select {
	case a.started <- struct{}{}:
	default:
	}
	select {
	case <-a.gate:
	case <-ctx.Done():
		return chartseries.Result{}, ctx.Err()
	}
	return firstPaintBars(chartseries.Fillwire), nil
}

func (a *paintAPI) close() { a.release.Do(func() { close(a.gate) }) }

func withBarsPatience(t *testing.T, patience time.Duration) {
	t.Helper()
	saved := chartPaintWait
	chartPaintWait.bars = patience
	t.Cleanup(func() { chartPaintWait = saved })
}

func firstPaintRequest(h http.Handler) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, chartPath+"1h", nil)
	r.Header.Set("HX-Request", "true")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// Acceptance 1 and 2: a first paint that joins a running read without patience
// draws the stored bars after its patience, while the shared read stays the
// only API read and fills the cache when released.
func TestFirstPaintDrawsStoredBarsWhenJoinedReadIsSlow(t *testing.T) {
	withBarsPatience(t, 80*time.Millisecond)
	api := newPaintAPI()
	t.Cleanup(api.close)
	src := &joinChartSource{
		api: api.read,
		stored: func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return firstPaintBars(chartseries.Database), nil
		},
	}
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		pollDone <- httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	}()
	select {
	case <-api.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the poll did not reach the chart API")
	}
	paintDone := make(chan *httptest.ResponseRecorder, 1)
	start := time.Now()
	go func() { paintDone <- firstPaintRequest(h) }()
	var w *httptest.ResponseRecorder
	select {
	case w = <-paintDone:
	case <-time.After(time.Second):
		api.close()
		<-pollDone
		t.Fatal("the first paint waited for the blocked chart API")
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("the first paint took %s, want it bounded by its patience", took)
	}
	if w.Code != http.StatusOK {
		t.Fatalf("first paint status = %d", w.Code)
	}
	requireText(t, w.Body.String(), "data-data-url=", `class="chart-data"`, "봉 출처 · "+chartseries.Database)
	if calls, stored := src.counts(); calls != 1 || stored == 0 {
		t.Fatalf("chart reads api=%d stored=%d, want one API read and a stored read", calls, stored)
	}
	api.close()
	select {
	case poll := <-pollDone:
		if poll.Code != http.StatusOK {
			t.Fatalf("poll status = %d", poll.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the shared read did not finish after the API was released")
	}
	next := firstPaintRequest(h)
	if next.Code != http.StatusOK {
		t.Fatalf("next read status = %d", next.Code)
	}
	requireText(t, next.Body.String(), "봉 출처 · "+chartseries.Fillwire)
	rejectText(t, next.Body.String(), "봉 출처 · "+chartseries.Database)
	if calls, _ := src.counts(); calls != 1 {
		t.Fatalf("the next read made the chart API calls %d, want 1", calls)
	}
}

// Acceptance 3: when the joined read finishes within the patience its API
// bars are drawn and the stored fallback is never needed.
func TestFirstPaintUsesJoinedReadThatEndsInTime(t *testing.T) {
	withBarsPatience(t, 600*time.Millisecond)
	api := newPaintAPI()
	t.Cleanup(api.close)
	src := &joinChartSource{
		api: api.read,
		stored: func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return firstPaintBars(chartseries.Database), nil
		},
	}
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		pollDone <- httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	}()
	select {
	case <-api.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the poll did not reach the chart API")
	}
	paintDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { paintDone <- firstPaintRequest(h) }()
	time.Sleep(80 * time.Millisecond)
	api.close()
	var w *httptest.ResponseRecorder
	select {
	case w = <-paintDone:
	case <-time.After(2 * time.Second):
		t.Fatal("the first paint did not finish after the joined read ended")
	}
	if w.Code != http.StatusOK {
		t.Fatalf("first paint status = %d", w.Code)
	}
	requireText(t, w.Body.String(), "봉 출처 · "+chartseries.Fillwire)
	rejectText(t, w.Body.String(), "봉 출처 · "+chartseries.Database)
	if calls, stored := src.counts(); calls != 1 || stored != 0 {
		t.Fatalf("chart reads api=%d stored=%d, want 1 API read and no stored read", calls, stored)
	}
	<-pollDone
}

// Acceptance 4: when no stored bars can be used, the paint keeps waiting for
// the joined read and shows its API bars.
func TestFirstPaintWaitsForJoinedReadWithoutUsableStoredBars(t *testing.T) {
	cases := []struct {
		name   string
		source func(api *paintAPI, tried chan<- struct{}) chartseries.Source
	}{
		{
			name: "stored read fails",
			source: func(api *paintAPI, tried chan<- struct{}) chartseries.Source {
				return &joinChartSource{
					api: api.read,
					stored: func(context.Context, chartseries.Request) (chartseries.Result, error) {
						tried <- struct{}{}
						return chartseries.Result{}, errors.New("stored unavailable")
					},
				}
			},
		},
		{
			name: "stored bars are not usable",
			source: func(api *paintAPI, tried chan<- struct{}) chartseries.Source {
				return &joinChartSource{
					api: api.read,
					stored: func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
						tried <- struct{}{}
						return chartseries.Result{Source: chartseries.Database, Bars: []chartseries.Bar{{
							Row: chartseries.Row{At: q.From, Venue: "upbit", Open: "100", High: "110", Low: "90", Close: "105"},
						}}}, nil
					},
				}
			},
		},
		{
			name: "no stored reader",
			source: func(api *paintAPI, _ chan<- struct{}) chartseries.Source {
				return testChartSource(api.read)
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withBarsPatience(t, 60*time.Millisecond)
			api := newPaintAPI()
			t.Cleanup(api.close)
			tried := make(chan struct{}, 1)
			src := tc.source(api, tried)
			h := chartHandler(t, newChartUpstream(t), WithChart(src))
			pollDone := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				pollDone <- httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
			}()
			select {
			case <-api.started:
			case <-time.After(2 * time.Second):
				t.Fatal("the poll did not reach the chart API")
			}
			paintDone := make(chan *httptest.ResponseRecorder, 1)
			go func() { paintDone <- firstPaintRequest(h) }()
			if tc.name == "no stored reader" {
				time.Sleep(130 * time.Millisecond)
			} else {
				select {
				case <-tried:
				case <-time.After(2 * time.Second):
					t.Fatal("the first paint never tried the stored reader")
				}
			}
			select {
			case <-paintDone:
				t.Fatal("the first paint returned before the shared read ended")
			default:
			}
			api.close()
			var w *httptest.ResponseRecorder
			select {
			case w = <-paintDone:
			case <-time.After(2 * time.Second):
				t.Fatal("the first paint did not finish after the shared read ended")
			}
			if w.Code != http.StatusOK {
				t.Fatalf("first paint status = %d", w.Code)
			}
			requireText(t, w.Body.String(), "봉 출처 · "+chartseries.Fillwire)
			rejectText(t, w.Body.String(), "봉 출처 · "+chartseries.Database)
			if calls := api.calls.Load(); calls != 1 {
				t.Fatalf("chart API reads = %d, want 1", calls)
			}
			<-pollDone
		})
	}
}

// Acceptance 5: the paint's context ending during the wait returns promptly
// and does not stop the shared read.
func TestFirstPaintLeavesSharedReadWhenContextEnds(t *testing.T) {
	withBarsPatience(t, 2*time.Second)
	api := newPaintAPI()
	t.Cleanup(api.close)
	src := &joinChartSource{
		api: api.read,
		stored: func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return firstPaintBars(chartseries.Database), nil
		},
	}
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	pollDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		pollDone <- httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	}()
	select {
	case <-api.started:
	case <-time.After(2 * time.Second):
		t.Fatal("the poll did not reach the chart API")
	}
	ctx, cancel := context.WithCancel(context.Background())
	paintDone := make(chan struct{})
	go func() {
		r := httptest.NewRequest(http.MethodGet, chartPath+"1h", nil).WithContext(ctx)
		r.Header.Set("HX-Request", "true")
		h.ServeHTTP(httptest.NewRecorder(), r)
		close(paintDone)
	}()
	time.Sleep(60 * time.Millisecond)
	start := time.Now()
	cancel()
	select {
	case <-paintDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("the first paint did not return promptly after its context ended")
	}
	if took := time.Since(start); took > 500*time.Millisecond {
		t.Fatalf("the first paint took %s after its context ended", took)
	}
	select {
	case <-pollDone:
		t.Fatal("the shared read ended with the paint's context")
	default:
	}
	api.close()
	select {
	case poll := <-pollDone:
		if poll.Code != http.StatusOK {
			t.Fatalf("poll status = %d", poll.Code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the shared read did not go on after the paint left")
	}
	next := firstPaintRequest(h)
	requireText(t, next.Body.String(), "봉 출처 · "+chartseries.Fillwire)
	if calls, _ := src.counts(); calls != 1 {
		t.Fatalf("chart API reads = %d, want 1", calls)
	}
}
