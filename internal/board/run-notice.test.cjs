const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/run-notice.js"), "utf8");

function browser(options = {}) {
  const {market = "kr", displayed = "oldid", rows = true} = options;
  const streams = [];
  const timeouts = new Map();
  const listeners = {};
  const link = {href: ""};
  const banner = {hidden: true, querySelector: (selector) => (selector === "a" ? link : null)};
  const liveUpdate = {hidden: true};
  const liveText = {textContent: ""};
  const disconnected = {hidden: true};
  const offline = {hidden: true};
  const notice = {dataset: {market, displayedRun: displayed}};
  const boardRows = rows
    ? {replaced: null, replaceWith(node) { boardRows.replaced = node; }}
    : null;
  const nodes = {
    "run-notice": notice,
    "new-run": banner,
    "live-update": liveUpdate,
    "live-text": liveText,
    "run-disconnected": disconnected,
    "run-offline": offline,
    "board-rows": boardRows,
  };
  let fetched = [];
  let fetchOK = true;
  let parsedRows = {id: "board-rows"};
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
      setTimeout(fn, delay) {
        timeouts.set(fn, delay);
        return fn;
      },
      clearTimeout(fn) {
        timeouts.delete(fn);
      },
      addEventListener(type, handler) {
        listeners[type] = handler;
      },
      __runNoticeTest: (captured) => {
        hooks = captured;
      },
    },
    async fetch(url, init) {
      fetched.push({url, init});
      if (!fetchOK) return {ok: false, async text() { return ""; }};
      return {ok: true, async text() { return "<section></section>"; }};
    },
    DOMParser: class {
      parseFromString() {
        return {getElementById: (id) => (id === "board-rows" ? parsedRows : null)};
      }
    },
  });
  return {
    streams,
    timeouts,
    listeners,
    banner,
    link,
    liveUpdate,
    liveText,
    disconnected,
    offline,
    notice,
    boardRows,
    hooks: () => hooks,
    fetched: () => fetched,
    failFetch() {
      fetchOK = false;
    },
    dropParsedRows() {
      parsedRows = null;
    },
    EventSource,
  };
}

const settle = () => new Promise(setImmediate);

const runPayload = (overrides = {}) =>
  JSON.stringify({
    market: "kr",
    run_id: "newid",
    cutoff_at: "2026-12-01T09:00:00+09:00",
    trigger_kind: "change",
    ...overrides,
  });

test("a run event refetches with prev_run and shows the update line", async () => {
  const b = browser();
  b.streams[0].onRun({data: runPayload()});
  await settle();
  assert.equal(b.fetched().length, 1);
  const {url, init} = b.fetched()[0];
  assert.match(url, /market=kr/);
  assert.match(url, /run=newid/);
  assert.match(url, /prev_run=oldid/);
  assert.equal(init.headers["HX-Request"], "true");
  assert.equal(b.boardRows.replaced?.id, "board-rows");
  assert.equal(b.notice.dataset.displayedRun, "newid");
  assert.equal(b.liveText.textContent, "변경 2026-12-01 09:00 KST");
  assert.equal(b.liveUpdate.hidden, false);
  assert.equal(b.banner.hidden, true);
});

test("run events for other markets and repeated ids are ignored", async () => {
  const b = browser();
  b.streams[0].onRun({data: runPayload({market: "us"})});
  b.streams[0].onRun({data: runPayload({run_id: "oldid"})});
  b.streams[0].onRun({data: "not json"});
  await settle();
  assert.equal(b.fetched().length, 0);
  assert.equal(b.liveUpdate.hidden, true);
});

test("a failed refresh falls back to the banner link", async () => {
  const b = browser();
  b.failFetch();
  b.streams[0].onRun({data: runPayload()});
  await settle();
  assert.equal(b.banner.hidden, false);
  assert.match(b.link.href, /run=newid/);
  assert.equal(b.liveUpdate.hidden, true);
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
