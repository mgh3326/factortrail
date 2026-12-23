package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

func TestBinanceChartDrawsSpotKlines(t *testing.T) {
	reader, _ := klineFixtureReader(t)
	nowFunc = func() time.Time { return time.Date(2025, 12, 13, 10, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = time.Now })
	run := cryptoRun("binance", at.ScoringRow{Symbol: "BTCUSDT", Name: "Bitcoin"})
	h, err := New(&fixture{run: run}, WithBinance(&fakeBinance{klines: reader}))
	if err != nil {
		t.Fatal(err)
	}

	const query = "?market=binance&symbol=BTCUSDT&tf=1h"
	fragment := request(t, h, "GET", "/symbol/chart"+query, true, 200)
	seed := chartJSON(t, fragment)
	body := request(t, h, "GET", "/symbol/chart/data"+query, false, 200)
	var poll chartPoll
	if err := json.Unmarshal([]byte(body), &poll); err != nil {
		t.Fatal(err)
	}
	if len(seed.Bars) != 5 || !reflect.DeepEqual(&seed, poll.Data) {
		t.Fatalf("want five closed candles and the same data in HTML and JSON, got HTML bars %v and JSON %s", seed.Bars, body)
	}

	t.Run("browser", func(t *testing.T) {
		chrome := os.Getenv("BOARD_TEST_CHROME")
		if chrome == "" {
			t.Skip("set BOARD_TEST_CHROME to a headless browser command that dumps the DOM")
		}

		h, _ := binanceGapFixture(t)

		// Serve the real symbol page and lazy chart fragment under the board CSP.
		// Load the test probe as a same-origin script before the application assets.
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/chart-probe.js":
				w.Header().Set("Content-Type", "text/javascript")
				_, _ = w.Write([]byte(binanceChartProbe))
			case "/symbol":
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				for key, values := range rec.Header() {
					w.Header()[key] = values
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "<head>", `<head><script src="/chart-probe.js"></script>`, 1)))
			default:
				h.ServeHTTP(w, r)
			}
		}))
		defer server.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run",
			"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=1200,900",
			"--virtual-time-budget=3000", "--dump-dom",
			server.URL+"/symbol?board=buy&market=binance&q=BTC&row_kind=new_entry&run="+runID+"&symbol=BTCUSDT")
		html, err := cmd.Output()
		if err != nil {
			t.Fatalf("headless browser: %v", err)
		}
		for _, line := range strings.Split(string(html), "\n") {
			if strings.Contains(line, "data-chart-probe=") {
				if !strings.Contains(line, `data-chart-probe="candles, positioning, overlays and 4h verified"`) {
					t.Fatal(line)
				}
				t.Log("Binance candles, stored positioning and overlays rendered, then 4h loaded through HTMX")
				return
			}
		}
		t.Fatalf("browser probe did not run: %.300s", html)
	})
}

func TestChartProductReadsOnlyItsHostAndUsesFuturesPricesForSMA(t *testing.T) {
	now := time.Date(2025, 12, 13, 10, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	reader := func(price string, hosts *[]string) *binancepublic.Reader {
		rt := roundTrip(func(req *http.Request) (*http.Response, error) {
			*hosts = append(*hosts, req.URL.Host+req.URL.Path)
			limit, _ := strconv.Atoi(req.URL.Query().Get("limit"))
			end, _ := strconv.ParseInt(req.URL.Query().Get("endTime"), 10, 64)
			rows := make([][]any, 0, limit)
			for i := limit - 1; i >= 0; i-- {
				open := time.UnixMilli(end).UTC().Add(-time.Duration(i) * time.Hour)
				rows = append(rows, []any{open.UnixMilli(), price, price, price, price, "1", open.Add(time.Hour).UnixMilli() - 1, "1", 1, "1", "1", "0"})
			}
			body, _ := json.Marshal(rows)
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: req}, nil
		})
		if price == "100" {
			return binancepublic.NewWithTransport(rt)
		}
		return binancepublic.NewUSDmWithTransport(rt)
	}
	var spotHosts, futuresHosts []string
	spot := reader("100", &spotHosts)
	futures := reader("1000", &futuresHosts)
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: spot}), WithBinanceUSDm(&fakeBinance{klines: futures}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ product, want string }{{"futures", "1000"}, {"", "100"}, {"unknown", "100"}} {
		path := "/symbol/chart/data?market=binance&symbol=BTCUSDT&tf=1h"
		if tc.product != "" {
			path += "&product=" + tc.product
		}
		body := request(t, h, http.MethodGet, path, false, http.StatusOK)
		var poll chartPoll
		if err := json.Unmarshal([]byte(body), &poll); err != nil {
			t.Fatal(err)
		}
		if poll.Data == nil || len(poll.Data.Bars) == 0 || poll.Data.Bars[len(poll.Data.Bars)-1].C != tc.want {
			t.Fatalf("%s last bar = %+v, want close %s", tc.product, poll.Data, tc.want)
		}
		if tc.product == "futures" {
			found := false
			for _, ma := range poll.Data.MA {
				if ma.Kind != "sma" || ma.Period != 20 {
					continue
				}
				for _, point := range ma.Points {
					if point.T == poll.Data.LastT && point.V != nil && *point.V == 1000 {
						found = true
					}
				}
			}
			if !found {
				t.Fatal("USD-M SMA20 did not end at 1000")
			}
			spotBefore, futuresBefore := len(spotHosts), len(futuresHosts)
			contextPath := path + "&panels=context&all=1"
			contextBody := request(t, h, http.MethodGet, contextPath, false, http.StatusOK)
			var contextResponse chartContextResponse
			if err := json.Unmarshal([]byte(contextBody), &contextResponse); err != nil {
				t.Fatal(err)
			}
			if len(spotHosts) != spotBefore || len(futuresHosts) == futuresBefore {
				t.Fatalf("USD-M context request used spot/futures hosts: spot=%v futures=%v", spotHosts[spotBefore:], futuresHosts[futuresBefore:])
			}
		}
	}
	for label, hosts := range map[string][]string{"spot": spotHosts, "USD-M": futuresHosts} {
		want := "api.binance.com/api/v3/klines"
		if label == "USD-M" {
			want = "fapi.binance.com/fapi/v1/klines"
		}
		if len(hosts) == 0 {
			t.Fatalf("%s made no requests", label)
		}
		for _, got := range hosts {
			if got != want {
				t.Fatalf("%s request = %s, want only %s", label, got, want)
			}
		}
	}
}

func TestUSDmFailureShowsItsErrorWithoutSpotFallback(t *testing.T) {
	var spotCalls, futuresCalls int
	spot := binancepublic.NewWithTransport(roundTrip(func(req *http.Request) (*http.Response, error) {
		spotCalls++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("[]")), Request: req}, nil
	}))
	futures := binancepublic.NewUSDmWithTransport(roundTrip(func(req *http.Request) (*http.Response, error) {
		futuresCalls++
		return &http.Response{StatusCode: http.StatusServiceUnavailable, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}))
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: spot}), WithBinanceUSDm(&fakeBinance{klines: futures}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/symbol/chart?market=binance&product=futures&symbol=BTCUSDT&tf=1h", true, http.StatusOK)
	requireText(t, body, "바이낸스 USD-M 선물 봉을 불러오지 못했습니다")
	if spotCalls != 0 || futuresCalls == 0 {
		t.Fatalf("spot requests=%d USD-M requests=%d", spotCalls, futuresCalls)
	}
}

const binanceChartProbe = `
window.addEventListener('error', (event) => {
  document.documentElement.dataset.chartProbe =
    event.message + ' at ' + event.filename + ':' + event.lineno + ':' + event.colno;
});
const drawn = new WeakMap();
const histograms = new WeakMap();
Object.defineProperty(window, 'LightweightCharts', {configurable: true, set(library) {
  const instrumented = {...library, createChart(holder, options) {
    const chart = library.createChart(holder, options);
    if (holder.matches('.chart-pane-canvas')) {
      const addHistogram = chart.addHistogramSeries.bind(chart);
      chart.addHistogramSeries = (opts) => {
        const series = addHistogram(opts);
        const setData = series.setData.bind(series);
        series.setData = (data) => {
          setData(data);
          histograms.set(holder, data);
        };
        return series;
      };
    }
    if (!holder.matches('.chart-canvas')) return chart;
    const evidence = {lines: [], markers: [], target: false};
    drawn.set(holder, evidence);
    const addLine = chart.addLineSeries.bind(chart);
    chart.addLineSeries = (opts) => {
      const series = addLine(opts);
      const setData = series.setData.bind(series);
      series.setData = (data) => {
        evidence.lines.push({title: opts.title, data});
        setData(data);
      };
      return series;
    };
    const addCandles = chart.addCandlestickSeries.bind(chart);
    chart.addCandlestickSeries = (opts) => {
      const series = addCandles(opts);
      const setMarkers = series.setMarkers.bind(series);
      evidence.candles = series;
        series.setMarkers = (markers) => {
        evidence.markers = markers;
        setMarkers(markers);
      };
      return series;
    };
    return chart;
  }};
  Object.defineProperty(window, 'LightweightCharts', {value: instrumented, configurable: true});
}});

const lineTo = CanvasRenderingContext2D.prototype.lineTo;
CanvasRenderingContext2D.prototype.lineTo = function(x, y) {
  const holder = this.canvas.closest('.chart-canvas');
  const evidence = drawn.get(holder);
  if (evidence?.candles) {
    const dash = this.getLineDash();
    const ratio = this.canvas.width / this.canvas.getBoundingClientRect().width;
    const targetY = evidence.candles.priceToCoordinate(120);
    if (targetY != null && dash.length === 2 && dash[0] === 2 * ratio && dash[1] === 3 * ratio &&
        Math.abs(y - (Math.round(targetY * ratio) + 0.5)) < 0.01) evidence.target = true;
  }
  return lineTo.call(this, x, y);
};

function overlaysDrawn(root) {
  const data = JSON.parse(root.querySelector('.chart-data').textContent);
  const evidence = drawn.get(root.querySelector('.chart-canvas'));
  if (!evidence?.target) return false;
  const lineAt = (title, time, value) => evidence.lines.some((l) =>
    l.title === title && l.data.some((p) => p.time === time && p.value === value));
  const high = data.pivots.find((p) => p.y === 120 && !p.provisional);
  if (!high || !evidence.markers.some((m) => m.time === high.t && m.shape === 'circle') ||
      !lineAt(high.title, high.t, 120)) return false;
  return data.channel.lines.every((l) => lineAt(l.label, l.t2, l.y2)) &&
    data.fib.some((f) => f.levels.every((l) => lineAt(l.title, f.from_t, l.y)));
}
// Returns null until both histograms are drawn, then '' or the first wrong bar.
function positioningProblem(root) {
  // Each row is a 2026-12-13 UTC bar's opening hour and the value drawn on it.
  // At 16 the older observation is fresh; at 17 it is past its limit.
  const wants = [
    ['펀딩 요율 (%)', [[16, 0.04], [17, null], [19, 0.01]]],
    ['미결제약정', [[16, 900], [17, null], [19, 1000]]],
  ].map(([label, bars]) => [label, bars,
    histograms.get(root?.querySelector('.chart-pane-canvas[aria-label="' + label + '"]'))]);
  if (!wants.every(([, , points]) => points)) return null;
  for (const [label, bars, points] of wants) {
    for (const [hour, want] of bars) {
      const got = points.find((p) => p.time === Date.UTC(2026, 11, 13, hour) / 1000)?.value ?? null;
      if (got !== want) return label + ' bar ' + hour + ':00Z drew ' + got + ', want ' + want;
    }
  }
  return '';
}
let switched = false;
const probe = setInterval(() => {
  const root = document.querySelector('#symbol-chart[data-market="binance"]');
  const canvas = root?.querySelector('.chart-canvas canvas');
  if (!canvas?.width || !canvas.height || document.documentElement.dataset.chartProbe) return;
  if (switched) {
    if (location.pathname === '/symbol' && root.dataset.tf === '4h' && root.querySelector('.chart-tf .active')?.textContent === '4h' &&
        root.querySelector('.chart-ohlc')?.textContent.includes('종 111')) {
      document.documentElement.dataset.chartProbe = 'candles, positioning, overlays and 4h verified';
      clearInterval(probe);
    }
    return;
  }
  const positioning = positioningProblem(root);
  if (positioning) {
    document.documentElement.dataset.chartProbe = positioning;
    clearInterval(probe);
    return;
  }
  const panes = root.querySelector('.chart-panes')?.textContent || '';
  const ohlc = root.querySelector('.chart-ohlc')?.textContent || '';
  if (!panes.includes('마지막 수신 12-14 04:59 KST') || !panes.includes('수신 12-14 05:29 KST') || !panes.includes('0.02') ||
      !panes.includes('관측 12-14 05:28 KST') || !panes.includes('관측 12-14 05:10 KST') ||
      !panes.includes('오래된 값') || positioning !== '' ||
      !panes.includes('1,234') || panes.includes('조회 중') || panes.includes('종목 수급') ||
      !ohlc.includes('고 117 저 111 종 116') || !root.querySelector('.chart-fib-toggle') ||
      !overlaysDrawn(root)) return;

  const style = getComputedStyle(root);
  const colors = ['--up', '--down'].map((color) => parseInt(style.getPropertyValue(color).trim().slice(1), 16));
  const pixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
  for (let i = 0; i < pixels.length; i += 4) {
    if (pixels[i + 3] === 255 && colors.includes(pixels[i] * 65536 + pixels[i + 1] * 256 + pixels[i + 2])) {
      const width = root.querySelector('.chart-fvg-width');
      const all = root.querySelector('.chart-fvg-all-list');
      if (!width.checked || !all.hidden) return;
      width.click();
      if (all.hidden || !all.textContent.includes('110.103')) return;
      switched = true;
      root.querySelector('.chart-tf a[href$="tf=4h"]').click();
      return;
    }
  }
}, 50);
setTimeout(() => {
  const root = document.querySelector('#symbol-chart');
  document.documentElement.dataset.chartProbe ||= 'no candle pixels; chart=' + JSON.stringify(root?.dataset) +
    '; JSON script=' + !!root?.querySelector('script[type="application/json"]') +
    '; library=' + !!window.LightweightCharts + '; canvas=' + root?.querySelectorAll('canvas').length +
    '; legend=' + root?.querySelector('.chart-ohlc')?.textContent +
    '; panes=' + root?.querySelector('.chart-panes')?.textContent +
    '; positioning histograms=' + positioningProblem(root) +
    '; overlays=' + (drawn.get(root?.querySelector('.chart-canvas'))?.target ?? 'missing') + '; switched=' + switched;
}, 2500);
`

type binancePositioningFixture struct {
	now time.Time
}

func (f binancePositioningFixture) BinancePositioning(_ context.Context, symbol string, opens, cutoffs []time.Time) ([]BinancePositioningPoint, error) {
	last := len(opens) - 1
	closeAt := f.now.Truncate(time.Hour)
	if symbol != "BTCUSDT" || last < 2 || !cutoffs[last].Equal(f.now) || opens[last].Unix() != 0 ||
		!cutoffs[last-1].Equal(closeAt) {
		return nil, fmt.Errorf("unexpected positioning request for %s: %v / %v", symbol, opens, cutoffs)
	}
	liveReceipt := f.now.Add(-time.Minute)
	stored := func(metric, value string, event time.Time) BinancePositioningPoint {
		return BinancePositioningPoint{Metric: metric, Value: value, Event: event, Received: event}
	}
	// Each older observation is fresh at the bar closing at closeAt-3h and
	// past its limit at the next one.
	observations := []BinancePositioningPoint{
		stored("funding_settlement_rate", "0.0004", closeAt.Add(-11*time.Hour-time.Minute)),
		stored("funding_settlement_rate", "0.0001", closeAt.Add(-time.Minute)),
		{Metric: "funding_settlement_rate", Value: "0.0002", Event: f.now.Add(-2 * time.Minute), Received: liveReceipt},
		stored("open_interest", "900", closeAt.Add(-3*time.Hour-time.Minute)),
		stored("open_interest", "1000", closeAt.Add(-time.Minute)),
		{Metric: "open_interest", Value: "1234", Event: f.now.Add(-20 * time.Minute), Received: liveReceipt},
	}
	limits := []struct {
		metric string
		maxAge time.Duration
	}{
		{"funding_settlement_rate", BinanceFundingMaxAge},
		{"open_interest", BinanceOpenInterestMaxAge},
	}
	var points []BinancePositioningPoint
	for i, cutoff := range cutoffs {
		live := i == last
		for _, limit := range limits {
			var latest BinancePositioningPoint
			for _, o := range observations {
				if o.Metric == limit.metric && !o.Event.After(cutoff) && !o.Received.After(cutoff) && o.Event.After(latest.Event) {
					latest = o
				}
			}
			// As in production, only the live slot keeps a stale observation.
			if latest.Event.IsZero() || !live && cutoff.Sub(latest.Event) > limit.maxAge {
				continue
			}
			if !live {
				latest.BarTime = opens[i].Unix()
			}
			points = append(points, latest)
		}
	}
	return points, nil
}

func binanceGapFixture(t *testing.T, options ...Option) (http.Handler, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 13, 20, 30, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	quiet := obCandle{"100.24000000", "110.10000000", "98.00000000", "101.14000000"}
	candles := []obCandle{
		quiet, quiet, {"100", "118", "98", "101"}, quiet, quiet,
		{"100", "110", "90", "101"}, quiet, quiet,
		{"100", "120", "98", "101"}, quiet, quiet, obBox, obEngulf,
		quiet, {"101", "116", "100", "115"}, {"115", "117", "110.103", "116"},
		quiet, {"101", "116", "100", "115"}, {"115.00000000", "117.00000000", "111.00000000", "116.00000000"},
		quiet,
	}
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		step := binancepublic.Intervals[r.URL.Query().Get("interval")]
		var rows [][]any
		prices := candles
		if step == 4*time.Hour {
			prices = []obCandle{quiet, obEngulf, quiet}
		}
		for i, bar := range prices {
			open := now.Truncate(step).Add(-time.Duration(len(prices)-1-i) * step)
			rows = append(rows, []any{open.UnixMilli(), bar[0], bar[1], bar[2], bar[3], "1", open.Add(step).UnixMilli() - 1})
		}
		body, err := json.Marshal(rows)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	}))
	run := cryptoRun("binance", at.ScoringRow{Symbol: "BTCUSDT", Name: "Bitcoin"})
	h, err := New(&fixture{run: run}, append([]Option{WithBinance(&fakeBinance{klines: reader}), WithBinancePositioning(binancePositioningFixture{now}), WithChart(&atNeverAsked{t: t})}, options...)...)
	if err != nil {
		t.Fatal(err)
	}
	return h, now
}

const binancePageQuery = "?board=buy&market=binance&row_kind=new_entry&run=" + runID + "&symbol=BTCUSDT"
const binanceChartQuery = "?market=binance&symbol=BTCUSDT&tf="

func TestBinancePositioningResolvesStoredObservations(t *testing.T) {
	h, now := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol/chart/data"+binanceChartQuery+"1h&panels=context", false, 200)
	var response chartContextResponse
	if err := json.Unmarshal([]byte(body), &response); err != nil {
		t.Fatal(err)
	}
	if response.Pending || len(response.Panes) != 2 {
		t.Fatalf("want two resolved positioning panes: %s", body)
	}
	// Every drawn bar, by its opening time; all other bars must stay empty.
	drawn := func(hour int, value float64) string { return fmt.Sprintf("12-13 %02d:00=%g", hour, value) }
	var funding []string
	for hour := 8; hour <= 16; hour++ {
		funding = append(funding, drawn(hour, 0.04))
	}
	wantBars := [][]string{append(funding, drawn(19, 0.01)), {drawn(16, 900), drawn(19, 1000)}}
	for i, want := range wantBars {
		pane := response.Panes[i]
		if pane.LastReceived == nil || !pane.LastReceived.Equal(now.Truncate(time.Hour).Add(-time.Minute)) ||
			pane.Live == nil || !pane.Live.Received.Equal(now.Add(-time.Minute)) || pane.Live.Value != []float64{0.02, 1234}[i] ||
			len(pane.Series) != 1 {
			t.Fatalf("unexpected observation: %+v", pane)
		}
		var got []string
		for _, point := range pane.Series[0].Points {
			if point.Value == nil {
				t.Fatalf("point without a value: %s", body)
			}
			got = append(got, fmt.Sprintf("%s=%g", time.Unix(point.Time, 0).UTC().Format("01-02 15:04"), *point.Value))
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("pane %s drew %v, want %v", pane.ID, got, want)
		}
	}
}

type liveBinancePositioning []BinancePositioningPoint

func (p liveBinancePositioning) BinancePositioning(context.Context, string, []time.Time, []time.Time) ([]BinancePositioningPoint, error) {
	return p, nil
}

func TestBinancePositioningLiveSummary(t *testing.T) {
	for _, tc := range []struct {
		name, metric, value string
		age                 time.Duration
		pane                int
		wantValue           float64
		stale               bool
	}{
		{name: "no observation"},
		{name: "fresh premium fallback", metric: "funding_rate", value: "0.0004", age: 9 * time.Hour, wantValue: 0.04},
		{name: "stale funding", metric: "funding_settlement_rate", value: "0.0002", age: 9*time.Hour + time.Second, wantValue: 0.02, stale: true},
		{name: "OI at limit", metric: "open_interest", value: "1234", age: 15 * time.Minute, pane: 1, wantValue: 1234},
		{name: "stale OI received just now", metric: "open_interest", value: "1234", age: 15*time.Minute + time.Second, pane: 1, wantValue: 1234, stale: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var source liveBinancePositioning
			if tc.metric != "" {
				source = make(liveBinancePositioning, 1)
			}
			h, now := binanceGapFixture(t, WithBinancePositioning(source))
			event, receipt := now.Add(-tc.age), now.Add(-time.Second)
			if len(source) != 0 {
				source[0] = BinancePositioningPoint{Metric: tc.metric, Value: tc.value, Event: event, Received: receipt}
			}
			body := request(t, h, "GET", "/symbol/chart/data"+binanceChartQuery+"1h&panels=context", false, 200)
			var response chartContextResponse
			if err := json.Unmarshal([]byte(body), &response); err != nil {
				t.Fatal(err)
			}
			if len(response.Panes) != 2 {
				t.Fatalf("want two positioning panes: %s", body)
			}
			for i, pane := range response.Panes {
				if tc.metric == "" || i != tc.pane {
					if pane.Live != nil {
						t.Fatalf("unexpected live observation: %s", body)
					}
					continue
				}
				if pane.Live == nil || pane.Live.Value != tc.wantValue || !pane.Live.Observed.Equal(event) ||
					!pane.Live.Received.Equal(receipt) || pane.Live.Stale != tc.stale {
					t.Fatalf("unexpected live observation: %s", body)
				}
				requireText(t, body, fmt.Sprintf(`"stale":%t`, tc.stale))
			}
		})
	}
}

func TestBinancePriceCardUsesLatestClosedSpotBar(t *testing.T) {
	h, _ := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol"+binancePageQuery, false, 200)
	requireText(t, body, "116 USDT · 1h 마감 종가", "2026-12-14 05:00:00 KST", "바이낸스 현물 공개 시세")
	rejectText(t, body, "현재 가격 없음")
}

func TestBinancePivotsFeedChannelFibonacciAndOrderBlock(t *testing.T) {
	h, _ := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"1h", true, 200)
	d := chartJSON(t, body)
	rejectText(t, body, binanceNoPivotNote)
	var target bool
	for _, box := range d.OB {
		target = target || box.Bull && box.Top == "110" && box.T1 == "120"
	}
	if len(d.Pivots) < 3 || d.Chan == nil || d.Chan.Validity != channelValid || len(d.Fib) == 0 || !target {
		t.Fatalf("want pivots, channel, Fibonacci and OB target: pivots=%v channel=%v fib=%v OB=%+v", d.Pivots, d.Chan, d.Fib, d.OB)
	}
}

func TestBinanceFourHourChartUsesOnlyClosedFourHourKlines(t *testing.T) {
	h, now := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"4h", true, 200)
	requireText(t, body, `data-tf="4h"`, `aria-current="true">4h`)
	// 12h is for crypto only; 4h practice is offered since hk 9143.
	request(t, h, "GET", "/symbol/chart?market=kr&symbol=005930&tf=12h", true, 404)
	request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"4h&practice=1", true, 200)
	d := chartJSON(t, body)
	if d.StepSec != 14400 || len(d.Bars) != 2 || d.LastT != now.Truncate(4*time.Hour).Add(-4*time.Hour).Unix() {
		t.Fatalf("unexpected 4h bars: %+v", d.Bars)
	}
}

func TestBinanceFVGWidthFilterKeepsDetectorOutput(t *testing.T) {
	h, _ := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"1h", true, 200)
	requireText(t, body, `class="chart-fvg-width" checked> 폭 ≥ 0.1%`, `class="chart-fvg-all-list" hidden`)
	d := chartJSON(t, body)
	var narrow, wide bool
	for _, gap := range d.FVG {
		narrow = narrow || (gap.Bull && gap.Top == "110.103" && !gap.Wide)
		wide = wide || (gap.Bull && gap.Top == "111" && gap.Wide)
	}
	wideList, _, _ := strings.Cut(body, `class="chart-fvg-all-list"`)
	_, wideRows, found := strings.Cut(wideList, `class="chart-fvg-wide-list"`)
	if !narrow || !wide || !found || strings.Contains(wideRows, "<td>110.103</td>") {
		t.Fatalf("unexpected FVG default view: %+v", d.FVG)
	}
}

func TestCryptoChartOmitsDomesticPanes(t *testing.T) {
	h, _ := binanceGapFixture(t)
	d := chartJSON(t, request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"1h", true, 200))
	for _, panes := range [][]chartPane{d.Panes[1:], contextPanes("upbit")} {
		if len(panes) != 2 || panes[0].ID != "funding" || panes[1].ID != "oi" {
			t.Fatalf("unexpected crypto panes: %+v", panes)
		}
	}
}

type emptyBinancePositioning struct{}

func (emptyBinancePositioning) BinancePositioning(context.Context, string, []time.Time, []time.Time) ([]BinancePositioningPoint, error) {
	return nil, nil
}

func TestBinanceMissingPositioningRefreshesATOnce(t *testing.T) {
	requests := make(chan string, 10)
	unblock := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.URL.RequestURI()
		<-unblock
		_ = json.NewEncoder(w).Encode(at.MarketContext{Market: "crypto"})
	}))
	defer upstream.Close()
	defer close(unblock)
	client, err := at.NewMinuteRequests(upstream.URL, chartToken)
	if err != nil {
		t.Fatal(err)
	}
	h, now := binanceGapFixture(t, WithPriceMinutes(client, nil, nil), WithBinancePositioning(emptyBinancePositioning{}))
	const path = "/symbol/chart/data" + binanceChartQuery + "1h&panels=context"
	for range 3 {
		body := request(t, h, "GET", path, false, 200)
		requireText(t, body, `"pending":true`)
	}
	select {
	case uri := <-requests:
		requireText(t, uri, "/trading/api/research-minutes/market-context?", "symbol=BTCUSDT", "market=crypto", url.QueryEscape(now.Format(time.RFC3339)))
	case <-time.After(time.Second):
		t.Fatal("missing snapshots did not refresh AT")
	}
	select {
	case uri := <-requests:
		t.Fatalf("duplicate refresh while request is in flight: %s", uri)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestBinancePriceCardRejectsNonUSDTQuote(t *testing.T) {
	h, _ := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol?market=binance&symbol=ETHBTC", false, 200)
	requireText(t, body, "USDT 현물 종목만 지원")
	rejectText(t, body, "116 USDT")
}
