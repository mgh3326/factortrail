const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/journal-calculator.js"), "utf8");

async function calculate({pause = ["추세"], response}) {
  const elements = new Map();
  const submit = {disabled: false};
  const form = {
    action: "/journal/calculator",
    querySelector: () => submit,
    addEventListener(name, callback) { if (name === "submit") this.submit = callback; },
  };
  const pauseElement = {children: pause, replaceChildren(...children) { this.children = children; }};
  const streak = {textContent: ""};
  const output = {hidden: true, querySelectorAll: () => []};
  for (const [id, element] of Object.entries({
    "journal-calculator": form,
    "journal-calculator-output": output,
    "journal-calculator-error": {textContent: ""},
    "journal-calculator-warning": {hidden: true},
    "journal-risk-warning": {textContent: ""},
    "journal-streak": streak,
    "journal-sizing-half": {hidden: true},
    "journal-sizing-normal": {querySelectorAll: () => []},
    "journal-pause": pauseElement,
  })) elements.set(id, element);
  runInNewContext(script, {
    document: {getElementById: (id) => elements.get(id) ?? null},
    fetch: async () => ({ok: false, json: async () => response}),
    AbortController,
    FormData: class { [Symbol.iterator]() { return [][Symbol.iterator](); } },
    URLSearchParams,
  });
  await form.submit({preventDefault() {}});
  await new Promise((resolve) => setImmediate(resolve));
  return {pause: pauseElement.children, streak: streak.textContent};
}

test("a streak read error keeps the pause notice already on the page", async () => {
  const out = await calculate({response: {StreakError: "연패 기록을 불러오지 못했습니다.", Pause: null}});
  assert.equal(out.pause.length, 1);
  assert.equal(out.pause[0], "추세");
  assert.equal(out.streak, "연패 기록을 불러오지 못했습니다.");
});

test("a successful response without a pause removes the old notice", async () => {
  const out = await calculate({response: {StreakError: "", Streak: 0, Pause: []}});
  assert.deepEqual(out.pause, []);
});
