(() => {
  const notice = document.getElementById("run-notice");
  const page = new URL(window.location.href);
  if (!notice || page.pathname !== "/" || page.searchParams.get("run")) return;

  const banner = document.getElementById("new-run");
  const disconnected = document.getElementById("run-disconnected");
  const query = new URLSearchParams({market: notice.dataset.market});
  const displayed = notice.dataset.displayedRun.toLowerCase();
  let latest = displayed;
  let updates = 0;
  let refreshes = 0;
  let failures = 0;
  let openedAt = 0;
  let stream;
  let fallback;

  function show(id) {
    id = id.toLowerCase();
    if (id === latest) return;
    latest = id;
    updates++;
    banner.hidden = id === "" || id === displayed;
  }

  async function refresh() {
    const version = updates;
    const request = ++refreshes;
    try {
      const response = await fetch("/run-notice?" + query, {redirect: "error"});
      if (!response.ok) return;
      const html = new DOMParser().parseFromString(await response.text(), "text/html");
      const current = html.querySelector("[data-latest-run]");
      // An SSE notice received during this request takes precedence.
      if (current && request === refreshes && updates === version) show(current.dataset.latestRun);
    } catch {
      // Keep the current notice when Access or the upstream is unavailable.
    }
  }

  function poll() {
    if (stream) stream.close();
    disconnected.hidden = false;
    void refresh();
    fallback = window.setInterval(refresh, 60000);
  }

  function connect() {
    if (!window.EventSource) {
      poll();
      return;
    }
    stream = new EventSource("/events?" + query);
    stream.onopen = () => {
      openedAt = Date.now();
      disconnected.hidden = true;
      void refresh();
    };
    stream.onerror = () => {
      disconnected.hidden = false;
      if (openedAt && Date.now() - openedAt >= 60000) failures = 0;
      openedAt = 0;
      if (++failures >= 3 || stream.readyState === EventSource.CLOSED) poll();
    };
    stream.addEventListener("new_run", (event) => {
      if (event.lastEventId) show(event.lastEventId);
    });
  }

  window.addEventListener("pagehide", () => {
    if (stream) stream.close();
    window.clearInterval(fallback);
    refreshes++;
  });
  window.addEventListener("pageshow", (event) => {
    if (event.persisted) {
      failures = 0;
      connect();
    }
  });
  connect();
})();
