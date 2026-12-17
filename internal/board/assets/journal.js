(() => {
  'use strict';
  const form = document.querySelector('[data-journal-form]');
  const risk = form?.querySelector('.journal-risk');
  if (!form || !risk) return;
  const url = form.dataset.journalRiskUrl;
  const names = ['market', 'side', 'entry_price', 'initial_stop', 'target_1', 'target_2', 'target_3'];
  let timer, pending;
  function preview() {
    clearTimeout(timer);
    pending?.abort();
    timer = setTimeout(async () => {
      const request = new AbortController();
      pending = request;
      const body = new URLSearchParams();
      for (const name of names) {
        const field = form.elements.namedItem(name);
        if (field) body.set(name, field.value);
      }
      try {
        const response = await fetch(url, { method: 'POST', body, signal: request.signal });
        if (!response.ok) throw new Error();
        const html = await response.text();
        if (!request.signal.aborted && risk.isConnected) risk.innerHTML = html;
      } catch (_) {
        if (!request.signal.aborted && risk.isConnected) risk.textContent = '손익비를 계산하지 못했습니다.';
      }
    }, 180);
  }
  form.addEventListener('input', (event) => {
    if (names.includes(event.target.name)) preview();
  });
})();

(() => {
  'use strict';
  const chart = document.querySelector('[data-journal-chart]');
  if (!chart) return;
  const frame = chart.querySelector('[data-journal-chart-tf]');
  const output = chart.querySelector('[data-journal-chart-output]');
  const form = frame.form;
  const fields = /^(market|symbol|opened_at|closed_at|entry_price|exit_price|initial_stop|target_\d+|tp_(price|weight)_\d+)$/;
  let timer, pending;
  function preview() {
    clearTimeout(timer);
    pending?.abort();
    timer = setTimeout(async () => {
      const request = new AbortController();
      pending = request;
      const body = new URLSearchParams({ tf: frame.value, pending: form.elements.namedItem('pending').value });
      for (const [name, value] of new FormData(form)) {
        if (fields.test(name)) body.set(name, value);
      }
      try {
        const response = await fetch(chart.dataset.previewUrl, { method: 'POST', body, signal: request.signal });
        if (!response.ok) throw new Error();
        const html = await response.text();
        if (!request.signal.aborted) output.innerHTML = html;
      } catch (_) {
        if (!request.signal.aborted) output.textContent = '차트를 불러오지 못했습니다.';
      }
    }, 250);
  }
  frame.addEventListener('change', preview);
  form.addEventListener('input', (event) => {
    if (fields.test(event.target.name)) preview();
  });
})();
