const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/latest-refresh.js"), "utf8");

// page runs latest-refresh.js against a fake header and returns what a poll
// with `state` did to it.
async function page({shown, displayed, displayedCutoff = "2026-12-09T14:00:00+09:00", displayedStored = String(Date.parse("2026-12-09T14:00:01+09:00")), state, reason = null, banner = false}) {
  const elements = {};
  const receipt = {textContent: "before"};
  const heading = {insertAdjacentElement(_, el) { elements["freshness-reason"] = el; }};
  if (reason) elements["freshness-reason"] = {textContent: reason, remove() { delete elements["freshness-reason"]; }};
  let bannerNode = banner ? {remove() { bannerNode = null; }} : null;
  elements["latest-refresh"] = {dataset: {market: "kr", runId: shown, fetchedAt: "1"}, querySelector: (sel) => (sel === "[data-refresh-error]" ? bannerNode : null), append(node) { bannerNode = node; }};
  elements["run-notice"] = {dataset: {displayedRun: displayed, displayedCutoff, displayedStored}};
  elements["latest-freshness"] = heading;
  const timers = [];
  let assigned = null;
  const document = {
    getElementById: (id) => elements[id] || null,
    querySelector: (selector) => (selector === "#latest-freshness [data-receipt]" ? receipt : null),
    createElement: () => ({setAttribute() {}, dataset: {}, remove() { delete elements["freshness-reason"]; }}),
  };
  runInNewContext(script, {
    document, URLSearchParams, Intl, Date, Object, Number, String,
    window: {setTimeout: (fn) => timers.push(fn), location: {assign: (url) => { assigned = url; }}},
    fetch: async () => ({ok: true, json: async () => state}),
  });
  await timers.shift()();
  return {receipt: receipt.textContent, reason: elements["freshness-reason"], assigned, banner: bannerNode};
}

const status = (over) => ({fetched_at: 2000, loading: false, failed: false, run_id: "runa", cutoff_at: Date.parse("2026-12-09T14:00:00+09:00"), stored_at: Date.parse("2026-12-09T14:00:01+09:00"), stale_reason: "", ...over});

test("a refresh of the older run A leaves a header that a live event already moved to run B", async () => {
  const out = await page({shown: "runa", displayed: "runb", displayedCutoff: "2026-12-09T14:17:00+09:00",
    state: status({run_id: "runa", cutoff_at: Date.parse("2026-12-09T13:28:00+09:00")})});
  assert.equal(out.receipt, "before");
  assert.equal(out.assigned, null, "an older run must not navigate away from the live view");
});

test("a status for a run newer than the one shown moves the page", async () => {
  const out = await page({shown: "runa", displayed: "runa", state: status({run_id: "runb", cutoff_at: Date.parse("2026-12-09T14:17:00+09:00")})});
  assert.ok(out.assigned);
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

test("a run stored later with the same cutoff moves the page, an earlier one does not", async () => {
  const later = await page({shown: "runa", displayed: "runa", state: status({run_id: "runb", stored_at: Date.parse("2026-12-09T14:00:09+09:00")})});
  assert.ok(later.assigned, "same cutoff, later stored time is newer");
  const earlier = await page({shown: "runa", displayed: "runa", state: status({run_id: "runb", stored_at: Date.parse("2026-12-09T13:59:59+09:00")})});
  assert.equal(earlier.assigned, null);
  const tie = await page({shown: "runa", displayed: "runa", state: status({run_id: "runb"})});
  assert.ok(tie.assigned, "same cutoff and stored time falls back to the id order, as the server does");
});

test("a successful empty answer replaces a displayed run, a loading or failed one does not", async () => {
  const cleared = await page({shown: "runa", displayed: "runa", state: status({run_id: "", cutoff_at: 0, stored_at: 0})});
  assert.ok(cleared.assigned, "AT has no run any more: reload to the empty market");
  const loadingState = await page({shown: "runa", displayed: "runa", state: status({run_id: "", cutoff_at: 0, stored_at: 0, loading: true})});
  assert.equal(loadingState.assigned, null);
  const failedState = await page({shown: "runa", displayed: "runa", state: status({run_id: "", cutoff_at: 0, stored_at: 0, failed: true})});
  assert.equal(failedState.assigned, null);
});

test("the generic error banner goes when the cache recovers or the shown run is another one", async () => {
  const recovered = await page({shown: "runa", displayed: "runa", banner: true, state: status({failed: false})});
  assert.equal(recovered.banner, null);
  const other = await page({shown: "runa", displayed: "runb", displayedCutoff: "2026-12-09T14:17:00+09:00", banner: true,
    state: status({failed: true, cutoff_at: Date.parse("2026-12-09T13:28:00+09:00")})});
  assert.equal(other.banner, null, "a banner about run A must not stay over run B");
  const shown = await page({shown: "runa", displayed: "runa", state: status({failed: true, fetched_at: 1})});
  assert.ok(shown.banner, "a failing cache for the displayed run shows the banner");
});
