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
	return s.minuteFixture.Bars(ctx, q)
}

func shortPaint(t *testing.T, bound time.Duration) {
	t.Helper()
	saved := chartPaintWait
	chartPaintWait.extras, chartPaintWait.positions = bound, bound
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
	rejectText(t, body, `data-status="stopped"`, `aria-label="포지션 시작"`)
	link := posRetryLink.FindStringSubmatch(body)
	if link == nil {
		t.Fatalf("no retry link in the panel")
	}
	time.AfterFunc(100*time.Millisecond, func() { close(minutes.gate) })
	again := request(t, h, http.MethodGet, strings.ReplaceAll(link[1], "&amp;", "&"), true, http.StatusOK)
	requireText(t, again, `data-status="stopped"`, `aria-label="포지션 시작"`)
	rejectText(t, again, "data-pos-pending", "positions=wait")
}

// The store reads beside the bars are bounded on first paint and are named in
// Server-Timing.
func TestChartFirstPaintBoundsAndTimesTheReadsBesideTheBars(t *testing.T) {
	shortPaint(t, 50*time.Millisecond)
	board := positionsHandler(t, &memPositions{rows: seededRows()}, seededMinutes(""),
		WithPredictions(hungPredictions{}, nil), WithChartLines(hungLines{}))
	h := observe.InstrumentBoard(board, observe.NewMetrics(), nil, slog.New(slog.DiscardHandler))
	start := time.Now()
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, chartPath+"1h", nil)
	r.Header.Set("HX-Request", "true")
	h.ServeHTTP(w, r)
	if took := time.Since(start); w.Code != http.StatusOK || took > 2*time.Second {
		t.Fatalf("chart = %d in %s", w.Code, took)
	}
	requireText(t, w.Body.String(), `class="chart-data"`, "예측을 불러오지 못했습니다", "그린 선을 불러오지 못했습니다")
	timing := w.Header().Get("Server-Timing")
	for _, stage := range []string{"chart.bars", "chart.predictions", "chart.lines", "chart.positions", "chart.compute"} {
		if !strings.Contains(timing, stage+";dur=") {
			t.Errorf("Server-Timing %q lacks %s", timing, stage)
		}
	}
}

// hungPredictions and hungLines answer only when their read is given up.
type hungPredictions struct{}

func (hungPredictions) List(ctx context.Context, _ predictions.Filter) ([]predictions.Row, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type hungLines struct{ LineSource }

func (hungLines) ListLines(ctx context.Context, _ predictions.LineFilter) ([]predictions.LineRow, error) {
	<-ctx.Done()
	return nil, ctx.Err()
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
