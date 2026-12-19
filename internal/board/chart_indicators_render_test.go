package board

import (
	"context"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

func renderChartBars(start time.Time, shift time.Duration) []chartBar {
	start = start.Add(shift)
	out := make([]chartBar, 0, 80)
	for i := range 80 {
		if i >= 30 && i <= 32 {
			continue
		}
		at := start.Add(time.Duration(i) * time.Hour)
		price := strconv.FormatFloat(100+float64(i)*0.4+4*math.Sin(float64(i)/5), 'f', 2, 64)
		out = append(out, chartBar{
			At: at, End: at.Add(time.Hour), Known: true,
			OpenS: price, HighS: price, LowS: price, CloseS: price,
		})
	}
	return out
}

func renderChartSource(bars []chartBar) testChartSource {
	return func(context.Context, chartseries.Request) (chartseries.Result, error) {
		out := chartseries.Result{Source: chartseries.Database}
		for _, b := range bars {
			s := b.CloseS
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: b.At, Venue: "upbit", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: b.End, Complete: true, Expected: 60, Present: 60,
			})
		}
		return out, nil
	}
}

const indicatorRenderProbe = `
window.addEventListener('error', (event) => {
  document.documentElement.dataset.chartProbe = 'error:' + event.message;
});
const api = {rsiChart: null, axis: null, axisData: [], hits: new Set(), texts: new Set()};
window.__probeApi = api;
window.setInterval = (fn) => { window.__poll = fn; return 1; };
Object.defineProperty(window, 'LightweightCharts', {configurable: true, set(library) {
  const wrapped = {...library, createChart(holder, options) {
    const chart = library.createChart(holder, options);
    const rsi = Boolean(holder.closest && holder.closest('.chart-rsi-pane'));
    if (rsi) api.rsiChart = chart;
    const addLine = chart.addLineSeries.bind(chart);
    chart.addLineSeries = (opts) => {
      const series = addLine(opts);
      if (rsi && opts && opts.lineVisible === false && opts.pointMarkersVisible === false && opts.lastValueVisible === false) {
        api.axis = series;
      }
      const setData = series.setData.bind(series);
      series.setData = (data) => {
        if (rsi && series === api.axis) api.axisData = data.map((pt) => pt.time);
        return setData(data);
      };
      return series;
    };
    if (rsi && MODE === 'second') {
      const originalTimeScale = chart.timeScale.bind(chart);
      let wrapped = false;
      chart.timeScale = () => {
        const ts = originalTimeScale();
        if (!wrapped) {
          wrapped = true;
          const setRange = ts.setVisibleLogicalRange.bind(ts);
          ts.setVisibleLogicalRange = () => setRange({from: 34, to: 70});
        }
        return ts;
      };
    }
    return chart;
  }};
  Object.defineProperty(window, 'LightweightCharts', {value: wrapped, configurable: true});
}});
let lastMove = null;
const origMove = CanvasRenderingContext2D.prototype.moveTo;
CanvasRenderingContext2D.prototype.moveTo = function(x, y) {
  lastMove = {ctx: this, x, y};
  return origMove.call(this, x, y);
};
const origLine = CanvasRenderingContext2D.prototype.lineTo;
CanvasRenderingContext2D.prototype.lineTo = function(x, y) {
  if (this.canvas && this.canvas.closest && this.canvas.closest('.chart-rsi-pane')) {
    const fromX = lastMove && lastMove.ctx === this ? lastMove.x : x;
    const fromY = lastMove && lastMove.ctx === this ? lastMove.y : y;
    if (Math.abs(y - fromY) < 0.6 && Math.abs(x - fromX) > 5) {
      const ratio = this.canvas.width / (this.canvas.getBoundingClientRect().width || this.canvas.width);
      api.hits.add(Math.round((y / ratio) * 10) / 10);
    }
  }
  lastMove = null;
  return origLine.call(this, x, y);
};
const origText = CanvasRenderingContext2D.prototype.fillText;
CanvasRenderingContext2D.prototype.fillText = function(text, ...rest) {
  if (this.canvas && this.canvas.closest && this.canvas.closest('.chart-rsi-pane')) api.texts.add(String(text));
  return origText.call(this, text, ...rest);
};
function guideCheck() {
  if (!api.axis || !api.rsiChart) return {ok: false, why: 'axis missing'};
  const ys = [30, 50, 70].map((p) => api.axis.priceToCoordinate(p));
  const hits = Array.from(api.hits);
  const texts = Array.from(api.texts);
  const missing = ys.filter((y) => y != null && !hits.some((h) => Math.abs(h - y) < 1.5));
  const missingLabels = [30, 50, 70].filter((p) => !texts.some((text) => parseFloat(text) === p));
  return {ok: missing.length === 0 && missingLabels.length === 0, ys, hits, texts, missing, missingLabels};
}
const wait = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const frame = () => new Promise((resolve) => {
  let done = false;
  const finish = () => { if (!done) { done = true; resolve(); } };
  if (window.requestAnimationFrame) window.requestAnimationFrame(() => window.requestAnimationFrame(finish));
  setTimeout(finish, 250);
});
const MODE = window.__probeMode || 'one';
(async () => {
  try {
    if (MODE === 'poll') {
      for (let i = 0; i < 80; i++) {
        await wait(10);
        if (api.axis && api.axisData.length && window.__poll) break;
      }
      api.hits = new Set();
      api.texts = new Set();
      await fetch('/phase2');
      await window.__poll();
      await wait(400);
      const afterTimes = api.axisData.slice();
      const afterPoll = guideCheck();
      const axisShifted = afterTimes[0] === Number(window.__expectedShiftFirst);
      const result = {afterPoll, afterFirst: afterTimes[0], axisShifted};
      document.documentElement.dataset.chartProbe = (afterPoll.ok && axisShifted) ? 'ok' : JSON.stringify(result);
      return;
    }
    for (let i = 0; i < 60; i++) {
      await wait(50);
      if (api.axis && api.axisData.length) break;
    }
    await wait(200);
    const check = guideCheck();
    const result = {check, mode: MODE};
    document.documentElement.dataset.chartProbe = check.ok ? 'ok' : JSON.stringify(result);
  } catch (error) {
    document.documentElement.dataset.chartProbe = 'error:' + error.message;
  }
})();
`

func TestChartIndicatorRendererGuides(t *testing.T) {
	chrome := os.Getenv("BOARD_TEST_CHROME")
	if chrome == "" {
		t.Skip("set BOARD_TEST_CHROME to a headless browser command that dumps the DOM")
	}
	now := time.Date(2026, 12, 19, 12, 30, 0, 0, time.UTC)
	baseStart := now.Truncate(time.Hour).Add(-80 * time.Hour)
	initialBars := renderChartBars(baseStart, 0)
	shiftedBars := renderChartBars(baseStart, -time.Hour)

	newHandler := func(bars []chartBar) http.Handler {
		h := chartHandler(t, newChartUpstream(t), WithChart(renderChartSource(bars)))
		nowFunc = func() time.Time { return now }
		t.Cleanup(func() { nowFunc = time.Now })
		return h
	}
	hInit := newHandler(initialBars)
	fragment := request(t, hInit, "GET", chartPath+"1h", true, 200)
	initialPoll := request(t, hInit, "GET", chartDataLink("upbit", "KRW-BTC", "1h"), false, 200)
	shiftedPoll := request(t, newHandler(shiftedBars), "GET", chartDataLink("upbit", "KRW-BTC", "1h"), false, 200)
	initialData := chartJSON(t, fragment)
	shiftFirst := initialData.FirstT - 3600

	for _, mode := range []string{"one", "second", "poll"} {
		t.Run(mode, func(t *testing.T) {
			var shifted atomic.Bool
			mux := http.NewServeMux()
			mux.Handle("/assets/", http.StripPrefix("/assets/", http.FileServer(http.Dir("assets"))))
			mux.HandleFunc("/phase2", func(w http.ResponseWriter, _ *http.Request) {
				shifted.Store(true)
				_, _ = w.Write([]byte("ok"))
			})
			mux.HandleFunc("/symbol/chart/data", func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				if shifted.Load() {
					_, _ = w.Write([]byte(shiftedPoll))
					return
				}
				_, _ = w.Write([]byte(initialPoll))
			})
			mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/" {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/html; charset=utf-8")
				_, _ = w.Write([]byte(`<!doctype html><html><head><style>
#symbol-chart .chart-canvas{width:600px;height:300px}
#symbol-chart .chart-panes{display:block}
#symbol-chart .chart-pane{display:block}
#symbol-chart .chart-pane-canvas{width:600px;height:125px}
#symbol-chart .chart-indicators select{display:inline-block}
</style><script>window.__probeMode='` + mode + `';window.__expectedShiftFirst=` + strconv.FormatInt(shiftFirst, 10) + `;</script><script>` + indicatorRenderProbe + `</script></head><body>` + fragment +
					`<script src="/assets/lightweight-charts.standalone.production.js"></script><script src="/assets/chart.js"></script></body></html>`))
			})
			server := httptest.NewServer(mux)
			defer server.Close()

			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu",
				"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=1200,900",
				"--virtual-time-budget=5000", "--dump-dom", server.URL+"/")
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("headless browser: %v", err)
			}
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "data-chart-probe=") {
					if !strings.Contains(line, `data-chart-probe="ok"`) {
						t.Fatalf("renderer probe failed: %s", line)
					}
					return
				}
			}
			t.Fatalf("renderer probe did not run: %.300s", out)
		})
	}
}
