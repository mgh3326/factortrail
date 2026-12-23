// Phone chart behaviour (hk 9185) on synthetic bars: a recording chart library,
// a small DOM and a hand-moved clock. No browser and no network.
const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/chart.js"), "utf8");

// Values made inside the script's realm have its prototypes.
const plain = (value) => JSON.parse(JSON.stringify(value));
const settle = () => new Promise((resolve) => setImmediate(resolve));

function emitter(extra = {}) {
  const listeners = {};
  return Object.assign({
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) { listeners[type] = (listeners[type] || []).filter((each) => each !== fn); },
    emit(type, event = {}) { for (const fn of listeners[type] || []) fn(event); },
  }, extra);
}

function element() {
  const self = emitter({
    children: [], style: {}, dataset: {}, className: "", textContent: "", hidden: false, clientWidth: 300,
    append(...nodes) {
      self.children.push(...nodes);
      for (const node of nodes) if (typeof node === "object") node.parentNode = self;
    },
    replaceChildren() { self.children = []; },
    setAttribute() {},
    querySelector: () => null,
    remove() {},
  });
  return self;
}

// Prices map to pixels as y = 200 - price * 2 and bar times to x = time.
function fakeLibrary() {
  const charts = [];
  const lib = {
    CrosshairMode: {Normal: 0},
    LineStyle: {Solid: 0, Dotted: 1, Dashed: 2, LargeDashed: 3},
    createChart(holder, options) {
      const chart = {
        holder, options, applied: [], sizes: [], series: [], priceLines: [], primitive: null, removed: false,
        applyOptions(next) { chart.applied.push(next); },
        resize(w, h) { chart.sizes.push([w, h]); },
        remove() { chart.removed = true; },
        removeSeries(series) { chart.series.splice(chart.series.indexOf(series), 1); },
        priceScale: () => ({applyOptions() {}, width: () => 60}),
        timeScale: () => ({
          fitContent() {}, subscribeVisibleLogicalRangeChange() {}, getVisibleLogicalRange: () => null,
          setVisibleLogicalRange() {}, options: () => ({barSpacing: 8}),
          timeToCoordinate: (t) => t, coordinateToTime: (x) => x, coordinateToLogical: (x) => Math.floor(x / 100),
        }),
        subscribeClick(fn) { chart.click = fn; },
        subscribeCrosshairMove(fn) { chart.crosshair = fn; },
        setCrosshairPosition() {}, clearCrosshairPosition() {},
      };
      const add = (type) => (seriesOptions = {}) => {
        const series = {
          type, options: {...seriesOptions}, data: [],
          setData(points) { series.data = points; },
          setMarkers(markers) { series.markers = markers; },
          applyOptions(next) { Object.assign(series.options, next); },
          attachPrimitive(primitive) { chart.primitive = primitive; primitive.attached({requestUpdate() {}}); },
          priceToCoordinate: (price) => 200 - price * 2,
          coordinateToPrice: (y) => (200 - y) / 2,
          createPriceLine(lineOptions) {
            const handle = {options: {...lineOptions}, applyOptions(next) { Object.assign(handle.options, next); }};
            chart.priceLines.push(handle);
            return handle;
          },
          removePriceLine(handle) { chart.priceLines.splice(chart.priceLines.indexOf(handle), 1); },
        };
        chart.series.push(series);
        return series;
      };
      chart.addCandlestickSeries = add("candles");
      chart.addLineSeries = add("line");
      chart.addHistogramSeries = add("histogram");
      charts.push(chart);
      return chart;
    },
  };
  return {lib, charts};
}

const bars = [
  {t: 100, o: "10", h: "12", l: "9", c: "11", s: "final"},
  {t: 200, o: "11", h: "1234.5", l: "8", c: "12", s: "final"},
];

function chartData(overrides = {}) {
  return {
    market: "upbit", tf: "1h", decimals: 1, last_t: 200, first_t: 100, source: "test", bars,
    pivots: [], fib: [], ob: [], fvg: [], drawn: [], marks: [], patterns: [], fakeouts: [], ...overrides,
  };
}

function run({data = chartData(), phone = true, width = 358, stored = {}, live = false, panes = false, respond = null, holdingsURL = "", practice = false, drawForm = null, practiceControls = false, retireForm = null} = {}) {
  const {lib, charts} = fakeLibrary();
  let now = 1000000;
  let nextID = 1;
  const timeouts = new Map();
  const intervals = new Map();
  const fetches = [];
  const storage = new Map(Object.entries(stored));
  const media = emitter({matches: phone});
  const resizers = [];

  const toggle = (checked = true) => {
    const box = emitter({checked});
    box.set = (value) => { box.checked = value; box.emit("change"); };
    return box;
  };
  const overlay = () => toggle(!practice);
  const toggles = {
    fib: overlay(), ob: overlay(), fvg: overlay(), pat: overlay(), fakeout: overlay(), liquidity: overlay(),
    pivots: overlay(), channel: overlay(), zoom: toggle(false), pane: panes ? toggle() : null,
    hideAll: practiceControls ? toggle(false) : null, magnet: practiceControls ? toggle() : null,
  };
  const legend = {textContent: ""};
  const holdingsStatus = {textContent: ""};
  const parent = {order: ["holder", "tools", "legend"]};
  const holder = emitter({clientWidth: width, style: {}, classList: {toggle() {}}, getBoundingClientRect: () => ({left: 0, top: 0})});
  const names = new Map([[holder, "holder"], [legend, "legend"]]);
  parent.insertBefore = (node, before) => {
    parent.order.splice(parent.order.indexOf(names.get(node)), 1);
    const at = before ? parent.order.indexOf(names.get(before)) : parent.order.length;
    parent.order.splice(at, 0, names.get(node));
  };
  holder.parentNode = parent;
  legend.parentNode = parent;
  legend.nextSibling = null;
  const paneHolder = element();
  const found = {
    ".chart-holdings-status": holdingsStatus, ".chart-canvas": holder, ".chart-data": {textContent: JSON.stringify(data)}, ".chart-ohlc": legend,
    ".chart-fib-toggle": toggles.fib, ".chart-ob-toggle": toggles.ob, ".chart-fvg-toggle": toggles.fvg,
    ".chart-pat-toggle": toggles.pat, ".chart-fakeout-toggle": toggles.fakeout, ".chart-liquidity-toggle": toggles.liquidity,
    ".chart-pivots-toggle": toggles.pivots, ".chart-channel-toggle": toggles.channel,
    ".chart-zoom-toggle": toggles.zoom, ".chart-pane-toggle": toggles.pane,
    ".chart-panes": panes ? paneHolder : null, ".chart-draw": drawForm,
    ".chart-hide-overlays-toggle": toggles.hideAll, ".chart-magnet-toggle": toggles.magnet,
  };
  const root = {
    querySelector: (sel) => found[sel] ?? null,
    querySelectorAll: (sel) => sel === ".chart-drawn form" && retireForm ? [retireForm] : [],
    addEventListener() {},
    isConnected: true,
    dataset: practice ? {practiceOverlays: ""} : (live ? {dataUrl: "/symbol/chart/data?market=upbit", holdingsUrl: holdingsURL} : {}),
  };
  const document = emitter({
    readyState: "complete", hidden: false, querySelectorAll: () => [root], createElement: element,
  });
  const window = {
    LightweightCharts: lib,
    matchMedia: () => media,
    ResizeObserver: true,
  };
  class Clock extends Date { static now() { return now; } }
  runInNewContext(script, {
    document, window, Date: Clock, Intl, URL, URLSearchParams, AbortController,
    location: {href: "https://board.test/symbol"},
    ResizeObserver: class { constructor(fn) { resizers.push(fn); } observe() {} disconnect() {} },
    localStorage: {getItem: (key) => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value)},
    getComputedStyle: () => ({getPropertyValue: () => ""}),
    setTimeout: (fn, ms) => { timeouts.set(nextID, {fn, at: now + ms, ms}); return nextID++; },
    clearTimeout: (id) => timeouts.delete(id),
    setInterval: (fn, ms) => { intervals.set(nextID, {fn, ms}); return nextID++; },
    clearInterval: (id) => intervals.delete(id),
    fetch: async (url, options) => {
      const href = String(url);
      fetches.push({url: href, at: now, signal: options.signal});
      const body = respond ? respond(href) : (href.includes("panels=context")
        ? {panes: [], pending: false, retry: false}
        : {data, read_at: ""});
      return {ok: true, json: async () => body};
    },
  });
  const main = charts[0];
  return {
    api: window.boardChart, charts, main, holder, legend, holdingsStatus, parent, toggles, storage, fetches, intervals, timeouts,
    document, media, root, paneHolder,
    resize(next) { holder.clientWidth = next; resizers.forEach((fn) => fn()); },
    // advance runs due timeouts in order, letting each one's promises finish.
    async advance(ms) {
      const until = now + ms;
      for (;;) {
        const due = [...timeouts].filter(([, t]) => t.at <= until).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        timeouts.delete(due[0]);
        now = due[1].at;
        due[1].fn();
        await settle();
      }
      now = until;
    },
    async tickIntervals() {
      for (const {fn} of intervals.values()) await fn();
      await settle();
    },
    hide(hidden) { document.hidden = hidden; document.emit("visibilitychange"); },
    tap(time, y) { main.click({point: {x: time, y}, time}); },
    // axisLabels draws the price-axis labels and returns their boxes and texts.
    axisLabels() {
      const boxes = [];
      const context = {
        save() {}, restore() {},
        fillRect(x, y, w, h) { boxes.push({top: y, height: h, centre: y + h / 2, color: this.fillStyle, text: []}); },
        fillText(text) { boxes.at(-1).text.push(text); },
      };
      for (const view of main.primitive.priceAxisPaneViews()) {
        view.renderer().draw({useBitmapCoordinateSpace: (paint) => paint({
          context, mediaSize: {width: 60, height: 240}, horizontalPixelRatio: 1, verticalPixelRatio: 1,
        })});
      }
      return boxes;
    },
    // columns draws the pane layer and returns the rectangles it filled.
    columns() {
      const rects = [];
      const context = {save() {}, restore() {}, fillRect: (...rect) => rects.push(rect), strokeRect() {}, setLineDash() {}};
      for (const view of main.primitive.paneViews()) {
        view.renderer().draw({useBitmapCoordinateSpace: (paint) => paint({
          context, bitmapSize: {width: 300, height: 240}, horizontalPixelRatio: 1, verticalPixelRatio: 1,
        })});
      }
      return rects;
    },
  };
}

test("chart height follows the width between 240 and 380 at every width", () => {
  const {api} = run();
  assert.deepEqual([0, 358, 429, 500, 600, 678, 679, 1200].map(api.chartHeight), [240, 240, 240, 280, 336, 380, 380, 380]);
  for (const phone of [true, false]) {
    const page = run({phone, width: 600});
    assert.equal(page.main.options.height, 336);
    assert.equal(page.holder.style.height, "336px");
    page.resize(358);
    assert.deepEqual(page.main.sizes.at(-1), [358, 240]);
    assert.equal(page.holder.style.height, "240px");
  }
});

test("on a phone vertical swipes and pinches are left to the page until 확대/이동 is on", () => {
  const page = run();
  assert.deepEqual(plain(page.main.options.handleScroll),
    {mouseWheel: false, pressedMouseMove: false, horzTouchDrag: true, vertTouchDrag: false});
  assert.deepEqual(plain(page.main.options.handleScale),
    {mouseWheel: false, pinch: false, axisPressedMouseMove: {time: false, price: false}});
  page.toggles.zoom.set(true);
  const on = plain(page.main.applied.at(-1));
  assert.deepEqual(on.handleScroll, {mouseWheel: true, pressedMouseMove: true, horzTouchDrag: true, vertTouchDrag: true});
  assert.equal(on.handleScale.pinch, true);
  page.toggles.zoom.set(false);
  assert.equal(page.main.applied.at(-1).handleScroll.vertTouchDrag, false);
});

test("a wide screen keeps the library's drag and zoom and its 106 px price axis", () => {
  const page = run({phone: false, width: 900});
  assert.equal("handleScroll" in page.main.options, false);
  assert.equal("handleScale" in page.main.options, false);
  assert.equal(page.main.options.rightPriceScale.minimumWidth, 106);
  assert.equal(run().main.options.rightPriceScale.minimumWidth, 60);
});

test("readout formatter: one line wide, three short lines on a phone", () => {
  const {api} = run();
  const bar = {t: 0, o: "1000", h: "2000.50", l: "900", c: "1500", s: "final"};
  const common = {bar, tf: "1h", market: "upbit", decimals: 2};
  assert.equal(api.readout(common), "01-01 09:00 KST · 시 1,000 고 2,000.50 저 900 종 1,500");
  assert.equal(api.readout({...common, extra: ["대 고점"]}), "01-01 09:00 KST · 시 1,000 고 2,000.50 저 900 종 1,500 · 대 고점");
  assert.equal(api.readout({...common, phone: true, price: 1234.567, extra: ["대 고점"]}),
    "01-01 09:00 KST · 가격 1,234.57\n시 1,000 고 2,000.50 저 900 종 1,500\n대 고점");
  assert.equal(api.readout({...common, phone: true, price: null}),
    "01-01 09:00 KST\n시 1,000 고 2,000.50 저 900 종 1,500");
  assert.equal(api.readout({...common, market: "binance", bar: {...bar, s: "partial", h: "2000.5000"}}),
    "01-01 09:00 KST · 시 1,000 고 2,000.5 저 900 종 1,500 · 분봉 수집 범위 미확인");
  assert.match(api.readout({...common, bar: {t: 0, s: "unknown"}, phone: true, price: 5}), /가격 5\.00\n미수집\/불명/);
});

test("a tap shows the bar and the finger's price above the chart and marks its column", () => {
  const page = run();
  assert.deepEqual(page.parent.order, ["legend", "holder", "tools"], "the readout sits above the chart");
  assert.equal(page.columns().length, 0);
  page.tap(100, 40);
  assert.equal(page.legend.textContent, "01-01 09:01 KST · 가격 80.0\n시 10 고 12 저 9 종 11");
  assert.deepEqual(page.columns(), [[96, 0, 8, 240]]);
  assert.deepEqual(page.main.priceLines.map((line) => [line.options.price, line.options.axisLabelVisible]), [[80, false]]);
  assert.deepEqual(page.axisLabels().map((label) => label.text), [["80.0"]]);
  // A second tap moves the one line; a crosshair that leaves keeps the choice.
  page.tap(200, 100);
  page.main.crosshair({});
  assert.equal(page.legend.textContent, "01-01 09:03 KST · 가격 50.0\n시 11 고 1,234.5 저 8 종 12");
  assert.deepEqual(page.main.priceLines.map((line) => line.options.price), [50]);
  assert.deepEqual(page.columns(), [[196, 0, 8, 240]]);
  // The crosshair of a long press reads the same way.
  page.main.crosshair({time: 100, point: {x: 100, y: 0}});
  assert.match(page.legend.textContent, /가격 100\.0\n시 10 /);
});

test("a touch the chart does not click still chooses the bar", async () => {
  const page = run();
  page.holder.emit("pointerdown", {pointerType: "touch", clientX: 100, clientY: 40});
  page.holder.emit("pointerup", {pointerType: "touch", clientX: 100, clientY: 40});
  await page.advance(60);
  assert.match(page.legend.textContent, /가격 80\.0/);
});

test("a wide screen keeps its readout below the chart and marks no column", () => {
  const page = run({phone: false, width: 900});
  page.tap(100, 40);
  page.main.crosshair({time: 100, point: {x: 100, y: 40}});
  assert.equal(page.legend.textContent, "01-01 09:01 KST · 시 10 고 12 저 9 종 11");
  assert.deepEqual(page.parent.order, ["holder", "tools", "legend"]);
  assert.equal(page.columns().length, 0);
  assert.equal(page.main.priceLines.length, 0);
  page.main.crosshair({});
  assert.match(page.legend.textContent, /^01-01 09:03 KST/);
});

test("label spacing keeps labels the gap apart and inside the axis", () => {
  const {api} = run();
  const centres = (ys, height = 240) => plain(api.spreadLabels(ys.map((y) => ({y, rank: 1})), 24, height).map((item) => item.y));
  assert.deepEqual(centres([50, 100]), [50, 100], "labels with room stay where their price is");
  assert.deepEqual(centres([100, 102, 101]), [100, 124, 148]);
  assert.deepEqual(centres([0, 1]), [12, 36]);
  assert.deepEqual(centres([239, 238, 240]), [180, 204, 228]);
  for (const ys of [[5, 5, 5, 5, 5, 5, 5, 5, 5, 5], [230, 10, 200, 201, 202, 10, 11, 120, 121, 239]]) {
    const out = centres(ys);
    assert.equal(out.length, 10);
    out.forEach((y, i) => {
      assert.ok(y >= 12 && y <= 228, `${y} leaves the axis`);
      if (i) assert.ok(y - out[i - 1] >= 24, `${out}`);
    });
  }
  const crowded = api.spreadLabels([{y: 10, rank: 3, id: "pattern"}, {y: 10, rank: 0, id: "tap"}, {y: 10, rank: 1, id: "plan"}], 24, 48);
  assert.deepEqual(plain(crowded.map((item) => item.id)), ["tap", "plan"], "the last ranks are left out first");
});

const pattern = {
  kind: "cup_handle", first_t: 100, first_y: 50, second_t: 200, second_y: 55, neck_t: 100, neck_y: 52, to_t: 300,
  handle_t: 100, stop_y: 40, stop: "40", min_y: 41, min_target: "41", max_y: 42, max_target: "42", title: "컵",
};
const overlays = () => chartData({
  pivots: [{t: 100, y: 70, kind: "high", scale: "major", title: "대 고점", in_window: false}],
  fib: [{scale: "major", from_t: 100, levels: [{y: 30, ratio: "0.5", title: "0.5 30"}]}],
  channel: {lines: [{t1: 100, y1: 60, t2: 200, y2: 61, kind: "upper", label: "채널 상단"}]},
  drawn: [{segs: [{t1: 100, y1: 20, t2: 200, y2: 21, label: "내 선"}]}],
  patterns: [pattern],
  pos: {lines: [{kind: "stop", y: 39, label: "#1 손절"}, {kind: "avg", y: 40.5, label: "#1 평균"}], marks: []},
});

test("on a phone only traded lines are named on the axis, never overlapping", () => {
  const page = run({data: overlays()});
  const lines = page.main.series.filter((series) => series.type === "line");
  assert.ok(lines.length >= 9, "every overlay is still drawn");
  assert.equal(lines.some((series) => series.options.lastValueVisible || series.options.title), false);
  const labels = page.axisLabels();
  assert.deepEqual(labels.map((label) => label.text[0]).sort(), ["#1 손절", "#1 평균", "1차 목표", "2차 목표", "손절"]);
  const centres = labels.map((label) => label.centre).sort((a, b) => a - b);
  centres.slice(1).forEach((y, i) => assert.ok(y - centres[i] >= 24, `${centres}`));
  page.toggles.pat.set(false);
  assert.deepEqual(page.axisLabels().map((label) => label.text[0]).sort(), ["#1 손절", "#1 평균"]);
});

test("a wide screen keeps the series labels and draws none of its own", () => {
  const page = run({data: overlays(), phone: false, width: 900});
  const titles = page.main.series.map((series) => series.options.title).filter(Boolean);
  for (const title of ["대 고점", "0.5 30", "채널 상단", "내 선", "손절 40", "1차 목표 41", "#1 손절"]) assert.ok(titles.includes(title), title);
  assert.equal(page.axisLabels().length, 0);
});

test("a pending holdings read leaves candles and bar polling live, then draws and clears the average cost", async () => {
  const label = "평단 41 · 12주 · 07:52 기준";
  const holdingsURL = "/symbol/chart/holdings?symbol=005930";
  const data = chartData({market: "kr"});
  let resolveHoldings;
  const cold = new Promise((resolve) => { resolveHoldings = resolve; });
  let holdingsReads = 0;
  const respond = (url) => url === holdingsURL
    ? (++holdingsReads === 1 ? cold : {state: "unavailable", lines: [], message: "보유 내역을 조회할 수 없습니다."})
    : {data};
  const page = run({data, live: true, holdingsURL, respond, phone: false, width: 900});

  assert.equal(page.main.series.find((s) => s.type === "candles").data.length, 2);
  assert.equal(page.main.series.some((s) => s.options.title === label), false);
  await page.tickIntervals();
  assert.equal(holdingsReads, 1, "the slow request is not restarted");
  assert.ok(page.fetches.some(({url}) => url.startsWith("/symbol/chart/data")), "price polling continues");

  resolveHoldings({state: "partial", lines: [{price: 41, label}], message: "일부 계좌를 조회할 수 없습니다."});
  await settle();
  assert.equal(page.holdingsStatus.textContent, "일부 계좌를 조회할 수 없습니다.");
  const line = page.main.series.find((s) => s.options.title === label);
  assert.ok(line);
  assert.deepEqual(plain(line.data), [{time: 100, value: 41}, {time: 200, value: 41}]);
  page.media.matches = true;
  page.media.emit("change");
  assert.ok(page.axisLabels().some((item) => item.text.includes(label)));

  await page.tickIntervals();
  assert.equal(holdingsReads, 2);
  assert.equal(page.holdingsStatus.textContent, "보유 내역을 조회할 수 없습니다.");
  assert.equal(page.main.series.some((s) => s.type === "line" && s.data.some((point) => point.value === 41)), false);
});

test("crossing the phone width changes the labels, the axis and the readout's place", () => {
  const page = run({data: overlays(), phone: false, width: 900});
  const stop = page.main.series.find((series) => series.options.title === "#1 손절");
  page.media.matches = true;
  page.media.emit("change");
  assert.deepEqual([stop.options.title, stop.options.lastValueVisible], ["", false]);
  assert.equal(page.main.applied.at(-1).rightPriceScale.minimumWidth, 60);
  assert.deepEqual(page.parent.order, ["legend", "holder", "tools"]);
  page.media.matches = false;
  page.media.emit("change");
  assert.deepEqual([stop.options.title, stop.options.lastValueVisible], ["#1 손절", true]);
  assert.deepEqual(page.parent.order, ["holder", "tools", "legend"]);
});

test("crossing the phone width refreshes divergence marker labels", () => {
  const data = chartData({
    rsi: {
      default: 14, levels: [30, 50, 70],
      periods: [{
        period: 14, points: [{t: 100, v: 70}, {t: 200, v: 55}],
        divergences: [{
          t: 200, kind: "high", label: "하락 다이버전스", tip: "하락 다이버전스 · 가격 12 → 13 · RSI 70.00 → 55.00",
          points: [{t: 100, price: 12, rsi: 70}, {t: 200, price: 13, rsi: 55}],
        }],
      }],
    },
  });
  const page = run({data, practice: true, practiceControls: true, phone: false, width: 900});
  const candles = page.main.series.find(({type}) => type === "candles");
  const texts = () => plain(candles.markers.map(({text}) => text));
  assert.deepEqual(texts(), ["하락 다이버전스"]);
  const requests = page.fetches.length;
  page.media.matches = true;
  page.media.emit("change");
  assert.deepEqual(texts(), [""]);
  assert.equal(page.fetches.length, requests);
  page.media.matches = false;
  page.media.emit("change");
  assert.deepEqual(texts(), ["하락 다이버전스"]);
  assert.equal(page.fetches.length, requests);

  const hidden = run({data, practice: true, practiceControls: true, phone: false, width: 900});
  const hiddenCandles = hidden.main.series.find(({type}) => type === "candles");
  hidden.toggles.hideAll.set(true);
  hidden.media.matches = true;
  hidden.media.emit("change");
  assert.equal(hiddenCandles.markers.length, 0);
  hidden.media.matches = false;
  hidden.media.emit("change");
  assert.equal(hiddenCandles.markers.length, 0);
  assert.equal(hidden.fetches.length, 0);
});

test("phone defaults are Fibonacci and panes off, the rest on", () => {
  const page = run({panes: true});
  const {fib, pane, ob, fvg, pat, zoom} = page.toggles;
  assert.deepEqual([fib.checked, pane.checked, ob.checked, fvg.checked, pat.checked, zoom.checked],
    [false, false, true, true, true, false]);
  assert.equal(page.paneHolder.hidden, true);
  assert.equal(page.storage.size, 0, "a default is not a choice");
});

test("a phone remembers the reader's toggles", () => {
  const page = run({panes: true});
  page.toggles.fib.set(true);
  page.toggles.ob.set(false);
  page.toggles.pane.set(true);
  assert.deepEqual(plain(Object.fromEntries(page.storage)),
    {"board.chart.toggle.fib": "1", "board.chart.toggle.ob": "0", "board.chart.toggle.pane": "1"});
  const again = run({panes: true, stored: Object.fromEntries(page.storage)});
  assert.deepEqual([again.toggles.fib.checked, again.toggles.ob.checked, again.toggles.pane.checked], [true, false, true]);
  assert.equal(again.paneHolder.hidden, false);
});

test("a wide screen neither reads nor stores the phone choices", () => {
  const page = run({phone: false, width: 900, panes: true, stored: {"board.chart.toggle.ob": "0"}});
  assert.deepEqual([page.toggles.fib.checked, page.toggles.pane.checked, page.toggles.ob.checked], [true, true, true]);
  page.toggles.fvg.set(false);
  assert.equal(page.storage.size, 1);
});

const paneData = () => chartData({
  panel_key: "a",
  panes: [{id: "volume", name: "거래량"}, {id: "funding", name: "펀딩", source: "s"}],
});
const context = (fetches) => fetches.filter((call) => call.url.includes("panels=context"));
const prices = (fetches) => fetches.filter((call) => !call.url.includes("panels=context"));

test("a hidden page stops polling and reads once when it is shown again", async () => {
  const page = run({data: paneData(), live: true, panes: true, phone: false, width: 900});
  await settle();
  assert.deepEqual([...page.intervals.values()].map((i) => i.ms), [30000]);
  await page.tickIntervals();
  assert.equal(prices(page.fetches).length, 1);
  page.hide(true);
  assert.equal(page.intervals.size, 0);
  await page.advance(300000);
  assert.equal(page.fetches.length, 2, "nothing is read while hidden");
  page.hide(false);
  await settle();
  assert.equal(prices(page.fetches).length, 2, "one immediate refresh");
  assert.equal(page.intervals.size, 1);
});

test("a tick that fires while hidden reads nothing", async () => {
  const page = run({live: true});
  page.document.hidden = true;
  await page.tickIntervals();
  assert.equal(page.fetches.length, 0);
});

test("pane loader waits 2.1, 4, 8 s and on to 30 s, then stops at two minutes", () => {
  const {api} = run();
  assert.deepEqual([0, 1, 2, 3, 4, 5].map((attempt) => api.loaderDelay(attempt, 0)), [2100, 4000, 8000, 16000, 30000, 30000]);
  assert.equal(api.loaderDelay(6, 110000), 10000);
  assert.equal(api.loaderDelay(7, 120000), null);
});

test("pane loader asks for every bar at once, backs off and gives up", async () => {
  const data = paneData();
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond: (url) =>
    url.includes("panels=context") ? {panes: [], pending: true} : {data, read_at: ""}});
  await settle();
  assert.match(context(page.fetches)[0].url, /panels=context&all=1$/);
  await page.advance(200000);
  const at = context(page.fetches).map((call) => call.at - context(page.fetches)[0].at);
  assert.deepEqual(at, [0, 2100, 6100, 14100, 30100, 60100, 90100]);
  // The 30 s poll does not start the loader again for the same bars.
  await page.tickIntervals();
  assert.equal(context(page.fetches).length, 7);
  // Turning the panes off and on does.
  page.toggles.pane.set(false);
  page.toggles.pane.set(true);
  await settle();
  assert.equal(context(page.fetches).length, 8);
});

test("hiding the page aborts the pane loader and showing it reads at once", async () => {
  const data = paneData();
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond: (url) =>
    url.includes("panels=context") ? {panes: [], pending: true} : {data, read_at: ""}});
  await settle();
  page.hide(true);
  assert.equal(page.timeouts.size, 0, "the pending wait is cancelled");
  await page.advance(600000);
  assert.equal(context(page.fetches).length, 1);
  page.hide(false);
  await settle();
  assert.equal(context(page.fetches).length, 2);
  assert.equal([...page.timeouts.values()].at(-1).ms, 2100, "a new two minutes");
});

test("a phone with panes off asks for no context", async () => {
  const page = run({data: paneData(), live: true, panes: true});
  await page.tickIntervals();
  assert.equal(context(page.fetches).length, 0);
});

test("a swapped-out chart drops its timer and listener", async () => {
  const page = run({live: true});
  page.root.isConnected = false;
  await page.tickIntervals();
  assert.equal(page.intervals.size, 0);
  assert.equal(page.main.removed, true);
  page.hide(true);
  page.hide(false);
  assert.equal(page.intervals.size, 0);
  assert.equal(page.fetches.length, 0);
});

test("volume pane draws the average, colors spikes and shows only an outline for forming volume", () => {
  const data = chartData({
    bars: [...bars, {t: 300, s: "unknown"}, {...bars[1], t: 400}],
    last_t: 400,
    panes: [{
      id: "volume", name: "거래량", source: "test", series: [
        {name: "거래량", points: [
          {time: 100, value: 9}, {time: 200, value: 19, badge: "평균 대비 2.00배"},
          {time: 300}, {time: 400, value: 50, forming: true},
        ]},
        {name: "20봉 평균", points: [{time: 100, value: 9}, {time: 200, value: 9.5}, {time: 300}, {time: 400}]},
      ],
    }],
  });
  const page = run({data, panes: true});
  page.toggles.pane.set(true);
  const [axis, forming, volume, average] = page.charts[1].series;
  assert.equal(axis.options.visible, false);
  assert.equal(forming.type, "candles");
  assert.equal(forming.options.upColor, "transparent");
  assert.equal(forming.options.borderUpColor, volume.options.color);
  assert.deepEqual(plain(forming.data), [{time: 400, open: 0, low: 0, close: 50, high: 50}]);
  assert.equal(volume.type, "histogram");
  assert.deepEqual(plain(volume.data.map(({time}) => time)), [100, 200]);
  assert.notEqual(volume.data[1].color, volume.options.color);
  assert.equal(average.type, "line");
  assert.deepEqual(plain(average.data), [{time: 100, value: 9}, {time: 200, value: 9.5}]);
  const gap = page.main.series.find((s) => s.options.priceScaleId === "gap");
  assert.deepEqual(plain(gap.data.map(({time}) => time)), [300]);

  const pane = page.charts[1];
  pane.crosshair({time: 200});
  const values = pane.holder.parentNode.children[2];
  // The pane readout follows the same linked crosshair as the candles.
  assert.equal(values.children[0].children[0].textContent, "평균 대비 2.00배");
  pane.crosshair({time: 400});
  assert.deepEqual(values.children[0].children, []);
});

test("volume average splits at a missing slot instead of bridging it", () => {
  const slots = [100, 200, 300, 400, 500].map((t) => ({t, o: "10", h: "12", l: "9", c: "11", s: "final"}));
  const data = chartData({
    bars: slots,
    last_t: 500,
    panes: [{
      id: "volume", name: "거래량", source: "test", series: [
        {name: "거래량", points: [
          {time: 100, value: 9}, {time: 200, value: 9}, {time: 300},
          {time: 400, value: 9}, {time: 500, value: 9},
        ]},
        {name: "20봉 평균", points: [
          {time: 100, value: 9}, {time: 200, value: 9.5}, {time: 300},
          {time: 400, value: 11}, {time: 500, value: 12},
        ]},
      ],
    }],
  });
  const page = run({data, panes: true});
  page.toggles.pane.set(true);
  const averages = page.charts[1].series.filter((s) => s.type === "line" && s.options.visible !== false);
  assert.equal(averages.length, 2, "the missing slot must split the line");
  assert.deepEqual(plain(averages[0].data), [{time: 100, value: 9}, {time: 200, value: 9.5}]);
  assert.deepEqual(plain(averages[1].data), [{time: 400, value: 11}, {time: 500, value: 12}]);
});

test("swing markers distinguish the pivot and confirmation and keep the provisional line dashed", () => {
  const data = chartData({pivots: [
    {kind: "high", t: 100, confirm_t: 200, in_window: true, y: 12, scale: "minor"},
    {kind: "low", t: 200, in_window: true, y: 8, provisional: true, title: "저점 미확정"},
  ]});
  const page = run({data, phone: false});
  const candles = page.main.series.find((s) => s.type === "candles");
  assert.deepEqual(plain(candles.markers.map(({time, shape}) => ({time, shape}))), [
    {time: 100, shape: "circle"}, {time: 200, shape: "square"},
  ]);
  assert.equal(candles.markers[0].color, candles.markers[1].color);
  const provisional = page.main.series.find((s) => s.options.title === "저점 미확정");
  assert.equal(provisional.options.lineStyle, 2);
  assert.equal(provisional.data.length, 2);
});


test("practice overlays default off and are remembered per browser at every width", () => {
  for (const phone of [true, false]) {
    const page = run({practice: true, phone, width: phone ? 358 : 900, stored: {"board.chart.practice.toggle.ob": "1"}});
    const names = ["fib", "ob", "fvg", "pat", "fakeout", "liquidity", "pivots", "channel"];
    assert.deepEqual(names.map((name) => page.toggles[name].checked),
      [false, true, false, false, false, false, false, false]);
    page.toggles.fib.set(true);
    page.toggles.pivots.set(true);
    assert.equal(page.storage.get("board.chart.practice.toggle.fib"), "1");
    assert.equal(page.storage.get("board.chart.practice.toggle.pivots"), "1");
    assert.equal(page.storage.get("board.chart.practice.toggle.ob"), "1");
    assert.equal([...page.storage.keys()].some((key) => key.startsWith("board.chart.toggle.")), false);
  }
  const again = run({practice: true, phone: false, width: 900, stored: {
    "board.chart.practice.toggle.fib": "1", "board.chart.practice.toggle.channel": "1",
  }});
  assert.equal(again.toggles.fib.checked, true);
  assert.equal(again.toggles.channel.checked, true);
  assert.equal(again.toggles.ob.checked, false);
});

test("practice pivot and channel toggles hide their lines and markers until chosen", () => {
  const data = chartData({
    pivots: [{t: 100, y: 70, kind: "high", scale: "major", title: "대 고점", in_window: true}],
    channel: {lines: [{t1: 100, y1: 60, t2: 200, y2: 61, kind: "upper", label: "채널 상단"}]},
  });
  const page = run({data, practice: true, phone: false, width: 900});
  const series = (title) => page.main.series.find((item) => item.options.title === title);
  const candles = page.main.series.find((item) => item.type === "candles");
  assert.equal(series("대 고점").options.visible, false);
  assert.equal(series("채널 상단").options.visible, false);
  assert.equal(candles.markers.length, 0);
  page.toggles.pivots.set(true);
  assert.equal(series("대 고점").options.visible, true);
  assert.equal(candles.markers.length, 1);
  page.toggles.channel.set(true);
  assert.equal(series("채널 상단").options.visible, true);
});

test("a practice box is drawn as a filled rectangle from its two anchors", () => {
  const data = chartData({
    drawn: [{
      id: 1, kind: "box", title: "그린 선 #1 박스",
      segs: [], anchors: [{t: 100, y: 60}, {t: 200, y: 40}],
      box: {t1: 100, t2: 200, top: 60, bottom: 40},
    }],
  });
  const page = run({data, practice: true, phone: false, width: 900});
  assert.deepEqual(page.columns(), [[100.5, 80.5, 100, 40]]);
});


function practiceDrawForm() {
  const radios = ["horizontal", "box"].map((value) => emitter({value, checked: false}));
  const fields = Object.fromEntries(["t1", "p1", "t2", "p2", "t3", "p3"].map((name) => [name, {value: ""}]));
  const save = {disabled: true};
  const hint = {textContent: ""};
  const cancel = emitter();
  const fieldset = {disabled: false};
  const form = emitter({
    hidden: true, elements: fields,
    querySelector: (sel) => ({".chart-draw-hint": hint, ".chart-draw-save": save, ".chart-draw-cancel": cancel, fieldset})[sel] ?? null,
    querySelectorAll: (sel) => sel === 'input[name="kind"]' ? radios : [],
  });
  return {form, fieldset, radios, fields, save, hint, cancel};
}

test("a practice box draws two corners, previews its zone and fills the anchors", () => {
  const draw = practiceDrawForm();
  const page = run({practice: true, drawForm: draw.form});
  assert.equal(draw.form.hidden, false);
  assert.equal(draw.save.disabled, true);
  draw.radios[1].checked = true;
  draw.radios[1].emit("change");
  page.main.click({point: {x: 0, y: 80}, time: 100});   // bar 100, price 60
  assert.equal(draw.fields.t1.value, "100");
  assert.equal(draw.fields.p1.value, "60.0");
  assert.equal(draw.save.disabled, true);
  page.main.click({point: {x: 100, y: 120}, time: 200}); // bar 200, price 40
  assert.equal(draw.fields.t2.value, "200");
  assert.equal(draw.fields.p2.value, "40.0");
  assert.equal(draw.save.disabled, false);
  const lines = page.main.series.filter((series) => series.type === "line");
  const top = lines.find((series) => series.data.length === 2 && series.data.every((point) => point.value === 60));
  const bottom = lines.find((series) => series.data.length === 2 && series.data.every((point) => point.value === 40));
  assert.deepEqual(plain(top.data), [{time: 100, value: 60}, {time: 200, value: 60}]);
  assert.deepEqual(plain(bottom.data), [{time: 100, value: 40}, {time: 200, value: 40}]);
});


test("a practice fakeout toggle shows and hides historical markers", () => {
  const data = chartData({fakeouts: [{t: 100, bull: true}]});
  const page = run({data, practice: true, phone: false, width: 900});
  const candles = page.main.series.find((series) => series.type === "candles");
  assert.equal(candles.markers.length, 0);
  page.toggles.fakeout.set(true);
  assert.equal(candles.markers.length, 1);
  assert.equal(candles.markers[0].time, 100);
});

test("a one-candle horizontal drawn line renders as a price line", () => {
  const data = chartData({
    bars: [bars[0]], last_t: 100, first_t: 100,
    drawn: [{
      id: 1, kind: "horizontal", title: "그린 선 #1 수평선",
      segs: [{t1: 100, y1: 12, t2: 100, y2: 12, label: "그린 선 #1 수평선"}],
      anchors: [{t: 100, y: 12}],
    }],
  });
  const page = run({data, practice: true, phone: false, width: 900});
  const line = page.main.priceLines.find((item) => item.options.price === 12);
  assert.ok(line, "the horizontal line is a price line");
  assert.equal(line.options.title, "그린 선 #1 수평선");
  assert.equal(line.options.color, "#ffd24d");
});


test("pivot toggle also hides and restores pivot labels in the readout", () => {
  const data = chartData({
    pivots: [{t: 100, y: 70, kind: "high", scale: "major", title: "대 고점", label: "고점 70 · 대", in_window: true}],
  });
  const page = run({data, practice: true, phone: true});
  page.main.crosshair({time: 100, point: {x: 100, y: 40}});
  assert.equal(page.legend.textContent.includes("고점 70 · 대"), false);
  page.toggles.pivots.set(true);
  assert.equal(page.legend.textContent.includes("고점 70 · 대"), true);
  page.toggles.pivots.set(false);
  assert.equal(page.legend.textContent.includes("고점 70 · 대"), false);
});

test("practice hide-all restores the overlay mix and locks drawing and retiring", () => {
  const draw = practiceDrawForm();
  const retire = {disabled: false};
  const retireForm = emitter({querySelector: () => retire});
  const data = overlays();
  data.drawn.push({
    box: {t1: 100, t2: 200, top: 60, bottom: 40},
    segs: [{t1: 100, t2: 100, y1: 60, label: "저장한 수평선"}],
  });
  data.fakeouts = [{t: 100, bull: true}];
  const page = run({practice: true, practiceControls: true, drawForm: draw.form, retireForm, data});
  const {ob, fib, fakeout, hideAll} = page.toggles;
  ob.set(true);
  fakeout.set(true);
  const candles = page.main.series.find(({type}) => type === "candles");
  const saved = page.main.series.filter(({type}) => type === "line");
  const visibility = saved.map(({options}) => options.visible);
  const drawings = page.columns();
  const tags = page.axisLabels();
  assert.ok(visibility.includes(true) && visibility.includes(false));
  assert.ok(drawings.length && tags.length);
  assert.equal(candles.markers.length, 1);

  draw.radios[1].checked = true;
  draw.radios[1].emit("change");
  page.main.click({point: {x: 0, y: 180}, time: 100});
  assert.equal(draw.fields.t1.value, "100");
  hideAll.set(true);
  assert.ok(saved.every(({options}) => options.visible === false));
  assert.deepEqual(page.columns(), []);
  assert.deepEqual(page.axisLabels(), []);
  assert.equal(candles.markers.length, 0);
  assert.equal(page.main.priceLines[0].options.lineVisible, false);
  assert.deepEqual([ob.checked, fib.checked, fakeout.checked], [true, false, true]);
  assert.ok(ob.disabled && fib.disabled && fakeout.disabled && draw.fieldset.disabled && retire.disabled);
  page.main.click({point: {x: 100, y: 176}, time: 200});
  assert.equal(draw.fields.t2.value, "");
  for (const form of [draw.form, retireForm]) {
    let blocked = false;
    form.emit("submit", {preventDefault() { blocked = true; }});
    assert.equal(blocked, true);
  }

  hideAll.set(false);
  assert.deepEqual(saved.map(({options}) => options.visible), visibility);
  assert.deepEqual(page.columns().filter(([, , width]) => width === 100), drawings);
  assert.deepEqual(page.axisLabels().filter(({text}) => text.length === 2).map(({text}) => text[0]), tags.map(({text}) => text[0]));
  assert.equal(candles.markers.length, 1);
  assert.equal(page.main.priceLines[0].options.lineVisible, true);
  assert.equal(draw.fieldset.disabled || retire.disabled || ob.disabled, false);
  assert.equal(draw.fields.t1.value, "100");
  page.main.click({point: {x: 100, y: 176}, time: 200});
  assert.equal(draw.save.disabled, false);
  assert.equal(page.storage.get("board.chart.practice.toggle.ob"), "1");
});

test("practice magnet snaps a tap to nearest OHLC and allows free time and price when off", async () => {
  const draw = practiceDrawForm();
  const page = run({practice: true, practiceControls: true, drawForm: draw.form});
  const tap = async (x, price) => {
    const y = 200 - 2 * price;
    page.holder.emit("pointerdown", {pointerType: "touch", clientX: x, clientY: y});
    page.holder.emit("pointerup", {pointerType: "touch", clientX: x, clientY: y});
    await page.advance(60);
  };
  assert.equal(page.toggles.magnet.checked, true);
  for (const [price, level] of [[9.1, "9"], [10.1, "10"], [11.1, "11"], [11.9, "12"]]) {
    draw.radios[0].checked = true;
    draw.radios[0].emit("change");
    await tap(99, price);
    assert.equal(draw.fields.t1.value, "100");
    assert.equal(draw.fields.p1.value, level);
    draw.cancel.emit("click");
  }
  draw.radios[1].checked = true;
  draw.radios[1].emit("change");
  await tap(99, 9.1);
  await tap(201, 11.8);
  assert.deepEqual([draw.fields.p1.value, draw.fields.p2.value], ["9", "12"]);
  assert.equal(draw.save.disabled, false);

  page.toggles.magnet.set(false);
  draw.radios[1].emit("change");
  await tap(125, 9.25);
  await tap(150, 11.75);
  assert.deepEqual([draw.fields.t1.value, draw.fields.t2.value], ["125", "150"]);
  assert.deepEqual([Number(draw.fields.p1.value), Number(draw.fields.p2.value)], [9.25, 11.75]);
  assert.equal(draw.save.disabled, false);
  assert.ok(page.columns().some(([x, , width]) => x === 125.5 && width === 25));
});

test("hiding during a price request aborts it and showing it reads once", async () => {
  const data = chartData();
  const responses = [];
  const respond = (url) => {
    if (url.startsWith("/symbol/chart/data")) return new Promise((resolve) => responses.push(resolve));
    return {panes: [], pending: false, retry: false};
  };
  const page = run({data, live: true, phone: false, width: 900, respond});
  const tick = [...page.intervals.values()][0].fn;
  tick();
  await settle();
  assert.equal(prices(page.fetches).length, 1);
  const first = prices(page.fetches)[0];
  assert.ok(first.signal, "the price request has a signal");
  page.hide(true);
  assert.equal(first.signal.aborted, true, "hiding aborts the running price request");
  assert.equal(page.intervals.size, 0);
  page.hide(false);
  await settle();
  assert.equal(prices(page.fetches).length, 2, "showing starts exactly one request");
  assert.deepEqual([...page.intervals.values()].map((i) => i.ms), [30000]);
  const second = prices(page.fetches)[1];
  const old = chartData({bars: [{t: 100, o: "10", h: "12", l: "9", c: "11", s: "final"}, {t: 200, o: "11", h: "99", l: "8", c: "99", s: "final"}]});
  responses[0]({data: old, read_at: ""});
  await settle();
  const candles = page.main.series.find((s) => s.type === "candles");
  assert.equal(candles.data.at(-1).close, 12, "the aborted answer draws nothing");
  await tick();
  assert.equal(prices(page.fetches).length, 2, "the newer request is still in flight");
  const next = chartData({bars: [{t: 100, o: "10", h: "12", l: "9", c: "11", s: "final"}, {t: 200, o: "11", h: "77", l: "8", c: "77", s: "final"}]});
  responses[1]({data: next, read_at: ""});
  await settle();
  assert.equal(candles.data.at(-1).close, 77, "the newer answer draws");
  assert.equal(second.signal.aborted, false);
});

test("a chart stopped during a price request aborts it and draws nothing", async () => {
  const data = chartData();
  const responses = [];
  const respond = (url) => {
    if (url.startsWith("/symbol/chart/data")) return new Promise((resolve) => responses.push(resolve));
    return {panes: [], pending: false, retry: false};
  };
  const page = run({data, live: true, phone: false, width: 900, respond});
  const tick = [...page.intervals.values()][0].fn;
  tick();
  await settle();
  const call = prices(page.fetches)[0];
  page.root.isConnected = false;
  await page.tickIntervals();
  assert.equal(call.signal.aborted, true, "stopping aborts the price request");
  assert.equal(page.main.removed, true);
  const after = chartData({bars: [{t: 100, o: "10", h: "12", l: "9", c: "11", s: "final"}, {t: 200, o: "11", h: "99", l: "8", c: "99", s: "final"}]});
  responses[0]({data: after, read_at: ""});
  await settle();
  assert.equal(page.main.series.find((s) => s.type === "candles").data.at(-1).close, 12);
});

test("the horizontal crosshair price label is off on a phone and follows the width", () => {
  const phone = run();
  assert.equal(phone.main.options.crosshair.horzLine.labelVisible, false);
  assert.equal(phone.main.options.crosshair.horzLine.visible, true);
  assert.equal(phone.main.options.crosshair.vertLine.visible, true);
  assert.equal(phone.main.options.crosshair.vertLine.labelVisible, true);
  const wide = run({phone: false, width: 900});
  assert.equal(wide.main.options.crosshair.horzLine.labelVisible, true);
  assert.equal(wide.main.options.crosshair.vertLine.labelVisible, true);
  wide.media.matches = true;
  wide.media.emit("change");
  assert.equal(wide.main.applied.at(-1).crosshair.horzLine.labelVisible, false);
  assert.equal(wide.main.applied.at(-1).crosshair.horzLine.visible, true);
  assert.equal(wide.main.applied.at(-1).crosshair.vertLine.labelVisible, true);
  wide.media.matches = false;
  wide.media.emit("change");
  assert.equal(wide.main.applied.at(-1).crosshair.horzLine.labelVisible, true);
});

test("the pane loader makes no request when two minutes are up", async () => {
  const data = paneData();
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond: (url) =>
    url.includes("panels=context") ? {panes: [], pending: true} : {data, read_at: ""}});
  await settle();
  await page.advance(200000);
  const calls = context(page.fetches);
  assert.deepEqual(calls.map((call) => call.at - calls[0].at), [0, 2100, 6100, 14100, 30100, 60100, 90100]);
});

test("the pane loader aborts a running request at two minutes", async () => {
  const data = paneData();
  let reads = 0;
  const pending = [];
  const respond = (url) => {
    if (!url.includes("panels=context")) return {data, read_at: ""};
    reads++;
    if (reads < 7) return {panes: [], pending: true};
    return new Promise((resolve) => pending.push(resolve));
  };
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond});
  await settle();
  await page.advance(90100);
  const calls = context(page.fetches);
  assert.equal(calls.length, 7);
  assert.equal(calls.at(-1).signal.aborted, false, "the request is still running");
  await page.advance(29900);
  assert.equal(calls.at(-1).signal.aborted, true, "the loader deadline aborts it");
  assert.equal(context(page.fetches).length, 7, "no request starts at the deadline");
  pending[0]({panes: [], pending: true});
  await page.advance(100000);
  assert.equal(context(page.fetches).length, 7);
});

test("a failed pane read after a pending answer keeps the loader's first deadline", async () => {
  const data = paneData();
  let reads = 0;
  const respond = (url) => {
    if (!url.includes("panels=context")) return {data, read_at: ""};
    reads++;
    if (reads === 1) return {panes: [], pending: true};
    if (reads === 2) throw new Error("read failed");
    return {panes: [], pending: true};
  };
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond});
  await settle();
  await page.advance(2100);
  assert.equal(context(page.fetches).length, 2);
  await page.advance(57900);
  await page.tickIntervals();
  assert.equal(context(page.fetches).length, 2, "no retry before 60 s");
  await page.advance(2100);
  await page.tickIntervals();
  await settle();
  assert.equal(context(page.fetches).length, 3, "the 60 s retry stays");
  await page.advance(200000);
  const calls = context(page.fetches);
  const first = calls[0].at;
  assert.equal(calls.every((call) => call.at - first < 120000), true, "no read starts after the first two minutes");
});

test("a failed pane read with no pending answer retries every 60 s", async () => {
  const data = paneData();
  const respond = (url) => {
    if (url.includes("panels=context")) throw new Error("context down");
    return {data, read_at: ""};
  };
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond});
  await settle();
  assert.equal(context(page.fetches).length, 1);
  await page.advance(30000);
  await page.tickIntervals();
  assert.equal(context(page.fetches).length, 1, "no retry before 60 s");
  await page.advance(30000);
  await page.tickIntervals();
  await settle();
  assert.equal(context(page.fetches).length, 2, "retry after 60 s");
  await page.advance(60000);
  await page.tickIntervals();
  await settle();
  assert.equal(context(page.fetches).length, 3, "keeps retrying");
  await page.advance(60000);
  await page.tickIntervals();
  await settle();
  assert.equal(context(page.fetches).length, 4, "well past two minutes");
});

test("a completed pane load lets the next pending load have its own two minutes", async () => {
  const data = paneData();
  let reads = 0;
  const respond = (url) => {
    if (!url.includes("panels=context")) return {data, read_at: ""};
    reads++;
    if (reads === 1) return {panes: [], pending: true};
    if (reads === 2) return {panes: [], pending: false, retry: true};
    return {panes: [], pending: true};
  };
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond});
  await settle();
  await page.advance(2100);
  const finished = context(page.fetches);
  assert.equal(finished.length, 2, "the answer without pending ends the first load");
  await page.advance(121000);
  await page.tickIntervals();
  await settle();
  const calls = context(page.fetches);
  assert.equal(calls.length, 3, "a pending answer more than 120 s later starts a new load");
  assert.ok(calls[2].at - calls[0].at > 120000);
  assert.equal([...page.timeouts.values()].at(-1).ms, 2100, "the loader uses the first delay step");
  await page.advance(2100);
  assert.equal(context(page.fetches).length, 4, "the scheduled read runs");
  assert.equal([...page.timeouts.values()].at(-1).ms, 4000, "then the second delay step");
});

test("the second pane load aborts a running request 120 s after its own first request", async () => {
  const data = paneData();
  let reads = 0;
  const pending = [];
  const respond = (url) => {
    if (!url.includes("panels=context")) return {data, read_at: ""};
    reads++;
    if (reads === 1) return {panes: [], pending: true};
    if (reads === 2) return {panes: [], pending: false, retry: true};
    if (reads <= 8) return {panes: [], pending: true};
    return new Promise((resolve) => pending.push(resolve));
  };
  const page = run({data, live: true, panes: true, phone: false, width: 900, respond});
  await settle();
  await page.advance(2100);
  await page.advance(121000);
  await page.tickIntervals();
  await settle();
  const first = context(page.fetches);
  assert.equal(first.length, 3, "the second load starts more than 120 s after the first");
  const startedAt = first[2].at;
  await page.advance(90100);
  const calls = context(page.fetches);
  assert.equal(calls.length, 9);
  assert.equal(calls.at(-1).at - startedAt, 90100);
  assert.equal(calls.at(-1).signal.aborted, false, "the request is still running");
  await page.advance(29900);
  assert.equal(calls.at(-1).signal.aborted, true, "the second load's own deadline aborts it");
  assert.equal(context(page.fetches).length, 9, "no request starts at the deadline");
  pending[0]({panes: [], pending: true});
  await page.advance(100000);
  assert.equal(context(page.fetches).length, 9);
});
