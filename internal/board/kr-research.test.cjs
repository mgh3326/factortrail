const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/kr-research.js"), "utf8");

const RUN_ID = "11111111-1111-4111-8111-111111111111";
const PENDING_TEXT = "아직 실행 중입니다. 새로고침하면 다시 확인합니다. · 실행 " + RUN_ID;
const FAILED_READ_TEXT = "실행 상태를 확인하지 못했습니다. 페이지를 새로고침해 주세요. · 실행 " + RUN_ID;

// poll runs the page script against a fake browser. Each entry in `reads` is
// the answer to one status fetch: a {status, body} pair, or "throw" for a
// network failure. Timers are queued and drained one at a time, so the test
// controls how many reads happen.
async function poll(reads) {
  const timers = [];
  const fetched = [];
  const state = {
    textContent: "",
    dataset: {runId: RUN_ID, statusUrl: "/kr-analysis/status?run_id=" + RUN_ID, reloadUrl: "/kr-analysis?run_id=" + RUN_ID, pending: "true"},
  };
  const location = {assigned: null, assign(url) { this.assigned = url; }};
  const fetchFake = async (url) => {
    fetched.push(url);
    const next = reads.shift();
    if (next === undefined) throw new Error("unexpected extra read");
    if (next === "throw") throw new TypeError("network down");
    return {ok: next.status >= 200 && next.status < 300, status: next.status, json: async () => next.body};
  };
  const context = {
    console,
    fetch: fetchFake,
    document: {
      addEventListener() {},
      body: {addEventListener() {}},
      querySelector: (selector) => (selector === "[data-run-id][data-status-url]" ? state : null),
    },
    window: {
      location,
      setTimeout: (fn, ms) => timers.push({fn, ms}),
      addEventListener() {},
    },
  };
  runInNewContext(script, context);
  while (timers.length > 0) {
    const timer = timers.shift();
    assert.equal(timer.ms, 3000, "every status read waits 3 s");
    await timer.fn();
  }
  return {state, fetched, location, timers};
}

const pending = {status: 202, body: {status: "pending"}};

test("a run that stays pending is read at most 100 times, then the page says to refresh", async () => {
  const reads = Array.from({length: 100}, () => pending);
  const {state, fetched} = await poll(reads);
  assert.equal(fetched.length, 100);
  assert.equal(state.textContent, PENDING_TEXT);
  assert.equal(state.dataset.pending, "false");
});

test("a read that fails counts as a read, and the next one still follows", async () => {
  const {state, fetched, location} = await poll(["throw", {status: 200, body: {status: "computed"}}]);
  assert.equal(fetched.length, 2);
  assert.equal(location.assigned, "/kr-analysis?run_id=" + RUN_ID);
  assert.equal(state.textContent, "");
});

test("three failed reads in a row stop the page with the failure text and the run ID", async () => {
  const {state, fetched} = await poll(["throw", "throw", "throw"]);
  assert.equal(fetched.length, 3);
  assert.equal(state.textContent, FAILED_READ_TEXT);
  assert.equal(state.dataset.pending, "false");
});

test("failures that are not in a row do not stop the page; the 100-read cap still applies", async () => {
  const reads = [];
  for (let i = 0; i < 50; i += 1) reads.push("throw", pending);
  const {state, fetched} = await poll(reads);
  assert.equal(fetched.length, 100);
  assert.equal(state.textContent, PENDING_TEXT);
});

test("a failure on the 100th read that is third in a row shows the failure text", async () => {
  const reads = [];
  for (let i = 0; i < 97; i += 1) reads.push(pending);
  reads.push("throw", "throw", "throw");
  const {state, fetched} = await poll(reads);
  assert.equal(fetched.length, 100);
  assert.equal(state.textContent, FAILED_READ_TEXT);
});

test("a failed run reports its state once and stops reading", async () => {
  const {state, fetched, timers} = await poll([{status: 200, body: {status: "failed"}}]);
  assert.equal(fetched.length, 1);
  assert.equal(timers.length, 0);
  assert.equal(state.textContent, "분석 실행에 실패했습니다. 기존 저장 결과는 유지됩니다.");
});
