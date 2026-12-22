const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/chart.js"), "utf8");

// stub answers any property access or call, and records each call's path and
// arguments, so the chart code runs without a browser or the chart library.
function stub(calls, path = [], timeScale = {}) {
  return new Proxy(function () {}, {
    get(_, key) {
      if (typeof key === "symbol" || key === "then") return undefined;
      if (key === "timeToCoordinate") return timeScale.coordinate ?? ((t) => t);
      if (key === "priceToCoordinate") return (price) => price;
      if (key === "options") return () => ({barSpacing: timeScale.spacing ?? 20});
      return stub(calls, [...path, key], timeScale);
    },
    apply(_, __, args) {
      calls.push({path, args});
      return stub(calls, [...path, "()"], timeScale);
    },
    construct(_, args) {
      calls.push({path: [...path, "new"], args});
      return stub(calls, [...path, "new()"], timeScale);
    },
  });
}

// runChart starts the chart on one fixture and returns what it did: the calls
// it made on the chart library, and the listeners it put on the chart holder.
function runChart({pattern = null, phone = false, practice = false, channel = null, fakeouts = [], liquidity = [], sweeps = [], higher = null, toggles = {}, status = null, timeScale = {}, bars, tf = "1h", width = 800, slot = null, pollFields = {}} = {}) {
  const timers = [];
  const calls = [];
  const LW = stub(calls, ["LW"], timeScale);
  const data = {
    tf, decimals: 2, last_t: bars?.at(-1).t ?? 200, source: "test", htf_boxes: higher,
    bars: bars ?? [{t: 100, o: 1, h: 2, l: 0.5, c: 1.5, s: "final"}, {t: 200, o: 1.5, h: 2.5, l: 1, c: 2, s: "final"}],
    pivots: [], fib: [], ob: [], fvg: [], drawn: [], marks: [], channel, patterns: pattern ? [pattern] : [], fakeouts, liquidity, sweeps,
  };
  const listeners = {};
  const holder = {
    clientWidth: width,
    addEventListener(type, fn) { listeners[type] = fn; },
    getBoundingClientRect: () => ({left: 0, top: 0}),
  };
  const seed = {textContent: JSON.stringify(data)};
  // A practice form with plain fields: the tap reaches the handler, which then
  // finds no box at the tap and does nothing more.
  const field = () => ({value: "", dataset: {}, options: [{}, {}], disabled: false, addEventListener() {}});
  const element = () => ({addEventListener() {}, querySelector: () => null, querySelectorAll: () => [], dataset: {}, value: "", checked: false, hidden: false, disabled: false});
  const practiceForm = {
    elements: {namedItem: () => field()},
    querySelector: () => element(),
    querySelectorAll: () => [],
    addEventListener() {},
  };
  const root = {
    querySelector: (sel) => ({
      ".chart-canvas": holder, ".chart-data": seed, ".chart-status-slot": status,
      ".chart-prediction-scores-slot": slot, ...toggles,
      ".chart-practice-form": practice ? practiceForm : null,
    })[sel] ?? null,
    querySelectorAll: () => [],
    addEventListener() {},
    // A status panel makes the chart live: it polls.
    isConnected: true,
    dataset: status ? {dataUrl: "/data"} : {},
  };
  const document = {
    readyState: "complete",
    querySelectorAll: () => [root],
    addEventListener() {},
  };
  const matchMedia = () => ({matches: phone});
  runInNewContext(script, {
    document,
    window: {LightweightCharts: LW, matchMedia},
    LightweightCharts: LW,
    getComputedStyle: () => ({getPropertyValue: () => ""}),
    setInterval: (fn) => { timers.push(fn); return 0; },
    fetch: async () => ({ok: true, json: async () => ({data, status_html: "<p></p>", read_at: "", ...pollFields})}),
    setTimeout,
    clearInterval() {},
    Intl,
    AbortController,
  });
  return {calls, listeners, poll: () => Promise.all(timers.map((fn) => fn()))};
}

// lineTitles returns the titles of the price lines the chart added.
function lineTitles(calls) {
  return calls
    .filter((call) => call.path[call.path.length - 1] === "addLineSeries")
    .map((call) => call.args[0] && call.args[0].title)
    .filter((title) => title !== undefined);
}

const cupHandle = {
  kind: "cup_handle", first_t: 100, first_y: 1, mid_t: 150, mid_y: 0.8, second_t: 200, second_y: 2,
  neck_t: 200, neck_y: 1.5, to_t: 300, handle_t: 200, badge: "돌파 대기", badge_t: 200,
  min_y: 1.8, min_target: "1,800", max_y: 2.6, max_target: "2,600",
};

test("both targets are drawn with their prices", () => {
  const titles = lineTitles(runChart({pattern: cupHandle}).calls);
  assert.ok(titles.includes("1차 목표 1,800"), JSON.stringify(titles));
  assert.ok(titles.includes("2차 목표 2,600"), JSON.stringify(titles));
});

test("a fixture without the second target draws no 2차 line and no undefined label", () => {
  const titles = lineTitles(runChart({pattern: {...cupHandle, max_y: null, max_target: undefined}}).calls);
  assert.ok(titles.includes("1차 목표 1,800"), JSON.stringify(titles));
  assert.equal(titles.some((title) => title.includes("2차")), false, JSON.stringify(titles));
  assert.equal(titles.some((title) => title.includes("undefined")), false, JSON.stringify(titles));
});

test("a target with a value but no price text is labelled by its name", () => {
  const titles = lineTitles(runChart({pattern: {...cupHandle, max_y: 2.6, max_target: undefined}}).calls);
  assert.ok(titles.includes("2차 목표"), JSON.stringify(titles));
  assert.equal(titles.some((title) => title.includes("undefined")), false, JSON.stringify(titles));
});

test("on a phone the chart keeps its level lines and drops their text labels", () => {
  const titles = lineTitles(runChart({pattern: cupHandle, phone: true}).calls);
  assert.ok(titles.length > 0, "the level lines are still drawn");
  assert.equal(titles.every((title) => title === ""), true, JSON.stringify(titles));
});

test("a touch tap the chart does not click reaches the practice handler", async () => {
  const {calls, listeners} = runChart({practice: true});
  listeners.pointerdown({pointerType: "touch", clientX: 10, clientY: 10});
  listeners.pointerup({pointerType: "touch", clientX: 10, clientY: 10});
  await new Promise((resolve) => setTimeout(resolve, 120));
  assert.ok(calls.some((call) => call.path[call.path.length - 1] === "coordinateToTime"), "tap was not handled");
});

test("a tap the chart already clicked is handled once", async () => {
  const {calls, listeners} = runChart({practice: true});
  const subscribed = calls.filter((call) => call.path[call.path.length - 1] === "subscribeClick");
  assert.ok(subscribed.length >= 1, "the chart's click handler is subscribed");
  listeners.pointerdown({pointerType: "touch", clientX: 10, clientY: 10});
  subscribed[0].args[0]({point: {x: 10, y: 10}, time: 200});
  listeners.pointerup({pointerType: "touch", clientX: 10, clientY: 10});
  await new Promise((resolve) => setTimeout(resolve, 120));
  assert.equal(calls.some((call) => call.path[call.path.length - 1] === "coordinateToTime"), false, "tap was handled twice");
});

test("false-breakout markers sit on their bars and the legend toggle hides only them", () => {
  let change;
  const toggle = {checked: true, addEventListener(type, fn) { if (type === "change") change = fn; }};
  const {calls} = runChart({
    fakeouts: [{t: 100, bull: true}, {t: 200, bull: false}],
    toggles: {".chart-fakeout-toggle": toggle},
  });
  const shown = () => calls.filter((c) => c.path.at(-1) === "setMarkers").at(-1).args[0]
    .map((m) => [m.time, m.position, m.shape]);
  assert.deepEqual(JSON.parse(JSON.stringify(shown())), [[100, "belowBar", "arrowUp"], [200, "aboveBar", "arrowDown"]]);
  toggle.checked = false;
  change();
  assert.equal(shown().length, 0);
});

test("liquidity draws faint levels and compact sweep markers on a phone", () => {
  let change;
  const toggle = {checked: true, addEventListener(type, fn) { if (type === "change") change = fn; }};
  const {calls} = runChart({
    phone: true,
    liquidity: [{from_t: 100, y: 1.25, high: false, equal: true}, {from_t: 200, y: 2.5, high: true, equal: false}],
    sweeps: [{t: 100, bull: true}, {t: 200, bull: false}],
    fakeouts: [{t: 200, bull: false}],
    toggles: {".chart-liquidity-toggle": toggle},
  });
  const lines = calls.filter((c) => c.path.at(-1) === "addLineSeries");
  assert.equal(lines.length, 2);
  assert.ok(lines.every(({args: [options]}) => !options.lastValueVisible && options.title === "" && options.color.endsWith(",0.34)")));
  assert.ok(calls.some(({path, args}) => path.at(-1) === "setData" &&
    args[0]?.length === 2 && args[0].every((p) => p.value === 1.25) && args[0][1].time === 200));
  const shown = () => Array.from(calls.filter((c) => c.path.at(-1) === "setMarkers").at(-1).args[0]);
  assert.deepEqual(shown().filter((m) => m.liquidity).map((m) => [m.time, m.shape, m.text]),
    [[100, "arrowUp", undefined], [200, "arrowDown", undefined]]);
  const before = calls.length;
  toggle.checked = false;
  change();
  assert.equal(shown().length, 1);
  assert.equal(shown()[0].fakeout, true);
  assert.equal(calls.slice(before).filter((c) => c.path.at(-1) === "applyOptions" && c.args[0]?.visible === false).length, 2);
});

// statusPanel holds the chart page's two expanders; a redraw renders them closed.
function statusPanel() {
  const build = () => ({"details.chart-more": {open: false}, "details.chart-fakeout-more": {open: false}});
  let lists = build();
  return {
    set innerHTML(_) { lists = build(); },
    querySelector: (sel) => lists[sel] ?? null,
    querySelectorAll: () => [],
    addEventListener() {},
  };
}

test("a poll keeps each expander the operator opened", async () => {
  const lines = "details.chart-more";
  const fakeouts = "details.chart-fakeout-more";
  for (const opened of [[fakeouts], [lines], [lines, fakeouts], []]) {
    const status = statusPanel();
    const {poll} = runChart({status});
    opened.forEach((list) => { status.querySelector(list).open = true; });
    await poll();
    assert.deepEqual([lines, fakeouts].filter((list) => status.querySelector(list).open), opened);
  }
});


test("a poll swaps the prediction scores slot whenever scores_html is a string", async () => {
  const cases = [
    {name: "replaces the slot", fields: {scores_html: '<div class="chart-scores">new</div>'}, initial: '<div class="chart-scores">old</div>', want: '<div class="chart-scores">new</div>'},
    {name: "empties the slot", fields: {scores_html: ""}, initial: '<div class="chart-scores">old</div>', want: ""},
    {name: "keeps the slot without the field", fields: {}, initial: '<div class="chart-scores">old</div>', want: '<div class="chart-scores">old</div>'},
  ];
  for (const {name, fields, initial, want} of cases) {
    const slot = {innerHTML: initial};
    const {poll} = runChart({status: statusPanel(), slot, pollFields: fields});
    await poll();
    assert.equal(slot.innerHTML, want, name);
  }
});

test("only a validated channel uses normal boundary styling", () => {
  const lines = [{kind: "upper", t1: 100, t2: 200, y1: 3, y2: 4, label: "upper"}];
  const style = (validity) => {
    const {calls} = runChart({channel: {validity, lines}});
    return calls.find((call) => call.path.at(-1) === "addLineSeries" && call.args[0].title === "upper").args[0];
  };
  const valid = style("valid");
  assert.equal(valid.lineWidth, 2);
  for (const state of ["invalid", "unverified"]) {
    const candidate = style(state);
    assert.equal(candidate.lineWidth, 1);
    assert.notEqual(candidate.color, valid.color);
  }
});

function boxRenderer(calls, paneWidth = 800, ratio = 1) {
  const layer = calls.find(({args}) => args[0]?.boxes && args[0]?.paneViews).args[0];
  const labels = [], boxes = [];
  const context = {
    save() {}, restore() {}, setLineDash() {}, beginPath() {}, moveTo() {}, lineTo() {}, stroke() {}, strokeRect() {},
    fillText(...args) { labels.push(args); },
    measureText(label) { return {width: label.length * 6 * ratio}; },
    fillRect(...args) { boxes.push(args); },
  };
  const target = {useBitmapCoordinateSpace: (fn) => fn({context, bitmapSize: {width: paneWidth * ratio, height: 400 * ratio}, horizontalPixelRatio: ratio, verticalPixelRatio: ratio})};
  const renderer = layer.paneViews()[0].renderer();
  return {labels, boxes, draw: () => renderer.draw(target)};
}

test("higher timeframe boxes use the practice chart coordinates and hide-all", () => {
  const hide = {checked: false, addEventListener() {}};
  const {calls} = runChart({
    practice: true, toggles: {".chart-hide-overlays-toggle": hide},
    higher: {tf: "4h", end: 300,
      fvg: [{t: 150, to_t: 300, top_y: 2, bottom_y: 1, mid_y: 1.5,
        bull: true, label: "미접촉", top: "2", bottom: "1"}],
      ob: [{t: 100, to_t: 200, top_y: 2, bottom_y: 1, ladder: [],
        bull: true, label: "지지 OB · 미진입", top: "2", bottom: "1"}],
    },
  });
  const {labels, boxes, draw} = boxRenderer(calls);
  draw();
  assert.deepEqual(labels.map(([label]) => label), ["4h FVG · 미접촉 · 1–2", "4h 지지 OB · 미진입 · 1–2"]);
  assert.deepEqual(boxes.map(([left, , width]) => [left, width]), [[150.5, 60], [100, 100]]);

  hide.checked = true;
  draw();
  assert.equal(boxes.length, 2);
});

test("the first two 15m bars paint a new higher timeframe FVG and omit empty flip segments", () => {
  const first = {t: 900, o: 1, h: 2, l: 0.5, c: 1.5, s: "final"};
  const previous = {...first, t: 0};
  const second = {...first, t: 1800};
  const gap = {t: 1799, top_y: 2, bottom_y: 1, mid_y: 1.5,
    bull: true, label: "미접촉", top: "2", bottom: "1"};
  for (const [bars, end, width] of [[[previous, first], 1800, 1], [[previous, first, second], 2700, 3]]) {
    const {calls} = runChart({
      practice: true, tf: "15m", bars,
      timeScale: {spacing: 6, coordinate: (t) => t / 150},
      higher: {tf: "4h", end, fvg: [{...gap, to_t: end, flip_t: end}]},
    });
    const layer = boxRenderer(calls);
    layer.draw();
    assert.deepEqual(layer.boxes.map(([, , width]) => width), [width]);
  }

  const {calls} = runChart({
    practice: true, tf: "15m", bars: [first],
    timeScale: {spacing: 6, coordinate: () => 6},
    higher: {tf: "4h", end: 1800, fvg: [{...gap, t: 1800, to_t: 1800, flip_t: 1800}]},
  });
  const layer = boxRenderer(calls, 800, 2);
  layer.draw();
  assert.deepEqual(layer.boxes.map(([, , width]) => width), [4], "a new zero-span box keeps its existing marker");
});

test("both higher timeframe labels fit the right edge of the 390px chart", () => {
  const bounds = {t: 200, to_t: 300, top_y: 2, bottom_y: 1, bull: true, top: "2", bottom: "1"};
  const {calls} = runChart({
    practice: true, phone: true, width: 390,
    timeScale: {spacing: 6, coordinate: (t) => t + 130},
    higher: {tf: "4h", end: 300,
      fvg: [{...bounds, mid_y: 1.5, label: "미접촉"}],
      ob: [{...bounds, ladder: [], label: "지지 OB · 미진입"}]},
  });
  const paneWidth = 340;
  const ratio = 2;
  const layer = boxRenderer(calls, paneWidth, ratio);
  layer.draw();
  assert.equal(layer.labels.length, 2);
  for (const [label, x] of layer.labels) {
    assert.ok(x >= 0 && x + label.length * 6 * ratio <= paneWidth * ratio, label);
  }
  const narrow = boxRenderer(runChart({
    practice: true, phone: true, width: 390,
    timeScale: {spacing: 6, coordinate: (t) => t - 190},
    higher: {tf: "4h", end: 300,
      fvg: [{...bounds, mid_y: 1.5, label: "미접촉"}],
      ob: [{...bounds, ladder: [], label: "지지 OB · 미진입"}]},
  }).calls, 30, ratio);
  narrow.draw();
  assert.deepEqual(narrow.labels.map(([, x]) => x), [0, 0]);
});

test("a higher timeframe label is drawn only when its box overlaps the pane", () => {
  // The 4h box spans x = 100 + shift to 200 + shift on a 340x400 pane.
  const labels = (shift, prices = {top_y: 2, bottom_y: 1}) => {
    const bounds = {t: 100, to_t: 200, ...prices, bull: true, top: "2", bottom: "1"};
    const {calls} = runChart({
      practice: true,
      timeScale: {spacing: 6, coordinate: (t) => t + shift},
      higher: {tf: "4h", end: 300,
        fvg: [{...bounds, mid_y: prices.bottom_y, label: "미접촉"}],
        ob: [{...bounds, ladder: [], label: "지지 OB · 미진입"}]},
    });
    const layer = boxRenderer(calls, 340, 1);
    layer.draw();
    return layer.labels;
  };
  const names = (drawn) => drawn.map(([label]) => label.split(" · ")[0]);
  for (const [where, shift] of [["left of", -300], ["touching the left edge of", -200],
    ["touching the right edge of", 240], ["right of", 500]]) {
    assert.deepEqual(names(labels(shift)), [], `box ${where} the pane`);
  }
  for (const prices of [{top_y: -20, bottom_y: -10}, {top_y: 410, bottom_y: 420}]) {
    assert.deepEqual(names(labels(0, prices)), [], `box at y ${prices.top_y}`);
  }
  for (const [where, shift] of [["left", -150], ["right", 200]]) {
    const drawn = labels(shift);
    assert.deepEqual(names(drawn), ["4h FVG", "4h 지지 OB"], `box over the ${where} edge`);
    for (const [label, x] of drawn) assert.ok(x >= 0 && x + label.length * 6 <= 340, `${where}: ${label} at ${x}`);
  }
});
