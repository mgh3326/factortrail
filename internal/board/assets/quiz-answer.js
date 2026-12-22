// The answer sheet of an unrevealed quiz question (hk 9318): each item's form
// is saved when it changes, bars are picked by tapping the chart and a plan's R
// is shown from the typed prices. The server validates and stores every answer.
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

  // reward is |tp1-entry|/|entry-stop| to two decimals, or a dash.
  function reward(entry, stop, tp1) {
    const [e, s, t] = [entry, stop, tp1].map((v) => Number(String(v ?? '').replace(/[,\s]/g, '')));
    if (!(e > 0 && s > 0 && t > 0) || e === s) return '—';
    return (Math.abs(t - e) / Math.abs(e - s)).toFixed(2).replace(/0+$/, '').replace(/\.$/, '');
  }

  // fields is the form as it is posted.
  function fields(form) {
    const out = new URLSearchParams();
    for (const el of form.querySelectorAll('input, select, textarea')) {
      if (!el.name || ((el.type === 'radio' || el.type === 'checkbox') && !el.checked)) continue;
      out.append(el.name, el.value);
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
    (j) => ({ saved: r.ok && j.saved === true, message: j.message }),
    () => ({ saved: false, message: 'HTTP ' + r.status + ' · 새로 고친 뒤 다시 저장하세요' }),
  )).catch(() => ({ saved: false, message: '연결하지 못했습니다. 로그인이 끝났으면 새로 고치세요' }));

  // controller saves one item's form. One save runs at a time, so an older
  // answer never lands after a newer one.
  function controller(form) {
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
    const controllers = forms.map(controller);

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
    if (chart) chart.onQuizFocus = (seq) => {
      if (picking && picking.form.dataset.seq !== String(seq)) pick(picking);
    };

    for (const c of controllers) {
      const form = c.form;
      const button = form.querySelector('[data-pick]');
      if (button && !drawn) {
        button.disabled = true;
        button.textContent = '차트가 없어 봉을 고를 수 없습니다';
      }
      const r = form.querySelector('.quiz-r');
      form.addEventListener('input', () => {
        c.clearLimit();
        if (r) r.textContent = reward(...['entry', 'stop', 'tp1'].map((n) => fields(form).get(n)));
      });
      form.addEventListener('change', () => {
        const select = form.querySelector('select[name="concept"]');
        if (select) form.querySelector('.quiz-other').hidden = select.value !== 'other';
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

    // Reveal waits for the saves, and warns once about what is not saved.
    const reveal = sheet.querySelector('.quiz-reveal');
    const warning = sheet.querySelector('.quiz-reveal-warning');
    let warned = false;
    reveal?.addEventListener('submit', (e) => {
      e.preventDefault();
      Promise.all(controllers.map((c) => c.flush())).then(() => {
        const left = controllers.filter((c) => c.unsaved()).map((c) => c.form.dataset.seq + '번');
        if (left.length && !warned) {
          warned = true;
          warning.hidden = false;
          warning.textContent = '저장되지 않은 문항: ' + left.join(', ') + '. 한 번 더 누르면 저장된 답만으로 넘어갑니다.';
          return;
        }
        window.location.assign(reveal.getAttribute('action'));
      });
    });
  }

  const scan = () => document.querySelectorAll('.quiz-answers').forEach(init);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
})();
