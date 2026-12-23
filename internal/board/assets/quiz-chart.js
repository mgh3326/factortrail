// Draws the chart of one quiz question (hk 9317) with TradingView Lightweight
// Charts (vendored, Apache-2.0). The server decides what there is to draw:
// before the reveal the seed holds bars and public focus; after it, also the cutoff, the
// numbered spots of the evidence anchors and the plan boxes. The what-if
// panels (quiz-whatif.js) draw their own box in place of an item's.
(() => {
  'use strict';
  const KST = 9 * 3600;
  const VISIBLE_BARS = 120; // shown at first; older bars are a swipe away
  const TEXT = '12px sans-serif'; // no chart text is smaller
  const BADGE = 9; // radius of a spot's number
  const DIM = 0.18;
  const LABEL_ROW = 15; // between two rows of evidence labels
  const LABEL_MIN = 60; // the least a long label is squeezed to
  const CONTEXT = 10; // bars kept beside an item's evidence without a focus range
  const PLAN_MARGIN = 12; // slots kept right of a plan's start, so its box shows
  const pad = (n) => String(n).padStart(2, '0');

  function kst(t, tf) {
    const d = new Date((t + KST) * 1000);
    const md = pad(d.getUTCMonth() + 1) + '-' + pad(d.getUTCDate());
    if (tf === '1d') return d.getUTCFullYear() + '-' + md;
    return md + ' ' + pad(d.getUTCHours()) + ':' + pad(d.getUTCMinutes());
  }

  const group = (s) => s.replace(/^(-?\d+)/, (n) => n.replace(/\B(?=(\d{3})+(?!\d))/g, ','));

  function alpha(hex, a) {
    const m = /^#([0-9a-f]{6})$/i.exec(hex);
    if (!m) return hex;
    const n = parseInt(m[1], 16);
    return 'rgba(' + (n >> 16) + ',' + ((n >> 8) & 255) + ',' + (n & 255) + ',' + a + ')';
  }

  // barAt is the stored bar nearest to x, or null when none is close.
  function barAt(bars, view, x) {
    let best = null;
    let near = Math.max(view.half * 2, 12);
    for (const bar of bars) {
      const at = bar.s === 'ok' ? view.x(bar.t) : null;
      if (at != null && Math.abs(at - x) <= near) { best = bar; near = Math.abs(at - x); }
    }
    return best;
  }

  // shapesOf places every spot on the screen. view gives the chart's
  // coordinates: x(t) and y(price) in pane pixels (null when unknown), the
  // pane's width and height and half a bar's width.
  function shapesOf(spots, bars, view) {
    const byTime = new Map(bars.map((b) => [b.t, b]));
    const badges = [];
    const shapes = [];
    for (const spot of spots) {
      let x = view.x(spot.t);
      // A zone or line that starts before the first bar spans the whole chart.
      if (x == null && spot.shape !== 'bar' && bars.length && spot.t < bars[0].t) x = 0;
      if (x == null) continue;
      const price = spot.price ? view.y(Number(spot.price)) : null;
      const shape = { n: spot.n, item: spot.item, shape: spot.shape, kind: spot.kind || '', x, left: x - view.half, right: view.width };
      let badge;
      if (spot.shape === 'zone') {
        const high = view.y(Number(spot.high));
        if (price == null || high == null) continue;
        shape.top = Math.min(price, high);
        shape.bottom = Math.max(price, high);
        badge = { x: shape.left + BADGE, y: (shape.top + shape.bottom) / 2 };
      } else if (spot.shape === 'line') {
        if (price == null) continue;
        shape.y = price;
        badge = { x: shape.left + BADGE, y: price };
      } else {
        const bar = byTime.get(spot.t);
        const high = bar && bar.h ? view.y(Number(bar.h)) : null;
        const low = bar && bar.l ? view.y(Number(bar.l)) : null;
        // The mark sits past the wick the anchor's price is nearer to.
        shape.above = price != null && high != null && low != null && price - high < low - price;
        const tip = shape.above ? high : low;
        shape.y = tip != null ? tip + (shape.above ? -8 : 8) : (price ?? view.height - 24);
        shape.price = price;
        badge = { x, y: shape.y + (shape.above ? -14 : 14) };
      }
      if (badge.x < -BADGE && spot.shape === 'bar') badge = null; // panned away
      if (badge) {
        badge.x = Math.min(Math.max(badge.x, BADGE + 1), view.width - BADGE - 1);
        badge.y = Math.min(Math.max(badge.y, BADGE + 1), view.height - BADGE - 1);
        // Numbers that would cover each other move to the right.
        while (badges.some((o) => Math.hypot(o.x - badge.x, o.y - badge.y) < 2 * BADGE)) badge.x += 2 * BADGE + 1;
        badges.push(badge);
      }
      shape.badge = badge;
      shapes.push(shape);
    }
    return shapes;
  }

  // spotAt is the number of the spot at (x, y), or null. A number wins over a
  // bar mark, a bar mark over a line and a line over a zone.
  function spotAt(shapes, x, y) {
    let best = null;
    let near = 16;
    for (const s of shapes) {
      if (!s.badge) continue;
      const d = Math.hypot(s.badge.x - x, s.badge.y - y);
      if (d <= near) { best = s.n; near = d; }
    }
    if (best != null) return best;
    const bar = shapes.find((s) => s.shape === 'bar' && Math.abs(s.x - x) <= 12 &&
      (Math.abs(s.y - y) <= 14 || (s.price != null && Math.abs(s.price - y) <= 12)));
    if (bar) return bar.n;
    const line = shapes.filter((s) => s.shape === 'line' && x >= s.left - 10 && Math.abs(s.y - y) <= 10)
      .sort((a, b) => Math.abs(a.y - y) - Math.abs(b.y - y))[0];
    if (line) return line.n;
    const zone = shapes.filter((s) => s.shape === 'zone' && x >= s.left && y >= s.top - 4 && y <= s.bottom + 4)
      .sort((a, b) => (a.bottom - a.top) - (b.bottom - b.top))[0];
    return zone ? zone.n : null;
  }

  function spotColor(shape, c) {
    return { stop: c.miss, target: c.hit, level: c.drawn, bar: c.drawn, wick: c.drawn, '': c.drawn }[shape.kind] || c.accent;
  }

  // paintPlans draws each plan's position: red from the entry to the stop,
  // green to the first target and a lighter green on to the second.
  function paintPlans(ctx, plans, selectedItem, view, c) {
    for (const plan of plans) {
      let x = view.x(plan.from_t);
      if (x == null) x = view.half;
      const left = x - view.half;
      const [entry, stop, tp1, tp2] = ['entry', 'stop', 'tp1', 'tp2'].map((k) => (plan[k] ? view.y(Number(plan[k])) : null));
      if (entry == null || stop == null || tp1 == null || view.width <= left) continue;
      ctx.save();
      ctx.globalAlpha = selectedItem == null || selectedItem === plan.item ? 1 : DIM;
      const box = (a, b, color, strength) => {
        ctx.fillStyle = alpha(color, strength);
        ctx.fillRect(left, Math.min(a, b), view.width - left, Math.abs(b - a));
      };
      box(entry, stop, c.up, 0.24);
      box(entry, tp1, c.hit, 0.24);
      if (tp2 != null) box(tp1, tp2, c.hit, 0.11);
      ctx.strokeStyle = c.muted;
      ctx.lineWidth = 1;
      ctx.beginPath();
      ctx.moveTo(left, entry);
      ctx.lineTo(view.width, entry);
      ctx.stroke();
      const name = plans.length > 1 ? '문항 ' + plan.item + ' · ' : '';
      ctx.font = TEXT;
      ctx.textAlign = 'right';
      ctx.textBaseline = 'middle';
      // The outline keeps a label readable over the bars.
      ctx.strokeStyle = c.panel;
      ctx.lineWidth = 3;
      ctx.lineJoin = 'round';
      const label = (text, y, color) => {
        ctx.strokeText(text, view.width - 4, y);
        ctx.fillStyle = color;
        ctx.fillText(text, view.width - 4, y);
      };
      label(name + '손절', (entry + stop) / 2, c.up);
      label(name + 'R ' + plan.r + ' · ' + plan.decision, (entry + tp1) / 2, c.hit);
      if (tp2 != null) label(name + '2차 목표', (tp1 + tp2) / 2, c.hit);
      ctx.restore();
    }
  }

  function paintSpot(ctx, s, chosen, c) {
    const color = spotColor(s, c);
    ctx.fillStyle = color;
    ctx.strokeStyle = color;
    ctx.lineWidth = chosen ? 3 : 1.5;
    if (s.shape === 'zone') {
      ctx.fillStyle = alpha(color, chosen ? 0.36 : 0.16);
      ctx.fillRect(s.left, s.top, s.right - s.left, Math.max(s.bottom - s.top, 1));
      ctx.strokeRect(s.left, s.top, s.right - s.left, Math.max(s.bottom - s.top, 1));
    } else if (s.shape === 'line') {
      ctx.beginPath();
      ctx.moveTo(s.left, s.y);
      ctx.lineTo(s.right, s.y);
      ctx.stroke();
    } else {
      // A triangle pointing at the bar.
      const d = s.above ? -1 : 1;
      const size = chosen ? 7 : 5;
      ctx.beginPath();
      ctx.moveTo(s.x, s.y - d * size);
      ctx.lineTo(s.x + size, s.y + d * size);
      ctx.lineTo(s.x - size, s.y + d * size);
      ctx.closePath();
      ctx.fill();
      if (s.price != null) {
        ctx.beginPath();
        ctx.arc(s.x, s.price, chosen ? 5 : 3.5, 0, 2 * Math.PI);
        ctx.fill();
      }
    }
  }

  // placeLabel finds room for a label beside its number, on its row or a near
  // one, that covers no number and no other label. It takes that room.
  function placeLabel(badge, wanted, pane, taken) {
    const sides = badge.x < pane.width / 2 ? [1, -1] : [-1, 1];
    for (const row of [0, 1, -1, 2, -2, 3, -3]) {
      for (const side of sides) {
        const x = badge.x + side * (BADGE + 4);
        const room = side > 0 ? pane.width - x - 4 : x - 4;
        if (room < Math.min(wanted, LABEL_MIN)) continue;
        const y = badge.y + row * LABEL_ROW;
        const width = Math.min(wanted, room);
        const box = { left: side > 0 ? x : x - width, right: side > 0 ? x + width : x, top: y - 7, bottom: y + 7 };
        if (box.top < 0 || box.bottom > pane.height) continue;
        if (taken.some((o) => box.left < o.right && o.left < box.right && box.top < o.bottom && o.top < box.bottom)) continue;
        taken.push(box);
        return { x, y, width: room, align: side > 0 ? 'left' : 'right', moved: row !== 0 };
      }
    }
    return null; // no room: the card under the chart still says it
  }

  // paintLabels writes the evidence labels, the chosen one's first to be placed.
  function paintLabels(ctx, shapes, selected, c, labels, pane) {
    const numbered = shapes.filter((s) => s.badge);
    const radius = (s) => (s.n === selected ? BADGE + 2 : BADGE);
    const taken = numbered.map((s) => ({
      left: s.badge.x - radius(s), right: s.badge.x + radius(s), top: s.badge.y - radius(s), bottom: s.badge.y + radius(s),
    }));
    for (const s of [...numbered].sort((a, b) => (b.n === selected) - (a.n === selected))) {
      const label = labels.get(s.n);
      if (!label) continue;
      ctx.save();
      ctx.font = 'bold ' + TEXT;
      const wanted = ctx.measureText?.(label)?.width || label.length * 12;
      const at = placeLabel(s.badge, wanted, pane, taken);
      if (at) {
        // A label off its number's row names the number.
        const text = at.moved ? s.n + '. ' + label : label;
        ctx.globalAlpha = selected == null || s.n === selected ? 1 : DIM;
        ctx.textAlign = at.align;
        ctx.textBaseline = 'middle';
        ctx.strokeStyle = c.panel;
        ctx.lineWidth = 3;
        ctx.fillStyle = c.ink;
        ctx.strokeText(text, at.x, at.y + 0.5, Math.max(1, at.width));
        ctx.fillText(text, at.x, at.y + 0.5, Math.max(1, at.width));
      }
      ctx.restore();
    }
  }

  // paintSpots draws the spots and their numbers; the chosen one is on top and
  // the others are dimmed.
  function paintSpots(ctx, shapes, selected, c, labels, pane) {
    const ordered = [...shapes].sort((a, b) => (a.n === selected) - (b.n === selected));
    for (const s of ordered) {
      ctx.save();
      ctx.globalAlpha = selected == null || s.n === selected ? 1 : DIM;
      paintSpot(ctx, s, s.n === selected, c);
      ctx.restore();
    }
    for (const s of ordered) {
      if (!s.badge) continue;
      ctx.save();
      ctx.globalAlpha = selected == null || s.n === selected ? 1 : DIM;
      ctx.fillStyle = spotColor(s, c);
      ctx.beginPath();
      ctx.arc(s.badge.x, s.badge.y, s.n === selected ? BADGE + 2 : BADGE, 0, 2 * Math.PI);
      ctx.fill();
      ctx.fillStyle = c.panel;
      ctx.font = 'bold ' + TEXT;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(String(s.n), s.badge.x, s.badge.y + 0.5);
      ctx.restore();
    }
    if (labels) paintLabels(ctx, ordered, selected, c, labels, pane);
  }

  // paintCutoff is the line between the bars the question showed and those after.
  function paintCutoff(ctx, at, view, c) {
    const x = view.x(at);
    if (x == null) return;
    const left = x - view.half;
    ctx.save();
    ctx.strokeStyle = c.ink;
    ctx.fillStyle = c.ink;
    ctx.lineWidth = 1.5;
    ctx.setLineDash([5, 4]);
    ctx.beginPath();
    ctx.moveTo(left, 0);
    ctx.lineTo(left, view.height);
    ctx.stroke();
    ctx.font = TEXT;
    ctx.textAlign = 'right';
    ctx.textBaseline = 'top';
    ctx.fillText('문제 시점', left - 4, 4);
    ctx.restore();
  }

  function paintFocus(ctx, focus, bars, view, c) {
    if (!focus) return;
    ctx.save();
    if (bars.length) {
      const left = view.x(bars[0].t) - view.half;
      const right = view.x(bars[bars.length - 1].t) + view.half;
      ctx.fillStyle = alpha(c.muted, 0.15);
      ctx.fillRect(left, 0, right - left, view.height);
    }
    ctx.strokeStyle = c.muted;
    ctx.fillStyle = c.ink;
    ctx.setLineDash([3, 4]);
    ctx.font = TEXT;
    ctx.textAlign = 'right';
    for (const price of focus.prices || []) {
      const y = view.y(Number(price));
      if (y == null) continue;
      ctx.beginPath();
      ctx.moveTo(0, y);
      ctx.lineTo(view.width, y);
      ctx.stroke();
      ctx.fillText('기준가 ' + group(price), view.width - 4, y - 4);
    }
    ctx.restore();
  }

  function init(root) {
    const LW = window.LightweightCharts;
    const holder = root.querySelector('.quiz-chart-canvas');
    const seed = root.querySelector('.quiz-chart-data');
    if (!LW || !holder || !seed) return;
    const data = JSON.parse(seed.textContent);
    const spots = data.spots || [];
    const plans = data.plans || [];
    const items = data.items || [];
    let selectedItem = null;
    let focus = null;
    let focusBars = [];
    const activeSpots = () => selectedItem == null ? spots : spots.filter((s) => s.item === selectedItem);
    const style = getComputedStyle(root);
    const css = (name, fallback) => style.getPropertyValue(name).trim() || fallback;
    const c = {
      up: css('--up', '#ef5350'), down: css('--down', '#2962ff'), muted: css('--muted', '#888888'),
      border: css('--border', '#444444'), panel: css('--panel', '#111111'), hit: css('--hit', '#26a69a'),
      miss: css('--miss', '#ff9800'), accent: css('--accent', '#9cb8ff'), drawn: css('--drawn', '#ffd24d'),
      ink: css('--ink', '#f0f4fa'),
    };
    const phone = Boolean(window.matchMedia && window.matchMedia('(max-width: 599.98px)').matches);
    // root.quizWhatIf maps an item to the box its what-if panel draws, or to
    // null while the panel's values make no position.
    const drawn = () => {
      const own = root.quizWhatIf || {};
      return [...plans.filter((p) => !(p.item in own)), ...Object.values(own).filter(Boolean)];
    };
    const pricesOf = (anchors, positions) => [...anchors.flatMap((s) => [s.price, s.high]),
      ...positions.flatMap((p) => [p.entry, p.stop, p.tp1, p.tp2])].filter(Boolean);
    const prices = [...pricesOf(spots, drawn()), ...items.flatMap((item) => item.focus?.prices || [])];
    // The digits the prices need; stored decimals may carry trailing zeros.
    const decimals = Math.min(8, Math.max(0, ...[...data.bars.flatMap((b) => [b.o, b.h, b.l, b.c]), ...prices]
      .map((s) => (s && s.includes('.') ? s.split('.')[1].replace(/0+$/, '').length : 0))));

    const chart = LW.createChart(holder, {
      width: holder.clientWidth, height: holder.clientHeight,
      layout: { background: { type: 'solid', color: c.panel }, textColor: c.muted, fontSize: phone ? 12 : 13, attributionLogo: false },
      grid: { vertLines: { color: alpha(c.border, 0.5) }, horzLines: { color: alpha(c.border, 0.5) } },
      rightPriceScale: { borderColor: c.border },
      timeScale: {
        borderColor: c.border, timeVisible: data.tf !== '1d', secondsVisible: false,
        tickMarkFormatter: (t) => kst(t, data.tf),
      },
      localization: { timeFormatter: (t) => kst(t, data.tf) + ' KST' },
      // On a phone a vertical swipe stays the page's; a pinch zooms the chart.
      ...(phone ? { handleScroll: { horzTouchDrag: true, vertTouchDrag: false } } : {}),
    });
    // Every spot and plan price stays on screen, reached by a bar or not.
    const autoscale = (original) => {
      const info = original();
      const positions = drawn().filter((p) => selectedItem == null || p.item === selectedItem);
      const values = [...pricesOf(activeSpots(), positions), ...(focus?.prices || [])].map(Number);
      if (info?.priceRange && values.length) {
        info.priceRange.minValue = Math.min(info.priceRange.minValue, ...values);
        info.priceRange.maxValue = Math.max(info.priceRange.maxValue, ...values);
      }
      return info;
    };
    const candles = chart.addCandlestickSeries({
      upColor: c.up, downColor: c.down, borderUpColor: c.up, borderDownColor: c.down, wickUpColor: c.up, wickDownColor: c.down,
      lastValueVisible: false, priceLineVisible: false,
      priceFormat: { type: 'custom', minMove: Math.pow(10, -decimals), formatter: (p) => group(p.toFixed(decimals)) },
      autoscaleInfoProvider: autoscale,
    });
    candles.setData(data.bars.map((b) => (b.s === 'ok' ? { time: b.t, open: +b.o, high: +b.h, low: +b.l, close: +b.c } : { time: b.t })));

    let selected = null;
    let redraw = () => {};
    const view = () => {
      const scale = chart.timeScale();
      return {
        x: (t) => scale.timeToCoordinate(t),
        y: (p) => candles.priceToCoordinate(p),
        width: scale.width(),
        height: holder.clientHeight - scale.height(),
        half: Math.max(scale.options().barSpacing, 2) / 2,
      };
    };
    const list = root.querySelector('.quiz-cards');
    const cards = Array.from(root.querySelectorAll('.quiz-card'));
    const labels = new Map(cards.map((card) => [
      Number(card.dataset.spot), card.querySelector('.quiz-card-label')?.textContent,
    ]));
    const layer = {
      zOrder: () => 'top',
      renderer: () => ({
        draw(target) {
          target.useMediaCoordinateSpace(({ context: ctx }) => {
            const at = view();
            const chosen = spots.find((s) => s.n === selected);
            paintFocus(ctx, focus, focusBars, at, c);
            const positions = drawn().filter((p) => selectedItem == null || p.item === selectedItem);
            paintPlans(ctx, positions, chosen ? chosen.item : null, at, c);
            if (data.cutoff_t) paintCutoff(ctx, data.cutoff_t, at, c);
            paintSpots(ctx, shapesOf(activeSpots(), data.bars, at), selected, c, selectedItem == null ? null : labels, at);
            // Before the reveal, the bars the answer sheet has picked.
            paintSpots(ctx, shapesOf(root.quizMarks || [], data.bars, at), null, c);
          });
        },
      }),
    };
    candles.attachPrimitive({
      attached(p) { redraw = p.requestUpdate; },
      detached() { redraw = () => {}; },
      updateAllViews() {},
      paneViews: () => [layer],
    });

    root.quizRedraw = () => {
      candles.applyOptions?.({ autoscaleInfoProvider: autoscale }); // rescale to the new prices
      redraw();
    };

    const buttons = Array.from(root.querySelectorAll('.quiz-focus-item'));
    function selectItem(seq) {
      selectedItem = seq;
      focus = items.find((item) => item.seq === seq)?.focus || null;
      focusBars = focus ? data.bars.filter((b) => b.t >= focus.first && b.t <= focus.last) : [];
      for (const button of buttons) button.setAttribute('aria-pressed', String(Number(button.dataset.item) === seq));
      if (seq == null) return;
      root.onQuizFocus?.(seq); // the answer sheet (quiz-answer.js) stops picking
      const slotsOf = (times) => times.map((t) => data.bars.findIndex((b) => b.t === t)).filter((i) => i >= 0);
      const starts = slotsOf(plans.filter((p) => p.item === seq).map((p) => p.from_t));
      const indices = [...slotsOf([...focusBars, ...activeSpots()].map((point) => point.t)), ...starts];
      let range = {from: -1, to: data.bars.length};
      if (indices.length) {
        const beside = focus ? 1 : CONTEXT;
        range = {
          from: Math.max(-1, Math.min(...indices) - beside),
          to: Math.max(Math.max(...indices) + beside, ...starts.map((i) => i + PLAN_MARGIN)),
        };
      }
      chart.timeScale().setVisibleLogicalRange(range);
    }
    for (const button of buttons) button.addEventListener('click', () => {
      selectItem(Number(button.dataset.item));
      selected = null;
      updateCards();
      root.quizRedraw();
    });
    function updateCards() {
      for (const card of cards) card.setAttribute('aria-pressed', String(Number(card.dataset.spot) === selected));
      list?.classList.toggle('has-selection', selected != null);
    }
    function toggle(n) {
      selected = selected === n ? null : n;
      const item = spots.find((spot) => spot.n === n)?.item;
      // Another item's card moves the focus, and the chart, to its evidence.
      if (selectedItem != null && item !== selectedItem) {
        selectItem(item);
        root.quizRedraw();
      }
      updateCards();
      redraw();
    }
    for (const card of cards) card.addEventListener('click', () => toggle(Number(card.dataset.spot)));

    // A press that does not move is a tap, with a mouse or a finger; a second
    // finger makes it a pinch.
    let press = null;
    holder.addEventListener('pointerdown', (e) => { press = e.isPrimary === false ? null : { x: e.clientX, y: e.clientY }; });
    holder.addEventListener('pointercancel', () => { press = null; });
    holder.addEventListener('pointerup', (e) => {
      const start = press;
      press = null;
      if (!start || Math.hypot(e.clientX - start.x, e.clientY - start.y) > 10) return;
      const rect = holder.getBoundingClientRect();
      const at = view();
      const x = e.clientX - rect.left;
      const y = e.clientY - rect.top;
      // While the answer sheet (quiz-answer.js) picks bars, a tap picks one.
      if (root.onQuizTap) {
        const bar = x <= at.width && y <= at.height ? barAt(data.bars, at, x) : null;
        if (bar) root.onQuizTap(bar);
        return;
      }
      const n = spotAt(shapesOf(activeSpots(), data.bars, at), x, y);
      if (n != null) toggle(n);
    });

    // The newest bars at first, back to the earliest spot when there is one.
    let from = data.bars.length - VISIBLE_BARS;
    for (const spot of spots) {
      const i = data.bars.findIndex((b) => b.t >= spot.t);
      if (i >= 0) from = Math.min(from, i - 10);
    }
    chart.timeScale().setVisibleLogicalRange({ from: Math.max(from, -1), to: data.bars.length + 2 });
    if (window.ResizeObserver) {
      new ResizeObserver(() => chart.resize(holder.clientWidth, holder.clientHeight)).observe(holder);
    }
  }

  window.quizChart = { shapesOf, spotAt };
  const scan = () => document.querySelectorAll('.quiz-spots').forEach(init);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
})();
