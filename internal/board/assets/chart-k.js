const root = document.querySelector('#chart-k');
const plot = root.querySelector('.chart-k-plot');
const status = root.querySelector('.chart-k-status');
const quote = root.querySelector('.chart-k-quote');
const readback = root.querySelector('#chart-k-points');
const tools = root.querySelector('.chart-k-tools');
const library = window.klinecharts;
const point = (seconds, value) => ({ timestamp: seconds * 1000, value });

function candles(data) {
  const volume = data.panes?.find((pane) => pane.id === 'volume');
  const byTime = new Map(volume?.series?.[0]?.points.map(({time, value}) => [time, value]));
  return data.bars.map((bar) => {
    const timestamp = bar.t * 1000;
    if (bar.s === 'unknown') {
      // Neutral extrema keep the slot without changing KLineChart's min/max scan.
      // Nonfinite open and close, plus transparent paint, leave the candle blank.
      return { timestamp, status: bar.s, open: NaN, high: -Infinity, low: Infinity, close: NaN };
    }
    return {
      timestamp, status: bar.s, open: +bar.o, high: +bar.h, low: +bar.l, close: +bar.c,
      volume: byTime.get(bar.t),
    };
  });
}

function registerOverlays(rect) {
  library.registerOverlay(rect);
  library.registerOverlay({
    name: 'practiceOB',
    totalStep: 3,
    createPointFigures: ({ coordinates: [a, b], overlay }) => [{
      type: 'rect',
      attrs: { x: Math.min(a.x, b.x), y: Math.min(a.y, b.y), width: Math.abs(b.x - a.x), height: Math.abs(b.y - a.y) },
      styles: { color: (overlay.extendData.bull ? '#008052' : '#bd3246') + (overlay.extendData.failed ? '14' : '33') },
      ignoreEvent: true,
    }],
  });
}

function renderLevels(chart, data) {
  const draw = (t1, y1, t2, y2, color, dashed = false) => {
    if (t2 > t1 && y1 > 0 && y2 > 0 && Number.isFinite(y1) && Number.isFinite(y2)) {
      chart.createOverlay({
        name: 'segment', groupId: 'levels', lock: true,
        points: [point(t1, y1), point(t2, y2)],
        needDefaultPointFigure: false, needDefaultXAxisFigure: false, needDefaultYAxisFigure: false,
        styles: { line: { color, size: 1, style: dashed ? 'dashed' : 'solid' } },
      });
    }
  };
  for (const pivot of data.pivots) {
    const color = pivot.kind === 'low' ? '#008052' : '#bd3246';
    draw(pivot.t, pivot.y, data.last_t, pivot.y, color + (pivot.dim ? '66' : ''), pivot.provisional);
  }
  const colors = { level: '#4254a0', avg: '#4254a0', stop: '#bd3246', target: '#008052' };
  for (const level of data.pos?.lines ?? []) {
    draw(data.first_t, level.y, data.last_t, level.y, colors[level.kind]);
  }
  for (const line of data.drawn ?? []) {
    for (const segment of line.segs ?? []) {
      draw(segment.t1, segment.y1, segment.t2, segment.y2, '#7443a2');
    }
  }
  for (const pattern of data.patterns ?? []) {
    const start = pattern.handle_t || pattern.second_t;
    const alpha = pattern.faded ? '66' : '';
    draw(start, pattern.stop_y, pattern.to_t, pattern.stop_y, colors.stop + alpha, true);
    for (const target of [pattern.min_y, pattern.max_y]) {
      draw(pattern.second_t, target, pattern.to_t, target, colors.target + alpha, true);
    }
  }
  for (const box of data.ob ?? []) {
    chart.createOverlay({
      name: 'practiceOB', lock: true, extendData: { bull: box.bull, failed: box.failed },
      points: [point(box.t, box.top_y), point(box.to_t, box.bottom_y)],
    });
    const entry = box.bull ? box.top_y : box.bottom_y;
    const alpha = box.failed ? '66' : '';
    draw(box.t, entry, box.to_t, entry, colors.level + alpha);
    draw(box.t, box.stop_y, box.to_t, box.stop_y, colors.stop + alpha);
    draw(box.t, box.t1_y, box.to_t, box.t1_y, colors.target + alpha);
  }
}

function allowPageScroll(ownsTouch) {
  let start;
  let direction;
  plot.addEventListener('touchstart', ({ touches }) => {
    start = touches.length === 1 ? touches[0] : null;
    direction = null;
  }, { passive: true });
  plot.addEventListener('touchmove', (event) => {
    if (!start || event.touches.length !== 1) return;
    if (ownsTouch()) {
      // Editing starts on touchstart. Cancel the browser's pan on its first move.
      event.preventDefault();
      return;
    }
    const [touch] = event.touches;
    const dx = Math.abs(touch.clientX - start.clientX);
    const dy = Math.abs(touch.clientY - start.clientY);
    if (!direction && dx + dy >= 5) {
      direction = dy >= dx ? 'page' : 'chart';
      if (direction === 'page') {
        // Release the chart's gesture even when the page is already at its edge.
        event.target.dispatchEvent(new TouchEvent('touchcancel', {
          bubbles: true, touches: event.touches, changedTouches: event.changedTouches,
        }));
      }
    }
    // KLineChart listens for touchmove on the document and cancels claimed drags.
    if (direction !== 'chart') event.stopPropagation();
  }, { capture: true, passive: false });
}

function enableDrawing(chart) {
  let pending;
  let editing = false;
  allowPageScroll(() => Boolean(pending) || editing);
  function showPoints({ overlay }) {
    readback.value = JSON.stringify({
      tool: overlay.name,
      points: overlay.points.map(({ timestamp, value }) => ({ timestamp, value })),
    }, null, 2);
  }
  tools.addEventListener('click', ({ target }) => {
    const name = target.dataset.tool;
    if (name) {
      if (pending) chart.removeOverlay({ id: pending });
      pending = chart.createOverlay({
        name, groupId: 'drawings',
        onDrawEnd: (event) => {
          pending = null;
          showPoints(event);
        },
        onPressedMoveStart: ({ isTouch }) => { editing = isTouch; },
        onPressedMoveEnd: (event) => {
          editing = false;
          showPoints(event);
        },
        onClick: showPoints,
      });
    }
  });
  for (const type of ['touchend', 'touchcancel']) {
    plot.addEventListener(type, () => { editing = false; }, { passive: true });
  }
  for (const button of tools.querySelectorAll('button')) button.disabled = false;
}

async function init() {
  const response = await fetch(root.dataset.url);
  if (!response.ok) throw new Error('chart data');
  const { data, err, notes } = await response.json();
  const bars = data ? candles(data) : [];
  const known = bars.filter((bar) => bar.status !== 'unknown');
  if (!known.length) {
    status.textContent = err || '표시할 봉이 없습니다.';
    return;
  }
  const { default: rect } = await import(root.dataset.rectUrl);
  registerOverlays(rect);
  const chart = library.init(plot, {
    timezone: 'Asia/Seoul',
    styles: {
      candle: {
        tooltip: { showRule: 'none' },
        priceMark: { last: { show: false } },
        bar: ({ current }) => {
          const color = current.status === 'unknown' ? 'transparent' :
            (current.close < current.open ? '#bd3246' : '#008052') + (current.status === 'partial' ? '66' : '');
          return { color, borderColor: color, wickColor: color };
        },
      },
    },
  });
  chart.setSymbol({ ticker: data.symbol, pricePrecision: data.decimals, volumePrecision: 2 });
  chart.setPeriod({ type: root.dataset.tf === '1d' ? 'day' : 'hour', span: parseInt(root.dataset.tf, 10) });
  chart.setDataLoader({ getBars: ({ callback }) => callback(bars, false) });
  chart.createIndicator({ name: 'VOL', calcParams: [] });
  renderLevels(chart, data);
  const date = new Intl.DateTimeFormat('ko-KR', { dateStyle: 'short', timeStyle: 'short', timeZone: 'Asia/Seoul' });
  const number = new Intl.NumberFormat('ko-KR', { maximumFractionDigits: data.decimals });
  function showQuote(bar) {
    if (bar.status === 'unknown') {
      quote.textContent = `${date.format(bar.timestamp)} KST · 미수집/불명`;
      return;
    }
    const price = (value) => number.format(value);
    quote.textContent = `${date.format(bar.timestamp)} KST · 시가 ${price(bar.open)} · 고가 ${price(bar.high)} · 저가 ${price(bar.low)} · 종가 ${price(bar.close)} ${data.currency}`;
  }
  showQuote(known.at(-1));
  chart.subscribeAction('onCrosshairChange', ({ x }) => {
    const { dataIndex } = chart.convertFromPixel({ x });
    const bar = bars[Math.max(0, Math.min(dataIndex, bars.length - 1))];
    if (bar) showQuote(bar);
  });
  enableDrawing(chart);
  new ResizeObserver(() => chart.resize()).observe(plot);
  root.querySelector('.chart-k-notes').textContent = notes?.join(' · ') || '';
  status.textContent = `봉 ${known.length}개 · 거래량 · 지지·저항 및 진입·손절·목표선 · 오더블록`;
}

init().catch(() => {
  status.textContent = '차트를 불러오지 못했습니다.';
});
