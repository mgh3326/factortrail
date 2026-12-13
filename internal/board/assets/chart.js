// Draws the symbol chart with TradingView Lightweight Charts (vendored,
// Apache-2.0). Go computes everything (bars, pivots and their scale, channel,
// Fibonacci levels, prediction marks, status); this file only draws it and
// polls the data endpoint for the forming bar.
(() => {
  'use strict';
  const KST = 9 * 3600;
  const POLL_MS = 30000;
  const pad = (n) => String(n).padStart(2, '0');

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

  function css(el, name, fallback) {
    return getComputedStyle(el).getPropertyValue(name).trim() || fallback;
  }

  function alpha(hex, a) {
    const m = /^#([0-9a-f]{6})$/i.exec(hex);
    if (!m) return hex;
    const n = parseInt(m[1], 16);
    return 'rgba(' + (n >> 16) + ',' + ((n >> 8) & 255) + ',' + (n & 255) + ',' + a + ')';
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
    const seed = root.querySelector('script[type="application/json"]');
    if (!LW || !holder || !seed) return;
    let data = JSON.parse(seed.textContent);
    const tf = data.tf;
    const c = {
      up: css(root, '--up', '#ef5350'), down: css(root, '--down', '#2962ff'), muted: css(root, '--muted', '#888'),
      border: css(root, '--border', '#444'), panel: css(root, '--panel', '#111'), hit: css(root, '--hit', '#26a69a'),
      miss: css(root, '--miss', '#ff9800'), accent: css(root, '--accent', '#9cb8ff'), drawn: css(root, '--drawn', '#ffd24d'),
    };

    const chart = LW.createChart(holder, {
      width: holder.clientWidth, height: 380,
      // The corner logo needs an inline <style>, which the board's CSP forbids; the
      // required TradingView notice and link are in the page text under the chart.
      layout: { background: { type: 'solid', color: c.panel }, textColor: c.muted, fontSize: 11, attributionLogo: false },
      grid: { vertLines: { color: alpha(c.border, 0.5) }, horzLines: { color: alpha(c.border, 0.5) } },
      rightPriceScale: { borderColor: c.border },
      timeScale: {
        borderColor: c.border, timeVisible: tf !== '1d', secondsVisible: false, rightOffset: 4,
        tickMarkFormatter: (t) => kst(t, tf),
      },
      localization: { timeFormatter: (t) => kst(t, tf) + ' KST' },
      crosshair: { mode: LW.CrosshairMode.Normal },
    });
    const candles = chart.addCandlestickSeries({
      upColor: c.up, downColor: c.down, borderUpColor: c.up, borderDownColor: c.down, wickUpColor: c.up, wickDownColor: c.down,
      lastValueVisible: false, priceLineVisible: false,
    });
    const gaps = chart.addHistogramSeries({ priceScaleId: 'gap', priceLineVisible: false, lastValueVisible: false });
    chart.priceScale('gap').applyOptions({ scaleMargins: { top: 0, bottom: 0 }, visible: false });

    // Order block boxes (hk 8861): a series primitive that paints the boxes the
    // server computed; it places them from the data and decides nothing.
    const obLayer = {
      boxes: [], on: true, request: null,
      attached(p) { this.request = p.requestUpdate; },
      detached() { this.request = null; },
      updateAllViews() {},
      paneViews() { return [obView]; },
    };
    const obView = {
      zOrder: () => 'bottom',
      renderer: () => ({
        draw(target) {
          if (!obLayer.on || !obLayer.boxes.length) return;
          target.useBitmapCoordinateSpace((scope) => paintBoxes(scope, obLayer.boxes));
        },
      }),
    };
    candles.attachPrimitive(obLayer);

    function paintBoxes(scope, boxes) {
      const ctx = scope.context;
      const px = scope.horizontalPixelRatio;
      const py = scope.verticalPixelRatio;
      const ts = chart.timeScale();
      const x = (t) => { const v = ts.timeToCoordinate(t); return v == null ? null : Math.round(v * px); };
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
        if (i < boxes.length - 5) return;
        ctx.globalAlpha = Math.max(fade, 0.6);
        ctx.fillStyle = color;
        ctx.textBaseline = b.bull ? 'top' : 'bottom';
        ctx.fillText(b.label, left + 2 * px, b.bull ? Math.max(yt, yb) + 2 * py : Math.min(yt, yb) - 2 * py);
      });
      ctx.restore();
    }

    function applyOb() {
      obLayer.on = !obToggle || obToggle.checked;
      if (obLayer.request) obLayer.request();
    }
    if (obToggle) obToggle.addEventListener('change', applyOb);

    let overlays = [];
    let fibSeries = [];
    let byTime = new Map();
    let rangeSet = false;

    // Times must strictly increase: a leg whose two ends share a time (a Fib leg
    // that starts on the last bar) makes setData throw, so it is skipped alone.
    function line(points, opts) {
      for (let i = 1; i < points.length; i++) {
        if (!(points[i].time > points[i - 1].time)) return null;
      }
      const s = chart.addLineSeries(Object.assign({
        lastValueVisible: true, priceLineVisible: false, crosshairMarkerVisible: false, lineWidth: 1,
      }, opts));
      try {
        s.setData(points);
      } catch (e) {
        chart.removeSeries(s);
        return null;
      }
      overlays.push(s);
      return s;
    }

    function draw(d) {
      data = d;
      overlays.forEach((s) => chart.removeSeries(s));
      overlays = [];
      fibSeries = [];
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
        const pts = p.t === to ? [] : [{ time: p.t, value: p.y }, { time: to, value: p.y }];
        line(pts, {
          color: p.dim ? alpha(color, 0.4) : color, lineWidth: p.scale === 'major' ? 2 : 1,
          lineStyle: p.provisional ? LW.LineStyle.Dashed : LW.LineStyle.Solid, title: p.title,
        });
        if (p.in_window && !p.provisional) {
          markers.push({
            time: p.t, position: p.kind === 'high' ? 'aboveBar' : 'belowBar', shape: 'circle', color,
            size: p.scale === 'major' ? 2 : 1, text: p.scale === 'major' ? '대' : '',
          });
        }
      });

      if (d.channel) {
        d.channel.lines.forEach((l) => {
          line([{ time: l.t1, value: l.y1 }, { time: l.t2, value: l.y2 }], {
            color: l.kind === 'upper' ? c.up : c.down, lineStyle: LW.LineStyle.LargeDashed, lineWidth: 2, title: l.label,
          });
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

      (d.drawn || []).forEach((ln) => {
        (ln.segs || []).forEach((g) => {
          line([{ time: g.t1, value: g.y1 }, { time: g.t2, value: g.y2 }], { color: c.drawn, lineWidth: 2, title: g.label });
        });
        if (ln.anchors && ln.anchors.length) {
          line(ln.anchors.slice().sort((a, b) => a.t - b.t).map((a) => ({ time: a.t, value: a.y })), {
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
      // Virtual positions (hk 8872): fills as markers, live levels as lines. The
      // server decided both; the browser only draws them.
      const pos = d.pos || { lines: [], marks: [] };
      (pos.lines || []).forEach((l) => {
        if (!(d.first_t < d.last_t)) return;
        const color = l.kind === 'stop' ? c.miss : (l.kind === 'target' ? c.hit : (l.kind === 'avg' ? c.accent : c.muted));
        const style = l.kind === 'stop' ? LW.LineStyle.LargeDashed : (l.kind === 'level' ? LW.LineStyle.Dashed : LW.LineStyle.Dotted);
        line([{ time: d.first_t, value: l.y }, { time: d.last_t, value: l.y }], { color, lineWidth: 2, lineStyle: style, title: l.label });
      });
      (pos.marks || []).forEach((m) => {
        markers.push({
          time: m.t, position: m.buy ? 'belowBar' : 'aboveBar', shape: m.buy ? 'arrowUp' : 'arrowDown',
          color: m.ambiguous || m.kind === 'stop' ? c.miss : c.accent, text: m.text,
        });
      });
      markers.sort((a, b) => a.time - b.time);
      candles.setMarkers(markers);

      if (!rangeSet) {
        chart.timeScale().fitContent();
        rangeSet = true;
      }
      showLegend(null);
    }

    function applyFib() {
      const on = !fibToggle || fibToggle.checked;
      fibSeries.forEach((s) => s.applyOptions({ visible: on }));
    }
    if (fibToggle) fibToggle.addEventListener('change', applyFib);

    function showLegend(t) {
      if (!legend) return;
      const b = (t != null && byTime.get(t)) || data.bars.slice().reverse().find((x) => x.s !== 'unknown');
      if (!b) { legend.textContent = ''; return; }
      let text = kst(b.t, tf) + ' KST · ';
      text += b.s === 'unknown' ? '미수집/불명' : '시 ' + group(b.o) + ' 고 ' + group(b.h) + ' 저 ' + group(b.l) + ' 종 ' + group(b.c) + (b.s === 'partial' ? ' · 분봉 수집 범위 미확인' : '');
      if (t != null) {
        const extra = [];
        data.pivots.forEach((p) => { if (p.in_window && p.t === t) extra.push(p.label); });
        (data.marks || []).forEach((m) => { if (m.t === t) extra.push(m.tip); });
        if (extra.length) text += ' · ' + extra.join(' · ');
      }
      legend.textContent = text;
    }
    chart.subscribeCrosshairMove((param) => showLegend(param && param.time != null ? param.time : null));

    draw(data);

    // Drawing (hk 8843): click to place the anchors of the chosen kind, then the
    // form posts them. The browser only collects points; the server validates,
    // stamps and judges them.
    const form = root.querySelector('.chart-draw');
    if (form) initDraw(form);

    function initDraw(f) {
      const NEED = { horizontal: 1, trend: 2, channel: 3 };
      const hint = f.querySelector('.chart-draw-hint');
      const save = f.querySelector('.chart-draw-save');
      const cancel = f.querySelector('.chart-draw-cancel');
      const kinds = f.querySelectorAll('input[name="kind"]');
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
        const add = (points, opts) => {
          const s = chart.addLineSeries(Object.assign({
            color: c.drawn, lineWidth: 2, lineStyle: LW.LineStyle.Dashed, lastValueVisible: false, priceLineVisible: false, crosshairMarkerVisible: false,
          }, opts));
          s.setData(points);
          draft.push(s);
        };
        const P = pts.map((p) => ({ t: p.t, y: +p.p }));
        if (P.length) add(P.slice().sort((a, b) => a.t - b.t).map((a) => ({ time: a.t, value: a.y })), { lineVisible: false, pointMarkersVisible: true, pointMarkersRadius: 4 });
        if (kind === 'horizontal' && P.length === 1) add([{ time: data.first_t, value: P[0].y }, { time: data.last_t, value: P[0].y }]);
        if (kind !== 'horizontal' && P.length >= 2) add(line2(P[0], P[1], data.last_t));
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
        save.disabled = !need || pts.length !== need;
        holder.classList.toggle('drawing', need > 0 && pts.length < need);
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

      chart.subscribeClick((param) => {
        const need = NEED[kind] || 0;
        if (!need || pts.length >= need || !param.point) return;
        const logical = chart.timeScale().coordinateToLogical(param.point.x);
        const price = candles.coordinateToPrice(param.point.y);
        if (logical == null || price == null || !(price > 0)) return;
        const bar = data.bars[Math.min(Math.max(Math.round(logical), 0), data.bars.length - 1)];
        const p = { t: bar.t, p: price.toFixed(Math.min(Math.max(data.decimals, 0), 8)) };
        if (!(+p.p > 0)) return;
        if (need >= 2 && pts.length === 1 && p.t === pts[0].t) { hint.textContent = '두 번째 점은 첫 점과 다른 봉에 찍어 주세요'; return; }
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

    const resize = () => chart.applyOptions({ width: holder.clientWidth });
    if (window.ResizeObserver) new ResizeObserver(resize).observe(holder);

    const timer = setInterval(async () => {
      if (!root.isConnected) { clearInterval(timer); chart.remove(); return; }
      try {
        const res = await fetch(root.dataset.dataUrl, { headers: { Accept: 'application/json' }, cache: 'no-store' });
        if (!res.ok) return;
        const poll = await res.json();
        if (!poll.data) return;
        draw(poll.data);
        if (status && poll.status_html) {
          // The poll redraws the status panel; keep the collapsed level list open if the operator opened it.
          const more = status.querySelector('details.chart-more');
          const wasOpen = !!(more && more.open);
          status.innerHTML = poll.status_html;
          if (wasOpen) {
            const next = status.querySelector('details.chart-more');
            if (next) next.open = true;
          }
        }
        // Only the live part of each position is swapped; its forms are left alone.
        Object.keys(poll.positions || {}).forEach((id) => {
          const el = root.querySelector('[data-pos-live="' + id + '"]');
          if (el) el.innerHTML = poll.positions[id];
        });
        const read = root.querySelector('.chart-read-at');
        if (read && poll.read_at) read.textContent = poll.read_at;
      } catch (e) { /* keep the last drawing; the next poll retries */ }
    }, POLL_MS);
  }

  function scan() { document.querySelectorAll('.chart[data-data-url]').forEach(init); }
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', scan); else scan();
  document.addEventListener('htmx:afterSettle', scan);
})();
