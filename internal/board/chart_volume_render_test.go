package board

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

func volumeSeriesBars(base time.Time, count int, omit int, volumes map[int]string) []chartseries.Bar {
	bars := make([]chartseries.Bar, 0, count)
	for i := range count {
		if i == omit {
			continue
		}
		at := base.Add(time.Duration(i) * time.Hour)
		volume := "10"
		if value, ok := volumes[i]; ok {
			volume = value
		}
		bars = append(bars, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "101", Low: "99", Close: "100", Volume: volume},
			End: at.Add(time.Hour), Complete: true, Expected: 60, Present: 60,
		})
	}
	return bars
}

func volumeChartFragment(t *testing.T, bars []chartseries.Bar, now time.Time) string {
	t.Helper()
	source := testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{Source: chartseries.Database, Bars: bars}, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(source))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	fragment := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	return regexp.MustCompile(` data-data-url="[^"]*"`).ReplaceAllString(fragment, "")
}

func TestChartVolumeRendererGapsAndForming(t *testing.T) {
	chrome := testBrowser(t)
	t.Run("average gap line break", func(t *testing.T) {
		base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
		bars := volumeSeriesBars(base, 45, 25, nil)
		fragment := volumeChartFragment(t, bars, base.Add(46*time.Hour))
		result := runVolumeProbe(t, chrome, fragment, "gap", 1000, 900)
		var got struct {
			OK         bool `json:"ok"`
			AtBefore   int  `json:"atBefore"`
			AtMissing  int  `json:"atMissing"`
			Canvases   int  `json:"canvases"`
			InnerWidth int  `json:"innerWidth"`
		}
		if err := json.Unmarshal([]byte(result), &got); err != nil || !got.OK || got.AtBefore == 0 || got.AtMissing != 0 {
			t.Fatalf("average gap probe = %s", result)
		}
	})
	t.Run("forming volume cap at phone width", func(t *testing.T) {
		base := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
		volumes := map[int]string{100: "15", 335: "15"}
		bars := volumeSeriesBars(base, 336, -1, volumes)
		now := time.Date(2026, 1, 15, 23, 30, 0, 0, kst)
		fragment := volumeChartFragment(t, bars, now)
		result := runVolumeProbe(t, chrome, fragment, "forming", 390, 844)
		var got struct {
			OK          bool    `json:"ok"`
			FormArea    int     `json:"formArea"`
			FinishArea  int     `json:"finishArea"`
			Spacing     float64 `json:"spacing"`
			FormingTop  int     `json:"formingTop"`
			FinishedTop int     `json:"finishedTop"`
			InnerWidth  int     `json:"innerWidth"`
		}
		if err := json.Unmarshal([]byte(result), &got); err != nil || !got.OK || got.InnerWidth > 599 || got.Spacing > 2 || got.FormingTop+1 >= got.FinishedTop {
			t.Fatalf("forming volume probe = %s", result)
		}
	})
}

func volumePageHTML(fragment, mode string) string {
	return `<!doctype html><html><head><meta charset="utf-8"><style>
:root{--accent:#9cb8ff;--hit:#26a69a;--miss:#ff9800;--up:#ef5350;--down:#2962ff;--muted:#888;--border:#444;--panel:#111;--drawn:#ffd24d;}
html,body{margin:0;padding:0;background:#111}
#symbol-chart{padding:0 .75rem}
#symbol-chart .chart-canvas{width:100%;height:240px}
#symbol-chart .chart-panes{display:block}
#symbol-chart .chart-pane{display:block}
#symbol-chart .chart-pane-canvas{width:100%;height:125px}
</style><script>
try { localStorage.setItem('board.chart.toggle.pane', '1'); } catch (_) {}
window.__volumeMode = ` + strconv.Quote(mode) + `;
if (location.protocol === 'file:') {
  window.fetch = async () => ({ok: true, json: async () => ({panes: [], pending: false, retry: false})});
}
</script><script>` + volumeRenderProbe + `</script></head><body>` + fragment +
		`<pre id="chart-volume-result"></pre><script src="/assets/lightweight-charts.standalone.production.js"></script><script src="/assets/chart.js"></script></body></html>`
}

func runVolumeProbe(t *testing.T, chrome, fragment, mode string, width, height int) string {
	t.Helper()
	assets, err := filepath.Abs("assets")
	if err != nil {
		t.Fatal(err)
	}
	page := strings.ReplaceAll(volumePageHTML(fragment, mode), `src="/assets/`, `src="file://`+filepath.ToSlash(assets)+`/`)
	pageFile := filepath.Join(t.TempDir(), "page.html")
	if err := os.WriteFile(pageFile, []byte(page), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out := browserDOM(ctx, t, chrome, "file://"+filepath.ToSlash(pageFile), width, height,
		"document.getElementById('chart-volume-result')?.textContent", "--allow-file-access-from-files")
	return probeResult(t, out)
}

func probeResult(t *testing.T, out []byte) string {
	t.Helper()
	match := regexp.MustCompile(`(?s)<pre id="chart-volume-result">(.*?)</pre>`).FindSubmatch(out)
	if len(match) != 2 || len(match[1]) == 0 {
		t.Fatalf("volume probe did not run: %.1200s", out)
	}
	return strings.TrimSpace(string(match[1]))
}

const volumeRenderProbe = `
const api = {charts: []};
const report = (value) => { const out = document.getElementById('chart-volume-result'); if (out) out.textContent = JSON.stringify(value); };
window.addEventListener('error', (event) => report({error: event.message}));
Object.defineProperty(window, 'LightweightCharts', {configurable: true, set(library) {
  const wrapped = {...library, createChart(holder, options) {
    const chart = library.createChart(holder, options);
    const entry = {holder, chart, series: []};
    api.charts.push(entry);
    for (const method of ['addLineSeries', 'addCandlestickSeries', 'addHistogramSeries']) {
      const original = chart[method].bind(chart);
      chart[method] = (seriesOptions = {}) => {
        const handle = original(seriesOptions);
        const record = {method, options: seriesOptions, data: null, handle};
        const setData = handle.setData.bind(handle);
        handle.setData = (data) => { record.data = data; return setData(data); };
        entry.series.push(record);
        return handle;
      };
    }
    return chart;
  }};
  Object.defineProperty(window, 'LightweightCharts', {value: wrapped, configurable: true});
}});
const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
const volumeEntry = () => api.charts.find((entry) => entry.holder.classList?.contains('chart-pane-canvas') &&
  entry.holder.getAttribute('aria-label') === '거래량');
function canvasImages(entry) {
  return [...entry.holder.querySelectorAll('canvas')].map((canvas) => {
    const rect = canvas.getBoundingClientRect();
    if (!canvas.width || !canvas.height || rect.width <= 0 || rect.height <= 0) return null;
    const ctx = canvas.getContext('2d');
    if (!ctx) return null;
    let image;
    try { image = ctx.getImageData(0, 0, canvas.width, canvas.height); } catch (_) { return null; }
    return {canvas, rect, image};
  }).filter(Boolean);
}
function near(r, g, b, target, tolerance) {
  return Math.abs(r - target[0]) <= tolerance && Math.abs(g - target[1]) <= tolerance &&
    Math.abs(b - target[2]) <= tolerance;
}
function sample(entry, images, x, y, radius, target, tolerance) {
  const holder = entry.holder.getBoundingClientRect();
  let count = 0, top = null;
  for (const {canvas, rect, image} of images) {
    const sx = canvas.width / rect.width, sy = canvas.height / rect.height;
    const cx = Math.round((holder.left + x - rect.left) * sx);
    const cy = Math.round((holder.top + y - rect.top) * sy);
    const rx = Math.max(1, Math.ceil(radius * sx)), ry = Math.max(1, Math.ceil(radius * sy));
    for (let py = cy - ry; py <= cy + ry; py++) {
      for (let px = cx - rx; px <= cx + rx; px++) {
        if (px < 0 || py < 0 || px >= image.width || py >= image.height) continue;
        const i = (py * image.width + px) * 4;
        if (image.data[i + 3] > 32 && near(image.data[i], image.data[i + 1], image.data[i + 2], target, tolerance)) {
          count++;
          if (top == null || py < top) top = py;
        }
      }
    }
  }
  return {count, top};
}
window.addEventListener('load', async () => {
  try {
    for (let i = 0; i < 80 && !volumeEntry(); i++) await sleep(50);
    if (!volumeEntry()) {
      const box = document.querySelector('.chart-pane-toggle');
      if (box) { box.checked = true; box.dispatchEvent(new Event('change')); }
      for (let i = 0; i < 80 && !volumeEntry(); i++) await sleep(50);
    }
    const entry = volumeEntry();
    if (!entry) throw new Error('volume pane chart missing');
    const seed = JSON.parse(document.querySelector('.chart-data').textContent);
    const pane = (seed.panes || []).find((p) => p.id === 'volume');
    if (!pane) throw new Error('volume pane data missing');
    const chart = entry.chart;
    // The charts apply their fit and paint only in animation frames, which no
    // fixed sleep promises. Measure until the sampled bars are painted where the
    // time scale puts them, for at most 10s; the last measurement is reported.
    const measure = () => {
      const images = canvasImages(entry);
      if (!images.length) throw new Error('no volume pane canvases');
      if (window.__volumeMode === 'gap') {
        const averagePoints = pane.series[1].points;
        let missing = -1;
        for (let i = 1; i < averagePoints.length - 1; i++) {
          if (averagePoints[i].value == null && averagePoints[i - 1].value != null && averagePoints[i + 1].value != null) {
            missing = i;
            break;
          }
        }
        if (missing < 0) throw new Error('no missing average slot between valid observations');
        const average = entry.series.find((s) => s.method === 'addLineSeries' && s.options.visible !== false &&
          s.options.lineVisible !== false);
        if (!average) throw new Error('average line series missing');
        const histogram = entry.series.find((s) => s.method === 'addHistogramSeries');
        const xBefore = chart.timeScale().timeToCoordinate(averagePoints[missing - 1].time);
        const xMissing = chart.timeScale().timeToCoordinate(averagePoints[missing].time);
        const y = histogram.handle.priceToCoordinate(averagePoints[missing - 1].value);
        if ([xBefore, xMissing, y].some((v) => v == null)) throw new Error('average coordinates missing ' + JSON.stringify({xBefore, xMissing, y, value: averagePoints[missing - 1].value, points: averagePoints.length, missing, series: entry.series.map((s) => ({method: s.method, visible: s.options.visible, lineVisible: s.options.lineVisible, n: s.data && s.data.length}))}));
        const before = sample(entry, images, xBefore, y, 2, [38, 166, 154], 80);
        const missingAt = sample(entry, images, xMissing, y, 2, [38, 166, 154], 80);
        return {drawn: before.count > 0, value: {ok: before.count > 0 && missingAt.count === 0, atBefore: before.count, atMissing: missingAt.count,
          canvases: images.length, innerWidth: innerWidth, series: entry.series.map((s) => ({method: s.method, visible: s.options.visible, lineVisible: s.options.lineVisible, n: s.data && s.data.length}))}};
      } else {
        const volumePoints = pane.series[0].points;
        const forming = volumePoints.find((p) => p.forming && p.value != null);
        if (!forming) throw new Error('forming volume point missing');
        const finished = volumePoints.find((p) => !p.forming && p.value != null && p.value === forming.value);
        if (!finished) throw new Error('finished comparison volume point missing');
        const histogram = entry.series.find((s) => s.method === 'addHistogramSeries');
        if (!histogram) throw new Error('volume histogram series missing');
        const xForming = chart.timeScale().timeToCoordinate(forming.time);
        const xFinished = chart.timeScale().timeToCoordinate(finished.time);
        const y = histogram.handle.priceToCoordinate(forming.value);
        if ([xForming, xFinished, y].some((v) => v == null)) throw new Error('volume coordinates missing ' + JSON.stringify({xForming, xFinished, y, forming, finished}));
        const form = sample(entry, images, xForming, y, 4, [156, 184, 255], 80);
        const done = sample(entry, images, xFinished, y, 4, [156, 184, 255], 80);
        const spacing = chart.timeScale().options().barSpacing;
        return {drawn: form.count > 0 && done.count > 0, value: {ok: form.count > 0 && done.count > 0 && form.top != null && done.top != null && form.top + 1 < done.top,
          formArea: form.count, finishArea: done.count, spacing, formingTop: form.top ?? 999,
          finishedTop: done.top ?? 999, innerWidth: innerWidth, canvases: images.length,
          xForming, xFinished, y, forming, finished, range: chart.timeScale().getVisibleLogicalRange(),
          holder: entry.holder.getBoundingClientRect(), canvasesRect: images.map((im) => ({w: im.canvas.width, h: im.canvas.height, r: im.rect}))}};
      }
    };
    let measured;
    for (let i = 0; i < 200; i++) {
      measured = measure();
      if (measured.drawn) break;
      await sleep(50);
    }
    report(measured.value);
  } catch (error) {
    report({error: error.message || String(error)});
  }
});
`
