const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/journal-calculator.js"), "utf8");

function page() {
  const queue = [];
  const listeners = {};
  const element = (props = {}) => ({hidden: false, textContent: "", addEventListener() {},
    querySelectorAll: () => [], querySelector: () => null, ...props});
  const pause = {
    children: [],
    replaceChildren(...children) { this.children = children; },
  };
  const submit = {disabled: false};
  const loss = {dataset: {sizing: "Loss"}, textContent: ""};
  const form = {
    action: "/journal/calculator",
    querySelector: (selector) => (selector === 'button[type="submit"]' ? submit : null),
    addEventListener: (type, fn) => { (listeners[type] ??= []).push(fn); },
  };
  const nodes = {
    "journal-calculator": form,
    "journal-calculator-output": element({querySelectorAll: () => [loss]}),
    "journal-calculator-error": element(),
    "journal-calculator-warning": element(),
    "journal-risk-warning": element(),
    "journal-streak": element(),
    "journal-sizing-half": element(),
    "journal-sizing-normal": element(),
    "journal-pause": pause,
  };
  runInNewContext(script, {
    document: {
      getElementById: (id) => nodes[id] || null,
      createElement: (tag) => ({tag, className: "", role: "", textContent: "",
        setAttribute(name, value) { this[name] = value; }}),
    },
    URLSearchParams,
    FormData: class { constructor() { return []; } },
    AbortController: class { constructor() { this.signal = {}; } abort() {} },
    fetch: async () => {
      const response = queue.shift();
      return {ok: response.ok, async json() { return response.body; }};
    },
  });
  return {
    pause,
    loss,
    output: nodes["journal-calculator-output"],
    error: nodes["journal-calculator-error"],
    streak: nodes["journal-streak"],
    calculate: async (body, ok = true) => {
      queue.push({ok, body: {Streak: 0, Result: {Loss: "100", Average: "1", TargetR: [], Warn: false, RiskWarning: ""}, ...body}});
      listeners.submit[0]({preventDefault() {}});
      await new Promise((resolve) => setImmediate(resolve));
    },
  };
}

test("the calculator replaces, changes and removes the pause banner from its JSON", async () => {
  const p = page();
  await p.calculate({Pause: ["추격 진입"]});
  assert.equal(p.pause.children.length, 1);
  assert.equal(p.pause.children[0].textContent, "잠시 멈춤: 추격 진입 2회 연속");
  assert.equal(p.pause.children[0].role, "alert");

  await p.calculate({Pause: ["추격 진입", "손절 지연"]});
  assert.deepEqual(p.pause.children.map((line) => line.textContent),
    ["잠시 멈춤: 추격 진입 2회 연속", "잠시 멈춤: 손절 지연 2회 연속"]);

  await p.calculate({Pause: []});
  assert.equal(p.pause.children.length, 0, "a cleared pause must remove the banner without a reload");
});

test("a streak read error keeps the existing pause banner and displays its error", async () => {
  const p = page();
  await p.calculate({Pause: ["추격 진입"]});
  const notice = p.pause.children[0];

  await p.calculate({StreakError: "연패 기록을 불러오지 못했습니다.", Pause: null}, false);
  assert.equal(p.pause.children.length, 1);
  assert.equal(p.pause.children[0], notice);
  assert.equal(p.streak.textContent, "연패 기록을 불러오지 못했습니다.");
});

test("a successful response without a pause removes the old notice", async () => {
  const p = page();
  await p.calculate({Pause: ["추격 진입"]});
  await p.calculate({StreakError: "", Pause: []});
  assert.equal(p.pause.children.length, 0);
});

// The server answers 200 when only the streak read fails, with Pause nil.
test("an OK response with a streak read error renders the result and keeps the pause banner", async () => {
  const p = page();
  await p.calculate({Pause: ["추격 진입"]});
  const notice = p.pause.children[0];
  p.loss.textContent = "";

  await p.calculate({StreakError: "연패 기록을 불러오지 못했습니다.", Pause: null});
  assert.equal(p.pause.children.length, 1);
  assert.equal(p.pause.children[0], notice);
  assert.equal(p.streak.textContent, "연패 기록을 불러오지 못했습니다.");
  assert.equal(p.error.textContent, "");
  assert.equal(p.output.hidden, false);
  assert.equal(p.loss.textContent, "100");
});

// The server encodes "no pause" as null, not as an empty list.
test("an OK response with a null pause removes the old notice and renders the result", async () => {
  const p = page();
  await p.calculate({Pause: ["추격 진입"]});
  p.loss.textContent = "";

  await p.calculate({StreakError: "", Pause: null});
  assert.equal(p.pause.children.length, 0);
  assert.equal(p.error.textContent, "");
  assert.equal(p.output.hidden, false);
  assert.equal(p.loss.textContent, "100");
});
