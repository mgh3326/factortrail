const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/run-notice.js"), "utf8");

const SWAP_IDS = ["board-rows", "session-heading", "run-headline", "run-picker", "board-tabs", "board-tools"];

function makeNode() {
  return {replaced: null, replaceWith(next) { this.replaced = next; }};
}

function browser(options = {}) {
  const {
    market = "kr",
    displayed = "oldid",
    rows = true,
    fragmentLatest = "oldid",
    search,
    limit = "20",
    htmx,
    cutoff = "2026-11-30T09:00:00+09:00",
  } = options;
  const streams = [];
  const timeouts = new Map();
  const link = {href: ""};
  const banner = {hidden: true, querySelector: (selector) => (selector === "a" ? link : null)};
  const liveUpdate = {hidden: true};
  const liveText = {textContent: ""};
  const disconnected = {hidden: true};
  const offline = {hidden: true};
  const notice = {dataset: {market, displayedRun: displayed, displayedCutoff: cutoff}};
  const currentNodes = {};
  for (const id of SWAP_IDS) currentNodes[id] = rows ? makeNode() : null;
  if (rows) currentNodes["board-rows"].dataset = {limit};
  const nodes = {
    "run-notice": notice,
    q: search === undefined ? null : {value: search},
    "new-run": banner,
    "live-update": liveUpdate,
    "live-text": liveText,
    "run-disconnected": disconnected,
    "run-offline": offline,
    ...currentNodes,
  };
  const freshNodes = {};
  for (const id of SWAP_IDS) freshNodes[id] = makeNode();
  let fetched = [];
  let fetchOK = true;
  let fetchGate = null;
  class EventSource {
    static CLOSED = 2;
    constructor(url) {
      this.url = url;
      this.readyState = 0;
      streams.push(this);
    }
    addEventListener(type, handler) {
      assert.equal(type, "run");
      this.onRun = handler;
    }
    close() {
      this.readyState = EventSource.CLOSED;
    }
  }
  let hooks;
  runInNewContext(script, {
    URL,
    URLSearchParams,
    EventSource,
    document: {getElementById: (id) => nodes[id] || null},
    window: {
      location: {href: "https://board.example.test/?market=kr"},
      EventSource,
      htmx,
      setTimeout(fn, delay) {
        timeouts.set(fn, delay);
        return fn;
      },
      clearTimeout(fn) {
        timeouts.delete(fn);
      },
      addEventListener() {},
      __runNoticeTest: (captured) => {
        hooks = captured;
      },
    },
    fetch(url, init) {
      const call = {url, init};
      fetched.push(call);
      const respond = () => {
        if (url.startsWith("/run-notice?")) {
          return {ok: fetchOK, async text() { return "fragment"; }};
        }
        if (!fetchOK) return {ok: false, async text() { return ""; }};
        return {ok: true, async text() { return "<html></html>"; }};
      };
      if (fetchGate) return fetchGate.then(respond);
      return Promise.resolve(respond());
    },
    DOMParser: class {
      parseFromString(text) {
        if (text === "fragment") {
          return {querySelector: () => ({dataset: {latestRun: fragmentLatest}})};
        }
        return {getElementById: (id) => freshNodes[id] || null};
      }
    },
  });
  return {
    streams,
    timeouts,
    banner,
    link,
    liveUpdate,
    liveText,
    disconnected,
    offline,
    notice,
    currentNodes,
    freshNodes,
    hooks: () => hooks,
    fetched: () => fetched,
    gateFetch() {
      let release;
      fetchGate = new Promise((resolve) => { release = resolve; });
      return () => { fetchGate = null; release(); };
    },
    failFetch() {
      fetchOK = false;
    },
    dropParsedRows() {
      freshNodes["board-rows"] = null;
    },
    EventSource,
  };
}

const settle = () => new Promise(setImmediate);
const flush = async () => { for (let i = 0; i < 5; i += 1) await settle(); };

function symbolRefreshHarness(fetch) {
  const current = makeNode();
  current.dataset = {market: "kr", symbol: "005930"};
  let pagehide;
  let onRun;
  class SymbolEventSource {
    addEventListener(type, handler) { assert.equal(type, "run"); onRun = handler; }
    close() {}
  }
  runInNewContext(script, {
    URL,
    URLSearchParams,
    EventSource: SymbolEventSource,
    document: {getElementById: (id) => id === "live-rsi" ? current : null},
    window: {
      location: {href: "https://board.example.test/symbol?market=kr"},
      EventSource: SymbolEventSource,
      setInterval() { return {}; },
      clearInterval() {},
      addEventListener(type, handler) { if (type === "pagehide") pagehide = handler; },
    },
    fetch,
    DOMParser: class { parseFromString() { return {getElementById: () => makeNode()}; } },
  });
  return {run: () => onRun({data: JSON.stringify({market: "kr", run_id: "new"})}), hide: () => pagehide()};
}

test("an error response still runs one queued live RSI refresh", async () => {
  let releaseFirst;
  let requests = 0;
  const h = symbolRefreshHarness(() => {
    requests += 1;
    if (requests === 1) return new Promise((resolve) => { releaseFirst = resolve; });
    return Promise.resolve({ok: true, async text() { return "symbol-fragment"; }});
  });

  h.run();
  await flush();
  h.run();
  releaseFirst({ok: false});
  await flush();
  assert.equal(requests, 2);
});

test("pagehide clears a queued live RSI refresh", async () => {
  let releaseFirst;
  let requests = 0;
  const h = symbolRefreshHarness(() => {
    requests += 1;
    return new Promise((resolve) => { releaseFirst = resolve; });
  });

  h.run();
  await flush();
  h.run();
  h.hide();
  releaseFirst({ok: true, async text() { return "symbol-fragment"; }});
  await flush();
  assert.equal(requests, 1);
});

test("symbol live RSI refreshes on stored-run events and every 60 seconds", async () => {
  const current = makeNode();
  current.dataset = {market: "kr", symbol: "005930"};
  const fresh = makeNode();
  let timer;
  let pagehide;
  let pageshow;
  let onRun;
  let releaseFetch;
  let gateFetch = false;
  const fetched = [];
  const streams = [];
  class SymbolEventSource {
    constructor(url) { this.url = url; this.closed = false; streams.push(this); }
    addEventListener(type, handler) { assert.equal(type, "run"); onRun = handler; }
    close() { this.closed = true; }
  }
  runInNewContext(script, {
    URL,
    URLSearchParams,
    EventSource: SymbolEventSource,
    document: {getElementById: (id) => id === "live-rsi" ? current : null},
    window: {
      location: {href: "https://board.example.test/symbol?market=kr"},
      EventSource: SymbolEventSource,
      setInterval(fn, delay) { timer = {fn, delay}; return timer; },
      clearInterval(id) { if (id === timer) timer = undefined; },
      addEventListener(type, handler) {
        if (type === "pagehide") pagehide = handler;
        if (type === "pageshow") pageshow = handler;
      },
    },
    fetch(url, init) {
      fetched.push({url, init});
      const respond = () => ({ok: true, async text() { return "symbol-fragment"; }});
      if (gateFetch) return new Promise((resolve) => { releaseFetch = () => resolve(respond()); });
      return Promise.resolve(respond());
    },
    DOMParser: class {
      parseFromString() { return {getElementById: (id) => id === "live-rsi" ? fresh : null}; }
    },
  });

  assert.equal(timer.delay, 60000);
  assert.equal(typeof onRun, "function");
  gateFetch = true;
  onRun({data: JSON.stringify({market: "kr", run_id: "new"})});
  await flush();
  assert.equal(fetched.length, 1);
  assert.match(fetched[0].url, /\/live-rsi\?market=kr&symbol=005930/);
  onRun({data: JSON.stringify({market: "kr", run_id: "newer"})});
  onRun({data: JSON.stringify({market: "kr", run_id: "newest"})});
  await flush();
  assert.equal(fetched.length, 1, "run events are coalesced while a read is in flight");
  gateFetch = false;
  releaseFetch();
  await flush();
  assert.equal(fetched.length, 2, "one follow-up read catches up with the stored-run event");
  assert.equal(current.replaced, fresh);
  timer.fn();
  await flush();
  assert.equal(fetched.length, 3);
  pagehide();
  assert.equal(streams[0].closed, true);
  assert.equal(timer, undefined);
  pageshow({persisted: true});
  await flush();
  assert.equal(streams.length, 2);
  assert.equal(timer.delay, 60000);
  assert.equal(fetched.length, 4, "persisted pageshow refreshes immediately");
});

const runPayload = (overrides = {}) =>
  JSON.stringify({
    market: "kr",
    run_id: "newid",
    cutoff_at: "2026-12-01T09:00:00+09:00",
    trigger_kind: "change",
    ...overrides,
  });

test("a run event swaps rows, heading, picker and tabs, then shows the update line", async () => {
  const b = browser();
  b.streams[0].onRun({data: runPayload()});
  await flush();
  assert.equal(b.fetched().length, 1);
  const {url, init} = b.fetched()[0];
  assert.match(url, /market=kr/);
  assert.match(url, /run=newid/);
  assert.match(url, /prev_run=oldid/);
  assert.equal(init.headers, undefined);
  assert.equal(b.currentNodes["board-rows"].replaced, b.freshNodes["board-rows"]);
  assert.equal(b.currentNodes["session-heading"].replaced, b.freshNodes["session-heading"]);
  assert.equal(b.currentNodes["run-headline"].replaced, b.freshNodes["run-headline"]);
  assert.equal(b.currentNodes["run-picker"].replaced, b.freshNodes["run-picker"]);
  assert.equal(b.notice.dataset.displayedRun, "newid");
  assert.equal(b.liveText.textContent, "변경 2026-12-01 09:00 KST");
  assert.equal(b.liveUpdate.hidden, false);
  assert.equal(b.banner.hidden, true);
});

test("a run event arriving mid-refresh is applied after the first finishes", async () => {
  const b = browser();
  const release = b.gateFetch();
  b.streams[0].onRun({data: runPayload({run_id: "aaa"})});
  await flush();
  assert.equal(b.fetched().length, 1);
  b.streams[0].onRun({data: runPayload({run_id: "bbb"})});
  await flush();
  assert.equal(b.fetched().length, 1);
  release();
  await flush();
  assert.equal(b.fetched().length, 2);
  assert.match(b.fetched()[1].url, /run=bbb/);
  assert.match(b.fetched()[1].url, /prev_run=aaa/);
  assert.equal(b.notice.dataset.displayedRun, "bbb");
});

test("run events for other markets and repeated ids are ignored", async () => {
  const b = browser();
  b.streams[0].onRun({data: runPayload({market: "us"})});
  b.streams[0].onRun({data: runPayload({run_id: "oldid"})});
  b.streams[0].onRun({data: "not json"});
  await flush();
  assert.equal(b.fetched().length, 0);
  assert.equal(b.liveUpdate.hidden, true);
});

test("a failed refresh falls back to the banner link", async () => {
  const b = browser();
  b.failFetch();
  b.streams[0].onRun({data: runPayload()});
  await flush();
  assert.equal(b.banner.hidden, false);
  assert.match(b.link.href, /run=newid/);
  assert.equal(b.liveUpdate.hidden, true);
});

test("opening the stream banners a run stored while it was down", async () => {
  const b = browser({fragmentLatest: "newid"});
  b.streams[0].onopen();
  await flush();
  assert.equal(b.banner.hidden, false);
  assert.match(b.link.href, /run=newid/);
  assert.equal(b.fetched().length, 1);
  assert.match(b.fetched()[0].url, /^\/run-notice\?/);
});

test("opening the stream stays quiet when nothing new was stored", async () => {
  const b = browser({fragmentLatest: "oldid"});
  b.streams[0].onopen();
  await flush();
  assert.equal(b.banner.hidden, true);
});

test("repeated errors show the offline note and reconnect with backoff", () => {
  const b = browser();
  assert.equal(b.streams.length, 1);
  for (let i = 0; i < 3; i += 1) {
    b.streams[0].readyState = b.EventSource.CLOSED;
    b.streams[0].onerror();
  }
  assert.equal(b.disconnected.hidden, false);
  assert.equal(b.offline.hidden, false);
  assert.deepEqual([...b.timeouts.values()], [15000]);
  const [[retry, delay]] = b.timeouts;
  assert.equal(delay, 15000);
  b.timeouts.delete(retry);
  retry();
  assert.equal(b.streams.length, 2);
  b.streams[1].onopen();
  assert.equal(b.disconnected.hidden, true);
  assert.equal(b.offline.hidden, true);
});

test("a healthy connection clears the offline note", () => {
  const b = browser();
  b.streams[0].onopen();
  assert.equal(b.disconnected.hidden, true);
  assert.equal(b.offline.hidden, true);
});

test("label and cutoff helpers translate the event fields", () => {
  const b = browser();
  const hooks = b.hooks();
  assert.equal(hooks.triggerLabel("change"), "변경");
  assert.equal(hooks.triggerLabel("schedule"), "정기");
  assert.equal(hooks.formatCutoffKST("2026-12-01T09:00:00+09:00"), "2026-12-01 09:00 KST");
});

test("the refresh carries the live search filter and the current page size", async () => {
  const b = browser({search: "삼성", limit: "60"});
  b.streams[0].onRun({data: runPayload()});
  await flush();
  const url = new URL(b.fetched()[0].url, "https://board.example.test");
  assert.equal(url.searchParams.get("q"), "삼성");
  assert.equal(url.searchParams.get("limit"), "60");
});

test("an empty search box refreshes the unfiltered board", async () => {
  const b = browser({search: ""});
  b.streams[0].onRun({data: runPayload()});
  await flush();
  assert.equal(new URL(b.fetched()[0].url, "https://board.example.test").searchParams.has("q"), false);
});

test("every swapped-in fragment is bound to htmx", async () => {
  const processed = [];
  const b = browser({htmx: {process: (node) => processed.push(node)}});
  b.streams[0].onRun({data: runPayload()});
  await flush();
  assert.equal(processed.length, SWAP_IDS.length);
  for (const id of SWAP_IDS) assert.ok(processed.includes(b.freshNodes[id]), id);
});

test("a replayed run older than the one shown does not replace the board", async () => {
  const b = browser();
  b.streams[0].onRun({data: runPayload({run_id: "oldrun", cutoff_at: "2026-11-29T09:00:00+09:00"})});
  await flush();
  assert.equal(b.fetched().length, 0);
  assert.equal(b.notice.dataset.displayedRun, "oldid");
});
