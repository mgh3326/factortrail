package board

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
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

const binanceChartProbe = `
window.addEventListener('error', (event) => {
  document.documentElement.dataset.chartProbe =
    event.message + ' at ' + event.filename + ':' + event.lineno + ':' + event.colno;
});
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
  const panes = root.querySelector('.chart-panes')?.textContent || '';
  const ohlc = root.querySelector('.chart-ohlc')?.textContent || '';
  if (!panes.includes('마지막 수신 12-14 04:59 KST') || !panes.includes('0.02') ||
      !panes.includes('1,234') || panes.includes('조회 중') || panes.includes('종목 수급') ||
      !ohlc.includes('고 117 저 111 종 116') || !root.querySelector('.chart-fib-toggle') ||
      !root.querySelector('.chart-ob-toggle') || !root.textContent.includes('확정 피벗만 사용')) return;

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
    '; switched=' + switched;
}, 2500);
`

type binancePositioningFixture struct {
	now time.Time
}

func (f binancePositioningFixture) BinancePositioning(_ context.Context, symbol string, opens, cutoffs []time.Time) ([]BinancePositioningPoint, error) {
	last := len(opens) - 1
	if symbol != "BTCUSDT" || last < 1 || !cutoffs[last].Equal(f.now) || !cutoffs[0].After(opens[0]) {
		return nil, fmt.Errorf("unexpected positioning request for %s: %v / %v", symbol, opens, cutoffs)
	}
	received := f.now.Add(-time.Minute)
	return []BinancePositioningPoint{
		{BarTime: opens[last].Unix(), Metric: "funding_settlement_rate", Value: "0.0002", Received: received},
		{BarTime: opens[last].Unix(), Metric: "open_interest", Value: "1234", Received: received},
	}, nil
}

func binanceGapFixture(t *testing.T) (http.Handler, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 13, 20, 0, 0, 0, time.UTC)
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
			open := now.Add(-time.Duration(len(prices)-1-i) * step)
			rows = append(rows, []any{open.UnixMilli(), bar[0], bar[1], bar[2], bar[3], "1", open.Add(step).UnixMilli() - 1})
		}
		body, err := json.Marshal(rows)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	}))
	run := cryptoRun("binance", at.ScoringRow{Symbol: "BTCUSDT", Name: "Bitcoin"})
	h, err := New(&fixture{run: run}, WithBinance(&fakeBinance{klines: reader}), WithBinancePositioning(binancePositioningFixture{now}), WithChart(&atNeverAsked{t: t}))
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
	for i, want := range []float64{0.02, 1234} {
		pane := response.Panes[i]
		if pane.LastReceived == nil || !pane.LastReceived.Equal(now.Add(-time.Minute)) ||
			len(pane.Series) != 1 || len(pane.Series[0].Points) != 1 ||
			pane.Series[0].Points[0].Value == nil || *pane.Series[0].Points[0].Value != want {
			t.Fatalf("unexpected observation: %+v", pane)
		}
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
	d := chartJSON(t, request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"1h", true, 200))
	var target bool
	for _, box := range d.OB {
		target = target || box.Bull && box.Top == "110" && box.T1 == "120"
	}
	if len(d.Pivots) < 3 || d.Chan == nil || len(d.Fib) == 0 || !target {
		t.Fatalf("want pivots, channel, Fibonacci and OB target: pivots=%v channel=%v fib=%v OB=%+v", d.Pivots, d.Chan, d.Fib, d.OB)
	}
}

func TestBinanceFourHourChartUsesOnlyClosedFourHourKlines(t *testing.T) {
	h, now := binanceGapFixture(t)
	body := request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"4h", true, 200)
	requireText(t, body, `data-tf="4h"`, `aria-current="true">4h`)
	request(t, h, "GET", "/symbol/chart?market=upbit&symbol=KRW-BTC&tf=4h", true, 404)
	request(t, h, "GET", "/symbol/chart"+binanceChartQuery+"4h&practice=1", true, 404)
	d := chartJSON(t, body)
	if d.StepSec != 14400 || len(d.Bars) != 2 || d.LastT != now.Add(-4*time.Hour).Unix() {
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
