const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/latest-refresh.js"), "utf8");

// page runs latest-refresh.js against a fake header and returns what a poll
// with `state` did to it.
async function page({shown, displayed, rev = 5, generation = "cache-a", hasRows = Boolean(shown), state, reason = null, banner = false}) {
  const elements = {};
  const receipt = {textContent: "before"};
  const heading = {dataset: {receivedAt: "1000"}, insertAdjacentElement(_, el) { elements["freshness-reason"] = el; }};
  if (reason) elements["freshness-reason"] = {textContent: reason, dataset: {}, remove() { delete elements["freshness-reason"]; }};
  let bannerNode = banner ? {remove() { bannerNode = null; }} : null;
  elements["latest-refresh"] = {dataset: {market: "kr", runId: shown, fetchedAt: "1", rev: String(rev), cacheGeneration: generation}, querySelector: (sel) => (sel === "[data-refresh-error]" ? bannerNode : null), append(node) { bannerNode = node; }};
  if (hasRows) elements["board-rows"] = {dataset: {}};
  elements["run-notice"] = {dataset: {displayedRun: displayed}};
  elements["latest-freshness"] = heading;
  const timers = [];
  let assigned = null;
  const states = Array.isArray(state) ? state : [state];
  const polls = states.length;
  const document = {
    getElementById: (id) => elements[id] || null,
    querySelector: (selector) => (selector === "#latest-freshness [data-receipt]" ? receipt : null),
    createElement: () => ({
      setAttribute() {},
      dataset: {},
      remove() {
        if (this === bannerNode) bannerNode = null;
        if (elements["freshness-reason"] === this) delete elements["freshness-reason"];
      },
    }),
  };
  runInNewContext(script, {
    document, URLSearchParams, Intl, Date: class extends Date { static now() { return 181000; } }, Object, Number, String,
    window: {setTimeout: (fn) => timers.push(fn), location: {assign: (url) => { assigned = url; }}},
    fetch: async () => ({ok: true, json: async () => states.shift()}),
  });
  for (let poll = 0; poll < polls && !assigned; poll++) await timers.shift()();
  return {receipt: receipt.textContent, reason: elements["freshness-reason"], assigned, banner: bannerNode};
}

const status = (over) => ({fetched_at: 2000, loading: false, failed: false, run_id: "runa", rev: 5, cache_generation: "cache-a", stale_reason: "", ...over});

test("a cache that is merely behind a live-swapped run is ignored", async () => {
  // The page was rendered at revision 5 on run A; a live event moved it to B;
  // the cache still holds A at revision 5.
  const out = await page({shown: "runa", displayed: "runb", state: status({run_id: "runa", rev: 5})});
  assert.equal(out.receipt, "before");
  assert.equal(out.assigned, null, "an unchanged cache must not navigate away from the live view");
});

test("the cache moving to another run reloads, whatever the order of the two runs", async () => {
  const newer = await page({shown: "runa", displayed: "runa", state: status({run_id: "runb", rev: 6})});
  assert.ok(newer.assigned, "a newer run, or one that shares the cutoff, reloads");
  const rolledBack = await page({shown: "runb", displayed: "runb", state: status({run_id: "runa", rev: 6})});
  assert.ok(rolledBack.assigned, "a rollback to an older run reloads: the shown run was withdrawn");
});

test("the cache catching up to the live-swapped run changes nothing, a later move reloads", async () => {
  const caught = await page({shown: "runa", displayed: "runb", state: status({run_id: "runb", rev: 6})});
  assert.equal(caught.assigned, null);
  const moved = await page({shown: "runa", displayed: "runb", state: status({run_id: "runc", rev: 6})});
  assert.ok(moved.assigned, "the cache chose a third run after the page was rendered");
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

test("a cleared market reloads a page that shows a run", async () => {
  const cleared = await page({shown: "runa", displayed: "runa", state: status({run_id: "", rev: 6})});
  assert.ok(cleared.assigned, "AT has no run any more: reload to the empty market");
  const same = await page({shown: "runa", displayed: "runa", state: status({run_id: "", rev: 5, loading: true})});
  assert.equal(same.assigned, null, "a cache that has not answered yet changes nothing");
});

test("the generic error banner goes when the cache recovers or the shown run is another one", async () => {
  const recovered = await page({shown: "runa", displayed: "runa", banner: true, state: status({failed: false})});
  assert.equal(recovered.banner, null);
  const other = await page({shown: "runa", displayed: "runb", banner: true, state: status({failed: true})});
  assert.equal(other.banner, null, "a banner about run A must not stay over run B");
  const shown = await page({shown: "runa", displayed: "runa", state: status({failed: true, fetched_at: 1})});
  assert.ok(shown.banner, "a failing cache for the displayed run shows the banner");
});


test("a committed first run reloads an empty page after a live event", async () => {
  const out = await page({shown: "", displayed: "runa", rev: 0, state: status({rev: 1})});
  assert.ok(out.assigned, "a live event without rendered rows cannot consume the revision");
});

test("a successful snapshot from a new cache can reload at a lower revision", async () => {
  const reopened = await page({shown: "runa", displayed: "runa", rev: 8, state: status({cache_generation: "cache-b", rev: 1, run_id: "runb"})});
  assert.ok(reopened.assigned);
  const rolledBack = await page({shown: "runb", displayed: "runb", rev: 8, state: status({cache_generation: "cache-b", rev: 1})});
  assert.ok(rolledBack.assigned);
  const waiting = await page({shown: "runa", displayed: "runa", rev: 8, state: status({cache_generation: "cache-b", rev: 0, run_id: "", fetched_at: 0, loading: true})});
  assert.equal(waiting.assigned, null);
});

test("repeated cold failures after restart warn without replacing the shown receipt", async () => {
  const failed = status({cache_generation: "cache-b", fetched_at: 0, run_id: "", failed: true, stale_reason: "AT 응답 시간 초과"});
  const out = await page({shown: "runa", displayed: "runa", state: [failed, failed]});
  assert.match(out.reason?.textContent ?? "", /AT 응답 시간 초과.*마지막 정상 수신 후 3분/);
  assert.ok(out.banner);
  assert.equal(out.receipt, "before");
  assert.equal(out.assigned, null);

  const recovered = await page({shown: "runa", displayed: "runa", state: [failed, status({cache_generation: "cache-b", rev: 1})]});
  assert.equal(recovered.reason, undefined);
  assert.equal(recovered.banner, null);
  assert.notEqual(recovered.receipt, "before");
});

test("an unreconciled cache warns with the age of the displayed receipt", async () => {
  const loading = status({cache_generation: "cache-b", fetched_at: 0, run_id: "", rev: 0, loading: true});
  const failed = status({cache_generation: "cache-b", fetched_at: 121000, run_id: "runb", rev: 1, failed: true, stale_reason: "AT 응답 시간 초과 · 마지막 정상 수신 다른 회차"});
  const shown = {shown: "runa", displayed: "runa"};
  const waiting = await page({...shown, state: loading});
  assert.match(waiting.reason?.textContent ?? "", /최신 회차 확인 중.*마지막 정상 수신 후 3분/);
  const out = await page({...shown, state: [loading, failed, failed]});
  assert.match(out.reason?.textContent ?? "", /AT 응답 시간 초과.*마지막 정상 수신 후 3분/);
  assert.doesNotMatch(out.reason.textContent, /다른 회차/);
  assert.equal(out.receipt, "before");
  assert.equal(out.assigned, null);
  const recovered = await page({...shown, state: [failed, status({cache_generation: "cache-b", rev: 1, run_id: "runb"})]});
  assert.ok(recovered.assigned);
});

test("a fresh successful check rolls back an SSE run the cache never held", async () => {
  const shown = {shown: "runa", displayed: "runb"};
  const before = status({attempt_at: 1000, fetched_at: 2000});
  const inFlight = status({attempt_at: 3000, fetched_at: 2000, loading: true});
  const failed = status({attempt_at: 3000, fetched_at: 2000, failed: true});
  const confirmed = status({attempt_at: 5000, fetched_at: 5100});

  const waiting = await page({...shown, state: [before, before, inFlight, failed]});
  assert.equal(waiting.assigned, null);
  const rolledBack = await page({...shown, state: [before, before, inFlight, failed, confirmed]});
  assert.ok(rolledBack.assigned);
  assert.equal(new URL(rolledBack.assigned, "https://board.test").searchParams.get("prev_run"), "runb");
});
