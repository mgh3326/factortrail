(() => {
  const root = document.getElementById("latest-refresh");
  if (!root) return;

  const market = root.dataset.market || "";
  let shownAt = Number(root.dataset.fetchedAt || 0);
  let shownRun = root.dataset.runId || "";
  const loading = root.querySelector("[data-refresh-loading]");
  const refreshLatest = () => {
    const params = new URLSearchParams();
    params.set("market", market);
    const board = document.querySelector('#run-picker input[name="board"]');
    params.set("board", board ? board.value : "buy");
    const filter = document.getElementById("q");
    if (filter && filter.value) params.set("q", filter.value);
    const section = document.getElementById("board-rows");
    const limit = section ? Number(section.dataset.limit || 20) : 20;
    if (limit > 20) params.set("limit", String(limit));
    if (shownRun) params.set("prev_run", shownRun);
    window.location.assign("/?" + params);
  };
  const kstStamp = (ms) => {
    const parts = Object.fromEntries(new Intl.DateTimeFormat("en-GB", {
      timeZone: "Asia/Seoul", year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", hourCycle: "h23"
    }).formatToParts(new Date(ms)).map((p) => [p.type, p.value]));
    return `${parts.year}-${parts.month}-${parts.day} ${parts.hour}:${parts.minute} KST`;
  };
  // newerThan orders runs as the server does: cutoff, then stored time, then
  // id. A field the page does not know (a run swapped in by a live event
  // carries no stored time) cannot rule the status out, so it counts as newer
  // and the page reloads to the authoritative default.
  const newerThan = (state, notice) => {
    const cutoff = Date.parse((notice && notice.dataset.displayedCutoff) || "");
    if (Number.isNaN(cutoff) || state.cutoff_at > cutoff) return true;
    if (state.cutoff_at < cutoff) return false;
    const stored = Number((notice && notice.dataset.displayedStored) || "");
    if (!stored || state.stored_at > stored) return true;
    if (state.stored_at < stored) return false;
    return (state.run_id || "").toLowerCase() > ((notice && notice.dataset.displayedRun) || "").toLowerCase();
  };
  const poll = async () => {
    try {
      const response = await fetch("/latest-status?" + new URLSearchParams({market}), {redirect: "error"});
      if (!response.ok) throw new Error("status");
      const state = await response.json();
      // The header may have been swapped by run-notice.js on a live run event;
      // the displayed run is what the page shows now, not what this script
      // last saw.
      const runNotice = document.getElementById("run-notice");
      const displayed = ((runNotice && runNotice.dataset.displayedRun) || shownRun).toLowerCase();
      const current = (state.run_id || "").toLowerCase();
      const same = current === displayed;
      const fresh = state.fetched_at > shownAt;
      if (fresh) {
        shownAt = state.fetched_at;
        root.dataset.fetchedAt = String(shownAt);
        // Only a run newer than the one on screen moves the page. A status
        // for the run this script first saw, finishing after a live event
        // showed a newer one, is old news and leaves the header alone. A
        // successful empty answer (AT has no run) replaces a shown run too.
        if (current ? newerThan(state, runNotice) && !same : displayed && !state.loading && !state.failed) {
          refreshLatest();
          return;
        }
        if (same) {
          const receipt = document.querySelector("#latest-freshness [data-receipt]");
          if (receipt) receipt.textContent = kstStamp(shownAt);
          if (!state.run_id) {
            if (loading) loading.remove();
            const empty = document.getElementById("latest-empty-state");
            if (empty) empty.textContent = "선택한 시장에 저장된 점수 회차가 없습니다.";
          }
          shownRun = state.run_id || "";
          root.dataset.runId = shownRun;
        }
      }
      // The generic error banner describes the cache's run, so it exists only
      // while that run is the one on screen and the cache is failing.
      const banner = root.querySelector("[data-refresh-error]");
      if (banner && (!state.failed || !same)) banner.remove();
      // The stale reason follows every poll: it appears when a refresh fails
      // and goes away when the cache recovers. It is only written while the
      // header shows the run the status describes.
      if (same) {
        const heading = document.getElementById("latest-freshness");
        let reason = document.getElementById("freshness-reason");
        if (!state.stale_reason || !heading) {
          if (reason) reason.remove();
        } else {
          if (!reason) {
            reason = document.createElement("p");
            reason.id = "freshness-reason";
            reason.className = "muted";
            reason.setAttribute("role", "status");
            heading.insertAdjacentElement("afterend", reason);
          }
          reason.textContent = "오래된 값일 수 있음 · " + state.stale_reason;
        }
      }
      if (state.failed && same) {
        if (loading) loading.remove();
        const empty = document.getElementById("latest-empty-state");
        if (empty) empty.textContent = "회차를 불러오지 못했습니다. 잠시 후 다시 시도합니다.";
        if (!root.querySelector("[data-refresh-error]")) {
          const notice = document.createElement("p");
          notice.className = "muted";
          notice.setAttribute("role", "status");
          notice.dataset.refreshError = "";
          notice.textContent = "새 회차를 불러오지 못했습니다. 마지막 저장 회차를 표시합니다.";
          root.append(notice);
        }
      }
      window.setTimeout(poll, state.loading ? 500 : 2000);
    } catch (_) {
      window.setTimeout(poll, 2000);
    }
  };
  window.setTimeout(poll, 250);
})();

(() => {
  const movers = document.querySelector('#movers[hx-get^="/movers"]');
  if (!movers) return;

  let scrollLeft = 0;
  document.body.addEventListener("htmx:beforeRequest", (event) => {
    const section = event.detail.elt;
    if (section.id === "movers" && (document.hidden || section.contains(document.activeElement))) {
      event.preventDefault();
    }
  });
  document.body.addEventListener("htmx:beforeSwap", (event) => {
    const section = event.detail.target;
    if (section.id !== "movers") return;
    if (section.contains(document.activeElement)) {
      event.detail.shouldSwap = false;
      return;
    }
    scrollLeft = section.querySelector(".movers-scroll")?.scrollLeft ?? 0;
  });
  document.body.addEventListener("htmx:afterSwap", (event) => {
    const section = event.target;
    if (section.id !== "movers") return;
    const scroller = section.querySelector(".movers-scroll");
    if (scroller) scroller.scrollLeft = scrollLeft;
  });
})();
