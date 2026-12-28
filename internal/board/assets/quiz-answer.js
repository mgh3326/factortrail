// The answer sheet of an unrevealed quiz question (hk 9318): each item's form
// is saved when it changes, bars are marked explicitly and a plan's R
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
  const canonicalPrice = (v) => v.replace(/^\+/, '').replace(/^0+(?=\d)/, '')
    .replace(/^\./, '0.').replace(/(\.\d*?[1-9])0+$|\.0*$/, '$1');
  const samePrice = (a, b) => canonicalPrice(a) === canonicalPrice(b);
  const priceText = (v) => typeof v === 'string' && /^\+?(?:\d+(?:\.\d*)?|\.\d+)$/.test(v) && /[1-9]/.test(v);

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
  const isPrice = (el) => el?.getAttribute?.('inputmode') === 'decimal';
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

  // A touch sends its click after the finger lifts; a release that has made
  // none by then makes none.
  const CLICK_WAIT = 400;

  // A press lasts from pointer down to its click, its cancel or a release that
  // makes no click, and a key does not end it. draw holds what would move or
  // resize a choice under the pointer, the latest for each key, and draws it
  // when the press ends (hk 10100). ended is called then.
  function presses(ended) {
    let press = null;
    const held = new Map();
    const end = (p) => {
      if (!p || press !== p) return;
      press = null;
      const draws = [...held.values()];
      held.clear();
      for (const draw of draws) draw();
      ended();
    };
    const own = (e) => press !== null && e.pointerId === press.id;
    const lost = (e) => own(e) && !press.released;
    const on = (type, fn) => document.addEventListener(type, fn, true);
    on('pointerdown', (e) => {
      if (e.isPrimary !== false) press = {id: e.pointerId, mouse: e.pointerType === 'mouse', released: false};
    });
    on('pointerup', (e) => {
      if (!own(e)) return;
      const p = press;
      p.released = true;
      // A mouse has clicked by the time a timer runs.
      setTimeout(() => end(p), p.mouse ? 0 : CLICK_WAIT);
    });
    on('click', () => { if (press?.released) end(press); }); // a key clicks before the release
    on('pointercancel', (e) => { if (own(e)) end(press); });
    // A lost pointer ends the press too: its capture, the window, a menu or
    // list that keeps the release, or a mouse that moves with no button down.
    on('lostpointercapture', (e) => { if (lost(e)) end(press); });
    on('pointermove', (e) => { if (lost(e) && press.mouse && e.buttons === 0) end(press); });
    on('contextmenu', () => { if (press?.mouse) end(press); });
    on('change', (e) => { if (e.target?.tagName?.toLowerCase() === 'select') end(press); });
    window.addEventListener('blur', () => end(press));
    return {
      active: () => press !== null,
      draw: (key, fn) => { if (press) held.set(key, fn); else fn(); },
    };
  }

  // controller saves one item's form. One save runs at a time, so an older
  // answer never lands after a newer one. onSaved hears what the server says a
  // saved answer makes of the item. draw puts the save line on the page.
  function controller(form, onSaved, draw) {
    const status = form.querySelector('.quiz-save');
    const retry = form.querySelector('[data-retry]');
    const limit = form.querySelector('.quiz-limit');
    let stored = form.dataset.saved !== undefined;
    let receipt = form.dataset.late !== undefined ? status.textContent : '저장됨';
    let sent = fields(form).toString(); // what needs no save
    let tried = sent; // the input the latest save looked at
    let running = null;
    let again = false;
    let state = status.dataset.state; // of the latest save, drawn or not
    let warned = null; // the unstored input holds() has already answered for

    const show = (next, text) => {
      state = next;
      if (next === 'saved') warned = null;
      draw(status, () => {
        status.dataset.state = next;
        status.textContent = text;
        retry.hidden = next !== 'failed';
      });
    };

    const clearLimit = () => {
      limit.textContent = '';
      limit.hidden = true;
    };

    function save() {
      if (running) { again = true; return running; }
      const v = fields(form);
      const body = v.toString();
      tried = body;
      const lack = missing(form.dataset.kind, v);
      if (lack) {
        show('incomplete', '아직 저장 안 됨 · ' + lack + (stored ? ' (전에 저장한 답은 그대로입니다)' : ''));
        return Promise.resolve();
      }
      if (body === sent) { show('saved', receipt); return Promise.resolve(); }
      show('saving', '저장 중…');
      running = post(form.getAttribute('action'), body).then((res) => {
        running = null;
        // After a failure the stored answer is unknown: send even the same form.
        sent = res.saved ? body : null;
        stored = stored || res.saved;
        if (res.saved && deadline) receipt = res.message;
        show(res.saved ? 'saved' : 'failed', res.saved ? res.message : '저장 실패 · ' + res.message);
        if (res.saved) onSaved(res.answered === true, res.state, v);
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
      unsaved: () => state === 'failed' || state === 'incomplete',
      // pending is a save still running, or input no save has looked at.
      pending: () => {
        const input = fields(form).toString();
        return running !== null || (input !== sent && input !== tried);
      },
      // holds is true once for each input that leaving the page would lose.
      holds: () => {
        const input = fields(form).toString();
        if ((state !== 'failed' && state !== 'incomplete') || input === sent || input === warned) return false;
        warned = input;
        return true;
      },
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

  function barRow(bar, labelTime = kst(bar.t)) {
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
    label.textContent = labelTime + ' · 고 ' + bar.h + ' / 저 ' + bar.l;
    const price = input('text', 'bar_price', '');
    price.setAttribute('inputmode', 'decimal');
    price.setAttribute('placeholder', '가격(선택)');
    price.setAttribute('aria-label', labelTime + ' 가격');
    const remove = document.createElement('button');
    remove.type = 'button';
    remove.dataset.remove = '';
    remove.textContent = '표시 뺌';
    li.append(input('hidden', 'bar', String(bar.t)), label, price, remove);
    return li;
  }

  function init(sheet) {
    const chart = document.querySelector('.quiz-spots');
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
      if (count) count.textContent = steps.length + '문항 중 ' + n + '개 답함';
    }
    const stops = new Map();
    const stopFor = (form, v) => v.get(form.dataset.kind === 'plan' ? 'stop' : 'price');
    function rememberStop(form, v) {
      if (form.dataset.kind !== 'plan' && form.dataset.stop === undefined) return;
      const stop = stopFor(form, v);
      if (priceText(stop)) stops.set(form.dataset.seq, stop);
      else stops.delete(form.dataset.seq);
    }
    const phone = window.matchMedia?.('(max-width: 599.98px)');
    const bar = sheet.querySelector('.quiz-bar');
    const scrollRoot = document.documentElement;
    function measureBar() {
      const height = bar.getBoundingClientRect().height;
      if (height) scrollRoot.style.setProperty('--quiz-bar-height', height + 'px');
    }
    if (bar && window.ResizeObserver) new ResizeObserver(measureBar).observe(bar);
    // A scroll while a pointer is down would move the control from under it, so
    // it waits: the end of the press calls this again (hk 10411).
    function keepAnswerVisible() {
      const field = document.activeElement;
      if (press.active() || !bar || !phone?.matches || !field?.matches('.quiz-answer input, .quiz-answer select, .quiz-answer textarea, .quiz-answer button')) return;
      requestAnimationFrame(() => {
        if (!press.active() && document.activeElement === field) field.scrollIntoView({block: 'nearest', inline: 'nearest'});
      });
    }
    const typingPrice = (el) => isPrice(el) && ['entry', 'stop', 'tp1', 'tp2', 'price', 'bar_price'].includes(el.name);
    const fold = (el) => document.body?.classList.toggle('quiz-price-focus', Boolean(phone?.matches && typingPrice(el)));
    // Unfolding and folding move what is below the chart, so both wait for a
    // press to end, and are done after its click.
    const press = presses(() => setTimeout(() => {
      fold(document.activeElement);
      keepAnswerVisible();
    }));
    const controllers = forms.map((form) => {
      if (form.dataset.saved !== undefined) rememberStop(form, fields(form));
      return controller(form, (done, text, v) => {
        rememberStop(form, v);
        if (typeof text === 'string') press.draw(form, () => saved(form, done, text));
        redrawPrices();
      }, press.draw);
    });

    let active = forms[0];
    const redrawPrices = () => press.draw('prices', () => updatePrices(active));
    function updatePrices(form) {
      if (!form) return;
      const seq = form.dataset.seq;
      const v = fields(form);
      const plan = form.dataset.kind === 'plan';
      const stop = stopFor(form, v);
      const others = [...stops].filter(([item]) => item !== seq).map(([seq, price]) => ({seq, price}));
      const choices = form.querySelector('.quiz-stop-choices');
      if (choices) {
        const wanted = others.filter((other) => !(priceText(stop) && samePrice(stop, other.price)))
          .map((other) => ({price: grouped(other.price), text: other.seq + '번 값 넣기 · ' + grouped(other.price)}));
        // Only a changed choice is redrawn: the others keep their button, and
        // with it the keyboard focus.
        for (const button of Array.from(choices.children)) {
          if (!wanted.some(({text}) => text === button.textContent)) button.remove();
        }
        wanted.forEach(({price, text}, i) => {
          const at = choices.children[i];
          if (at?.textContent === text) return;
          const button = document.createElement('button');
          button.type = 'button';
          button.textContent = text;
          button.addEventListener('click', () => {
            const field = form.querySelector('input[name="stop"]');
            field.value = price;
            field.focus();
            field.dispatchEvent(new Event('input', {bubbles: true}));
            field.dispatchEvent(new Event('change', {bubbles: true}));
          });
          choices.insertBefore(button, at ?? null);
        });
        while (choices.children.length > wanted.length) choices.children[wanted.length].remove();
        choices.hidden = !wanted.length;
      }
      if (!chart) return;
      chart.quizLivePlan = plan
        ? Object.fromEntries(priceNames.map((name) => [name, priceText(v.get(name)) ? v.get(name) : '']))
        : form.dataset.stop !== undefined && priceText(stop) ? {stop} : null;
      chart.quizOtherStops = others;
      chart.quizRedraw?.();
    }

    const rowsOf = (form) => Array.from(form?.querySelectorAll('.quiz-bars li') || []);
    function mark() {
      if (!chart) return;
      chart.quizMarks = rowsOf(active).map((li) => ({
        n: Number(li.dataset.mark), item: Number(active.dataset.seq), shape: 'bar', t: Number(li.dataset.t),
        price: plain(li.querySelector('input[name="bar_price"]').value), marked: true,
      }));
      chart.quizRedraw?.();
    }

    const rowOn = (bar) => rowsOf(active).find((li) => Number(li.dataset.t) === bar.t);
    if (chart) {
      chart.quizBarAction = (bar) => active?.dataset.kind === 'identify' ? (rowOn(bar) ? '표시 뺌' : '이 봉 표시') : '';
      chart.onQuizMark = (bar, date) => {
        if (active?.dataset.kind !== 'identify') return;
        const c = controllers.find(({form}) => form === active);
        const row = rowOn(bar);
        const rows = rowsOf(active);
        const list = active.querySelector('.quiz-bars');
        if (row) row.remove();
        else if (rows.length >= MAX_BARS) { c.limit('봉은 ' + MAX_BARS + '개까지 고를 수 있습니다'); return; }
        else {
          const added = barRow(bar, date);
          numberRow(list, added);
          list.append(added);
        }
        c.clearLimit();
        mark();
        c.save();
      };
    }

    function numberRow(list, row) {
      const n = Number(list.dataset.lastMark || 0) + 1;
      list.dataset.lastMark = String(n);
      row.dataset.mark = String(n);
      const label = row.querySelector('span');
      label.textContent = n + '번 · ' + label.textContent;
    }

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
      focusItem(at);
      if (scrollY !== undefined) window.scrollTo(scrollX, scrollY);
    }
    function focusItem(at) {
      active = forms[at];
      chart?.querySelector('.quiz-focus-item[data-item="' + slots[at].dataset.seq + '"]')?.click();
      redrawPrices();
      mark();
    }
    if (stepper && slots.length) {
      stepper.hidden = false;
      const buttons = chart?.querySelector('.quiz-focus-items');
      if (buttons) buttons.hidden = true; // the step cells do their job
      show(Math.max(current, 0));
      steps.forEach((step, i) => step.addEventListener('click', () => open(i)));
      for (const move of moves) move.addEventListener('click', () => open(current + Number(move.dataset.move)));
    }

    // A bar pick needs the drawn chart, which arrives after the sheet.
    const picks = controllers.map(({form}) => form.querySelector('.quiz-pick-note')).filter(Boolean)
      .map((note) => ({note, ready: note.textContent}));
    function pickNotes() {
      for (const {note, ready} of picks) {
        press.draw(note, () => {
          const state = chart?.quizChartState;
          note.textContent = state === 'drawn' ? ready
            : state === 'waiting' ? '차트를 기다리는 중입니다.' : '차트가 없어 봉을 고를 수 없습니다';
        });
      }
    }
    if (chart) chart.onQuizChart = pickNotes;
    pickNotes();

    for (const c of controllers) {
      const form = c.form;
      const bars = form.querySelector('.quiz-bars');
      for (const row of rowsOf(form)) numberRow(bars, row);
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
        redrawPrices();
      });
      form.addEventListener('change', () => {
        redrawPrices();
        const select = form.querySelector('select[name="concept"]');
        if (select) form.querySelector('.quiz-other').hidden = select.value !== 'other';
        regroup(form);
        mark();
        c.save();
      });
      form.addEventListener('submit', (e) => { e.preventDefault(); c.save(); });
      form.addEventListener('click', (e) => {
        const data = e.target.dataset || {};
        if ('retry' in data) c.save();
        else if ('remove' in data) {
          e.target.parentElement.remove();
          c.clearLimit();
          mark();
          c.save();
        }
      });
    }
    if (slots.length) focusItem(Math.max(current, 0));
    else {
      redrawPrices();
      mark();
    }

    // Leaving by 이전 or 다음 문제 waits for the saves: one queued behind a
    // running save would go with the page. The page stays usable meanwhile, so
    // it also waits for what is changed during the wait. Input that is still not
    // stored holds the page once, on its item; a press with the same input leaves.
    let leaving = false;
    for (const link of sheet.querySelectorAll('.quiz-set-nav a')) {
      link.addEventListener('click', async (e) => {
        if (e.button || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
        e.preventDefault();
        if (leaving) return;
        leaving = true;
        do await Promise.all(controllers.map((c) => c.flush()));
        while (controllers.some((c) => c.pending()));
        leaving = false;
        const at = controllers.findIndex((c) => c.holds());
        if (at < 0) {
          window.location.assign(link.getAttribute('href'));
          return;
        }
        open(at);
        controllers[at].form.querySelector('.quiz-save').scrollIntoView?.({block: 'center'});
      });
    }

    // A focus change folds or unfolds at once when no press is under way: by
    // keyboard, or from a press's own click.
    const refold = (el) => { if (!press.active()) fold(el); };
    sheet.addEventListener('focusin', (e) => {
      if (bar && phone?.matches) measureBar();
      refold(e.target);
      keepAnswerVisible();
    });
    sheet.addEventListener('focusout', (e) => refold(e.relatedTarget));
    phone?.addEventListener?.('change', () => refold(document.activeElement));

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

  function deadlineText(until, now) {
    if (now > until) return '기한이 지났습니다. 지금 답하면 연습으로 저장되고 성적에는 들어가지 않습니다.';
    const end = new Date(until);
    const date = new Intl.DateTimeFormat('en-US', {timeZone: 'Asia/Seoul'});
    const monthDay = new Intl.DateTimeFormat('en-US', {timeZone: 'Asia/Seoul', month: 'numeric', day: 'numeric'});
    const clock = new Intl.DateTimeFormat('en-GB', {timeZone: 'Asia/Seoul', hour: '2-digit', minute: '2-digit', hourCycle: 'h23'});
    const day = date.format(end) === date.format(now) ? '오늘'
      : date.format(end) === date.format(now + 86400000) ? '내일' : monthDay.format(end);
    const minutes = Math.floor((until - now) / 60000);
    const left = [];
    if (minutes >= 60) left.push(Math.floor(minutes / 60) + '시간');
    if (minutes % 60) left.push(minutes % 60 + '분');
    return day + ' ' + clock.format(end) + '까지 · ' + (left.join(' ') || '1분 미만') + ' 남음';
  }

  const deadline = document.getElementById?.('quiz-deadline');
  if (deadline) {
    const until = Number(deadline.dataset.until);
    let lastDeviceTime = Date.now();
    const timing = globalThis.performance;
    const responseStart = timing?.getEntriesByType?.('navigation')[0]?.responseStart;
    const delay = responseStart > 0 && timing.now ? timing.now() - responseStart : 0;
    let now = Number(deadline.dataset.now) + delay;
    let timer;
    function tick() {
      // Count sleep time and resume counting immediately after a clock rollback.
      const deviceTime = Date.now();
      now += Math.max(0, deviceTime - lastDeviceTime);
      lastDeviceTime = deviceTime;
      deadline.textContent = deadlineText(until, now);
      if (now <= until) timer = setTimeout(tick, 1000);
    }
    document.addEventListener('visibilitychange', () => {
      if (document.visibilityState === 'visible') {
        clearTimeout(timer);
        tick();
      }
    });
    tick();
  }
  window.quizAnswer = { reward, deadlineText };
  const scan = () => document.querySelectorAll('.quiz-answers').forEach(init);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
})();
