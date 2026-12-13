package board

import (
	"context"
	"encoding/json"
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
			t.Skip("set BOARD_TEST_CHROME to a Chromium executable to verify canvas rendering")
		}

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
			t.Fatalf("headless Chromium: %v", err)
		}
		for _, line := range strings.Split(string(html), "\n") {
			if strings.Contains(line, "data-chart-probe=") {
				if !strings.Contains(line, `data-chart-probe="candles painted"`) {
					t.Fatal(line)
				}
				t.Log("Binance candle colors painted on the canvas")
				return
			}
		}
		t.Fatal("browser probe did not run")
	})
}

const binanceChartProbe = `
window.addEventListener('error', (event) => {
  document.documentElement.dataset.chartProbe =
    event.message + ' at ' + event.filename + ':' + event.lineno + ':' + event.colno;
});
const probe = setInterval(() => {
  const root = document.querySelector('#symbol-chart[data-market="binance"]');
  const canvas = root?.querySelector('.chart-canvas canvas');
  if (!canvas?.width || !canvas.height || document.documentElement.dataset.chartProbe) return;
  const style = getComputedStyle(root);
  const colors = ['--up', '--down'].map((color) => parseInt(style.getPropertyValue(color).trim().slice(1), 16));
  const pixels = canvas.getContext('2d').getImageData(0, 0, canvas.width, canvas.height).data;
  for (let i = 0; i < pixels.length; i += 4) {
    if (pixels[i + 3] === 255 && colors.includes(pixels[i] * 65536 + pixels[i + 1] * 256 + pixels[i + 2])) {
      document.documentElement.dataset.chartProbe = 'candles painted';
      clearInterval(probe);
      return;
    }
  }
}, 50);
setTimeout(() => {
  const root = document.querySelector('#symbol-chart');
  document.documentElement.dataset.chartProbe ||= 'no candle pixels; chart=' + JSON.stringify(root?.dataset) +
    '; JSON script=' + !!root?.querySelector('script[type="application/json"]') +
    '; library=' + !!window.LightweightCharts + '; canvas=' + root?.querySelectorAll('canvas').length +
    '; legend=' + root?.querySelector('.chart-ohlc')?.textContent;
}, 2500);
`
