// RSI pane and SMA/EMA overlay behaviour on synthetic data. No browser or
// network: a recording chart library, small DOM and localStorage map.
const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/chart.js"), "utf8");
const plain = (value) => JSON.parse(JSON.stringify(value));

function emitter(extra = {}) {
  const listeners = {};
  return Object.assign({
    addEventListener(type, fn) { (listeners[type] ||= []).push(fn); },
    removeEventListener(type, fn) { listeners[type] = (listeners[type] || []).filter((each) => each !== fn); },
    emit(type, event = {}) { for (const fn of listeners[type] || []) fn(event); },
  }, extra);
}

function element(tag = "div") {
  const self = emitter({
    tagName: tag, children: [], style: {}, dataset: {}, className: "", textContent: "", hidden: false, clientWidth: 300,
    append(...nodes) { self.children.push(...nodes); },
    replaceChildren() { self.children = []; },
    setAttribute() {},
    querySelector: () => null,
    remove() { self.removed = true; },
  });
  return self;
}

function select(slot, value = "") {
  const self = emitter({value, dataset: {slot: String(slot)}});
  self.set = (next) => { self.value = next; self.emit("change"); };
  return self;
}

function collectText(node) {
  if (!node) return "";
  let text = node.textContent || "";
  for (const child of node.children || []) text += " " + collectText(child);
  return text;
}

function fakeLibrary() {
  const charts = [];
  const lib = {
    CrosshairMode: {Normal: 0},
    LineStyle: {Solid: 0, Dotted: 1, Dashed: 2, LargeDashed: 3},
    createChart(holder, options) {
      const chart = {
        holder, options, applied: [], series: [], priceLines: [], removed: false,
        applyOptions(next) { chart.applied.push(next); },
        resize() {},
        remove() { chart.removed = true; },
        removeSeries(series) {
          const index = chart.series.indexOf(series);
          if (index >= 0) chart.series.splice(index, 1);
        },
        priceScale: () => ({applyOptions() {}, width: () => 60}),
        timeScale: () => ({
          fitContent() {}, subscribeVisibleLogicalRangeChange() {}, getVisibleLogicalRange: () => null,
          setVisibleLogicalRange() {}, options: () => ({barSpacing: 8}),
          coordinateToTime: (x) => x, coordinateToLogical: () => 0,
        }),
        subscribeClick() {},
        subscribeCrosshairMove(fn) { chart.moveCrosshair = fn; },
        setCrosshairPosition() {}, clearCrosshairPosition() {},
      };
      const add = (type) => (seriesOptions = {}) => {
        const series = {
          type, options: {...seriesOptions}, data: [],
          setData(points) { series.data = points; },
          setMarkers(markers) { series.markers = markers; },
          applyOptions(next) { Object.assign(series.options, next); },
          attachPrimitive(primitive) { chart.primitive = primitive; primitive.attached({requestUpdate() {}}); },
          createPriceLine(lineOptions) {
            const handle = {options: {...lineOptions}, owner: series, applyOptions(next) { Object.assign(handle.options, next); }};
            chart.priceLines.push(handle);
            return handle;
          },
          removePriceLine(handle) {
            const index = chart.priceLines.indexOf(handle);
            if (index >= 0) chart.priceLines.splice(index, 1);
          },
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
  {t: 100, o: "10", h: "12", l: "9", c: "11", s: "ok"},
  {t: 200, o: "11", h: "12", l: "10", c: "12", s: "ok"},
  {t: 300, o: "12", h: "13", l: "11", c: "13", s: "ok"},
  {t: 400, o: "13", h: "14", l: "12", c: "14", s: "ok"},
];

function fixture() {
  return {
    market: "upbit", tf: "1h", decimals: 2, first_t: 100, last_t: 400, source: "test", bars,
    pivots: [], fib: [], ob: [], fvg: [], drawn: [], marks: [], patterns: [], fakeouts: [],
    rsi: {
      default: 14, levels: [30, 50, 70],
      periods: [
        {period: 7, points: [{t: 100, v: 41.25}, {t: 200}, {t: 300, v: 44.5}, {t: 400, v: 47.75}]},
        {period: 14, points: [{t: 100, v: 55.5}, {t: 200}, {t: 300, v: 61.2}], forming: {t: 400, v: 63.4}},
        {period: 21, points: []},
      ],
    },
    ma: [
      {kind: "sma", period: 20, slope: "상승", points: [{t: 100, v: 1}, {t: 200}, {t: 300, v: 2}, {t: 400, v: 3}]},
      {kind: "ema", period: 50, slope: "하락", points: [{t: 100, v: 2}, {t: 200, v: 1}]},
    ],
  };
}

function run({data = fixture(), phone = true, panes = true, stored = {}} = {}) {
  const {lib, charts} = fakeLibrary();
  const storage = new Map(Object.entries(stored));
  const media = emitter({matches: phone});
  const toggle = (checked = true) => {
    const box = emitter({checked});
    box.set = (value) => { box.checked = value; box.emit("change"); };
    return box;
  };
  const toggles = {fib: toggle(true), ob: toggle(true), fvg: toggle(true), pat: toggle(true), zoom: toggle(false), pane: panes ? toggle(true) : null};
  const legend = element("p");
  const holder = emitter({clientWidth: 300, style: {}, getBoundingClientRect: () => ({left: 0, top: 0})});
  holder.parentNode = {insertBefore() {}};
  legend.parentNode = holder.parentNode;
  legend.nextSibling = null;
  const paneHolder = element("div");
  const maLabels = element("span");
  const rsiSelect = select("rsi", "14");
  const kinds = [1, 2, 3].map((slot) => select(slot, ""));
  const periods = [1, 2, 3].map((slot) => select(slot, "20"));
  const found = {
    ".chart-canvas": holder, ".chart-data": {textContent: JSON.stringify(data)}, ".chart-ohlc": legend,
    ".chart-fib-toggle": toggles.fib, ".chart-ob-toggle": toggles.ob, ".chart-fvg-toggle": toggles.fvg,
    ".chart-pat-toggle": toggles.pat, ".chart-zoom-toggle": toggles.zoom, ".chart-pane-toggle": toggles.pane,
    ".chart-panes": panes ? paneHolder : null, ".chart-rsi-period-select": rsiSelect, ".chart-ma-labels": maLabels,
  };
  const fetches = [];
  let pollData = data;
  const intervals = [];
  const root = {
    querySelector: (sel) => found[sel] ?? null,
    querySelectorAll: (sel) => (sel === ".chart-ma-kind" ? kinds : sel === ".chart-ma-period" ? periods : []),
    addEventListener() {},
    isConnected: true,
    dataset: {dataUrl: "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h"},
  };
  const document = emitter({
    readyState: "complete", hidden: false, querySelectorAll: () => [root], createElement: element,
  });
  const window = {LightweightCharts: lib, matchMedia: () => media, ResizeObserver: true};
  runInNewContext(script, {
    document, window, Date, Intl, URL, URLSearchParams, AbortController,
    location: {href: "https://board.test/symbol"},
    ResizeObserver: class { observe() {} disconnect() {} },
    localStorage: {getItem: (key) => storage.get(key) ?? null, setItem: (key, value) => storage.set(key, value)},
    getComputedStyle: () => ({getPropertyValue: () => ""}),
    setTimeout: () => 0, clearTimeout() {},
    setInterval: (fn) => { intervals.push(fn); return intervals.length; }, clearInterval() {},
    fetch: async (url) => {
      fetches.push(String(url));
      return {ok: true, json: async () => ({data: pollData, read_at: ""})};
    },
  });
  return {
    charts, main: charts[0], paneHolder, maLabels, rsiSelect, kinds, periods, toggles, storage, fetches, legend,
    setPollData(next) { pollData = next; },
    async tick() { for (const fn of intervals) await fn(); },
  };
}

test("RSI pane draws the selected period, dashed 30/50/70 lines and a distinct forming point", () => {
  const page = run({stored: {"board.chart.toggle.pane": "1"}});
  assert.equal(page.charts.length, 2, "main chart plus RSI pane chart");
  const rsiChart = page.charts[1];
  const runs = rsiChart.series.filter((series) => series.data.some((pt) => pt.value === 55.5 || pt.value === 61.2));
  assert.equal(runs.length, 2, "the gap splits the RSI stroke into separate series");
  const first = runs.find((series) => series.data.some((pt) => pt.value === 55.5));
  const second = runs.find((series) => series.data.some((pt) => pt.value === 61.2));
  assert.deepEqual(plain(first.data), [{time: 100, value: 55.5}]);
  assert.deepEqual(plain(second.data), [{time: 300, value: 61.2}]);
  assert.equal(first.data.some((pt) => pt.time >= 300), false, "the first run is off a second-run viewport");
  const valuesOnly = runs.every((series) => series.data.every((pt) => "value" in pt));
  assert.equal(valuesOnly, true, "drawing series never connect across the gap through whitespace");
  const axis = rsiChart.series.find((series) => series.options.lineVisible === false && series.options.pointMarkersVisible === false && series.options.lastValueVisible === false);
  assert.ok(axis, "guide owner exists");
  assert.equal(axis.options.visible, undefined, "the guide owner stays visible so price lines render");
  assert.deepEqual(plain(axis.data), [
    {time: 100, value: 50}, {time: 200, value: 50}, {time: 300, value: 50}, {time: 400, value: 50},
  ], "the guide owner spans the whole pane timeline");
  assert.deepEqual(rsiChart.priceLines.map((line) => line.options.price), [30, 50, 70]);
  assert.ok(rsiChart.priceLines.every((line) => line.options.lineStyle === 2), "30/50/70 lines are dashed");
  assert.ok(rsiChart.priceLines.every((line) => line.owner === axis), "guides are owned by the full-timeline series");
  assert.ok(axis.data.some((pt) => pt.time >= 300 && "value" in pt),
    "a viewport showing only the second run still has a guide anchor to the right");
  const forming = rsiChart.series.find((series) => series.data[0]?.value === 63.4);
  assert.ok(forming, "forming RSI is a separate series");
  assert.equal(forming.options.lineVisible, false);
  assert.notEqual(forming.options.color, first.options.color, "forming uses a lighter/distinct colour");
  assert.match(forming.options.color, /rgba\(/);
  const text = collectText(page.paneHolder);
  assert.match(text, /RSI\(14\)/);
  assert.match(text, /진행 중/);

  page.rsiSelect.set("7");
  const switched = page.charts[1].series.find((series) => series.data.some((pt) => pt.value === 41.25));
  assert.ok(switched, "selecting period 7 uses the precomputed series without a data fetch");
  assert.equal(page.fetches.length, 0, "changing RSI period reloads no data");
  assert.equal(page.storage.get("board.chart.rsi-period"), "7");
  assert.match(collectText(page.paneHolder), /RSI\(7\)/);
});

test("MA overlays toggle per slot, label their slope and are remembered per browser", () => {
  const page = run({phone: false, panes: false});
  page.kinds[0].set("sma");
  const runs = page.main.series.filter((series) => series.type === "line" &&
    series.data.some((pt) => pt.value === 1 || pt.value === 2 || pt.value === 3));
  assert.equal(runs.length, 2, "the gap splits the MA line into separate series");
  assert.ok(runs.some((series) => plain(series.data).length === 1 && series.data[0].value === 1));
  assert.ok(runs.every((series) => series.data.every((pt) => "value" in pt)), "no whitespace bridges the gap");
  assert.equal(runs[0].options.title, "SMA 20 상승");
  assert.match(collectText(page.maLabels), /SMA 20 상승/);
  assert.equal(page.storage.get("board.chart.ma"), JSON.stringify([
    {kind: "sma", period: "20"}, {kind: "", period: "20"}, {kind: "", period: "20"},
  ]));

  const stored = Object.fromEntries(page.storage);
  const again = run({phone: false, panes: false, stored});
  assert.equal(again.kinds[0].value, "sma");
  assert.equal(again.periods[0].value, "20");
  assert.ok(again.main.series.some((series) => series.options.title === "SMA 20 상승"), "remembered line is drawn");

  again.kinds[1].set("ema");
  again.periods[1].set("50");
  assert.ok(again.main.series.some((series) => series.options.title === "EMA 50 하락"));
  assert.match(collectText(again.maLabels), /EMA 50 하락/);
  assert.ok(JSON.parse(again.storage.get("board.chart.ma"))[1].kind === "ema");

  again.kinds[1].set("");
  assert.equal(again.main.series.some((series) => series.options.title === "EMA 50 하락"), false, "toggling off removes the line");
});

test("pane toggle and RSI period changes do not reload chart data", () => {
  const page = run();
  assert.equal(page.fetches.length, 0);
  page.toggles.pane.set(false);
  assert.equal(page.paneHolder.hidden, true);
  page.toggles.pane.set(true);
  assert.equal(page.paneHolder.hidden, false);
  assert.equal(page.fetches.length, 0, "toggling panes fetches no chart data");
  assert.ok(page.charts[1].series.length > 0, "RSI pane is still drawn from the loaded data");
});

test("a poll refreshes the RSI pane time axis with the new bar window", async () => {
  const page = run({stored: {"board.chart.toggle.pane": "1"}});
  const rsiChart = page.charts[1];
  const axis = rsiChart.series.find((series) => series.options.lineVisible === false && series.options.pointMarkersVisible === false && series.options.lastValueVisible === false);
  assert.ok(axis, "guide owner exists");
  assert.equal(axis.options.visible, undefined, "the guide owner stays visible so price lines render");
  assert.deepEqual(plain(axis.data), [
    {time: 100, value: 50}, {time: 200, value: 50}, {time: 300, value: 50}, {time: 400, value: 50},
  ]);
  const next = fixture();
  next.bars = [
    {t: 200, o: "11", h: "12", l: "10", c: "12", s: "ok"},
    {t: 300, o: "12", h: "13", l: "11", c: "13", s: "ok"},
    {t: 400, o: "13", h: "14", l: "12", c: "14", s: "ok"},
    {t: 500, o: "14", h: "15", l: "13", c: "15", s: "ok"},
  ];
  page.setPollData(next);
  await page.tick();
  assert.deepEqual(plain(axis.data), [
    {time: 200, value: 50}, {time: 300, value: 50}, {time: 400, value: 50}, {time: 500, value: 50},
  ]);
});

test("divergence connects swing values in both panes and shows its readout on the confirmation bar", async () => {
  const data = fixture();
  const tip = "하락 다이버전스 · 가격 12 → 13 · RSI 70.00 → 60.00 · 모멘텀 둔화 (구조 전환 아님)";
  data.rsi.periods[1].divergences = [{
    t: 400, kind: "high", label: "하락 다이버전스", tip,
    points: [{t: 200, price: 12, rsi: 70}, {t: 300, price: 13, rsi: 60}],
  }];
  const page = run({data, phone: false, stored: {"board.chart.toggle.pane": "1"}});
  const [price, rsi] = page.charts;
  const candles = price.series.find((series) => series.type === "candles");
  const segments = (chart) => chart.series.filter((series) => series.type === "line" && series.options.lineWidth === 2);
  assert.deepEqual(plain(segments(price).map((s) => s.data)), [[{time: 200, value: 12}, {time: 300, value: 13}]]);
  assert.deepEqual(plain(segments(rsi).map((s) => s.data)), [[{time: 200, value: 70}, {time: 300, value: 60}]]);
  assert.deepEqual(plain(candles.markers.map(({time, text}) => ({time, text}))), [{time: 400, text: "하락 다이버전스"}]);
  price.moveCrosshair({time: 300});
  assert.ok(!page.legend.textContent.includes(tip));
  price.moveCrosshair({time: 400});
  assert.ok(page.legend.textContent.includes(tip));
  page.rsiSelect.set("7");
  assert.equal(segments(price).length, 0);
  assert.equal(segments(rsi).length, 0);
  assert.equal(candles.markers.length, 0);
  page.rsiSelect.set("14");
  assert.equal(candles.markers.length, 1);
  const earlier = fixture();
  earlier.bars = earlier.bars.slice(0, -1);
  earlier.last_t = 300;
  page.setPollData(earlier);
  await page.tick();
  assert.equal(segments(price).length, 0);
  assert.equal(segments(rsi).length, 0);
  assert.equal(candles.markers.length, 0);
});
