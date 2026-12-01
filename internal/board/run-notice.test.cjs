const assert = require("node:assert/strict");
const {readFileSync} = require("node:fs");
const {join} = require("node:path");
const {test} = require("node:test");
const {runInNewContext} = require("node:vm");

const script = readFileSync(join(__dirname, "assets/run-notice.js"), "utf8");

function browser() {
  const streams = [];
  const timeouts = new Map();
  const intervals = new Map();
  const banner = {hidden: true};
  const disconnected = {hidden: true};
  const nodes = {
    "run-notice": {dataset: {market: "kr", displayedRun: "first"}},
    "new-run": banner,
    "run-disconnected": disconnected,
  };
  let latest = "first";
  let unavailable = false;
  class EventSource {
    static CLOSED = 2;
    constructor() { streams.push(this); }
    addEventListener(type, handler) {
      assert.equal(type, "new_run");
      this.onNotice = handler;
    }
    close() { this.readyState = EventSource.CLOSED; }
  }
  runInNewContext(script, {
    URL, URLSearchParams, EventSource,
    document: {getElementById(id) { return nodes[id]; }},
    window: {
      location: {href: "https://board.example.test/?market=kr"}, EventSource,
      setTimeout(fn, delay) { timeouts.set(fn, delay); return fn; },
      clearTimeout(fn) { timeouts.delete(fn); },
      setInterval(fn, delay) { intervals.set(fn, delay); return fn; },
      clearInterval(fn) { intervals.delete(fn); },
      addEventListener() {},
    },
    async fetch() {
      const id = latest;
      return {ok: !unavailable, async text() { return id; }};
    },
    DOMParser: class {
      parseFromString(id) {
        return {querySelector() { return {dataset: {latestRun: id}}; }};
      }
    },
  });
  return {
    streams, timeouts, intervals, banner, disconnected, EventSource,
    setLatest(id) { latest = id; },
    setUnavailable(value) { unavailable = value; },
  };
}

const settle = () => new Promise(setImmediate);

test("an older SSE frame cannot replace the fresh fragment result", async () => {
  const b = browser();
  b.setLatest("second");
  b.streams[0].onopen();
  await settle();
  assert.equal(b.banner.hidden, false);
  b.streams[0].onNotice({lastEventId: "first"});
  await settle();
  assert.equal(b.banner.hidden, false);
});

test("fallback retries SSE and stops polling after a successful connection", async () => {
  const b = browser();
  b.streams[0].readyState = b.EventSource.CLOSED;
  b.streams[0].onerror();
  assert.equal(b.disconnected.hidden, false);
  assert.deepEqual([...b.intervals.values()], [60000]);
  const [[retry, delay]] = b.timeouts;
  assert.equal(delay, 15000);
  b.timeouts.delete(retry);
  retry();
  assert.equal(b.streams.length, 2);
  b.streams[1].onopen();
  await settle();
  assert.equal(b.disconnected.hidden, true);
  assert.equal(b.intervals.size, 0);
});

test("a transient fragment failure is retried on a healthy SSE connection", async () => {
  const b = browser();
  b.setLatest("second");
  b.setUnavailable(true);
  b.streams[0].onopen();
  await settle();
  assert.equal(b.banner.hidden, true);
  const [[retry]] = b.timeouts;
  b.timeouts.delete(retry);
  b.setUnavailable(false);
  await retry();
  assert.equal(b.banner.hidden, false);
});
