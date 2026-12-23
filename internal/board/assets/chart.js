// Draws the symbol chart with TradingView Lightweight Charts (vendored,
// Apache-2.0). Go computes everything (bars, pivots and their scale, channel,
// Fibonacci levels, prediction marks, status); this file only draws it and
// polls the data endpoint for the forming bar.
(() => {
  'use strict';
  const KST = 9 * 3600;
  const POLL_MS = 30000;
  const pad = (n) => String(n).padStart(2, '0');
  // A phone is a viewport under 600 px (app.css uses the same width). Its
  // chart labels cover the candles, so they are left off and the lines stay
  // (hk 9126). Read on every draw: a rotation changes it.
  const PHONE = '(max-width: 599.98px)';
  const phoneWidth = () => Boolean(window.matchMedia && window.matchMedia(PHONE).matches);
  const LABEL_GAP = 24;
  const LOADER_LIMIT_MS = 120000;

  // chartHeight follows the chart's width (hk 9185).
  const chartHeight = (width) => Math.round(Math.min(380, Math.max(240, 0.56 * width)));

  // spreadLabels moves the centres of equal labels at least gap apart inside
  // [0, height]. When they cannot all fit, the highest ranks are left out.
  function spreadLabels(items, gap, height) {
    const room = Math.max(Math.floor(height / gap), 0);
    const kept = items.map((item) => ({ ...item })).sort((a, b) => a.rank - b.rank).slice(0, room).sort((a, b) => a.y - b.y);
    let floor = gap / 2;
    for (const item of kept) {
      item.y = Math.max(item.y, floor);
      floor = item.y + gap;
    }
    let ceiling = height - gap / 2;
    for (let i = kept.length - 1; i >= 0; i--) {
      kept[i].y = Math.min(kept[i].y, ceiling);
      ceiling = kept[i].y - gap;
    }
    return kept;
  }

  // loaderDelay is the wait after pending pane read number attempt (from 0):
  // 2.1 s, 4 s, 8 s and on to 30 s. Null stops the loader after two minutes.
  function loaderDelay(attempt, elapsed) {
    if (elapsed >= LOADER_LIMIT_MS) return null;
    const delay = [2100, 4000, 8000][attempt] ?? Math.min(8000 * 2 ** (attempt - 2), 30000);
    return Math.min(delay, LOADER_LIMIT_MS - elapsed);
  }

  // interaction is what a drag, pinch or wheel does to the chart. On a phone the
  // page keeps vertical swipes until the reader turns 확대/이동 on.
  function interaction(phone, zoom) {
    const all = !phone || Boolean(zoom);
    return {
      handleScroll: { mouseWheel: all, pressedMouseMove: all, horzTouchDrag: true, vertTouchDrag: all },
      handleScale: { mouseWheel: all, pinch: all, axisPressedMouseMove: { time: all, price: all } },
    };
  }

  // A tap on a touch screen reaches the handler as the chart's click. Where the
  // chart does not raise one for a touch, the tap is handed to the same handler
  // from pointerup (hk 9126), so practice and drawing work on a phone as with a
  // mouse. A tap the chart did click is not handled twice.
  function subscribeTaps(holder, chart, handler, acceptsEmptyTime) {
    let press = null;
    let clicked = false;
    chart.subscribeClick((param) => {
      clicked = true;
      handler(param);
    });
    holder.addEventListener('pointerdown', (e) => {
      press = e.pointerType === 'touch' ? { x: e.clientX, y: e.clientY } : null;
      clicked = false;
    });
    holder.addEventListener('pointerup', (e) => {
      const start = press;
      press = null;
      if (!start || Math.hypot(e.clientX - start.x, e.clientY - start.y) > 10) return;
      const rect = holder.getBoundingClientRect();
      const point = { x: e.clientX - rect.left, y: e.clientY - rect.top };
      setTimeout(() => {
        if (clicked) return;
        const time = chart.timeScale().coordinateToTime(point.x);
        if (time != null || acceptsEmptyTime()) handler({ point, time });
      }, 50);
    });
  }

  function kst(t, tf) {
    const d = new Date((t + KST) * 1000);
    const md = pad(d.getUTCMonth() + 1) + '-' + pad(d.getUTCDate());
    if (tf === '1d') return d.getUTCFullYear() + '-' + md;
    return md + ' ' + pad(d.getUTCHours()) + ':' + pad(d.getUTCMinutes());
  }

  function group(s) {
    const m = /^(-?)(\d+)(\.\d+)?$/.exec(s || '');
    if (!m) return s || '';
    return m[1] + m[2].replace(/\B(?=(\d{3})+(?!\d))/g, ',') + (m[3] || '');
  }

  // readout is the bar line: one line on a wide screen; on a phone the time and
  // the price at the finger, the bar's prices, then any notes on the bar.
  function readout({ bar, tf, market, price, decimals, extra = [], phone = false }) {
    const amount = (value) => group(market === 'binance' && value.includes('.') ? value.replace(/0+$/, '').replace(/\.$/, '') : value);
    const when = kst(bar.t, tf) + ' KST';
    const body = bar.s === 'unknown' ? '미수집/불명' : '시 ' + amount(bar.o) + ' 고 ' + amount(bar.h) + ' 저 ' + amount(bar.l) + ' 종 ' + amount(bar.c) + (bar.s === 'partial' ? ' · 분봉 수집 범위 미확인' : '');
    if (!phone) return [when, body, ...extra].join(' · ');
    const at = price > 0 ? ' · 가격 ' + amount(price.toFixed(Math.min(Math.max(decimals, 0), 12))) : '';
    return [when + at, body, extra.join(' · ')].filter(Boolean).join('\n');
  }

  window.boardChart = { chartHeight, spreadLabels, loaderDelay, readout };

  function css(el, name, fallback) {
    return getComputedStyle(el).getPropertyValue(name).trim() || fallback;
  }

  function alpha(hex, a) {
    const m = /^#([0-9a-f]{6})$/i.exec(hex);
    if (!m) return hex;
    const n = parseInt(m[1], 16);
    return 'rgba(' + (n >> 16) + ',' + ((n >> 8) & 255) + ',' + (n & 255) + ',' + a + ')';
  }

  function initRiskReward(root, drawLevels = () => {}) {
    const calculator = root.querySelector('.chart-rr-form');
    if (!calculator) return () => {};
    const position = root.querySelector('.chart-rr-position');
    const positionForm = position?.closest('form');
    const currentButton = calculator.querySelector('[data-rr-current]');
    const plans = calculator.querySelector('[data-rr-plan]');
    const key = calculator.dataset.rrKey && 'board.risk-percent.' + calculator.dataset.rrKey;
    const fields = (scope) => ({
      account: scope.querySelector('[data-rr-account]'),
      percent: scope.querySelector('[data-rr-percent]'),
      result: scope.querySelector('.chart-rr-result'),
    });
    const calcFields = fields(calculator);
    const posFields = position && fields(position);
    let active = null;
    let current = '';
    let pending;
    let timer;

    try {
      const preference = key && localStorage.getItem(key);
      if (preference) calcFields.percent.value = preference;
    } catch (_) {
      // The preview still works when browser storage is unavailable.
    }
    if (posFields) posFields.percent.value = calcFields.percent.value;

    function values(scope) {
      const form = scope === calcFields ? calculator : positionForm;
      const read = (name) => form.elements.namedItem(name)?.value || '';
      const body = new URLSearchParams({
        market: read('market'), side: read('side'), rr_entry: read('rr_entry'),
        stop: read('stop'), target: read('target'), target2: read('target2'),
        rr_account: scope.account.value, rr_percent: scope.percent.value,
        symbol: read('symbol'), tf: read('tf'), stat_kind: read('stat_kind'), stat_direction: read('stat_direction'),
      });
      if (scope === calcFields) {
        for (const name of ['rr_entry_exact', 'rr_stop_exact', 'rr_target_exact', 'rr_target2_exact']) {
          const exact = calculator.elements.namedItem(name);
          if (exact?.value) body.set(name, exact.value);
        }
        return body;
      }
      body.set('rr_position', '1');
      body.set('entry', read('entry'));
      const second = position.querySelector('[data-rr-target2]').value.trim();
      body.set('target2', second);
      const planID = read('plan');
      const plan = planID && Array.from(plans.options).find((option) => option.value === planID);
      if (plan) {
        const levels = plan.dataset;
        body.set('entry', 'plan');
        body.set('side', levels.side);
        body.set('rr_entry', levels.entry);
        body.set('rr_low', levels.low);
        body.set('rr_high', levels.high);
        body.set('stop', read('stop').trim() || levels.stop);
        body.set('target', read('target').trim() || levels.target);
        body.set('target2', second || levels.target2);
      } else if (read('entry') === 'market') {
        body.set('rr_entry', current);
      } else {
        for (const input of form.querySelectorAll('.chart-pos-ladder input')) {
          body.set(input.name, input.value);
        }
      }
      return body;
    }

    function preview(scope) {
      active = scope;
      pending?.abort();
      clearTimeout(timer);
      scope.result.replaceChildren();
      drawLevels(null);
      timer = setTimeout(async () => {
        const request = new AbortController();
        pending = request;
        const body = values(scope);
        try {
          const response = await fetch(calculator.action, {
            method: 'POST', body, signal: request.signal, credentials: 'same-origin',
          });
          if (!response.ok) throw new Error();
          const html = await response.text();
          if (request.signal.aborted || !root.isConnected) return;
          scope.result.innerHTML = html;
          const result = scope.result.querySelector('[data-rr-preview]');
          if (!result) throw new Error();
          if (key && result.dataset.validPercent === 'true') {
            try { localStorage.setItem(key, body.get('rr_percent').trim()); } catch (_) {}
          }
          drawLevels(result);
        } catch (_) {
          if (!request.signal.aborted && root.isConnected) {
            scope.result.textContent = '손익비를 계산하지 못했습니다. 입력을 바꿔 다시 시도하세요.';
          }
        }
      }, 180);
    }

    function edit(event, scope, other) {
      if (event.target === scope.account || event.target === scope.percent) {
        if (other) {
          other.account.value = scope.account.value;
          other.percent.value = scope.percent.value;
          other.result.replaceChildren();
        }
      }
      preview(scope);
    }

    function fill(levels) {
      const names = {side: 'side', entry: 'rr_entry', stop: 'stop', target: 'target', target2: 'target2'};
      for (const [key, name] of Object.entries(names)) {
        calculator.elements.namedItem(name).value = levels[key];
      }
      for (const name of ['rr_entry_exact', 'rr_stop_exact', 'rr_target_exact', 'rr_target2_exact']) {
        const exact = calculator.elements.namedItem(name);
        if (exact) exact.value = '';
      }
      preview(calcFields);
    }

    calculator.addEventListener('submit', (event) => {
      event.preventDefault();
      preview(calcFields);
    });
    calculator.addEventListener('input', (event) => {
      if (event.target !== plans) edit(event, calcFields, posFields);
    });
    currentButton.addEventListener('click', () => {
      calculator.elements.namedItem('rr_entry').value = current;
      const exact = calculator.elements.namedItem('rr_entry_exact');
      if (exact) exact.value = '';
      preview(calcFields);
    });
    const pattern = calculator.querySelector('[data-rr-fill]');
    pattern?.addEventListener('click', () => fill(pattern.dataset));
    plans?.addEventListener('change', (event) => {
      const option = event.target.selectedOptions[0];
      if (option?.value) fill(option.dataset);
    });
    positionForm?.addEventListener('input', (event) => {
      if (['size', 'size_mode', 'note'].includes(event.target.name)) return;
      edit(event, posFields, calcFields);
    });

    if (calculator.hasAttribute('data-rr-prefilled')) preview(calcFields);

    return (bars) => {
      const latest = bars.findLast((bar) => bar.c)?.c || '';
      currentButton.disabled = !latest;
      if (current !== latest) {
        current = latest;
        if (posFields && active === posFields && values(posFields).get('entry') === 'market') preview(posFields);
      }
    };
  }

  function init(root) {
    if (root.dataset.ready) return;
    root.dataset.ready = '1';
    const LW = window.LightweightCharts;
    const holder = root.querySelector('.chart-canvas');
    const legend = root.querySelector('.chart-ohlc');
    const status = root.querySelector('.chart-status-slot');
    const fibToggle = root.querySelector('.chart-fib-toggle');
    const obToggle = root.querySelector('.chart-ob-toggle');
    const fvgToggle = root.querySelector('.chart-fvg-toggle');
    const fvgWidth = root.querySelector('.chart-fvg-width');
    const patToggle = root.querySelector('.chart-pat-toggle');
    const fakeoutToggle = root.querySelector('.chart-fakeout-toggle');
    const liquidityToggle = root.querySelector('.chart-liquidity-toggle');
    const pivotToggle = root.querySelector('.chart-pivots-toggle');
    const channelToggle = root.querySelector('.chart-channel-toggle');
    const seed = root.querySelector('.chart-data');
    const paneToggle = root.querySelector('.chart-pane-toggle');
    const paneHolder = root.querySelector('.chart-panes');
    const zoomToggle = root.querySelector('.chart-zoom-toggle');
    const rsiPeriodSelect = root.querySelector('.chart-rsi-period-select');
    const maKindSelects = Array.from((root.querySelectorAll && root.querySelectorAll('.chart-ma-kind')) || []);
    const maPeriodSelects = Array.from((root.querySelectorAll && root.querySelectorAll('.chart-ma-period')) || []);
    const maLabels = root.querySelector('.chart-ma-labels');
    if (!LW || !holder || !seed) {
      initRiskReward(root)(seed ? JSON.parse(seed.textContent).bars : []);
      return;
    }
    // Practice mode starts every detection overlay off and remembers the
    // reader's choice in this browser at any width. On a live phone chart the
    // toggles start from what this browser last chose, else from the phone
    // defaults (Fibonacci, panes and 확대/이동 off). These listeners come first
    // so a choice is stored before anything redraws.
    const practiceOverlays = root.dataset?.practiceOverlays !== undefined;
    const hideToggle = root.querySelector('.chart-hide-overlays-toggle');
    const magnetToggle = root.querySelector('.chart-magnet-toggle');
    const overlaysHidden = () => hideToggle?.checked === true;
    const overlayControls = [];
    const overlayNames = new Set(['fib', 'ob', 'fvg', 'fvg-width', 'pat', 'fakeout', 'liquidity', 'pivots', 'channel']);
    for (const [name, box, fallback] of [['fib', fibToggle, false], ['pane', paneToggle, false], ['zoom', zoomToggle, false],
      ['ob', obToggle], ['fvg', fvgToggle], ['fvg-width', fvgWidth], ['pat', patToggle], ['fakeout', fakeoutToggle], ['liquidity', liquidityToggle],
      ['pivots', pivotToggle], ['channel', channelToggle], ['hide-all', hideToggle], ['magnet', magnetToggle]]) {
      if (!box) continue;
      if (practiceOverlays && (overlayNames.has(name) || box === hideToggle || box === magnetToggle)) {
        if (overlayNames.has(name)) overlayControls.push(box);
        const practiceKey = 'board.chart.practice.toggle.' + name;
        let saved = null;
        try { saved = localStorage.getItem(practiceKey); } catch (_) {}
        if (saved === '1' || saved === '0') box.checked = saved === '1';
        box.addEventListener('change', () => {
          try { localStorage.setItem(practiceKey, box.checked ? '1' : '0'); } catch (_) {}
        });
        continue;
      }
      const key = 'board.chart.toggle.' + name;
      if (phoneWidth()) {
        let saved = null;
        try { saved = localStorage.getItem(key); } catch (_) {}
        if (saved === '1' || saved === '0') box.checked = saved === '1';
        else if (fallback !== undefined) box.checked = fallback;
      }
      box.addEventListener('change', () => {
        if (!phoneWidth()) return;
        try { localStorage.setItem(key, box.checked ? '1' : '0'); } catch (_) {}
      });
    }
    if (paneHolder && paneToggle && phoneWidth()) paneHolder.hidden = !paneToggle.checked;
    // The bar line sits above the chart on a phone and below it elsewhere.
    const legendHome = legend?.parentNode;
    const legendNext = legend?.nextSibling;
    let legendMoved = false;
    function placeReadout() {
      if (!legend || !legendHome) return;
      if (phoneWidth()) {
        holder.parentNode.insertBefore(legend, holder);
        legendMoved = true;
      } else if (legendMoved) {
        legendHome.insertBefore(legend, legendNext);
        legendMoved = false;
      }
    }
    placeReadout();
    function fitHeight() {
      const height = chartHeight(holder.clientWidth);
      if (holder.style) holder.style.height = height + 'px';
      return height;
    }
    let data = JSON.parse(seed.textContent);
    const tf = data.tf;
    const c = {
      up: css(root, '--up', '#ef5350'), down: css(root, '--down', '#2962ff'), muted: css(root, '--muted', '#888'),
      border: css(root, '--border', '#444'), panel: css(root, '--panel', '#111'), hit: css(root, '--hit', '#26a69a'),
      miss: css(root, '--miss', '#ff9800'), accent: css(root, '--accent', '#9cb8ff'), drawn: css(root, '--drawn', '#ffd24d'),
    };

    const axisWidth = () => (phoneWidth() ? 60 : 106);
    // On a phone the library's horizontal crosshair price label covers the
    // board's own axis labels, so it is off; the crosshair lines and the time
    // label stay.
    const crosshair = (phone) => ({
      mode: LW.CrosshairMode.Normal,
      horzLine: { visible: true, labelVisible: !phone },
      vertLine: { visible: true, labelVisible: true },
    });
    const chartOptions = {
      width: holder.clientWidth, height: fitHeight(),
      // The corner logo needs an inline <style>, which the board's CSP forbids; the
      // required TradingView notice and link are in the page text under the chart.
      layout: { background: { type: 'solid', color: c.panel }, textColor: c.muted, fontSize: 11, attributionLogo: false },
      grid: { vertLines: { color: alpha(c.border, 0.5) }, horzLines: { color: alpha(c.border, 0.5) } },
      rightPriceScale: { borderColor: c.border, minimumWidth: axisWidth() },
      timeScale: {
        borderColor: c.border, timeVisible: tf !== '1d', secondsVisible: false, rightOffset: 4,
        tickMarkFormatter: (t) => kst(t, tf),
      },
      localization: { timeFormatter: (t) => kst(t, tf) + ' KST' },
      crosshair: crosshair(phoneWidth()),
      ...(phoneWidth() ? interaction(true, zoomToggle?.checked) : {}),
    };
    const chart = LW.createChart(holder, chartOptions);
    const candles = chart.addCandlestickSeries({
      upColor: c.up, downColor: c.down, borderUpColor: c.up, borderDownColor: c.down, wickUpColor: c.up, wickDownColor: c.down,
      lastValueVisible: false, priceLineVisible: false,
    });
    // On a phone only the lines the reader trades on (entry, stop, target and
    // position) are named on the price axis, and the board draws those labels so
    // they keep their distance (hk 9185).
    const priceLines = new Map();
    const seriesTags = [];
    let holdingTags = [];
    let selected = null;
    let selectedLine = null;
    let legendTime = null;
    let rrLines = [];
    function priceLineDisplay(title) {
      const labels = !phoneWidth() && !overlaysHidden();
      return { title: labels ? title : '', axisLabelVisible: labels, lineVisible: !overlaysHidden() };
    }
    function addPriceLine(options, name) {
      const handle = candles.createPriceLine({ ...options, ...priceLineDisplay(options.title) });
      priceLines.set(handle, { options, name });
      return handle;
    }
    function removePriceLine(handle) {
      priceLines.delete(handle);
      candles.removePriceLine(handle);
    }
    function axisTags() {
      const tags = [];
      if (selected?.price != null) tags.push({ price: selected.price, name: '', color: c.muted, rank: 0 });
      priceLines.forEach(({ options, name }) => tags.push({ price: options.price, name, color: options.color, rank: 1 }));
      for (const tag of [...seriesTags, ...holdingTags]) {
        if (!tag.pat || obLayer.patOn) tags.push({ ...tag, rank: tag.pat ? 3 : 2 });
      }
      return tags;
    }
    const tagView = {
      zOrder: () => 'top',
      renderer: () => ({
        draw(target) {
          if (!phoneWidth() || overlaysHidden()) return;
          target.useBitmapCoordinateSpace(({ context: ctx, mediaSize, horizontalPixelRatio: px, verticalPixelRatio: py }) => {
            const placed = axisTags()
              .map((tag) => ({ ...tag, y: candles.priceToCoordinate(tag.price) }))
              .filter((tag) => tag.y != null && tag.y >= 0 && tag.y <= mediaSize.height);
            const width = mediaSize.width * px;
            ctx.save();
            ctx.font = Math.round(10 * py) + 'px sans-serif';
            ctx.textBaseline = 'middle';
            for (const tag of spreadLabels(placed, LABEL_GAP, mediaSize.height)) {
              const y = tag.y * py;
              ctx.fillStyle = tag.color;
              ctx.fillRect(0, y - 11 * py, width, 22 * py);
              ctx.fillStyle = c.panel;
              const price = group(tag.price.toFixed(Math.min(Math.max(data.decimals, 0), 12)));
              if (tag.name) ctx.fillText(tag.name, 3 * px, y - 5 * py, width - 4 * px);
              ctx.fillText(price, 3 * px, tag.name ? y + 5.5 * py : y, width - 4 * px);
            }
            ctx.restore();
          });
        },
      }),
    };
    const updateRiskReward = initRiskReward(root, (result) => {
      for (const priceLine of rrLines) removePriceLine(priceLine);
      rrLines = [];
      if (!result?.dataset.entry) return;
      const add = (raw, name, color) => {
        const price = Number(raw);
        if (price > 0 && Number.isFinite(price)) {
          rrLines.push(addPriceLine({price, title: '손익비 ' + name, color, lineWidth: 1, lineStyle: LW.LineStyle.Dashed}, name));
        }
      };
      add(result.dataset.entry, '진입', c.accent);
      add(result.dataset.stop, '손절', c.miss);
      for (const target of result.querySelectorAll('[data-rr-target]')) {
        add(target.dataset.rrTarget, '목표 ' + target.dataset.rrNumber, c.hit);
      }
    });
    const gaps = chart.addHistogramSeries({ priceScaleId: 'gap', priceLineVisible: false, lastValueVisible: false });
    chart.priceScale('gap').applyOptions({ scaleMargins: { top: 0, bottom: 0 }, visible: false });

    // Paint the order blocks and FVG segments computed by the server.
    const obLayer = {
      doubleBands: [], zone: null, patOn: true, boxes: [], on: true, fvg: [], fvgOn: true, request: null, selected: null, drawnBoxes: [], drawnPoints: [], draftPoints: [], draftBox: null,
      attached(p) { this.request = p.requestUpdate; },
      detached() { this.request = null; },
      updateAllViews() {},
      paneViews() { return [obView]; },
      priceAxisPaneViews() { return [tagView]; },
    };
    const obView = {
      zOrder: () => 'bottom',
      renderer: () => ({
        draw(target) {
          if (overlaysHidden()) return;
          const showOB = obLayer.on && obLayer.boxes.length;
          const showFVG = obLayer.fvgOn && obLayer.fvg.length;
          const higher = data.htf_boxes;
          const showBands = obLayer.patOn && obLayer.doubleBands.length;
          const showDrawn = obLayer.drawnBoxes.length;
          if (!showOB && !showFVG && !higher && !showBands && !showDrawn && !obLayer.zone && obLayer.selected == null &&
              !obLayer.drawnPoints.length && !obLayer.draftPoints.length && !obLayer.draftBox) return;
          target.useBitmapCoordinateSpace((scope) => {
            if (obLayer.selected != null) paintColumn(scope);
            if (showBands) paintDoubleBands(scope);
            if (higher) {
              paintFairValueGaps(scope, higher.fvg || [], higher);
              paintBoxes(scope, higher.ob || [], higher);
            }
            if (showFVG) paintFairValueGaps(scope, obLayer.fvg);
            if (showOB) paintBoxes(scope, obLayer.boxes);
            if (showDrawn) paintDrawnBoxes(scope, obLayer.drawnBoxes);
            if (obLayer.draftBox) paintDrawnBoxes(scope, [obLayer.draftBox]);
            paintDrawnPoints(scope, obLayer.drawnPoints);
            paintDrawnPoints(scope, obLayer.draftPoints);
            if (obLayer.zone) paintBoxes(scope, [obLayer.zone]);
          });
        },
      }),
    };
    candles.attachPrimitive(obLayer);

    // The tapped bar's column.
    function paintColumn({ context: ctx, bitmapSize, horizontalPixelRatio: px }) {
      const scale = chart.timeScale();
      const x = scale.timeToCoordinate(obLayer.selected);
      if (x == null) return;
      // Wide enough to see when many bars share the screen.
      const width = Math.max(scale.options().barSpacing, 6);
      ctx.save();
      ctx.fillStyle = alpha(c.accent, 0.22);
      ctx.fillRect(Math.round((x - width / 2) * px), 0, Math.round(width * px), bitmapSize.height);
      ctx.restore();
    }

    function paintDoubleBands({context: ctx, horizontalPixelRatio: px, verticalPixelRatio: py}) {
      ctx.save();
      ctx.fillStyle = alpha(c.accent, 0.2);
      const scale = chart.timeScale();
      for (const band of obLayer.doubleBands) {
        const from = scale.timeToCoordinate(band.from);
        const to = scale.timeToCoordinate(band.to);
        const a = candles.priceToCoordinate(band.extreme);
        const b = candles.priceToCoordinate(band.edge);
        if ([from, to, a, b].some((v) => v == null)) continue;
        ctx.fillRect(from * px, Math.min(a, b) * py, Math.max((to - from) * px, px), Math.abs(a - b) * py);
      }
      ctx.restore();
    }

    // Interpolate within the displayed bar spacing, including across a session gap.
    function drawingX(time) {
      const scale = chart.timeScale();
      if (byTime.has(time)) return scale.timeToCoordinate(time);
      const bars = data.bars;
      let lo = 0, hi = bars.length;
      while (lo < hi) {
        const mid = Math.floor((lo + hi) / 2);
        if (bars[mid].t < time) lo = mid + 1;
        else hi = mid;
      }
      if (lo === 0 || lo === bars.length) return null;
      const left = bars[lo - 1].t, right = bars[lo].t;
      const x1 = scale.timeToCoordinate(left), x2 = scale.timeToCoordinate(right);
      return x1 == null || x2 == null ? null : x1 + (x2 - x1) * (time - left) / (right - left);
    }

    function paintDrawnPoints({ context: ctx, horizontalPixelRatio: px, verticalPixelRatio: py }, points) {
      if (!points.length) return;
      ctx.save();
      ctx.fillStyle = c.drawn;
      for (const p of points) {
        const x = drawingX(p.t), y = candles.priceToCoordinate(p.y);
        if (x != null && y != null) ctx.fillRect((x - 2) * px, (y - 2) * py, 4 * px, 4 * py);
      }
      ctx.restore();
    }

    function paintDrawnBoxes(scope, boxes) {
      const ctx = scope.context;
      const px = scope.horizontalPixelRatio;
      const py = scope.verticalPixelRatio;
      ctx.save();
      ctx.lineWidth = px;
      ctx.setLineDash([]);
      for (const box of boxes) {
        const x1 = drawingX(box.t1);
        const x2 = drawingX(box.t2);
        const top = candles.priceToCoordinate(box.top);
        const bottom = candles.priceToCoordinate(box.bottom);
        if ([x1, x2, top, bottom].some((v) => v == null)) continue;
        const left = Math.round(Math.min(x1, x2) * px) + 0.5;
        const width = Math.max(Math.round(Math.abs(x2 - x1) * px), 2 * px);
        const y = Math.round(Math.min(top, bottom) * py) + 0.5;
        const height = Math.max(Math.round(Math.abs(bottom - top) * py), py);
        ctx.fillStyle = alpha(c.drawn, 0.12);
        ctx.strokeStyle = c.drawn;
        ctx.fillRect(left, y, width, height);
        ctx.strokeRect(left, y, width, height);
      }
      ctx.restore();
    }

    // The cursor is the last candle's close. Place it at the right edge of
    // that candle, since the time scale only has slots for candle opens.
    function higherBoxX(time, end) {
      if (time <= data.last_t) return drawingX(time);
      const scale = chart.timeScale();
      const last = scale.timeToCoordinate(data.last_t);
      if (last == null) return null;
      return last + scale.options().barSpacing / 2 * (time - data.last_t) / (end - data.last_t);
    }

    // A higher-timeframe label belongs to its box: there is none (null) when the
    // box is outside the pane, otherwise it is kept inside the pane's edges.
    function higherLabelX(scope, label, left, box) {
      const { width, height } = scope.bitmapSize;
      if (box.right <= 0 || box.left >= width || box.bottom <= 0 || box.top >= height) return null;
      const rightmost = width - scope.context.measureText(label).width;
      return Math.max(0, Math.min(left, rightmost));
    }

    function paintBoxes(scope, boxes, higher) {
      const ctx = scope.context;
      const px = scope.horizontalPixelRatio;
      const py = scope.verticalPixelRatio;
      const ts = chart.timeScale();
      const x = (t) => {
        const v = higher ? higherBoxX(t, higher.end) : ts.timeToCoordinate(t);
        return v == null ? null : Math.round(v * px);
      };
      const y = (p) => { const v = candles.priceToCoordinate(p); return v == null ? null : Math.round(v * py); };
      ctx.save();
      ctx.font = Math.round(10 * py) + 'px sans-serif';
      ctx.textBaseline = 'bottom';
      boxes.forEach((b, i) => {
        const x1 = x(b.t);
        const x2 = x(b.to_t);
        const yt = y(b.top_y);
        const yb = y(b.bottom_y);
        if (x1 == null || x2 == null || yt == null || yb == null) return;
        const color = b.bull ? c.hit : c.up;
        const fade = b.failed ? 0.35 : 1;
        const left = Math.min(x1, x2);
        const width = Math.max(Math.abs(x2 - x1), 2 * px);
        ctx.globalAlpha = fade;
        ctx.fillStyle = alpha(color, 0.18);
        ctx.fillRect(left, Math.min(yt, yb), width, Math.abs(yb - yt) || py);
        ctx.strokeStyle = alpha(color, 0.9);
        ctx.lineWidth = px;
        ctx.setLineDash([]);
        ctx.strokeRect(left + 0.5, Math.min(yt, yb) + 0.5, width, Math.abs(yb - yt) || py);
        // Ladder ticks: short marks at the left edge, longer once the level was reached.
        b.ladder.forEach((l) => {
          const yl = y(l.y);
          if (yl == null) return;
          ctx.globalAlpha = fade * (l.touched_t ? 1 : 0.7);
          ctx.lineWidth = (l.touched_t ? 2 : 1) * px;
          ctx.beginPath();
          ctx.moveTo(left, yl + 0.5);
          ctx.lineTo(left + (l.touched_t ? 14 : 8) * px, yl + 0.5);
          ctx.stroke();
        });
        ctx.globalAlpha = fade;
        ctx.lineWidth = px;
        // Stop: dashed at the wick end.
        const ys = y(b.stop_y);
        if (ys != null) {
          ctx.setLineDash([5 * px, 4 * px]);
          ctx.strokeStyle = alpha(c.miss, 0.95);
          ctx.beginPath();
          ctx.moveTo(left, ys + 0.5);
          ctx.lineTo(left + width, ys + 0.5);
          ctx.stroke();
        }
        // First target: dotted, only when a confirmed swing existed at formation.
        const y1 = b.t1_y ? y(b.t1_y) : null;
        if (y1 != null) {
          ctx.setLineDash([2 * px, 3 * px]);
          ctx.strokeStyle = alpha(color, 0.9);
          ctx.beginPath();
          ctx.moveTo(left, y1 + 0.5);
          ctx.lineTo(left + width, y1 + 0.5);
          ctx.stroke();
        }
        ctx.setLineDash([]);
        // State label above (support) or below (resistance) the box, for the
        // last five boxes (the ones the list names) so older boxes do not crowd the chart.
        if (!b.label || i < boxes.length - 5) return;
        ctx.globalAlpha = Math.max(fade, 0.6);
        ctx.fillStyle = color;
        ctx.textBaseline = b.bull ? 'top' : 'bottom';
        const label = higher ? higher.tf + " " + b.label + " · " + b.bottom + "–" + b.top : b.label;
        const labelX = left + 2 * px;
        const at = higher ? higherLabelX(scope, label, labelX,
          { left, right: left + width, top: Math.min(yt, yb), bottom: Math.min(yt, yb) + (Math.abs(yb - yt) || py) }) : labelX;
        if (at != null) ctx.fillText(label, at, b.bull ? Math.max(yt, yb) + 2 * py : Math.min(yt, yb) - 2 * py);
      });
      ctx.restore();
    }

    function paintFairValueGaps(scope, gaps, higher) {
      const { context: ctx, horizontalPixelRatio: px, verticalPixelRatio: py } = scope;
      const ts = chart.timeScale();
      ctx.save();
      ctx.lineWidth = px;
      const x = higher ? (time) => higherBoxX(time, higher.end) : (time) => ts.timeToCoordinate(time);
      for (const [i, gap] of gaps.entries()) {
        const start = x(gap.t);
        const end = x(gap.to_t);
        const flip = gap.flip_t == null ? end : x(gap.flip_t);
        const top = candles.priceToCoordinate(gap.top_y);
        const bottom = candles.priceToCoordinate(gap.bottom_y);
        const mid = candles.priceToCoordinate(gap.mid_y);
        if ([start, end, flip, top, bottom, mid].some((v) => v == null)) continue;
        const color = higher ? (gap.bull ? c.hit : c.accent) : (gap.bull ? '#3489d1' : '#a05ecf');
        const y = Math.round(Math.min(top, bottom) * py) + 0.5;
        const height = Math.max(py, Math.round(Math.abs(bottom - top) * py));
        const middle = Math.round(mid * py) + 0.5;

        function segment(from, to, fromTime, toTime, flipped) {
          const left = Math.round(from * px) + 0.5;
          let width = Math.round(to * px) - Math.round(from * px);
          if (higher) {
            if (toTime > fromTime) width = Math.max(1, width);
            else if (gap.t === gap.to_t && !flipped) width = 2 * px;
            else return;
          }
          if (width <= 0) return;
          ctx.fillStyle = alpha(color, flipped ? 0.07 : 0.16);
          ctx.strokeStyle = color;
          ctx.fillRect(left, y, width, height);
          ctx.setLineDash(flipped ? [5 * px, 4 * px] : []);
          ctx.strokeRect(left, y, width, height);
          ctx.setLineDash([px, 3 * px]);
          ctx.beginPath();
          ctx.moveTo(left, middle);
          ctx.lineTo(left + width, middle);
          ctx.stroke();
        }

        const target = gap.t1_y ? candles.priceToCoordinate(gap.t1_y) : null;
        if (target != null) {
          ctx.strokeStyle = color;
          ctx.setLineDash([2 * px, 3 * px]);
          ctx.beginPath();
          ctx.moveTo(start * px, target * py);
          ctx.lineTo(flip * px, target * py);
          ctx.stroke();
        }
        const flipTime = gap.flip_t ?? gap.to_t;
        segment(start, flip, gap.t, flipTime, false);
        if (gap.flip_t != null) segment(flip, end, flipTime, gap.to_t, true);
        if (higher && i >= gaps.length - 5) {
          ctx.font = Math.round(10 * py) + 'px sans-serif';
          ctx.textBaseline = 'bottom';
          ctx.fillStyle = color;
          const label = higher.tf + ' FVG · ' + gap.label + ' · ' + gap.bottom + '–' + gap.top;
          const boxLeft = Math.min(start, end) * px;
          const at = higherLabelX(scope, label, (start + 2) * px,
            { left: boxLeft, right: Math.max(Math.max(start, end) * px, boxLeft + px), top: y, bottom: y + height });
          if (at != null) ctx.fillText(label, at, y - 2 * py);
        }
      }
      ctx.restore();
    }

    function applyOb() {
      obLayer.on = !obToggle || obToggle.checked;
      obLayer.fvgOn = !fvgToggle || fvgToggle.checked;
      obLayer.fvg = (data.fvg || []).filter((gap) => !fvgWidth?.checked || gap.wide);
      if (fvgWidth) {
        root.querySelector('.chart-fvg-wide-list').hidden = !fvgWidth.checked;
        root.querySelector('.chart-fvg-all-list').hidden = fvgWidth.checked;
      }
      if (obLayer.request) obLayer.request();
    }
    if (obToggle) obToggle.addEventListener('change', applyOb);
    if (fvgToggle) fvgToggle.addEventListener('change', applyOb);
    if (fvgWidth) fvgWidth.addEventListener('change', applyOb);

    let overlays = [];
    let fibSeries = [];
    let patSeries = [];
    let pivotSeries = [];
    let channelSeries = [];
    let liquiditySeries = [];
    let drawnPriceLines = [];
    let practiceLadderLines = [];
    let holdingPriceLines = [];
    let holdingSeries = [];
    let holdings = [];
    let allMarkers = [];
    let byTime = new Map();
    let rangeSet = false;

    // Times must strictly increase: a leg whose two ends share a time (a Fib leg
    // that starts on the last bar) makes setData throw, so it is skipped alone.
    // What a series shows beside its line: nothing on a phone.
    const named = (opts) => (phoneWidth()
      ? { lastValueVisible: false, title: '' }
      : { lastValueVisible: opts.lastValueVisible, title: opts.title || '' });

    // tag names a traded line's price label on a phone.
    function line(points, opts, tag) {
      for (let i = 1; i < points.length; i++) {
        if (!(points[i].time > points[i - 1].time)) return null;
      }
      const options = Object.assign({
        lastValueVisible: true, priceLineVisible: false, crosshairMarkerVisible: false, lineWidth: 1,
      }, opts);
      const s = chart.addLineSeries({ ...options, ...named(options), visible: !overlaysHidden() && options.visible !== false });
      try {
        s.setData(points);
      } catch (e) {
        chart.removeSeries(s);
        return null;
      }
      overlays.push(s);
      overlayOptions.set(s, options);
      if (tag && points.length) seriesTags.push({ ...tag, price: points[points.length - 1].value });
      return s;
    }
    const overlayOptions = new Map();
    function setOverlayVisible(series, visible) {
      overlayOptions.get(series).visible = visible;
      series.applyOptions({ visible: visible && !overlaysHidden() });
    }
    function applyOverlayVisibility() {
      overlayOptions.forEach((options, series) => setOverlayVisible(series, options.visible !== false));
      priceLines.forEach(({ options }, handle) => handle.applyOptions(priceLineDisplay(options.title)));
      drawnPriceLines.forEach(({ handle, title }) => handle.applyOptions(priceLineDisplay(title)));
      markSelection();
      applyMarkers();
      showLegend(legendTime);
    }

    const paneCharts = new Map();
    const sizeObserver = window.ResizeObserver ? new ResizeObserver(() => {
      chart.resize(holder.clientWidth, fitHeight());
      resizePanes();
    }) : null;
    if (sizeObserver) sizeObserver.observe(holder);

    const formatter = new Intl.NumberFormat('ko-KR', { maximumSignificantDigits: 6 });
    const seriesColors = [c.accent, c.hit, c.miss, c.down, c.up, c.drawn];
    const MA_STORAGE_KEY = 'board.chart.ma';
    const RSI_STORAGE_KEY = 'board.chart.rsi-period';
    const RSI_PERIODS = [7, 14, 21];
    const MA_PERIODS = ['20', '50', '200'];
    const maSlotState = [0, 1, 2].map(() => ({ kind: '', period: '20' }));
    let rsiPeriod = 14;
    let maSeries = [];
    let rsiPane = null;
    let divergencePriceSeries = [];
    const readSaved = (key) => { try { return localStorage.getItem(key); } catch (_) { return null; } };
    const saveValue = (key, value) => { try { localStorage.setItem(key, value); } catch (_) {} };
    if (rsiPeriodSelect) {
      const saved = Number(readSaved(RSI_STORAGE_KEY));
      if (RSI_PERIODS.includes(saved)) rsiPeriod = saved;
      rsiPeriodSelect.value = String(rsiPeriod);
      rsiPeriodSelect.addEventListener('change', () => {
        const next = Number(rsiPeriodSelect.value);
        if (!RSI_PERIODS.includes(next)) return;
        rsiPeriod = next;
        saveValue(RSI_STORAGE_KEY, String(rsiPeriod));
        drawPriceDivergences();
        drawRSI();
        applyMarkers();
        showLegend(selected?.time);
      });
    }
    try {
      const parsed = JSON.parse(readSaved(MA_STORAGE_KEY) || 'null');
      if (Array.isArray(parsed)) {
        for (let i = 0; i < maSlotState.length; i++) {
          const slot = parsed[i];
          if (!slot) continue;
          if (slot.kind === '' || slot.kind === 'sma' || slot.kind === 'ema') maSlotState[i].kind = slot.kind;
          if (MA_PERIODS.includes(String(slot.period))) maSlotState[i].period = String(slot.period);
        }
      }
    } catch (_) {}
    function syncMASelects() {
      for (const select of maKindSelects) {
        const i = Number(select.dataset?.slot || 0) - 1;
        if (maSlotState[i]) select.value = maSlotState[i].kind;
      }
      for (const select of maPeriodSelects) {
        const i = Number(select.dataset?.slot || 0) - 1;
        if (maSlotState[i]) select.value = maSlotState[i].period;
      }
    }
    function onMAChange() {
      for (const select of maKindSelects) {
        const i = Number(select.dataset?.slot || 0) - 1;
        if (maSlotState[i]) maSlotState[i].kind = select.value;
      }
      for (const select of maPeriodSelects) {
        const i = Number(select.dataset?.slot || 0) - 1;
        if (maSlotState[i]) maSlotState[i].period = select.value;
      }
      saveValue(MA_STORAGE_KEY, JSON.stringify(maSlotState));
      drawMA();
    }
    for (const select of [...maKindSelects, ...maPeriodSelects]) select.addEventListener('change', onMAChange);
    syncMASelects();

    function valuedRuns(points) {
      const runs = [];
      let run = [];
      for (const pt of points || []) {
        if (pt.v == null) {
          if (run.length) runs.push(run);
          run = [];
          continue;
        }
        run.push({ time: pt.t, value: pt.v });
      }
      if (run.length) runs.push(run);
      return runs;
    }

    function drawMA() {
      maSeries.forEach((item) => chart.removeSeries(item.series));
      maSeries = [];
      if (maLabels) maLabels.replaceChildren();
      if (overlaysHidden()) return;
      const entries = data.ma || [];
      const seen = new Set();
      const labels = [];
      let index = 0;
      for (const slot of maSlotState) {
        if (!slot.kind) continue;
        const key = slot.kind + ':' + slot.period;
        if (seen.has(key)) continue;
        seen.add(key);
        const entry = entries.find((item) => item.kind === slot.kind && String(item.period) === slot.period);
        if (!entry) continue;
        const runs = valuedRuns(entry.points);
        if (!runs.length) continue;
        const color = seriesColors[index % seriesColors.length];
        const label = entry.kind.toUpperCase() + ' ' + entry.period + (entry.slope ? ' ' + entry.slope : '');
        for (const run of runs) {
          const options = {
            color, lineWidth: 2, lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
            title: phoneWidth() ? '' : label,
          };
          const series = chart.addLineSeries(options);
          series.setData(run);
          maSeries.push({ series, options, label, color });
        }
        labels.push({ label, color });
        index++;
      }
      if (maLabels) {
        for (const item of labels) {
          const span = document.createElement('span');
          span.className = 'chart-ma-label';
          span.style.color = item.color;
          span.textContent = item.label;
          maLabels.append(span);
        }
      }
    }

    function removeRSIPane() {
      if (!rsiPane) return;
      rsiPane.chart.remove();
      rsiPane.section.remove();
      rsiPane = null;
    }
    function ensureRSIPane() {
      if (rsiPane) return rsiPane;
      const section = document.createElement('section');
      section.className = 'chart-pane chart-rsi-pane';
      const title = document.createElement('strong');
      title.textContent = 'RSI';
      const meta = document.createElement('p');
      meta.className = 'muted';
      const values = document.createElement('p');
      values.className = 'chart-rsi-values';
      const canvas = document.createElement('div');
      canvas.className = 'chart-pane-canvas';
      canvas.setAttribute('role', 'img');
      canvas.setAttribute('aria-label', 'RSI');
      section.append(title, meta, values, canvas);
      paneHolder.append(section);
      const chart = LW.createChart(canvas, {
        ...chartOptions, width: canvas.clientWidth, height: 125,
        crosshair: { mode: LW.CrosshairMode.Normal, horzLine: { visible: false, labelVisible: false } },
        timeScale: { ...chartOptions.timeScale, visible: false },
      });
      const axis = chart.addLineSeries({
        color: c.muted, lineVisible: false, pointMarkersVisible: false, lastValueVisible: false,
        priceLineVisible: false, crosshairMarkerVisible: false,
        autoscaleInfoProvider: () => ({ priceRange: { minValue: 0, maxValue: 100 } }),
      });
      axis.setData(data.bars.map((b) => ({ time: b.t, value: 50 })));
      chart.timeScale().subscribeVisibleLogicalRangeChange((next) => linkRange(chart, next));
      chart.subscribeCrosshairMove((param) => linkCrosshair(chart, param.time));
      rsiPane = { section, title, meta, values, canvas, chart, axis, guides: [], series: [], titles: [] };
      return rsiPane;
    }
    function activeRSI() {
      const periods = data.rsi?.periods || [];
      return periods.find((item) => item.period === rsiPeriod) || periods[0];
    }

    function divergences() {
      return activeRSI()?.divergences || [];
    }

    function divergenceColor(mark) {
      return mark.kind === 'low' ? c.up : c.down;
    }

    function drawDivergenceSegments(target, field) {
      return divergences().map((mark) => {
        const series = target.addLineSeries({
          color: divergenceColor(mark), lineWidth: 2,
          lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
        });
        series.setData(mark.points.map((point) => ({ time: point.t, value: point[field] })));
        return series;
      });
    }

    function drawPriceDivergences() {
      divergencePriceSeries.forEach((series) => chart.removeSeries(series));
      divergencePriceSeries = overlaysHidden() ? [] : drawDivergenceSegments(chart, 'price');
    }

    function drawRSI() {
      if (!paneHolder || !paneToggle || !paneToggle.checked) return;
      const rsi = data.rsi;
      if (!rsi || !Array.isArray(rsi.periods) || !rsi.periods.length) { removeRSIPane(); return; }
      const p = ensureRSIPane();
      p.axis.setData(data.bars.map((b) => ({ time: b.t, value: 50 })));
      p.guides.forEach((handle) => p.axis.removePriceLine(handle));
      p.guides = [];
      p.series.forEach((series) => p.chart.removeSeries(series));
      p.series = [];
      p.titles = [];
      const entry = activeRSI();
      const levels = Array.isArray(rsi.levels) && rsi.levels.length ? rsi.levels : [30, 50, 70];
      if (entry) {
        const runs = valuedRuns(entry.points);
        const title = phoneWidth() ? '' : 'RSI(' + entry.period + ')';
        runs.forEach((run) => {
          const main = p.chart.addLineSeries({
            color: c.accent, lineWidth: 1, lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
            priceFormat: { type: 'custom', minMove: 0.01, formatter: (n) => formatter.format(n) },
            title,
            autoscaleInfoProvider: () => ({ priceRange: { minValue: 0, maxValue: 100 } }),
          });
          main.setData(run);
          p.series.push(main);
          p.titles.push('RSI(' + entry.period + ')');
        });
        // The guides belong to the full timeline axis, so a viewport showing
        // only a later run still draws all three levels.
        p.guides = levels.map((level) => p.axis.createPriceLine({
          price: level, color: alpha(c.muted, 0.75), lineWidth: 1, lineStyle: LW.LineStyle.Dashed,
          axisLabelVisible: true, title: '',
        }));
        if (entry.forming && entry.forming.v != null) {
          const forming = p.chart.addLineSeries({
            color: alpha(c.accent, 0.45), lineWidth: 1, lineVisible: false, pointMarkersVisible: true, pointMarkersRadius: 4,
            lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
            title: phoneWidth() ? '' : '진행 중',
          });
          forming.setData([{ time: entry.forming.t, value: entry.forming.v }]);
          p.series.push(forming);
          p.titles.push('진행 중');
        }
        const segments = drawDivergenceSegments(p.chart, 'rsi');
        p.series.push(...segments);
        p.titles.push(...segments.map(() => ''));
        const last = [...(entry.points || [])].reverse().find((pt) => pt.v != null);
        const running = entry.forming && entry.forming.v != null ? entry.forming.v : null;
        p.title.textContent = 'RSI (' + entry.period + ')';
        p.values.textContent = 'RSI(' + entry.period + ') ' + (last ? formatter.format(last.v) : '—') +
          (running != null ? ' · 진행 중 ' + formatter.format(running) : '');
        p.meta.textContent = 'Wilder 평활 · 기준선 ' + levels.join('/') + ' · 확정 봉만 사용' +
          (running != null ? ' · 진행 중(형성 봉)' : '');
      }
      const range = chart.timeScale().getVisibleLogicalRange();
      if (range) p.chart.timeScale().setVisibleLogicalRange(range);
    }
    let contextResult;
    let contextRequest;
    let contextKey;
    let contextReadAt = 0;
    let contextRetry = false;
    let contextPending = false;
    let contextTimer;
    let contextDeadline;
    let contextGaveUp = false;
    let loadKey;
    let loadSince = 0;
    let loadAttempt = 0;
    let loadSeenPending = false;
    let linkingCrosshair = false;
    let updatingPanes = false;

    function resizePanes() {
      if (!paneToggle || !paneToggle.checked) return;
      paneCharts.forEach((p) => p.chart?.resize(p.canvas.clientWidth, 125));
      rsiPane?.chart.resize(rsiPane.canvas.clientWidth, 125);
    }

    function linkRange(from, range) {
      if (!range || updatingPanes || !paneToggle.checked) return;
      const targets = [chart, ...Array.from(paneCharts.values(), (p) => p.chart).filter(Boolean), ...(rsiPane?.chart ? [rsiPane.chart] : [])];
      for (const other of targets) {
        if (other === from) continue;
        const scale = other.timeScale();
        const current = scale.getVisibleLogicalRange();
        if (!current || Math.abs(current.from - range.from) > 0.01 || Math.abs(current.to - range.to) > 0.01) {
          scale.setVisibleLogicalRange(range);
        }
      }
    }

    function linkCrosshair(from, time) {
      if (linkingCrosshair || !paneToggle.checked) return;
      linkingCrosshair = true;
      try {
        showLegend(time);
        if (from !== chart) {
          const bar = byTime.get(time);
          if (bar && bar.c != null) chart.setCrosshairPosition(+bar.c, time, candles);
          else chart.clearCrosshairPosition();
        }
        paneCharts.forEach((p) => {
          if (!p.chart) return;
          showPaneValues(p, time);
          if (p.chart === from) return;
          const first = p.series[0];
          if (time != null && first && first.points.length) {
            const value = first.byTime.get(time)?.value ?? first.points[0].value;
            p.chart.setCrosshairPosition(value, time, first.handle);
          } else {
            p.chart.clearCrosshairPosition();
          }
        });
      } finally {
        linkingCrosshair = false;
      }
    }

    function showPaneValues(p, time) {
      p.values.replaceChildren();
      p.series.forEach((s, i) => {
        const point = time == null ? s.points.at(-1) : s.byTime.get(time);
        const item = document.createElement('span');
        item.style.color = seriesColors[i % seriesColors.length];
        item.textContent = s.name + ' ' + (point ? formatter.format(point.value) : '—') + ' ';
        if (point?.badge) {
          const badge = document.createElement('span');
          badge.className = 'chart-pane-badge';
          badge.textContent = point.badge;
          item.append(badge, ' ');
        }
        p.values.append(item);
      });
    }

    function addPane(pane) {
      const section = document.createElement('section');
      section.className = 'chart-pane';
      const title = document.createElement('strong');
      title.textContent = pane.name;
      const meta = document.createElement('p');
      meta.className = 'muted';
      section.append(title, meta);
      paneHolder.append(section);
      return { section, meta };
    }

    // Split the volume average into contiguous runs so Lightweight Charts
    // cannot bridge a slot that has no average, even after whitespace is
    // filtered out of the line series.
    function averageRuns(points) {
      const values = new Map(points.map((v) => [v.time, v]));
      const runs = [];
      let run = null;
      for (const time of byTime.keys()) {
        const point = values.get(time);
        if (point && point.value != null) {
          if (!run) {
            run = [];
            runs.push(run);
          }
          run.push({ time, value: point.value });
        } else {
          run = null;
        }
      }
      return runs;
    }

    function drawPanes() {
      if (!paneHolder || !paneToggle.checked) return;
      const panes = data.panes || [];
      const pending = contextPending || !contextResult && panes.some((p) => p.id !== 'volume' && !p.hidden_reason);
      paneHolder.setAttribute('aria-busy', String(pending));
      const unavailable = panes.filter((p) => p.hidden_reason);
      let support = paneHolder.querySelector('.chart-pane-support');
      if (unavailable.length && !support) {
        support = document.createElement('p');
        support.className = 'chart-pane-support muted';
        support.textContent = unavailable.map((p) => p.name + ' · ' + p.hidden_reason).join(' / ');
      }
      const context = new Map((contextResult || []).map((p) => [p.id, p]));
      const range = chart.timeScale().getVisibleLogicalRange();
      updatingPanes = true;
      for (const base of panes) {
        const pane = context.get(base.id) || base;
        if (pane.hidden_reason) continue;
        let p = paneCharts.get(pane.id);
        if (!p) {
          p = addPane(pane);
          paneCharts.set(pane.id, p);
        }
        const received = pane.last_received ? kst(Date.parse(pane.last_received) / 1000, '1h') + ' KST' : '불명';
        p.meta.textContent = pane.source + ' · 마지막 수신 ' + received;
        if (pane.live) {
          const liveReceipt = kst(Date.parse(pane.live.received) / 1000, '1h');
          const observed = kst(Date.parse(pane.live.observed) / 1000, '1h');
          p.meta.textContent += ' · 최신 저장값 ' + formatter.format(pane.live.value) +
            ' · 관측 ' + observed + ' KST · 수신 ' + liveReceipt + ' KST';
          if (pane.live.stale) p.meta.textContent += ' · 오래된 값';
        }
        if (pane.note) p.meta.textContent += ' · ' + pane.note;
        const isVolume = pane.id === 'volume';
        const sourceSeries = (pane.series || []).filter((s) => s.points.some((v) => v.value != null && byTime.has(v.time)));
        if (!sourceSeries.length) {
          if (p.chart) {
            p.chart.remove();
            p.values.remove();
            p.canvas.remove();
            p.chart = null;
            p.forming = null;
          }
          const missing = (pane.statuses || []).some((s) => s.reason === 'api_missing');
          if (!pane.live) p.meta.textContent += missing ? ' · API 미제공' : (pane.id !== 'volume' && pending ? ' · 조회 중' : ' · 표시할 값 없음');
          continue;
        }
        if (!p.chart) {
          p.values = document.createElement('p');
          p.canvas = document.createElement('div');
          p.canvas.className = 'chart-pane-canvas';
          p.canvas.setAttribute('role', 'img');
          p.canvas.setAttribute('aria-label', pane.name);
          p.section.append(p.values, p.canvas);
          p.chart = LW.createChart(p.canvas, {
            ...chartOptions, width: p.canvas.clientWidth, height: 125,
            crosshair: { mode: LW.CrosshairMode.Normal, horzLine: { visible: false, labelVisible: false } },
            timeScale: { ...chartOptions.timeScale, visible: false },
          });
          p.axis = p.chart.addLineSeries({ visible: false });
          p.series = [];
          if (isVolume) {
            p.forming = p.chart.addCandlestickSeries({
              upColor: 'transparent', downColor: 'transparent', wickVisible: false,
              borderUpColor: seriesColors[0], borderDownColor: seriesColors[0],
              lastValueVisible: false, priceLineVisible: false,
            });
            p.formingMarks = [];
            const formingView = {
              zOrder: () => 'top',
              renderer: () => ({
                draw(target) {
                  if (!p.formingMarks.length) return;
                  target.useBitmapCoordinateSpace(({ context: ctx, horizontalPixelRatio: px, verticalPixelRatio: py }) => {
                    const scale = p.chart.timeScale();
                    const spacing = scale.options().barSpacing;
                    // When the bar has room, the candlestick already draws a
                    // hollow body. At dense phone fit the candlestick fills solid,
                    // so cap the forming bar with a wider shape instead.
                    if (spacing > 2) return;
                    ctx.save();
                    ctx.fillStyle = seriesColors[0];
                    for (const mark of p.formingMarks) {
                      const x = scale.timeToCoordinate(mark.time);
                      const y = p.forming.priceToCoordinate(mark.value);
                      if (x == null || y == null) continue;
                      const centre = Math.round(x * px);
                      const half = Math.max(2, spacing / 2) * px;
                      const top = Math.round(y * py);
                      const cap = Math.max(2, Math.round(3 * py));
                      ctx.beginPath();
                      ctx.moveTo(centre, top - cap);
                      ctx.lineTo(centre - half, top);
                      ctx.lineTo(centre + half, top);
                      ctx.closePath();
                      ctx.fill();
                    }
                    ctx.restore();
                  });
                },
              }),
            };
            p.formingPrimitive = {
              attached(params) { p.formingRequest = params.requestUpdate; },
              detached() { p.formingRequest = null; },
              updateAllViews() {},
              paneViews() { return [formingView]; },
            };
            p.forming.attachPrimitive(p.formingPrimitive);
          }
          p.chart.timeScale().subscribeVisibleLogicalRangeChange((next) => linkRange(p.chart, next));
          p.chart.subscribeCrosshairMove((param) => linkCrosshair(p.chart, param.time));
        }
        p.axis.setData(data.bars.map((b) => ({ time: b.t })));
        const dropSeries = (entry) => {
          for (const handle of entry.handles || [entry.handle]) {
            if (handle) p.chart.removeSeries(handle);
          }
        };
        while (p.series.length > sourceSeries.length) dropSeries(p.series.pop());
        for (const [i, s] of sourceSeries.entries()) {
          const options = {
            color: seriesColors[i % seriesColors.length], lastValueVisible: false, priceLineVisible: false,
            priceFormat: { type: 'custom', minMove: pane.id === 'funding' ? 0.00001 : 0.001, formatter: (n) => formatter.format(n) },
          };
          const isFlow = pane.id === 'investors' || pane.id === 'market-flow' || pane.id === 'program';
          const isAverage = isVolume && i === 1;
          const points = s.points.filter((v) => v.value != null && byTime.has(v.time));
          if (isAverage) {
            if (p.series[i]) dropSeries(p.series[i]);
            const runs = averageRuns(s.points);
            const handles = runs.map((run) => {
              const segment = p.chart.addLineSeries({ ...options, lineWidth: 1 });
              segment.setData(run);
              return segment;
            });
            p.series[i] = { name: s.name, handle: handles[0] || null, handles, points, byTime: new Map(points.map((v) => [v.time, v])) };
            continue;
          }
          const handle = p.series[i]?.handle || (isFlow
            ? p.chart.addLineSeries({ ...options, lineVisible: false, pointMarkersVisible: true, pointMarkersRadius: 3 })
            : p.chart.addHistogramSeries(options));
          if (isVolume) {
            const forming = points.filter((v) => v.forming);
            p.forming.setData(forming.map((v) => ({
              time: v.time, open: 0, low: 0, close: v.value, high: v.value,
            })));
            p.formingMarks = forming;
            if (p.formingRequest) p.formingRequest();
            handle.setData(points.filter((v) => !v.forming).map((v) => v.badge ? { ...v, color: c.miss } : v));
          } else {
            handle.setData(points);
          }
          p.series[i] = { name: s.name, handle, points, byTime: new Map(points.map((v) => [v.time, v])) };
        }
        showPaneValues(p, null);
        if (range) p.chart.timeScale().setVisibleLogicalRange(range);
      }
      if (support) paneHolder.append(support);
      drawRSI();
      updatingPanes = false;
      if (phoneWidth() && window.requestAnimationFrame) window.requestAnimationFrame(alignPaneAxes);
    }

    // A narrow axis lets a long price widen one chart alone, which would move its
    // bars out of line with the others; every chart takes the widest.
    function alignPaneAxes() {
      if (!root.isConnected || !phoneWidth() || !paneToggle.checked) return;
      const charts = [chart, ...Array.from(paneCharts.values(), (p) => p.chart).filter(Boolean), ...(rsiPane?.chart ? [rsiPane.chart] : [])];
      const width = Math.max(axisWidth(), ...charts.map((each) => each.priceScale('right').width()));
      for (const each of charts) each.applyOptions({ rightPriceScale: { minimumWidth: width } });
    }

    function giveUpContext() {
      contextGaveUp = true;
      contextPending = contextRetry = false;
      loadAttempt = 0;
      clearTimeout(contextTimer);
      clearTimeout(contextDeadline);
    }

    // Once a pending answer was seen, the loader's two minutes run from the
    // first request for this panel key, across retries and failed reads.
    function contextExpired() {
      if (!loadSeenPending || Date.now() < loadSince + LOADER_LIMIT_MS) return;
      const running = contextRequest;
      contextRequest = null;
      giveUpContext();
      running?.abort();
      if (root.isConnected) drawPanes();
    }

    async function readContext() {
      if (!root.isConnected || document.hidden || !paneToggle || !paneToggle.checked || contextRequest ||
          !(data.panes || []).some((p) => p.id !== 'volume' && !p.hidden_reason)) return;
      const key = data.panel_key;
      if (contextKey === key && (!contextRetry || Date.now() < contextReadAt)) return;
      clearTimeout(contextTimer);
      if (loadKey !== key) {
        loadKey = key;
        loadAttempt = 0;
        loadSince = 0;
        loadSeenPending = false;
        clearTimeout(contextDeadline);
      }
      const at = Date.now();
      if (!loadSince) loadSince = at;
      if (loadSeenPending && at - loadSince >= LOADER_LIMIT_MS) {
        giveUpContext();
        drawPanes();
        return;
      }
      contextGaveUp = false;
      const request = new AbortController();
      contextRequest = request;
      const url = new URL(root.dataset.dataUrl, location.href);
      url.searchParams.set('panels', 'context');
      // The server then loads every missing bar for this one request.
      url.searchParams.set('all', '1');
      try {
        const res = await fetch(url, { signal: request.signal, cache: 'no-store' });
        if (!res.ok) throw new Error('context');
        const response = await res.json();
        if (contextRequest !== request) return;
        contextResult = response.panes || [];
        contextKey = key;
        contextPending = !!response.pending;
        contextRetry = response.pending || response.retry;
        contextReadAt = Date.now() + 60000;
        if (response.pending) {
          loadSeenPending = true;
          const delay = loaderDelay(loadAttempt, Date.now() - loadSince);
          if (delay == null) {
            giveUpContext();
          } else {
            loadAttempt++;
            clearTimeout(contextDeadline);
            contextDeadline = setTimeout(contextExpired, Math.max(0, loadSince + LOADER_LIMIT_MS - Date.now()));
            contextReadAt = Date.now() + delay - 100;
            contextTimer = setTimeout(readContext, delay);
          }
        } else {
          clearTimeout(contextDeadline);
          loadAttempt = 0;
          loadSince = 0;
          loadSeenPending = false;
        }
      } catch (error) {
        if (error.name !== 'AbortError') {
          contextResult ||= [];
          contextPending = false;
          contextRetry = true;
          contextReadAt = Date.now() + 60000;
          contextKey = key;
          loadAttempt = 0;
        }
      } finally {
        if (contextRequest === request) contextRequest = null;
        if (root.isConnected) drawPanes();
      }
    }

    function pauseContext() {
      clearTimeout(contextTimer);
      clearTimeout(contextDeadline);
      contextRequest?.abort();
      contextRequest = null;
    }

    // A loader that was waiting reads at once, with a new two minutes.
    function resumeContext() {
      loadAttempt = 0;
      loadSince = 0;
      loadSeenPending = false;
      if (contextPending) contextReadAt = 0;
      readContext();
    }

    if (paneToggle) {
      paneToggle.addEventListener('change', () => {
        paneHolder.hidden = !paneToggle.checked;
        if (!paneToggle.checked) pauseContext();
        else {
          if (contextGaveUp) contextKey = undefined;
          resizePanes();
          drawPanes();
          resumeContext();
        }
      });
      chart.timeScale().subscribeVisibleLogicalRangeChange((range) => linkRange(chart, range));
    }

    function drawHoldings() {
      holdingPriceLines.forEach(removePriceLine);
      holdingPriceLines = [];
      holdingSeries.forEach((series) => {
        chart.removeSeries(series);
        overlayOptions.delete(series);
      });
      overlays = overlays.filter((series) => !holdingSeries.includes(series));
      holdingSeries = [];
      holdingTags = [];
      for (const holding of holdings) {
        const options = { color: c.accent, title: holding.label, lineStyle: LW.LineStyle.Dashed };
        if (data.first_t === data.last_t) {
          holdingPriceLines.push(addPriceLine({ ...options, price: holding.price, lineWidth: 1 }, holding.label));
          continue;
        }
        const series = line([{ time: data.first_t, value: holding.price }, { time: data.last_t, value: holding.price }], options);
        if (series) {
          holdingSeries.push(series);
          holdingTags.push({ name: holding.label, color: options.color, price: holding.price });
        }
      }
      obLayer.request?.();
    }

    function draw(d) {
      data = d;
      const compact = phoneWidth();
      updateRiskReward(d.bars);
      const source = root.querySelector('.chart-source');
      if (source && d.source) source.textContent = '봉 출처 · ' + d.source;
      overlays.forEach((s) => chart.removeSeries(s));
      overlays = [];
      drawnPriceLines.forEach(({ handle }) => candles.removePriceLine(handle));
      drawnPriceLines = [];
      practiceLadderLines.forEach(removePriceLine);
      practiceLadderLines = [];
      holdingSeries = [];
      overlayOptions.clear();
      seriesTags.length = 0;
      fibSeries = [];
      pivotSeries = [];
      channelSeries = [];
      byTime = new Map(d.bars.map((b) => [b.t, b]));
      const priceFormat = { type: 'custom', minMove: Math.pow(10, -d.decimals), formatter: (p) => group(p.toFixed(d.decimals)) };
      candles.applyOptions({ priceFormat });

      candles.setData(d.bars.map((b) => {
        if (b.s === 'unknown') return { time: b.t };
        const p = { time: b.t, open: +b.o, high: +b.h, low: +b.l, close: +b.c };
        if (b.s === 'partial') {
          const col = alpha(+b.c < +b.o ? c.down : c.up, 0.35);
          p.color = col; p.borderColor = col; p.wickColor = col;
        }
        return p;
      }));
      gaps.setData(d.bars.filter((b) => b.s === 'unknown').map((b) => ({ time: b.t, value: 1, color: alpha(c.muted, 0.22) })));

      const markers = [];
      d.pivots.forEach((p) => {
        const color = p.kind === 'high' ? c.up : c.down;
        const to = d.last_t;
        const from = p.provisional && p.t === to ? d.bars.at(-2)?.t ?? to : p.t;
        const pts = from === to ? [] : [{ time: from, value: p.y }, { time: to, value: p.y }];
        const pivotLine = line(pts, {
          color: p.dim ? alpha(color, 0.4) : color, lineWidth: p.scale === 'major' ? 2 : 1,
          lineStyle: p.provisional ? LW.LineStyle.Dashed : LW.LineStyle.Solid, title: p.title,
        });
        if (pivotLine) pivotSeries.push(pivotLine);
        if (p.in_window && !p.provisional) {
          markers.push({
            time: p.t, position: p.kind === 'high' ? 'aboveBar' : 'belowBar', shape: 'circle', color,
            size: p.scale === 'major' ? 2 : 1, text: compact ? '' : (p.scale === 'major' ? '대' : ''), pivot: true,
          });
        }
        if (!p.provisional && p.confirm_t != null) {
          markers.push({
            time: p.confirm_t, position: p.kind === 'high' ? 'aboveBar' : 'belowBar',
            shape: 'square', color, size: 1, text: compact ? '' : '확정', pivot: true,
          });
        }
      });

      if (d.channel) {
        d.channel.lines.forEach((l) => {
          const channelLine = line([{ time: l.t1, value: l.y1 }, { time: l.t2, value: l.y2 }], {
            color: d.channel.validity === 'valid' ? (l.kind === 'upper' ? c.up : c.down) : c.muted,
            lineStyle: LW.LineStyle.LargeDashed, lineWidth: d.channel.validity === 'valid' ? 2 : 1, title: l.label,
          });
          if (channelLine) channelSeries.push(channelLine);
        });
      }

      (d.fib || []).forEach((f) => {
        const color = f.scale === 'major' ? c.accent : c.muted;
        f.levels.forEach((lv) => {
          const s = line([{ time: f.from_t, value: lv.y }, { time: d.last_t, value: lv.y }], {
            color, lineWidth: f.scale === 'major' ? 2 : 1, title: lv.title,
            lineStyle: lv.ext ? LW.LineStyle.Dashed : (lv.ratio === '0' || lv.ratio === '1' ? LW.LineStyle.Solid : LW.LineStyle.Dotted),
          });
          if (s) fibSeries.push(s);
        });
      });
      applyFib();
      obLayer.boxes = d.ob || [];
      applyOb();

      // Chart patterns (pattern-v1): a dotted sketch through the anchors, the
      // neckline, the cup's dashed stop and dotted targets, and a state badge.
      patSeries = [];
      obLayer.doubleBands = [];
      (d.patterns || []).forEach((p) => {
        const bottom = p.continuation_down || p.kind === 'double_bottom' || p.kind === 'diamond_bottom' || p.kind === 'inverse_head_and_shoulders' ||
          p.kind === 'descending_triangle' || p.kind === 'rising_wedge';
        const neutral = p.kind === 'symmetrical_triangle' || p.kind === 'rectangle';
        const color = bottom ? c.down : (neutral ? c.accent : (p.kind === 'cup_handle' ? c.hit : c.up));
        const col = alpha(color, p.faded ? 0.4 : 0.9);
        const add = (s) => { if (s) patSeries.push(s); };
        if (p.boundaries) {
          p.boundaries.forEach((points) => {
            add(line(points, { color: col, lineWidth: 2, lastValueVisible: false, title: p.title }));
          });
          if (p.badge_t) {
            markers.push({ time: p.badge_t, position: bottom ? 'belowBar' : 'aboveBar', shape: 'square', color: col, size: 1, text: compact ? '' : p.badge, pat: true });
          }
          return;
        }
        const pts = [];
        if (p.first_t) pts.push({ time: p.first_t, value: p.first_y });
        if (p.mid_t && p.mid_t !== p.first_t && p.mid_t !== p.second_t) pts.push({ time: p.mid_t, value: p.mid_y });
        if (p.second_t) pts.push({ time: p.second_t, value: p.second_y });
        add(line(pts, { color: col, lineWidth: 1, lineStyle: LW.LineStyle.Dotted, lastValueVisible: false, title: p.title }));
        if (p.neck_t !== p.to_t) {
          add(line([{ time: p.neck_t, value: p.neck_y }, { time: p.to_t, value: p.neck_y }], { color: col, lineWidth: 2, title: p.title }));
        }
        if (p.stop_y != null) {
          add(line([{ time: p.handle_t || p.second_t, value: p.stop_y }, { time: p.to_t, value: p.stop_y }], {
            color: alpha(c.miss, p.faded ? 0.4 : 0.9), lineStyle: LW.LineStyle.LargeDashed, title: '손절 ' + p.stop,
          }, { name: '손절', color: alpha(c.miss, p.faded ? 0.4 : 0.9), pat: true }));
        }
        // A target with no value is not drawn, and its label never names a
        // missing price (a 1h crypto chart has no second target, hk 9126).
        // The price text is min_target / max_target (chart_patterns.go).
        [['1차 목표', p.min_y, p.min_target], ['2차 목표', p.max_y, p.max_target]].forEach(([name, y, ptxt]) => {
          if (y == null) return;
          add(line([{ time: p.second_t, value: y }, { time: p.to_t, value: y }], {
            color: alpha(c.hit, p.faded ? 0.4 : 0.9), lineStyle: LW.LineStyle.Dashed, title: ptxt == null || ptxt === '' ? name : name + ' ' + ptxt,
          }, { name, color: alpha(c.hit, p.faded ? 0.4 : 0.9), pat: true }));
        });
        const above = !bottom;
        const anchor = (t, up, text) => {
          if (t) markers.push({ time: t, position: up ? 'aboveBar' : 'belowBar', shape: 'circle', color: col, size: 1, text: compact ? '' : text, pat: true });
        };
        if (p.double_bands) obLayer.doubleBands.push(...p.double_bands);
        anchor(p.first_t, above, p.double_bands?.[0]?.label);
        anchor(p.second_t, above, p.double_bands?.[1]?.label);
        anchor(p.mid_t, !above);
        anchor(p.handle_t, false);
        if (p.badge_t) {
          markers.push({ time: p.badge_t, position: above ? 'aboveBar' : 'belowBar', shape: 'square', color: col, size: 1, text: compact ? '' : p.badge, pat: true });
        }
      });

      obLayer.drawnBoxes = [];
      obLayer.drawnPoints = [];
      (d.drawn || []).forEach((ln) => {
        if (ln.box) obLayer.drawnBoxes.push(ln.box);
        (ln.segs || []).forEach((g) => {
          if (g.t1 === g.t2) {
            // A horizontal line on a one-candle chart has no later slot for a
            // line series; a price line still spans the pane.
            const handle = candles.createPriceLine({
              price: g.y1, color: c.drawn, lineWidth: 2, lineStyle: LW.LineStyle.Solid,
              ...priceLineDisplay(g.label),
            });
            drawnPriceLines.push({ handle, title: g.label });
            return;
          }
          line([{ time: g.t1, value: g.y1 }, { time: g.t2, value: g.y2 }], { color: c.drawn, lineWidth: 2, title: g.label });
        });
        const anchors = (ln.anchors || []).filter((a) => {
          if (byTime.has(a.t)) return true;
          obLayer.drawnPoints.push(a);
          return false;
        });
        if (anchors.length) {
          line(anchors.sort((a, b) => a.t - b.t).map((a) => ({ time: a.t, value: a.y })), {
            color: c.drawn, lineVisible: false, pointMarkersVisible: true, pointMarkersRadius: 3, lastValueVisible: false,
          });
        }
      });

      (d.marks || []).forEach((m) => {
        const color = m.result === 'hit' ? c.hit : (m.result === 'miss' ? c.miss : c.muted);
        line([{ time: m.t1, value: m.level }, { time: m.t2, value: m.level }], {
          color, lineWidth: 2, lineStyle: m.blind ? LW.LineStyle.Dashed : LW.LineStyle.Solid, lastValueVisible: false,
        });
        markers.push({
          time: m.t, position: m.up ? 'belowBar' : 'aboveBar', shape: m.up ? 'arrowUp' : 'arrowDown', color, text: m.glyph || '',
        });
      });
      (d.practice_ladder || []).forEach((level) => {
        const price = Number(level.price);
        if (!Number.isFinite(price)) return;
        practiceLadderLines.push(addPriceLine({
          price, title: level.label, color: level.filled ? c.hit : c.muted, lineWidth: 1,
          lineStyle: level.filled ? LW.LineStyle.Solid : LW.LineStyle.Dashed,
        }, level.label));
      });
      drawHoldings();
      // Virtual positions (hk 8872): fills as markers, live levels as lines. The
      // server decided both; the browser only draws them.
      const pos = d.pos || { lines: [], marks: [] };
      (pos.lines || []).forEach((l) => {
        if (!(d.first_t < d.last_t)) return;
        const color = l.kind === 'stop' ? c.miss : (l.kind === 'target' ? c.hit : (l.kind === 'avg' ? c.accent : c.muted));
        const style = l.kind === 'stop' ? LW.LineStyle.LargeDashed : (l.kind === 'level' ? LW.LineStyle.Dashed : LW.LineStyle.Dotted);
        line([{ time: d.first_t, value: l.y }, { time: d.last_t, value: l.y }], { color, lineWidth: 2, lineStyle: style, title: l.label }, { name: l.label, color });
      });
      (pos.marks || []).forEach((m) => {
        markers.push({
          time: m.t, position: m.buy ? 'belowBar' : 'aboveBar', shape: m.buy ? 'arrowUp' : 'arrowDown',
          color: m.ambiguous || m.kind === 'stop' ? c.miss : c.accent, text: m.text,
        });
      });
      // False breakouts (hk 9145): the server marks confirmation bars only. No
      // label: many bars qualify and text would cover the chart.
      (d.fakeouts || []).forEach((f) => {
        markers.push({
          time: f.t, position: f.bull ? 'belowBar' : 'aboveBar', shape: f.bull ? 'arrowUp' : 'arrowDown',
          color: c.miss, size: 1, fakeout: true,
        });
      });
      liquiditySeries = [];
      (d.liquidity || []).forEach((level) => {
        const points = [{ time: level.from_t, value: level.y }];
        if (level.from_t < d.last_t) points.push({ time: d.last_t, value: level.y });
        const s = line(points, {
          color: alpha(level.high ? c.down : c.up, 0.34),
          lineStyle: level.equal ? LW.LineStyle.Dashed : LW.LineStyle.Dotted,
          lastValueVisible: false, visible: !liquidityToggle || liquidityToggle.checked,
          pointMarkersVisible: points.length === 1, pointMarkersRadius: 2,
        });
        if (s) liquiditySeries.push(s);
      });
      (d.sweeps || []).forEach((sweep) => {
        markers.push({
          time: sweep.t, position: sweep.bull ? 'belowBar' : 'aboveBar', shape: sweep.bull ? 'arrowUp' : 'arrowDown',
          color: c.accent, size: 1, liquidity: true,
        });
      });
      markers.sort((a, b) => a.time - b.time);
      allMarkers = markers;
      candles.setMarkers(markers);
      drawPriceDivergences();
      applyPat();
      applyPivots();
      applyChannel();
      drawMA();

      if (!rangeSet) {
        chart.timeScale().fitContent();
        rangeSet = true;
      }
      if (selected && !byTime.has(selected.time)) {
        selected = null;
        markSelection();
      }
      showLegend(null);
      drawPanes();
      readContext();
    }

    function applyFib() {
      const on = !fibToggle || fibToggle.checked;
      fibSeries.forEach((s) => setOverlayVisible(s, on));
    }
    if (fibToggle) fibToggle.addEventListener('change', applyFib);

    function applyPivots() {
      const on = !pivotToggle || pivotToggle.checked;
      pivotSeries.forEach((s) => setOverlayVisible(s, on));
      applyMarkers();
      showLegend(legendTime);
    }
    if (pivotToggle) pivotToggle.addEventListener('change', applyPivots);

    function applyChannel() {
      const on = !channelToggle || channelToggle.checked;
      channelSeries.forEach((s) => setOverlayVisible(s, on));
    }
    if (channelToggle) channelToggle.addEventListener('change', applyChannel);

    function applyPat() {
      const on = !patToggle || patToggle.checked;
      patSeries.forEach((s) => setOverlayVisible(s, on));
      obLayer.patOn = on;
      if (obLayer.request) obLayer.request();
      applyMarkers();
    }
    if (patToggle) patToggle.addEventListener('change', applyPat);

    // Each legend toggle hides only its own markers.
    function applyMarkers() {
      if (overlaysHidden()) {
        candles.setMarkers([]);
        return;
      }
      const pat = !patToggle || patToggle.checked;
      const fakeout = !fakeoutToggle || fakeoutToggle.checked;
      const liquidity = !liquidityToggle || liquidityToggle.checked;
      const pivots = !pivotToggle || pivotToggle.checked;
      const markers = allMarkers.filter((m) => (pat || !m.pat) && (fakeout || !m.fakeout) && (liquidity || !m.liquidity) && (pivots || !m.pivot));
      divergences().forEach((mark) => {
        const up = mark.kind === 'low';
        markers.push({
          time: mark.t, position: up ? 'belowBar' : 'aboveBar',
          shape: up ? 'arrowUp' : 'arrowDown', color: divergenceColor(mark),
          text: phoneWidth() ? '' : mark.label,
        });
      });
      if (topDownMark != null) {
        markers.push({ time: topDownMark, position: 'aboveBar', color: c.accent, shape: 'arrowDown', text: phoneWidth() ? '' : '신호' });
      }
      markers.sort((a, b) => a.time - b.time);
      candles.setMarkers(markers);
    }
    if (fakeoutToggle) fakeoutToggle.addEventListener('change', applyMarkers);
    if (liquidityToggle) liquidityToggle.addEventListener('change', () => {
      liquiditySeries.forEach((s) => setOverlayVisible(s, liquidityToggle.checked));
      applyMarkers();
    });

    function showLegend(t) {
      if (!legend) return;
      if (t == null && selected) t = selected.time;
      legendTime = t;
      const b = (t != null && byTime.get(t)) || data.bars.slice().reverse().find((x) => x.s !== 'unknown');
      if (!b) { legend.textContent = ''; return; }
      const extra = [];
      if (t != null && !overlaysHidden()) {
        if (!pivotToggle || pivotToggle.checked) {
          data.pivots.forEach((p) => { if ((p.in_window && p.t === t) || p.confirm_t === t) extra.push(p.label); });
        }
        (data.marks || []).forEach((m) => { if (m.t === t) extra.push(m.tip); });
        divergences().forEach((mark) => { if (mark.t === t) extra.push(mark.tip); });
      }
      legend.textContent = readout({
        bar: b, tf, market: data.market, decimals: data.decimals, extra, phone: phoneWidth(),
        price: !overlaysHidden() && selected && selected.time === t ? selected.price : null,
      });
    }

    // Phone only: the tapped bar keeps its column, its readout and a line at the
    // finger's price until another is chosen.
    function markSelection() {
      obLayer.selected = selected ? selected.time : null;
      if (overlaysHidden() || selected?.price == null) {
        if (selectedLine) candles.removePriceLine(selectedLine);
        selectedLine = null;
      } else if (selectedLine) {
        selectedLine.applyOptions({ price: selected.price });
      } else {
        selectedLine = candles.createPriceLine({
          price: selected.price, color: c.muted, lineWidth: 1, lineStyle: LW.LineStyle.Dotted, axisLabelVisible: false, title: '',
        });
      }
      obLayer.request?.();
    }

    function select(time, point) {
      if (!byTime.has(time)) return;
      const price = point ? candles.coordinateToPrice(point.y) : null;
      selected = { time, price: price > 0 ? price : null };
      markSelection();
      showLegend(time);
    }

    // One click and pointer listener pair serves every tap handler.
    const taps = [];
    function onTap(handler) {
      if (!taps.length) {
        subscribeTaps(holder, chart, (param) => taps.forEach((each) => each(param)),
          () => magnetToggle?.checked === false);
      }
      taps.push(handler);
    }

    chart.subscribeCrosshairMove((param) => {
      const phone = phoneWidth();
      // On a phone a crosshair that leaves keeps the last bar chosen.
      if (phone && param.time != null) select(param.time, param.point);
      if (paneToggle?.checked) linkCrosshair(chart, param.time);
      else if (!phone) showLegend(param.time);
    });

    let topDownMark = null;
    draw(data);
    const topDownForm = root.querySelector('.top-down-form');
    if (topDownForm?.dataset.stage === 'zone') {
      const field = (key) => topDownForm.elements.namedItem('td_zone_' + key);
      const start = field('start_t'), end = field('end_t');
      const first = field('start_p'), last = field('end_p');
      function drawZone() {
        obLayer.zone = null;
        if (start.value && end.value && +first.value > 0 && +last.value > 0) {
          obLayer.zone = {
            t: +start.value, to_t: +end.value, bull: true, ladder: [],
            top_y: Math.max(+first.value, +last.value), bottom_y: Math.min(+first.value, +last.value),
          };
        }
        obLayer.request?.();
      }
      topDownForm.addEventListener('input', drawZone);
      onTap(({ point, time }) => {
        const price = topDownPrice(point, time);
        if (!price || (!end.value && +start.value === time)) return;
        if (!start.value || end.value) {
          start.value = String(time);
          first.value = price;
          end.value = last.value = '';
        } else if (time < +start.value) {
          end.value = start.value;
          last.value = first.value;
          start.value = String(time);
          first.value = price;
        } else {
          end.value = String(time);
          last.value = price;
        }
        drawZone();
      });
      drawZone();
    }
    if (topDownForm?.dataset.stage === 'trigger') {
      const mark = topDownForm.elements.namedItem('td_trigger_mark');
      const trigger = Number(mark.value);
      const prices = [...topDownForm.querySelectorAll('[data-plan-price]')];
      const lineColors = [c.accent, c.miss, c.hit, c.hit];
      const lineLabels = ['진입', '손절', '1차 목표', '2차 목표'];
      const evidence = [...topDownForm.querySelectorAll('[name="td_evidence"]')];
      const count = topDownForm.querySelector('.top-down-evidence-count');
      const preview = topDownForm.querySelector('.top-down-risk');
      let activePrice, timer, pending;
      let lines = [];
      prices.forEach((input) => input.addEventListener('focus', () => { activePrice = input; }));
      function drawTrigger() {
        topDownMark = mark.checked ? trigger : null;
        applyMarkers();
      }
      function drawPlan() {
        lines.forEach(removePriceLine);
        lines = prices.flatMap((input, index) => {
          const price = Number(input.value);
          if (!Number.isFinite(price) || price <= 0) return [];
          return [addPriceLine({
            price, color: lineColors[index], title: lineLabels[index],
            lineWidth: 1, lineStyle: 2, axisLabelVisible: true,
          }, lineLabels[index])];
        });
      }
      function previewPlan() {
        drawPlan();
        clearTimeout(timer);
        pending?.abort();
        preview.replaceChildren();
        timer = setTimeout(async () => {
          const request = new AbortController();
          pending = request;
          const body = new URLSearchParams();
          body.set('market', root.dataset.market);
          for (const field of ['kind', 'td_direction', ...prices.map((input) => input.name)]) {
            body.set(field, topDownForm.elements.namedItem(field).value);
          }
          try {
            const response = await fetch('/symbol/chart/risk-reward', { method: 'POST', body, signal: request.signal });
            if (!response.ok) throw new Error();
            const html = await response.text();
            if (!request.signal.aborted && root.isConnected) preview.innerHTML = html;
          } catch (_) {
            if (!request.signal.aborted && root.isConnected) preview.textContent = '손익비를 계산하지 못했습니다.';
          }
        }, 180);
      }
      topDownForm.addEventListener('input', (event) => {
        if (event.target === mark) {
          activePrice = null;
          drawTrigger();
        } else if (evidence.includes(event.target)) {
          count.textContent = String(evidence.filter((item) => item.checked).length);
        } else if (prices.includes(event.target) || event.target.name === 'td_direction') {
          previewPlan();
        }
      });
      onTap(({ point, time }) => {
        if (!mark.checked && time === trigger) {
          mark.checked = true;
          drawTrigger();
          return;
        }
        if (!activePrice) return;
        const price = topDownPrice(point, time);
        if (!price) return;
        activePrice.value = price;
        activePrice = prices[prices.indexOf(activePrice) + 1];
        previewPlan();
      });
      drawTrigger();
      drawPlan();
    } else if (root.dataset.topDownTrigger) {
      topDownMark = Number(root.dataset.topDownTrigger);
      applyMarkers();
    }

    function topDownPrice(point, time) {
      const bar = byTime.get(time);
      if (!point || !bar || bar.s === 'unknown' || bar.s === 'partial') return '';
      const price = candles.coordinateToPrice(point.y);
      return price > 0 ? price.toFixed(Math.min(Math.max(data.decimals, 0), 12)) : '';
    }

    // Drawing (hk 8843): click to place the anchors of the chosen kind, then the
    // form posts them. The browser only collects points; the server validates,
    // stamps and judges them.
    const form = root.querySelector('.chart-draw');
    if (form) initDraw(form);
    if (hideToggle) {
      const retireForms = root.querySelectorAll('.chart-drawn form');
      const syncControls = () => {
        const hidden = overlaysHidden();
        for (const box of overlayControls) box.disabled = hidden;
        for (const retire of retireForms) retire.querySelector('button').disabled = hidden;
      };
      for (const retire of retireForms) retire.addEventListener('submit', (event) => {
        if (overlaysHidden()) event.preventDefault();
      });
      hideToggle.addEventListener('change', () => {
        syncControls();
        applyOverlayVisibility();
        drawPriceDivergences();
        drawMA();
      });
      syncControls();
    }

    const practiceForm = root.querySelector('.chart-practice-form');
    if (practiceForm) {
      const kind = practiceForm.elements.namedItem('kind');
      const hint = practiceForm.querySelector('.chart-practice-hint');
      const clear = practiceForm.querySelector('.chart-practice-clear');
      const submit = practiceForm.querySelector('.chart-practice-submit');
      const preview = practiceForm.querySelector('.chart-practice-preview');
      const direction = practiceForm.elements.namedItem('direction');
      const directionGroup = practiceForm.querySelector('.chart-practice-direction');
      const fields = (prefix, names) => names.map(
        (name) => practiceForm.elements.namedItem(prefix + '_' + name + '_t'));
      const cup = {
        inputs: fields('cup', ['left', 'bottom', 'right', 'handle']),
        labels: ['왼쪽 림 고점', '컵 바닥 저점', '오른쪽 림 고점', '핸들 저점'],
      };
      const diamond = {
        inputs: fields('diamond', ['start', 'high', 'low', 'lower_high', 'higher_low']),
        labels: ['시작', '최고점', '최저점', '수렴 고점', '수렴 저점'],
      };
      const doubleFields = fields('double', ['first', 'neck', 'second']);
      const doubleBottom = { inputs: doubleFields, labels: ['왼쪽 저점', '넥라인 고점', '오른쪽 저점'] };
      const doubleTop = { inputs: doubleFields, labels: ['왼쪽 고점', '넥라인 저점', '오른쪽 고점'] };
      const doubleGroup = practiceForm.querySelector('.chart-practice-double');
      const ladderTarget = practiceForm.elements.namedItem('ladder_target2');
      const ladderTargetGroup = practiceForm.querySelector('.chart-practice-ladder-target');
      const rrGroup = practiceForm.querySelector('.chart-practice-rr');
      const selection = () => ({ cup_handle: cup, diamond, double_bottom: doubleBottom, double_top: doubleTop })[kind.value];
      const firstEmpty = (plan) => plan.inputs.findIndex((input) => !input.value);
      const previewLines = Array.from(preview?.querySelectorAll('[data-practice-line]') || [], ({ dataset }) =>
        line([
          { time: Number(dataset.fromTime), value: Number(dataset.from) },
          { time: Number(dataset.toTime), value: Number(dataset.to) },
        ], { color: c.drawn, lineWidth: 2, lastValueVisible: false })
      ).filter(Boolean);
      function updatePracticeForm() {
        const plan = selection();
        const next = plan ? firstEmpty(plan) : -1;
        const isDouble = plan === doubleBottom || plan === doubleTop;
        const confirmed = Boolean(plan && submit.value);
        directionGroup.hidden = direction.disabled = plan === cup || isDouble;
        doubleGroup.hidden = !isDouble;
        rrGroup.hidden = isDouble;
        ladderTargetGroup.hidden = ladderTarget.disabled = kind.value !== 'order_block' && kind.value !== 'fvg';
        for (const input of rrGroup.querySelectorAll('input')) input.disabled = isDouble;
        for (const select of doubleGroup.querySelectorAll('select')) select.disabled = !isDouble;
        direction.options[0].textContent = plan === diamond ? '롱' : '상승';
        direction.options[1].textContent = plan === diamond ? '숏' : '하락';
        for (const group of practiceForm.querySelectorAll('.chart-practice-box')) {
          group.hidden = Boolean(plan);
          for (const input of group.querySelectorAll('input')) input.disabled = Boolean(plan);
        }
        clear.hidden = !plan;
        submit.name = plan === diamond ? 'diamond_confirm' : 'cup_confirm';
        submit.disabled = next >= 0;
        submit.textContent = plan && !isDouble && !confirmed ? '수준 미리보기' : '기록 저장';
        if (preview) preview.hidden = !confirmed;
        for (const series of previewLines) setOverlayVisible(series, confirmed);
        hint.textContent = !plan ? '차트의 박스를 클릭하면 가격을 가져옵니다.'
          : next < 0 ? plan.labels.join(' → ') + ' 선택 완료'
          : plan.labels[next] + ' 봉을 선택하세요.';
      }
      function resetPracticeAnchors() {
        for (const input of [...cup.inputs, ...diamond.inputs, ...doubleFields]) input.value = '';
        submit.value = '';
        updatePracticeForm();
      }
      direction.addEventListener('change', () => {
        if (selection() !== diamond) return;
        submit.value = '';
        updatePracticeForm();
      });
      kind.addEventListener('change', resetPracticeAnchors);
      clear.addEventListener('click', resetPracticeAnchors);
      updatePracticeForm();

      onTap(({ point, time }) => {
        if (overlaysHidden() || !point || time == null) return;
        // While a practice line kind is chosen, taps belong to the line form.
        if (root.querySelector?.('.chart-draw input[name="kind"]:checked')) return;
        const plan = selection();
        if (plan) {
          const next = firstEmpty(plan);
          if (next < 0) return;
          const times = plan.inputs.map((input) => Number(input.value));
          if (plan !== diamond && next > 0 && time <= times[next - 1]) return;
          if (plan === diamond && next > 0 && time <= (next < 3 ? times[0] : Math.max(times[1], times[2]))) return;
          const bar = byTime.get(time);
          if (!bar || bar.s === 'unknown' || bar.s === 'partial') return;
          plan.inputs[next].value = String(time);
          updatePracticeForm();
          return;
        }
        const price = candles.coordinateToPrice(point.y);
        if (price == null) return;
        const hit = (b) => b.practice && time >= b.t && time <= b.to_t &&
          price >= b.bottom_y && price <= b.top_y;
        const block = obToggle?.checked !== false && (data.ob || []).findLast(hit);
        const gap = !block && fvgToggle?.checked !== false && (data.fvg || []).findLast(hit);
        const box = block || gap;
        if (!box) return;
        kind.value = gap ? 'fvg' : 'order_block';
        ladderTarget.value = '';
        updatePracticeForm();
        practiceForm.elements.namedItem('direction').value = box.bull ? 'bull' : 'bear';
        for (const [name, value] of Object.entries(box.practice)) {
          practiceForm.elements.namedItem(name).value = value;
        }
      });
    }

    function initDraw(f) {
      const NEED = { horizontal: 1, trend: 2, channel: 3, box: 2 };
      const hint = f.querySelector('.chart-draw-hint');
      const save = f.querySelector('.chart-draw-save');
      const cancel = f.querySelector('.chart-draw-cancel');
      const kinds = f.querySelectorAll('input[name="kind"]');
      const fieldset = f.querySelector('fieldset');
      const draft = [];
      let pts = [];
      let kind = '';
      f.hidden = false;

      function line2(a, b, end) {
        // The segment through a and b, extended to the right edge like saved lines.
        const slope = (b.y - a.y) / (b.t - a.t);
        return [{ time: a.t, value: a.y }, { time: end, value: b.y + slope * (end - b.t) }];
      }

      function preview() {
        draft.splice(0).forEach((s) => chart.removeSeries(s));
        obLayer.draftPoints = [];
        obLayer.draftBox = null;
        obLayer.request?.();
        if (overlaysHidden()) return;
        const add = (points, opts) => {
          const s = chart.addLineSeries(Object.assign({
            color: c.drawn, lineWidth: 2, lineStyle: LW.LineStyle.Dashed, lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
          }, opts));
          s.setData(points);
          draft.push(s);
        };
        const P = pts.map((p) => ({ t: p.t, y: +p.p }));
        const onBar = P.filter((p) => byTime.has(p.t));
        obLayer.draftPoints = P.filter((p) => !byTime.has(p.t));
        if (onBar.length) add(onBar.sort((a, b) => a.t - b.t).map((a) => ({ time: a.t, value: a.y })), { lineVisible: false, pointMarkersVisible: true, pointMarkersRadius: 4 });
        if (kind === 'horizontal' && P.length === 1 && data.first_t < data.last_t) add([{ time: data.first_t, value: P[0].y }, { time: data.last_t, value: P[0].y }]);
        if (kind === 'box' && P.length === 2) {
          const S = P.slice().sort((a, b) => a.t - b.t);
          const top = Math.max(S[0].y, S[1].y), bottom = Math.min(S[0].y, S[1].y);
          if (obLayer.draftPoints.length) {
            obLayer.draftBox = { t1: S[0].t, t2: S[1].t, top, bottom };
          } else {
            add([{ time: S[0].t, value: top }, { time: S[1].t, value: top }]);
            add([{ time: S[0].t, value: bottom }, { time: S[1].t, value: bottom }]);
          }
        }
        if (kind !== 'horizontal' && kind !== 'box' && P.length >= 2) add(line2(P[0], P[1], data.last_t));
        if (kind === 'channel' && P.length === 3) {
          const base = line2(P[0], P[1], data.last_t);
          const slope = (base[1].value - base[0].value) / (base[1].time - base[0].time);
          add([{ time: P[2].t, value: P[2].y }, { time: data.last_t, value: P[2].y + slope * (data.last_t - P[2].t) }]);
        }
      }

      function fields() {
        ['1', '2', '3'].forEach((i) => {
          const p = pts[+i - 1];
          f.elements['t' + i].value = p ? String(p.t) : '';
          f.elements['p' + i].value = p ? p.p : '';
        });
        const need = NEED[kind] || 0;
        if (hideToggle) fieldset.disabled = overlaysHidden();
        save.disabled = overlaysHidden() || !need || pts.length !== need;
        holder.classList.toggle('drawing', !overlaysHidden() && need > 0 && pts.length < need);
        if (!need) hint.textContent = '종류를 고른 뒤 차트를 클릭해 점을 찍습니다';
        else if (pts.length < need) hint.textContent = (pts.length + 1) + '번째 점을 차트에서 클릭하세요 (' + pts.length + '/' + need + ')';
        else hint.textContent = '점을 모두 찍었습니다. 이름을 적고 저장하세요 (점을 바꾸려면 취소)';
        preview();
      }

      function reset() {
        pts = [];
        kind = '';
        kinds.forEach((k) => { k.checked = false; });
        fields();
      }

      kinds.forEach((k) => k.addEventListener('change', () => {
        kind = k.checked ? k.value : kind;
        pts = [];
        fields();
      }));
      cancel.addEventListener('click', reset);
      hideToggle?.addEventListener('change', fields);

      function practicePoint(x, index, price) {
        const bar = data.bars[index];
        if (magnetToggle.checked) {
          if (bar.s === 'unknown') return null;
          const levels = [bar.o, bar.h, bar.l, bar.c].filter((level) => Number.isFinite(+level) && +level > 0);
          if (!levels.length) return null;
          const nearest = levels.reduce((a, b) => Math.abs(b - price) < Math.abs(a - price) ? b : a);
          return { t: bar.t, p: String(nearest) };
        }
        const scale = chart.timeScale();
        const first = scale.timeToCoordinate(data.bars[0].t);
        const last = scale.timeToCoordinate(data.bars.at(-1).t);
        const tolerance = scale.options().barSpacing / 4;
        if (x < first - tolerance || x > last + tolerance) {
          hint.textContent = '첫 봉과 마지막 봉 사이를 눌러 주세요';
          return null;
        }
        const centre = scale.timeToCoordinate(bar.t);
        const neighbour = data.bars[index + Math.sign(x - centre)];
        const edge = neighbour && scale.timeToCoordinate(neighbour.t);
        let time = bar.t;
        if (centre != null && edge != null && edge !== centre) {
          const fraction = Math.min(1, Math.max(0, (x - centre) / (edge - centre)));
          time = Math.round(bar.t + fraction * (neighbour.t - bar.t));
        }
        return { t: time, p: price.toFixed(Math.min(Math.max(data.decimals, 8), 12)) };
      }

      onTap((param) => {
        const need = NEED[kind] || 0;
        if (overlaysHidden() || !need || pts.length >= need || !param.point) return;
        const logical = chart.timeScale().coordinateToLogical(param.point.x);
        const price = candles.coordinateToPrice(param.point.y);
        if (logical == null || price == null || !(price > 0)) return;
        const index = Math.min(Math.max(Math.round(logical), 0), data.bars.length - 1);
        const p = magnetToggle ? practicePoint(param.point.x, index, price)
          : { t: data.bars[index].t, p: price.toFixed(Math.min(Math.max(data.decimals, 0), 8)) };
        if (!p || !(+p.p > 0)) return;
        if (need >= 2 && pts.length === 1 && p.t === pts[0].t) { hint.textContent = '두 번째 점은 첫 점과 다른 시각에 찍어 주세요'; return; }
        if (kind === 'box' && pts.length === 1 && +p.p === +pts[0].p) { hint.textContent = '두 번째 점은 첫 점과 다른 가격에 찍어 주세요'; return; }
        pts.push(p);
        // The first two points are the base line, in time order.
        if (need >= 2 && pts.length === 2 && pts[1].t < pts[0].t) pts.reverse();
        fields();
      });

      f.addEventListener('submit', (e) => {
        if (save.disabled) e.preventDefault();
      });
      fields();
    }

    onTap(({ point, time }) => {
      if (phoneWidth()) select(time, point);
    });

    // A rotation or a resized window crosses the phone width.
    function relayout() {
      if (!root.isConnected) { stop(); return; }
      const phone = phoneWidth();
      if (!phone && selected) {
        selected = null;
        markSelection();
      }
      placeReadout();
      for (const each of [chart, ...Array.from(paneCharts.values(), (p) => p.chart).filter(Boolean), ...(rsiPane?.chart ? [rsiPane.chart] : [])]) {
        each.applyOptions({
          rightPriceScale: { minimumWidth: axisWidth() },
          ...interaction(phone, zoomToggle?.checked),
          ...(each === chart ? { crosshair: crosshair(phone) } : {}),
        });
      }
      overlayOptions.forEach((options, series) => series.applyOptions(named(options)));
      maSeries.forEach((item) => item.series.applyOptions({ title: phone ? '' : item.label }));
      rsiPane?.series.forEach((series, i) => series.applyOptions({ title: phone ? '' : rsiPane.titles[i] || '' }));
      priceLines.forEach(({ options }, handle) => handle.applyOptions(priceLineDisplay(options.title)));
      drawnPriceLines.forEach(({ handle, title }) => handle.applyOptions(priceLineDisplay(title)));
      obLayer.request?.();
      applyMarkers();
      showLegend(null);
    }
    const media = window.matchMedia?.(PHONE);
    media?.addEventListener?.('change', relayout);
    zoomToggle?.addEventListener('change', relayout);

    let timer;
    let stopped = false;
    let pollRequest = null;
    let loadingHoldings = false;
    const holdingsStatus = root.querySelector('.chart-holdings-status');
    function abortPoll() {
      pollRequest?.abort();
      pollRequest = null;
    }
    function stop() {
      if (stopped) return;
      stopped = true;
      clearInterval(timer);
      document.removeEventListener?.('visibilitychange', onVisibility);
      media?.removeEventListener?.('change', relayout);
      sizeObserver?.disconnect();
      abortPoll();
      pauseContext();
      paneCharts.forEach((p) => p.chart?.remove());
      rsiPane?.chart.remove();
      rsiPane = null;
      chart.remove();
    }

    async function refreshHoldings() {
      if (!root.dataset.holdingsUrl || document.hidden || loadingHoldings) return;
      loadingHoldings = true;
      let next;
      try {
        const res = await fetch(root.dataset.holdingsUrl, { headers: { Accept: 'application/json' }, cache: 'no-store' });
        if (res.ok) next = await res.json();
      } catch (e) { /* an unavailable read clears the overlay */ } finally {
        loadingHoldings = false;
      }
      if (!stopped && root.isConnected) {
        holdings = Array.isArray(next?.lines) ? next.lines : [];
        if (holdingsStatus) {
          holdingsStatus.textContent = next?.message || '보유 내역을 조회할 수 없습니다.';
        }
        drawHoldings();
      }
    }

    async function tick() {
      if (!root.isConnected) { stop(); return; }
      if (document.hidden) return;
      refreshHoldings();
      if (pollRequest) return;
      const request = new AbortController();
      pollRequest = request;
      try {
        const res = await fetch(root.dataset.dataUrl, {
          headers: { Accept: 'application/json' }, cache: 'no-store', signal: request.signal,
        });
        if (pollRequest !== request || !res.ok) return;
        const poll = await res.json();
        if (pollRequest !== request || !poll.data) return;
        draw(poll.data);
        if (status && poll.status_html) {
          // The poll redraws the status panel; keep open each list the operator opened.
          const opened = ['details.chart-more', 'details.chart-fakeout-more']
            .filter((list) => status.querySelector(list)?.open);
          status.innerHTML = poll.status_html;
          if (fvgWidth) applyOb();
          opened.forEach((list) => {
            const details = status.querySelector(list);
            if (details) details.open = true;
          });
        }
        if (typeof poll.scores_html === 'string') {
          const scores = root.querySelector('.chart-prediction-scores-slot');
          if (scores) scores.innerHTML = poll.scores_html;
        }
        // Only the live part of each position is swapped; its forms are left alone.
        Object.keys(poll.positions || {}).forEach((id) => {
          const el = root.querySelector('[data-pos-live="' + id + '"]');
          if (el) el.innerHTML = poll.positions[id];
        });
        const read = root.querySelector('.chart-read-at');
        if (read && poll.read_at) read.textContent = poll.read_at;
      } catch (e) { /* keep the last drawing; the next poll retries */ } finally {
        if (pollRequest === request) pollRequest = null;
      }
    }

    // A hidden page reads nothing; on return it refreshes once and the 30 s
    // count starts again.
    function onVisibility() {
      if (!root.isConnected) { stop(); return; }
      clearInterval(timer);
      if (document.hidden) {
        abortPoll();
        pauseContext();
        return;
      }
      timer = setInterval(tick, POLL_MS);
      resumeContext();
      tick();
    }

    if (!root.dataset.dataUrl) return;
    refreshHoldings();
    timer = setInterval(tick, POLL_MS);
    document.addEventListener('visibilitychange', onVisibility);
  }

  document.addEventListener('keydown', (event) => {
    if (event.key !== 'ArrowRight' || event.defaultPrevented || event.altKey || event.ctrlKey ||
        event.metaKey || event.shiftKey || event.target.closest?.('input, select, textarea, [contenteditable]')) return;
    const next = document.querySelector('.chart-practice-next');
    if (next) {
      event.preventDefault();
      next.click();
    }
  });

  function scan() { document.querySelectorAll('.chart[data-data-url], .chart[data-practice], .chart:has(.chart-rr-form)').forEach(init); }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
  document.addEventListener('htmx:afterSettle', scan);
})();
