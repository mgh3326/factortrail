(() => {
  const root = document.getElementById("latest-refresh");
  if (!root) return;

  const market = root.dataset.market || "";
  let shownAt = Number(root.dataset.fetchedAt || 0);
  let shownRun = root.dataset.runId || "";
  let shownRev = Number(root.dataset.rev || 0);
  let generation = root.dataset.cacheGeneration || "";
  let liveRun = "";
  let liveAttempt = 0;
  const loading = root.querySelector("[data-refresh-loading]");
  const refreshLatest = (displayed) => {
    const params = new URLSearchParams();
    params.set("market", market);
    const board = document.querySelector('#run-picker input[name="board"]');
    params.set("board", board ? board.value : "buy");
    const filter = document.getElementById("q");
    if (filter && filter.value) params.set("q", filter.value);
    const section = document.getElementById("board-rows");
    const limit = section ? Number(section.dataset.limit || 20) : 20;
    if (limit > 20) params.set("limit", String(limit));
    if (displayed) params.set("prev_run", displayed);
    window.location.assign("/?" + params);
  };
  const kstStamp = (ms) => {
    const parts = Object.fromEntries(new Intl.DateTimeFormat("en-GB", {
      timeZone: "Asia/Seoul", year: "numeric", month: "2-digit", day: "2-digit",
      hour: "2-digit", minute: "2-digit", hourCycle: "h23"
    }).formatToParts(new Date(ms)).map((p) => [p.type, p.value]));
    return `${parts.year}-${parts.month}-${parts.day} ${parts.hour}:${parts.minute} KST`;
  };
  const poll = async () => {
    try {
      const runNotice = document.getElementById("run-notice");
      const runAtRequest = runNotice?.dataset.displayedRun;
      const response = await fetch("/latest-status?" + new URLSearchParams({market}), {redirect: "error"});
      if (!response.ok) throw new Error("status");
      const state = await response.json();
      const rows = document.getElementById("board-rows");
      const displayed = rows ? ((runNotice && runNotice.dataset.displayedRun) || shownRun).toLowerCase() : "";
      const current = (state.run_id || "").toLowerCase();
      const same = current === displayed;
      const generationChanged = (state.cache_generation || "") !== generation;
      const reconciled = generationChanged && state.fetched_at > 0 && !state.failed && !state.stale_reason;
      // The first poll started after a live swap records the attempt already
      // in flight. Only a later successful attempt can disprove that run at
      // the same revision.
      const liveMismatch = Boolean(displayed) && displayed !== shownRun.toLowerCase() && !same;
      if (!liveMismatch || runAtRequest !== runNotice?.dataset.displayedRun) {
        liveRun = "";
      } else if (liveRun !== displayed) {
        liveRun = displayed;
        liveAttempt = state.attempt_at;
      }
      const checkedAfterSwap = liveRun === displayed && state.attempt_at > liveAttempt &&
        state.fetched_at >= state.attempt_at && !state.loading && !state.failed && !state.stale_reason;
      const moved = reconciled || (!generationChanged && state.rev > shownRev);
      if (!same && (moved || checkedAfterSwap)) {
        refreshLatest(displayed);
        return;
      }
      if (reconciled) {
        generation = state.cache_generation || "";
        shownRev = state.rev;
      } else if (!generationChanged) {
        shownRev = Math.max(shownRev, state.rev);
      }
      const heading = document.getElementById("latest-freshness");
      const receipt = document.querySelector("#latest-freshness [data-receipt]");
      // Only a matching status can replace the receipt for the displayed rows.
      if (same && (reconciled || (!generationChanged && state.fetched_at > shownAt))) {
        shownAt = state.fetched_at;
        root.dataset.fetchedAt = String(shownAt);
        if (heading) heading.dataset.receivedAt = String(shownAt);
        if (receipt) receipt.textContent = kstStamp(shownAt);
        if (!state.run_id) {
          if (loading) loading.remove();
          const empty = document.getElementById("latest-empty-state");
          if (empty) empty.textContent = "선택한 시장에 저장된 점수 회차가 없습니다.";
        }
        shownRun = state.run_id || "";
        root.dataset.runId = shownRun;
      }
      const banner = root.querySelector("[data-refresh-error]");
      const showFailure = same || generationChanged;
      if (banner && (!state.failed || !showFailure)) banner.remove();

      const marketWarning = Boolean(displayed) && (state.failed || (generationChanged && !reconciled));
      let reason = document.getElementById("freshness-reason");
      if (same || marketWarning || reason?.dataset.marketWarning) {
        let message = same || state.failed ? state.stale_reason : "";
        if (!message && marketWarning) {
          message = state.failed ? "새 회차 조회 실패" : "최신 회차 확인 중";
        }
        if (!message || !heading) {
          if (reason) reason.remove();
        } else {
          if (!reason) {
            reason = document.createElement("p");
            reason.id = "freshness-reason";
            reason.className = "muted";
            reason.setAttribute("role", "status");
            heading.insertAdjacentElement("afterend", reason);
          }
          reason.dataset.marketWarning = marketWarning ? "true" : "";
          const receivedAt = Number(heading.dataset.receivedAt);
          const age = receivedAt > 0 ? Math.max(0, Math.floor((Date.now() - receivedAt) / 60000)) : null;
          // The status can carry the receipt of a different run. Use the
          // timestamp from the heading, which also follows live row swaps.
          message = message.split(" · 마지막 정상 수신 ")[0];
          if (age !== null) message += ` · 마지막 정상 수신 후 ${age}분`;
          reason.textContent = "오래된 값일 수 있음 · " + message;
        }
      }
      if (state.failed && showFailure) {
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
