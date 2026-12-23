// The answer sheet of an unrevealed quiz question (hk 9318): each item's form
// is saved when it changes, bars are picked by tapping the chart and a plan's R
// is shown from the typed prices. The server validates and stores every answer.
// Items show one at a time behind step cells and the reveal asks in a sheet on
// the same page (hk 10041); without this script every form shows.
(() => {
  'use strict';
  const MAX_BARS = 20;
  // The names the board gives concepts (quizConceptText; a Go test compares
  // them). The list is the same for every question, so it says nothing of a key.
  const CONCEPTS = {
    "order_block": "오더블록",
    "fvg": "FVG(공정가치 갭)",
    "liquidity_sweep": "유동성 스윕",
    "trendline": "추세선",
    "channel": "채널",
    "fakeout": "거짓 돌파",
    "trap": "트랩(함정)",
    "diamond": "다이아몬드",
    "adam_eve": "아담 앤 이브",
    "double": "이중 바닥·천장",
    "double_bottom": "이중 바닥",
    "double_top": "이중 천장",
    "cup_handle": "컵앤핸들",
    "head_shoulders": "헤드앤숄더",
    "inverse_head_and_shoulders": "역헤드앤숄더",
    "support_resistance": "지지와 저항",
    "support": "지지",
    "resistance": "저항",
    "risk_reward": "손익비",
    "stop": "손절",
    "stop_loss": "손절",
    "stop_and_risk": "손절과 위험 관리",
    "top_down": "하향식 분석",
    "chart_hygiene": "차트 정리",
    "pattern": "차트 패턴",
    "chart_pattern": "차트 패턴",
    "triangle": "삼각수렴",
    "wedge": "쐐기형",
    "flag": "깃발형",
    "rectangle": "박스권",
    "breakout": "돌파",
    "retest": "리테스트",
    "market_structure": "시장 구조",
    "pivot": "피벗",
    "fibonacci": "피보나치",
    "volume": "거래량",
    "trend": "추세"
  };

  const pad = (n) => String(n).padStart(2, '0');

  function kst(t) {
    const d = new Date((t + 9 * 3600) * 1000);
    return d.getUTCFullYear() + '-' + pad(d.getUTCMonth() + 1) + '-' + pad(d.getUTCDate()) + ' ' +
      pad(d.getUTCHours()) + ':' + pad(d.getUTCMinutes()) + ' KST';
  }

  const priceNames = ['entry', 'stop', 'tp1', 'tp2'];
  const priceText = (v) => /^\+?(?:\d+(?:\.\d*)?|\.\d+)$/.test(v) && /[1-9]/.test(v);

  function reward(entry, stop, tp1, tp2 = '') {
    const result = {first: '', second: '', warning: ''};
    const prices = [entry, stop, tp1, tp2].map((v) => (v ?? '').trim());
    if (!prices.slice(0, 3).every(priceText)) return result;
    // Use integer ticks so tiny differences and half-cent rounding match Go.
    const parts = prices.map((v) => (priceText(v) ? v.split('.') : ['0']));
    const decimals = Math.max(...parts.map(([, fraction = '']) => fraction.length));
    const [e, s, t, u] = parts.map(([whole, fraction = '']) =>
      BigInt((whole || '0') + fraction.padEnd(decimals, '0')));
    const risk = e - s;
    const gain = t - e;
    if (risk === 0n) result.warning = '손절가는 진입가와 달라야 합니다.';
    else if (gain === 0n || (gain > 0n) !== (risk > 0n)) {
      result.warning = '손절가는 진입가를 사이에 두고 목표의 반대쪽이어야 합니다.';
    }
    if (result.warning) return result;
    const ratio = (distance) => {
      const cents = (distance * 200n + risk) / (risk * 2n);
      return (cents / 100n) + '.' + String(cents % 100n).padStart(2, '0');
    };
    const trim = (v) => v.replace(/0+$/, '').replace(/\.$/, '');
    result.first = trim(ratio(gain));
    if (prices[3]) {
      if (priceText(prices[3]) && (risk > 0n ? u > t : u < t)) result.second = trim(ratio(u - e));
      else result.warning = '2차 목표는 1차 목표보다 더 멀어야 합니다.';
    }
    return result;
  }

  // Price and number inputs show thousands separators while they are not
  // being typed in; what is posted has none.
  const isPrice = (el) => el.getAttribute?.('inputmode') === 'decimal';
  const plain = (v) => v.replace(/[,\s]/g, '');
  const grouped = (v) => (/^\d+(\.\d*)?$/.test(plain(v))
    ? plain(v).replace(/^\d+/, (n) => n.replace(/\B(?=(\d{3})+(?!\d))/g, ','))
    : v);
  function regroup(form) {
    for (const el of form.querySelectorAll('input')) {
      if (isPrice(el) && el !== document.activeElement) el.value = grouped(el.value);
    }
  }

  // fields is the form as it is posted.
  function fields(form) {
    const out = new URLSearchParams();
    for (const el of form.querySelectorAll('input, select, textarea')) {
      if (!el.name || ((el.type === 'radio' || el.type === 'checkbox') && !el.checked)) continue;
      out.append(el.name, isPrice(el) ? plain(el.value) : el.value);
    }
    return out;
  }

  // missing says what an answer of kind still lacks, or nothing.
  function missing(kind, v) {
    const has = (name) => (v.get(name) || '').trim() !== '';
    switch (kind) {
      case 'yes_no': return has('value') ? '' : '예 또는 아니요를 고르세요';
      case 'choice': return has('correct') ? '' : '보기를 하나 이상 고르세요';
      case 'level': return has('price') ? '' : '가격을 입력하세요';
      case 'number': return has('value') ? '' : '숫자를 입력하세요';
      case 'plan': return has('decision') ? '' : '결정(진입·대기·패스)을 고르세요';
      case 'identify':
        if (!has('concept') || (v.get('concept') === 'other' && !has('concept_other'))) return '개념을 고르세요';
        return has('rationale') ? '' : '고른 이유를 적으세요';
      case 'free': return has('text') ? '' : '내용을 적으세요';
      case 'outcome_guess': return has('direction') ? '' : '방향을 고르세요';
      default: return '';
    }
  }

  const post = (url, body) => fetch(url, {
    method: 'POST', body, credentials: 'same-origin', keepalive: true,
    headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
  }).then((r) => r.json().then(
    (j) => ({ saved: r.ok && j.saved === true, message: j.message, answered: j.answered, state: j.state }),
    () => ({ saved: false, message: 'HTTP ' + r.status + ' · 새로 고친 뒤 다시 저장하세요' }),
  )).catch(() => ({ saved: false, message: '연결하지 못했습니다. 로그인이 끝났으면 새로 고치세요' }));

  // controller saves one item's form. One save runs at a time, so an older
  // answer never lands after a newer one. onSaved hears what the server says a
  // saved answer makes of the item.
  function controller(form, onSaved) {
    const status = form.querySelector('.quiz-save');
    const retry = form.querySelector('[data-retry]');
    const limit = form.querySelector('.quiz-limit');
    let stored = form.dataset.saved !== undefined;
    let sent = fields(form).toString(); // what needs no save
    let running = null;
    let again = false;

    const show = (state, text) => {
      status.dataset.state = state;
      status.textContent = text;
      retry.hidden = state !== 'failed';
    };

    const clearLimit = () => {
      limit.textContent = '';
      limit.hidden = true;
    };

    function save() {
      if (running) { again = true; return running; }
      const v = fields(form);
      const body = v.toString();
      const lack = missing(form.dataset.kind, v);
      if (lack) {
        show('incomplete', '아직 저장 안 됨 · ' + lack + (stored ? ' (전에 저장한 답은 그대로입니다)' : ''));
        return Promise.resolve();
      }
      if (body === sent) { show('saved', '저장됨'); return Promise.resolve(); }
      show('saving', '저장 중…');
      running = post(form.getAttribute('action'), body).then((res) => {
        running = null;
        // After a failure the stored answer is unknown: send even the same form.
        sent = res.saved ? body : null;
        stored = stored || res.saved;
        show(res.saved ? 'saved' : 'failed', res.saved ? res.message : '저장 실패 · ' + res.message);
        if (res.saved && typeof res.state === 'string') onSaved(res.answered === true, res.state);
        if (again) { again = false; return save(); }
        return undefined;
      });
      return running;
    }

    return {
      form,
      save,
      // flush saves what is not saved yet and waits for it.
      flush: () => (running || fields(form).toString() !== sent ? save() : Promise.resolve()),
      unsaved: () => status.dataset.state === 'failed' || status.dataset.state === 'incomplete',
      limit: (text) => { limit.textContent = text; limit.hidden = false; },
      clearLimit,
    };
  }

  function fillConcepts(select, other) {
    const current = select.dataset.value || '';
    while (select.children.length > 1) select.children[1].remove();
    const names = Object.values(CONCEPTS);
    const add = (value, text) => {
      const option = document.createElement('option');
      option.value = value;
      option.textContent = text;
      select.append(option);
    };
    for (const [id, name] of Object.entries(CONCEPTS).sort((a, b) => a[1].localeCompare(b[1], 'ko'))) {
      add(id, names.indexOf(name) === names.lastIndexOf(name) ? name : name + ' (' + id + ')');
    }
    add('other', '기타 (직접 입력)');
    const known = Object.hasOwn(CONCEPTS, current);
    select.value = current && !known ? 'other' : current;
    const input = other.querySelector('input');
    if (current && !known) input.value = current;
    other.hidden = select.value !== 'other';
  }

  function barRow(bar) {
    const li = document.createElement('li');
    li.dataset.t = String(bar.t);
    const input = (type, name, value) => {
      const el = document.createElement('input');
      el.type = type;
      el.name = name;
      el.value = value;
      return el;
    };
    const label = document.createElement('span');
    label.textContent = kst(bar.t) + ' · 고 ' + bar.h + ' / 저 ' + bar.l;
    const price = input('text', 'bar_price', '');
    price.setAttribute('inputmode', 'decimal');
    price.setAttribute('placeholder', '가격(선택)');
    price.setAttribute('aria-label', kst(bar.t) + ' 가격');
    const remove = document.createElement('button');
    remove.type = 'button';
    remove.dataset.remove = '';
    remove.textContent = '빼기';
    li.append(input('hidden', 'bar', String(bar.t)), label, price, remove);
    return li;
  }

  function init(sheet) {
    const chart = document.querySelector('.quiz-spots');
    const drawn = Boolean(chart?.querySelector('.quiz-chart-canvas'));
    const forms = Array.from(sheet.querySelectorAll('.quiz-answer'));
    for (const form of forms) {
      const select = form.querySelector('select[name="concept"]');
      if (select) fillConcepts(select, form.querySelector('.quiz-other'));
    }
    // The step cells hold which items are answered; the count of the bottom bar
    // and the sheet's list are read from them.
    const stepper = sheet.querySelector('.quiz-stepper');
    const steps = stepper ? Array.from(stepper.querySelectorAll('.quiz-step')) : [];
    const count = sheet.querySelector('.quiz-count');
    const answered = (step) => step.dataset.done !== undefined;
    function saved(form, done, text) {
      const state = form.querySelector('.quiz-state');
      if (state) {
        state.textContent = text;
        state.className = done ? 'quiz-state quiz-state-done' : 'quiz-state';
      }
      const step = steps.find((s) => s.dataset.step === form.dataset.seq);
      if (!step) return;
      if (done) step.dataset.done = ''; else delete step.dataset.done;
      const n = steps.filter(answered).length;
      if (count) count.textContent = n === 0 ? '답하지 않음' : '답함(' + n + '/' + steps.length + '문항)';
    }
    const controllers = forms.map((form) => controller(form, (done, text) => saved(form, done, text)));

    // The picked bars of every item, marked on the chart with the item's number.
    function mark() {
      if (!chart) return;
      chart.quizMarks = forms.flatMap((form) => Array.from(form.querySelectorAll('.quiz-bars li'), (li) => ({
        n: Number(form.dataset.seq), item: Number(form.dataset.seq), shape: 'bar', t: Number(li.dataset.t),
        price: li.querySelector('input[name="bar_price"]').value.replace(/[,\s]/g, ''),
      })));
      chart.quizRedraw?.();
    }

    let picking = null;
    function toggle(c, bar) {
      const list = c.form.querySelector('.quiz-bars');
      const rows = Array.from(list.querySelectorAll('li'));
      const row = rows.find((li) => Number(li.dataset.t) === bar.t);
      if (row) row.remove();
      else if (rows.length >= MAX_BARS) { c.limit('봉은 ' + MAX_BARS + '개까지 고를 수 있습니다'); return; }
      else list.append(barRow(bar));
      c.clearLimit();
      mark();
      c.save();
    }
    function pick(c) {
      picking = picking === c ? null : c;
      for (const other of controllers) {
        const button = other.form.querySelector('[data-pick]');
        if (!button) continue;
        button.setAttribute('aria-pressed', String(other === picking));
        button.textContent = other === picking ? '봉 고르는 중 · 누르면 끝' : '차트에서 봉 고르기';
      }
      if (chart) chart.onQuizTap = picking ? (bar) => toggle(c, bar) : null;
    }
    // Focusing another item on the chart ends the picking of this one's bars.
    const stopPicking = (seq) => {
      if (picking && picking.form.dataset.seq !== String(seq)) pick(picking);
    };
    if (chart) chart.onQuizFocus = stopPicking;

    // One item shows at a time. The others are hidden, not redrawn, so typed
    // text stays.
    const slots = Array.from(sheet.querySelectorAll('.quiz-slot'));
    const moves = stepper ? Array.from(stepper.querySelectorAll('.quiz-step-move')) : [];
    let current = slots.findIndex((slot) => slot.dataset.current !== undefined);
    function show(at) {
      current = at;
      slots.forEach((slot, i) => { slot.hidden = i !== at; });
      // A long question shows a window of five cells that keeps its width.
      const first = Math.max(0, Math.min(at - 2, steps.length - 5));
      steps.forEach((step, i) => {
        step.setAttribute('aria-pressed', String(i === at));
        step.hidden = stepper.dataset.many !== undefined && (i < first || i >= first + 5);
      });
      for (const move of moves) {
        const to = at + Number(move.dataset.move);
        move.disabled = to < 0 || to >= slots.length;
      }
      const position = stepper.querySelector('.quiz-step-count');
      if (position) position.textContent = slots[at].dataset.seq + '/' + slots.length;
    }
    // open shows another item where the operator already is on the page, and
    // focuses the chart on it as its item button does.
    function open(at) {
      if (at < 0 || at >= slots.length || at === current) return;
      const { scrollX, scrollY } = window;
      // A shorter item must not let the page move up under the finger.
      const body = document.body;
      if (body && scrollY !== undefined) body.style.minHeight = scrollY + window.innerHeight + 'px';
      show(at);
      stopPicking(slots[at].dataset.seq);
      chart?.querySelector('.quiz-focus-item[data-item="' + slots[at].dataset.seq + '"]')?.click();
      if (scrollY !== undefined) window.scrollTo(scrollX, scrollY);
    }
    if (stepper && slots.length) {
      stepper.hidden = false;
      const buttons = chart?.querySelector('.quiz-focus-items');
      if (buttons) buttons.hidden = true; // the step cells do their job
      show(Math.max(current, 0));
      steps.forEach((step, i) => step.addEventListener('click', () => open(i)));
      for (const move of moves) move.addEventListener('click', () => open(current + Number(move.dataset.move)));
    }

    for (const c of controllers) {
      const form = c.form;
      const button = form.querySelector('[data-pick]');
      if (button && !drawn) {
        button.disabled = true;
        button.textContent = '차트가 없어 봉을 고를 수 없습니다';
      }
      const r = form.querySelector('.quiz-r');
      regroup(form);
      form.addEventListener('focusin', (e) => { if (isPrice(e.target)) e.target.value = plain(e.target.value); });
      form.addEventListener('focusout', (e) => { if (isPrice(e.target)) e.target.value = grouped(e.target.value); });
      form.addEventListener('input', () => {
        c.clearLimit();
        if (r) {
          const v = fields(form);
          const result = reward(...priceNames.map((n) => v.get(n)));
          r.textContent = result.first || '—';
          const r2 = form.querySelector('.quiz-r2');
          if (r2) r2.textContent = result.second || '—';
          const warning = form.querySelector('.quiz-plan-warning');
          if (warning) {
            warning.textContent = result.warning;
            warning.hidden = !result.warning;
          }
        }
      });
      form.addEventListener('change', () => {
        const select = form.querySelector('select[name="concept"]');
        if (select) form.querySelector('.quiz-other').hidden = select.value !== 'other';
        regroup(form);
        mark();
        c.save();
      });
      form.addEventListener('submit', (e) => { e.preventDefault(); c.save(); });
      form.addEventListener('click', (e) => {
        const data = e.target.dataset || {};
        if ('pick' in data) pick(c);
        else if ('retry' in data) c.save();
        else if ('remove' in data) {
          e.target.parentElement.remove();
          c.clearLimit();
          mark();
          c.save();
        }
      });
    }
    mark();

    // Reveal asks in a sheet. Its confirm button works once the saves have
    // landed, and what is not saved is said there.
    const reveal = sheet.querySelector('.quiz-reveal');
    const dialog = sheet.querySelector('.quiz-sheet');
    if (!reveal || !dialog) return;
    const unanswered = dialog.querySelector('.quiz-sheet-unanswered');
    const unsaved = dialog.querySelector('.quiz-sheet-unsaved');
    const confirm = dialog.querySelector('.quiz-confirm button');
    const readWarning = dialog.querySelector('.quiz-sheet-read');
    function list(seqs = steps.filter((s) => !answered(s)).map((s) => s.dataset.step)) {
      const left = seqs.map((seq) => seq + '번');
      unanswered.hidden = !left.length;
      unanswered.querySelector('span').textContent = left.join(', ');
    }
    // The sheet may be closed and opened again while a save runs. Only the
    // latest opening waits for every save, so only it may enable the button.
    let opening = 0;
    reveal.addEventListener('submit', async (e) => {
      e.preventDefault();
      const mine = ++opening;
      confirm.disabled = true;
      unsaved.hidden = true;
      if (readWarning) readWarning.hidden = true;
      list();
      dialog.showModal();
      await Promise.all(controllers.map((c) => c.flush()));
      if (mine !== opening || !dialog.open) return;
      list();
      const left = controllers.filter((c) => c.unsaved()).map((c) => c.form.dataset.seq + '번');
      unsaved.hidden = !left.length;
      unsaved.textContent = left.length ? '저장되지 않은 문항: ' + left.join(', ') + '. 공개하면 저장된 답만 남습니다.' : '';
      try {
        const response = await fetch(dialog.dataset.stateUrl, {credentials: 'same-origin', cache: 'no-store'});
        if (!response.ok) throw new Error(String(response.status));
        const state = await response.json();
        if (mine !== opening || !dialog.open) return;
        if (state.revealed === true) {
          window.location.reload();
          return;
        }
        if (state.revealed !== false || !Array.isArray(state.items) || state.items.some(
          (item) => !Number.isInteger(item?.seq) || typeof item.missing !== 'string'
        )) throw new Error('Invalid question state');
        list(state.items.filter((item) => item.missing).map((item) => item.seq));
      } catch {
        if (mine !== opening || !dialog.open) return;
        if (readWarning) readWarning.hidden = false;
      }
      confirm.disabled = false;
    });
    dialog.querySelector('.quiz-sheet-cancel').addEventListener('click', () => dialog.close());
    dialog.addEventListener('keydown', (e) => {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      dialog.close();
    });
    dialog.addEventListener('close', () => reveal.querySelector('button').focus());
  }

  window.quizAnswer = { reward };
  const scan = () => document.querySelectorAll('.quiz-answers').forEach(init);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
})();
