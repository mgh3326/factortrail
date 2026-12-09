const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/latest-refresh.js"), "utf8");

// page runs latest-refresh.js against a fake header and returns what a poll
// with `state` did to it.
async function page({shown, displayed, state, reason = null}) {
  const elements = {};
  const receipt = {textContent: "before"};
  const heading = {insertAdjacentElement(_, el) { elements["freshness-reason"] = el; }};
  if (reason) elements["freshness-reason"] = {textContent: reason, remove() { delete elements["freshness-reason"]; }};
  elements["latest-refresh"] = {dataset: {market: "kr", runId: shown, fetchedAt: "1"}, querySelector: () => null, append() {}};
  elements["run-notice"] = {dataset: {displayedRun: displayed}};
  elements["latest-freshness"] = heading;
  const timers = [];
  let assigned = null;
  const document = {
    getElementById: (id) => elements[id] || null,
    querySelector: (selector) => (selector === "#latest-freshness [data-receipt]" ? receipt : null),
    createElement: () => ({setAttribute() {}, remove() { delete elements["freshness-reason"]; }}),
  };
  runInNewContext(script, {
    document, URLSearchParams, Intl, Date, Object, Number, String,
    window: {setTimeout: (fn) => timers.push(fn), location: {assign: (url) => { assigned = url; }}},
    fetch: async () => ({ok: true, json: async () => state}),
  });
  await timers.shift()();
  return {receipt: receipt.textContent, reason: elements["freshness-reason"], assigned};
}

const status = (over) => ({fetched_at: 2000, loading: false, failed: false, run_id: "runa", stale_reason: "", ...over});

test("a refresh of run A does not write its receipt into a header already swapped to run B", async () => {
  const out = await page({shown: "runa", displayed: "runb", state: status({run_id: "runa"})});
  assert.equal(out.receipt, "before");
  assert.ok(out.assigned, "a status for another run reloads the default instead of editing the header");
});

test("the receipt follows a refresh of the displayed run", async () => {
  const out = await page({shown: "runa", displayed: "runa", state: status()});
  assert.match(out.receipt, /^\d{4}-\d\d-\d\d \d\d:\d\d KST$/);
  assert.equal(out.assigned, null);
});

test("a refresh failure adds its reason and recovery clears it", async () => {
  const failed = await page({shown: "runa", displayed: "runa", state: status({fetched_at: 1, failed: true, stale_reason: "새 회차 조회 실패 · AT 응답 시간 초과"})});
  assert.match(failed.reason.textContent, /AT 응답 시간 초과/);
  const recovered = await page({shown: "runa", displayed: "runa", reason: "x", state: status()});
  assert.equal(recovered.reason, undefined);
});
