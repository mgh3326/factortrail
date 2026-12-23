const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {createContext, runInContext} = require("node:vm");

const read = (name) => readFileSync(join(__dirname, "assets", name), "utf8");
const scripts = {chart: read("quiz-chart.js"), answer: read("quiz-answer.js"), whatif: read("quiz-whatif.js")};

const HOUR = 3600;

// matches reads the selectors the scripts use: a tag, .class and [attr="v"].
function matches(el, selector) {
  const [, tag, classes, attrs] = /^([a-z]*)((?:\.[\w-]+)*)((?:\[[^\]]+\])*)$/.exec(selector);
  if (tag && el.tagName !== tag) return false;
  if (classes.split(".").slice(1).some((c) => !el.className.split(" ").includes(c))) return false;
  return [...attrs.matchAll(/\[([\w-]+)(?:="([^"]*)")?\]/g)].every(([, name, value]) => {
    const have = name.startsWith("data-") ? el.dataset[name.slice(5)] : el[name] ?? el.attributes[name];
    return value === undefined ? have !== undefined : have === value;
  });
}

// Element is just enough of a DOM element for the three scripts.
class Element {
  constructor(tagName, props = {}, ...children) {
    Object.assign(this, {tagName, className: "", children: [], attributes: {}, dataset: {}, listeners: {}, style: {},
      hidden: false, disabled: false, textContent: "", value: "", parentElement: null}, props);
    this.append(...children);
  }
  append(...children) {
    for (const child of children) { child.parentElement = this; this.children.push(child); }
  }
  replaceChildren(...children) { this.children = []; this.append(...children); }
  setAttribute(name, value) { this.attributes[name] = value; }
  getAttribute(name) { return this.attributes[name] ?? null; }
  addEventListener(type, fn) { (this.listeners[type] ??= []).push(fn); }
  dispatchEvent(event) {
    const seen = {type: event.type, target: this, preventDefault() {}};
    for (let at = this; at; at = at.parentElement) for (const fn of at.listeners[event.type] ?? []) fn(seen);
  }
  // fire runs the listeners of this element and its ancestors, as bubbling does.
  fire(type) { this.dispatchEvent({type}); }
  all() { return this.children.flatMap((c) => [c, ...c.all()]); }
  querySelectorAll(selector) {
    return this.all().filter((el) => selector.split(",").some((part) => {
      const chain = part.trim().split(" ");
      if (!matches(el, chain.pop())) return false;
      let up = el.parentElement;
      for (let want = chain.pop(); want; want = chain.pop()) {
        while (up && !matches(up, want)) up = up.parentElement;
        if (!up) return false;
      }
      return true;
    }));
  }
  querySelector(selector) { return this.querySelectorAll(selector)[0] ?? null; }
}

const el = (tag, props, ...children) => new Element(tag, props, ...children);

// panelOf is one panel as quiz.html renders it.
function panelOf(seed) {
  const row = (name) => el("div", {className: "quiz-whatif-row", dataset: {price: name}},
    el("label", {}, el("input", {type: "text"})), el("input", {type: "range"}), el("div", {className: "quiz-chips"}));
  return el("div", {className: "quiz-whatif panel", hidden: true, dataset: {item: String(seed.item)}},
    el("div", {className: "quiz-whatif-data", textContent: JSON.stringify(seed)}),
    el("input", {type: "radio", value: "long"}), el("input", {type: "radio", value: "short"}),
    el("p", {className: "quiz-verdict"}),
    el("div", {className: "quiz-rbar"}, el("span", {className: "quiz-rbar-risk"}), el("span", {className: "quiz-rbar-reward"})),
    el("p", {className: "quiz-rbar-text"}), el("p", {className: "quiz-whatif-warning", hidden: true}),
    ...["entry", "stop", "tp1", "tp2"].map(row),
    el("label", {}, el("input", {type: "text", value: "10000", dataset: {account: ""}})),
    el("input", {type: "text", value: "1", dataset: {risk: ""}}),
    el("p", {className: "quiz-size"}),
    el("p", {className: "quiz-size-percentages", hidden: true}),
    el("p", {className: "quiz-size-warning", hidden: true}),
    ...(seed.draft ? [el("button", {type: "button", dataset: {answer: ""}})] : []));
}

// planForm is a plan item's answer form as quiz.html renders it.
function planForm(seq, decision) {
  const text = (name) => el("input", {type: "text", name, value: ""});
  return el("form", {className: "quiz-answer", attributes: {action: "/quiz/9/answer"}, dataset: {kind: "plan", seq: String(seq)}},
    el("input", {type: "hidden", name: "item", value: String(seq)}),
    text("entry"), text("stop"), text("tp1"), text("tp2"),
    el("output", {className: "quiz-r"}),
    el("input", {type: "radio", name: "decision", value: "enter", checked: decision === "enter"}),
    el("p", {className: "quiz-save"}), el("p", {className: "quiz-limit muted", attributes: {role: "status"}, hidden: true}),
    el("button", {type: "button", hidden: true, dataset: {retry: ""}}));
}

const seed = (extra = {}) => ({
  item: 3, symbol: "BINANCE:ETHUSDT", base: "ETH", quote: "USDT", draft: true, from_t: 2 * HOUR, decimals: 2,
  low: "2070", high: "2300", last: "2200.5", entry: "2200.5",
  levels: [
    {p: "2077.23", name: "스윕 꼬리 끝", long: true},
    {p: "2186.51", name: "OB 아래 끝", long: true},
    {p: "2190", name: "OB 박스 하단"},
    {p: "2260", name: "스윙 고점"},
    {p: "2290.4", name: "FVG 구간 고점", short: true},
  ],
  ...extra,
});

// run loads the chart, answer and panel scripts on one page, as the browser
// does with their deferred tags.
function run(seeds, {stored = {}, plans = [], forms = [], throwingStorage = false} = {}) {
  const panels = seeds.map(panelOf);
  const bars = Array.from({length: 14}, (_, i) => ({t: i * HOUR, s: "ok", o: "2200", h: "2300", l: "2070", c: "2200.5"}));
  const holder = el("div", {className: "quiz-chart-canvas", clientWidth: 360, clientHeight: 420,
    getBoundingClientRect: () => ({left: 0, top: 0})});
  const answers = el("section", {className: "quiz-answers"}, ...forms);
  const root = el("section", {className: "quiz-spots"}, holder,
    el("div", {className: "quiz-chart-data", textContent: JSON.stringify({tf: "1h", bars, plans})}), ...panels, answers);
  const page = el("main", {}, root);

  const made = {primitive: null, autoscale: null, redraws: 0};
  const timeScale = {
    timeToCoordinate: (t) => t / HOUR * 20 + 10, width: () => 300, height: () => 20,
    options: () => ({barSpacing: 20}), setVisibleLogicalRange() {},
  };
  const candles = {
    setData() {},
    applyOptions: (o) => { made.autoscale = o.autoscaleInfoProvider; },
    priceToCoordinate: (p) => 2400 - p,
    attachPrimitive: (p) => { made.primitive = p; p.attached({requestUpdate: () => { made.redraws++; }}); },
  };
  const timers = [];
  const posted = [];
  const store = new Map(Object.entries(stored));
  const window = {LightweightCharts: {createChart: () => ({timeScale: () => timeScale, addCandlestickSeries: () => candles, resize() {}})}};
  const context = createContext({
    window,
    document: {
      readyState: "complete", addEventListener() {},
      createElement: (tag) => el(tag),
      querySelector: (sel) => page.querySelector(sel),
      querySelectorAll: (sel) => page.querySelectorAll(sel),
    },
    getComputedStyle: () => ({getPropertyValue: () => ""}),
    localStorage: {
      getItem: (k) => { if (throwingStorage) throw new Error("blocked"); return store.get(k) ?? null; },
      setItem: (k, v) => { if (throwingStorage) throw new Error("blocked"); store.set(k, v); },
    },
    setTimeout: (fn) => { timers.push(fn); return timers.length; },
    clearTimeout: (id) => { if (id) timers[id - 1] = null; },
    URLSearchParams,
    Event: class { constructor(type) { this.type = type; } },
    fetch: (url, options) => {
      const body = new URLSearchParams(options.body.toString());
      posted.push({url, body});
      let json = url === "/quiz/size" ? {text: "수량 문장 " + body.get("entry") + "/" + body.get("account")} : {saved: true, message: "저장됨"};
      if (url === "/quiz/size" && body.get("risk") === "3") {
        Object.assign(json, {exposurePercent: "58.252427%", lossPercent: "3%", riskWarning: "근거가 여러 개 겹칠 때만"});
      }
      if (url === "/quiz/size" && body.get("risk") === "5.1") {
        json = {text: "위험 비율은 5%를 초과할 수 없습니다."};
        return Promise.resolve({ok: false, status: 400, json: () => Promise.resolve(json)});
      }
      return Promise.resolve({ok: true, status: 200, json: () => Promise.resolve(json)});
    },
  });
  for (const name of ["chart", "answer", "whatif"]) runInContext(scripts[name], context);

  // settle runs the pending timers and lets their replies land.
  const settle = async () => {
    for (const fn of timers.splice(0)) fn?.();
    for (let i = 0; i < 10; i++) await null;
  };
  const panel = (i = 0) => {
    const p = panels[i];
    const rowOf = (name) => p.querySelectorAll(".quiz-whatif-row").find((r) => r.dataset.price === name);
    const api = {
      root: p,
      text: (name) => rowOf(name).querySelector('input[type="text"]'),
      slider: (name) => rowOf(name).querySelector('input[type="range"]'),
      chips: (name) => rowOf(name).querySelector(".quiz-chips").children,
      labels: (name) => api.chips(name).map((c) => c.textContent + (c.children.length ? " " + c.children[0].textContent : "")),
      type(name, value) { api.text(name).value = value; api.text(name).fire("input"); },
      slide(name, value) { api.slider(name).value = value; api.slider(name).fire("input"); },
      pick(name, price) { api.chips(name).find((c) => c.dataset.chip === price).fire("click"); },
      side(value) { p.querySelectorAll('input[type="radio"]').find((r) => r.value === value).fire("input"); },
      verdict: () => p.querySelector(".quiz-verdict").textContent,
      warning: () => { const w = p.querySelector(".quiz-whatif-warning"); return w.hidden ? "" : w.textContent; },
      bar: () => [p.querySelector(".quiz-rbar-risk").style.flexGrow, p.querySelector(".quiz-rbar-reward").style.flexGrow].map(Number),
      amounts: () => p.querySelector(".quiz-rbar-text").textContent,
      size: () => p.querySelector(".quiz-size").textContent,
      account: () => p.querySelector("input[data-account]"),
      answer: () => p.querySelector("button[data-answer]"),
    };
    return api;
  };
  // paint draws the chart's own layer on a recording canvas.
  const paint = () => {
    const ops = [];
    const state = {globalAlpha: 1, fillStyle: "", strokeStyle: "", lineWidth: 1};
    const ctx = new Proxy(state, {
      get(target, key) {
        if (key in target) return target[key];
        return (...args) => ops.push({op: key, args, ...target});
      },
    });
    made.primitive.paneViews()[0].renderer().draw({useMediaCoordinateSpace: (draw) => draw({context: ctx})});
    return ops;
  };
  // boxes are the filled rectangles as [top, height] in pane pixels, and the labels.
  const boxes = () => {
    const ops = paint();
    return {
      rects: ops.filter((o) => o.op === "fillRect").map((o) => [o.args[1], o.args[3]].map((n) => Math.round(n * 100) / 100)),
      labels: ops.filter((o) => o.op === "fillText").map((o) => o.args[0]),
    };
  };
  const rules = () => window.quizWhatIfPanel;
  return {panel, made, posted, store, settle, boxes, rules, root};
}

const prices = (entry, stop, tp1, tp2 = "") => ({entry, stop, tp1, tp2});
const sliderRanges = (p) => ["entry", "stop", "tp1", "tp2"].map((name) => {
  const s = p.slider(name);
  return [s.min, s.max, s.step];
});

test("the verdict follows R to the first target: skip below 1.5, ideal from 2 to 3", () => {
  const {judge} = run([seed()]).rules();
  const say = (side, v) => { const j = judge(side, v); return j.r + " " + j.verdict; };
  for (const [tp1, want] of [
    ["114.9", "1.49 건너뛰기"], ["115", "1.5 진입 가능"], ["119.9", "1.99 진입 가능"], ["120", "2 이상적"],
    ["130", "3 이상적"], ["130.1", "3.01 진입 가능 · 목표 확인"],
    // Rounding never shows a figure of another verdict.
    ["114.97", "1.49 건너뛰기"], ["119.99", "1.99 진입 가능"], ["130.01", "3.01 진입 가능 · 목표 확인"],
  ]) {
    assert.equal(say("long", prices("100", "90", tp1)), want, "long " + tp1);
    // The short mirror of the same distances.
    assert.equal(say("short", prices("100", "110", String(Math.round((200 - Number(tp1)) * 100) / 100))), want, "short " + tp1);
  }
  // Exact decimals: in floating point this is 1.4999999999999998.
  assert.equal(say("long", prices("0.3", "0.2", "0.45")), "1.5 진입 가능");
  // The second target has its own R and leaves the verdict to the first.
  const two = judge("long", prices("100", "90", "110", "140"));
  assert.equal(two.verdict + " " + two.r + " " + two.second.r, "건너뛰기 1 4");
  assert.match(judge("long", prices("100", "105", "120")).error, /손절이 진입가 아래/);
  assert.match(judge("short", prices("100", "95", "80")).error, /손절이 진입가 위/);
  assert.match(judge("long", prices("100", "90", "95")).error, /1차 목표는 진입가 위/);
});

test("a stop away from every rule candidate of its side is warned about", () => {
  const {warning} = run([seed()]).rules();
  const s = seed();
  const at = (side, stop, entry = "2200.5") => warning(s, side, {entry, stop});
  assert.equal(at("long", "2077.23"), "");
  assert.equal(at("long", "2,186.510"), "");
  assert.equal(at("long", "2190"), "손절이 기준 자리가 아님", "a box edge is no rule stop");
  assert.equal(at("long", "2100"), "손절이 기준 자리가 아님");
  assert.equal(at("short", "2290.4"), "");
  assert.equal(at("short", "2260"), "손절이 기준 자리가 아님");
  assert.equal(at("long", "2290.4", "2400"), "손절이 기준 자리가 아님", "a short's rule stop is none of a long's");
  assert.equal(at("long", ""), "");
});

test("revealed chips name their level, and only the stop row marks the rule", () => {
  const p = run([seed({draft: false})]).panel();
  assert.deepEqual(p.labels("stop"), ["OB 아래 끝 2,186.51 기준", "스윕 꼬리 끝 2,077.23 기준", "OB 박스 하단 2,190"]);
  assert.deepEqual(p.labels("tp1"), ["스윙 고점 2,260", "FVG 구간 고점 2,290.4"]);
  assert.deepEqual(p.labels("tp2"), p.labels("tp1"));
  assert.ok(p.labels("entry").includes("문제 시점 종가 2,200.5"));
  assert.ok(p.labels("entry").every((label) => !label.includes("기준")));
  // A short turns the stop and target sides over.
  p.side("short");
  assert.deepEqual(p.labels("stop"), ["FVG 구간 고점 2,290.4 기준", "스윙 고점 2,260"]);
  assert.deepEqual(p.labels("tp1"), ["OB 박스 하단 2,190", "OB 아래 끝 2,186.51", "스윕 꼬리 끝 2,077.23"]);
});

test("unrevealed chips show only a price and its bar time", () => {
  const before = seed();
  before.last_at = "4/7 21:00";
  before.levels = before.levels.map((level) => ({...level, at: "4/7 17:00"}));
  const p = run([before]).panel();
  assert.deepEqual(p.labels("stop"), ["2,186.51 · 4/7 17:00 봉", "2,077.23 · 4/7 17:00 봉", "2,190 · 4/7 17:00 봉"]);
  assert.deepEqual(p.labels("tp1"), ["2,260 · 4/7 17:00 봉", "2,290.4 · 4/7 17:00 봉"]);
  assert.deepEqual(p.labels("tp2"), p.labels("tp1"));
  assert.ok(p.labels("entry").includes("2,200.5 · 4/7 21:00 봉"));
  for (const row of ["entry", "stop", "tp1", "tp2"]) {
    assert.ok(p.labels(row).every((label) => /^[\d,.]+ · 4\/7 (17|21):00 봉$/.test(label)));
  }
});

test("a row keeps a few chips, never cutting a rule stop or an evidence spot", () => {
  const levels = Array.from({length: 20}, (_, i) => ({p: String(2190 - i), name: "스윙 저점"}))
    .concat([{p: "2000", name: "스윕 꼬리 끝", long: true}, {p: "1990", name: "근거 2", spot: true}]);
  const p = run([seed({levels, draft: false})]).panel();
  const chips = p.chips("stop").map((c) => c.dataset.chip);
  assert.equal(chips.length, 8);
  assert.equal(chips[0], "2000");
  assert.ok(chips.includes("1990") && chips.includes("2190") && !chips.includes("2171"));
});

test("choosing prices updates R, the bar, the verdict, the warning and the chart box", () => {
  const page = run([seed()]);
  const p = page.panel();
  assert.equal(p.root.hidden, false);
  assert.equal(p.text("entry").value, "2,200.5"); // shown with separators
  assert.equal(p.verdict(), "손절가를 정하세요.");
  assert.deepEqual(page.boxes().rects, []);
  assert.equal(p.answer().disabled, true);

  p.pick("stop", "2186.51");
  p.pick("tp1", "2260");
  // Risk 13.99, reward 59.5.
  assert.equal(p.verdict(), "R 4.25 · 진입 가능 · 목표 확인");
  assert.equal(p.amounts(), "손실 위험 −13.99 / 기대 수익 +59.5 USDT (1 ETH당)");
  const [risk, reward] = p.bar();
  assert.ok(Math.abs(risk - 13.99 / 73.49) < 1e-9 && Math.abs(reward - 59.5 / 73.49) < 1e-9, p.bar().join());
  assert.equal(p.warning(), "");
  assert.equal(p.answer().disabled, false);
  assert.equal(p.chips("stop").find((c) => c.dataset.chip === "2186.51").attributes["aria-pressed"], "true");
  // Red from the entry down to the stop, green up to the target.
  assert.deepEqual(page.boxes().rects, [[199.5, 13.99], [140, 59.5]]);
  assert.ok(page.boxes().labels.includes("R 4.25 · 가정"));
  // The chart rescales to hold the chosen prices.
  p.type("tp2", "2500");
  const range = page.made.autoscale(() => ({priceRange: {minValue: 2100, maxValue: 2200}})).priceRange;
  assert.deepEqual([range.minValue, range.maxValue], [2100, 2500]);
  assert.match(p.verdict(), /· 2차 R 21\.41$/);
  assert.equal(page.boxes().rects.length, 3);

  // A slider moves its price, R and the box at once, off the rule.
  const slider = p.slider("stop");
  assert.ok(Number(slider.min) < 2070 && Number(slider.max) > 2300 && slider.step === "0.01", slider.min + " " + slider.max);
  p.slide("stop", "2150.5");
  assert.equal(p.text("stop").value, "2,150.5");
  assert.equal(p.verdict(), "R 1.19 · 건너뛰기 · 2차 R 5.99");
  assert.equal(p.warning(), "손절이 기준 자리가 아님");
  assert.deepEqual(page.boxes().rects[0], [199.5, 50]);

  // Values that make no position leave no box.
  p.type("stop", "2250");
  assert.match(p.verdict(), /손절이 진입가 아래/);
  assert.deepEqual(page.boxes().rects, []);
  assert.deepEqual(p.bar(), [0, 0]);
});

test("the size comes from the server, for 10,000 or the account remembered on this device", async () => {
  const page = run([seed({stop: "2186.51", tp1: "2260"}), seed({item: 4, stop: "2077.23", tp1: "2290.4"})]);
  const [first, second] = [page.panel(0), page.panel(1)];
  assert.equal(first.account().value, "10000");
  assert.equal(first.size(), "계산 중…");
  await page.settle();
  assert.equal(first.size(), "수량 문장 2200.5/10000");
  assert.deepEqual(Object.fromEntries(page.posted[0].body), {
    symbol: "BINANCE:ETHUSDT", side: "long", entry: "2200.5", stop: "2186.51", target: "2260", account: "10000",
  });
  assert.ok(page.posted.every((c) => c.url === "/quiz/size"), "nothing but the size is asked for");

  first.account().value = "25,000";
  first.account().fire("input");
  assert.equal(second.account().value, "25,000");
  await page.settle();
  assert.equal(second.size(), "수량 문장 2200.5/25000");
  assert.equal(page.store.get("board.quiz-account.USDT"), "25,000");
  assert.equal(run([seed()], {stored: Object.fromEntries(page.store)}).panel().account().value, "25,000");
  // Without storage the panel still works.
  assert.equal(run([seed()], {throwingStorage: true}).panel().account().value, "10000");

  // Without a position nothing is asked.
  const asked = page.posted.length;
  first.type("stop", "");
  await page.settle();
  assert.equal(first.size(), "진입·손절·1차 목표를 정하면 1% 수량을 계산합니다.");
  assert.equal(page.posted.filter((c, i) => i >= asked && c.body.get("stop") === "").length, 0);
});

test("이 값으로 답하기 fills the plan's fields, which save as typed ones do", async () => {
  const form = planForm(3, "enter");
  const page = run([seed()], {forms: [form]});
  const p = page.panel();
  p.pick("stop", "2186.51");
  p.pick("tp1", "2260");
  await page.settle();
  assert.ok(page.posted.every((c) => c.url === "/quiz/size"), "the panel itself saves nothing");

  p.answer().fire("click");
  await page.settle();
  const value = (name) => form.querySelector('input[name="' + name + '"]').value;
  assert.deepEqual(["entry", "stop", "tp1", "tp2"].map(value), ["2200.5", "2186.51", "2260", ""]);
  assert.equal(form.querySelector(".quiz-r").textContent, "4.25");
  const saved = page.posted.filter((c) => c.url === "/quiz/9/answer");
  assert.equal(saved.length, 1);
  assert.deepEqual(Object.fromEntries(saved[0].body), {
    item: "3", entry: "2200.5", stop: "2186.51", tp1: "2260", tp2: "", decision: "enter",
  });
});

test("after the reveal the key's box stays until a value is changed", () => {
  const key = {item: 3, from_t: 5 * HOUR, entry: "2200", stop: "2100", tp1: "2300", r: "1", decision: "진입"};
  const page = run([seed({draft: false, entry: "2200", stop: "2100", tp1: "2300"})], {plans: [key]});
  const p = page.panel();
  assert.equal(p.answer(), null);
  assert.equal(p.verdict(), "R 1 · 건너뛰기");
  assert.ok(page.boxes().labels.includes("R 1 · 진입"));
  p.pick("stop", "2186.51");
  assert.equal(p.verdict(), "R 7.41 · 진입 가능 · 목표 확인");
  const {labels, rects} = page.boxes();
  assert.ok(labels.includes("R 7.41 · 가정") && !labels.includes("R 1 · 진입"), labels.join());
  assert.equal(rects.length, 2);
});

test("a short position is read from the values the panel starts with", () => {
  const p = run([seed({entry: "2200", stop: "2290.4", tp1: "2077.23"})]).panel();
  assert.equal(p.verdict(), "R 1.36 · 건너뛰기");
  assert.equal(p.warning(), "");
});


test("the quiz updates sizing from free risk input and clears the accepted values on refusal", async () => {
  const page = run([seed({stop: "2186.51", tp1: "2260"})]);
  const panel = page.panel();
  const risk = panel.root.querySelector("input[data-risk]");
  const percentages = panel.root.querySelector(".quiz-size-percentages");
  const warning = panel.root.querySelector(".quiz-size-warning");
  await page.settle();

  risk.value = "3";
  risk.fire("input");
  await page.settle();
  assert.equal(page.posted.at(-1).body.get("risk"), "3");
  assert.equal(percentages.hidden, false);
  assert.equal(percentages.textContent,
    "계좌 노출률 (포지션 금액 ÷ 계좌 규모) 58.252427% · 계좌 손실률 (예상 손실 ÷ 계좌 규모) 3%");
  assert.equal(warning.hidden, false);
  assert.equal(warning.textContent, "근거가 여러 개 겹칠 때만");

  risk.value = "5.1";
  risk.fire("input");
  assert.equal(percentages.hidden, true);
  await page.settle();
  assert.equal(panel.size(), "위험 비율은 5%를 초과할 수 없습니다.");
  assert.equal(percentages.textContent, "");
  assert.equal(warning.hidden, true);
});

test("slider input at the maximum holds every slider's range until change", () => {
  const page = run([seed()]);
  const p = page.panel();
  const slider = p.slider("stop");
  for (let i = 0; i < 3; i++) {
    const before = sliderRanges(p);
    slider.value = slider.max;
    slider.fire("input");
    assert.deepEqual(sliderRanges(p), before, "input " + (i + 1));
    assert.equal(Number(p.text("stop").value.replace(/,/g, "")), Number(slider.value), "input " + (i + 1));
  }
  const value = p.text("stop").value;
  slider.fire("change");
  const typed = run([seed()]).panel();
  typed.type("stop", value);
  assert.deepEqual(sliderRanges(p), sliderRanges(typed));
});

test("slider input at the minimum holds every slider's range until change", () => {
  const page = run([seed()]);
  const p = page.panel();
  const slider = p.slider("stop");
  for (let i = 0; i < 3; i++) {
    const before = sliderRanges(p);
    slider.value = slider.min;
    slider.fire("input");
    assert.deepEqual(sliderRanges(p), before, "input " + (i + 1));
    assert.equal(Number(p.text("stop").value.replace(/,/g, "")), Number(slider.value), "input " + (i + 1));
  }
  const value = p.text("stop").value;
  slider.fire("change");
  const typed = run([seed()]).panel();
  typed.type("stop", value);
  assert.deepEqual(sliderRanges(p), sliderRanges(typed));
});

test("an account input keeps the revealed key's box and sizes with the new account", async () => {
  const key = {item: 3, from_t: 5 * HOUR, entry: "2200", stop: "2100", tp1: "2300", r: "1", decision: "진입"};
  const page = run([seed({draft: false, entry: "2200", stop: "2100", tp1: "2300"})], {plans: [key]});
  const p = page.panel();
  assert.ok(page.boxes().labels.includes("R 1 · 진입"));
  p.account().value = "25,000";
  p.account().fire("input");
  await page.settle();
  assert.ok(page.boxes().labels.includes("R 1 · 진입"), page.boxes().labels.join());
  assert.ok(!page.boxes().labels.includes("R 1 · 가정"));
  assert.equal(page.posted.at(-1).body.get("account"), "25000");
  assert.equal(p.size(), "수량 문장 2200/25000");

  p.pick("stop", "2186.51");
  assert.ok(page.boxes().labels.includes("R 7.41 · 가정"));
  p.account().value = "30,000";
  p.account().fire("input");
  await page.settle();
  assert.ok(page.boxes().labels.includes("R 7.41 · 가정"), page.boxes().labels.join());
  assert.ok(!page.boxes().labels.includes("R 1 · 진입"));
  assert.equal(page.posted.at(-1).body.get("account"), "30000");
});

test("an account input keeps an unrevealed panel's box on the chart", async () => {
  const page = run([seed({stop: "2186.51", tp1: "2260"})]);
  const p = page.panel();
  assert.ok(page.boxes().labels.includes("R 4.25 · 가정"));
  p.account().value = "25,000";
  p.account().fire("input");
  await page.settle();
  assert.ok(page.boxes().labels.includes("R 4.25 · 가정"), page.boxes().labels.join());
  assert.equal(page.posted.at(-1).body.get("account"), "25000");
});
