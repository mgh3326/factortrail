const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/quiz-chart.js"), "utf8");

const HOUR = 3600;
const RED = "rgba(239,83,80,";
const GREEN = "rgba(38,166,154,";

const bars = (n) => Array.from({length: n}, (_, i) => ({t: i * HOUR, s: "ok", o: "100", h: "110", l: "90", c: "105"}));

// One spot of each shape. On the fake chart x is 20 px a bar from 10, and
// y is 400 - 2 * price.
const revealed = {
  tf: "1h", bars: bars(10), cutoff_t: 5 * HOUR,
  spots: [
    {n: 1, item: 1, shape: "zone", kind: "zone", t: 2 * HOUR, price: "95", high: "105"},
    {n: 2, item: 2, shape: "line", kind: "stop", t: 4 * HOUR, price: "92"},
    {n: 3, item: 3, shape: "bar", kind: "wick", t: 6 * HOUR, price: "109"},
    {n: 4, item: 3, shape: "bar", t: 7 * HOUR},
  ],
  plans: [{item: 2, from_t: 5 * HOUR, entry: "100", stop: "95", tp1: "110", tp2: "115", r: "2", decision: "진입"}],
};

// held is a promise that settles when told and calls back at once, so a test
// reads what an answer did right after giving it.
function held() {
  const waiting = [];
  let done = null;
  const promise = {
    then(ok, fail) {
      const next = held();
      const pass = ([good, value]) => {
        const handler = good ? ok : fail;
        if (!handler) return next.settle(good, value);
        try {
          const out = handler(value);
          if (out?.then) out.then((v) => next.settle(true, v), (e) => next.settle(false, e));
          else next.settle(true, out);
        } catch (e) {
          next.settle(false, e);
        }
      };
      if (done) pass(done); else waiting.push(pass);
      return next;
    },
    settle(good, value) {
      if (done) return;
      done = [good, value];
      for (const pass of waiting.splice(0)) pass(done);
    },
  };
  return promise;
}
const resolved = (value) => { const promise = held(); promise.settle(true, value); return promise; };
const response = (body, status = 200) => ({status, ok: status === 200, json: () => resolved(JSON.parse(JSON.stringify(body)))});

// reply is an answer of GET /quiz/{id}/chart.
const reply = (chart, more = {}) =>
  ({revealed: false, chart, notes: [], missing: false, missing_bars: 0, wait: false, gained: false, ...more});

// server holds every chart request until the test answers or fails it.
function server() {
  const requests = [];
  let open = 0;
  let most = 0;
  const fetch = (url, options) => {
    const promise = held();
    open++;
    most = Math.max(most, open);
    const settle = (good, value) => { open--; promise.settle(good, value); };
    requests.push({
      url, fill: url.endsWith("&fill=1"), signal: options?.signal,
      answer: (body) => settle(true, response(body)),
      status: (code) => settle(true, response({}, code)),
      redirect: () => settle(true, {...response({}), redirected: true}),
      nonJSON: () => settle(true, {ok: true, status: 200, json: () => {
        const result = held();
        result.settle(false, new SyntaxError("not JSON"));
        return result;
      }}),
      fail: () => settle(false, new Error("network")),
    });
    return promise;
  };
  return {fetch, requests, last: () => requests.at(-1), most: () => most};
}

// fakeClock runs the page's timers when a test moves it.
function fakeClock() {
  const timers = new Map();
  let now = 0;
  let id = 0;
  return {
    setTimeout: (fn, ms) => { timers.set(++id, {at: now + ms, fn}); return id; },
    clearTimeout: (timer) => { timers.delete(timer); },
    // wait is the time to the next timer, or null when none is set.
    wait: () => (timers.size ? Math.min(...[...timers.values()].map((t) => t.at)) - now : null),
    advance(ms) {
      const end = now + ms;
      for (;;) {
        const due = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        timers.delete(due[0]);
        now = due[1].at;
        due[1].fn();
      }
      now = end;
    },
  };
}

// run starts the quiz chart with a fake chart library and page. Without a net
// the stored read answers data at once.
function run(data, {phone = false, height = 420, width = 300, barSpacing = 20, x, y = (p) => 400 - 2 * p, net, hidden = false, deferred = false, isRevealed = false, layers, tagSize = () => ({height: 15, width: 20})} = {}) {
  // Deferred, a set range applies at the next frame, as the library's does.
  const frames = [];
  const atFrame = (fn) => (deferred ? frames.push(fn) : fn());
  // offset scrolls the time scale, in pixels.
  const made = {options: null, series: null, range: null, redraws: 0, primitive: null, offset: 0, charts: 0, draws: 0};
  // bound is every listener the script added, as "where type".
  const bound = [];
  const times = () => (made.data ?? []).map((b) => b.time);
  // The library pulls a view back that would show fewer than two of the slots
  // up to the last bar with a value, in any series.
  const clamp = (r) => {
    const last = Math.max((made.data ?? []).findLastIndex((b) => b.open != null), ...(made.points ?? []).map((p) => times().indexOf(p.time)));
    const over = last < 0 ? 0 : Math.max(0, r.to - (last + (r.to - r.from + 1) - 2));
    return {from: r.from - over, to: r.to - over};
  };
  const timeScale = {
    timeToCoordinate: x ?? ((t) => (times().includes(t) ? times().indexOf(t) * 20 + 10 + made.offset : null)),
    width: () => width,
    height: () => 20,
    options: () => ({barSpacing}),
    setVisibleLogicalRange: (r) => { atFrame(() => { made.range = clamp(r); }); },
    getVisibleLogicalRange: () => made.range,
    subscribeVisibleLogicalRangeChange: () => bound.push("scale range"),
  };
  const candles = {
    setData: (d) => {
      made.data = d;
      made.draws++;
      // Until a set range applies, the library shows its default view.
      if (deferred && !made.range) made.range = {from: d.length - 51, to: d.length - 1};
    },
    applyOptions: (o) => { made.series = {...made.series, ...o}; },
    priceToCoordinate: y,
    attachPrimitive: (p) => { bound.push("series primitive"); made.primitive = p; p.attached({requestUpdate: () => { made.redraws++; }}); },
  };
  const LightweightCharts = {
    createChart: (_, options) => {
      made.options = options;
      made.charts++;
      return {timeScale: () => timeScale, addCandlestickSeries: (o) => { made.series = o; return candles; },
        addLineSeries: () => ({setData: (d) => { made.points = d; }}), resize() {}};
    },
  };
  const listeners = {};
  // element is a fake node that records its listeners.
  const element = (name, more = {}) => ({
    hidden: false, textContent: "", ...more,
    addEventListener(type, fn) { bound.push(name + " " + type); this[type] = fn; },
  });
  const holder = element("holder", {clientWidth: 360, clientHeight: height, getBoundingClientRect: () => ({left: 0, top: 0})});
  const cards = (data?.spots || []).map((s) => element("card " + s.n, {
    dataset: {spot: String(s.n)}, pressed: "false",
    querySelector: () => ({textContent: s.label ?? "근거 " + s.n}),
    setAttribute(_, value) { this.pressed = value; },
  }));
  const buttons = (data?.items || []).map((item) => element("item " + item.seq, {
    dataset: {item: String(item.seq)}, pressed: "false",
    setAttribute(_, value) { this.pressed = value; },
  }));
  const list = {selection: false, classList: {toggle: (_, on) => { list.selection = on; }}};
  const axis = {dataset: {}, style: {}, children: [], replaceChildren() { this.children = []; }, append(tag) { this.children.push(tag); }};
  const earlier = element("earlier", {disabled: true});
  const mark = element("mark", {hidden: true});
  const barValues = {textContent: ""};
  const barInfo = {hidden: true};
  const loading = {textContent: "차트를 불러오는 중입니다.", hidden: false};
  const retry = element("retry", {hidden: true});
  const refill = element("refill");
  const shortText = {textContent: ""};
  const short = {hidden: true, querySelector: (sel) => (sel === "p" ? shortText : refill)};
  const noteList = {children: [], replaceChildren(...children) { this.children = children; }};
  const notesArea = {hidden: true};
  const elements = {
    ".quiz-chart-canvas": holder, ".quiz-cards": list, ".quiz-axis-labels": axis, ".quiz-earlier": earlier,
    ".quiz-mark-bar": mark, ".quiz-bar-values": barValues, ".quiz-bar-info": barInfo,
    ".quiz-chart-loading": loading, ".quiz-chart-retry": retry, ".quiz-chart-short": short,
    ".quiz-chart-note-list": noteList, ".quiz-chart-notes": notesArea,
  };
  // The chips and their status line are on the page when a test gives the
  // layers a server.
  const chips = (layers ? CHIPS : []).map(([name, label]) => element("chip " + name, {
    dataset: {layer: name}, textContent: label, disabled: false, pressed: "false",
    setAttribute(_, value) { this.pressed = value; },
  }));
  const layerStatus = {textContent: "", hidden: true};
  if (layers) elements[".quiz-layer-status"] = layerStatus;
  const root = {
    dataset: {chartUrl: "/quiz/9/chart?revealed=0", ...(layers ? {layersUrl: LAYERS_URL} : {}), ...(isRevealed ? {revealed: ""} : {})},
    querySelector: (sel) => elements[sel] ?? null,
    querySelectorAll: (sel) => (sel === ".quiz-card" ? cards : sel === ".quiz-focus-item" ? buttons : sel === ".quiz-layer" ? chips : []),
  };
  const events = {};
  const listen = (where) => (type, fn) => { bound.push(where + " " + type); events[type] = fn; };
  const window = {LightweightCharts, AbortController, matchMedia: () => ({matches: phone}), addEventListener: listen("window"), requestAnimationFrame: atFrame,
    ResizeObserver: class { observe() { bound.push("holder resize"); } }};
  const clock = fakeClock();
  const document = {
    readyState: "complete", hidden, querySelectorAll: () => [root], addEventListener: listen("document"),
    createElement: () => {
      const tag = {dataset: {}, style: {setProperty() {}}};
      tag.getBoundingClientRect = () => tagSize(tag);
      tag.remove = () => { axis.children = axis.children.filter((other) => other !== tag); };
      tag.classList = {add: (name) => { tag.className += " " + name; }};
      return tag;
    },
  };
  const chartFetch = net?.fetch ?? (() => resolved(response(reply(data))));
  runInNewContext(script, {
    window, document, ResizeObserver: window.ResizeObserver,
    fetch: (url, options) => (url === LAYERS_URL ? layers.fetch(url, options) : chartFetch(url, options)),
    setTimeout: clock.setTimeout, clearTimeout: clock.clearTimeout,
    getComputedStyle: () => ({getPropertyValue: () => ""}),
  });
  Object.assign(listeners, {pointerdown: holder.pointerdown, pointerup: holder.pointerup});
  const tap = (x, y, to = [x, y], primary = true) => {
    listeners.pointerdown({clientX: x, clientY: y, isPrimary: true});
    if (!primary) listeners.pointerdown({clientX: x + 80, clientY: y, isPrimary: false});
    listeners.pointerup({clientX: to[0], clientY: to[1]});
  };
  const pressed = () => cards.filter((card) => card.pressed === "true").map((card) => card.dataset.spot);
  const frame = () => { for (const fn of frames.splice(0)) fn(); };
  const show = (shown) => { document.hidden = !shown; events.visibilitychange(); };
  const notes = () => noteList.children.map((p) => p.textContent);
  // press presses chips as a browser does: a disabled button takes no click.
  const press = (...names) => {
    for (const name of names) {
      const chip = chips.find((c) => c.dataset.layer === name);
      if (!chip.disabled) chip.click();
    }
  };
  const on = () => chips.filter((chip) => chip.pressed === "true").map((chip) => chip.dataset.layer);
  return {chips, layerStatus, press, on, barInfo, made, cards, buttons, list, listeners, tap, pressed, axis, earlier, quiz: window.quizChart,
    root, bound, clock, events, show, frame, mark, barValues, loading, retry, refill, short, shortText, notes, notesArea};
}

// paint draws the primitive on a recording canvas: each call with the style it
// was made in. measure gives the canvas a text width.
function paint(made, {measure} = {}) {
  const ops = [];
  const state = {globalAlpha: 1, fillStyle: "", strokeStyle: "", lineWidth: 1};
  const saved = [];
  const ctx = new Proxy(state, {
    get(target, key) {
      if (key in target) return target[key];
      if (key === "save") return () => saved.push({...target});
      if (key === "restore") return () => Object.assign(target, saved.pop());
      if (key === "measureText" && measure) return (s) => ({width: measure(s)});
      return (...args) => ops.push({op: key, args, ...target});
    },
  });
  made.primitive.paneViews()[0].renderer().draw({useMediaCoordinateSpace: (draw) => draw({context: ctx})});
  return ops;
}

const rects = (ops, color) => ops.filter((o) => o.op === "fillRect" && o.fillStyle.startsWith(color));
const number = (ops, n) => ops.find((o) => o.op === "fillText" && o.args[0] === String(n));
const has = (ops, op, ...args) => ops.some((o) => o.op === op && args.every((a, i) => o.args[i] === a));

test("every spot is drawn and numbered in its shape", () => {
  const page = run(revealed);
  const ops = paint(page.made);
  // A zone is a box from its bar to the right edge, between its two prices.
  assert.ok(ops.some((o) => o.op === "strokeRect" && o.args.join() === "40,190,260,20"), "zone box");
  // A line runs from its bar to the right edge at its price.
  assert.ok(has(ops, "moveTo", 80, 216) && has(ops, "lineTo", 300, 216), "line");
  // Priced anchors get numbers on the axis and the wick tick stays past the bar.
  assert.ok(has(ops, "moveTo", 141, 182) && has(ops, "lineTo", 147, 182));
  assert.ok(has(ops, "moveTo", 150, 223), "unpriced mark below the bar");
  assert.ok(number(ops, 4));
  for (const n of ["1", "2", "3"]) {
    assert.ok(page.axis.children.some((tag) => tag.textContent === n), "axis number " + n);
  }
});

test("a revealed plan retains its boxes and puts price names on the axis", () => {
  const page = run({...revealed, mine: [{item: 2, entry: "101", stop: "94", tp1: "109"}]});
  const ops = paint(page.made);
  assert.deepEqual(rects(ops, RED).map((o) => [o.args.join(), o.fillStyle]), [["100,200,200,10", RED + "0.14)"]]);
  assert.deepEqual(rects(ops, GREEN).map((o) => [o.args.join(), o.fillStyle]),
    [["100,180,200,20", GREEN + "0.14)"], ["100,170,200,10", GREEN + "0.08)"]]);
  assert.ok(!has(ops, "fillText", "R 2 · 진입"));
  const labels = page.axis.children.map((tag) => tag.textContent);
  for (const label of ["진입 100", "손절 95", "1차 110", "2차 115", "내 진입 101"]) assert.ok(labels.includes(label), label);
  const mine = page.axis.children.find((tag) => tag.textContent === "내 진입 101");
  assert.match(mine.className, /quiz-axis-mine/);
  const ys = page.axis.children.filter((tag) => tag.textContent.includes(" ")).map((tag) => parseFloat(tag.style.top));
  assert.ok(ys.every((y, i) => i === 0 || y >= ys[i - 1] + 15), String(ys));
});

test("a dashed cutoff line stands before the first bar after the question", () => {
  const ops = paint(run(revealed).made);
  assert.ok(has(ops, "setLineDash") && has(ops, "moveTo", 100, 0) && has(ops, "lineTo", 100, 400));
  assert.ok(has(ops, "fillText", "문제 시점") && has(ops, "fillText", "공개 구간"));
});

test("a tap on a mark highlights its spot, dims the others and a second tap clears", () => {
  const page = run(revealed);
  page.tap(89, 216); // number 2
  assert.deepEqual(page.pressed(), ["2"]);
  assert.equal(page.list.selection, true);
  assert.ok(page.made.redraws >= 1);
  let ops = paint(page.made);
  assert.equal(number(ops, 4).globalAlpha, 0.18);
  assert.equal(page.axis.children.find((tag) => tag.textContent === "2").style.opacity, undefined);
  assert.equal(page.axis.children.find((tag) => tag.textContent === "3").style.opacity, 0.18);
  assert.equal(rects(ops, RED)[0].globalAlpha, 1, "the plan of the chosen item stays");
  page.tap(89, 216);
  assert.deepEqual(page.pressed(), []);
  assert.equal(page.list.selection, false);
  ops = paint(page.made);
  assert.equal(number(ops, 4).globalAlpha, 1);
  page.tap(200, 200); // inside the zone
  assert.equal(rects(paint(page.made), RED)[0].globalAlpha, 0.18, "another item's plan dims");
});

test("each shape answers a tap; a swipe, a pinch and empty space do not", () => {
  const page = run(revealed);
  for (const [x, y, n] of [[200, 200, "1"], [200, 218, "2"], [131, 172, "3"], [150, 228, "4"]]) {
    page.tap(x, y);
    assert.deepEqual(page.pressed(), [n], `tap at ${x},${y}`);
    page.tap(x, y);
  }
  page.tap(250, 40);
  page.tap(200, 200, [240, 200]);
  page.tap(200, 200, [200, 200], false);
  assert.deepEqual(page.pressed(), []);
});

test("a tap on a card highlights its spot and a second tap clears", () => {
  const page = run(revealed);
  page.cards[2].click();
  assert.deepEqual(page.pressed(), ["3"]);
  paint(page.made);
  assert.equal(page.axis.children.find((tag) => tag.textContent === "1").style.opacity, 0.18);
  page.cards[0].click();
  assert.deepEqual(page.pressed(), ["1"]);
  page.cards[0].click();
  assert.deepEqual(page.pressed(), []);
});

test("numbers on the same place move apart", () => {
  const {quiz} = run(revealed);
  const view = {x: () => 100, y: () => 200, width: 300, height: 400, half: 5};
  const line = {shape: "bar", t: 0};
  const shapes = quiz.shapesOf([{n: 1, ...line}, {n: 2, ...line}, {n: 3, ...line}], revealed.bars, view);
  const xs = shapes.map((s) => s.badge.x);
  assert.equal(new Set(xs).size, 3, String(xs));
  assert.ok(Math.abs(xs[1] - xs[0]) >= 18 && Math.abs(xs[2] - xs[1]) >= 18, String(xs));
});

test("anchors older than the first bar keep their number and a mark at the left edge", () => {
  const spots = [
    {n: 1, shape: "zone", t: -HOUR, price: "95", high: "105"},
    {n: 2, shape: "bar", t: -HOUR, price: "85"},
  ];
  const page = run({...revealed, spots});
  const ops = paint(page.made);
  assert.ok(has(ops, "strokeRect", -10, 190, 310, 20), "zone reaches the left edge");
  assert.ok(has(ops, "moveTo", 10, 225), "bar mark stands at the left edge");
  assert.ok(page.axis.children.some((tag) => tag.textContent === "1") && number(ops, 2), "both marks retain their number");
});

test("the newest bars show at first, and back to the earliest spot after the reveal", () => {
  assert.deepEqual({...run({tf: "1h", bars: bars(240)}).made.range}, {from: 120, to: 242});
  const far = {...revealed, bars: bars(500), spots: [{n: 1, item: 1, shape: "bar", t: 100 * HOUR}]};
  assert.deepEqual({...run(far).made.range}, {from: 90, to: 502});
});

test("a seed with bars only draws no mark, number or box", () => {
  const page = run({tf: "1h", bars: [...bars(3), {t: 3 * HOUR, s: "unknown"}]});
  assert.deepEqual(paint(page.made), []);
  assert.equal(JSON.stringify(page.made.data[3]), JSON.stringify({time: 3 * HOUR}), "a missing bar is a gap");
});

test("visible bars occupy at least 60% and distant prices show edge arrows", () => {
  const page = run({...revealed, plans: [{item: 2, entry: "100", stop: "1", tp1: "158500000"}]});
  const {made} = page;
  const {priceRange} = made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 100, maxValue: 101}}));
  assert.deepEqual({...priceRange}, {minValue: 99.965, maxValue: 101.035});
  assert.ok(1 / (priceRange.maxValue - priceRange.minValue) >= 0.6);
  paint(made);
  assert.ok(page.axis.children.some((tag) => tag.textContent === "1차 158,500,000" && tag.dataset.edge === "↑"));
});

test("earlier moves 24 bars at the same spacing until the first loaded bar", () => {
  const {made, earlier} = run({tf: "1h", bars: bars(175)});
  const seen = [];
  const width = made.range.to - made.range.from;
  while (!earlier.disabled && seen.length < 5) {
    earlier.click();
    seen.push(made.range.from);
    assert.equal(made.range.to - made.range.from, width);
  }
  assert.deepEqual(seen, [31, 7, 0]);
  assert.equal(earlier.disabled, true);
  earlier.click();
  assert.equal(made.range.from, 0);
});

test("the price axis takes the digits the prices need, not their trailing zeros", () => {
  const stored = run({tf: "1h", bars: [{t: 0, s: "ok", o: "140000000.00000000", h: "140000000.50000000", l: "1.00000000", c: "2.00000000"}]});
  assert.equal(stored.made.series.priceFormat.minMove, 0.1);
  assert.equal(stored.made.series.priceFormat.formatter(140000000.5), "140,000,000.5");
});

test("on a phone a vertical swipe stays with the page", () => {
  assert.equal(run(revealed, {phone: true}).made.options.handleScroll.vertTouchDrag, false);
  assert.equal(run(revealed).made.options.handleScroll, undefined);
});

test("item controls zoom to the public window and draw only public hints before reveal", () => {
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["96.50000000"]}}, {seq: 2}];
  const page = run({tf: "1h", bars: bars(10), items});
  page.buttons[0].click();
  assert.deepEqual({...page.made.range}, {from: 0, to: 6});
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["true", "false"]);
  const ops = paint(page.made);
  assert.ok(has(ops, "fillRect", 40, 0, 60, 400), "time band");
  assert.ok(has(ops, "moveTo", 0, 207) && has(ops, "lineTo", 300, 207), "neutral reference line");
  assert.deepEqual(ops.filter((o) => o.op === "fillText").map((o) => o.args[0]), []);
  assert.deepEqual(page.axis.children.map((tag) => tag.textContent), ["기준가 96.5"]);
  assert.ok(ops.some((o) => o.op === "stroke" && o.strokeStyle === "#0e6a60"));
  assert.ok(ops.some((o) => o.op === "setLineDash" && o.args[0].join() === "3,4"));
  const info = page.made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 100, maxValue: 101}}));
  assert.equal(info.priceRange.minValue, 99.965);
  page.buttons[1].click();
  assert.deepEqual({...page.made.range}, {from: -1, to: 12});
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["false", "true"]);
  assert.deepEqual(paint(page.made), []);
});

test("after reveal each item shows its zones, levels or bars with their evidence labels", () => {
  const items = [{seq: 1, focus: {first: 3 * HOUR, last: 4 * HOUR}}, {seq: 2}, {seq: 3}];
  const page = run({...revealed, items});
  for (const [index, numbers, mark] of [
    [0, [1], (ops) => has(ops, "strokeRect", 40, 190, 260, 20)],
    [1, [2], (ops) => has(ops, "moveTo", 80, 216) && has(ops, "lineTo", 300, 216)],
    [2, [3, 4], (ops) => has(ops, "moveTo", 141, 182)],
  ]) {
    page.buttons[index].click();
    const ops = paint(page.made);
    assert.ok(mark(ops), "evidence shape for item " + (index + 1));
    assert.deepEqual([1, 2, 3, 4].filter((n) => number(ops, n) ||
      page.axis.children.some((tag) => tag.textContent === String(n))), numbers);
    assert.deepEqual(ops.filter((o) => o.op === "fillText" && o.args[0].startsWith("근거")).map((o) => o.args[0]),
      numbers.filter((n) => n === 4).map((n) => "근거 " + n));
  }
});

// boxes are the areas the numbers and the evidence labels cover on a paint,
// with text as wide as the script assumes where it cannot measure it.
function boxes(ops) {
  const numbers = ops.filter((o) => o.op === "arc" && o.args[2] >= 9).map(({args: [x, y, r]}) =>
    ({name: "number at " + x + "," + y, left: x - r, right: x + r, top: y - r, bottom: y + r}));
  const labels = ops.filter((o) => o.op === "fillText" && o.args.length === 4).map(({args: [text, x, y, max], textAlign}) => {
    const width = Math.min(text.length * 11, max);
    const left = textAlign === "left" ? x : x - width;
    return {name: text, left, right: left + width, top: y - 7, bottom: y + 7};
  });
  return {numbers, labels};
}

const covers = (a, b) => a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;

test("labels on one row cover no number and no other label", () => {
  for (const [name, spots] of Object.entries({
    "short labels": [2, 3, 4].map((hour, i) => ({n: i + 1, item: 1, shape: "bar", kind: "stop", t: hour * HOUR})),
    "long labels": [2, 7, 12].map((hour, i) => ({n: i + 1, item: 1, shape: "bar", kind: "stop", t: hour * HOUR,
      label: "같은 줄에 놓인 아주 긴 근거 설명 " + (i + 1)})),
  })) {
    const page = run({tf: "1h", bars: bars(14), cutoff_t: 13 * HOUR, spots, items: [{seq: 1}]});
    page.buttons[0].click();
    for (const chosen of [null, ...page.cards]) {
      chosen?.click();
      const {numbers, labels} = boxes(paint(page.made));
      assert.equal(numbers.length, 3, name);
      assert.ok(labels.length > 0, name + ": no label");
      if (name === "short labels") assert.equal(labels.length, 3, name);
      for (const label of labels) {
        for (const other of [...numbers, ...labels.filter((o) => o !== label)]) {
          assert.ok(!covers(label, other), `${name}: ${label.name} covers ${other.name}`);
        }
      }
      chosen?.click();
    }
  }
});

test("an item's range holds its plan start and a margin to the right of it", () => {
  for (const [focus, from, planAt] of [
    [{first: 2 * HOUR, last: 3 * HOUR}, 0, 30], // the plan is right of the focus
    [{first: 20 * HOUR, last: 21 * HOUR}, 3, 5], // and left of it
  ]) {
    const page = run({
      tf: "1h", bars: bars(60), cutoff_t: planAt * HOUR, items: [{seq: 1, focus}],
      plans: [{item: 1, from_t: planAt * HOUR, entry: "100", stop: "95", tp1: "110", r: "2", decision: "진입"}],
    }, {isRevealed: true});
    page.buttons[0].click();
    assert.equal(page.made.range.from, from);
    assert.ok(page.made.range.to >= planAt + 12, "right margin: " + page.made.range.to);
  }
});

// Far more bars than a phone can show at once.
const long = {
  tf: "1h", bars: bars(2000), cutoff_t: 1900 * HOUR, items: [{seq: 1}, {seq: 2}],
  spots: [
    {n: 1, item: 1, shape: "bar", t: 100 * HOUR},
    {n: 2, item: 2, shape: "bar", t: 1500 * HOUR},
    {n: 3, item: 2, shape: "bar", t: 1520 * HOUR},
  ],
};

test("after reveal an item without a focus range still brings its evidence into view", () => {
  const page = run(long);
  page.buttons[0].click();
  assert.deepEqual({...page.made.range}, {from: 90, to: 110});
  page.buttons[1].click();
  assert.deepEqual({...page.made.range}, {from: 1490, to: 1530});
});

test("another item's evidence card moves the focus and brings that evidence into view", () => {
  const page = run(long);
  page.buttons[0].click();
  page.cards[2].click();
  assert.deepEqual({...page.made.range}, {from: 1490, to: 1530});
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["false", "true"]);
  assert.deepEqual(page.pressed(), ["3"]);
  assert.ok(number(paint(page.made), 3) && !number(paint(page.made), 1));
});

test("a reference price outside the bars' range stays at that edge with its value and an arrow", () => {
  // The pane is 200 px: y is 400 - 2 * price, so prices 100..200 are inside.
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["150", "250", "50", "300"]}}];
  const range = (made) => ({...made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 100, maxValue: 101}})).priceRange});
  const drawn = (data) => {
    const page = run({tf: "1h", bars: bars(10), items, ...data}, {height: 220});
    page.buttons[0].click();
    const ops = paint(page.made);
    assert.ok(!ops.some((o) => o.op === "fillText" && o.args[0].includes("기준가")));
    return {ops, range: range(page.made), texts: page.axis.children.map((tag) =>
      (tag.dataset.edge ? tag.dataset.edge + " " : "") + tag.textContent).sort()};
  };

  const {ops, texts, range: fitted} = drawn({});
  assert.deepEqual(texts, ["↑ 기준가 250", "↑ 기준가 300", "↓ 기준가 50", "기준가 150"].sort());
  for (const y of [100, 0.5, 199.5]) assert.ok(has(ops, "moveTo", 0, y) && has(ops, "lineTo", 300, y), "line at " + y);
  assert.deepEqual(fitted, {minValue: 99.965, maxValue: 101.035});

  assert.deepEqual(drawn({cutoff_t: 5 * HOUR}).texts, texts);
  const edgeOnly = [{seq: 1, focus: {...items[0].focus, prices: ["250", "50", "300"]}}];
  assert.deepEqual(drawn({items: edgeOnly}).texts, texts.filter((t) => /^[↑↓]/.test(t)));
});

test("the reveal words leave with the boundary and come back with it", () => {
  const page = run(revealed); // the boundary is at x = 100 of 300
  const words = () => paint(page.made).filter((o) => o.op === "fillText" && ["문제 시점", "공개 구간"].includes(o.args[0]))
    .map((o) => o.args[0]);
  for (const [offset, shown] of [[0, true], [-101, false], [-100, true], [200, true], [201, false], [0, true]]) {
    page.made.offset = offset;
    assert.deepEqual(words(), shown ? ["문제 시점", "공개 구간"] : [], "boundary at " + (100 + offset));
  }
});

test("a line and a zone that start before the first bar have their numbers on the axis", () => {
  const page = run({tf: "1h", bars: bars(10), spots: [
    {n: 1, item: 1, shape: "zone", kind: "zone", t: -5 * HOUR, price: "95", high: "105"},
    {n: 2, item: 1, shape: "line", kind: "stop", t: -HOUR, price: "92"},
    {n: 3, item: 1, shape: "bar", kind: "wick", t: -HOUR, price: "109"}, // no bar, no mark
  ]});
  const ops = paint(page.made);
  assert.ok(ops.some((o) => o.op === "strokeRect" && o.args.join() === "-10,190,310,20"), "zone box");
  assert.ok(has(ops, "moveTo", -10, 216) && has(ops, "lineTo", 300, 216), "line");
  assert.deepEqual(page.axis.children.map((tag) => tag.textContent).sort(), ["1", "2"]);
});

test("reference prices near the pane edges keep their lines and clear the edge labels", () => {
  // Bars from 100 to 200 are shown with 3.5% of their span on each side.
  const shown = {min: 96.5, max: 203.5};
  const y = (p) => (shown.max - p) / (shown.max - shown.min) * 200;
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["202", "210", "97", "90"]}}];
  const data = {tf: "1h", cutoff_t: 5 * HOUR, bars: bars(10).map((b) => ({...b, o: "150", h: "200", l: "100", c: "150"})), items};
  const page = run(data, {height: 220, y});
  const {priceRange} = page.made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 100, maxValue: 200}}));
  assert.deepEqual({...priceRange}, {minValue: shown.min, maxValue: shown.max});
  page.buttons[0].click();
  const ops = paint(page.made);
  for (const price of ["202", "97"]) {
    assert.ok(has(ops, "moveTo", 0, y(Number(price))) && has(ops, "lineTo", 300, y(Number(price))), "line of " + price);
  }
  assert.deepEqual(page.axis.children.map((tag) => [tag.textContent, tag.dataset.edge]),
    [["기준가 210", "↑"], ["기준가 202", undefined], ["기준가 97", undefined], ["기준가 90", "↓"]]);
});

function axisPrices(page) {
  const ops = paint(page.made);
  assert.ok(!ops.some((o) => o.op === "fillText" && o.args[0].includes("기준가")));
  return page.axis.children.map((tag) => {
    const top = parseFloat(tag.style.top);
    return {name: tag.textContent, edge: tag.dataset.edge, top, bottom: top + tag.getBoundingClientRect().height};
  });
}

test("nearby in-range tags keep price order and a free row on the axis", () => {
  const prices = ["180", "180.5", "130", "130.5"];
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices}}];
  const page = run({tf: "1h", bars: bars(10), items}, {height: 220});
  page.buttons[0].click();
  const labels = Object.fromEntries(axisPrices(page).map(({name, top}) => [name, top]));
  assert.deepEqual(labels, {"기준가 180.5": 31.5, "기준가 180": 46.5, "기준가 130.5": 131.5, "기준가 130": 146.5});
});

test("eight reference prices at an edge all stay inside the 287px phone chart", () => {
  const height = 287;
  const above = Array.from({length: 8}, (_, i) => String(158500000 + i * 1000000));
  const below = Array.from({length: 8}, (_, i) => String(i + 1));
  const near = (n, from) => Array.from({length: n}, (_, i) => String(from + i));
  for (const [name, prices] of Object.entries({
    above, below, "four and four": [...near(4, 300), ...near(4, 1)], "five and three": [...near(5, 300), ...near(3, 1)],
  })) {
    for (const cutoff of [{}, {cutoff_t: 5 * HOUR}]) {
      const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices}}];
      const page = run({tf: "1h", bars: bars(10), items, ...cutoff}, {height, width: 242});
      page.buttons[0].click();
      const labels = axisPrices(page);
      assert.equal(labels.length, 8, name);
      for (const [i, box] of labels.entries()) {
        assert.ok(box.top >= 0 && box.bottom <= height - 20, box.name);
        if (i) assert.ok(box.top >= labels[i - 1].bottom, name);
      }
      assert.deepEqual(labels.map((l) => l.name.replace("기준가 ", "").replaceAll(",", "")).sort(), [...prices].sort(), name);
    }
  }
});

// The phone's tag sizes on a 100 px axis (the fake holder is 360 px wide): a
// typed price fills the row, a number fits beside a reference tag only.
const phoneTag = (tag) => (tag.className.includes("evidence") ? {height: 15, width: 15}
  : tag.className.includes("reference") ? {height: 11, width: 70} : {height: 15, width: 98});

// axisBoxes are the axis tags as boxes: price tags stand at the right with any
// edge arrow 12 px further left, numbers at the left.
const axisBoxes = (page) => page.axis.children.map((tag) => {
  const {height, width} = tag.getBoundingClientRect();
  const top = parseFloat(tag.style.top);
  const number = tag.className.includes("evidence");
  const reach = width + (tag.dataset.edge ? 12 : 0);
  return {name: tag.textContent, left: number ? 0 : 100 - reach, right: number ? width : 100, top, bottom: top + height};
});

function assertApart(boxes, height) {
  for (const [i, box] of boxes.entries()) {
    assert.ok(box.top >= 0 && box.bottom <= height, `${box.name} leaves the pane: ${box.top}..${box.bottom}`);
    for (const other of boxes.slice(i + 1)) assert.ok(!covers(box, other), box.name + " covers " + other.name);
  }
}

test("on a 92px axis the typed prices and the number stay readable and reference tags give way", () => {
  const prices = ["199", "192", "184", "176", "168", "164", "158", "155"];
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices}}];
  const spots = [{n: 1, item: 1, shape: "line", kind: "level", t: 4 * HOUR, price: "160"}];
  const page = run({tf: "1h", bars: bars(10), items, spots}, {height: 112, width: 260, tagSize: phoneTag});
  page.root.quizLivePlan = {entry: "180", stop: "170", tp1: "188", tp2: "196"};
  page.buttons[0].click();
  const ops = paint(page.made);
  const boxes = axisBoxes(page);
  assertApart(boxes, 92);
  // Two 11 px rows are left under the typed prices, beside the number. They go
  // to the two prices nearest the pane's middle.
  assert.deepEqual(boxes.map((box) => box.name),
    ["2차 196", "1차 188", "기준가 184", "진입 180", "기준가 176", "손절 170", "1"]);
  for (const price of prices) assert.ok(has(ops, "moveTo", 0, 400 - 2 * Number(price)), "line of " + price);
});

// packedPage draws focus prices on a 92px axis with the phone's tag sizes.
function packedPage(prices, {spots, plan, tagSize = phoneTag} = {}) {
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices}}];
  const page = run({tf: "1h", bars: bars(10), items, spots}, {height: 112, width: 260, tagSize});
  if (plan) page.root.quizLivePlan = plan;
  page.buttons[0].click();
  paint(page.made);
  return page;
}

const EIGHT = ["197", "192", "187", "177", "172", "167", "162", "157"];
const placed = (page) => page.axis.children.map((tag) => [tag.textContent.replace("기준가 ", "R "), parseFloat(tag.style.top)]);

test("eight reference tags that fit a 92px axis are all drawn, in price order", () => {
  const boxes = axisBoxes(packedPage(EIGHT));
  assert.deepEqual(boxes.map((box) => box.name), EIGHT.map((price) => "기준가 " + price));
  assertApart(boxes, 92);
  for (const [i, box] of boxes.entries()) if (i) assert.ok(box.top >= boxes[i - 1].bottom, box.name);
});

test("four typed and two reference tags that fit are all drawn though no free row was left", () => {
  // Typed tags at their own prices leave gaps of at most 8.5px.
  const plan = {entry: "180.5", stop: "169", tp1: "192", tp2: "158"};
  const boxes = axisBoxes(packedPage(["186", "163.5"], {plan}));
  assert.deepEqual(boxes.map((box) => box.name),
    ["1차 192", "기준가 186", "진입 180.5", "손절 169", "기준가 163.5", "2차 158"]);
  assertApart(boxes, 92);
});

test("tags that do not fit together are placed with the reference tags giving way, as before", () => {
  const spots = [{n: 1, item: 1, shape: "line", kind: "level", t: 4 * HOUR, price: "160"}];
  const plan = {entry: "180", stop: "170", tp1: "188", tp2: "196"};
  const page = packedPage(["199", "192", "184", "176", "168", "164", "158", "155"], {spots, plan});
  // c015587's rows for this input.
  assert.deepEqual(placed(page), [["2차 196", 0.5], ["1차 188", 16.5], ["R 184", 78.5], ["진입 180", 32.5],
    ["R 176", 67.5], ["손절 170", 52.5], ["1", 73]]);
});

test("a number with no row among all the tags stays, and reference tags give way", () => {
  // The tags sum to 88px of 92, and no number fits beside one of them.
  const tagSize = (tag) => ({...phoneTag(tag), ...(tag.className.includes("reference") ? {width: 90} : {})});
  const spots = [{n: 1, item: 1, shape: "line", kind: "level", t: 4 * HOUR, price: "174"}];
  const page = packedPage(EIGHT, {spots, tagSize});
  const boxes = axisBoxes(page);
  const number = boxes.find((box) => box.name === "1");
  assert.ok(number, "the number is drawn");
  assert.equal(number.top, 45); // at its price
  assert.ok(boxes.length > 1 && boxes.length < 9, "some reference tags give way: " + boxes.map((box) => box.name));
  assertApart(boxes, 92);
  const first = placed(page);
  page.axis.dataset.layout = ""; // place the same rows again
  paint(page.made);
  assert.deepEqual(placed(page), first);
});

test("reference tags are kept inside the range first, then nearest the middle, then the higher price", () => {
  // Prices 100..200 are inside the 200 px pane and 150 is at its middle.
  const all = ["20", "250", "80", "140", "150", "210", "190", "160"];
  const drawn = (prices, tagSize, height) => {
    const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices}}];
    const page = run({tf: "1h", bars: bars(10), items}, {height: height + 20, tagSize});
    page.buttons[0].click();
    const tags = () => {
      paint(page.made);
      return page.axis.children.map((tag) => tag.textContent.replace("기준가 ", "") + "@" + tag.style.top);
    };
    const first = tags();
    page.axis.dataset.layout = ""; // place the same rows again
    assert.deepEqual(tags(), first);
    return first.map((tag) => tag.split("@")[0]);
  };
  // With room for one tag, taking the winner out each time shows the order.
  const order = [];
  for (let left = all; left.length; left = left.filter((price) => price !== order.at(-1))) {
    const kept = drawn(left, () => ({height: 200, width: 20}), 200);
    assert.equal(kept.length, 1, left.join());
    order.push(kept[0]);
  }
  assert.deepEqual(order, ["150", "160", "140", "190", "210", "80", "250", "20"]);
  // And the same input keeps the same several.
  const four = drawn(all, () => ({height: 50, width: 20}), 200);
  assert.deepEqual(drawn(all, () => ({height: 50, width: 20}), 200), four);
});

test("with room for every tag the axis is as it was before reference tags gave way", () => {
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["250", "160", "50"]}}];
  const spots = [
    {n: 1, item: 1, shape: "line", kind: "level", t: 4 * HOUR, price: "115"},
    {n: 2, item: 1, shape: "line", kind: "level", t: 4 * HOUR, price: "160"}, // beside its reference tag
  ];
  // The key's entry and stop are too close for two rows.
  const plans = [{item: 1, from_t: 5 * HOUR, entry: "150", stop: "147", tp1: "170", tp2: "185"}];
  const mine = [{item: 1, entry: "130"}];
  const page = run({tf: "1h", bars: bars(10), cutoff_t: 5 * HOUR, items, spots, plans, mine},
    {height: 220, width: 260, tagSize: (tag) => ({...phoneTag(tag), height: 15})});
  page.buttons[0].click();
  paint(page.made);
  assert.deepEqual(page.axis.children.map((tag) => [tag.textContent, parseFloat(tag.style.top), tag.dataset.edge]), [
    ["기준가 250", 0, "↑"],
    ["2차 185", 22.5, undefined],
    ["1차 170", 52.5, undefined],
    ["기준가 160", 72.5, undefined],
    ["진입 150", 92.5, undefined],
    ["손절 147", 107.5, undefined],
    ["내 진입 130", 132.5, undefined],
    ["기준가 50", 185, "↓"],
    ["2", 73, undefined],
    ["1", 163, undefined],
  ]);
});

test("an edge arrow of a reference tag does not cover a number", () => {
  // Tag and number fit side by side; the arrow is what would reach the number.
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["250"]}}];
  const spots = [{n: 1, item: 1, shape: "line", kind: "level", t: 4 * HOUR, price: "200"}];
  const tagSize = (tag) => ({height: 15, width: tag.className.includes("evidence") ? 15 : 75});
  const page = run({tf: "1h", bars: bars(10), items, spots}, {height: 220, width: 260, tagSize});
  page.buttons[0].click();
  paint(page.made);
  const boxes = axisBoxes(page);
  assert.equal(boxes.length, 2);
  assertApart(boxes, 200);
});

test("a moved evidence label reserves space for its number prefix", () => {
  const candles = bars(8);
  candles[4].l = "75";
  const spots = [
    {n: 1, item: 1, shape: "bar", t: HOUR, label: "abc"},
    {n: 2, item: 1, shape: "bar", t: 3 * HOUR, label: ""},
    {n: 3, item: 1, shape: "bar", t: 4 * HOUR, label: ""},
  ];
  const page = run({tf: "1h", bars: candles, spots, items: [{seq: 1}]});
  page.buttons[0].click();
  const ops = paint(page.made, {measure: (text) => text.length * 11});
  const {numbers, labels} = boxes(ops);
  const moved = labels.find((label) => label.name === "1. abc");
  assert.ok(moved, "label moves to another row and names its number");
  for (const number of numbers) {
    assert.ok(!covers(moved, number), "the prefixed label covers " + number.name);
  }
  for (const op of ["strokeText", "fillText"]) {
    const {args} = ops.find((entry) => entry.op === op && entry.args[0] === moved.name);
    assert.equal(args[3], moved.name.length * 11, op + " must use the reserved width");
  }
});

test("an old priced bar mark remains inside the pane when its price is offscreen", () => {
  for (const price of ["250", "1"]) {
    const spots = [{n: 1, shape: "bar", t: -HOUR, price}];
    const page = run({...revealed, cutoff_t: 0, plans: [], spots});
    const ops = paint(page.made);
    const vertices = ops.filter((op) => ["moveTo", "lineTo"].includes(op.op));
    assert.equal(vertices.length, 3, "one triangle");
    assert.ok(vertices.every(({args: [x, y]}) => x >= 0 && x <= 20 && y >= 0 && y <= 400),
      "the whole triangle is visible at the left edge for price " + price);
    assert.ok(number(ops, 1));
  }
});

test("seven in-range reference tags one pixel apart are all drawn, none over another", () => {
  const prices = ["149", "148.5", "148", "147.5", "147", "146.5", "146"];
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices}}];
  const page = run({tf: "1h", bars: bars(10), cutoff_t: 5 * HOUR, items}, {height: 220});
  page.buttons[0].click();
  const labels = axisPrices(page).sort((a, b) => a.top - b.top);
  assert.deepEqual(labels.map((l) => l.name).sort(), prices.map((price) => "기준가 " + price).sort());
  for (const [i, box] of labels.entries()) {
    assert.ok(box.top >= 0 && box.bottom <= 200, box.name);
    if (i) assert.ok(box.top >= labels[i - 1].bottom, box.name);
  }
});

test("the visible bottom price has no arrow and the pane edge price gets the down arrow", () => {
  const [lo, hi] = [10000, 29900];
  const pad = (hi - lo) * 0.035;
  const [min, max] = [lo - pad, hi + pad];
  const y = (p) => 199 * (max - p) / (max - min);
  assert.equal(y(9303.5), 199);
  assert.equal(y(9196.5), 200);
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["9303.5", "9196.5"]}}];
  const page = run({
    tf: "1h", bars: bars(10).map((b) => ({...b, o: "10000", h: "29900", l: "10000", c: "20000"})), items,
  }, {height: 220, y});
  page.buttons[0].click();
  const ops = paint(page.made);
  assert.deepEqual(page.axis.children.map((tag) => [tag.textContent, tag.dataset.edge]),
    [["기준가 9,303.5", undefined], ["기준가 9,196.5", "↓"]]);
  assert.ok(has(ops, "moveTo", 0, 199) && has(ops, "lineTo", 300, 199), "in-range line");
  assert.ok(has(ops, "moveTo", 0, 199.5) && has(ops, "lineTo", 300, 199.5), "below-range line clamps to 199.5");
});

// marks reads the triangle vertices and number circles from one paint.
function marks(ops) {
  const edges = ops.filter((o) => o.op === "moveTo" || o.op === "lineTo").map((o) => o.args.slice(0, 2));
  const triangles = [];
  for (let i = 0; i < edges.length; i += 3) triangles.push(edges.slice(i, i + 3));
  const circles = ops.filter((o) => o.op === "arc").map((o) => ({x: o.args[0], y: o.args[1], r: o.args[2]}));
  return {triangles, circles};
}

function pointTriangleDistance(x, y, [a, b, c]) {
  const sign = (p, q) => (x - q[0]) * (p[1] - q[1]) - (p[0] - q[0]) * (y - q[1]);
  const [d1, d2, d3] = [sign(a, b), sign(b, c), sign(c, a)];
  if ((d1 >= 0 && d2 >= 0 && d3 >= 0) || (d1 <= 0 && d2 <= 0 && d3 <= 0)) return 0;
  const segment = (p, q) => {
    const dx = q[0] - p[0], dy = q[1] - p[1], len = dx * dx + dy * dy;
    const t = len ? Math.max(0, Math.min(1, ((x - p[0]) * dx + (y - p[1]) * dy) / len)) : 0;
    return Math.hypot(x - (p[0] + t * dx), y - (p[1] + t * dy));
  };
  return Math.min(segment(a, b), segment(b, c), segment(c, a));
}

test("an early anchor's number clears its triangle inside the pane at both sizes", () => {
  for (const barSpacing of [2, 6, 10, 20]) for (const [kind, price, mapped, paneHeight] of [
    ["below", "50", 450, 400], ["above", "250", -50, 400], ["inside", "150", 200, 400], ["beside", "150", 20, 40],
  ]) {
    const name = kind + " at spacing " + barSpacing;
    const spots = [{n: 1, shape: "bar", t: -HOUR, price}];
    const page = run({tf: "1h", bars: bars(10), spots}, {height: paneHeight + 20, barSpacing, y: () => mapped});
    const check = (radius) => {
      const {triangles, circles} = marks(paint(page.made));
      assert.equal(triangles.length, 1, name + " triangle");
      assert.equal(circles.length, 1, name + " circle");
      const [tri] = triangles;
      const [circle] = circles;
      assert.equal(circle.r, radius, name + " radius");
      for (const [x, y] of tri) {
        assert.ok(x >= 0 && x <= 300 && y >= 0 && y <= paneHeight, `${name}: triangle vertex ${x},${y} outside`);
      }
      assert.ok(circle.x - circle.r >= 0 && circle.x + circle.r <= 300 &&
        circle.y - circle.r >= 0 && circle.y + circle.r <= paneHeight,
      `${name}: circle outside ${JSON.stringify(circle)}`);
      const distance = pointTriangleDistance(circle.x, circle.y, tri);
      assert.ok(distance > circle.r, `${name}: circle at ${circle.x},${circle.y} covers triangle (${distance} <= ${circle.r})`);
      return circle;
    };
    const normal = check(9);
    page.cards[0].click();
    check(11);
    page.cards[0].click();
    page.tap(normal.x, normal.y);
    assert.deepEqual(page.pressed(), ["1"], name + " tap selects the number");
    page.tap(normal.x, normal.y);
    assert.deepEqual(page.pressed(), [], name + " second tap clears");
  }
});

test("early anchors at the same price keep their circles apart", () => {
  const spots = [
    {n: 1, shape: "bar", t: -HOUR, price: "150"},
    {n: 2, shape: "bar", t: -HOUR, price: "150"},
  ];
  const page = run({tf: "1h", bars: bars(10), spots}, {height: 420, y: () => 200});
  const apart = (radii) => {
    const {circles} = marks(paint(page.made));
    assert.equal(circles.length, 2);
    assert.deepEqual(circles.map((circle) => circle.r).sort((a, b) => a - b), radii.slice().sort((a, b) => a - b));
    for (const [i, circle] of circles.entries()) {
      assert.ok(circle.x - circle.r >= 0 && circle.x + circle.r <= 300 &&
        circle.y - circle.r >= 0 && circle.y + circle.r <= 400, "circle inside pane");
      for (const other of circles.slice(i + 1)) {
        assert.ok(Math.hypot(circle.x - other.x, circle.y - other.y) >= circle.r + other.r,
          `circles overlap: ${JSON.stringify(circles)}`);
      }
    }
  };
  apart([9, 9]);
  page.cards[0].click();
  apart([9, 11]);
});

// inPane says a circle is wholly inside a pane of this size.
const inPane = ({x, y, r}, width, height) => x - r >= 0 && x + r <= width && y - r >= 0 && y + r <= height;
// marked is a numbered bar mark after the last bar, so its y is its price.
const marked = (n, price) => ({n, shape: "bar", t: 100 * HOUR, price, marked: true});

test("numbers at the right edge stay inside the pane and apart", () => {
  const spots = [marked(1, "100"), marked(2, "120")];
  const page = run({tf: "1h", bars: bars(10), spots}, {x: () => 290, y: (p) => p});
  const check = (radii) => {
    const {circles} = marks(paint(page.made));
    assert.deepEqual(circles.map((circle) => circle.r).sort((a, b) => a - b), radii);
    for (const circle of circles) assert.ok(inPane(circle, 300, 400), "outside: " + JSON.stringify(circles));
    const [a, b] = circles;
    assert.ok(Math.hypot(a.x - b.x, a.y - b.y) >= a.r + b.r, "overlap: " + JSON.stringify(circles));
    return circles;
  };
  const circles = check([9, 9]);
  for (const card of page.cards) {
    card.click();
    check([9, 11]);
    card.click();
  }
  for (const [i, circle] of circles.entries()) {
    page.tap(circle.x, circle.y);
    assert.deepEqual(page.pressed(), [String(i + 1)]);
    page.tap(circle.x, circle.y);
  }
});

test("many numbers on one place stay inside a small pane and answer a tap", () => {
  // No price, so no axis label: every mark sits after the last bar at one height.
  const spots = Array.from({length: 40}, (_, i) => ({n: i + 1, shape: "bar", t: 100 * HOUR}));
  const page = run({tf: "1h", bars: bars(10), spots}, {width: 100, height: 100, x: () => 50, y: (p) => p});
  const check = () => {
    const {circles} = marks(paint(page.made));
    assert.equal(circles.length, 40);
    for (const circle of circles) assert.ok(inPane(circle, 100, 80), "outside: " + JSON.stringify(circle));
  };
  check();
  for (const card of [page.cards[0], page.cards[39]]) {
    card.click();
    check();
    card.click();
  }
  const view = {x: () => 50, y: (p) => p, width: 100, height: 80, half: 5};
  const shapes = page.quiz.shapesOf(spots, bars(10), view);
  for (const s of shapes) assert.equal(page.quiz.spotAt(shapes, s.badge.x, s.badge.y), s.n);
});

test("a number with no room to the right goes left, then above or below", () => {
  const {quiz} = run(revealed);
  const places = (width, spots) => {
    const view = {x: () => 100, y: (p) => p, width, height: 400, half: 5};
    return Array.from(quiz.shapesOf(spots, bars(10), view), (s) => [s.badge.x, s.badge.y]);
  };
  const three = [marked(1, "200"), marked(2, "200"), marked(3, "200")];
  assert.deepEqual(places(110, three), [[100, 214], [78, 214], [56, 214]]);
  // A pane one number wide leaves only the column: the nearest free place,
  // on the number's own side of the bar first.
  assert.deepEqual(places(20, three), [[10, 214], [10, 236], [10, 192]]);
  // No free place at all: the one farthest from the other number.
  const small = {x: () => 26, y: (p) => p, width: 36, height: 36, half: 5};
  const full = quiz.shapesOf([marked(1, "4"), marked(2, "4")], bars(10), small);
  assert.deepEqual(Array.from(full, (s) => [s.badge.x, s.badge.y]), [[26, 18], [10, 10]]);
});

test("an early anchor's number that must move does not cover its triangle", () => {
  const {quiz} = run(revealed);
  const view = {x: () => 11, y: () => 200, width: 100, height: 230, half: 1};
  // Four numbers fill the row under the early anchor's mark.
  const row = [1, 2, 3, 4].map((n) => ({n, shape: "bar", t: 0}));
  const early = quiz.shapesOf([...row, {n: 5, shape: "bar", t: -HOUR, price: "100"}], bars(10), view)[4];
  const {x, y, badge} = early;
  const distance = pointTriangleDistance(badge.x, badge.y, [[x, y - 7], [x + 7, y + 7], [x - 7, y + 7]]);
  assert.ok(distance > 11 && badge.x >= 10 && badge.x <= 90 && badge.y >= 10 && badge.y <= 220,
    `number at ${badge.x},${badge.y}, mark at ${x},${y}`);
});

test("a selected early anchor clears the tip and uses its drawn centre for taps", () => {
  const pane = {width: 56, height: 60, half: 1, y: (p) => p};
  const x = (t) => [11, 34, 35][t / HOUR - 10];
  const spots = [
    {...marked(1, "33.125"), t: 10 * HOUR},
    {...marked(2, "33.125"), t: 11 * HOUR},
    {...marked(3, "10"), t: 12 * HOUR},
    {n: 4, shape: "bar", t: -HOUR, price: "28.125"},
  ];
  const data = {tf: "1h", bars: bars(10), spots};
  const page = run(data, {...pane, x, height: 80, barSpacing: 2});
  page.cards[3].click();
  const {triangles, circles} = marks(paint(page.made));
  const tip = triangles.at(-1)[0];
  assert.deepEqual(tip, [7, 21.125]);
  const circle = circles.find((c) => c.r === 11);
  assert.ok(Math.hypot(circle.x - tip[0], circle.y - tip[1]) >= circle.r,
    `circle at ${circle.x},${circle.y} covers tip at ${tip}`);
  const shapes = page.quiz.shapesOf(spots, data.bars, {...pane, x});
  assert.deepEqual([shapes[3].badge.x, shapes[3].badge.y], [circle.x, circle.y]);
  page.tap(circle.x, circle.y);
  assert.deepEqual(page.pressed(), []);
});

test("a later number keeps its free natural place before an overlapping number moves", () => {
  const natural = [290, 290, 250];
  const spots = natural.map((_, i) => ({...marked(i + 1, "10"), t: (10 + i) * HOUR}));
  const x = (t) => natural[t / HOUR - 10];
  const {quiz} = run(revealed);
  const [first, second, third] = quiz.shapesOf(spots, bars(10), {x, y: (p) => p, width: 300, height: 20, half: 1})
    .map((shape) => shape.badge);
  assert.equal(first.x, 290);
  assert.equal(third.x, 250);
  for (const other of [first, third]) {
    assert.ok(Math.hypot(second.x - other.x, second.y - other.y) >= 22);
  }
});

test("numbers that cover no other stay where they were", () => {
  const {quiz} = run(revealed);
  const view = {x: (t) => t / HOUR * 40 + 20, y: (p) => 400 - 2 * p, width: 300, height: 400, half: 5};
  const shapes = quiz.shapesOf([
    {n: 1, shape: "zone", t: 0, price: "95", high: "105", marked: true},
    {n: 2, shape: "line", t: 0, price: "40", marked: true},
    {n: 3, shape: "bar", t: 2 * HOUR, price: "109", marked: true},
    {n: 4, shape: "bar", t: 4 * HOUR},
    {n: 5, shape: "bar", t: 7 * HOUR},
    {n: 6, shape: "bar", t: -HOUR, price: "150"},
  ], bars(10), view);
  assert.deepEqual(Array.from(shapes, (s) => [s.badge.x, s.badge.y]),
    [[24, 200], [24, 320], [100, 158], [180, 242], [290, 242], [11, 119]]);
});

test("ordinary numbers in non-overlapping layouts keep their base places", () => {
  const {quiz} = run(revealed);
  const spots = [
    {n: 1, shape: "zone", t: 0, price: "95", high: "105", marked: true},
    {n: 2, shape: "line", t: 0, price: "40", marked: true},
    {n: 3, shape: "bar", t: 2 * HOUR, price: "109", marked: true},
    {n: 4, shape: "bar", t: 4 * HOUR},
  ];
  for (const [width, height, offset, expected] of [
    [300, 400, 20, [[24, 200], [24, 320], [100, 158], [180, 242]]],
    [180, 240, 0, [[10, 200], [10, 230], [80, 158], [160, 230]]],
    [150, 400, 30, [[34, 200], [34, 320], [110, 158], [140, 242]]],
  ]) {
    const view = {x: (t) => t / HOUR * 40 + offset, y: (p) => 400 - 2 * p, width, height, half: 5};
    assert.deepEqual(Array.from(quiz.shapesOf(spots, bars(10), view), (s) => [s.badge.x, s.badge.y]), expected);
  }
});

// The page arrives before its chart (hk 10243): stored bars first, then fills.

const FILLING = "빠진 봉을 받아 오는 중입니다.";
const FAILED = "차트를 불러오지 못했습니다.";
const FILL_FAILED = "빠진 봉을 받지 못했습니다.";
const RELOAD = "문제의 공개 상태가 바뀌었습니다. 화면을 새로 고치세요.";

// some is a chart whose first n of 40 bars are stored.
const some = (n) => ({tf: "1h", bars: bars(40).map((b, i) => (i < n ? b : {t: b.t, s: "unknown"}))});
const missing = (n, more = {}) => reply(some(n), {missing: true, missing_bars: 40 - n, ...more});

// filling starts a chart with n stored bars and its first fill out.
function filling(n = 10, options = {}) {
  const net = server();
  const page = run(some(n), {net, ...options});
  net.last().answer(missing(n));
  assert.equal(net.last().fill, true);
  return {net, page};
}

// next answers the request that is out and moves to the one after it, and
// returns the seconds it waited, or null when none follows.
function next({net, page}, body) {
  const sent = net.requests.length;
  net.last().answer(body);
  assert.equal(net.requests.length, sent, "a request is sent with no pause");
  const wait = page.clock.wait();
  if (wait == null) return null;
  page.clock.advance(wait - 1);
  assert.equal(net.requests.length, sent);
  page.clock.advance(1);
  assert.equal(net.requests.length, sent + 1);
  return wait / 1000;
}

test("the stored chart draws first and a fill redraws it, keeping the view, the item and the picked bar", () => {
  const net = server();
  const items = [{seq: 1, focus: {first: 20 * HOUR, last: 22 * HOUR, prices: ["100"]}}, {seq: 2}];
  // The stored read starts ten hours later than the filled one.
  const stored = {tf: "1h", bars: bars(40).slice(10), items};
  const page = run(stored, {net});
  assert.equal(net.requests.length, 1);
  assert.equal(net.last().url, "/quiz/9/chart?revealed=0");
  assert.equal(page.made.draws, 0);
  net.last().answer(reply(stored, {missing: true, missing_bars: 10}));
  assert.equal(page.made.draws, 1);
  assert.equal(net.last().url, "/quiz/9/chart?revealed=0&fill=1");

  page.buttons[0].click();
  page.made.range = {from: 3, to: 12}; // the reader scrolls
  const picked = [];
  page.root.quizBarAction = (bar) => { picked.push(bar.t); return "이 봉 표시"; };
  page.tap(5 * 20 + 10, 200);
  assert.deepEqual(picked, [15 * HOUR]);
  page.root.quizLivePlan = {entry: "101", stop: "95"};
  const values = page.barValues.textContent;
  const listeners = [...page.bound];

  net.last().answer(reply({tf: "1h", bars: bars(40), items}, {gained: true}));
  assert.equal(page.made.draws, 2);
  assert.equal(page.made.charts, 1);
  // Ten bars came in front: the same times are in view.
  assert.deepEqual({...page.made.range}, {from: 13, to: 22});
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["true", "false"]);
  assert.equal(picked.at(-1), 15 * HOUR);
  assert.equal(page.mark.hidden, false);
  assert.equal(page.barValues.textContent, values);
  const ops = paint(page.made);
  assert.ok(has(ops, "fillRect", 15 * 20), "the picked bar is marked at its new place");
  for (const tag of ["진입 101", "손절 95"]) assert.ok(page.axis.children.some((t) => t.textContent === tag), tag);
  assert.deepEqual(page.bound, listeners, "a redraw binds a listener");
  assert.equal(new Set(page.bound).size, page.bound.length, "a listener is bound twice: " + page.bound);
  assert.ok(page.bound.includes("holder pointerup") && page.bound.includes("item 1 click"));
});

test("a focus in slots still empty is in view, before and after the fill (hk 11287)", () => {
  const net = server();
  const items = [{seq: 1, focus: {first: 190 * HOUR, last: 195 * HOUR, prices: []}}];
  // The stored read has prices for the first 40 slots only.
  const stored = {tf: "1h", bars: bars(200).map((b) => (b.t < 40 * HOUR ? b : {t: b.t, s: "unknown"})), items};
  const page = run(stored, {net});
  page.buttons[0].click();
  net.last().answer(reply(stored, {missing: true, missing_bars: 160}));
  assert.deepEqual({...page.made.range}, {from: 188, to: 197});

  net.last().answer(reply({tf: "1h", bars: bars(200), items}, {gained: true}));
  assert.equal(page.made.draws, 2);
  assert.deepEqual({...page.made.range}, {from: 188, to: 197});
});

test("an item picked before the chart arrives is in view when it does", () => {
  const net = server();
  const data = {tf: "1h", bars: bars(200), items: [{seq: 1, focus: {first: 20 * HOUR, last: 22 * HOUR, prices: []}}]};
  const page = run(data, {net});
  const focused = [];
  page.root.onQuizFocus = (seq) => focused.push(seq);
  page.buttons[0].click();
  page.tap(100, 100);
  assert.equal(page.made.charts, 0);
  assert.equal(page.buttons[0].pressed, "true");
  assert.deepEqual(focused, [1]);
  net.last().answer(reply(data));
  assert.deepEqual({...page.made.range}, {from: 18, to: 24});
});

test("fills that gain go on past three, five seconds apart and one at a time", () => {
  const fill = filling(10);
  for (let n = 11; n <= 18; n++) {
    fill.page.clock.advance(600000); // nothing follows a request that is out
    assert.equal(fill.net.requests.length, n - 9);
    // Some say gained, some only draw more bars.
    assert.equal(next(fill, missing(n, {gained: n % 2 === 0, wait: true})), 5);
  }
  assert.equal(fill.net.most(), 1);
  assert.equal(fill.page.made.draws, 9);
});

test("no gain with more to wait for backs off to a minute, and a gain starts over", () => {
  const fill = filling(10);
  const same = missing(10, {wait: true});
  assert.deepEqual([same, same, same, same, same].map((body) => next(fill, body)), [10, 20, 40, 60, 60]);
  assert.equal(next(fill, missing(10, {wait: true, gained: true})), 5);
  assert.equal(next(fill, same), 10);
  assert.equal(next(fill, missing(11, {wait: true})), 5);
  assert.equal(next(fill, missing(11, {wait: true})), 10);
});

test("the fill ends when nothing is missing", () => {
  const fill = filling(10);
  assert.equal(next(fill, reply(some(40), {gained: true})), null);
  assert.equal(fill.page.short.hidden, true);
  assert.equal(fill.page.notesArea.hidden, true);
  assert.equal(fill.page.loading.hidden, true);
});

test("the fill ends on two answers in a row with no gain and nothing to wait for", () => {
  const fill = filling(10, {isRevealed: true});
  const quiet = missing(10);
  assert.equal(next(fill, quiet), 10);
  assert.equal(next(fill, missing(10, {wait: true})), 20); // not in a row
  assert.equal(next(fill, quiet), 40);
  assert.equal(next(fill, quiet), null);
  assert.equal(fill.page.short.hidden, false);
  assert.equal(fill.page.notesArea.hidden, false);
  assert.equal(fill.page.shortText.textContent, "빠진 봉이 30개 남았습니다.");
  assert.ok(!fill.page.notes().includes(FILLING));

  // The button fills again, on the same page and from the same beginning.
  const sent = fill.net.requests.length;
  fill.page.refill.click();
  assert.equal(fill.net.requests.length, sent + 1);
  assert.equal(fill.net.last().fill, true);
  assert.equal(fill.page.short.hidden, true);
  assert.ok(fill.page.notes().includes(FILLING));
  assert.equal(next(fill, quiet), 10);
  assert.equal(next(fill, quiet), null);
  assert.equal(fill.page.made.charts, 1);
});

test("the fill ends on ten answers in a row with no gain", () => {
  const fill = filling(10);
  const same = missing(10, {wait: true});
  for (let i = 0; i < 9; i++) assert.notEqual(next(fill, same), null, `answer ${i + 1}`);
  assert.equal(next(fill, same), null);
  assert.equal(fill.page.short.hidden, false);
  fill.page.refill.click();
  for (let i = 0; i < 9; i++) assert.notEqual(next(fill, same), null, `answer ${i + 1} after the button`);
  assert.equal(next(fill, same), null);
});

test("nothing is sent while the tab is hidden", () => {
  const net = server();
  const page = run(some(10), {net, hidden: true});
  page.clock.advance(600000);
  assert.equal(net.requests.length, 0);
  page.show(true);
  assert.equal(net.requests.length, 1);

  page.show(false);
  net.last().answer(missing(10)); // a fill is due at once
  assert.equal(net.requests.length, 1);
  page.show(true);
  assert.equal(net.requests.length, 2);
  net.last().answer(missing(10, {wait: true}));
  page.show(false);
  page.clock.advance(600000);
  assert.equal(net.requests.length, 2);
  page.show(true);
  assert.equal(net.requests.length, 3);
  page.show(true);
  assert.equal(net.requests.length, 3, "shown again sends nothing twice");
});

test("leaving the page stops the fill, and coming back to it goes on", () => {
  const {net, page} = filling(10);
  net.last().answer(missing(10, {wait: true}));
  page.events.pagehide();
  assert.equal(page.clock.wait(), null);
  page.clock.advance(600000);
  assert.equal(net.requests.length, 2);
  page.events.pageshow();
  assert.equal(net.requests.length, 3);
  // An answer to a request the page left is not taken.
  const left = net.last();
  page.events.pagehide();
  left.answer(missing(20, {gained: true}));
  assert.equal(page.made.draws, 1);
  assert.equal(page.clock.wait(), null);
});

test("an answer with the same bars does not redraw", () => {
  const fill = filling(10, {isRevealed: true});
  next(fill, missing(10, {wait: true, notes: ["앞쪽 참고 봉 일부를 읽지 못했습니다."]}));
  assert.equal(fill.page.made.draws, 1);
  assert.deepEqual(fill.page.notes(), [FILLING, "앞쪽 참고 봉 일부를 읽지 못했습니다."]);
});

test("a worse fill leaves the minimum missing count and its notes intact", () => {
  const net = server();
  const page = run(some(38), {net, isRevealed: true});
  net.last().answer(missing(38, {notes: ["저장 응답"]}));
  const fill = {net, page};
  const worse = missing(35, {notes: ["더 적게 읽은 응답"]});
  assert.equal(next(fill, worse), 10);
  assert.deepEqual(page.notes(), [FILLING, "저장 응답"]);
  assert.equal(next(fill, worse), null);
  assert.deepEqual(page.notes(), ["저장 응답"]);
  assert.equal(page.shortText.textContent, "빠진 봉이 2개 남았습니다.");
  page.refill.click();
  assert.equal(next(fill, missing(38, {wait: true, notes: ["같은 수를 읽은 응답"]})), 10);
  assert.deepEqual(page.notes(), [FILLING, "같은 수를 읽은 응답"]);
  assert.equal(next(fill, missing(39, {wait: true, notes: ["더 많이 읽은 응답"]})), 5);
  assert.deepEqual(page.notes(), [FILLING, "더 많이 읽은 응답"]);
});

test("five 503s stop filling, keep the bars, and let the reader try again", () => {
  const {net, page} = filling();
  const drawn = page.made.data;
  for (const wait of [10000, 20000, 40000, 60000]) {
    net.last().status(503);
    assert.equal(page.clock.wait(), wait);
    page.clock.advance(wait);
  }
  net.last().status(503);
  assert.equal(page.clock.wait(), null);
  page.clock.advance(600000);
  assert.equal(net.requests.filter((request) => request.fill).length, 5);
  assert.equal(page.notesArea.hidden, false);
  assert.equal(page.short.hidden, false);
  assert.equal(page.shortText.textContent, FILL_FAILED);
  assert.equal(page.shortText.hidden, false);
  assert.equal(page.made.data, drawn);
  page.refill.click();
  assert.equal(page.short.hidden, true);
  assert.equal(net.requests.filter((request) => request.fill).length, 6);
  net.last().status(503);
  assert.equal(page.clock.wait(), 10000);
});

test("a usable answer resets the consecutive fill failure count", () => {
  const fill = filling();
  for (let batch = 0; batch < 2; batch++) {
    for (let i = 0; i < 4; i++) {
      fill.net.last().status(503);
      const wait = fill.page.clock.wait();
      assert.notEqual(wait, null);
      fill.page.clock.advance(wait);
    }
    if (batch === 0) assert.equal(next(fill, missing(10, {wait: true})), 60);
  }
  assert.equal(fill.page.short.hidden, true);
  assert.ok(fill.page.notes().includes(FILLING));
});

test("network, JSON, and rate-limit failures count toward the same fill limit", () => {
  const {net, page} = filling();
  for (const fail of [
    (request) => request.fail(),
    (request) => request.nonJSON(),
    (request) => request.status(429),
    (request) => request.answer(null),
  ]) {
    fail(net.last());
    const wait = page.clock.wait();
    assert.notEqual(wait, null);
    page.clock.advance(wait);
  }
  net.last().status(503);
  assert.equal(page.clock.wait(), null);
  assert.equal(page.shortText.textContent, FILL_FAILED);
  assert.equal(page.shortText.hidden, false);
});

test("401, 403, 404 and redirects stop a fill on its first answer", () => {
  for (const end of [401, 403, 404, "redirect"]) {
    const {net, page} = filling();
    if (end === "redirect") net.last().redirect();
    else net.last().status(end);
    assert.equal(page.clock.wait(), null, String(end));
    assert.equal(page.short.hidden, false);
    assert.equal(page.shortText.textContent, FILL_FAILED);
    assert.equal(page.shortText.hidden, false);
  }
});

test("a fill that fails leaves the drawn chart and asks again", () => {
  const {net, page} = filling(10);
  const drawn = page.made.data;
  net.last().fail();
  assert.equal(page.clock.wait(), 10000);
  page.clock.advance(10000);
  net.last().status(503);
  assert.equal(page.clock.wait(), 20000);
  page.clock.advance(20000);
  // Neither an answer with no chart nor one that lost bars takes any away.
  net.last().answer(reply(null, {missing: true, missing_bars: 40, wait: true, notes: ["저장 봉을 읽지 못해 차트가 없습니다."]}));
  page.clock.advance(40000);
  net.last().answer(missing(0, {wait: true}));
  assert.equal(page.made.draws, 1);
  assert.equal(page.made.data, drawn);
  assert.equal(page.loading.hidden, true);
  assert.equal(page.retry.hidden, true);
  assert.equal(page.root.quizChartState, "drawn");
  assert.deepEqual(page.notes(), [FILLING]);
  page.clock.advance(60000);
  net.last().answer(missing(12, {wait: true}));
  assert.equal(page.made.data.filter((b) => b.close).length, 12);
});

test("a first read that fails says so and its button loads again", () => {
  const net = server();
  const page = run(some(10), {net});
  assert.equal(page.root.quizChartState, "waiting");
  net.last().fail();
  assert.equal(page.loading.textContent, FAILED);
  assert.equal(page.loading.hidden, false);
  assert.equal(page.retry.hidden, false);
  assert.equal(page.root.quizChartState, "none");
  assert.equal(page.clock.wait(), null);
  page.retry.click();
  assert.equal(net.requests.length, 2);
  assert.equal(net.last().fill, false);
  assert.equal(page.loading.textContent, "차트를 불러오는 중입니다.");
  assert.equal(page.retry.hidden, true);
  net.last().answer(reply(some(40)));
  assert.equal(page.made.draws, 1);
  assert.equal(page.loading.hidden, true);
  assert.equal(page.root.quizChartState, "drawn");
});

test("with no chart the area shows the reason and a button", () => {
  const reason = "저장 봉 조회가 설정되지 않아 차트가 없습니다.";
  const net = server();
  const page = run(some(0), {net});
  net.last().answer(reply(null, {notes: [reason]}));
  assert.equal(page.loading.textContent, reason);
  assert.equal(page.retry.hidden, false);
  assert.equal(page.notesArea.hidden, true);
  assert.equal(page.root.quizChartState, "none");
  assert.equal(page.clock.wait(), null);

  // With bars missing it is filled for first, and the reason shows at the end.
  const empty = reply(null, {missing: true, missing_bars: 40, notes: ["이 구간의 저장 봉이 없어 차트가 없습니다."]});
  page.retry.click();
  net.last().answer(empty);
  assert.equal(page.loading.textContent, FILLING);
  assert.equal(page.retry.hidden, true);
  assert.equal(page.root.quizChartState, "waiting");
  net.last().answer(empty);
  page.clock.advance(10000);
  net.last().answer(empty);
  assert.equal(page.loading.textContent, "이 구간의 저장 봉이 없어 차트가 없습니다.");
  assert.equal(page.retry.hidden, false);
  assert.equal(page.shortText.hidden, true);
  assert.equal(page.short.hidden, false);
  assert.equal(page.root.quizChartState, "none");
});

test("a page drawn for another state asks for a reload and draws nothing", () => {
  const net = server();
  const page = run(some(10), {net});
  net.last().status(409);
  assert.equal(page.loading.textContent, RELOAD);
  assert.equal(page.retry.hidden, true);
  assert.equal(page.made.charts, 0);
  assert.equal(page.clock.wait(), null);

  const fill = filling(10);
  fill.net.last().status(409);
  assert.equal(fill.page.made.draws, 1);
  assert.deepEqual(fill.page.notes(), [RELOAD]);
  assert.equal(fill.page.clock.wait(), null);
});

// last is the newest n of the 520 one-hour slots, as a stored read trims them.
const last = (n) => ({tf: "1h", bars: bars(520).slice(520 - n)});

test("a fill brings the whole window into view, though the stored bars could not", () => {
  for (const [slots, stored] of [[520, 10], [40, 10]]) {
    const net = server();
    const page = run(last(stored), {net});
    net.last().answer(reply({tf: "1h", bars: bars(520).slice(520 - stored)}, {missing: true, missing_bars: slots - stored}));
    const before = page.made.range.to - page.made.range.from;
    net.last().answer(reply({tf: "1h", bars: bars(520).slice(520 - slots)}, {gained: true}));
    // As if the chart had been drawn at once, in the same span of time.
    assert.deepEqual({...page.made.range}, {...run({tf: "1h", bars: bars(slots)}).made.range});
    assert.equal(page.made.range.to - page.made.range.from, before);
  }
  // With nothing missing a short chart still fills the pane.
  assert.deepEqual({...run(last(10)).made.range}, {from: -1, to: 12});
});

test("the count of missing bars is not raised by fills that could not read", () => {
  const fill = filling(30, {isRevealed: true});
  const unread = reply(null, {missing: true, missing_bars: 40, wait: true});
  for (let i = 0; i < 9; i++) next(fill, unread);
  assert.equal(next(fill, unread), null);
  assert.equal(fill.page.shortText.textContent, "빠진 봉이 10개 남았습니다.");
});

test("a card tapped while the chart is on its way takes the focus to its item", () => {
  const net = server();
  const data = {...revealed, items: [{seq: 1}, {seq: 2}, {seq: 3}]};
  const page = run(data, {net});
  page.buttons[1].click();
  page.cards[0].click(); // item 1's evidence
  net.last().answer(reply(data));
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["true", "false", "false"]);
  assert.deepEqual(page.pressed(), ["1"]);
  paint(page.made);
  assert.equal(page.axis.children.find((tag) => tag.textContent === "1").style.opacity, undefined);
});

test("a fill that answers before the first view is painted keeps that view", () => {
  const net = server();
  const data = {tf: "1h", bars: bars(520)};
  const page = run(data, {net, deferred: true});
  net.last().answer(reply(last(10), {missing: true, missing_bars: 510}));
  net.last().answer(reply(data, {gained: true}));
  page.frame();
  assert.deepEqual({...page.made.range}, {from: 400, to: 522});
  // Painted, the reader's own scrolling is what a later redraw keeps.
  const more = {tf: "1h", bars: bars(521)};
  page.made.range = {from: 100, to: 200};
  page.retry.click();
  net.last().answer(reply(more));
  page.frame();
  assert.deepEqual({...page.made.range}, {from: 100, to: 200});
});

test("a chartless first reply cannot set the baseline for the first chart", () => {
  const net = server();
  const page = run(some(30), {net});
  net.last().answer(reply(null, {missing: true, missing_bars: 1}));
  next({net, page}, missing(30, {wait: true, has_zone: true, solvable: true}));
  assert.deepEqual(page.notes(), ["지금 풀 수 있습니다. 앞쪽 봉은 더 받는 중입니다."]);
});

test("a chartless fill cannot set the baseline for a better chart", () => {
  const fill = filling(20);
  next(fill, reply(null, {missing: true, missing_bars: 1, wait: true}));
  next(fill, missing(30, {wait: true, has_zone: true, solvable: true}));
  assert.deepEqual(fill.page.notes(), ["지금 풀 수 있습니다. 앞쪽 봉은 더 받는 중입니다."]);
});

test("failed refreshes judge the solvable note from the bars kept on the chart", () => {
  for (const [solvable, filled, ended] of [
    [true, "지금 풀 수 있습니다. 앞쪽 봉은 더 받는 중입니다.", "지금 풀 수 있습니다. 앞쪽 봉 일부는 없습니다."],
    [false, "문제에 필요한 봉을 받는 중입니다. 잠시 뒤에 풀어 주세요.", "저장 응답"],
  ]) {
    const net = server();
    const page = run(some(30), {net});
    net.last().answer(missing(30, {has_zone: true, solvable, notes: ["저장 응답"]}));
    // Each refresh could not read a range, so it has fewer bars and solves nothing.
    const unread = missing(10, {has_zone: true, solvable: false, notes: ["저장 응답"]});
    const fill = {net, page};
    assert.equal(next(fill, unread), 10);
    assert.deepEqual(page.notes(), [filled]);
    assert.equal(next(fill, unread), null);
    assert.equal(page.shortText.textContent, ended);
    assert.equal(page.made.data.filter((b) => b.open != null).length, 30, "the drawn bars stay");
    // And however many more there are.
    page.refill.click();
    assert.equal(next(fill, unread), 10);
    assert.deepEqual(page.notes(), [filled]);
  }
});

test("a focus range keeps two context bars and clips at the cutoff", () => {
  const items = [{seq: 1, focus: {first: 6 * HOUR, last: 8 * HOUR}}];
  const page = run({tf: "1h", bars: bars(10), items});
  page.buttons[0].click();
  assert.deepEqual({...page.made.range}, {from: 4, to: 9});
});

const LAYERS_URL = "/quiz/9/layers?revealed=0";
const CHIPS = [["structure", "구조"], ["neckline", "넥라인"], ["ob", "오더 블록"], ["confirm", "확인선"]];
const UNREAD = "기준을 읽지 못했습니다. 칩을 다시 누르면 새로 요청합니다.";

// lists is an answer of GET /quiz/{id}/layers. On the fake chart its structure
// line is at y 200 from x 50, the neckline at 220 from 60, the box 140 to 160
// from 80 and the confirm line at 100.
const lists = (more = {}, reason = "") => ({reason, layers: {
  structure: [{label: "직전 고점", price: "100", t: 2 * HOUR}],
  neckline: [{label: "넥라인", price: "90", t: 3 * HOUR}],
  ob: [{label: "오더 블록", side: "bull", top: "130", bottom: "120", t: 4 * HOUR}],
  confirm: [{label: "확인선", price: "150"}],
  ...more,
}});
const none = (reason) => lists({structure: [], neckline: [], ob: [], confirm: []}, reason);
const plain = {tf: "1h", bars: bars(10)};

// layered is a drawn chart with the chips, and the layers' server.
function layered(data = plain, more = {}) {
  const layers = server();
  return {layers, page: run(data, {layers, ...more})};
}
// drawn turns every chip on and answers with body.
function drawn(body, data, more) {
  const test = layered(data, more);
  test.page.press(...CHIPS.map(([name]) => name));
  test.layers.last().answer(body);
  return test;
}

// strokes is every stroked line and box: colour, dash and where.
function strokes(ops) {
  let dash = "";
  let from;
  let to;
  const out = [];
  for (const o of ops) {
    if (o.op === "setLineDash") dash = [...o.args[0]].join(" ");
    if (o.op === "moveTo") from = o.args;
    if (o.op === "lineTo") to = o.args;
    if (o.op === "stroke") out.push([o.strokeStyle, dash, ...from, ...to].join());
    if (o.op === "strokeRect") out.push([o.strokeStyle, dash, "box", ...o.args].join());
  }
  return out;
}
// tags is each tag's white ground with the text written on it.
const tags = (ops) => ops.flatMap((o, i) => {
  if (o.op !== "fillRect" || o.fillStyle !== "#fff") return [];
  const text = ops[i + 1];
  const [left, top, width, height] = o.args;
  return [{left, top, width, height, text: text.args[0], color: text.fillStyle, font: text.font}];
});
const apart = (all) => all.every((a, i) => all.slice(i + 1).every((b) =>
  a.left + a.width <= b.left || b.left + b.width <= a.left || a.top + a.height <= b.top || b.top + b.height <= a.top));

const STRUCTURE = "#4C5866,4 3,50,200,300,200";
const NECKLINE = "#7B4BC4,6 3,60,220,300,220";
const BLOCK = "#7B4BC4,3 2,box,80,140,220,20";
const CONFIRM = "#8A5A00,5 3,0,100,300,100";

test("the layers are asked for once, by the first chip turned on", () => {
  const {layers, page} = layered();
  assert.equal(layers.requests.length, 0, "a request on load");
  page.press("structure", "neckline");
  assert.equal(layers.requests.length, 1);
  assert.equal(layers.last().url, LAYERS_URL);
  assert.deepEqual(page.on(), ["structure", "neckline"]);
  assert.equal(page.layerStatus.textContent, "기준을 계산하는 중입니다.");
  assert.equal(page.layerStatus.hidden, false);
  assert.deepEqual(strokes(paint(page.made)), []);
  // While it runs a chip only changes its state.
  page.press("neckline");
  assert.deepEqual(page.on(), ["structure"]);
  assert.equal(page.layerStatus.textContent, "기준을 계산하는 중입니다.");
  const redraws = page.made.redraws;
  layers.last().answer(lists());
  assert.ok(page.made.redraws > redraws, "the answer asks for no redraw");
  assert.equal(page.layerStatus.hidden, true);
  assert.equal(page.layerStatus.textContent, "");
  assert.deepEqual(strokes(paint(page.made)), [STRUCTURE]);
  for (const [name, line] of [["neckline", NECKLINE], ["ob", BLOCK], ["confirm", CONFIRM]]) {
    page.press(name);
    assert.deepEqual(strokes(paint(page.made)), [STRUCTURE, line], name + " on");
    const before = page.made.redraws;
    page.press(name);
    assert.ok(page.made.redraws > before, name + " off asks for no redraw");
    assert.deepEqual(strokes(paint(page.made)), [STRUCTURE], name + " off");
  }
  page.press("structure");
  assert.deepEqual(paint(page.made).filter((o) => o.op !== "setLineDash"), []);
  page.press("structure");
  assert.deepEqual(strokes(paint(page.made)), [STRUCTURE]);
  assert.equal(layers.requests.length, 1, "a request after the answer");
});

test("an answer without a layer says why, and only some are asked again", () => {
  const shaped = lists();
  const cases = [
    ["unsupported", (r) => r.answer(none("unsupported")), "이 봉 간격이나 종목은 기준을 그리지 않습니다.", true],
    ["missing_bars", (r) => r.answer(none("missing_bars")), "빠진 봉이 있어 기준을 그리지 않았습니다.", false],
    ["unread", (r) => r.answer(none("unread")), UNREAD, false],
    ["no_bars", (r) => r.answer(none("no_bars")), "기준을 계산할 봉이 없습니다.", true],
    ["network error", (r) => r.fail(), UNREAD, false],
    ["503", (r) => r.status(503), UNREAD, false],
    ["409", (r) => r.status(409), UNREAD, false],
    ["redirect", (r) => r.redirect(), UNREAD, false],
    ["not JSON", (r) => r.nonJSON(), UNREAD, false],
    ...Object.entries({
      "empty object": {},
      "null": null,
      "no reason": {layers: shaped.layers},
      "unknown reason": {...shaped, reason: "later"},
      "inherited reason": {...shaped, reason: "toString"},
      "no layers": {reason: ""},
      "a list missing": {reason: "", layers: {...shaped.layers, ob: undefined}},
      "a null list": lists({confirm: null}),
      "a null item": lists({structure: [null]}),
      "no price": lists({structure: [{label: "직전 고점", t: HOUR}]}),
      "no time": lists({neckline: [{label: "넥라인", price: "90"}]}),
      "a word as a price": lists({confirm: [{label: "확인선", price: "none"}]}),
      "a box without a bottom": lists({ob: [{label: "오더 블록", top: "1", t: HOUR}]}),
      "no label": lists({confirm: [{price: "150"}]}),
    }).map(([name, body]) => ["shape: " + name, (r) => r.answer(body), UNREAD, false]),
  ];
  for (const [name, answer, line, gone] of cases) {
    const {layers, page} = layered();
    page.press("structure", "neckline");
    answer(layers.last());
    assert.equal(page.layerStatus.textContent, line, name);
    assert.equal(page.layerStatus.hidden, false, name);
    assert.deepEqual(page.on(), [], name);
    assert.deepEqual(page.chips.map((chip) => chip.disabled), [gone, gone, gone, gone], name);
    assert.deepEqual(strokes(paint(page.made)), [], name);
    page.press("structure");
    assert.equal(layers.requests.length, gone ? 1 : 2, name + ": requests after another press");
    if (gone) {
      assert.deepEqual(page.on(), [], name);
      assert.equal(page.layerStatus.textContent, line, name);
      continue;
    }
    assert.equal(page.layerStatus.textContent, "기준을 계산하는 중입니다.", name);
    layers.last().answer(lists());
    assert.equal(page.layerStatus.hidden, true, name + " then a good answer");
    assert.deepEqual(strokes(paint(page.made)), [STRUCTURE], name);
  }
});

test("chips that are on and have nothing are named in chip order", () => {
  const {layers, page} = layered();
  // Pressed out of chip order.
  page.press("ob", "neckline", "structure");
  layers.last().answer(lists({neckline: [], ob: []}));
  assert.equal(page.layerStatus.textContent, "넥라인, 오더 블록: 지금 그릴 것이 없습니다.");
  assert.deepEqual(page.on(), ["structure", "neckline", "ob"]);
  page.press("ob");
  assert.equal(page.layerStatus.textContent, "넥라인: 지금 그릴 것이 없습니다.");
  page.press("neckline");
  assert.equal(page.layerStatus.hidden, true);
  page.press("neckline");
  assert.equal(page.layerStatus.textContent, "넥라인: 지금 그릴 것이 없습니다.");
  assert.equal(layers.requests.length, 1);
});

test("leaving the page drops the request, and the restored page asks again", () => {
  const {layers, page} = layered();
  page.press("structure");
  page.events.pagehide();
  assert.equal(layers.last().signal.aborted, true);
  assert.deepEqual(page.on(), []);
  assert.equal(page.layerStatus.hidden, true);
  page.events.pageshow();
  layers.last().fail(); // the dropped request ends late
  assert.equal(page.layerStatus.hidden, true);
  page.press("structure");
  assert.equal(layers.requests.length, 2);
  layers.last().answer(lists());
  assert.deepEqual(strokes(paint(page.made)), [STRUCTURE]);
  // An answer that has arrived is kept.
  page.events.pagehide();
  page.events.pageshow();
  assert.deepEqual(page.on(), ["structure"]);
  assert.deepEqual(strokes(paint(page.made)), [STRUCTURE]);
});

test("layer lines start at their bar, the confirm line spans the pane and the box lies between its prices", () => {
  const {page} = drawn(lists());
  const ops = paint(page.made);
  assert.deepEqual(strokes(ops), [STRUCTURE, NECKLINE, BLOCK, CONFIRM]);
  assert.deepEqual(ops.filter((o) => o.op === "stroke" || o.op === "strokeRect").map((o) => o.lineWidth), [1.5, 1, 1, 1]);
  assert.deepEqual(ops.filter((o) => o.op === "arc").map((o) => o.args), [[50, 200, 2.5, 0, 2 * Math.PI]]);
  assert.equal(ops.find((o) => o.op === "fill").fillStyle, "#4C5866");
  assert.deepEqual(rects(ops, "rgba(123,75,196,").map((o) => [o.args.join(), o.fillStyle]),
    [["80,140,220,20", "rgba(123,75,196,0.08)"]]);
  assert.deepEqual(tags(ops).map((t) => [t.text, t.color, t.left, t.top, t.height]), [
    ["직전 고점 100", "#4C5866", 50, 184, 14], ["넥라인", "#7B4BC4", 60, 204, 14],
    ["오더 블록", "#7B4BC4", 80, 140, 14], ["확인선", "#8A5A00", 0, 84, 14],
  ]);
  assert.ok(tags(ops).every((t) => parseFloat(t.font) >= 11), "tag text under 11px");
  assert.equal(page.axis.children.length, 0, "a layer takes an axis label");
});

test("a structure tag formats its price and stands below a line at the top", () => {
  const {page} = drawn(lists({structure: [{label: "직전 고점", price: "50419.29000000", t: 2 * HOUR}]}),
    plain, {y: (p) => p === 50419.29 ? 0 : 400 - 2 * p});
  const [tag] = tags(paint(page.made));
  assert.equal(tag.text, "직전 고점 50,419.29");
  assert.equal(tag.top, 2);
});

test("a line from before the first loaded bar starts at the left edge", () => {
  const early = drawn(lists({
    structure: [{label: "저점", price: "100", t: -5 * HOUR}],
    neckline: [],
    ob: [{label: "오더 블록", top: "130", bottom: "120", t: -HOUR}],
    confirm: [],
  }));
  assert.ok(!paint(early.page.made).some((o) => o.op === "arc"));
  assert.deepEqual(strokes(paint(early.page.made)), ["#4C5866,4 3,0,200,300,200", "#7B4BC4,3 2,box,0,140,300,20"]);
  // Panned past its bar, a line still spans the pane and its tag stays in it.
  const {page} = drawn(lists({neckline: [], ob: [], confirm: []}));
  page.made.offset = -100;
  const ops = paint(page.made);
  assert.ok(!ops.some((o) => o.op === "arc"));
  assert.deepEqual(strokes(ops), ["#4C5866,4 3,-50,200,300,200"]);
  assert.deepEqual(tags(ops).map((t) => t.left), [0]);
  // Panned so that the bar is right of the pane, nothing of it is drawn.
  page.made.offset = 400;
  assert.deepEqual(strokes(paint(page.made)), []);
});

test("a price outside the pane is not drawn and gets no edge arrow", () => {
  const {page} = drawn(lists({
    structure: [{label: "직전 고점", price: "500", t: 2 * HOUR}, {label: "저점", price: "-10", t: 2 * HOUR}],
    neckline: [{label: "넥라인", price: "201", t: 3 * HOUR}],
    ob: [{label: "위", top: "400", bottom: "300", t: HOUR}, {label: "아래", top: "-20", bottom: "-30", t: HOUR}],
    confirm: [{label: "확인선", price: "500"}],
  }));
  const ops = paint(page.made);
  assert.deepEqual(strokes(ops), []);
  assert.deepEqual(ops.filter((o) => o.op === "fillText" || o.op === "fillRect"), []);
  assert.equal(page.axis.children.length, 0);
  // A box with one price in the pane shows that part, with its tag inside.
  const half = drawn(lists({structure: [], neckline: [], ob: [{label: "오더 블록", top: "500", bottom: "120", t: HOUR}], confirm: []}));
  const shown = paint(half.page.made);
  assert.deepEqual(strokes(shown), ["#7B4BC4,3 2,box,20,-600,280,760"]);
  assert.deepEqual(tags(shown).map((t) => t.top), [0]);
});

test("tags never overlap: a later one moves up or down, or is left out", () => {
  const same = (label, n) => Array.from({length: n}, () => ({label, price: "190", t: 2 * HOUR}));
  const crowded = {
    structure: same("직전 고점", 2), neckline: same("넥라인", 2),
    ob: Array.from({length: 3}, () => ({label: "오더 블록", top: "190", bottom: "180", t: 2 * HOUR})),
    confirm: [{label: "확인선", price: "190"}],
  };
  const measure = (text) => text.length * 10;
  const tall = paint(drawn(lists(crowded)).page.made, {measure});
  assert.equal(strokes(tall).length, 8);
  assert.ok(apart(tags(tall)), JSON.stringify(tags(tall)));
  assert.ok(new Set(tags(tall).map((t) => t.top)).size > 1, "no tag moved");
  assert.ok(tags(tall).every((t) => t.top >= 0 && t.top + t.height <= 400 && t.left >= 0 && t.left + t.width <= 300));
  // A pane 50 px high holds few of them; every line is still drawn.
  const low = paint(drawn(lists(crowded), plain, {height: 70}).page.made, {measure});
  assert.equal(strokes(low).length, 8);
  assert.ok(tags(low).length > 0 && tags(low).length < tags(tall).length, String(tags(low).length));
  assert.ok(apart(tags(low)), JSON.stringify(tags(low)));
  assert.ok(tags(low).every((t) => t.top >= 0 && t.top + t.height <= 50), JSON.stringify(tags(low)));
  // At the right edge a tag stays inside the pane.
  const edge = paint(drawn(lists({structure: [{label: "직전 고점", price: "100", t: 9 * HOUR}]})).page.made, {measure: (text) => text.length * 30});
  assert.deepEqual(tags(edge).filter((t) => t.text === "직전 고점 100").map((t) => t.left + t.width), [300]);
});

test("the layers lie under the answer lines, the picked bars and the cutoff", () => {
  const {page} = drawn(lists(), {...plain, cutoff_t: 8 * HOUR});
  page.root.quizLivePlan = {entry: "105"};
  page.root.quizMarks = [{n: 1, item: 1, shape: "bar", t: 6 * HOUR, marked: true}];
  const ops = paint(page.made);
  const colors = ["#4C5866", "#7B4BC4", "#8A5A00"];
  const lastLayer = ops.findLastIndex((o) => colors.includes(o.fillStyle) || colors.includes(o.strokeStyle) && o.op.startsWith("stroke"));
  const at = (find) => {
    const i = ops.findIndex(find);
    assert.ok(i >= 0, "not drawn");
    return i;
  };
  assert.ok(lastLayer < at((o) => o.op === "moveTo" && o.args.join() === "0,190"), "the answer line");
  assert.ok(lastLayer < at((o) => o.op === "fillText" && o.args[0] === "1"), "the picked bar");
  assert.ok(lastLayer < at((o) => o.op === "fillText" && o.args[0] === "문제 시점"), "the cutoff");
});

test("the layers change neither the view, the digits nor a tap", () => {
  const data = {...plain, items: [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["96.5"]}}]};
  const long = "100.123456";
  const {layers, page} = layered(data);
  page.root.quizBarAction = () => "이 봉 표시";
  const state = () => {
    paint(page.made);
    return JSON.stringify({
      range: page.made.range, draws: page.made.draws, charts: page.made.charts,
      minMove: page.made.series.priceFormat.minMove, price: page.made.series.priceFormat.formatter(100.123456),
      scale: page.made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 90, maxValue: 110}})),
      axis: page.axis.children.map((tag) => tag.textContent),
    });
  };
  const tapped = () => {
    page.tap(40, 200); // on the structure line, over the third bar
    const out = JSON.stringify([page.barValues.textContent, page.barInfo.hidden, page.mark.hidden, page.mark.textContent, page.pressed()]);
    page.barValues.textContent = "";
    return out;
  };
  const off = [state(), tapped()];
  page.press(...CHIPS.map(([name]) => name));
  layers.last().answer(lists({
    structure: [{label: "직전 고점", price: long, t: 2 * HOUR}, {label: "저점", price: "1", t: HOUR}],
    confirm: [{label: "확인선", price: "158500000"}],
  }));
  assert.equal(page.on().length, 4);
  assert.deepEqual([state(), tapped()], off);
  page.press(...CHIPS.map(([name]) => name));
  assert.deepEqual([state(), tapped()], off);
});

test("stock daily opens stay adjacent across a weekend and drive every overlay", () => {
  for (const [market, open] of [["kr", "00:00"], ["us", "15:30"]]) {
    const times = [24, 25, 28, 29].map((day) => Date.parse(`2026-12-${day}T${open}:00Z`) / 1000);
    const daily = bars(4).map((b, i) => ({...b, t: times[i]}));
    const monday = times[2];
    const data = {tf: "1d", market, bars: daily, cutoff_t: monday,
      items: [{seq: 1, focus: {first: monday, last: monday}}],
      spots: [{n: 1, item: 1, shape: "bar", t: monday}],
      plans: [{...revealed.plans[0], item: 1, from_t: monday}]};
    const page = run(data);
    const {made} = page;
    assert.deepEqual(Array.from(made.data, (b) => b.time), times);
    assert.equal(made.options.timeScale.tickMarkFormatter(times[0]), "2026-12-24");
    assert.equal(made.options.localization.timeFormatter(times[0]), "2026-12-24");
    const ops = paint(made);
    assert.ok(has(ops, "moveTo", 40, 0) && has(ops, "lineTo", 40, 400), "cutoff");
    assert.equal(rects(ops, RED)[0].args[0], 40, "plan");
    page.buttons[0].click();
    assert.ok(has(paint(made), "fillRect", 40, 0, 20, 400), "Monday focus");
    page.tap(10, 200);
    assert.match(page.barValues.textContent, /^2026-12-24 ·/);
    const net = server();
    run(data, {net});
    net.last().answer(reply(data, {missing: true, missing_bars: 1}));
    assert.equal(net.requests.length, 1);
  }
});
