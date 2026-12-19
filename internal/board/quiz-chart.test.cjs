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

// run starts the quiz chart on data with a fake chart library and page.
function run(data, {phone = false} = {}) {
  const made = {options: null, series: null, range: null, redraws: 0, primitive: null};
  const times = data.bars.map((b) => b.t);
  const timeScale = {
    timeToCoordinate: (t) => (times.includes(t) ? times.indexOf(t) * 20 + 10 : null),
    width: () => 300,
    height: () => 20,
    options: () => ({barSpacing: 20}),
    setVisibleLogicalRange: (r) => { made.range = r; },
  };
  const candles = {
    setData: (d) => { made.data = d; },
    priceToCoordinate: (p) => 400 - 2 * p,
    attachPrimitive: (p) => { made.primitive = p; p.attached({requestUpdate: () => { made.redraws++; }}); },
  };
  const LightweightCharts = {
    createChart: (_, options) => {
      made.options = options;
      return {timeScale: () => timeScale, addCandlestickSeries: (o) => { made.series = o; return candles; }, resize() {}};
    },
  };
  const listeners = {};
  const holder = {
    clientWidth: 360, clientHeight: 420,
    addEventListener: (type, fn) => { listeners[type] = fn; },
    getBoundingClientRect: () => ({left: 0, top: 0}),
  };
  const cards = (data.spots || []).map((s) => ({
    dataset: {spot: String(s.n)}, pressed: "false",
    querySelector: () => ({textContent: s.label ?? "근거 " + s.n}),
    setAttribute(_, value) { this.pressed = value; },
    addEventListener(_, fn) { this.click = fn; },
  }));
  const buttons = (data.items || []).map((item) => ({
    dataset: {item: String(item.seq)}, pressed: "false",
    setAttribute(_, value) { this.pressed = value; },
    addEventListener(_, fn) { this.click = fn; },
  }));
  const list = {selection: false, classList: {toggle: (_, on) => { list.selection = on; }}};
  const root = {
    querySelector: (sel) => ({
      ".quiz-chart-canvas": holder, ".quiz-chart-data": {textContent: JSON.stringify(data)}, ".quiz-cards": list,
    })[sel] ?? null,
    querySelectorAll: (sel) => (sel === ".quiz-card" ? cards : sel === ".quiz-focus-item" ? buttons : []),
  };
  const window = {LightweightCharts, matchMedia: () => ({matches: phone})};
  runInNewContext(script, {
    window,
    document: {readyState: "complete", querySelectorAll: () => [root], addEventListener() {}},
    getComputedStyle: () => ({getPropertyValue: () => ""}),
  });
  const tap = (x, y, to = [x, y], primary = true) => {
    listeners.pointerdown({clientX: x, clientY: y, isPrimary: true});
    if (!primary) listeners.pointerdown({clientX: x + 80, clientY: y, isPrimary: false});
    listeners.pointerup({clientX: to[0], clientY: to[1]});
  };
  const pressed = () => cards.filter((card) => card.pressed === "true").map((card) => card.dataset.spot);
  return {made, cards, buttons, list, listeners, tap, pressed, quiz: window.quizChart};
}

// paint draws the primitive on a recording canvas: each call with the style it
// was made in.
function paint(made) {
  const ops = [];
  const state = {globalAlpha: 1, fillStyle: "", strokeStyle: "", lineWidth: 1};
  const saved = [];
  const ctx = new Proxy(state, {
    get(target, key) {
      if (key in target) return target[key];
      if (key === "save") return () => saved.push({...target});
      if (key === "restore") return () => Object.assign(target, saved.pop());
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
  const ops = paint(run(revealed).made);
  // A zone is a box from its bar to the right edge, between its two prices.
  assert.ok(ops.some((o) => o.op === "strokeRect" && o.args.join() === "40,190,260,20"), "zone box");
  // A line runs from its bar to the right edge at its price.
  assert.ok(has(ops, "moveTo", 80, 216) && has(ops, "lineTo", 300, 216), "line");
  // A wick priced near the high is marked above the bar, with a price dot.
  assert.ok(has(ops, "moveTo", 130, 177), "mark above");
  assert.ok(has(ops, "arc", 130, 182), "price dot");
  // A bar with no price is marked below, without a dot.
  assert.ok(has(ops, "moveTo", 150, 223), "mark below");
  assert.equal(ops.filter((o) => o.op === "arc" && o.args[2] === 3.5).length, 1);
  for (const n of [1, 2, 3, 4]) assert.ok(number(ops, n), "number " + n);
});

test("the plan is red to the stop, green to the targets, lighter to the second, with R", () => {
  const ops = paint(run(revealed).made);
  assert.deepEqual(rects(ops, RED).map((o) => [o.args.join(), o.fillStyle]), [["100,200,200,10", RED + "0.24)"]]);
  assert.deepEqual(rects(ops, GREEN).map((o) => [o.args.join(), o.fillStyle]),
    [["100,180,200,20", GREEN + "0.24)"], ["100,170,200,10", GREEN + "0.11)"]]);
  assert.ok(ops.some((o) => o.op === "fillText" && o.args[0] === "R 2 · 진입"));
});

test("a dashed cutoff line stands before the first bar after the question", () => {
  const ops = paint(run(revealed).made);
  assert.ok(has(ops, "setLineDash") && has(ops, "moveTo", 100, 0) && has(ops, "lineTo", 100, 400));
  assert.ok(ops.some((o) => o.op === "fillText" && o.args[0] === "문제 시점"));
});

test("a tap on a mark highlights its spot, dims the others and a second tap clears", () => {
  const page = run(revealed);
  page.tap(89, 216); // number 2
  assert.deepEqual(page.pressed(), ["2"]);
  assert.equal(page.list.selection, true);
  assert.equal(page.made.redraws, 1);
  let ops = paint(page.made);
  assert.equal(number(ops, 2).globalAlpha, 1);
  for (const n of [1, 3, 4]) assert.equal(number(ops, n).globalAlpha, 0.18);
  assert.equal(rects(ops, RED)[0].globalAlpha, 1, "the plan of the chosen item stays");
  page.tap(89, 216);
  assert.deepEqual(page.pressed(), []);
  assert.equal(page.list.selection, false);
  ops = paint(page.made);
  for (const n of [1, 2, 3, 4]) assert.equal(number(ops, n).globalAlpha, 1);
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
  assert.equal(number(paint(page.made), 1).globalAlpha, 0.18);
  page.cards[0].click();
  assert.deepEqual(page.pressed(), ["1"]);
  page.cards[0].click();
  assert.deepEqual(page.pressed(), []);
});

test("numbers on the same place move apart", () => {
  const {quiz} = run(revealed);
  const view = {x: () => 100, y: () => 200, width: 300, height: 400, half: 5};
  const line = {shape: "line", price: "1", t: 0};
  const shapes = quiz.shapesOf([{n: 1, ...line}, {n: 2, ...line}, {n: 3, ...line}], revealed.bars, view);
  const xs = shapes.map((s) => s.badge.x);
  assert.equal(new Set(xs).size, 3, String(xs));
  assert.ok(Math.abs(xs[1] - xs[0]) >= 18 && Math.abs(xs[2] - xs[1]) >= 18, String(xs));
});

test("a zone older than the first bar spans the chart from the left", () => {
  const {quiz} = run(revealed);
  const view = {x: () => null, y: (p) => 400 - p, width: 300, height: 400, half: 5};
  const [zone, ...rest] = quiz.shapesOf([
    {n: 1, shape: "zone", t: -HOUR, price: "1", high: "2"}, {n: 2, shape: "bar", t: -HOUR},
  ], revealed.bars, view);
  assert.equal(zone.left, -5);
  assert.equal(rest.length, 0);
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

test("spot and plan prices stay on the price scale", () => {
  const {made} = run(revealed);
  const info = made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 100, maxValue: 101}}));
  assert.deepEqual({...info.priceRange}, {minValue: 92, maxValue: 115});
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
  const items = [{seq: 1, focus: {first: 2 * HOUR, last: 4 * HOUR, prices: ["96.5"]}}, {seq: 2}];
  const page = run({tf: "1h", bars: bars(10), items});
  page.buttons[0].click();
  assert.deepEqual({...page.made.range}, {from: 1, to: 5});
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["true", "false"]);
  const ops = paint(page.made);
  assert.ok(has(ops, "fillRect", 40, 0, 60, 400), "time band");
  assert.ok(has(ops, "moveTo", 0, 207) && has(ops, "lineTo", 300, 207), "neutral reference line");
  assert.deepEqual(ops.filter((o) => o.op === "fillText").map((o) => o.args[0]), ["기준가 96.5"]);
  const info = page.made.series.autoscaleInfoProvider(() => ({priceRange: {minValue: 100, maxValue: 101}}));
  assert.equal(info.priceRange.minValue, 96.5);
  page.buttons[1].click();
  assert.deepEqual({...page.made.range}, {from: -1, to: 10});
  assert.deepEqual(page.buttons.map((b) => b.pressed), ["false", "true"]);
  assert.deepEqual(paint(page.made), []);
});

test("after reveal each item shows its zones, levels or bars with their evidence labels", () => {
  const items = [{seq: 1, focus: {first: 3 * HOUR, last: 4 * HOUR}}, {seq: 2}, {seq: 3}];
  const page = run({...revealed, items});
  for (const [index, numbers, mark] of [
    [0, [1], (ops) => has(ops, "strokeRect", 40, 190, 260, 20)],
    [1, [2], (ops) => has(ops, "moveTo", 80, 216) && has(ops, "lineTo", 300, 216)],
    [2, [3, 4], (ops) => has(ops, "moveTo", 130, 177)],
  ]) {
    page.buttons[index].click();
    const ops = paint(page.made);
    assert.ok(mark(ops), "evidence shape for item " + (index + 1));
    assert.deepEqual([1, 2, 3, 4].filter((n) => number(ops, n)), numbers);
    assert.deepEqual(ops.filter((o) => o.op === "fillText" && o.args[0].startsWith("근거")).map((o) => o.args[0]),
      numbers.map((n) => "근거 " + n));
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
    "short labels": [2, 3, 4].map((hour, i) => ({n: i + 1, item: 1, shape: "line", kind: "stop", t: hour * HOUR, price: "92"})),
    "long labels": [2, 7, 12].map((hour, i) => ({n: i + 1, item: 1, shape: "line", kind: "stop", t: hour * HOUR, price: "92",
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
    [{first: 2 * HOUR, last: 3 * HOUR}, 1, 30], // the plan is right of the focus
    [{first: 20 * HOUR, last: 21 * HOUR}, 4, 5], // and left of it
  ]) {
    const page = run({
      tf: "1h", bars: bars(60), cutoff_t: planAt * HOUR, items: [{seq: 1, focus}],
      plans: [{item: 1, from_t: planAt * HOUR, entry: "100", stop: "95", tp1: "110", r: "2", decision: "진입"}],
    });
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
