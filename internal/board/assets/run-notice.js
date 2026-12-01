(() => {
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
  async function applyRun(event) {
    const runId = (event.run_id || "").toLowerCase();
    if (!runId || runId === displayed || updating) return;
    const current = document.getElementById("board-rows");
    if (!current) {
      if (bannerLink) {
        bannerLink.href = "/?market=" + encodeURIComponent(market) +
          "&run=" + encodeURIComponent(event.run_id);
      }
      if (banner) banner.hidden = false;
      return;
    }
    updating = true;
    try {
      const params = new URLSearchParams({
        market,
        board: new URL(window.location.href).searchParams.get("board") || "buy",
        run: event.run_id,
      });
      const filter = new URL(window.location.href).searchParams.get("q");
      if (filter) params.set("q", filter);
      if (displayed) params.set("prev_run", displayed);
      const response = await fetch("/?" + params, {
        headers: {"HX-Request": "true"},
        redirect: "error",
      });
      if (!response.ok) throw new Error("run refresh unavailable");
      const html = new DOMParser().parseFromString(await response.text(), "text/html");
      const rows = html.getElementById
        ? html.getElementById("board-rows")
        : html.querySelector("#board-rows");
      if (!rows) throw new Error("run refresh missing");
      current.replaceWith(rows);
      displayed = runId;
      notice.dataset.displayedRun = event.run_id;
      if (liveText) {
        liveText.textContent = `${triggerLabel(event.trigger_kind)} ${formatCutoffKST(event.cutoff_at)}`;
      }
      if (liveUpdate) liveUpdate.hidden = false;
      if (banner) banner.hidden = true;
    } catch {
      // The rows stay on the displayed run; the banner links to the new one.
      if (bannerLink) {
        bannerLink.href = "/?market=" + encodeURIComponent(market) +
          "&run=" + encodeURIComponent(event.run_id);
      }
      if (banner) banner.hidden = false;
    } finally {
      updating = false;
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
      if (!data || data.market !== market) return;
      void applyRun(data);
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
