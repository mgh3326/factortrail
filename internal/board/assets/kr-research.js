(() => {
  document.addEventListener("click", (event) => {
    const button = event.target.closest("[data-rank-sort]");
    if (!button) return;
    const table = button.closest("#market-snapshot-panel")?.querySelector("[data-market-ranking]");
    const body = table?.tBodies[0];
    if (!body) return;
    const key = button.dataset.rankSort;
    const rows = Array.from(body.rows).sort((a, b) => Number(b.dataset[key] || 0) - Number(a.dataset[key] || 0));
    rows.forEach((row, index) => {
      row.cells[0].textContent = String(index + 1);
      body.appendChild(row);
    });
  });

  document.addEventListener("submit", (event) => {
    const analysisForm = event.target.closest("form[data-analysis-run]");
    if (analysisForm) {
      const date = document.querySelector("#kr-analysis-date")?.value;
      const preset = document.querySelector("#kr-analysis-preset")?.value;
      if (date) analysisForm.elements.date.value = date;
      if (preset && analysisForm.elements.current_preset) analysisForm.elements.current_preset.value = preset;
      if (preset && analysisForm.hasAttribute("data-benchmark-preset") && analysisForm.elements.preset) analysisForm.elements.preset.value = preset;
      if (preset && !analysisForm.elements.provider && analysisForm.elements.preset) analysisForm.elements.preset.value = preset;
    }
    const form = event.target.closest("form[data-loading-label]");
    if (!form) return;
    const button = form.querySelector('button[type="submit"]');
    const loading = form.querySelector(".form-loading");
    if (button) {
      button.dataset.originalLabel = button.textContent;
      button.disabled = true;
      button.textContent = form.dataset.loadingLabel;
    }
    if (loading) loading.hidden = false;
  });

  document.body.addEventListener("htmx:afterRequest", (event) => {
    const form = event.detail.elt.closest("form[data-loading-label]");
    if (!form) return;
    const button = form.querySelector('button[type="submit"]');
    if (button) {
      button.disabled = false;
      button.textContent = button.dataset.originalLabel || "가져오기";
    }
  });

  const state = document.querySelector("[data-run-id][data-status-url]");
  if (!state || state.dataset.pending !== "true") return;
  // At most 100 reads, one every 3 s; three failed reads in a row stop the page (hk 9881).
  const maxReads = 100;
  const maxFailures = 3;
  const runNote = " · 실행 " + state.dataset.runId;
  let stopped = false;
  let reads = 0;
  let failures = 0;
  const stop = (text) => {
    state.textContent = text;
    state.dataset.pending = "false";
  };
  const scheduleNext = () => {
    if (reads >= maxReads) {
      stop("아직 실행 중입니다. 새로고침하면 다시 확인합니다." + runNote);
      return;
    }
    window.setTimeout(poll, 3000);
  };
  const poll = async () => {
    if (stopped) return;
    reads += 1;
    let result;
    try {
      const response = await fetch(state.dataset.statusUrl, {redirect: "error"});
      if (!response.ok && response.status !== 202) throw new Error("status");
      result = await response.json();
    } catch {
      failures += 1;
      if (failures >= maxFailures) {
        stop("실행 상태를 확인하지 못했습니다. 페이지를 새로고침해 주세요." + runNote);
        return;
      }
      scheduleNext();
      return;
    }
    failures = 0;
    if (result.status === "pending") {
      scheduleNext();
      return;
    }
    if (result.status === "computed") {
      window.location.assign(state.dataset.reloadUrl);
    } else if (result.status === "not_computable") {
      stop("필요한 입력이 부족해 계산할 수 없습니다.");
    } else {
      stop("분석 실행에 실패했습니다. 기존 저장 결과는 유지됩니다.");
    }
  };
  window.setTimeout(poll, 3000);
  window.addEventListener("pagehide", () => { stopped = true; }, {once: true});
})();
