// Loads the question chart after the page, fills its missing bars, and draws
// the bars, live answer prices and evidence on it.
(() => {
  'use strict';
  const KST = 9 * 3600;
  const VISIBLE_BARS = 120; // shown at first; older bars are a swipe away
  const BADGE = 9; // radius of a spot's number
  const SELECTED_BADGE = BADGE + 2;
  const BADGE_SPACING = 2 * SELECTED_BADGE;
  const TRIANGLE = 7; // from the centre of a selected bar mark to its sides
  const DIM = 0.18;
  const LABEL_ROW = 15; // between two rows of labels
  const LABEL_MIN = 60; // the least a long label is squeezed to
  const COLUMN_GAP = 6; // between two columns of labels at a pane edge
  const CONTEXT = 10; // bars kept beside an item's evidence without a focus range
  const PLAN_MARGIN = 12; // slots kept right of a plan's start, so its box shows
  const FILL_STEP = 5000; // to the next fill after one that gained
  const BACKOFF = [10000, 20000, 40000, 60000]; // and after each one that did not
  const QUIET_ENDS = 2; // answers in a row with no gain and nothing to wait for
  const IDLE_ENDS = 10; // answers in a row with no gain
  const FAILED_ENDS = 5; // requests in a row without a usable answer
  const LOADING = '차트를 불러오는 중입니다.';
  const FILLING = '빠진 봉을 받아 오는 중입니다.';
  const FAILED = '차트를 불러오지 못했습니다.';
  const FILL_FAILED = '빠진 봉을 받지 못했습니다.';
  const STALE = '문제의 공개 상태가 바뀌었습니다. 화면을 새로 고치세요.';
  const CONFLICT = Symbol();
  const UNAVAILABLE = Symbol();
  const LAYERS_ASKING = '기준을 계산하는 중입니다.';
  // Why the layers answer draws nothing, by its reason.
  const LAYERS_LINES = {
    unsupported: '이 봉 간격이나 종목은 기준을 그리지 않습니다.',
    missing_bars: '빠진 봉이 있어 기준을 그리지 않았습니다.',
    unread: '기준을 읽지 못했습니다. 칩을 다시 누르면 새로 요청합니다.',
    no_bars: '기준을 계산할 봉이 없습니다.',
  };
  // The colour and dash of each layer's lines, in chip order.
  const LAYER_LOOKS = {
    structure: ['#4C5866', [4, 3]], neckline: ['#7B4BC4', [6, 3]], ob: ['#7B4BC4', [3, 2]], confirm: ['#8A5A00', [5, 3]],
  };
  const TAG = 14; // the height of a layer's tag
  const pad = (n) => String(n).padStart(2, '0');

  // Stored US daily opens carry the trading date in UTC. KRX uses Seoul.
  function barTime(t, data, zone = false) {
    const d = new Date((t + (data.market === 'us' ? 0 : KST)) * 1000);
    const md = pad(d.getUTCMonth() + 1) + '-' + pad(d.getUTCDate());
    const suffix = zone && !data.market ? ' KST' : '';
    if (data.tf === '1d') return d.getUTCFullYear() + '-' + md + suffix;
    return md + ' ' + pad(d.getUTCHours()) + ':' + pad(d.getUTCMinutes()) + suffix;
  }

  const group = (s) => String(s).replace(/^(-?\d+)/, (n) => n.replace(/\B(?=(\d{3})+(?!\d))/g, ','));

  const tagPrice = (price) => group(String(price).replace(/(\.\d*?[1-9])0+$|\.0+$/, '$1'));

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

  // A mark before the first slot stays at the left edge, a bar mark far enough
  // in to be whole. A zone or line starting there still spans the whole chart.
  const beforeChart = (spot, bars) => spot.t < bars[0]?.t;
  function spotX(spot, bars, view) {
    if (beforeChart(spot, bars)) return spot.shape === 'bar' ? Math.max(view.half, Math.min(TRIANGLE, view.width / 2)) : 0;
    return view.x(spot.t);
  }

  // placeNumber moves a number that would cover another: to the right, else to
  // the nearest free place on its left, else above or below, sides[0] first.
  // With its row and column full it takes the nearest free place in the pane,
  // or the one farthest from the other numbers. clear says whether a place
  // leaves the number's own mark uncovered.
  const numberGap = (numbers, x, y) =>
    numbers.reduce((near, o) => Math.min(near, Math.hypot(o.x - x, o.y - y)), Infinity);

  function placeNumber(at, numbers, pane, sides, min, clear) {
    const spacing = BADGE_SPACING;
    const maxX = pane.width - min;
    const maxY = pane.height - min;
    const gap = (x, y) => numberGap(numbers, x, y);
    const free = (x, y) => gap(x, y) >= spacing && clear(x, y);
    for (let x = at.x + spacing + 1; x <= maxX; x += spacing + 1) {
      if (free(x, at.y)) return {x, y: at.y};
    }
    for (let x = at.x - 1; x > min - 1; x--) {
      if (free(Math.max(x, min), at.y)) return {x: Math.max(x, min), y: at.y};
    }
    for (let d = 1; d < pane.height; d++) {
      for (const side of sides) {
        const y = at.y + side * d;
        if (y >= min && y <= maxY && free(at.x, y)) return {x: at.x, y};
      }
    }
    // Look over the whole pane, 2 px apart.
    const along = (max) => Array.from({length: Math.ceil((max - min) / 2) + 1}, (_, i) => Math.min(max, min + 2 * i));
    let best = at;
    let most = -1;
    let nearest = Infinity;
    const ys = along(maxY);
    for (const x of along(maxX)) {
      for (const y of ys) {
        const away = Math.hypot(x - at.x, y - at.y);
        // Once a free place is known, only a nearer one matters.
        if ((most === spacing && away >= nearest) || !clear(x, y)) continue;
        const space = Math.min(gap(x, y), spacing);
        if (space > most || (space === most && away < nearest)) [best, most, nearest] = [{x, y}, space, away];
      }
    }
    return best;
  }

  // shapesOf places every spot on the screen. view gives the chart's
  // coordinates: x(t) and y(price) in pane pixels (null when unknown), the
  // pane's width and height and half a bar's width.
  function shapesOf(spots, bars, view) {
    const byTime = new Map(bars.map((b) => [b.t, b]));
    const badges = [];
    const move = [];
    const shapes = [];
    for (const spot of spots) {
      const x = spotX(spot, bars, view);
      if (x == null) continue;
      const price = spot.price ? view.y(Number(spot.price)) : null;
      const shape = { n: spot.n, item: spot.item, shape: spot.shape, kind: spot.kind || '', x, half: view.half, left: x - view.half, right: view.width };
      let badge;
      let clear = () => true;
      const early = spot.shape === 'bar' && beforeChart(spot, bars);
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
        if (early) {
          // Leave room for the triangle when its price is outside the pane.
          const margin = Math.min(TRIANGLE, view.height / 2);
          shape.y = Math.max(margin, Math.min(view.height - margin, shape.y));
        }
        shape.price = price;
        badge = { x, y: shape.y + (shape.above ? -14 : 14) };
        if (early) {
          // Clear the triangle at its selected radius, inside the pane; when
          // there is no room above or below, the number goes beside it.
          const radius = SELECTED_BADGE;
          const reach = radius + TRIANGLE + 1;
          clear = (px, py) => Math.hypot(Math.max(0, Math.abs(px - x) - TRIANGLE),
            Math.max(0, Math.abs(py - shape.y) - TRIANGLE)) > radius;
          const [minX, maxX, minY, maxY] = [radius, view.width - radius, radius, view.height - radius];
          const inside = (p) => p.x >= minX && p.x <= maxX && p.y >= minY && p.y <= maxY;
          const cx = Math.max(minX, Math.min(maxX, x));
          const cy = Math.max(minY, Math.min(maxY, shape.y));
          const above = { x: cx, y: shape.y - reach };
          const below = { x: cx, y: shape.y + reach };
          const right = { x: x + reach, y: cy };
          const left = { x: x - reach, y: cy };
          const place = (shape.above ? [above, below] : [below, above]).concat(right, left).find(inside);
          if (place) badge = place;
        }
      }
      if (spot.price && !spot.marked && !early) badge = null;
      if (badge && badge.x < -BADGE && spot.shape === 'bar') badge = null; // panned away
      shape.badge = badge;
      shape.early = early;
      if (badge) {
        const min = early ? SELECTED_BADGE : BADGE + 1;
        badge.x = Math.min(Math.max(badge.x, min), view.width - min);
        badge.y = Math.min(Math.max(badge.y, min), view.height - min);
        // Reserve natural places before moving a number that would cover one.
        if (clear(badge.x, badge.y) && numberGap(badges, badge.x, badge.y) >= BADGE_SPACING) badges.push(badge);
        else move.push({shape, min, clear});
      }
      shapes.push(shape);
    }
    for (const {shape, min, clear} of move) {
      shape.badge = placeNumber(shape.badge, badges, view, shape.above ? [-1, 1] : [1, -1], min, clear);
      badges.push(shape.badge);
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
      if ((entry - stop) * (tp1 - entry) <= 0) {
        ctx.restore();
        continue;
      }
      box(entry, stop, c.up, 0.14);
      box(entry, tp1, c.hit, 0.14);
      if (tp2 != null && (tp2 - tp1) * (tp1 - entry) > 0) box(tp1, tp2, c.hit, 0.08);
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
    } else if (s.price != null && !s.badge) {
      // Start the price tick past the bar body. Its number is on the axis.
      ctx.beginPath();
      ctx.moveTo(s.x + s.half + 1, s.price);
      ctx.lineTo(s.x + s.half + 7, s.price);
      ctx.stroke();
    } else {
      // A triangle pointing at the bar.
      const d = s.above ? -1 : 1;
      const size = chosen ? TRIANGLE : 5;
      ctx.beginPath();
      ctx.moveTo(s.x, s.y - d * size);
      ctx.lineTo(s.x + size, s.y + d * size);
      ctx.lineTo(s.x - size, s.y + d * size);
      ctx.closePath();
      ctx.fill();
    }
  }

  // placeLabel finds room for a label beside its number, on its row or a near
  // one, that covers no number and no other label. It takes that room.
  function placeLabel(badge, labels, pane, taken) {
    const sides = badge.x < pane.width / 2 ? [1, -1] : [-1, 1];
    for (const row of [0, 1, -1, 2, -2, 3, -3]) {
      const {text, wanted} = labels[row === 0 ? 0 : 1];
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
        return { text, x, y, width, align: side > 0 ? 'left' : 'right' };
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
      ctx.font = 'bold ' + pane.font;
      // A label off its number's row names the number.
      const variants = [label, s.n + '. ' + label].map((text) => ({
        text, wanted: ctx.measureText?.(text)?.width || text.length * 12,
      }));
      const at = placeLabel(s.badge, variants, pane, taken);
      if (at) {
        ctx.globalAlpha = selected == null || s.n === selected ? 1 : DIM;
        ctx.textAlign = at.align;
        ctx.textBaseline = 'middle';
        ctx.strokeStyle = c.panel;
        ctx.lineWidth = 3;
        ctx.fillStyle = c.ink;
        ctx.strokeText(at.text, at.x, at.y + 0.5, at.width);
        ctx.fillText(at.text, at.x, at.y + 0.5, at.width);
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
      const radius = s.n === selected ? SELECTED_BADGE : BADGE;
      // The larger chosen circle stays whole at a pane edge.
      // Early marks already use the selected radius when choosing a centre.
      const x = s.early ? s.badge.x : Math.min(Math.max(s.badge.x, radius), pane.width - radius);
      const y = s.early ? s.badge.y : Math.min(Math.max(s.badge.y, radius), pane.height - radius);
      ctx.save();
      ctx.globalAlpha = selected == null || s.n === selected ? 1 : DIM;
      ctx.fillStyle = spotColor(s, c);
      ctx.beginPath();
      ctx.arc(x, y, radius, 0, 2 * Math.PI);
      ctx.fill();
      ctx.fillStyle = c.panel;
      ctx.font = 'bold ' + pane.font;
      ctx.textAlign = 'center';
      ctx.textBaseline = 'middle';
      ctx.fillText(String(s.n), x, y + 0.5);
      ctx.restore();
    }
    if (labels) paintLabels(ctx, ordered, selected, c, labels, pane);
  }

  // boundaryAt is where the cutoff stands on the pane, or null out of view.
  function boundaryAt(t, view) {
    const x = t ? view.x(t) : null;
    if (x == null) return null;
    const left = x - view.half;
    return left >= 0 && left <= view.width ? left : null;
  }

  // paintCutoff is the line between the bars the question showed and those after.
  function paintCutoff(ctx, left, view, c) {
    if (left == null) return;
    ctx.save();
    ctx.strokeStyle = c.ink;
    ctx.fillStyle = c.ink;
    ctx.lineWidth = 1.5;
    ctx.setLineDash([5, 4]);
    ctx.beginPath();
    ctx.moveTo(left, 0);
    ctx.lineTo(left, view.height);
    ctx.stroke();
    ctx.font = view.font;
    const middle = Math.max(62, Math.min(view.width - 62, left));
    ctx.textAlign = 'right';
    ctx.textBaseline = 'top';
    ctx.fillText('문제 시점', middle - 4, 4);
    ctx.textAlign = 'left';
    ctx.fillStyle = c.drawn;
    ctx.fillText('공개 구간', middle + 4, 4);
    ctx.restore();
  }

  // Layer tags stand at the left end of their lines. A later one that would
  // cover another moves up or down a few rows, or is left out.
  function paintTags(ctx, tags, view) {
    const taken = [];
    ctx.font = '11px sans-serif';
    ctx.textAlign = 'left';
    ctx.textBaseline = 'middle';
    for (const {text, color, left, y, box} of tags) {
      const width = Math.min(view.width, Math.ceil(ctx.measureText?.(text)?.width || text.length * 11) + 6);
      const x = Math.max(0, Math.min(left, view.width - width));
      const at = box ? Math.max(0, Math.min(view.height - TAG, y)) : y >= TAG + 2 ? y - TAG - 2 : y + 2;
      for (const row of [0, 1, -1, 2, -2, 3, -3]) {
        const top = at + row * TAG;
        if (top < 0 || top + TAG > view.height) continue;
        if (!box && top < y && y < top + TAG) continue;
        if (taken.some((o) => x < o.right && o.left < x + width && top < o.top + TAG && o.top < top + TAG)) continue;
        taken.push({left: x, right: x + width, top});
        ctx.fillStyle = '#fff';
        ctx.fillRect(x, top, width, TAG);
        ctx.fillStyle = color;
        ctx.fillText(text, x + 3, top + TAG / 2 + 0.5, width - 6);
        break;
      }
    }
  }

  // paintLayers draws the lists of the chips that are on (hk 10755). Nothing of
  // them is read by the visible range, the digits or a tap. A price outside the
  // pane is not drawn.
  function paintLayers(ctx, layers, bars, view) {
    const tags = [];
    ctx.save();
    for (const [name, [color, dash]] of Object.entries(LAYER_LOOKS)) {
      const structure = name === 'structure';
      ctx.lineWidth = structure ? 1.5 : 1;
      for (const item of layers[name] || []) {
        // The confirm line has no time: it spans the pane, as does what starts
        // before the first loaded bar.
        let left = 0;
        let pivot = null;
        if (name !== 'confirm' && !(item.t < bars[0]?.t)) {
          const x = view.x(item.t);
          if (x == null) continue;
          left = structure ? x : x - view.half;
          if (structure && x >= 0) pivot = x;
        }
        if (left >= view.width) continue;
        ctx.strokeStyle = color;
        ctx.setLineDash(dash);
        let y;
        if (name === 'ob') {
          const top = view.y(Number(item.top));
          const bottom = view.y(Number(item.bottom));
          if (top == null || bottom == null) continue;
          const high = Math.min(top, bottom);
          const height = Math.max(Math.abs(bottom - top), 1);
          if (high >= view.height || high + height <= 0) continue;
          ctx.fillStyle = alpha(color, 0.08);
          ctx.fillRect(left, high, view.width - left, height);
          ctx.strokeRect(left, high, view.width - left, height);
          y = high;
        } else {
          y = view.y(Number(item.price));
          if (y == null || y < 0 || y >= view.height) continue;
          ctx.beginPath();
          ctx.moveTo(left, y);
          ctx.lineTo(view.width, y);
          ctx.stroke();
          if (pivot != null) {
            ctx.fillStyle = color;
            ctx.beginPath();
            ctx.arc(pivot, y, 2.5, 0, Math.PI * 2);
            ctx.fill();
          }
        }
        const text = structure ? item.label + ' ' + tagPrice(item.price) : item.label;
        tags.push({text, color, left, y, box: name === 'ob'});
      }
    }
    paintTags(ctx, tags, view);
    ctx.restore();
  }

  const isPrice = (s) => typeof s === 'string' && s !== '' && Number.isFinite(Number(s));
  const isLevel = (item) => typeof item?.label === 'string' && isPrice(item.price);
  const isTimedLevel = (item) => isLevel(item) && Number.isInteger(item.t);
  const LAYER_ITEMS = {
    structure: isTimedLevel,
    neckline: isTimedLevel,
    ob: (item) => typeof item?.label === 'string' && isPrice(item.top) && isPrice(item.bottom) && Number.isInteger(item.t),
    confirm: isLevel,
  };
  // layersReason is the reason of a layers answer, '' for one to draw; an answer
  // of another shape reads as unread.
  function layersReason(reply) {
    const shaped = Object.entries(LAYER_ITEMS).every(([name, is]) => Array.isArray(reply?.layers?.[name]) && reply.layers[name].every(is));
    const known = reply?.reason === '' || Object.keys(LAYERS_LINES).includes(reply?.reason);
    return shaped && known ? reply.reason : 'unread';
  }

  // layerChips binds the four chips under the chart. The layers are asked for by
  // the first press that turns a chip on, and kept for the life of the page.
  // shown gives the lists of the chips that are on; leave drops a running
  // request. changed is called when what shown gives may differ.
  function layerChips(root, changed) {
    const chips = Array.from(root.querySelectorAll('.quiz-layer'));
    const status = root.querySelector('.quiz-layer-status');
    const url = root.dataset.layersUrl;
    const on = new Set();
    let layers = null; // the answer's lists
    let asking = null; // the request that is out
    let failed = ''; // why the last request drew nothing

    function show() {
      for (const chip of chips) chip.setAttribute('aria-pressed', String(on.has(chip.dataset.layer)));
      let text = asking ? LAYERS_ASKING : failed;
      if (layers) {
        const none = chips.filter((chip) => on.has(chip.dataset.layer) && !layers[chip.dataset.layer].length);
        text = none.length ? none.map((chip) => chip.textContent).join(', ') + ': 지금 그릴 것이 없습니다.' : '';
      }
      if (status.textContent !== text) status.textContent = text;
      status.hidden = !text;
      changed();
    }
    // answered takes the reply of request mine, null when there is none.
    function answered(mine, reply) {
      if (asking !== mine) return;
      asking = null;
      const reason = layersReason(reply);
      if (reason === '') {
        layers = reply.layers;
      } else {
        on.clear();
        failed = LAYERS_LINES[reason];
        if (reason === 'unsupported' || reason === 'no_bars') for (const chip of chips) chip.disabled = true;
      }
      show();
    }
    function ask() {
      const mine = asking = {abort: window.AbortController ? new window.AbortController() : null};
      failed = '';
      fetch(url, {credentials: 'same-origin', headers: {Accept: 'application/json'}, signal: mine.abort?.signal})
        .then((response) => {
          if (response.redirected || response.status !== 200) throw new Error('layers ' + response.status);
          return response.json();
        })
        .then((reply) => answered(mine, reply), () => answered(mine, null));
    }
    for (const chip of chips) chip.addEventListener('click', () => {
      const name = chip.dataset.layer;
      if (on.has(name)) on.delete(name);
      else {
        on.add(name);
        if (!layers && !asking) ask();
      }
      show();
    });
    return {
      shown: () => (layers ? Object.fromEntries([...on].map((name) => [name, layers[name]])) : {}),
      // A page restored from the back-forward cache starts again from off.
      leave() {
        if (!asking) return;
        asking.abort?.abort();
        asking = null;
        on.clear();
        show();
      },
    };
  }

  // Reference prices share columns of baselines, starting at the right.
  function edgeSlots(top, bottom) {
    const columns = [];
    const rows = Math.max(1, Math.floor((bottom - top + 1) / LABEL_ROW) + 1);
    // In-range labels take the closest baseline between their price neighbors.
    const capacity = Math.max(1, Math.floor((bottom - top) / LABEL_ROW) + 1);
    const takeInRange = (line) => {
      for (let column = 0; ; column++) {
        const taken = (columns[column] ??= []);
        let first = top;
        let last = bottom;
        for (const other of taken) {
          if (other.line <= line) first = Math.max(first, other.y + LABEL_ROW);
          else last = Math.min(last, other.y - LABEL_ROW);
        }
        if (first <= last) {
          const y = Math.max(first, Math.min(last, line - 4));
          taken.push({line, y});
          return {column, y};
        }
      }
    };
    const take = (first, step) => {
      for (let at = 0; ; at++) {
        const taken = (columns[at] ??= []);
        for (let row = 0; row < rows; row++) {
          const y = first + step * row;
          if (taken.every((other) => Math.abs(other.y - y) >= LABEL_ROW - 1)) { // a line of text is 14 px
            taken.push({y});
            return {column: at, y};
          }
        }
      }
    };
    // placeInRange gives in-range labels their baselines: price order, a row
    // apart, one column while they fit, then the next column.
    const placeInRange = (lines) => {
      if (lines.length <= capacity) {
        const placed = lines.map((line) => takeInRange(line));
        if (placed.every((place) => place.column === 0)) return placed;
        columns.length = 0;
      }
      const order = lines.map((line, i) => ({line, i})).sort((a, b) => a.line - b.line || a.i - b.i);
      const places = new Array(lines.length);
      for (let start = 0; start < order.length; start += capacity) {
        const column = start / capacity;
        const taken = (columns[column] ??= []);
        const chunk = order.slice(start, start + capacity);
        let previous = null;
        chunk.forEach(({line, i}, j) => {
          const lower = j === 0 ? top : previous + LABEL_ROW;
          const upper = bottom - (chunk.length - 1 - j) * LABEL_ROW;
          const y = Math.max(lower, Math.min(upper, line - 4));
          previous = y;
          taken.push({line, y});
          places[i] = {column, y};
        });
      }
      return places;
    };
    return {placeInRange, take, count: () => columns.length};
  }

  // paintFocus shades an item's public bars and draws its reference prices;
  // those above the range start their rows top pixels down.
  function paintFocus(ctx, focus, bars, view, c, top) {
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
    ctx.font = view.font;
    ctx.textAlign = 'right';
    // The farthest first, so the rows at an edge read in price order.
    const far = (p) => Math.abs(p.y - view.height / 2);
    const prices = (focus.prices || []).map((price) => ({price, y: view.y(Number(price))}))
      .filter((p) => p.y != null).sort((a, b) => far(b) - far(a));
    const first = top + 13;
    const last = view.height - 4;
    const slots = edgeSlots(first, last);
    const labels = [];
    const edge = [];
    const inRange = [];
    for (const {price, y} of prices) {
      // A price outside the shown range stays at that edge, with an arrow.
      const arrow = y < 0 ? '↑ ' : y >= view.height ? '↓ ' : '';
      const line = arrow ? Math.max(0.5, Math.min(view.height - 0.5, y)) : y;
      const text = arrow + '기준가 ' + group(price);
      ctx.beginPath();
      ctx.moveTo(0, line);
      ctx.lineTo(view.width, line);
      ctx.stroke();
      if (arrow) edge.push({text, above: y < 0});
      else if (first <= last) inRange.push({text, line: y});
    }
    if (inRange.length) {
      const places = slots.placeInRange(inRange.map((label) => label.line));
      inRange.forEach((label, i) => labels.push({text: label.text, ...places[i]}));
    }
    for (const {text, above} of edge) {
      labels.push({text, ...slots.take(above ? first : last, above ? LABEL_ROW : -LABEL_ROW)});
    }
    // More than one column shares the pane's width; a longer label is squeezed.
    const columns = slots.count();
    const widest = Math.max(0, ...labels.map((label) => ctx.measureText?.(label.text)?.width || label.text.length * 12));
    const wide = Math.min(widest, (view.width - 8 - COLUMN_GAP * (columns - 1)) / columns);
    for (const {text, column, y} of labels) {
      const x = view.width - 4 - column * (wide + COLUMN_GAP);
      if (columns > 1) ctx.fillText(text, x, y, wide);
      else ctx.fillText(text, x, y);
    }
    ctx.restore();
  }

  // Place labels on the price axis in price order, keeping their rows disjoint.
  function placeAxisLabels(axis, rows, at, width) {
    const signature = JSON.stringify([rows, at.height, at.width, width]);
    if (axis.dataset.layout === signature) return;
    axis.dataset.layout = signature;
    axis.style.width = Math.max(0, width - at.width) + 'px';
    axis.replaceChildren();
    rows.sort((a, b) => a.coord - b.coord);
    const makeTag = (row) => {
      const tag = document.createElement('span');
      tag.className = 'quiz-axis-tag';
      if (row.mine) tag.classList.add('quiz-axis-mine');
      tag.style.setProperty('--label-color', row.color);
      if (row.dim) tag.style.opacity = DIM;
      if (row.edge) tag.dataset.edge = row.edge;
      const price = tagPrice(row.price);
      tag.textContent = row.evidence ? row.name : row.name + ' ' + price;
      axis.append(tag);
      return tag;
    };
    const prices = rows.filter((row) => !row.evidence).map((row) => {
      const tag = makeTag(row);
      const {height, width} = tag.getBoundingClientRect();
      return {tag, coord: row.coord, height: Math.ceil(height), width};
    });
    let bottom = 0;
    for (const label of prices) {
      label.top = Math.max(bottom, label.coord - label.height / 2);
      bottom = label.top + label.height;
    }
    bottom = at.height;
    for (const label of [...prices].reverse()) {
      bottom = Math.min(label.top, bottom - label.height);
      label.top = Math.max(0, bottom);
      label.tag.style.top = label.top + 'px';
    }

    // Evidence numbers use the left of the axis. At a shared price the
    // number and price label can sit side by side without moving either.
    const occupied = [];
    const axisWidth = width - at.width;
    for (const row of rows.filter((row) => row.evidence).sort((a, b) => Number(a.dim) - Number(b.dim))) {
      const tag = makeTag(row);
      tag.classList.add('quiz-axis-evidence');
      const {height, width} = tag.getBoundingClientRect();
      const limit = Math.floor(at.height - height);
      const desired = Math.min(limit, Math.max(0, Math.round(row.coord - height / 2)));
      const obstacles = [...occupied, ...prices.filter((label) => label.width + width + 2 > axisWidth)];
      const fits = (top) => top >= 0 && top <= limit &&
        obstacles.every((label) => top + height <= label.top || top >= label.top + label.height);
      let top;
      for (let offset = 0; offset <= limit && top === undefined; offset++) {
        if (fits(desired + offset)) top = desired + offset;
        else if (fits(desired - offset)) top = desired - offset;
      }
      if (top === undefined) {
        tag.remove();
      } else {
        tag.style.top = top + 'px';
        occupied.push({top, height});
      }
    }
  }

  function keepWholeDates(chart) {
    // Lightweight Charts 4.2.3 caches formatted ticks by time and has no
    // option to hide partially visible text. Filter the time axis's base
    // canvas at draw time, using its current font and width in CSS pixels.
    const canvas = chart.chartElement?.().querySelector('tr:last-child > td:nth-child(2) canvas');
    const ctx = canvas?.getContext('2d');
    if (!ctx) return;
    const fillText = ctx.fillText;
    ctx.fillText = function (text, x, y) {
      const {actualBoundingBoxLeft, actualBoundingBoxRight} = this.measureText(text);
      if (x - actualBoundingBoxLeft >= 0 && x + actualBoundingBoxRight <= canvas.clientWidth) {
        fillText.call(this, text, x, y);
      }
    };
  }

  // merged lays a later answer's bars over the drawn ones by time. A stored bar
  // is never taken back: a failed or partial read cannot empty the chart.
  function merged(drawn, next) {
    const byTime = new Map(drawn.map((b) => [b.t, b]));
    for (const bar of next) {
      const have = byTime.get(bar.t);
      if (!have || bar.s === 'ok' || have.s !== 'ok') byTime.set(bar.t, bar);
    }
    return [...byTime.values()].sort((a, b) => a.t - b.t);
  }

  function init(root) {
    const LW = window.LightweightCharts;
    const holder = root.querySelector('.quiz-chart-canvas');
    const url = root.dataset.chartUrl;
    const revealed = root.dataset.revealed !== undefined;
    if (!holder || !url) return;
    const loading = root.querySelector('.quiz-chart-loading');
    if (!LW) {
      loading.textContent = FAILED;
      root.quizChartState = 'none';
      return;
    }
    // The chart and its series are made for the first answer that has bars.
    // Every listener is bound here, once; a redraw changes only what they read.
    let chart = null;
    let candles = null;
    let newest = null; // a clear point on the last slot, see draw
    let scale = null;
    let data = null;
    let spots = [];
    let plans = [];
    let items = [];
    let decimals = 0;
    let selectedItem = null;
    let focus = null;
    let focusBars = [];
    let selected = null;
    let redraw = () => {};
    const overlays = layerChips(root, () => redraw());
    let tappedBar = null;
    let lastRange;
    let unpainted = null; // a set range the chart applies at its next frame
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
    const fontSize = window.matchMedia?.('(min-width: 1000px)').matches ? 13 : 12;
    const axis = root.querySelector('.quiz-axis-labels');
    const earlier = root.querySelector('.quiz-earlier');
    const barInfo = root.querySelector('.quiz-bar-info');
    const barValues = root.querySelector('.quiz-bar-values');
    const markButton = root.querySelector('.quiz-mark-bar');
    const priceFields = [['entry', '진입', c.accent], ['stop', '손절', c.up], ['tp1', '1차', c.drawn], ['tp2', '2차', c.drawn]];
    const priceLines = (plans, mine = false) => plans.flatMap((plan) => priceFields.map(([key, name, color]) => ({
      name: mine ? '내 ' + name : name, price: plan[key], color, mine,
    })).filter(({price}) => price && Number.isFinite(Number(price)) && Number(price) > 0));
    // The digits the prices need; stored decimals may carry trailing zeros.
    function digits() {
      const prices = [...spots.flatMap((s) => [s.price, s.high]), ...priceLines(plans).map((line) => line.price),
        ...items.flatMap((item) => item.focus?.prices || [])];
      return Math.min(8, Math.max(0, ...[...data.bars.flatMap((b) => [b.o, b.h, b.l, b.c]), ...prices]
        .map((s) => (s && s.includes('.') ? s.split('.')[1].replace(/0+$/, '').length : 0))));
    }
    const priceFormat = () => {
      const places = decimals;
      return { type: 'custom', minMove: Math.pow(10, -places), formatter: (p) => group(p.toFixed(Math.min(places, Math.max(0, 12 - Math.trunc(p).toString().length)))).replace(/(\.\d*?[1-9])0+$|\.0+$/, '$1') };
    };

    const view = () => ({
      x: (t) => scale.timeToCoordinate(t),
      y: (p) => candles.priceToCoordinate(p),
      width: scale.width(),
      height: holder.clientHeight - scale.height(),
      half: Math.max(scale.options().barSpacing, 2) / 2,
      font: fontSize + 'px sans-serif',
    });
    const list = root.querySelector('.quiz-cards');
    const cards = Array.from(root.querySelectorAll('.quiz-card'));
    const labels = new Map(cards.map((card) => [
      Number(card.dataset.spot), card.querySelector('.quiz-card-label')?.textContent,
    ]));
    const matching = (plans) => plans.filter((p) => selectedItem == null || p.item === selectedItem);
    function drawPrices(ctx, at) {
      const key = priceLines(matching(plans));
      const mine = priceLines(matching(data.mine || []), true);
      const live = priceLines(root.quizLivePlan ? [root.quizLivePlan] : []);
      const stops = (root.quizOtherStops || []).map(({seq, price}) => ({name: seq + '번 손절', price, color: c.up, mine: true}));
      const evidence = activeSpots().filter((s) => s.price && !(s.shape === 'bar' && beforeChart(s, data.bars)) && spotX(s, data.bars, at) != null).map((s) => ({
        name: String(s.n), price: s.price, color: spotColor(s, c), evidence: true, dim: selected != null && selected !== s.n,
      }));
      const rows = [];
      for (const line of [...mine, ...live, ...key, ...stops, ...evidence]) {
        const y = at.y(Number(line.price));
        if (y == null || !Number.isFinite(y)) continue;
        const edge = y < 0 ? '↑' : y >= at.height ? '↓' : '';
        const coord = Math.max(0.5, Math.min(at.height - 0.5, y));
        if (!line.evidence) {
          ctx.save();
          ctx.strokeStyle = line.color;
          ctx.globalAlpha = line.mine ? 0.45 : 0.9;
          ctx.setLineDash(line.mine ? [3, 4] : [5, 3]);
          ctx.beginPath();
          ctx.moveTo(0, coord);
          ctx.lineTo(at.width, coord);
          ctx.stroke();
          ctx.restore();
        }
        rows.push({...line, coord, edge});
      }
      if (axis) placeAxisLabels(axis, rows, at, holder.clientWidth);
    }
    function paintBar(ctx, at) {
      const x = tappedBar ? at.x(tappedBar.t) : null;
      if (x == null) return;
      ctx.fillStyle = alpha(c.accent, 0.14);
      ctx.fillRect(x - at.half, 0, at.half * 2, at.height);
    }

    const layer = {
      zOrder: () => 'top',
      renderer: () => ({
        draw(target) {
          target.useMediaCoordinateSpace(({ context: ctx }) => {
            const at = view();
            const chosen = spots.find((s) => s.n === selected);
            const boundary = boundaryAt(data.cutoff_t, at);
            // First, so every line and mark of the question stays on top.
            paintLayers(ctx, overlays.shown(), data.bars, at);
            paintFocus(ctx, focus, focusBars, at, c, boundary == null ? 0 : LABEL_ROW);
            paintPlans(ctx, matching(plans), chosen ? chosen.item : null, at, c);
            paintBar(ctx, at);
            drawPrices(ctx, at);
            paintCutoff(ctx, boundary, at, c);
            paintSpots(ctx, shapesOf(activeSpots(), data.bars, at), selected, c, selectedItem == null ? null : labels, at);
            // Before the reveal, the bars the answer sheet has picked.
            paintSpots(ctx, shapesOf(root.quizMarks || [], data.bars, at), null, c, null, at);
          });
        },
      }),
    };
    function build() {
      chart = LW.createChart(holder, {
        width: holder.clientWidth, height: holder.clientHeight,
        layout: { background: { type: 'solid', color: c.panel }, textColor: c.muted, fontSize, attributionLogo: false },
        grid: { vertLines: { color: alpha(c.border, 0.5) }, horzLines: { color: alpha(c.border, 0.5) } },
        rightPriceScale: { borderColor: c.border, minimumWidth: phone ? 100 : 116, scaleMargins: {top: 0, bottom: 0} },
        handleScale: {axisPressedMouseMove: {price: false, time: true}},
        timeScale: {
          borderColor: c.border, timeVisible: data.tf !== '1d', secondsVisible: false,
          tickMarkFormatter: (t) => barTime(t, data),
        },
        localization: { timeFormatter: (t) => barTime(t, data, true) },
        // On a phone a vertical swipe stays the page's; a pinch zooms the chart.
        ...(phone ? { handleScroll: { horzTouchDrag: true, vertTouchDrag: false } } : {}),
      });
      keepWholeDates(chart);
      // The visible candles define the range, with 3.5% of their span on each side.
      const autoscale = (original) => {
        const info = original();
        if (info?.priceRange) {
          const {minValue, maxValue} = info.priceRange;
          const padding = ((maxValue - minValue) || maxValue * 0.01 || 1) * 0.035;
          info.priceRange = {minValue: minValue - padding, maxValue: maxValue + padding};
        }
        return info;
      };
      candles = chart.addCandlestickSeries({
        upColor: c.up, downColor: c.down, borderUpColor: c.up, borderDownColor: c.down, wickUpColor: c.up, wickDownColor: c.down,
        lastValueVisible: false, priceLineVisible: false,
        priceFormat: priceFormat(),
        autoscaleInfoProvider: autoscale,
      });
      newest = chart.addLineSeries({
        priceScaleId: '', color: 'transparent', lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
      });
      candles.attachPrimitive({
        attached(p) { redraw = p.requestUpdate; },
        detached() { redraw = () => {}; },
        updateAllViews() {},
        paneViews: () => [layer],
      });
      scale = chart.timeScale();
      scale.subscribeVisibleLogicalRangeChange?.(updateEarlier);
      if (window.ResizeObserver) {
        new ResizeObserver(() => chart.resize(holder.clientWidth, holder.clientHeight)).observe(holder);
      }
    }

    // draw puts an answer's bars on the chart. A redraw keeps the times in view,
    // the focused item, the picked bar and what the answer sheet has set.
    function draw(next) {
      const bars = data ? merged(data.bars, next.bars) : next.bars;
      if (data && JSON.stringify(bars) === JSON.stringify(data.bars)) return;
      // Slots are one bar apart, so bars added in front move every index alike.
      const range = data ? unpainted || scale.getVisibleLogicalRange?.() || lastRange : null;
      const shift = data ? bars.findIndex((bar) => bar.t === data.bars[0].t) : 0;
      data = {...next, bars};
      spots = data.spots || [];
      plans = data.plans || [];
      items = data.items || [];
      decimals = digits();
      // A card tapped while the chart was on its way names the item to show.
      const owner = spots.find((spot) => spot.n === selected)?.item;
      if (selectedItem != null && owner != null && owner !== selectedItem) pick(owner);
      if (!chart) build();
      else candles.applyOptions({priceFormat: priceFormat()});
      candles.setData(data.bars.map((b) => (b.s === 'ok' ? { time: b.t, open: +b.o, high: +b.h, low: +b.l, close: +b.c } : { time: b.t })));
      // The library pulls a view set past the last bar with prices back to that
      // bar. On a first open the newest slots are often still empty, and the
      // focus window landed months away, where the next redraw kept it (hk
      // 11287). A point on the last slot lets every slot be viewed.
      newest.setData(data.bars.slice(-1).map((b) => ({time: b.t, value: 0})));
      focusOn(selectedItem);
      if (tappedBar) tappedBar = data.bars.find((b) => b.t === tappedBar.t) || tappedBar;
      if (range) setRange({from: range.from + shift, to: range.to + shift});
      else if (selectedItem != null) zoom(selectedItem);
      else setRange(initialRange());
      root.quizRedraw();
    }

    root.quizRedraw = () => {
      if (markButton && tappedBar) {
        const action = root.quizBarAction?.(tappedBar);
        markButton.hidden = !action;
        if (action) markButton.textContent = action;
      }
      redraw();
    };
    markButton?.addEventListener('click', () => {
      if (tappedBar) root.onQuizMark?.(tappedBar, data.market ? barTime(tappedBar.t, data) : undefined);
    });

    const buttons = Array.from(root.querySelectorAll('.quiz-focus-item'));
    function focusOn(seq) {
      focus = items.find((item) => item.seq === seq)?.focus || null;
      focusBars = focus ? data.bars.filter((b) => b.t >= focus.first && b.t <= focus.last) : [];
    }
    function pick(seq) {
      selectedItem = seq;
      for (const button of buttons) button.setAttribute('aria-pressed', String(Number(button.dataset.item) === seq));
    }
    // An item picked before the chart arrives is brought into view as it does.
    function selectItem(seq) {
      pick(seq);
      focusOn(seq);
      if (seq == null) return;
      root.onQuizFocus?.(seq);
      if (chart) zoom(seq);
    }
    function zoom(seq) {
      const slotsOf = (times) => times.map((t) => data.bars.findIndex((b) => b.t === t)).filter((i) => i >= 0);
      const starts = slotsOf(plans.filter((p) => p.item === seq).map((p) => p.from_t));
      const indices = [...slotsOf([...focusBars, ...activeSpots()].map((point) => point.t)), ...starts];
      let range = initialRange();
      if (indices.length) {
        const beside = focus ? 2 : CONTEXT;
        range = {
          from: Math.max(-1, Math.min(...indices) - beside),
          to: Math.max(Math.max(...indices) + beside, ...starts.map((i) => i + PLAN_MARGIN)),
        };
        if (focus && !revealed) range.to = Math.min(range.to, data.bars.length - 1);
      }
      setRange(range);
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
      if (selectedItem != null && item != null && item !== selectedItem) {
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
      if (!chart || !start || Math.hypot(e.clientX - start.x, e.clientY - start.y) > 10) return;
      const rect = holder.getBoundingClientRect();
      const at = view();
      const x = e.clientX - rect.left;
      const y = e.clientY - rect.top;
      if (x < 0 || y < 0 || x > at.width || y > at.height) return;
      const bar = barAt(data.bars, at, x);
      if (bar) {
        tappedBar = bar;
        if (barInfo && barValues) {
          const tappedPrice = candles.coordinateToPrice?.(y);
          const finger = tappedPrice == null ? '' : ' · 위치 ' + group(tappedPrice.toFixed(decimals));
          barValues.textContent = barTime(bar.t, data, true) + ' · 시 ' + group(bar.o) +
            ' · 고 ' + group(bar.h) + ' · 저 ' + group(bar.l) + ' · 종 ' + group(bar.c) + finger;
          barInfo.hidden = false;
        }
        root.quizRedraw();
      }
      const n = spotAt(shapesOf(activeSpots(), data.bars, at), x, y);
      if (n != null) toggle(n);
    });

    // The newest bars at first, back to the earliest evidence after reveal. Bars
    // still missing keep their places at the left, so a fill draws into the view
    // and does not leave only the stored bars in it.
    function initialRange() {
      let from = data.bars.length - VISIBLE_BARS;
      for (const spot of spots) {
        const i = data.bars.findIndex((b) => b.t >= spot.t);
        if (i >= 0) from = Math.min(from, i - 10);
      }
      return {from: Math.max(from, -1 - missingBars), to: data.bars.length + 2};
    }
    function updateEarlier(range) {
      if (earlier) earlier.disabled = !range || range.from <= 0;
    }
    function setRange(range) {
      lastRange = unpainted = range;
      scale.setVisibleLogicalRange(range);
      // Until then the chart still reports the view before it, so an answer in
      // the same frame would keep that one. This frame runs after the chart's.
      window.requestAnimationFrame?.(() => { if (unpainted === range) unpainted = null; });
      updateEarlier(scale.getVisibleLogicalRange?.() || range);
    }
    earlier?.addEventListener('click', () => {
      if (!chart) return;
      const range = scale.getVisibleLogicalRange?.() || lastRange;
      const shift = Math.min(24, Math.max(0, range.from));
      if (shift) setRange({from: range.from - shift, to: range.to - shift});
    });

    // Loading. One request is out at a time: the stored bars first, then fills
    // while bars are missing.
    const retry = root.querySelector('.quiz-chart-retry');
    const notesArea = root.querySelector('.quiz-chart-notes');
    const noteList = root.querySelector('.quiz-chart-note-list');
    const short = root.querySelector('.quiz-chart-short');
    const shortText = short?.querySelector('p');
    let phase = 'loading'; // loading, filling, done, short, fill-failed, failed or stale
    let notes = []; // under the drawn chart
    let chartless = null; // explains why there is no chart
    let broken = false; // the last request got no answer
    let missingBars = Infinity; // missing slots from chart replies
    let solvable = false;
    let hasZone = false;
    let turn = 0; // of the request whose answer counts
    let flying = null; // whether the request that is out fills
    let pending = null; // whether the request held until the tab can send it fills
    let abort = null;
    let timer = 0;
    let left = false;
    let backoff = 0;
    let idle = 0;
    let quiet = 0;
    let failures = 0;

    // show puts the loading state on the page.
    function show() {
      const filling = solvable ? '지금 풀 수 있습니다. 앞쪽 봉은 더 받는 중입니다.'
        : hasZone ? '문제에 필요한 봉을 받는 중입니다. 잠시 뒤에 풀어 주세요.' : FILLING;
      let over = '';
      let again = false;
      if (!data && phase !== 'fill-failed') {
        if (phase === 'stale') over = STALE;
        else if (phase === 'loading') over = LOADING;
        else if (phase === 'filling' && !broken) over = revealed ? FILLING : filling;
        else {
          over = broken ? FAILED : chartless?.notes?.join(' ') || FAILED;
          again = true;
        }
      }
      if (loading.textContent !== over) loading.textContent = over;
      loading.hidden = !over;
      retry.hidden = !again;
      const lines = [];
      if (data) {
        if (phase === 'stale') lines.push(STALE);
        if (phase === 'filling') lines.push(revealed ? FILLING : filling);
        if (revealed) lines.push(...notes);
      }
      if (lines.join('\n') !== Array.from(noteList.children, (p) => p.textContent).join('\n')) {
        noteList.replaceChildren(...lines.map((text) => {
          const p = document.createElement('p');
          p.className = 'muted';
          p.textContent = text;
          return p;
        }));
      }
      short.hidden = phase !== 'short' && phase !== 'fill-failed';
      if (phase === 'short') {
        shortText.textContent = revealed ? '빠진 봉이 ' + (data ? missingBars : chartless.missing_bars) + '개 남았습니다.'
          : solvable ? '지금 풀 수 있습니다. 앞쪽 봉 일부는 없습니다.' : notes[0] || '';
      }
      if (phase === 'fill-failed') shortText.textContent = FILL_FAILED;
      shortText.hidden = !shortText.textContent;
      notesArea.hidden = !lines.length && short.hidden;
      const state = data ? 'drawn' : phase === 'loading' || phase === 'filling' ? 'waiting' : 'none';
      if (state !== root.quizChartState) {
        root.quizChartState = state;
        root.onQuizChart?.();
      }
    }
    function settle(next) {
      phase = next;
      show();
    }
    // stop drops the request that is scheduled, held or out.
    function stop() {
      clearTimeout(timer);
      timer = 0;
      turn++;
      abort?.abort();
      abort = flying = pending = null;
    }
    // Nothing is sent while the tab is hidden or the page is left.
    function send(fill) {
      if (left || document.hidden) {
        pending = fill;
        return;
      }
      const mine = ++turn;
      flying = fill;
      abort = window.AbortController ? new window.AbortController() : null;
      fetch(url + (fill ? '&fill=1' : ''), {credentials: 'same-origin', headers: {Accept: 'application/json'}, signal: abort?.signal})
        .then((response) => {
          if (response.redirected || [401, 403, 404].includes(response.status)) throw UNAVAILABLE;
          if (response.status === 409) return CONFLICT;
          if (!response.ok) throw new Error('chart ' + response.status);
          return response.json();
        })
        .then((reply) => {
          if (mine !== turn) return;
          flying = null;
          if (reply === CONFLICT) return settle('stale');
          if (typeof reply?.missing !== 'boolean' || !Number.isInteger(reply.missing_bars) ||
              (reply.chart !== null && !Array.isArray(reply.chart?.bars))) return unanswered(fill);
          answered(reply, fill);
        }, (error) => {
          if (mine !== turn) return;
          flying = null;
          unanswered(fill, error === UNAVAILABLE);
        });
    }
    function resume() {
      if (left || document.hidden || pending === null) return;
      const fill = pending;
      pending = null;
      send(fill);
    }
    function later(wait) {
      timer = setTimeout(() => {
        timer = 0;
        send(true);
      }, wait);
    }
    const nextBackoff = () => BACKOFF[Math.min(backoff++, BACKOFF.length - 1)];
    const okBars = () => data ? data.bars.filter((b) => b.s === 'ok').length : 0;
    function answered(reply, fill) {
      const before = okBars();
      broken = false;
      failures = 0;
      if (typeof reply.has_zone === 'boolean') hasZone = reply.has_zone;
      if (reply.chart) {
        if (reply.missing_bars <= missingBars) notes = reply.notes || [];
        // The chart keeps every bar it has drawn, so what they could solve they
        // still can: an answer that read less does not take it back (hk 10411).
        solvable = solvable || reply.solvable === true;
        missingBars = revealed ? Math.min(missingBars, reply.missing_bars) : reply.missing_bars;
        draw(reply.chart);
      } else {
        chartless = reply;
      }
      if (data?.market || !reply.missing) return settle('done');
      if (!fill) return refill();
      if (reply.gained || okBars() > before) {
        backoff = idle = quiet = 0;
        later(FILL_STEP);
      } else {
        idle++;
        quiet = reply.wait ? 0 : quiet + 1;
        if (quiet >= QUIET_ENDS || idle >= IDLE_ENDS) return settle('short');
        later(nextBackoff());
      }
      settle('filling');
    }
    function unanswered(fill, terminal = false) {
      broken = true;
      if (!fill) return settle('failed');
      if (terminal || ++failures >= FAILED_ENDS) return settle('fill-failed');
      quiet = 0;
      later(nextBackoff());
      settle('filling');
    }
    function refill() {
      stop();
      backoff = idle = quiet = failures = 0;
      broken = false;
      settle('filling');
      send(true);
    }
    function start() {
      stop();
      broken = false;
      chartless = null;
      settle('loading');
      send(false);
    }
    retry.addEventListener('click', start);
    short.querySelector('.quiz-refill').addEventListener('click', refill);
    document.addEventListener('visibilitychange', resume);
    window.addEventListener('pagehide', () => {
      left = true;
      const held = flying ?? (timer ? true : pending);
      stop();
      pending = held;
      overlays.leave();
    });
    window.addEventListener('pageshow', () => {
      left = false;
      resume();
    });
    start();
  }

  window.quizChart = { shapesOf, spotAt };
  const scan = () => document.querySelectorAll('.quiz-spots').forEach(init);
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
})();
