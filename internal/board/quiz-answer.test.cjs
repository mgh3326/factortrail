const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {createContext, runInContext} = require("node:vm");

const chartScript = readFileSync(join(__dirname, "assets/quiz-chart.js"), "utf8");
const answerScript = readFileSync(join(__dirname, "assets/quiz-answer.js"), "utf8");

const HOUR = 3600;
const PICK = "차트에서 봉을 누른 뒤 표시하세요.";

// held is a promise that settles when told and calls back at once, so the chart
// answer is drawn as it is given.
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

// Element is just enough of a DOM element for the two scripts.
class Element {
  constructor(tagName, props = {}, ...children) {
    Object.assign(this, {tagName, className: "", children: [], attributes: {}, dataset: {}, listeners: {},
      hidden: false, textContent: "", value: "", parentElement: null, style: {setProperty() {}}, offsetHeight: 15}, props);
    this.append(...children);
  }
  append(...children) {
    for (const child of children) { child.parentElement = this; this.children.push(child); }
  }
  get classList() { return {add: (name) => { this.className += " " + name; }}; }
  getBoundingClientRect() { return {height: this.offsetHeight, width: 20}; }
  replaceChildren(...children) { this.children = []; this.append(...children); }
  insertBefore(child, before) {
    child.parentElement = this;
    this.children.splice(before ? this.children.indexOf(before) : this.children.length, 0, child);
  }
  dispatchEvent(event) { return this.fire(event.type); }
  remove() {
    const siblings = this.parentElement.children;
    siblings.splice(siblings.indexOf(this), 1);
  }
  setAttribute(name, value) { this.attributes[name] = value; }
  showModal() { this.open = true; }
  close() { this.open = false; this.fire("close"); }
  focus() { this.focused = true; }
  matches(selector) {
    return selector.split(",").some((part) => {
      const chain = part.trim().split(" ");
      if (!matches(this, chain.pop())) return false;
      let up = this.parentElement;
      for (let want = chain.pop(); want; want = chain.pop()) {
        while (up && !matches(up, want)) up = up.parentElement;
        if (!up) return false;
      }
      return true;
    });
  }
  click() { this.fire("click"); }
  getAttribute(name) { return this.attributes[name] ?? null; }
  addEventListener(type, fn) { (this.listeners[type] ??= []).push(fn); }
  // fire runs the listeners of this element and its ancestors, as bubbling does.
  fire(type, extra = {}) {
    const event = {...extra, target: this, prevented: false, preventDefault() { this.prevented = true; }};
    for (let at = this; at; at = at.parentElement) for (const fn of at.listeners[type] ?? []) fn(event);
    return event;
  }
  all() { return this.children.flatMap((c) => [c, ...c.all()]); }
  querySelectorAll(selector) { return this.all().filter((el) => el.matches(selector)); }
  querySelector(selector) { return this.querySelectorAll(selector)[0] ?? null; }
}

const el = (tag, props, ...children) => new Element(tag, props, ...children);

// itemForm is one item's form as quiz.html renders it.
function itemForm(seq, kind, controls, {saved = false} = {}) {
  return el("form", {
    className: "quiz-answer", attributes: {action: "/quiz/9/answer"},
    dataset: {kind, seq: String(seq), ...(saved ? {saved: ""} : {})},
  },
  el("input", {type: "hidden", name: "item", value: String(seq)}),
  ...controls,
  el("p", {className: "quiz-save"}),
  el("p", {className: "quiz-limit muted", role: "status", attributes: {role: "status"}, hidden: true}),
  el("button", {type: "button", hidden: true, dataset: {retry: ""}}));
}

const radio = (name, value, checked = false) => el("input", {type: "radio", name, value, checked});
const text = (name, value = "") => el("input", {type: "text", name, value});

const yesNo = () => itemForm(4, "yes_no", [radio("value", "true"), radio("value", "false")]);
const priceInput = (name, value = "") => el("input", {type: "text", name, value, attributes: {inputmode: "decimal"}});
const plan = () => itemForm(3, "plan", [
  priceInput("entry"), priceInput("stop"), priceInput("tp1"), priceInput("tp2"), el("output", {className: "quiz-r", textContent: "—"}),
  el("output", {className: "quiz-r2"}), el("p", {className: "quiz-plan-warning"}),
  el("div", {className: "quiz-stop-choices"}),
  radio("decision", "enter"), radio("decision", "wait"),
]);
const identify = (concept = "") => itemForm(1, "identify", [
  el("select", {name: "concept", dataset: {value: concept}}, el("option", {value: ""})),
  el("label", {className: "quiz-other", hidden: true}, text("concept_other")),
  el("p", {className: "quiz-pick-note", textContent: PICK}),
  el("ul", {className: "quiz-bars"}),
  el("textarea", {name: "rationale"}),
]);

function pickedRow(i) {
  const t = String(1000 + i);
  return el("li", {dataset: {t}},
    el("input", {type: "hidden", name: "bar", value: t}),
    el("span", {textContent: "bar " + i}),
    el("input", {type: "text", name: "bar_price", value: "", attributes: {"aria-label": "bar " + i + " 가격"}}),
    el("button", {type: "button", dataset: {remove: ""}, textContent: "빼기"}));
}

// savedIdentify is an identify item with 20 picked bars already stored.
const savedIdentify = () => itemForm(1, "identify", [
  el("select", {name: "concept", dataset: {value: "order_block"}}, el("option", {value: ""})),
  el("label", {className: "quiz-other", hidden: true}, text("concept_other")),
  el("p", {className: "quiz-pick-note"}),
  el("ul", {className: "quiz-bars"}, ...Array.from({length: 20}, (_, i) => pickedRow(i))),
  el("textarea", {name: "rationale", value: "이유"}),
], {saved: true});

const bars = Array.from({length: 10}, (_, i) => ({t: i * HOUR, s: i === 7 ? "unknown" : "ok", o: "100", h: "110", l: "90", c: "105"}));

// stepped is the step cells and item slots of quiz.html around the forms: the
// first unanswered item is current.
function stepped(forms, done) {
  const current = Math.max(0, forms.findIndex((f) => !done.includes(Number(f.dataset.seq))));
  const steps = forms.map((f) => el("button", {className: "quiz-step",
    dataset: {step: f.dataset.seq, ...(done.includes(Number(f.dataset.seq)) ? {done: ""} : {})}}));
  const many = forms.length > 6;
  const move = (by) => el("button", {className: "quiz-step-move", dataset: {move: by}});
  const position = el("span", {className: "quiz-step-count"});
  const stepper = el("div", {className: "quiz-stepper", hidden: true, dataset: many ? {many: ""} : {}},
    ...steps, ...(many ? [move("-1"), position, move("1")] : []));
  const slots = forms.map((f, i) => el("div", {className: "quiz-slot",
    dataset: {seq: f.dataset.seq, ...(i === current ? {current: ""} : {})}}, f));
  return {stepper, steps, slots, position, items: el("div", {className: "quiz-items", style: {}}, stepper, ...slots)};
}

// page runs both scripts over the forms. Each post waits for answer(). With
// steps (the answered items) the forms sit behind step cells, as on the page.
// The chart answers at once; chart false answers that there is none, and "held"
// waits for arrive() or lose(). With bottomBar the page has its bottom bar, so it
// keeps the focused control visible: frame() runs what it scheduled and
// scrolled lists what it scrolled into view.
function page(forms, {chart = true, items = [], market, steps = null, width = 390, revealed = false, manualState = false, bottomBar = false, links = false} = {}) {
  const opener = el("button", {type: "submit"});
  const reveal = el("form", {className: "quiz-reveal", attributes: {action: "/quiz/9/reveal"}}, opener);
  const listed = el("span", {});
  const unanswered = el("p", {className: "quiz-sheet-unanswered", hidden: true}, listed);
  const unsaved = el("p", {className: "quiz-sheet-unsaved", hidden: true});
  const readWarning = el("p", {className: "quiz-sheet-read", hidden: true});
  const confirm = el("button", {type: "submit"});
  const cancel = el("button", {type: "button", className: "quiz-sheet-cancel"});
  const dialog = el("dialog", {className: "quiz-sheet", open: false, dataset: {stateUrl: "/quiz/9/state"}}, unanswered, unsaved, readWarning,
    el("form", {className: "quiz-confirm"}, confirm), cancel);
  const count = el("strong", {className: "quiz-count"});
  const stepping = steps && stepped(forms, steps);
  const sheet = el("section", {className: "quiz-answers"}, ...(stepping ? [stepping.items] : forms), count, reveal, dialog);
  const next = links ? el("a", {attributes: {href: "/quiz/10"}}) : null;
  if (next) sheet.append(el("nav", {className: "quiz-set-nav"}, next));
  const assigned = [];
  const scrolled = [];
  const frames = [];
  const frame = () => { for (const fn of frames.splice(0)) fn(); };
  if (bottomBar) {
    sheet.append(el("div", {className: "quiz-bar"}));
    for (const control of sheet.all()) control.scrollIntoView = () => scrolled.push(control);
  }
  const holder = el("div", {className: "quiz-chart-canvas", clientWidth: 360, clientHeight: 420,
    getBoundingClientRect: () => ({left: 0, top: 0})});
  const spots = el("section", {className: "quiz-spots"}, sheet);
  const buttons = items.map((item) => el("button", {className: "quiz-focus-item", dataset: {item: String(item.seq)}}));
  const values = el("p", {className: "quiz-bar-values"});
  const info = el("div", {className: "quiz-bar-info", hidden: true}, values);
  const markButton = el("button", {className: "quiz-mark-bar", hidden: true});
  const axis = el("div", {className: "quiz-axis-labels"});
  if (!revealed) info.append(markButton);
  spots.dataset.chartUrl = "/quiz/9/chart?revealed=" + (revealed ? 1 : 0);
  spots.append(...buttons, holder, info, axis,
    el("p", {className: "quiz-chart-loading"}), el("button", {className: "quiz-chart-retry", hidden: true}),
    el("div", {className: "quiz-chart-short", hidden: true}, el("p", {}), el("button", {className: "quiz-refill"})),
    el("div", {className: "quiz-chart-notes", hidden: true}, el("div", {className: "quiz-chart-note-list"})));
  const document = el("body", {readyState: "complete"}, spots);
  const classes = new Set();
  document.body = {style: {}, classList: {toggle: (name, on) => on ? classes.add(name) : classes.delete(name)}};
  document.documentElement = {style: {setProperty() {}}};
  const folded = () => classes.has("quiz-price-focus");
  document.createElement = (tag) => el(tag);

  const posts = [];
  const reads = [];
  let reloaded = 0;
  const charts = [];
  const answerChart = (request, more = {}) => {
    const body = {revealed, chart: chart === false ? null : {tf: market ? "1d" : "1h", market, bars, items}, notes: [], missing: false,
      missing_bars: 0, wait: false, gained: false, ...more};
    request.settle(true, {status: 200, ok: true, json: () => {
      const parsed = held();
      parsed.settle(true, JSON.parse(JSON.stringify(body)));
      return parsed;
    }});
  };
  const chartFetch = () => {
    const request = held();
    charts.push(request);
    if (chart !== "held") answerChart(request);
    return request;
  };
  const arrive = (more) => answerChart(charts.at(-1), more);
  const lose = () => charts.at(-1).settle(false, new TypeError("offline"));
  const fetch = (url, options) => url.startsWith("/quiz/9/chart") ? chartFetch() : new Promise((resolve, reject) => {
    if (options.method !== "POST" && !manualState) {
      reject(new TypeError("offline"));
      return;
    }
    (options.method === "POST" ? posts : reads).push({
      url, body: options.body, options,
      answer: async (reply, status = 200) => {
        resolve({ok: status < 300, status, json: async () => (reply === null ? JSON.parse("<html>") : reply)});
        await settle();
      },
      fail: async () => { reject(new TypeError("offline")); await settle(); },
    });
  });

  const timers = [];
  // tick runs the timers due within ms, and those they set; every one without it.
  const tick = (ms = Infinity) => {
    for (let at; (at = timers.findIndex((t) => t.ms <= ms)) >= 0;) timers.splice(at, 1)[0].fn();
  };
  const onWindow = {};
  const blur = () => { for (const fn of onWindow.blur ?? []) fn(); };

  let primitive;
  let range;
  const timeScale = {
    timeToCoordinate: (t) => (bars.some((b) => b.t === t) ? (t / HOUR) * 30 + 10 : null),
    width: () => 300, height: () => 20, options: () => ({barSpacing: 30}), setVisibleLogicalRange: (value) => { range = value; },
  };
  const LightweightCharts = {createChart: () => ({
    timeScale: () => timeScale, resize() {}, addLineSeries: () => ({setData() {}}),
    addCandlestickSeries: () => ({
      setData() {}, priceToCoordinate: (p) => 400 - 2 * p,
      attachPrimitive: (p) => { primitive = p; p.attached({requestUpdate() {}}); },
    }),
  })};
  const context = createContext({
    window: {LightweightCharts, matchMedia: (query) => ({matches: query.startsWith("(max-width") ? width < 600 : width >= 1000}),
      location: {reload: () => { reloaded++; }, assign: (href) => assigned.push(href)},
      addEventListener: (type, fn) => { (onWindow[type] ??= []).push(fn); }},
    document, fetch, URLSearchParams,
    setTimeout: (fn, ms = 0) => { const timer = {fn, ms}; timers.push(timer); return timer; },
    requestAnimationFrame: (fn) => frames.push(fn),
    clearTimeout: (timer) => { if (timers.includes(timer)) timers.splice(timers.indexOf(timer), 1); }, Event: class { constructor(type) { this.type = type; } }, getComputedStyle: () => ({getPropertyValue: () => ""}),
  });
  runInContext(chartScript, context);
  if (!revealed) runInContext(answerScript, context);

  const tap = (x, y = 100) => {
    for (const type of ["pointerdown", "pointerup"]) {
      for (const fn of holder.listeners[type]) fn({clientX: x, clientY: y, isPrimary: true});
    }
  };
  // drawn are the numbers the chart writes on the next paint.
  const drawn = () => {
    const written = [];
    const ctx = new Proxy({}, {get: (_, name) => (name === "fillText" ? (s) => written.push(s) : () => {}), set: () => true});
    primitive.paneViews()[0].renderer().draw({useMediaCoordinateSpace: (fn) => fn({context: ctx})});
    return written;
  };
  return {next, assigned, charts, arrive, lose, document, tick, frame, scrolled, blur, posts, reads, reveal, dialog, unanswered, listed, unsaved, readWarning, confirm, cancel, opener, count,
    stepping, tap, drawn, spots, buttons, markButton, info, values, folded, range: () => range, reloaded: () => reloaded,
    labels: () => { drawn(); return axis.children.map((tag) => tag.textContent + (tag.dataset.edge ? " " + tag.dataset.edge : "")); }};

}

const settle = () => new Promise((resolve) => setImmediate(resolve));
// down and up fire what a browser fires when a pointer goes down and lifts.
const pointer = {pointerId: 1, pointerType: "mouse", isPrimary: true};
const down = (on, type = "mouse") => {
  on.fire("pointerdown", {...pointer, pointerType: type, buttons: 1});
  if (type === "mouse") on.fire("mousedown");
};
const up = (on, type = "mouse") => {
  on.fire("pointerup", {...pointer, pointerType: type, buttons: 0});
  if (type === "mouse") on.fire("mouseup");
};
const status = (form) => form.querySelector(".quiz-save");
const retry = (form) => form.querySelector("[data-retry]");
const set = (form, name, value) => {
  const controls = form.querySelectorAll(`input[name="${name}"], select[name="${name}"], textarea[name="${name}"]`);
  let target = controls[0];
  if (target.type === "radio") {
    for (const c of controls) c.checked = c.value === value;
    target = controls.find((c) => c.value === value);
  } else {
    target.value = value;
  }
  target.fire("input");
  target.fire("change");
};
const sent = (post) => Object.fromEntries(new URLSearchParams(post.body));
const ok = {saved: true, message: "저장됨 12:00:00 KST"};

test("a change is posted without leaving the page and the item says so", async () => {
  const form = yesNo();
  const {posts} = page([form]);
  assert.equal(posts.length, 0);
  set(form, "value", "true");
  assert.equal(posts.length, 1);
  assert.equal(posts[0].url, "/quiz/9/answer");
  assert.equal(posts[0].options.method, "POST");
  assert.equal(posts[0].options.headers["Content-Type"], "application/x-www-form-urlencoded");
  assert.deepEqual(sent(posts[0]), {item: "4", value: "true"});
  assert.equal(status(form).textContent, "저장 중…");
  await posts[0].answer(ok);
  assert.equal(status(form).textContent, ok.message);
  assert.equal(status(form).dataset.state, "saved");

  // The same value again is not sent; a new one is.
  set(form, "value", "true");
  assert.equal(posts.length, 1);
  set(form, "value", "false");
  assert.equal(posts.length, 2);
  assert.equal(sent(posts[1]).value, "false");

  assert.ok(form.fire("submit").prevented);
});

test("a failed save is shown and can be sent again", async () => {
  const form = yesNo();
  const {posts} = page([form]);
  set(form, "value", "true");
  await posts[0].answer({saved: false, message: "답을 저장하지 못했습니다."}, 503);
  assert.equal(status(form).textContent, "저장 실패 · 답을 저장하지 못했습니다.");
  assert.equal(retry(form).hidden, false);

  retry(form).fire("click");
  assert.equal(posts[1].body, posts[0].body);
  await posts[1].answer(null, 200); // a login page is not a saved answer
  assert.match(status(form).textContent, /^저장 실패 · HTTP 200/);

  retry(form).fire("click");
  await posts[2].fail();
  assert.match(status(form).textContent, /^저장 실패 · 연결하지 못했습니다/);

  retry(form).fire("click");
  await posts[3].answer(ok);
  assert.equal(retry(form).hidden, true);
  assert.equal(status(form).textContent, ok.message);
});

test("one save runs at a time and the newest answer is sent last", async () => {
  const form = yesNo();
  const {posts} = page([form]);
  set(form, "value", "true");
  set(form, "value", "false");
  set(form, "value", "true");
  set(form, "value", "false");
  assert.equal(posts.length, 1);
  await posts[0].answer(ok);
  assert.equal(posts.length, 2);
  assert.equal(sent(posts[1]).value, "false");
  await posts[1].answer(ok);
  assert.equal(posts.length, 2);
});

test("an unfinished answer is not sent and the plan's R follows the prices", async () => {
  const form = plan();
  const {posts} = page([form]);
  const r = form.querySelector(".quiz-r");
  set(form, "entry", "1,000");
  set(form, "stop", "950");
  assert.equal(r.textContent, "—");
  set(form, "tp1", "1,125");
  assert.equal(r.textContent, "2.5");
  set(form, "stop", "1000");
  assert.equal(r.textContent, "—");
  set(form, "stop", "900");
  assert.equal(r.textContent, "1.25");
  assert.equal(posts.length, 0);
  assert.match(status(form).textContent, /^아직 저장 안 됨 · 결정/);
  set(form, "decision", "wait");
  assert.deepEqual(sent(posts[0]), {item: "3", entry: "1000", stop: "900", tp1: "1125", tp2: "", decision: "wait"});
});

test("a tap reads prices and the button marks or removes without renumbering other bars", async () => {
  const form = identify();
  const {posts, tap, drawn, markButton, info, values} = page([form]);
  const options = form.querySelector('select[name="concept"]').children.map((o) => [o.value, o.textContent]);
  assert.ok(options.some(([v, t]) => v === "order_block" && t === "오더블록"));
  assert.ok(options.some(([v, t]) => v === "stop_loss" && t === "손절 (stop_loss)"));
  assert.deepEqual(options.at(-1), ["other", "기타 (직접 입력)"]);
  const rows = () => form.querySelectorAll(".quiz-bars li");

  tap(102);
  assert.equal(rows().length, 0);
  assert.equal(info.hidden, false);
  assert.match(values.textContent, /01-01 12:00 KST · 시 100 · 고 110 · 저 90 · 종 105/);
  assert.equal(markButton.textContent, "이 봉 표시");
  markButton.click();
  assert.equal(rows().length, 1);
  assert.equal(rows()[0].dataset.t, String(3 * HOUR));
  assert.match(rows()[0].querySelector("span").textContent, /^1번 · 1970-01-01 12:00 KST · 고 110 \/ 저 90$/);
  assert.equal(rows()[0].querySelector('input[name="bar_price"]').getAttribute("aria-label"), "1970-01-01 12:00 KST 가격");
  assert.deepEqual(drawn(), ["1"]);
  assert.equal(posts.length, 0);
  tap(215);
  markButton.click();
  assert.equal(rows()[1].dataset.t, String(6 * HOUR));
  tap(100);
  assert.equal(markButton.textContent, "표시 뺌");
  markButton.click();
  assert.equal(rows().length, 1);
  assert.deepEqual(drawn(), ["2"]);

  set(form, "concept", "order_block");
  set(form, "rationale", "꼬리");
  assert.deepEqual([...new URLSearchParams(posts[0].body)], [
    ["item", "1"], ["concept", "order_block"], ["concept_other", ""],
    ["bar", String(6 * HOUR)], ["bar_price", ""], ["rationale", "꼬리"],
  ]);
  await posts[0].answer(ok);
  set(form, "bar_price", "101.5");
  assert.equal(sent(posts[1]).bar_price, "101.5");
  await posts[1].answer(ok);
  rows()[0].querySelector("[data-remove]").fire("click");
  assert.equal(rows().length, 0);
  assert.equal(new URLSearchParams(posts[2].body).has("bar"), false);
});

test("a reveal still reads a bar while offering no mark action", () => {
  const quiz = page([], {revealed: true});
  quiz.tap(100);
  assert.equal(quiz.info.hidden, false);
  assert.match(quiz.values.textContent, /시 100 · 고 110 · 저 90 · 종 105/);
  assert.equal(quiz.spots.querySelector(".quiz-mark-bar"), null);
});

test("the bar limit message stays out of the save status and clears on the next change", async () => {
  const form = savedIdentify();
  const {posts, tap, markButton, reveal, confirm, unsaved} = page([form]);
  const limit = form.querySelector(".quiz-limit");
  assert.equal(limit.getAttribute("role"), "status");
  assert.equal(limit.hidden, true);
  set(form, "rationale", "이유");
  assert.equal(posts.length, 0);
  assert.equal(status(form).textContent, "저장됨");
  assert.equal(status(form).dataset.state, "saved");

  tap(100); // a 21st bar
  markButton.click();
  assert.equal(form.querySelectorAll(".quiz-bars li").length, 20);
  assert.equal(limit.hidden, false);
  assert.equal(limit.textContent, "봉은 20개까지 고를 수 있습니다");
  assert.equal(posts.length, 0);
  assert.equal(status(form).textContent, "저장됨");
  assert.equal(status(form).dataset.state, "saved");

  // Nothing became unsaved: the sheet does not warn and posts nothing.
  reveal.fire("submit");
  await settle();
  assert.equal(unsaved.hidden, true);
  assert.equal(confirm.disabled, false);
  assert.equal(posts.length, 0);

  // Removing one bar clears the message and saves.
  form.querySelectorAll(".quiz-bars li")[0].querySelector("[data-remove]").fire("click");
  assert.equal(limit.hidden, true);
  assert.equal(limit.textContent, "");
  assert.equal(form.querySelectorAll(".quiz-bars li").length, 19);
  assert.equal(posts.length, 1);
  assert.equal(new URLSearchParams(posts[0].body).getAll("bar").length, 19);
  await posts[0].answer(ok);
  assert.equal(status(form).dataset.state, "saved");
});

test("an input event clears the bar limit message", () => {
  const form = savedIdentify();
  const {posts, tap, markButton} = page([form]);
  const limit = form.querySelector(".quiz-limit");
  tap(100);
  markButton.click();
  assert.equal(limit.hidden, false);
  form.querySelector('input[name="bar_price"]').fire("input");
  assert.equal(limit.hidden, true);
  assert.equal(limit.textContent, "");
  assert.equal(posts.length, 0);
});

test("a stored concept of its own is kept, and no chart means no picking", () => {
  const form = identify("my_idea");
  const {posts} = page([form], {chart: false});
  assert.equal(form.querySelector('select[name="concept"]').value, "other");
  assert.equal(form.querySelector('input[name="concept_other"]').value, "my_idea");
  assert.equal(form.querySelector(".quiz-other").hidden, false);
  assert.match(form.querySelector(".quiz-pick-note").textContent, /차트가 없어/);
  assert.equal(posts.length, 0);
});

test("the reveal sheet waits for the saves and says what is not saved", async () => {
  const answered = yesNo();
  const untouched = plan();
  const clean = page([answered, untouched]);
  set(answered, "value", "true");
  assert.ok(clean.reveal.fire("submit").prevented); // no other page
  assert.equal(clean.dialog.open, true);
  await settle();
  assert.equal(clean.confirm.disabled, true); // the save has not landed
  await clean.posts[0].answer(ok);
  assert.equal(clean.confirm.disabled, false);
  assert.equal(clean.unsaved.hidden, true);
  assert.equal(clean.posts.length, 1); // the untouched item is left alone

  const form = yesNo();
  const failed = page([form]);
  set(form, "value", "true");
  await failed.posts[0].fail();
  failed.reveal.fire("submit");
  await settle();
  await failed.posts[1].fail(); // it is tried once more
  assert.equal(failed.unsaved.hidden, false);
  assert.match(failed.unsaved.textContent, /4번/);
  assert.equal(failed.confirm.disabled, false);
});

test("a set link waits for a queued save, also after an earlier failed one", async () => {
  const form = yesNo();
  const {posts, next, assigned} = page([form], {links: true});
  set(form, "value", "true");
  await posts[0].fail();
  assert.ok(next.fire("click").prevented);
  await settle();
  await posts[1].fail(); // it is tried once more
  assert.deepEqual(assigned, []); // the page stays to show the failure

  retry(form).fire("click");
  await posts[2].answer(ok);
  set(form, "value", "false");
  set(form, "value", "true"); // queued behind the running save
  assert.ok(next.fire("click").prevented);
  assert.ok(next.fire("click").prevented); // a second press starts nothing
  await posts[3].answer(ok);
  assert.deepEqual(assigned, []);
  assert.equal(sent(posts[4]).value, "true");
  await posts[4].answer(ok);
  await settle();
  assert.deepEqual(assigned, ["/quiz/10"]);
});

test("a set link waits for what is changed while it waits", async () => {
  const first = yesNo();
  const second = itemForm(5, "number", [text("value")]);
  const {posts, next, assigned} = page([first, second], {links: true});
  set(first, "value", "true");
  next.fire("click");
  set(second, "value", "1");
  set(second, "value", "2"); // queued behind the second item's running save
  await posts[0].answer(ok);
  assert.deepEqual(assigned, []);
  await posts[1].answer(ok);
  assert.equal(sent(posts[2]).value, "2");
  second.querySelector('input[name="value"]').value = "23"; // still being typed: no change event yet
  await posts[2].answer(ok);
  assert.deepEqual(assigned, []);
  assert.equal(sent(posts[3]).value, "23");
  await posts[3].answer(ok);
  await settle();
  assert.deepEqual(assigned, ["/quiz/10"]);
  assert.equal(posts.length, 4);
});

test("a set link leaves on the second press while the save keeps failing", async () => {
  const form = yesNo();
  const {posts, next, assigned} = page([form], {links: true});
  set(form, "value", "true");
  await posts[0].fail();
  next.fire("click");
  await settle();
  await posts[1].fail();
  assert.deepEqual(assigned, []);
  next.fire("click");
  await settle();
  await posts[2].fail();
  await settle();
  assert.deepEqual(assigned, ["/quiz/10"]);
});

test("a set link stops once for input that is not stored, on its item", async () => {
  const first = yesNo();
  const second = plan();
  const {posts, next, assigned, stepping} = page([first, second], {links: true, steps: []});
  set(second, "entry", "100"); // no decision yet, on the item that is not shown
  assert.ok(next.fire("click").prevented);
  await settle();
  assert.deepEqual(assigned, []);
  assert.equal(stepping.slots[1].hidden, false);
  assert.match(status(second).textContent, /^아직 저장 안 됨/);
  next.fire("click");
  await settle();
  assert.deepEqual(assigned, ["/quiz/10"]);

  set(second, "entry", "101"); // other input is another stop
  next.fire("click");
  await settle();
  assert.equal(assigned.length, 1);
  set(second, "entry", ""); // back to what was loaded: nothing to lose
  next.fire("click");
  await settle();
  assert.equal(assigned.length, 2);
  assert.equal(posts.length, 0);
});

test("a set link leaves an untouched page at once", async () => {
  const {posts, next, assigned} = page([yesNo(), plan()], {links: true});
  next.fire("click");
  await settle();
  assert.deepEqual(assigned, ["/quiz/10"]);
  assert.equal(posts.length, 0);
});

test("an earlier opening of the sheet cannot enable the confirm button over a newer save", async () => {
  const first = yesNo();
  const second = itemForm(8, "number", [text("value")]);
  const {posts, reveal, cancel, confirm, dialog} = page([first, second]);
  set(first, "value", "true");
  reveal.fire("submit"); // waits for the first item's save
  cancel.fire("click");
  set(second, "value", "5");
  reveal.fire("submit"); // waits for both
  assert.equal(dialog.open, true);
  assert.equal(posts.length, 2);
  await posts[0].answer(ok);
  assert.equal(confirm.disabled, true); // the second item's save has not landed
  await posts[1].answer(ok);
  assert.equal(confirm.disabled, false);
});

test("the sheet names the unanswered items and closing it gives the focus back", async () => {
  const forms = [yesNo(), plan()];
  const sheet = page(forms, {steps: []});
  sheet.reveal.fire("submit");
  await settle();
  assert.equal(sheet.unanswered.hidden, false);
  assert.equal(sheet.listed.textContent, "4번, 3번");
  sheet.cancel.fire("click");
  assert.equal(sheet.dialog.open, false);
  assert.equal(sheet.opener.focused, true);

  sheet.opener.focused = false;
  sheet.reveal.fire("submit");
  const escape = {key: "Escape", prevented: false, preventDefault() { this.prevented = true; }};
  for (const fn of sheet.dialog.listeners.keydown) fn(escape);
  assert.equal(escape.prevented, true);
  assert.equal(sheet.dialog.open, false);
  assert.equal(sheet.opener.focused, true);

  const all = page([yesNo()], {steps: [4]});
  all.reveal.fire("submit");
  await settle();
  assert.equal(all.unanswered.hidden, true);
});

test("switching items keeps typed text and moves the chart focus", () => {
  const forms = [identify(), yesNo()];
  const {posts, stepping, buttons} = page(forms, {steps: [], items: [{seq: 1}, {seq: 4}]});
  const [first, second] = stepping.slots;
  assert.equal(stepping.stepper.hidden, false);
  assert.deepEqual([first.hidden, second.hidden], [false, true]);
  forms[0].querySelector('textarea[name="rationale"]').value = "쓰다 만 이유";

  stepping.steps[1].fire("click");
  assert.deepEqual([first.hidden, second.hidden], [true, false]);
  assert.equal(stepping.steps[1].attributes["aria-pressed"], "true");
  assert.equal(buttons[1].attributes["aria-pressed"], "true"); // the chart's focus
  stepping.steps[0].fire("click");
  assert.equal(forms[0].querySelector('textarea[name="rationale"]').value, "쓰다 만 이유");
  assert.equal(posts.length, 0);
});

test("a long question shows five cells around the current item with previous and next", () => {
  const forms = Array.from({length: 20}, (_, i) => itemForm(i + 1, "free", [el("textarea", {name: "text"})]));
  const {stepping} = page(forms, {steps: []});
  const shown = () => stepping.steps.filter((s) => !s.hidden).map((s) => s.dataset.step);
  const [prev, next] = stepping.stepper.querySelectorAll(".quiz-step-move");
  assert.deepEqual(shown(), ["1", "2", "3", "4", "5"]);
  assert.equal(stepping.position.textContent, "1/20");
  assert.equal(prev.disabled, true);
  for (let i = 0; i < 9; i++) next.fire("click");
  assert.deepEqual(shown(), ["8", "9", "10", "11", "12"]);
  assert.equal(stepping.position.textContent, "10/20");
  assert.equal(stepping.slots[9].hidden, false);
  stepping.steps[19].fire("click");
  assert.deepEqual(shown(), ["16", "17", "18", "19", "20"]);
  assert.equal(next.disabled, true);
  prev.fire("click");
  assert.equal(stepping.position.textContent, "19/20");
});

test("a save updates the item's cell, its state line and the count", async () => {
  const state = () => el("span", {className: "quiz-state", textContent: "예·아니요 선택 필요"});
  const forms = [yesNo(), plan()];
  forms[0].append(state());
  const {posts, stepping, count} = page(forms, {steps: []});
  const line = forms[0].querySelector(".quiz-state");
  set(forms[0], "value", "true");
  assert.equal(stepping.steps[0].dataset.done, undefined);
  await posts[0].answer({...ok, answered: true, state: "답함"});
  assert.equal(stepping.steps[0].dataset.done, "");
  assert.equal(line.textContent, "답함");
  assert.equal(line.className, "quiz-state quiz-state-done");
  assert.equal(count.textContent, "2문항 중 1개 답함");

  // Saved is not the same as answered: the server's word is shown.
  set(forms[0], "value", "false");
  await posts[1].answer({...ok, answered: false, state: "진입가 필요"});
  assert.equal(stepping.steps[0].dataset.done, undefined);
  assert.equal(line.textContent, "진입가 필요");
  assert.equal(count.textContent, "2문항 중 0개 답함");

  // A failed save changes nothing.
  set(forms[0], "value", "true");
  await posts[2].answer({saved: false, message: "이미 공개한 문제라 답을 바꿀 수 없습니다."}, 409);
  assert.equal(line.textContent, "진입가 필요");
  assert.equal(status(forms[0]).textContent, "저장 실패 · 이미 공개한 문제라 답을 바꿀 수 없습니다.");
});

test("prices show separators when not typed in and are posted without them", async () => {
  const price = (name, value) => el("input", {type: "text", name, value, attributes: {inputmode: "decimal"}});
  const form = itemForm(3, "plan", [price("entry", "92222.5"), price("stop", ""), price("tp1", ""), price("tp2", ""),
    radio("decision", "wait")]);
  const {posts} = page([form]);
  const entry = form.querySelector('input[name="entry"]');
  const stop = form.querySelector('input[name="stop"]');
  assert.equal(entry.value, "92,222.5");
  entry.fire("focusin");
  assert.equal(entry.value, "92222.5");
  entry.fire("focusout");
  assert.equal(entry.value, "92,222.5");
  stop.value = "91000";
  stop.fire("focusout");
  assert.equal(stop.value, "91,000");
  set(form, "decision", "wait");
  assert.deepEqual(sent(posts[0]), {item: "3", entry: "92222.5", stop: "91000", tp1: "", tp2: "", decision: "wait"});
  // What is not a number is left as typed.
  stop.value = "abc";
  stop.fire("focusout");
  assert.equal(stop.value, "abc");
});

test("a number answer needs a value and is posted with it", async () => {
  const form = itemForm(8, "number", [text("value")]);
  const {posts} = page([form]);
  set(form, "value", "");
  assert.match(status(form).textContent, /^아직 저장 안 됨 · 숫자를 입력하세요/);
  assert.equal(posts.length, 0);
  set(form, "value", "1,005");
  assert.equal(posts.length, 1);
  assert.deepEqual(sent(posts[0]), {item: "8", value: "1,005"});
  await posts[0].answer(ok);
  assert.equal(status(form).dataset.state, "saved");
});

test("opening another item hides the previous item's mark action", () => {
  const form = identify();
  const {tap, markButton, stepping} = page([form, yesNo()], {steps: [], items: [{seq: 1}, {seq: 4}]});
  tap(70);
  markButton.click();
  assert.equal(form.querySelectorAll(".quiz-bars li").length, 1);
  stepping.steps[1].click();
  tap(100);
  assert.equal(markButton.hidden, true);
  assert.equal(form.querySelectorAll(".quiz-bars li").length, 1);
});

test("the initial item applies chart focus with one item or several", () => {
  const focus = {first: 2 * HOUR, last: 4 * HOUR};
  for (const forms of [[plan()], [yesNo(), plan()]]) {
    const quiz = page(forms, {steps: [4], items: forms.map((f) => ({seq: Number(f.dataset.seq), focus}))});
    assert.equal(quiz.buttons.at(-1).attributes["aria-pressed"], "true");
    assert.deepEqual({...quiz.range()}, {from: 0, to: 6});
  }
});

test("typing draws all four prices and the saved stop can fill the plan", () => {
  const other = itemForm(2, "level", [priceInput("price", "95")], {saved: true});
  other.dataset.stop = "";
  const form = plan();
  const quiz = page([other, form], {steps: [2], items: [{seq: 2}, {seq: 3}]});
  for (const [name, value] of [["entry", "100"], ["stop", "90"], ["tp1", "110"], ["tp2", "115"]]) {
    const input = form.querySelector('input[name="' + name + '"]');
    input.value = value;
    input.fire("input");
  }
  assert.equal(quiz.posts.length, 0);
  assert.deepEqual(quiz.labels().sort(), ["1차 110", "2번 손절 95", "2차 115", "손절 90", "진입 100"].sort());
  const input = form.querySelector('input[name="tp2"]');
  input.value = "158,500,000";
  input.fire("input");
  assert.ok(quiz.labels().includes("2차 158,500,000 ↑"));
  const choices = form.querySelector(".quiz-stop-choices");
  assert.equal(choices.children[0].textContent, "2번 값 넣기 · 95");
  choices.children[0].click();
  assert.equal(form.querySelector('input[name="stop"]').value, "95");
  assert.equal(choices.hidden, true);
  assert.ok(quiz.labels().includes("손절 95"));
});

test("price focus folds only at phone widths and stays folded between inputs", () => {
  for (const width of [390, 600, 1440]) {
    const form = plan();
    const quiz = page([form], {width});
    const entry = form.querySelector('input[name="entry"]');
    const stop = form.querySelector('input[name="stop"]');
    entry.fire("focusin");
    assert.equal(quiz.folded(), width < 600);
    entry.fire("focusout", {relatedTarget: stop});
    assert.equal(quiz.folded(), width < 600);
    stop.fire("focusin");
    assert.equal(quiz.folded(), width < 600);
    stop.fire("focusout");
    assert.equal(quiz.folded(), false);
  }
});

test("the sheet waits for fresh stored state and uses the server's missing list", async () => {
  const answer = yesNo();
  const quiz = page([answer, plan()], {steps: [], manualState: true});
  set(answer, "value", "true");
  quiz.reveal.fire("submit");
  await settle();
  assert.equal(quiz.reads.length, 0);
  await quiz.posts[0].answer({...ok, answered: true, state: "답함"});
  assert.equal(quiz.confirm.disabled, true);
  assert.equal(quiz.reads[0].url, "/quiz/9/state");
  assert.equal(quiz.reads[0].options.cache, "no-store");
  await quiz.reads[0].answer({revealed: false, items: [{seq: 3, missing: ""}, {seq: 4, missing: ""}]});
  assert.equal(quiz.unanswered.hidden, true);
  assert.equal(quiz.confirm.disabled, false);
});

test("the sheet reloads an already revealed page and falls back if the state read fails", async () => {
  for (const revealed of [true, false]) {
    const quiz = page([yesNo()], {steps: [], manualState: true});
    quiz.reveal.fire("submit");
    await settle();
    if (revealed) await quiz.reads[0].answer({revealed: true, items: []});
    else await quiz.reads[0].fail();
    assert.equal(quiz.reloaded(), Number(revealed));
    assert.equal(quiz.confirm.disabled, revealed);
    assert.equal(quiz.readWarning.hidden, revealed);
    assert.equal(quiz.listed.textContent, "4번");
  }
});

test("plan rewards match the shared decimal cases", () => {
  const window = {};
  runInContext(answerScript, createContext({window, document: {readyState: "complete", querySelectorAll: () => []}}));
  for (const {name, entry, stop, tp1, tp2, first, second, warning} of JSON.parse(readFileSync(join(__dirname, "testdata/quiz-plan.json")))) {
    assert.deepEqual({...window.quizAnswer.reward(entry, stop, tp1, tp2)}, {first, second, warning}, name);
  }
});

// level is a saved level item whose price another plan can take as its stop.
const level = (seq, price) => {
  const form = itemForm(seq, "level", [priceInput("price", price)], {saved: true});
  form.dataset.stop = "";
  return form;
};

test("a press on a stop choice lands after a focus change and a save, and only changed choices are redrawn", async () => {
  const [first, second, form] = [level(1, "95"), level(2, "90"), plan()];
  const {posts} = page([first, second, form], {steps: [1, 2], items: [{seq: 1}, {seq: 2}, {seq: 3}]});
  const choices = form.querySelector(".quiz-stop-choices");
  const stop = form.querySelector('input[name="stop"]');
  const texts = () => choices.children.map((b) => b.textContent);
  assert.deepEqual(texts(), ["1번 값 넣기 · 95", "2번 값 넣기 · 90"]);

  set(form, "stop", "91");
  set(form, "decision", "wait"); // the plan's own save is in flight
  const [pressed, other] = choices.children;
  // Between press and release the focus leaves the stop and the save lands.
  stop.fire("change");
  stop.fire("focusout", {relatedTarget: pressed});
  await posts[0].answer(ok);
  assert.ok(choices.children[0] === pressed && choices.children[1] === other, "a choice was replaced under the press");
  pressed.click();
  assert.equal(stop.value, "95");

  // The stop now equals item 1's price: that choice goes, the other stays.
  assert.deepEqual(texts(), ["2번 값 넣기 · 90"]);
  assert.ok(choices.children[0] === other);
  set(form, "stop", "91");
  assert.deepEqual(texts(), ["1번 값 넣기 · 95", "2번 값 넣기 · 90"]);
  assert.ok(choices.children[1] === other);

  // Item 2 saves a new price: only its choice is redrawn, with that price.
  const kept = choices.children[0];
  set(second, "price", "89");
  await posts.at(-1).answer(ok);
  assert.deepEqual(texts(), ["1번 값 넣기 · 95", "2번 값 넣기 · 89"]);
  assert.ok(choices.children[0] === kept);
  assert.ok(choices.children[1] !== other);
  choices.children[1].click();
  assert.equal(stop.value, "89");
});

test("on a phone a press on another control keeps the chart folded until it is released", () => {
  const form = plan();
  const quiz = page([form], {width: 390});
  const entry = form.querySelector('input[name="entry"]');
  const decision = form.querySelector('input[name="decision"]');
  entry.fire("focusin");
  assert.equal(quiz.folded(), true);

  // The press: pointer down, then the browser moves the focus.
  down(decision);
  entry.fire("focusout", {relatedTarget: decision});
  decision.fire("focusin");
  assert.equal(quiz.folded(), true, "unfolded under the press");
  decision.fire("pointermove", {...pointer, buttons: 1}); // still held
  quiz.tick();
  assert.equal(quiz.folded(), true);
  up(decision);
  decision.fire("click");
  assert.equal(quiz.folded(), true, "unfolded before the click");
  quiz.document.activeElement = decision;
  quiz.tick();
  assert.equal(quiz.folded(), false);
});

test("moving between price inputs never unfolds the chart, also by a press on a label", () => {
  const form = plan();
  const quiz = page([form], {width: 390});
  const entry = form.querySelector('input[name="entry"]');
  const stop = form.querySelector('input[name="stop"]');
  entry.fire("focusin");
  // A label is not focusable: the focus leaves to nowhere, then the click
  // gives it to the label's input.
  down(form);
  entry.fire("focusout", {relatedTarget: null});
  assert.equal(quiz.folded(), true, "unfolded between two price inputs");
  up(form);
  stop.fire("focusin");
  quiz.document.activeElement = stop;
  quiz.tick();
  assert.equal(quiz.folded(), true);
});

test("leaving a price by keyboard unfolds the chart, and a key during a press leaves it folded", () => {
  const form = plan();
  const quiz = page([form], {width: 390});
  const entry = form.querySelector('input[name="entry"]');
  const decision = form.querySelector('input[name="decision"]');
  const leave = () => {
    entry.fire("focusout", {relatedTarget: decision});
    decision.fire("focusin");
    quiz.document.activeElement = decision;
  };

  entry.fire("focusin");
  entry.fire("keydown", {key: "Tab"});
  leave();
  assert.equal(quiz.folded(), false);

  for (const ending of ["pointerup", "pointercancel"]) {
    entry.fire("focusin");
    down(decision);
    leave();
    decision.fire("keydown", {key: "Shift"});
    decision.fire("click"); // Enter or Space on the focused control
    quiz.tick();
    assert.equal(quiz.folded(), true, "unfolded by a key during a press");
    decision.fire(ending, {...pointer, buttons: 0});
    if (ending === "pointerup") decision.fire("click");
    quiz.tick();
    assert.equal(quiz.folded(), false, ending);
  }
});

test("on a phone the scroll to a focused control waits for the pointer and then runs once", () => {
  for (const [type, ending] of [["mouse", "pointerup"], ["touch", "pointerup"], ["touch", "pointercancel"]]) {
    const form = yesNo();
    const {document, tick, frame, scrolled} = page([form], {bottomBar: true});
    const [first, box] = form.querySelectorAll('input[name="value"]');
    let clicks = 0;
    box.addEventListener("click", () => clicks++);
    const focus = (control) => { document.activeElement = control; control.fire("focusin"); };
    down(box, type);
    // A touch moves the focus after the finger has lifted, then clicks.
    if (type === "touch" && ending === "pointerup") up(box, type);
    focus(first);
    focus(box);
    frame();
    assert.equal(scrolled.length, 0, type + " " + ending + ": scrolled under the pointer");
    if (ending === "pointercancel") box.fire(ending, {...pointer, pointerType: type});
    else {
      if (type === "mouse") up(box, type);
      // A browser clicks only what has not moved from under the pointer.
      if (!scrolled.length) box.fire("click");
      assert.equal(clicks, 1, type + ": the click reaches the control");
    }
    tick();
    frame();
    assert.deepEqual(scrolled, [box], type + " " + ending);
  }
});

test("on a phone a keyboard focus scrolls the control into view at once", () => {
  const form = yesNo();
  const {document, frame, scrolled} = page([form], {bottomBar: true});
  const box = form.querySelector('input[name="value"]');
  document.activeElement = box;
  box.fire("focusin");
  frame();
  assert.deepEqual(scrolled, [box]);
});

test("on a phone a pointer that goes down before the scroll's frame holds it too", () => {
  const form = yesNo();
  const {document, tick, frame, scrolled} = page([form], {bottomBar: true});
  const box = form.querySelector('input[name="value"]');
  document.activeElement = box;
  box.fire("focusin");
  down(box);
  frame();
  assert.equal(scrolled.length, 0);
  up(box);
  box.fire("click");
  tick();
  frame();
  assert.deepEqual(scrolled, [box]);
});

test("a lost pointer ends the press, so the chart cannot stay folded", () => {
  const form = plan();
  const list = el("select", {name: "side"});
  form.append(list);
  const quiz = page([form], {width: 390});
  const entry = form.querySelector('input[name="entry"]');
  const decision = form.querySelector('input[name="decision"]');
  for (const [name, lose] of Object.entries({
    "window blur": () => quiz.blur(),
    "capture lost": () => decision.fire("lostpointercapture", pointer),
    "release lost": () => decision.fire("pointermove", {...pointer, buttons: 0}),
    "menu": () => decision.fire("contextmenu"),
    "list": () => list.fire("change"),
  })) {
    entry.fire("focusin");
    down(decision);
    entry.fire("focusout", {relatedTarget: decision});
    quiz.document.activeElement = decision;
    quiz.tick();
    assert.equal(quiz.folded(), true, "not folded before: " + name);
    lose();
    quiz.tick();
    assert.equal(quiz.folded(), false, name);
  }
});

test("a touch press lasts until its click, or a while after a release that makes none", () => {
  const form = plan();
  const quiz = page([form], {width: 390});
  const entry = form.querySelector('input[name="entry"]');
  const decision = form.querySelector('input[name="decision"]');
  const leave = () => {
    entry.fire("focusout", {relatedTarget: decision});
    quiz.document.activeElement = decision;
  };
  // A tap moves the focus after the finger has lifted, then clicks. Implicit
  // capture is let go in between.
  entry.fire("focusin");
  down(decision, "touch");
  up(decision, "touch");
  decision.fire("lostpointercapture", pointer);
  decision.fire("pointermove", {...pointer, pointerType: "touch", buttons: 0}); // not a lost release
  quiz.tick(0);
  leave();
  assert.equal(quiz.folded(), true, "unfolded before the click");
  decision.fire("click");
  quiz.tick();
  assert.equal(quiz.folded(), false);

  // A long press makes no click.
  entry.fire("focusin");
  down(decision, "touch");
  decision.fire("pointermove", {...pointer, pointerType: "touch", buttons: 0});
  leave();
  up(decision, "touch");
  quiz.tick(0);
  assert.equal(quiz.folded(), true);
  quiz.tick();
  assert.equal(quiz.folded(), false);
});

test("a save that widens an earlier choice waits for the press on a later one", async () => {
  const [first, second, form] = [level(1, "95"), level(2, "90"), plan()];
  const line = el("span", {className: "quiz-state", textContent: "손절가 필요"});
  first.append(line);
  const quiz = page([first, second, form], {steps: [2], items: [{seq: 1}, {seq: 2}, {seq: 3}]});
  quiz.stepping.steps[2].fire("click"); // the plan
  const choices = form.querySelector(".quiz-stop-choices");
  const stop = form.querySelector('input[name="stop"]');
  const texts = () => choices.children.map((b) => b.textContent);
  const [earlier, pressed] = choices.children;

  set(first, "price", "158500000");
  down(pressed);
  await quiz.posts[0].answer({...ok, answered: true, state: "답함"});
  assert.deepEqual(texts(), ["1번 값 넣기 · 95", "2번 값 넣기 · 90"], "a choice moved under the press");
  assert.ok(choices.children[0] === earlier && choices.children[1] === pressed);
  assert.equal(line.textContent, "손절가 필요", "the state line grew under the press");
  assert.equal(status(first).textContent, "저장 중…", "the save line changed under the press");

  up(pressed);
  pressed.click();
  quiz.tick();
  assert.equal(stop.value, "90");
  assert.equal(status(first).textContent, ok.message);
  assert.equal(status(first).dataset.state, "saved");
  assert.equal(line.textContent, "답함");
  assert.equal(quiz.stepping.steps[0].dataset.done, "");
  assert.equal(quiz.count.textContent, "3문항 중 2개 답함");
  assert.deepEqual(texts(), ["1번 값 넣기 · 158,500,000"]);
});

test("a save that fails during a press is kept and said after it", async () => {
  const form = yesNo();
  const quiz = page([form]);
  const radios = form.querySelectorAll('input[name="value"]');
  down(radios[1]);
  set(form, "value", "true");
  await quiz.posts[0].fail();
  assert.notEqual(status(form).dataset.state, "failed");
  quiz.reveal.fire("submit"); // the sheet knows of it all the same
  await settle();
  await quiz.posts[1].fail();
  assert.match(quiz.unsaved.textContent, /4번/);
  up(radios[1]);
  radios[1].fire("click");
  assert.equal(status(form).dataset.state, "failed");
  assert.match(status(form).textContent, /^저장 실패 · 연결하지 못했습니다/);
  assert.equal(retry(form).hidden, false);
});


// The sheet is there before the chart (hk 10243).

test("answers save while the chart is on its way, and a bar pick waits for it", async () => {
  const forms = [identify(), yesNo()];
  const p = page(forms, {chart: "held"});
  const note = forms[0].querySelector(".quiz-pick-note");
  assert.equal(note.textContent, "차트를 기다리는 중입니다.");
  set(forms[1], "value", "true");
  assert.equal(p.posts.length, 1);
  await p.posts[0].answer(ok);
  assert.equal(status(forms[1]).textContent, ok.message);
  set(forms[0], "rationale", "갭");

  p.arrive();
  assert.equal(note.textContent, PICK);
  assert.equal(forms[0].querySelector('textarea[name="rationale"]').value, "갭");
  p.tap(3 * 30 + 10);
  assert.equal(p.markButton.hidden, false);
  p.markButton.click();
  assert.equal(forms[0].querySelectorAll(".quiz-bars li").length, 1);
});

test("answers save when the chart never arrives, and the bar pick says there is none", async () => {
  const forms = [identify(), yesNo()];
  const p = page(forms, {chart: "held"});
  const note = forms[0].querySelector(".quiz-pick-note");
  p.lose();
  assert.equal(note.textContent, "차트가 없어 봉을 고를 수 없습니다");
  set(forms[1], "value", "false");
  assert.equal(p.posts.length, 1);
  await p.posts[0].answer(ok);
  assert.equal(status(forms[1]).textContent, ok.message);

  // Loading it again makes the pick wait, then work.
  p.spots.querySelector(".quiz-chart-retry").click();
  assert.equal(note.textContent, "차트를 기다리는 중입니다.");
  p.arrive();
  assert.equal(note.textContent, PICK);
});

test("a fill that redraws the chart keeps the typed prices and their lines", () => {
  const form = plan();
  const p = page([form], {chart: "held"});
  set(form, "entry", "101");
  set(form, "stop", "95");
  p.arrive({chart: {tf: "1h", bars: bars.slice(5), items: []}, missing: true, missing_bars: 5});
  assert.ok(p.labels().includes("진입 101"), String(p.labels()));
  p.arrive({gained: true});
  assert.equal(form.querySelector('input[name="entry"]').value, "101");
  for (const label of ["진입 101", "손절 95"]) assert.ok(p.labels().includes(label), label);
});

function deadlinePage(remaining, delay, clockOffset = 0) {
  const window = {};
  const until = Date.parse('2026-12-31T13:00:00+09:00');
  const node = {dataset: {until, now: until - remaining}};
  let deviceTime = until - remaining + clockOffset;
  let activeTime = 0;
  const timers = new Set();
  const performance = delay == null ? undefined : {
    getEntriesByType: type => type === 'navigation' ? [{responseStart: 500}] : [],
    now: () => 500 + delay + activeTime,
  };
  const document = Object.assign(new EventTarget(), {
    readyState: 'complete', visibilityState: 'visible', querySelectorAll: () => [], getElementById: () => node,
  });
  runInContext(answerScript, createContext({
    window, document, performance,
    Date: class extends Date {static now() {return deviceTime;}},
    setTimeout(fn) {
      const timer = {fn};
      timers.add(timer);
      return timer;
    },
    clearTimeout: timer => timers.delete(timer),
  }));
  return {
    node, until, deadlineText: window.quizAnswer.deadlineText, timers,
    advance(ms, activeMs = ms) {
      deviceTime += ms;
      activeTime += activeMs;
      const [timer] = timers;
      timers.delete(timer);
      timer.fn();
    },
    show(ms) {
      deviceTime += ms;
      document.dispatchEvent(new Event('visibilitychange'));
    },
  };
}

test("답 기한은 서버 시각을 따라 한국 시각으로 표시하고 기한이 지나면 연습을 안내한다", () => {
  const {node, advance} = deadlinePage(7800000);
  assert.equal(node.textContent, '오늘 13:00까지 · 2시간 10분 남음');
  advance(7800000 - 59999);
  assert.equal(node.textContent, '오늘 13:00까지 · 1분 미만 남음');
  advance(60000);
  assert.equal(node.textContent, '기한이 지났습니다. 지금 답하면 연습으로 저장되고 성적에는 들어가지 않습니다.');
});

test("응답 시작 후 10초가 지나면 5초 기한은 처음부터 지났다", () => {
  assert.match(deadlinePage(5000, 10000).node.textContent, /^기한이 지났습니다/);
});

test("응답 시작 후 2초가 지나면 5초 기한까지 3초가 남는다", () => {
  const {node, advance} = deadlinePage(5000, 2000);
  assert.match(node.textContent, /1분 미만 남음$/);
  advance(2999);
  assert.match(node.textContent, /1분 미만 남음$/);
  advance(2);
  assert.match(node.textContent, /^기한이 지났습니다/);
});

test("절전 중 performance.now()가 멈춰도 복귀 후 첫 갱신에 기한 경과를 표시한다", () => {
  const {node, advance} = deadlinePage(120000, 0);
  assert.match(node.textContent, /2분 남음$/);
  advance(120001, 0);
  assert.match(node.textContent, /^기한이 지났습니다/);
});

test("기기 시계가 한 시간 빨라도 서버 시각에서 남은 시간을 센다", () => {
  const {node, advance} = deadlinePage(120000, 0, 3600000);
  assert.match(node.textContent, /2분 남음$/);
  advance(60000);
  assert.match(node.textContent, /1분 남음$/);
});

test("기기 시계가 10분 뒤로 가도 남은 시간이 늘지 않는다", () => {
  const {node, advance} = deadlinePage(180000, 0);
  advance(60000);
  assert.match(node.textContent, /2분 남음$/);
  advance(-600000, 1000);
  assert.match(node.textContent, /2분 남음$/);
  advance(121000);
  assert.match(node.textContent, /^기한이 지났습니다/);
});

test("두 번 화면에 돌아와도 즉시 갱신하고 타이머는 하나만 둔다", () => {
  const {node, show, timers} = deadlinePage(180000, 0);
  show(60000);
  assert.match(node.textContent, /2분 남음$/);
  show(60000);
  assert.match(node.textContent, /1분 남음$/);
  assert.equal(timers.size, 1);
});

test("오늘과 내일은 한국 날짜의 연도까지 비교한다", () => {
  const {deadlineText, until} = deadlinePage(5000);
  const now = Date.parse('2026-12-30T23:00:00Z');
  assert.equal(deadlineText(until, now), '오늘 13:00까지 · 5시간 남음');
  assert.equal(deadlineText(until + 86400000, now), '내일 13:00까지 · 29시간 남음');
  assert.equal(deadlineText(until + 172800000, until), '1/2 13:00까지 · 48시간 남음');
  assert.match(deadlineText(Date.parse('2027-12-31T13:00:00+09:00'), now), /^12\/31 /);
  assert.match(deadlineText(Date.parse('2028-01-01T13:00:00+09:00'), now), /^1\/1 /);
});

test("marking a stock bar keeps its trading date and its exact open", () => {
  const form = identify();
  const {tap, markButton, values} = page([form], {market: "us"});
  tap(102);
  markButton.click();
  const picked = form.querySelector(".quiz-bars li");
  assert.equal(picked.dataset.t, String(3 * HOUR));
  assert.match(picked.querySelector("span").textContent, /^1번 · 1970-01-01 · 고/);
  assert.match(values.textContent, /^1970-01-01 · 시/);
});
