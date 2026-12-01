(() => {
  const notice = document.getElementById("run-notice");
  const page = new URL(window.location.href);
  if (!notice || page.pathname !== "/" || page.searchParams.get("run")) return;

  const banner = document.getElementById("new-run");
  const disconnected = document.getElementById("run-disconnected");
  const query = new URLSearchParams({market: notice.dataset.market});
  const displayed = notice.dataset.displayedRun.toLowerCase();
  const pollInterval = 60000;
  const initialRetry = 15000;
  let requests = 0;
  let failures = 0;
  let retryDelay = initialRetry;
  let stream;
  let fallback;
  let reconnect;
  let refreshRetry;

  async function refresh() {
    const request = ++requests;
    window.clearTimeout(refreshRetry);
    try {
      const response = await fetch("/run-notice?" + query, {redirect: "error"});
      if (!response.ok) throw new Error("notice unavailable");
      const html = new DOMParser().parseFromString(await response.text(), "text/html");
      const current = html.querySelector("[data-latest-run]");
      if (!current) throw new Error("notice missing");
      if (request === requests) {
        const id = current.dataset.latestRun.toLowerCase();
        banner.hidden = id === "" || id === displayed;
      }
    } catch {
      if (request === requests && fallback === undefined) {
        refreshRetry = window.setTimeout(refresh, initialRetry);
      }
    }
  }

  function stopPolling() {
    window.clearInterval(fallback);
    window.clearTimeout(reconnect);
    fallback = undefined;
  }

  function poll() {
    if (fallback === undefined) {
      fallback = window.setInterval(refresh, pollInterval);
      void refresh();
    }
    if (window.EventSource) {
      reconnect = window.setTimeout(connect, retryDelay);
      retryDelay = Math.min(retryDelay * 2, pollInterval);
    }
  }

  function connect() {
    if (!window.EventSource) {
      disconnected.hidden = false;
      poll();
      return;
    }
    const current = new EventSource("/events?" + query);
    stream = current;
    let openedAt;
    let lastID;
    current.onopen = () => {
      if (stream !== current) return;
      openedAt = Date.now();
      stopPolling();
      disconnected.hidden = true;
      void refresh();
    };
    current.onerror = () => {
      if (stream !== current) return;
      disconnected.hidden = false;
      if (openedAt !== undefined && Date.now() - openedAt >= pollInterval) {
        failures = 0;
        retryDelay = initialRetry;
      }
      openedAt = undefined;
      if (++failures >= 3 || current.readyState === EventSource.CLOSED) {
        current.close();
        stream = undefined;
        poll();
      }
    };
    current.addEventListener("new_run", (event) => {
      if (stream !== current) return;
      const id = event.lastEventId.toLowerCase();
      if (!id || id === lastID) return;
      lastID = id;
      // SSE invalidates the fragment. Only a fresh upstream read may update
      // the banner, since an SSE snapshot can predate the most recent read.
      void refresh();
    });
  }

  window.addEventListener("pagehide", () => {
    if (stream) stream.close();
    stream = undefined;
    stopPolling();
    window.clearTimeout(refreshRetry);
    requests++;
  });
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) {
      failures = 0;
      retryDelay = initialRetry;
      connect();
    }
  });
  connect();
})();
