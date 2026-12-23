// The what-if panel of a quiz plan item (hk 9320): candidate chips and a slider
// for each price, R with its bar and verdict, the boxes on the chart and the
// size from the server. It saves nothing: "이 값으로 답하기" fills the answer
// form, which quiz-answer.js saves as if typed.
(() => {
  'use strict';
  const NAMES = ['entry', 'stop', 'tp1', 'tp2'];
  const CHIPS = 8; // a price row; rule stops and evidence are never cut
  const VERDICTS = ['건너뛰기', '진입 가능', '이상적', '진입 가능 · 목표 확인'];
  const NOT_RULE = '손절이 기준 자리가 아님';

  const clean = (v) => String(v ?? '').replace(/[,\s]/g, '');
  const valid = (s) => /^(\d+(\.\d*)?|\.\d+)$/.test(s) && Number(s) > 0;
  const trim = (s) => (s.includes('.') ? s.replace(/0+$/, '').replace(/\.$/, '') : s);
  const group = (s) => s.replace(/^(\d+)/, (n) => n.replace(/\B(?=(\d{3})+(?!\d))/g, ','));

  // units reads decimals as integers on one scale, so R is exact.
  function units(values) {
    const parts = values.map((v) => v.split('.'));
    const scale = Math.max(0, ...parts.map((p) => (p[1] || '').length));
    return { scale, at: parts.map((p) => BigInt((p[0] || '0') + (p[1] || '').padEnd(scale, '0'))) };
  }

  function decimal(n, scale) {
    const s = n.toString().padStart(scale + 1, '0');
    return scale ? trim(s.slice(0, -scale) + '.' + s.slice(-scale)) : s;
  }

  function same(a, b) {
    if (!valid(a) || !valid(b)) return false;
    const [x, y] = units([a, b]).at;
    return x === y;
  }

  // band is the verdict of reward/risk: below 1.5, below 2, up to 3, above 3.
  const band = (reward, risk) => (reward * 2n < risk * 3n ? 0 : reward < 2n * risk ? 1 : reward <= 3n * risk ? 2 : 3);

  // ratio is reward/risk to two decimals, rounded the other way when the nearer
  // figure would read as another verdict's.
  function ratio(reward, risk) {
    const down = (reward * 100n) / risk;
    const near = (reward * 200n + risk) / (2n * risk);
    const shown = [near, down, down + 1n].find((r) => band(r, 100n) === band(reward, risk)) ?? near;
    return decimal(shown, 2);
  }

  // measure is one target against the entry and the stop, or why it is none.
  function measure(long, entry, stop, target, name) {
    const { scale, at: [e, s, t] } = units([entry, stop, target]);
    const risk = long ? e - s : s - e;
    const reward = long ? t - e : e - t;
    if (reward <= 0n) return { error: name + '는 진입가 ' + (long ? '위' : '아래') + '에 있어야 합니다.' };
    return { r: ratio(reward, risk), band: band(reward, risk), risk: decimal(risk, scale), reward: decimal(reward, scale) };
  }

  // judge reads the four prices as a position of side.
  function judge(side, values) {
    const [entry, stop, tp1, tp2] = NAMES.map((n) => clean(values[n]));
    const long = side === 'long';
    if (!valid(entry)) return { error: '진입가를 정하세요.' };
    if (!valid(stop)) return { error: '손절가를 정하세요.' };
    const [e, s] = units([entry, stop]).at;
    if (long ? s >= e : s <= e) return { error: long ? '롱은 손절이 진입가 아래에 있어야 합니다.' : '숏은 손절이 진입가 위에 있어야 합니다.' };
    const out = { stopped: true };
    if (!valid(tp1)) return { ...out, error: '1차 목표를 정하세요.' };
    const first = measure(long, entry, stop, tp1, '1차 목표');
    if (first.error) return { ...out, error: first.error };
    const second = valid(tp2) ? measure(long, entry, stop, tp2, '2차 목표') : null;
    return { ...out, ...first, error: '', verdict: VERDICTS[first.band], second };
  }

  // warning is for a stop that is on its side of the entry and at no rule stop.
  function warning(seed, side, values) {
    const entry = clean(values.entry);
    const stop = clean(values.stop);
    if (!valid(stop) || (valid(entry) && (side === 'long' ? +stop >= +entry : +stop <= +entry))) return '';
    return seed.levels.some((l) => l[side] && same(l.p, stop)) ? '' : NOT_RULE;
  }

  // chips are one row's candidates, the nearest to the entry first: any level
  // for the entry, levels past the entry on their side for the others. The
  // stop row leads with the rule stops.
  function chips(seed, name, side, values) {
    const typed = clean(values.entry);
    const ref = Number(valid(typed) ? typed : seed.last);
    const past = name === 'stop' ? (side === 'long' ? -1 : 1) : (side === 'long' ? 1 : -1);
    let list = seed.levels.map((l) => ({ p: l.p, name: l.name, at: l.at, rule: name === 'stop' && Boolean(l[side]), spot: Boolean(l.spot) }));
    if (name === 'entry') {
      if (seed.last && !list.some((c) => same(c.p, seed.last))) list.push({ p: seed.last, name: '문제 시점 종가', at: seed.last_at });
    } else if (ref > 0) {
      list = list.filter((c) => (Number(c.p) - ref) * past > 0);
    }
    if (ref > 0) list.sort((a, b) => Math.abs(a.p - ref) - Math.abs(b.p - ref));
    let room = CHIPS - list.filter((c) => c.rule || c.spot).length;
    list = list.filter((c) => c.rule || c.spot || room-- > 0);
    return list.sort((a, b) => Boolean(b.rule) - Boolean(a.rule));
  }

  // bounds is the sliders' range: the recent bars, every candidate and every
  // typed price, with a little room.
  function bounds(seed, values) {
    const all = [seed.low, seed.high, ...seed.levels.map((l) => l.p), ...NAMES.map((n) => clean(values[n]))]
      .filter((v) => v && valid(v)).map(Number);
    if (!all.length) return null;
    const low = Math.min(...all);
    const high = Math.max(...all);
    const pad = (high - low) * 0.05 || high * 0.05;
    const step = Math.pow(10, -seed.decimals);
    return {
      min: (Math.floor(Math.max(low - pad, 0) / step) * step).toFixed(seed.decimals),
      max: (Math.ceil((high + pad) / step) * step).toFixed(seed.decimals),
      step: step.toFixed(seed.decimals),
    };
  }

  function sideOf(seed) {
    const entry = Number(clean(seed.entry));
    const stop = Number(clean(seed.stop));
    const tp1 = Number(clean(seed.tp1));
    if (entry > 0 && stop > 0 && stop !== entry) return stop < entry ? 'long' : 'short';
    return entry > 0 && tp1 > 0 && tp1 < entry ? 'short' : 'long';
  }

  function chipButton(chip, chosen, draft) {
    const button = document.createElement('button');
    button.type = 'button';
    button.className = 'quiz-chip';
    button.dataset.chip = chip.p;
    const price = group(chip.p);
    button.textContent = draft ? price + (chip.at ? ' · ' + chip.at + ' 봉' : '') : chip.name + ' ' + price;
    button.setAttribute('aria-pressed', String(same(chip.p, chosen)));
    if (chip.rule && !draft) {
      const mark = document.createElement('span');
      mark.className = 'quiz-chip-rule';
      mark.textContent = '기준';
      button.append(mark);
    }
    return button;
  }

  function init(panel, root, account) {
    const seed = JSON.parse(panel.querySelector('.quiz-whatif-data').textContent);
    seed.levels = seed.levels || [];
    const find = (selector) => panel.querySelector(selector);
    const rows = NAMES.map((name) => {
      const row = find('.quiz-whatif-row[data-price="' + name + '"]');
      return {
        name,
        input: row.querySelector('input[type="text"]'),
        slider: row.querySelector('input[type="range"]'),
        list: row.querySelector('.quiz-chips'),
      };
    });
    const radios = Array.from(panel.querySelectorAll('input[type="radio"]'));
    const balance = find('input[data-account]');
    const size = find('.quiz-size');
    const risk = find('input[data-risk]');
    const percentages = find('.quiz-size-percentages');
    const riskWarning = find('.quiz-size-warning');

    function showSize(text, result = {}) {
      size.textContent = text;
      percentages.hidden = !result.exposurePercent;
      percentages.textContent = result.exposurePercent
        ? '계좌 노출률 (포지션 금액 ÷ 계좌 규모) ' + result.exposurePercent +
          ' · 계좌 손실률 (예상 손실 ÷ 계좌 규모) ' + result.lossPercent
        : '';
      riskWarning.hidden = !result.riskWarning;
      riskWarning.textContent = result.riskWarning || '';
    }
    const answer = find('button[data-answer]');
    let side = sideOf(seed);
    for (const radio of radios) radio.checked = radio.value === side;
    for (const row of rows) row.input.value = seed[row.name] || '';
    const values = () => Object.fromEntries(rows.map((row) => [row.name, row.input.value]));

    let timer;
    let asked = 0;
    let sized = null; // the request the size line answers
    function sizeUp(position) {
      const v = values();
      const riskValue = risk.value.trim() || '1';
      const body = position.error ? '' : new URLSearchParams({
        symbol: seed.symbol, side, entry: clean(v.entry), stop: clean(v.stop), target: clean(v.tp1),
        account: clean(balance.value), ...(riskValue !== '1' && { risk: riskValue }),
      }).toString();
      if (body === sized) return;
      sized = body;
      clearTimeout(timer);
      const turn = ++asked;
      if (!body) {
        showSize('진입·손절·1차 목표를 정하면 ' + (riskValue === '1' ? '1% ' : '') + '수량을 계산합니다.');
        return;
      }
      showSize('계산 중…');
      timer = setTimeout(() => {
        fetch('/quiz/size', {
          method: 'POST', body, credentials: 'same-origin',
          headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
        }).then((r) => r.json()).then((j) => {
          if (turn === asked) showSize(j.text, j);
        }).catch(() => {
          if (turn !== asked) return;
          sized = null;
          showSize('수량을 계산하지 못했습니다. 값을 바꾸거나 새로 고치세요.');
        });
      }, 250);
    }

    // box puts this item's position on the chart. A revealed item keeps the
    // key's box until a value is changed.
    function box(position, touched) {
      if (!root || !seed.from_t || (!seed.draft && !touched)) return;
      const v = values();
      root.quizWhatIf = root.quizWhatIf || {};
      root.quizWhatIf[seed.item] = position.error ? null : {
        item: seed.item, from_t: seed.from_t, entry: clean(v.entry), stop: clean(v.stop), tp1: clean(v.tp1),
        tp2: position.second && !position.second.error ? clean(v.tp2) : '', r: position.r, decision: '가정',
      };
      root.quizRedraw?.();
    }

    // Prices show thousands separators, except in the input being typed in.
    function regroup() {
      for (const row of rows) {
        const value = clean(row.input.value);
        if (row.input !== document.activeElement && valid(value)) row.input.value = group(value);
      }
    }

    function draw(touched, keepRange = false) {
      regroup();
      const v = values();
      const position = judge(side, v);
      const second = position.second;
      const verdict = find('.quiz-verdict');
      verdict.textContent = position.error || 'R ' + position.r + ' · ' + position.verdict +
        (second && !second.error ? ' · 2차 R ' + second.r : '');
      verdict.dataset.band = position.error ? '' : String(position.band);
      const whole = position.error ? 0 : Number(position.risk) + Number(position.reward);
      find('.quiz-rbar-risk').style.flexGrow = String(whole ? Number(position.risk) / whole : 0);
      find('.quiz-rbar-reward').style.flexGrow = String(whole ? Number(position.reward) / whole : 0);
      find('.quiz-rbar-text').textContent = position.error ? '' :
        '손실 위험 −' + group(position.risk) + ' / 기대 수익 +' + group(position.reward) +
        ' ' + seed.quote + ' (1 ' + seed.base + '당)';
      const notes = [warning(seed, side, v), second?.error].filter(Boolean);
      const note = find('.quiz-whatif-warning');
      note.textContent = notes.join(' · ');
      note.hidden = !notes.length;

      const range = keepRange ? null : bounds(seed, v);
      for (const row of rows) {
        if (!keepRange) {
          row.slider.disabled = !range;
          if (range) {
            Object.assign(row.slider, range);
            const at = clean(row.input.value);
            row.slider.value = valid(at) ? at : (seed.last || range.min);
          }
        }
        row.list.replaceChildren(...chips(seed, row.name, side, v).map((c) => chipButton(c, clean(row.input.value), seed.draft)));
      }
      if (answer) answer.disabled = Boolean(position.error);
      box(position, touched);
      sizeUp(position);
    }

    panel.addEventListener('focusin', (e) => {
      if (rows.some((r) => r.input === e.target)) e.target.value = clean(e.target.value);
    });
    panel.addEventListener('focusout', regroup);

    panel.addEventListener('input', (e) => {
      if (e.target === risk) {
        sizeUp(judge(side, values()));
        return;
      }
      const row = rows.find((r) => r.slider === e.target);
      if (row) {
        row.input.value = trim(Number(row.slider.value).toFixed(seed.decimals));
        draw(true, true);
        return;
      }
      if (radios.includes(e.target)) side = e.target.value;
      if (e.target === balance) {
        account.set(seed.quote, balance.value);
        return;
      }
      draw(true);
    });

    panel.addEventListener('change', (e) => {
      const row = rows.find((r) => r.slider === e.target);
      if (!row) return;
      row.input.value = trim(Number(row.slider.value).toFixed(seed.decimals));
      draw(true);
    });

    panel.addEventListener('click', (e) => {
      let el = e.target;
      while (el && el !== panel && el.dataset.chip === undefined && el !== answer) el = el.parentElement;
      if (!el || el === panel) return;
      if (el === answer) { fill(); return; }
      const row = rows.find((r) => r.list === el.parentElement);
      row.input.value = el.dataset.chip;
      draw(true);
    });

    // fill writes the panel's prices into the item's answer form and lets
    // quiz-answer.js take them as typed: it shows R and saves.
    function fill() {
      const form = root?.querySelector('.quiz-answer[data-seq="' + seed.item + '"]');
      const v = values();
      const position = judge(side, v);
      if (!form || position.error) return;
      for (const name of NAMES) {
        const price = name === 'tp2' && (!position.second || position.second.error) ? '' : clean(v[name]);
        form.querySelector('input[name="' + name + '"]').value = price;
      }
      form.dispatchEvent(new Event('input'));
      form.dispatchEvent(new Event('change'));
    }

    account.watch(seed.quote, (value) => {
      if (balance.value !== value) balance.value = value;
      draw(false);
    });
    balance.value = account.get(seed.quote) ?? balance.value;
    panel.hidden = false;
    draw(false);
  }

  // accounts remembers the account size on this device, one a currency, and
  // keeps the page's panels showing the same one.
  function accounts() {
    const watchers = [];
    const key = (quote) => 'board.quiz-account.' + quote;
    return {
      get(quote) {
        try { return localStorage.getItem(key(quote)); } catch (_) { return null; }
      },
      set(quote, value) {
        try {
          if (valid(clean(value))) localStorage.setItem(key(quote), value);
        } catch (_) {
          // Sizing still works when browser storage is unavailable.
        }
        for (const w of watchers) if (w.quote === quote) w.fn(value);
      },
      watch(quote, fn) { watchers.push({ quote, fn }); },
    };
  }

  window.quizWhatIfPanel = { judge, warning, chips, bounds, sideOf };
  const scan = () => {
    const root = document.querySelector('.quiz-spots');
    const account = accounts();
    for (const panel of document.querySelectorAll('.quiz-whatif')) init(panel, root, account);
  };
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
})();
