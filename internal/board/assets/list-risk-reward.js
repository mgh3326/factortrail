(() => {
  'use strict';
  const form = document.querySelector('[data-rr-list-budget]');
  if (!form?.dataset.rrKey) return;
  const key = 'board.risk-percent.' + form.dataset.rrKey;
  const percent = form.elements.namedItem('rr_percent');
  try {
    if (form.dataset.rrSubmitted === 'true') {
      if (form.dataset.rrValidPercent === 'true') localStorage.setItem(key, percent.value);
    } else {
      percent.value = localStorage.getItem(key) || percent.value;
    }
  } catch (_) {
    // Sizing still works when browser storage is unavailable.
  }
})();
