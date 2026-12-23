package board

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestPracticePriceOverlaysHideAndRestore(t *testing.T) {
	chrome := testBrowser(t)
	runPracticeBrowserProbe(t, chrome, `
  const seed = root.querySelector('.chart-data');
  const data = JSON.parse(seed.textContent);
  const bars = data.bars;
  const [a, b] = bars.slice(-2);
  const points = [{t: a.t, price: 98, rsi: 25}, {t: b.t, price: 99, rsi: 30}];
  data.rsi = {periods: [7, 14].map((period) => ({period, divergences: [{kind: 'low', t: b.t, label: '상승', tip: '상승 다이버전스', points}]}))};
  data.ma = [{kind: 'sma', period: 20, points: [{t: a.t, v: 100}, {t: b.t, v: 101}]}];
  seed.textContent = JSON.stringify(data);
  seed.insertAdjacentHTML('afterend', '<select class="chart-ma-kind" data-slot="1"><option value="sma">SMA</option></select>' +
    '<span class="chart-ma-labels"></span><select class="chart-rsi-period-select"><option>7</option><option>14</option></select>');
  localStorage.setItem('board.chart.rsi-period', '14');
`, `
  const hide = root.querySelector('.chart-hide-overlays-toggle');
  const ma = () => [...lines].filter((series) => series.options().title === 'SMA 20');
  const divergence = () => [...lines].filter((series) => series.data().map((p) => p.value).join(',') === '98,99');
  const shown = (series) => series.filter((item) => item.options().visible);
  const labels = () => [...root.querySelectorAll('.chart-ma-label')].filter((item) => item.getClientRects().length);
  const check = (visible, stage) => {
    const counts = [shown(ma()).length, shown(divergence()).length, labels().length];
    expect(counts.every((count) => count === visible), stage +
      ' visible moving averages with axis title, price divergences, legend labels: ' + counts.join(','));
  };
  const maKind = root.querySelector('.chart-ma-kind');
  maKind.value = 'sma';
  maKind.dispatchEvent(new Event('change'));
  check(1, 'initial');
  hide.click();
  check(0, 'hidden');
  const rsi = root.querySelector('.chart-rsi-period-select');
  rsi.value = '7';
  rsi.dispatchEvent(new Event('change'));
  maKind.dispatchEvent(new Event('change'));
  check(0, 'redrawn while hidden');
  hide.click();
  check(1, 'restored');
`)
}

func TestPracticeFreeAnchorAtChartEdge(t *testing.T) {
	chrome := testBrowser(t)
	runPracticeBrowserProbe(t, chrome, "", `
  const bars = JSON.parse(root.querySelector('.chart-data').textContent).bars;
  const last = bars.at(-1).t;
  const before = bars.at(-2).t;
  const x = chart.timeScale().timeToCoordinate(last);
  const slot = x - chart.timeScale().timeToCoordinate(before);
  const canvas = root.querySelector('.chart-canvas');
  const rect = canvas.getBoundingClientRect();
  const tap = async (offset) => {
    const event = {pointerType: 'touch', clientX: rect.left + x + offset * slot,
      clientY: rect.top + candles.priceToCoordinate(12)};
    canvas.dispatchEvent(new PointerEvent('pointerdown', event));
    canvas.dispatchEvent(new PointerEvent('pointerup', event));
    await new Promise((resolve) => setTimeout(resolve, 80));
  };
  const form = root.querySelector('.chart-draw');
  form.querySelector('.chart-magnet-toggle').click();
  const kind = form.querySelector('[value="horizontal"]');
  const time = () => form.elements.namedItem('t1').value;
  kind.click();
  await tap(1);
  expect(!time() && form.querySelector('.chart-draw-hint').textContent === '첫 봉과 마지막 봉 사이를 눌러 주세요',
    'full-slot tap did not show the edge hint and leave the point empty');
  await tap(0.1);
  expect(Number(time()) === last, 'near-edge tap did not take the last candle time');
  form.querySelector('.chart-draw-cancel').click();
  kind.click();
  await tap(-0.5);
  expect(Number(time()) > before && Number(time()) < last, 'between-candle tap did not interpolate time');
`)
}

func runPracticeBrowserProbe(t *testing.T, chrome, setup, probe string) {
	t.Helper()
	h, _ := practiceLinesHandler(t)
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", "", 0)+"&cursor="+
		strconv.FormatInt(practiceSlot(4), 10), false, http.StatusOK)
	script := practiceBrowserProbe + "\nfunction setup(root) {" + setup + "}\nasync function probe(root) {" + probe + "}"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = io.WriteString(w, strings.Replace(page, "<head>", `<head><script src="/practice-probe.js"></script>`, 1))
		case "/practice-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = io.WriteString(w, script)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu",
		"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=1200,900",
		"--virtual-time-budget=4000", "--dump-dom", server.URL)
	dom, err := cmd.Output()
	if err != nil {
		t.Fatalf("headless browser: %v", err)
	}
	match := regexp.MustCompile(`data-practice-probe="([^"]+)"`).FindSubmatch(dom)
	if len(match) != 2 || string(match[1]) != "ok" {
		t.Fatalf("browser probe failed: %q", match)
	}
}

const practiceBrowserProbe = `
const report = (result) => { document.documentElement.dataset.practiceProbe = result; };
const expect = (condition, message) => { if (!condition) throw new Error(message); };
const lines = new Set();
let chart, candles;
let pageError;
window.addEventListener('error', ({message}) => { pageError = message; });
Object.defineProperty(window, 'LightweightCharts', {configurable: true, set(library) {
  setup(document.querySelector('#symbol-chart'));
  const wrapped = {...library, createChart(holder, options) {
    chart = library.createChart(holder, options);
    const addCandles = chart.addCandlestickSeries.bind(chart);
    chart.addCandlestickSeries = (opts) => (candles = addCandles(opts));
    const addLine = chart.addLineSeries.bind(chart);
    chart.addLineSeries = (opts) => {
      const line = addLine(opts);
      lines.add(line);
      return line;
    };
    const remove = chart.removeSeries.bind(chart);
    chart.removeSeries = (series) => {
      lines.delete(series);
      return remove(series);
    };
    return chart;
  }};
  Object.defineProperty(window, 'LightweightCharts', {value: wrapped});
}});
window.addEventListener('load', async () => {
  try {
    await new Promise((resolve) => setTimeout(resolve, 80));
    expect(!pageError, pageError);
    expect(chart && candles, 'missing chart');
    await probe(document.querySelector('#symbol-chart'));
    expect(!pageError, pageError);
    report('ok');
  } catch (err) { report(err.message); }
});
`
