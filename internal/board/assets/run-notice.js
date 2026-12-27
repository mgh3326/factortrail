(() => {
  const liveRSI = document.getElementById("live-rsi");
  if (liveRSI) {
    const market = liveRSI.dataset.market;
    const symbol = liveRSI.dataset.symbol;
    let stream;
    let timer;
    let refreshing = false;
    let pendingRefresh = false;
    const refresh = async () => {
      if (refreshing) {
        pendingRefresh = true;
        return;
      }
      refreshing = true;
      try {
        const params = new URLSearchParams({market, symbol});
        const response = await fetch("/live-rsi?" + params, {redirect: "error"});
        if (!response.ok) return;
        const doc = new DOMParser().parseFromString(await response.text(), "text/html");
        const next = doc.getElementById("live-rsi");
        const current = document.getElementById("live-rsi");
        if (next && current) current.replaceWith(next);
      } catch {
        // Keep the last persisted-data snapshot; the next event or tick retries.
      } finally {
        refreshing = false;
        if (pendingRefresh) {
          pendingRefresh = false;
          void refresh();
        }
      }
    };
    const connect = () => {
      if (!window.EventSource || stream) return;
      stream = new EventSource("/events?" + new URLSearchParams({market}));
      stream.addEventListener("run", (event) => {
        try {
          if (JSON.parse(event.data).market === market) void refresh();
        } catch {
          // Ignore malformed events and keep the periodic refresh.
        }
      });
    };
    const start = (catchUp) => {
      if (!timer) timer = window.setInterval(refresh, 60000);
      connect();
      if (catchUp) void refresh();
    };
    const stop = () => {
      pendingRefresh = false;
      if (stream) stream.close();
      stream = undefined;
      if (timer) window.clearInterval(timer);
      timer = undefined;
    };
    window.addEventListener("pagehide", () => {
      stop();
    });
    window.addEventListener("pageshow", (event) => {
      if (event.persisted) start(true);
    });
    start(false);
    return;
  }
  const notice = document.getElementById("run-notice");
  const page = new URL(window.location.href);
  if (!notice || page.pathname !== "/" || page.searchParams.get("run")) return;

  const market = notice.dataset.market;
  const banner = document.getElementById("new-run");
  const bannerLink = banner ? banner.querySelector("a") : null;
  const liveUpdate = document.getElementById("live-update");
  const liveText = document.getElementById("live-text");
  const disconnected = document.getElementById("run-disconnected");
  const offline = document.getElementById("run-offline");
  const initialRetry = 15000;
  const maxRetry = 60000;
  let displayed = (notice.dataset.displayedRun || "").toLowerCase();
  // Cutoff of the displayed run. A replayed older run has an earlier cutoff
  // and must not replace the board; NaN (no run shown) accepts any run.
  let displayedCutoff = Date.parse(notice.dataset.displayedCutoff || "");
  let failures = 0;
  let retryDelay = initialRetry;
  let stream;
  let reconnectTimer;
  let updating = false;

  function triggerLabel(kind) {
    if (kind === "change") return "변경";
    if (kind === "schedule") return "정기";
    return kind;
  }

  function formatCutoffKST(iso) {
    const time = new Date(iso);
    if (Number.isNaN(time.getTime())) return iso;
    const parts = new Intl.DateTimeFormat("en-CA", {
      timeZone: "Asia/Seoul",
      year: "numeric",
      month: "2-digit",
      day: "2-digit",
      hour: "2-digit",
      minute: "2-digit",
      hour12: false,
    }).formatToParts(time);
    const get = (type) => ((parts.find((part) => part.type === type) || {}).value || "");
    return `${get("year")}-${get("month")}-${get("day")} ${get("hour")}:${get("minute")} KST`;
  }
  // The newest run event seen while a refresh is in flight. applyRun picks it
  // up in `finally`, so a burst of stored runs ends on the newest one.
  let pending = null;

  function showBanner(runId) {
    if (bannerLink) {
      bannerLink.href = "/?market=" + encodeURIComponent(market) +
        "&run=" + encodeURIComponent(runId);
    }
    if (banner) banner.hidden = false;
  }

  // swapTargets refreshes every run-pinned fragment on the page: rows, the
  // session heading and headline, the run picker, the board tabs, and the
  // board tools form (whose hidden run input names the displayed run).
  function swapTargets(doc) {
    let swapped = false;
    for (const id of ["board-rows", "session-heading", "run-headline", "run-picker", "board-tabs", "board-tools"]) {
      const next = doc.getElementById(id);
      if (!next) continue;
      const current = document.getElementById(id);
      if (!current) continue;
      current.replaceWith(next);
      // htmx does not observe the DOM, so swapped-in forms need binding.
      if (window.htmx) window.htmx.process(next);
      swapped = true;
    }
    return swapped;
  }

  async function applyRun(event) {
    const runId = (event.run_id || "").toLowerCase();
    if (!runId || runId === displayed || updating) return;
    const cutoff = Date.parse(event.cutoff_at);
    // Only a strictly older cutoff is a replay: two runs can share a cutoff.
    if (Number.isNaN(cutoff) || (!Number.isNaN(displayedCutoff) && cutoff < displayedCutoff)) return;
    updating = true;
    try {
      // 검색 and 더 보기 swap in place and never touch window.location, so the
      // filter and page size come from the live page.
      const search = document.getElementById("q");
      const rows = document.getElementById("board-rows");
      const params = new URLSearchParams({
        market,
        board: new URL(window.location.href).searchParams.get("board") || "buy",
        run: event.run_id,
      });
      const filter = search ? search.value : "";
      if (filter) params.set("q", filter);
      const limit = rows && rows.dataset ? rows.dataset.limit : "";
      if (limit) params.set("limit", limit);
      if (displayed) params.set("prev_run", displayed);
      // A full-page render (no HX-Request) carries the heading, headline,
      // picker and tabs for the new run alongside its rows.
      const response = await fetch("/?" + params, {redirect: "error"});
      if (!response.ok) throw new Error("run refresh unavailable");
      const doc = new DOMParser().parseFromString(await response.text(), "text/html");
      if (!doc.getElementById("board-rows")) throw new Error("run refresh missing");
      swapTargets(doc);
      displayed = runId;
      displayedCutoff = cutoff;
      notice.dataset.displayedRun = event.run_id;
      notice.dataset.displayedCutoff = event.cutoff_at;
      if (liveText) {
        liveText.textContent = `${triggerLabel(event.trigger_kind)} ${formatCutoffKST(event.cutoff_at)}`;
      }
      if (liveUpdate) liveUpdate.hidden = false;
      if (banner) banner.hidden = true;
    } catch {
      // The page stays on the displayed run; the banner links to the new one.
      showBanner(event.run_id);
    } finally {
      updating = false;
      if (pending) {
        const next = pending;
        pending = null;
        if ((next.run_id || "").toLowerCase() !== displayed) void applyRun(next);
      }
    }
  }

  function queueRun(data) {
    if (!data || data.market !== market) return;
    const runId = (data.run_id || "").toLowerCase();
    if (!runId || runId === displayed) return;
    if (updating) {
      pending = data;
      return;
    }
    void applyRun(data);
  }

  // catchUp recovers runs stored while the stream was down: on every open it
  // compares the latest stored run with the displayed one and banners the
  // newer id. The fragment carries no trigger or cutoff, so a missed run is
  // offered as a link rather than silently applied.
  async function catchUp() {
    try {
      const response = await fetch("/run-notice?" + new URLSearchParams({market}), {redirect: "error"});
      if (!response.ok) return;
      const html = new DOMParser().parseFromString(await response.text(), "text/html");
      const node = html.querySelector("[data-latest-run]");
      const latest = node && node.dataset ? node.dataset.latestRun || "" : "";
      if (!latest || latest.toLowerCase() === displayed) return;
      showBanner(latest);
    } catch {
      // The next open retries.
    }
  }

  function scheduleReconnect() {
    window.clearTimeout(reconnectTimer);
    reconnectTimer = window.setTimeout(connect, retryDelay);
    retryDelay = Math.min(retryDelay * 2, maxRetry);
  }

  function connect() {
    window.clearTimeout(reconnectTimer);
    if (!window.EventSource) {
      if (offline) offline.hidden = false;
      return;
    }
    const current = new EventSource("/events?" + new URLSearchParams({market}));
    stream = current;
    current.onopen = () => {
      if (stream !== current) return;
      failures = 0;
      retryDelay = initialRetry;
      if (disconnected) disconnected.hidden = true;
      if (offline) offline.hidden = true;
      void catchUp();
    };
    current.onerror = () => {
      if (stream !== current) return;
      if (disconnected) disconnected.hidden = false;
      failures += 1;
      if (failures >= 3 || current.readyState === EventSource.CLOSED) {
        current.close();
        if (stream === current) stream = undefined;
        if (offline) offline.hidden = false;
        scheduleReconnect();
      }
    };
    current.addEventListener("run", (event) => {
      if (stream !== current) return;
      let data;
      try {
        data = JSON.parse(event.data);
      } catch {
        return;
      }
      queueRun(data);
    });
  }

  window.addEventListener("pagehide", () => {
    if (stream) stream.close();
    stream = undefined;
    window.clearTimeout(reconnectTimer);
  });
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) {
      failures = 0;
      retryDelay = initialRetry;
      connect();
    }
  });
  if (window.__runNoticeTest) window.__runNoticeTest({triggerLabel, formatCutoffKST});
  connect();
})();
