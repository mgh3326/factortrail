package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChartKRoutes(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	for _, query := range []string{"market=upbit&symbol=KRW-BTC", "market=kr&symbol=005930"} {
		t.Run(query, func(t *testing.T) {
			escaped := strings.ReplaceAll(query, "&", "&amp;")
			for _, tf := range []string{"1h", "1d"} {
				path := "?" + query + "&tf=" + tf
				page := request(t, h, "GET", "/symbol/chart-k"+path, false, http.StatusOK)
				requireText(t, page, "/symbol/chart/data?"+escaped+"&amp;tf="+tf,
					`href="/symbol/chart-k?`+escaped+`&amp;tf=`+tf+`" aria-current="page"`,
					assetURL("chart-k.js"), assetURL("klinecharts.min.js"), assetURL("klinecharts-rect.js"))
				rejectText(t, page, assetURL("chart.js"), assetURL("lightweight-charts.standalone.production.js"))
				body := request(t, h, "GET", "/symbol/chart/data"+path, false, http.StatusOK)
				var poll chartPoll
				if err := json.Unmarshal([]byte(body), &poll); err != nil || poll.Data == nil || len(poll.Data.Bars) == 0 {
					t.Fatalf("chart payload: %v, %s", err, body)
				}
			}
		})
	}
	request(t, h, "GET", "/symbol/chart-k?market=kr&symbol=005930&tf=4h", false, http.StatusNotFound)
}

func TestChartKBrowser(t *testing.T) {
	chrome := os.Getenv("BOARD_TEST_CHROME")
	if chrome == "" {
		t.Skip("set BOARD_TEST_CHROME to a Chrome executable")
	}
	h := chartHandler(t, newChartUpstream(t))
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/chart-k-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(chartKProbe))
		case "/symbol/chart-k", "/symbol/chart/data":
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			if r.URL.Path == "/symbol/chart-k" {
				// Inspect the real chart instance without publishing it to the page.
				page := strings.Replace(rec.Body.String(), `<script type="module"`, `<script src="/chart-k-probe.js"></script><script type="module"`, 1)
				_, _ = w.Write([]byte(page))
				return
			}
			// Add deterministic position and OB examples to the standard endpoint fixture.
			var poll chartPoll
			if json.Unmarshal(rec.Body.Bytes(), &poll) == nil && poll.Data != nil {
				data := poll.Data
				data.Pos = &jPos{Lines: []jPosLine{
					{Kind: "level", Y: 64400000}, {Kind: "stop", Y: 64200000}, {Kind: "target", Y: 64800000},
				}}
				data.OB = []jOB{{T: data.FirstT, ToT: data.LastT, TopY: 64700000, BottomY: 64500000,
					StopY: 64100000, T1Y: 64900000, Bull: true, Failed: true}}
				data.Pivots = append(data.Pivots, jPivot{T: data.FirstT, Y: 64300000, Kind: "low", Provisional: true, Dim: true})
				data.Patterns = []jPattern{{SecondT: data.FirstT, ToT: data.LastT, Faded: true, StopY: 64000000, MinY: 65000000}}
				_ = json.NewEncoder(w).Encode(poll)
				return
			}
			_, _ = w.Write(rec.Body.Bytes())
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()

	for _, query := range []string{"market=upbit&symbol=KRW-BTC", "market=kr&symbol=005930"} {
		t.Run(query, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run",
				"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=390,620",
				"--virtual-time-budget=3500", "--dump-dom",
				server.URL+"/symbol/chart-k?"+query+"&tf=1h")
			html, err := cmd.Output()
			if err != nil {
				t.Fatalf("headless browser: %v", err)
			}
			if !strings.Contains(string(html), `data-chart-k-probe="passed"`) {
				t.Fatalf("spike browser probe failed: %.600s", html)
			}
			t.Log("봉, 거래량, 레벨, OB, 십자선, 그리기 도구 4종의 좌표, 세로 스크롤 전달 및 핀치 확대 확인")
		})
	}
}

const chartKProbe = `
let chart;
const init = klinecharts.init;
klinecharts.init = (...args) => (chart = init(...args));
const result = document.documentElement.dataset;
const regressions = [];
function check(ok, message) {
  if (!ok) regressions.push(message);
}
function assert(ok, message) {
  if (!ok) throw new Error(message);
}
const poll = setInterval(() => {
  if (document.querySelector('[data-tool]').disabled) return;
  clearInterval(poll);
  try {
    const plot = document.querySelector('.chart-k-plot');
    const rect = plot.getBoundingClientRect();
    const main = chart.getDom('candle_pane', 'main');
    assert(main.querySelector('canvas') && chart.getDataList().length >= 5, 'candles');
    assert(chart.getDataList().some(bar => bar.volume > 0) &&
      chart.getIndicators({name: 'VOL'}).length === 1, 'volume');
    const levels = chart.getOverlays({groupId: 'levels'});
    assert([64400000, 64200000, 64800000].every(y =>
      levels.some(o => o.points.every(p => p.value === y) && o.lock)) && levels.length > 3, 'levels');
    assert(chart.getOverlays({name: 'practiceOB'}).length === 1, 'practice OB');
    const gestureStyle = getComputedStyle(plot.firstElementChild);
    assert(rect.height >= 300 && rect.height <= 640 && gestureStyle.touchAction === 'pan-y' &&
      gestureStyle.overscrollBehaviorY === 'auto', 'phone layout and vertical scroll chain');
    const levelAt = (y, color, style) => levels.some(o => o.points.every(p => p.value === y) &&
      (!color || o.styles.line.color === color) && (!style || o.styles.line.style === style));
    check([64700000, 64100000, 64900000].every(y => levelAt(y)), 'standard OB levels');
    const orderBlock = chart.getOverlays({name: 'practiceOB'})[0];
    check(levelAt(64300000, '#00805266', 'dashed') && levelAt(64700000, '#4254a066') &&
      levelAt(64000000, '#bd324666', 'dashed') && levelAt(65000000, '#00805266', 'dashed') &&
      orderBlock.createPointFigures({overlay: orderBlock, coordinates: [{x: 0, y: 0}, {x: 10, y: 10}]})[0].styles.color === '#00805214',
      'inactive level styles');
    const loaded = chart.getDataList();
    const hole = loaded.find(bar => bar.status === 'unknown');
    const partial = loaded.find(bar => bar.status === 'partial');
    const barStyle = chart.getStyles().candle.bar;
    check(hole && Number.isNaN(hole.close) && partial && typeof barStyle === 'function' &&
      barStyle({current: partial}).color.endsWith('66') &&
      document.querySelector('.chart-k-notes')?.textContent.includes('미수집'), 'missing and partial slots');
    const quote = document.querySelector('.chart-k-quote');
    const initial = quote.textContent;
    const bounds = main.getBoundingClientRect();
    const bars = chart.getDataList();
    const left = chart.convertToPixel({ timestamp: bars.at(-5).timestamp }).x;
    const right = chart.convertToPixel({ timestamp: bars.at(-2).timestamp }).x;
    function mouse(type, x, y) {
      main.dispatchEvent(new MouseEvent(type, {bubbles: true, composed: true, sourceCapabilities: new InputDeviceCapabilities({firesTouchEvents: false}), clientX: bounds.x + x, clientY: bounds.y + y}));
    }
    mouse('mouseenter', left, 85);
    mouse('mousemove', left, 85);
    assert(quote.textContent !== initial && quote.textContent.includes('종가'), 'crosshair');
    let row = 30;
    for (const [name, count] of [['segment', 2], ['horizontalStraightLine', 1], ['rect', 2], ['fibonacciLine', 2]]) {
      document.querySelector('[data-tool="' + name + '"]').click();
      for (let i = 0; i < count; i++) {
        const x = [left, right][i];
        row += 18;
        mouse('mousemove', x, row);
        mouse('mousedown', x, row);
        mouse('mouseup', x, row);
      }
      const shape = JSON.parse(document.querySelector('#chart-k-points').value);
      assert(shape.tool === name && shape.points.length === count && shape.points.every(p =>
        Number.isFinite(p.value) && p.timestamp > 1e12), name + ' drawing coordinates');
    }
    function touch(id, x, y) {
      return new Touch({identifier: id, target: main, clientX: bounds.x + x,
        clientY: bounds.y + y, pageX: bounds.x + x, pageY: bounds.y + y});
    }
    function gesture(type, touches, changedTouches = touches) {
      const event = new TouchEvent(type, {bubbles: true, cancelable: true, touches, changedTouches});
      main.dispatchEvent(event);
      return event.defaultPrevented;
    }
    const first = touch(1, 95, 95);
    document.querySelector('[data-tool="horizontalStraightLine"]').click();
    const drawingBefore = chart.getOverlays({groupId: 'drawings'}).length;
    const active = gesture('touchstart', [first]);
    check(!active && gesture('touchmove', [touch(1, 95, 155)]), 'active drawing owns vertical drag');
    gesture('touchcancel', [], [first]);

    document.querySelector('[data-tool="segment"]').click();
    // Complete the pending segment, then verify a vertical swipe is canceled
    // before release can be passed through as an overlay click.
    for (const [x, y] of [[left, 45], [right, 80]]) {
      mouse('mousemove', x, y);
      mouse('mousedown', x, y);
      mouse('mouseup', x, y);
    }
    check(chart.getOverlays({groupId: 'drawings'}).length >= drawingBefore, 'finished drawings retained');
    let cancellations = 0;
    main.addEventListener('touchcancel', () => cancellations++);
    gesture('touchstart', [first]);
    assert(!gesture('touchmove', [touch(1, 95, 155)]), 'vertical swipe default');
    gesture('touchend', [], [touch(1, 95, 155)]);
    check(cancellations === 1, 'page swipe cancels library tap');
    const second = touch(2, 160, 95);
    const before = chart.getBarSpace().bar;
    gesture('touchstart', [first]);
    gesture('touchstart', [first, second], [second]);
    gesture('touchmove', [touch(1, 50, 95), touch(2, 220, 95)]);
    assert(chart.getBarSpace().bar > before, 'pinch zoom');
    gesture('touchcancel', [], [first, second]);
    result.chartKProbe = regressions.length ? regressions.join(', ') : 'passed';
  } catch (error) {
    result.chartKProbe = error.message;
  }
}, 20);
`
