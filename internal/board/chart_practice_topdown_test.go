package board

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
)

type topDownMemory struct {
	practiceMemory
	plans      []predictions.TopDownPracticeRow
	dailyReads int
}

func (m *topDownMemory) InsertTopDownPractice(_ context.Context, row predictions.TopDownPracticeRow) error {
	row.ID, row.SavedAt = int64(len(m.plans)+1), nowFunc()
	m.plans = append(m.plans, row)
	return nil
}

func (m *topDownMemory) ListTopDownPractice(_ context.Context, owner, market, symbol string, beforeID int64, limit int) ([]predictions.TopDownPracticeRow, error) {
	var rows []predictions.TopDownPracticeRow
	for i := len(m.plans) - 1; i >= 0 && len(rows) < limit; i-- {
		row := m.plans[i]
		if row.OwnerEmail == owner && row.Market == market && row.Symbol == symbol && (beforeID == 0 || row.ID < beforeID) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func topDownTestHandler(t *testing.T) (http.Handler, *topDownMemory, string) {
	t.Helper()
	trigger := topDownTriggerBar()
	candles := map[string][][]any{}
	for _, tf := range []string{"1h", "4h", "1d"} {
		step := chartMarketStep("binance", tf)
		at := trigger.At.Truncate(step)
		for i := -14; i < 5; i++ {
			start := at.Add(time.Duration(i) * step)
			o, h, l, c := "101", "102", "100", "101"
			switch {
			case tf == "1h" && i == 1:
				h, l = "106", "98"
			case i > 0 || (i == 0 && tf != "1h"):
				h = "9999"
			}
			candles[tf] = append(candles[tf], []any{start.UnixMilli(), o, h, l, c, "12", start.Add(step).UnixMilli() - 1})
		}
	}
	mem := &topDownMemory{}
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		interval := r.URL.Query().Get("interval")
		if interval == "1d" {
			mem.dailyReads++
		}
		raw, err := json.Marshal(candles[interval])
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
	}))
	nowFunc = func() time.Time { return trigger.End.Add(3 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: reader}), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	q := url.Values{"td_htf": {"1d"}, "td_zone_tf": {"4h"}, "td_trigger_tf": {"1h"},
		"start": {trigger.End.In(kst).Format(practiceDateTime)}}
	return h, mem, topDownURL("binance", "BTCUSDT", "1h", "start") + "&" + q.Encode()
}

func postTopDown(t *testing.T, h http.Handler, action string, values url.Values, status int) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, action, strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://"+r.Host)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s returned %d, want %d: %.3500s", action, w.Code, status, w.Body.String())
	}
	return w
}

func topDownFormAction(t *testing.T, body string) string {
	t.Helper()
	match := regexp.MustCompile(`class="chart-pos-form top-down-form" method="post" action="([^"]+)"`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatal("top-down form not found")
	}
	return html.UnescapeString(match[1])
}

func TestTopDownPracticeChartAndJournal(t *testing.T) {
	raw, mem, start := topDownTestHandler(t)
	h := withOperator(raw, "OP@example.com")
	live := request(t, h, http.MethodGet, chartLink("binance", "BTCUSDT", "4h"), false, http.StatusOK)
	setup := request(t, h, http.MethodGet, practicePageLink(t, live, "하향식 연습"), false, http.StatusOK)
	requireText(t, setup, `name="td_htf"`, `name="td_zone_tf"`, `<option selected>4h</option>`, `name="td_trigger_tf"`, "연습 기록")
	for _, wrong := range []string{
		strings.Replace(start, "td_htf=1d", "td_htf=1w", 1),
		strings.Replace(start, "td_zone_tf=4h", "td_zone_tf=1h", 1),
		strings.Replace(start, "td_trigger_tf=1h", "td_trigger_tf=1d", 1),
	} {
		page := request(t, h, http.MethodGet, wrong, false, http.StatusUnprocessableEntity)
		rejectText(t, page, "chart-data")
	}

	assertCutoff := func(body, tf string, last time.Time) {
		t.Helper()
		rejectText(t, body, "9999", "data-data-url", "관찰 결과")
		d := chartJSON(t, body)
		if d.TF != tf || d.LastT != last.Unix() {
			t.Fatalf("replay tf=%s last=%v, want %s %v", d.TF, time.Unix(d.LastT, 0), tf, last)
		}
		for _, b := range d.Bars {
			if b.T > last.Unix() {
				t.Errorf("future bar leaked: %+v", b)
			}
		}
	}
	trigger := topDownTriggerBar()
	trendPage := request(t, h, http.MethodGet, start, false, http.StatusOK)
	requireText(t, trendPage, "1. 상위 추세", `name="td_htf_trend"`)
	assertCutoff(trendPage, "1d", trigger.At.Truncate(24*time.Hour).Add(-24*time.Hour))
	trendAction := topDownFormAction(t, trendPage)
	invalidTrend := postTopDown(t, h, trendAction, url.Values{"td_htf_trend": {"flat"}}, http.StatusUnprocessableEntity)
	requireText(t, invalidTrend.Body.String(), "상위 추세를 고르세요.")
	values := validTopDownValues()
	values.Set("td_htf_trend", "range")
	zonePage := postTopDown(t, h, trendAction, values, http.StatusOK).Body.String()
	requireText(t, zonePage, "2. 중간 구간", `name="td_zone_start_t"`)
	assertCutoff(zonePage, "4h", trigger.At.Add(-4*time.Hour))

	zoneAction := topDownFormAction(t, zonePage)
	values.Set("td_zone_end_t", practiceBarTime(trigger))
	badZone := postTopDown(t, h, zoneAction, values, http.StatusUnprocessableEntity).Body.String()
	requireText(t, badZone, "두 꼭짓점")
	assertCutoff(badZone, "4h", trigger.At.Add(-4*time.Hour))
	values.Set("td_zone_end_t", strconv.FormatInt(trigger.At.Add(-4*time.Hour).Unix(), 10))

	triggerPage := postTopDown(t, h, zoneAction, values, http.StatusOK).Body.String()
	requireText(t, triggerPage, "3. 하위 신호와 계획", `name="td_trigger_mark"`, "100–102", "겹친 근거")
	assertCutoff(triggerPage, "1h", trigger.At)

	saveAction := topDownFormAction(t, triggerPage)
	values.Set("td_target", "103")
	values.Set("td_target2", "105")
	values.Add("td_evidence", "other")
	values.Set("td_evidence_other", "시험용 근거")
	unmarked := postTopDown(t, h, saveAction, values, http.StatusUnprocessableEntity).Body.String()
	requireText(t, unmarked, "1.5R 미만", "손익분기 승률 50%", "손익분기 승률 33.333333%")
	assertCutoff(unmarked, "1h", trigger.At)
	if len(mem.plans) != 0 {
		t.Fatal("saved without marking trigger")
	}

	values.Set("td_trigger_mark", practiceBarTime(trigger))
	saved := postTopDown(t, h, saveAction, values, http.StatusSeeOther)
	if len(mem.plans) != 1 || len(mem.plans[0].Evidence) != 3 || mem.plans[0].OwnerEmail != "op@example.com" ||
		mem.plans[0].EvidenceOther != "시험용 근거" || mem.plans[0].Note != "계획 메모" || !mem.plans[0].TriggerAt.Equal(trigger.At) {
		t.Fatalf("saved plan = %+v", mem.plans)
	}
	journal := saved.Header().Get("Location")
	result := request(t, h, http.MethodGet, journal, false, http.StatusOK)
	requireText(t, result, "3개", "시험용 근거", "계획 메모", "판단 횡보 · 감지 횡보", "일치", "1차 103 (1R)",
		"같은 봉에서 순서 불명", "체결 101", "-1.00R", `data-top-down-trigger="`+practiceBarTime(trigger)+`"`)
	if last := chartJSON(t, result).LastT; last <= trigger.At.Unix() {
		t.Fatalf("post-submit result chart is still truncated at %d", last)
	}
	other := request(t, withOperator(raw, "other@example.com"), http.MethodGet, journal, false, http.StatusOK)
	requireText(t, other, "저장한 하향식 연습이 없습니다.")
	rejectText(t, other, "계획 메모", "chart-data")
}

func TestTopDownLiveRiskRewardPreview(t *testing.T) {
	h, _, _ := topDownTestHandler(t)
	values := validTopDownValues()
	values.Set("market", "binance")
	values.Set("td_target", "103")
	values.Set("td_target2", "105")
	page := postTopDown(t, h, "/symbol/chart/risk-reward", values, http.StatusOK).Body.String()
	requireText(t, page, `class="chart-note chart-line-err">1차 목표 · 1R · 손익분기 승률 50% · 1.5R 미만`,
		`class="chart-note">2차 목표 · 2R · 손익분기 승률 33.333333%`)
}

func TestTopDownRiskPreviewKeepsValidFirstTargetDuringEditing(t *testing.T) {
	rows := topDownRiskPreview("binance", "bull", "101", "99", "103", ".")
	if len(rows) != 1 || rows[0].Number != 1 || !rows[0].Low {
		t.Fatalf("expected first target while second is incomplete: %+v", rows)
	}
	if rows := topDownRiskPreview("binance", "", "101", "99", "103", ""); len(rows) != 0 {
		t.Fatalf("preview assumed an unselected direction: %+v", rows)
	}
}

func TestTopDownPracticeAtPhoneWidth(t *testing.T) {
	chrome := os.Getenv("BOARD_TEST_CHROME")
	if chrome == "" {
		t.Skip("set BOARD_TEST_CHROME to a headless browser command that dumps the DOM")
	}
	raw, _, _ := topDownTestHandler(t)
	h := withOperator(raw, "op@example.com")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/top-down-probe.js":
			w.Header().Set("Content-Type", "text/javascript")
			_, _ = w.Write([]byte(topDownBrowserProbe))
		case "/probe-zone", "/probe-trigger":
			stage := "trend"
			if r.URL.Path == "/probe-trigger" {
				stage = "zone"
			}
			q := url.Values{"td": {stage}, "tf": {"1h"}, "market": {"binance"}, "symbol": {"BTCUSDT"},
				"td_htf": {"1d"}, "td_zone_tf": {"4h"}, "td_trigger_tf": {"1h"},
				"cutoff": {strconv.FormatInt(topDownTriggerBar().End.Unix(), 10)}}
			values := validTopDownValues()
			values.Del("td_evidence")
			post := httptest.NewRequest("POST", "http://"+r.Host+"/symbol/chart/practice?"+q.Encode(),
				strings.NewReader(values.Encode()))
			post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			post.Header.Set("Origin", "http://"+r.Host)
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, post)
			for key, values := range rec.Header() {
				w.Header()[key] = values
			}
			w.WriteHeader(rec.Code)
			_, _ = w.Write([]byte(strings.Replace(rec.Body.String(), "<head>", `<head><script src="/top-down-probe.js"></script>`, 1)))
		default:
			h.ServeHTTP(w, r)
		}
	}))
	defer server.Close()

	for _, stage := range []string{"zone", "trigger"} {
		t.Run(stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, chrome, "--headless", "--no-first-run", "--disable-gpu",
				"--user-data-dir="+filepath.Join(t.TempDir(), "chrome"), "--window-size=390,844",
				"--virtual-time-budget=4000", "--dump-dom", server.URL+"/probe-"+stage)
			dom, err := cmd.Output()
			if err != nil {
				var exit *exec.ExitError
				if errors.As(err, &exit) {
					t.Logf("browser stderr: %s", exit.Stderr)
				}
				t.Fatalf("headless browser: %v", err)
			}
			const result = `data-top-down-probe="`
			match := regexp.MustCompile(result + `([^"]+)"`).FindSubmatch(dom)
			if len(match) != 2 || string(match[1]) != stage+" verified" {
				t.Fatalf("browser probe %s: %q; DOM %.1200s", stage, match, dom)
			}
			t.Log(string(match[1]) + " at phone width")
		})
	}
}

const topDownBrowserProbe = `
const report = (message) => { document.documentElement.dataset.topDownProbe = message; };
window.addEventListener('error', ({message}) => report(message));
let chart, candleSeries;
let paintedBox = false, undefinedLabel = false;
const originalFillText = CanvasRenderingContext2D.prototype.fillText;
const originalStrokeRect = CanvasRenderingContext2D.prototype.strokeRect;
CanvasRenderingContext2D.prototype.fillText = function(text, ...args) {
  if (String(text) === 'undefined') undefinedLabel = true;
  return originalFillText.call(this, text, ...args);
};
CanvasRenderingContext2D.prototype.strokeRect = function(...args) {
  paintedBox = true;
  return originalStrokeRect.apply(this, args);
};
Object.defineProperty(window, 'LightweightCharts', {configurable: true, set(library) {
  const instrumented = {...library, createChart(holder, options) {
    chart = library.createChart(holder, options);
    const add = chart.addCandlestickSeries.bind(chart);
    chart.addCandlestickSeries = (opts) => (candleSeries = add(opts));
    return chart;
  }};
  Object.defineProperty(window, 'LightweightCharts', {value: instrumented});
}});
window.addEventListener('load', async () => {
  const root = document.querySelector('.chart-top-down');
  const form = root?.querySelector('form');
  const canvas = root?.querySelector('.chart-canvas');
  const stage = form?.dataset.stage;
  const expect = (condition, message) => { if (!condition) throw new Error(message); };
  const sleep = (ms) => new Promise((resolve) => setTimeout(resolve, ms));
  try {
    await sleep(80);
    expect(innerWidth <= 400 && document.documentElement.scrollWidth <= innerWidth,
      'horizontal overflow or viewport too wide: ' + innerWidth + '/' + document.documentElement.scrollWidth);
    expect(canvas?.querySelector('canvas') && chart && candleSeries, 'missing candlestick canvas');
    const bars = JSON.parse(root.querySelector('.chart-data').textContent).bars;
    const tap = async (bar, price) => {
      const rect = canvas.getBoundingClientRect();
      const clientX = rect.left + chart.timeScale().timeToCoordinate(bar.t);
      const clientY = rect.top + candleSeries.priceToCoordinate(price);
      const event = {pointerType: 'touch', clientX, clientY};
      canvas.dispatchEvent(new PointerEvent('pointerdown', event));
      canvas.dispatchEvent(new PointerEvent('pointerup', event));
      await sleep(80);
    };
    const field = (name) => form.elements.namedItem('td_' + name);
    if (stage === 'zone') {
      const first = bars.at(-4), last = bars.at(-2);
      await tap(first, 102);
      await tap(last, 100);
      expect(field('zone_start_t').value === String(first.t) && field('zone_end_t').value === String(last.t),
        'zone taps were not recorded');
      expect(Number(field('zone_start_p').value) > Number(field('zone_end_p').value), 'box prices were not captured');
      expect(paintedBox && !undefinedLabel, 'zone must render a box without an undefined canvas label');
    } else {
      expect(stage === 'trigger', 'missing trigger form');
      await tap(bars.at(-1), 101);
      expect(field('trigger_mark').checked, 'trigger tap was not recorded');
      field('entry').focus();
      await tap(bars.at(-2), 101);
      expect(Number(field('entry').value) === 101, 'entry was not drawn from the chart');
      for (const [key, value] of Object.entries({direction: 'bull', stop: '99', target: '103', target2: '105'})) {
        field(key).value = value;
        field(key).dispatchEvent(new Event('input', {bubbles: true}));
      }
      form.querySelector('[value="htf_trend_agrees"]').click();
      form.querySelector('[value="order_block"]').click();
      expect(form.querySelector('output').value === '2', 'wrong live evidence count');
      for (let retry = 0; retry < 20 && !form.querySelector('.top-down-risk').textContent.includes('1.5R 미만'); retry++) {
        await sleep(80);
      }
      const risk = form.querySelector('.top-down-risk');
      expect(risk.querySelector('.chart-line-err')?.textContent.includes('50%') && risk.textContent.includes('2R'),
        'live risk preview did not show both targets and the warning');
    }
    report(stage + ' verified');
  } catch (error) {
    report(error.message);
  }
});
`

func TestTopDownSavesFullLengthKoreanNotes(t *testing.T) {
	raw, mem, _ := topDownTestHandler(t)
	h := withOperator(raw, "op@example.com")
	trigger := topDownTriggerBar()
	q := url.Values{"td": {"trigger"}, "tf": {"1h"}, "market": {"binance"}, "symbol": {"BTCUSDT"},
		"td_htf": {"1d"}, "td_zone_tf": {"4h"}, "td_trigger_tf": {"1h"},
		"cutoff": {strconv.FormatInt(trigger.End.Unix(), 10)}}
	values := validTopDownValues()
	values.Set("td_trigger_mark", practiceBarTime(trigger))
	values.Set("td_note", strings.Repeat("메", 500))
	values.Add("td_evidence", "other")
	values.Set("td_evidence_other", strings.Repeat("근", 200))
	postTopDown(t, h, "/symbol/chart/practice?"+q.Encode(), values, http.StatusSeeOther)
	if len(mem.plans) != 1 || mem.plans[0].Note != values.Get("td_note") || mem.plans[0].EvidenceOther != values.Get("td_evidence_other") {
		t.Fatal("full-length text did not round-trip")
	}
}

func TestTopDownJournalPagesAndReusesClosedDailyCandles(t *testing.T) {
	raw, mem, _ := topDownTestHandler(t)
	h := withOperator(raw, "op@example.com")
	for i := 1; i <= 25; i++ {
		row := tdTestRow()
		row.TriggerAt = topDownTriggerBar().At.Add(-time.Duration(i%12) * time.Hour)
		row.HTFTrend, row.OwnerEmail, row.Note = "range", "op@example.com", fmt.Sprintf("stored-plan-%03d", i)
		if err := mem.InsertTopDownPractice(context.Background(), row); err != nil {
			t.Fatal(err)
		}
	}
	journal := topDownURL("binance", "BTCUSDT", "1h", "journal")
	first := request(t, h, "GET", journal, false, http.StatusOK)
	if got := strings.Count(first, "stored-plan-"); got != 10 || mem.dailyReads != 1 {
		t.Fatalf("first page listed %d plans and made %d daily requests, want 10 and 1", got, mem.dailyReads)
	}
	requireText(t, first, "stored-plan-025", "stored-plan-016")
	rejectText(t, first, "stored-plan-015")
	second := request(t, h, "GET", practicePageLink(t, first, "이전 기록"), false, http.StatusOK)
	requireText(t, second, "stored-plan-015", "stored-plan-006", "before=16&amp;record=8")
	rejectText(t, second, "stored-plan-016", "stored-plan-005")
	if mem.dailyReads != 2 {
		t.Fatalf("second page repeated daily reads: %d total", mem.dailyReads)
	}
	third := request(t, h, "GET", practicePageLink(t, second, "이전 기록"), false, http.StatusOK)
	requireText(t, third, "stored-plan-001")
	rejectText(t, third, "이전 기록")
	id := mem.plans[7].ID
	selected := request(t, h, "GET", journal+"&before=16&record="+strconv.FormatInt(id, 10), false, http.StatusOK)
	requireText(t, selected, `data-top-down-trigger="`+practiceBarTime(chartBar{At: mem.plans[7].TriggerAt})+`"`)
}

func TestTopDownZoneCanEndAtTriggerClose(t *testing.T) {
	raw, _, start := topDownTestHandler(t)
	h := withOperator(raw, "op@example.com")
	address, err := url.Parse(start)
	if err != nil {
		t.Fatal(err)
	}
	q := address.Query()
	cutoff := topDownTriggerBar().At
	q.Set("start", cutoff.In(kst).Format(practiceDateTime))
	address.RawQuery = q.Encode()
	trend := request(t, h, "GET", address.String(), false, http.StatusOK)
	values := validTopDownValues()
	zone := postTopDown(t, h, topDownFormAction(t, trend), values, http.StatusOK).Body.String()
	end := cutoff.Add(-4 * time.Hour).Unix()
	if data := chartJSON(t, zone); data.LastT != end {
		t.Fatalf("last zone bar = %d, want %d for the bar closing at %s", data.LastT, end, cutoff)
	}
	values.Set("td_zone_end_t", strconv.FormatInt(end, 10))
	triggerPage := postTopDown(t, h, topDownFormAction(t, zone), values, http.StatusOK).Body.String()
	requireText(t, triggerPage, "3. 하위 신호와 계획")
	if data := chartJSON(t, triggerPage); data.LastT != cutoff.Add(-time.Hour).Unix() {
		t.Fatalf("lower chart last bar = %d", data.LastT)
	}
}

func TestTopDownJournalShowsPracticePlatform(t *testing.T) {
	raw, mem, _ := topDownTestHandler(t)
	h := withOperator(raw, "op@example.com")
	row := tdTestRow()
	row.TriggerAt = topDownTriggerBar().At
	row.OwnerEmail = "op@example.com"
	row.Note = "older row"
	if err := mem.InsertTopDownPractice(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	row.Platform = new("tradingview_paper")
	row.Note = "tagged row"
	if err := mem.InsertTopDownPractice(context.Background(), row); err != nil {
		t.Fatal(err)
	}
	page := request(t, h, "GET", topDownURL("binance", "BTCUSDT", "1h", "journal"), false, http.StatusOK)
	requireText(t, page, "플랫폼 tradingview_paper", "older row", "tagged row")
	if got := strings.Count(page, "플랫폼 "); got != 1 {
		t.Fatalf("platform labels = %d, want one for the tagged row", got)
	}
}

type topDownJournalKlines struct {
	indicatorBinanceSource
	shared, history []binancepublic.Kline
	historyReads    int
}

func (s *topDownJournalKlines) ClosedUntil(_ context.Context, _, tf string, _ time.Time, count int) ([]binancepublic.Kline, error) {
	if tf != "1h" {
		return nil, nil
	}
	if count == 5 {
		s.historyReads++
		return s.history, nil
	}
	return s.shared, nil
}

func TestTopDownJournalReadsClosedDeadlineHistory(t *testing.T) {
	row := tdTestRow()
	row.ID, row.OwnerEmail = 1, "op@example.com"
	end := topdown.ObservationEnd(row)
	klines := func(bars ...chartBar) []binancepublic.Kline {
		var out []binancepublic.Kline
		for _, b := range bars {
			out = append(out, binancepublic.Kline{Open: b.At, Close: b.End, O: b.OpenS, H: b.HighS, L: b.LowS, C: b.CloseS})
		}
		return out
	}
	bars := klines(tdTestBar(0, "102", "104", "100", "103"), tdTestBar(1, "103", "104", "102", "103"),
		tdTestBar(2, "103", "104", "102", "103"), tdTestBar(3, "103", "104", "102", "103"), tdTestBar(4, "98", "100", "97", "99"))
	for _, tc := range []struct {
		name    string
		now     time.Time
		history []binancepublic.Kline
		reads   int
		want    string
	}{
		{"closed deadline", end, bars, 1, "stopped"},
		{"open deadline", end.Add(-time.Hour), bars, 0, "pending"},
		{"internal gap", end, append(append([]binancepublic.Kline(nil), bars[:2]...), bars[3:]...), 1, "unavailable"},
		{"missing deadline candle", end, bars[:4], 1, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := &topDownJournalKlines{shared: bars[:2], history: tc.history}
			s := server{binance: source}
			mem := &topDownMemory{plans: []predictions.TopDownPracticeRow{row}}
			v := chartView{Market: row.Market, Symbol: row.Symbol, TopDown: &topDownView{}}
			s.loadTopDownJournal(context.Background(), mem, &v, row.OwnerEmail, tc.now, "other")
			if source.historyReads != tc.reads || len(v.TopDown.Records) != 1 || v.TopDown.Records[0].Result.Key != tc.want {
				t.Fatalf("history reads = %d, records = %+v, want %d reads and %s", source.historyReads, v.TopDown.Records, tc.reads, tc.want)
			}
		})
	}
}

// topDownWindowKlines serves whole series by cutoff and count, as Binance does,
// and counts every trigger timeframe read other than the shared window.
type topDownWindowKlines struct {
	indicatorBinanceSource
	series      map[string][]binancepublic.Kline
	history     func([]binancepublic.Kline) ([]binancepublic.Kline, error)
	sharedCount int
	extraReads  int
}

func (s *topDownWindowKlines) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	rows, err := indicatorBinanceSource{klines: s.series[tf]}.ClosedUntil(ctx, symbol, tf, cutoff, count)
	if tf == "4h" && count != s.sharedCount {
		s.extraReads++
		if s.history != nil {
			return s.history(rows)
		}
	}
	return rows, err
}

func TestTopDownJournalReadsOlderTriggerHistory(t *testing.T) {
	trigger := tdTestRow().TriggerAt
	series := func(tf string, spike time.Time) []binancepublic.Kline {
		var out []binancepublic.Kline
		step := chartMarketStep("binance", tf)
		for at := trigger.AddDate(0, 0, -30); at.Before(trigger.AddDate(0, 0, 30)); at = at.Add(step) {
			high := "102"
			if at.Equal(spike) {
				high = "108"
			}
			out = append(out, binancepublic.Kline{Open: at, Close: at.Add(step), O: "101", H: high, L: "100", C: "101"})
		}
		return out
	}
	empty := func([]binancepublic.Kline) ([]binancepublic.Kline, error) { return nil, nil }
	failed := func(rows []binancepublic.Kline) ([]binancepublic.Kline, error) {
		return rows, errors.New("history read failed")
	}
	for _, tc := range []struct {
		name            string
		daysAgo, candle int
		spike           time.Time
		history         func([]binancepublic.Kline) ([]binancepublic.Kline, error)
		reads           int
		result, grade   string
	}{
		{"open deadline", 20, 180, time.Time{}, nil, 1, "관찰 중", "일치"},
		{"open deadline with target reached", 20, 180, trigger.Add(20 * time.Hour), nil, 1, "1·2차 익절", "일치"},
		{"open deadline in shared window", 2, 180, time.Time{}, nil, 0, "관찰 중", "일치"},
		{"closed deadline", 20, 4, time.Time{}, nil, 1, "관찰 기한 종료", "일치"},
		{"empty history", 20, 180, time.Time{}, empty, 1, "봉 자료 부족", "자료 부족"},
		{"failed history", 20, 180, time.Time{}, failed, 1, "봉 자료 부족", "자료 부족"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := tdTestRow()
			row.ZoneTF, row.TriggerTF, row.Deadline = "12h", "4h", tc.candle
			row.HTFTrend, row.OwnerEmail = "range", "op@example.com"
			source := &topDownWindowKlines{history: tc.history,
				series:      map[string][]binancepublic.Kline{"4h": series("4h", tc.spike), "1d": series("1d", time.Time{})},
				sharedCount: topdown.BinanceCount("4h", topdown.MarketDays("binance", "4h"))}
			nowFunc = func() time.Time { return trigger.AddDate(0, 0, tc.daysAgo) }
			t.Cleanup(func() { nowFunc = time.Now })
			mem := &topDownMemory{plans: []predictions.TopDownPracticeRow{row}}
			h, err := New(&fixture{}, WithBinance(source), WithChartPractice(mem))
			if err != nil {
				t.Fatal(err)
			}
			page := request(t, withOperator(h, row.OwnerEmail), http.MethodGet,
				topDownURL("binance", "BTCUSDT", "4h", "journal"), false, http.StatusOK)
			if source.extraReads != tc.reads {
				t.Fatalf("history reads = %d, want %d", source.extraReads, tc.reads)
			}
			requireText(t, page, "<td>"+tc.result+"<br>", "<br>"+tc.grade+"</td>")
			mark := `data-top-down-trigger="` + practiceBarTime(chartBar{At: trigger}) + `"`
			if tc.grade == "자료 부족" {
				rejectText(t, page, mark, "chart-data")
			} else {
				requireText(t, page, mark, "chart-data")
			}
		})
	}
}
