package board

import (
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// slowMinutes is a minute fixture that answers only once gate is closed.
type slowMinutes struct {
	*minuteFixture
	gate chan struct{}
	mu   sync.Mutex
}

func (s *slowMinutes) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	select {
	case <-s.gate:
	case <-ctx.Done():
		return chartapi.Response{}, chartapi.ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	q.From, q.To = q.From.UTC(), q.To.UTC() // the fixture is keyed by UTC instants
	return s.minuteFixture.Bars(ctx, q)
}

func shortPaint(t *testing.T, bound time.Duration) {
	t.Helper()
	saved := chartPaintWait
	chartPaintWait.predictions, chartPaintWait.positions = bound, bound
	t.Cleanup(func() { chartPaintWait = saved })
}

var posRetryLink = regexp.MustCompile(`hx-get="(/symbol/chart\?[^"]*positions=wait[^"]*)" hx-trigger="load delay:2s"`)

// A slow position replay does not hold the chart: the panel says it is still
// working and reads itself again, and that read waits for the replay.
func TestChartDrawsBeforeASlowPositionReplay(t *testing.T) {
	shortPaint(t, 50*time.Millisecond)
	minutes := &slowMinutes{minuteFixture: seededMinutes(""), gate: make(chan struct{})}
	h := positionsHandler(t, &memPositions{rows: seededRows()}, minutes)
	start := time.Now()
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	if took := time.Since(start); took > time.Second {
		t.Errorf("the chart waited %s on the replay", took)
	}
	requireText(t, body, `class="chart-data"`, "data-pos-pending", "가상 포지션 1개")
	rejectText(t, body, `data-status="stopped"`)
	// The form to start a position is usable at once, and only the list is
	// read again, so what is typed there stays.
	requireText(t, body, `aria-label="포지션 시작"`, `<div id="chart-pos-list" hx-get=`, `hx-target="this"`)
	link := posRetryLink.FindStringSubmatch(body)
	if link == nil {
		t.Fatalf("no retry link in the panel")
	}
	time.AfterFunc(100*time.Millisecond, func() { close(minutes.gate) })
	again := request(t, h, http.MethodGet, strings.ReplaceAll(link[1], "&amp;", "&"), true, http.StatusOK)
	requireText(t, again, `<div id="chart-pos-list"`, `data-status="stopped"`)
	rejectText(t, again, "data-pos-pending", "positions=wait", `id="symbol-chart"`, `class="chart-data"`, `aria-label="포지션 시작"`)
}

// The predictions are bounded on first paint, and the reads beside the bars are
// named in Server-Timing.
func TestChartFirstPaintBoundsAndTimesTheReadsBesideTheBars(t *testing.T) {
	shortPaint(t, 50*time.Millisecond)
	board := positionsHandler(t, &memPositions{rows: seededRows()}, seededMinutes(""),
		WithPredictions(hungPredictions{}, nil), WithChartLines(&memLines{}))
	h := observe.InstrumentBoard(board, observe.NewMetrics(), nil, slog.New(slog.DiscardHandler))
	start := time.Now()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, chartPath+"1h", nil)
	r.Header.Set("HX-Request", "true")
	h.ServeHTTP(w, r)
	if took := time.Since(start); w.Code != http.StatusOK || took > 2*time.Second {
		t.Fatalf("chart = %d in %s", w.Code, took)
	}
	requireText(t, w.Body.String(), `class="chart-data"`, "예측을 불러오지 못했습니다")
	timing := w.Header().Get("Server-Timing")
	for _, stage := range []string{"chart.bars", "chart.predictions", "chart.lines", "chart.positions", "chart.compute"} {
		if !strings.Contains(timing, stage+";dur=") {
			t.Errorf("Server-Timing %q lacks %s", timing, stage)
		}
	}
}

// hungPredictions answers only when its read is given up.
type hungPredictions struct{}

func (hungPredictions) List(ctx context.Context, _ predictions.Filter) ([]predictions.Row, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// slowStore answers each store read after a delay, unless it is given up.
func slowStore(ctx context.Context) error {
	select {
	case <-time.After(150 * time.Millisecond):
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type slowLines struct{ LineSource }

func (s slowLines) ListLines(ctx context.Context, f predictions.LineFilter) ([]predictions.LineRow, error) {
	if err := slowStore(ctx); err != nil {
		return nil, err
	}
	return s.LineSource.ListLines(ctx, f)
}

type slowPositions struct{ PositionSource }

func (s slowPositions) ListPositions(ctx context.Context, f predictions.PositionFilter) ([]predictions.PositionEventRow, error) {
	if err := slowStore(ctx); err != nil {
		return nil, err
	}
	return s.PositionSource.ListPositions(ctx, f)
}

type slowPlans struct{ planStub }

func (s slowPlans) ListPlans(ctx context.Context, f predictions.PlanFilter) ([]predictions.PlanRow, error) {
	if err := slowStore(ctx); err != nil {
		return nil, err
	}
	return s.planStub.ListPlans(ctx, f)
}

// A store slower than the first paint's bounds still leaves every control on
// the panel.
func TestChartFirstPaintKeepsItsControlsBehindASlowStore(t *testing.T) {
	saved := chartPaintWait
	chartPaintWait.predictions = 50 * time.Millisecond
	t.Cleanup(func() { chartPaintWait = saved })
	mem := &memPositions{rows: seededRows()}
	minutes := seededMinutes("")
	plan := predictions.PlanRow{ID: 7, Author: "synthetic", Symbol: "UPBIT:BTCKRW", TF: "1h", Side: "short", EntryLow: "48582.58", EntryHigh: "50433.05",
		EntryRule: "touch", Stop: "51100.24", Targets: []string{"46191"}}
	h := positionsHandler(t, mem, minutes, WithPositions(slowPositions{mem}, minutes),
		WithChartLines(slowLines{&memLines{}}), WithTradePlans(slowPlans{planStub{rows: []predictions.PlanRow{plan}}}, nil))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `class="chart-draw"`, "chart-drawn", `aria-label="포지션 시작"`, `data-status="stopped"`, `<option value="7">`)
}

// A stored series with nothing the chart would plot is not served early: the
// panel waits for the chart API instead of drawing no chart at all.
func TestChartWaitsWhenStoredBarsAreOutsideTheView(t *testing.T) {
	saved := chartPaintWait
	chartPaintWait.bars = 40 * time.Millisecond
	t.Cleanup(func() { chartPaintWait = saved })
	minutes := seededMinutes("")
	for at, bar := range minutes.bars {
		bar.Volume = "1" // the chart's buckets need it, position replay does not
		minutes.bars[at] = bar
	}
	api := &slowMinutes{minuteFixture: minutes, gate: make(chan struct{})}
	stored := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		// Inside the reader's padded window, before the first day shown.
		return chartseries.Result{Source: chartseries.Database, Bars: []chartseries.Bar{{Row: chartseries.Row{
			At: q.From, Venue: "upbit", Open: "1", High: "1", Low: "1", Close: "1"}}}}, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(chartseries.Readers{API: api, Stored: stored}))
	time.AfterFunc(200*time.Millisecond, func() { close(api.gate) })
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "data-data-url=", `class="chart-data"`, "봉 출처 · "+chartseries.Fillwire)
}

// lateChart answers a patient read with stored bars and serves the whole series
// on later.
func lateChart(t *testing.T, later chan chartseries.Result) (testChartSource, chartseries.Result) {
	t.Helper()
	upstream := newChartUpstream(t)
	full, err := upstream.ReadChart(context.Background(), chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h",
		From: time.Date(2025, 12, 20, 0, 0, 0, 0, kst), Until: time.Date(2026, 1, 3, 0, 0, 0, 0, kst), AsOf: nowFunc()})
	if err != nil {
		t.Fatal(err)
	}
	full.Source = chartseries.Fillwire
	return func(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
		out, err := upstream.ReadChart(ctx, q)
		if q.Patience > 0 {
			out.Source, out.Later = chartseries.Database, later
		}
		return out, err
	}, full
}

// The poll of a chart drawn from stored bars waits for the series still on its
// way instead of taking the stored one as complete.
func TestPollJoinsTheSeriesStillArriving(t *testing.T) {
	later := make(chan chartseries.Result, 1)
	src, full := lateChart(t, later)
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	requireText(t, request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK), "봉 출처 · "+chartseries.Database)
	time.AfterFunc(100*time.Millisecond, func() { later <- full; close(later) })
	poll := request(t, h, http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h", false, http.StatusOK)
	requireText(t, poll, chartseries.Fillwire)
}

// A series that arrived before the stored answer was cached is not lost.
func TestSeriesArrivingAtOnceIsDrawn(t *testing.T) {
	later := make(chan chartseries.Result, 1)
	src, full := lateChart(t, later)
	later <- full
	close(later)
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	for range 2 {
		requireText(t, request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK), "봉 출처 · "+chartseries.Fillwire)
	}
}

// The series the chart API serves after stored bars were answered is what the
// next read of the chart draws.
func TestChartKeepsTheSeriesThatArrivedLate(t *testing.T) {
	later := make(chan chartseries.Result, 1)
	var calls sync.Map
	upstream := newChartUpstream(t)
	src := testChartSource(func(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
		out, err := upstream.ReadChart(ctx, q)
		if _, again := calls.LoadOrStore("read", true); again {
			t.Error("the series was read again inside its cache time")
		}
		out.Source, out.Later = chartseries.Database, later
		return out, err
	})
	h := chartHandler(t, upstream, WithChart(src))
	requireText(t, request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK), "봉 출처 · "+chartseries.Database)
	full, err := upstream.ReadChart(context.Background(), chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h",
		From: time.Date(2025, 12, 20, 0, 0, 0, 0, kst), Until: time.Date(2026, 1, 3, 0, 0, 0, 0, kst), AsOf: nowFunc()})
	if err != nil {
		t.Fatal(err)
	}
	full.Source = chartseries.Fillwire
	later <- full
	close(later)
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK), "봉 출처 · "+chartseries.Fillwire) {
		if time.Now().After(deadline) {
			t.Fatal("the late series never reached the chart")
		}
		time.Sleep(time.Millisecond)
	}
}

// Only the panel's first paint gives up on the chart API early: the poll and
// the board's own scans wait for the whole series.
func TestOnlyFirstPaintIsImpatientWithTheChartAPI(t *testing.T) {
	upstream := newChartUpstream(t)
	var mu sync.Mutex
	var waited []time.Duration
	src := testChartSource(func(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
		mu.Lock()
		waited = append(waited, q.Patience)
		mu.Unlock()
		return upstream.ReadChart(ctx, q)
	})
	h := chartHandler(t, upstream, WithChart(src))
	request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	request(t, h, http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-ETH&tf=1h", false, http.StatusOK)
	mu.Lock()
	defer mu.Unlock()
	if len(waited) != 2 || waited[0] != chartPaintWait.bars || waited[1] != 0 {
		t.Errorf("patience of the reads = %v, want %v then 0", waited, chartPaintWait.bars)
	}
}
