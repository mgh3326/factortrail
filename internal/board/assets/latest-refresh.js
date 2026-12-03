(() => {
  const root = document.getElementById("latest-refresh");
  if (!root) return;

  const market = root.dataset.market || "";
  const shownAt = Number(root.dataset.fetchedAt || 0);
  const loading = root.querySelector("[data-refresh-loading]");
  const poll = async () => {
    try {
      const response = await fetch("/latest-status?" + new URLSearchParams({market}), {redirect: "error"});
      if (!response.ok) throw new Error("status");
      const state = await response.json();
      if (state.fetched_at > shownAt) {
        window.location.reload();
        return;
      }
      if (state.failed) {
        if (loading) loading.remove();
        const empty = document.getElementById("latest-empty-state");
        if (empty) empty.textContent = "회차를 불러오지 못했습니다. 잠시 후 다시 시도합니다.";
        let notice = root.querySelector("[data-refresh-error]");
        if (!notice) {
          notice = document.createElement("p");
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
