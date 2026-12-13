package board

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"math"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

// zonePrices is fourteen hourly bars (open, high, low, close) with, in order:
// a bearish order block invalidated before entry, two bullish blocks and a
// bullish gap that stay open, a gap a candle closes through, and a bearish
// block touched and stopped. The last close is 104.7. The values are in
// thousands of KRW, so the board's whole-won display keeps them apart.
var zonePrices = [][4]float64{
	{100, 101, 99, 100},
	{100, 102, 99.8, 101.5},
	{101.5, 101.8, 99, 99.5},
	{99.5, 103, 99.4, 102.5},
	{102.5, 104, 102.4, 103.8},
	{103.8, 106, 103.6, 105.5},
	{105.5, 106, 105, 105.2},
	{105.2, 105.5, 103.8, 104},
	{104, 104.2, 103.4, 103.8},
	{103.8, 104.5, 103.7, 104.4},
	{104.4, 104.9, 104.3, 104.8},
	{104.8, 104.85, 104.1, 104.2},
	{104.2, 105, 104.15, 104.6},
	{104.6, 104.8, 104.4, 104.7},
}

var zoneStart = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// zoneBars turns zonePrices into bars of one step. mirror reflects the prices
// at 100, which turns every support below the close into resistance above it.
func zoneBars(market string, step time.Duration, start time.Time, mirror bool) []chartseries.Bar {
	text := func(v float64) string { return strconv.FormatFloat(math.Round(v*1000), 'f', 0, 64) }
	var out []chartseries.Bar
	for i, p := range zonePrices {
		o, h, l, c := p[0], p[1], p[2], p[3]
		if mirror {
			o, h, l, c = 200-o, 200-l, 200-h, 200-c
		}
		row := chartseries.Row{At: start.Add(time.Duration(i) * step), Venue: "upbit",
			Open: text(o), High: text(h), Low: text(l), Close: text(c), Volume: "1"}
		if market == "kr" {
			row.Venue = "KRX"
		}
		out = append(out, chartseries.Bar{Row: row, End: row.At.Add(step), Complete: true})
	}
	return out
}

// zoneSource answers chart reads by symbol and counts them.
type zoneSource struct {
	mu    sync.Mutex
	bars  map[string][]chartseries.Bar
	fail  map[string]bool
	hang  map[string]bool
	reads map[string]int
}

func (z *zoneSource) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	z.mu.Lock()
	if z.reads == nil {
		z.reads = map[string]int{}
	}
	z.reads[q.Symbol]++
	bars, fail, hang := z.bars[q.Symbol], z.fail[q.Symbol], z.hang[q.Symbol]
	z.mu.Unlock()
	if q.Symbol == "KRW-PANIC" {
		panic("synthetic")
	}
	if hang {
		<-ctx.Done()
		return chartseries.Result{}, ctx.Err()
	}
	if fail {
		return chartseries.Result{}, errors.New("synthetic read failure")
	}
	return chartseries.Result{Source: chartseries.Database, Bars: slices.Clone(bars)}, nil
}

func (z *zoneSource) count(symbol string) int {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.reads[symbol]
}

type zoneMarkets struct {
	mu      sync.Mutex
	markets []string
	err     error
	since   time.Time
	calls   int
}

func (m *zoneMarkets) UpbitMinuteMarkets(_ context.Context, since time.Time, limit int) ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.since, m.calls = since, m.calls+1
	return m.markets[:min(limit, len(m.markets))], m.err
}

func zoneClock(t *testing.T, now time.Time) func(time.Duration) {
	t.Helper()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	return func(d time.Duration) {
		next := now.Add(d)
		nowFunc = func() time.Time { return next }
	}
}

// upbitZones is a board with two readable Upbit markets, KRW-DOWN mirroring
// KRW-UP, and the handler's server for reading the scan itself.
func upbitZones(t *testing.T) (http.Handler, *server, *zoneSource, *zoneMarkets, func(time.Duration)) {
	t.Helper()
	advance := zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	source := &zoneSource{bars: map[string][]chartseries.Bar{
		"KRW-UP":   zoneBars("crypto", time.Hour, zoneStart, false),
		"KRW-DOWN": zoneBars("crypto", time.Hour, zoneStart, true),
	}}
	markets := &zoneMarkets{markets: []string{"KRW-DOWN", "KRW-UP"}}
	var srv *server
	h, err := New(&fixture{}, WithChart(source), WithZoneUpbitMarkets(markets), func(s *server) { srv = s })
	if err != nil {
		t.Fatal(err)
	}
	return h, srv, source, markets, advance
}

func zonePage(t *testing.T, h http.Handler, query string) string {
	t.Helper()
	return request(t, h, "GET", "/zones"+query, false, http.StatusOK)
}

// section cuts one labelled section out of the page.
func section(t *testing.T, body, label string) string {
	t.Helper()
	_, after, found := strings.Cut(body, `<section aria-label="`+label+`">`)
	if !found {
		return ""
	}
	out, _, _ := strings.Cut(after, "</section>")
	return out
}

// zoneLines is the open-zone rows of the page, in order.
func zoneLines(t *testing.T, body string) []string {
	t.Helper()
	_, rows, found := strings.Cut(section(t, body, "열린 구간"), "<tbody>")
	if !found {
		return nil
	}
	parts := strings.Split(html.UnescapeString(rows), "</tr>")
	return parts[:len(parts)-1]
}

func lineWith(lines []string, wants ...string) bool {
	return slices.ContainsFunc(lines, func(line string) bool {
		for _, want := range wants {
			if !strings.Contains(line, want) {
				return false
			}
		}
		return true
	})
}

// The listed zones are the chart payload's own boxes: same bars, same box and
// state, and only the live ones.
func TestZonesMatchTheChartPayload(t *testing.T) {
	h, srv, _, _, _ := upbitZones(t)
	scan := srv.readZones(context.Background(), zoneGroup{"upbit", "1h"})
	if len(scan.Failures) != 0 || scan.Symbols != 2 {
		t.Fatalf("scan = %+v", scan)
	}
	ended := map[string]bool{}
	for _, symbol := range []string{"KRW-UP", "KRW-DOWN"} {
		var poll chartPoll
		body := request(t, h, "GET", "/symbol/chart/data?market=upbit&tf=1h&symbol="+symbol, false, http.StatusOK)
		if err := json.Unmarshal([]byte(body), &poll); err != nil || poll.Data == nil {
			t.Fatalf("chart data: %v %s", err, body)
		}
		var wantOB []jOB
		var wantFVG []jFVG
		for _, box := range poll.Data.OB {
			switch box.State {
			case obStopped, obInvalidated:
				ended[box.State] = true
			case obExpired:
			default:
				wantOB = append(wantOB, box)
			}
		}
		for _, gap := range poll.Data.FVG {
			switch gap.State {
			case "closed_through", "stopped", "inverted_retest":
				ended["fvg"] = true
			default:
				wantFVG = append(wantFVG, gap)
			}
		}
		var gotOB []jOB
		var gotFVG []jFVG
		for _, z := range scan.Zones {
			switch {
			case z.Symbol != symbol:
			case z.OB != nil:
				gotOB = append(gotOB, *z.OB)
			default:
				gotFVG = append(gotFVG, *z.FVG)
			}
		}
		if len(wantOB) == 0 || len(wantFVG) == 0 {
			t.Fatalf("%s fixture has no open box or gap: %+v %+v", symbol, poll.Data.OB, poll.Data.FVG)
		}
		if !reflect.DeepEqual(gotOB, wantOB) {
			t.Errorf("%s order blocks = %+v, want the chart's %+v", symbol, gotOB, wantOB)
		}
		// The payload's JSON has no empty first-contact map entry to lose, so
		// the gaps compare through the same encoding.
		if got, want := asJSON(t, gotFVG), asJSON(t, wantFVG); got != want {
			t.Errorf("%s gaps = %s, want the chart's %s", symbol, got, want)
		}
	}
	for _, state := range []string{obStopped, obInvalidated, "fvg"} {
		if !ended[state] {
			t.Errorf("fixture has no ended zone of kind %q, so exclusion proves nothing", state)
		}
	}

	lines := zoneLines(t, zonePage(t, h, "?market=upbit"))
	link := `href="/symbol/chart?market=upbit&symbol=KRW-UP&tf=1h"`
	// The open bullish block below the close: box, stop, state and distance.
	if !lineWith(lines, "KRW-UP", "오더블록", "상승(지지)", "103,800 – 104,000", "<td>103,400</td>", "미진입", "-0.67%", "0.19%", "104,700", link) {
		t.Errorf("open bullish block missing from %q", lines)
	}
	if !lineWith(lines, "KRW-UP", "FVG", "상승(지지)", "103,000 – 103,600", "상단 접촉", "-1.05%") {
		t.Errorf("open bullish gap missing from %q", lines)
	}
	if !lineWith(lines, "KRW-DOWN", "오더블록", "하락(저항)", "96,000 – 96,200", "+0.73%") {
		t.Errorf("open bearish block missing from %q", lines)
	}
	// The invalidated [100, 101.5] and stopped [104.4, 104.8] blocks and the
	// gap closed through [104, 105] are not listed.
	for _, gone := range []string{"100,000 – 101,500", "104,400 – 104,800", "104,000 – 105,000"} {
		if lineWith(lines, "KRW-UP", "상승(지지)", gone) || lineWith(lines, "KRW-UP", "<td>오더블록</td>", gone) {
			t.Errorf("ended zone %s is listed", gone)
		}
	}
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestZonesFiltersAndSort(t *testing.T) {
	h, _, _, _, _ := upbitZones(t)
	lines := func(query string) []string {
		t.Helper()
		return zoneLines(t, zonePage(t, h, "?market=upbit"+query))
	}
	distances := func(rows []string) []float64 {
		t.Helper()
		var out []float64
		for _, row := range rows {
			cells := strings.Split(row, "<td>")
			text, _, _ := strings.Cut(cells[len(cells)-2], "%")
			n, err := strconv.ParseFloat(text, 64)
			if err != nil {
				t.Fatalf("distance in %q: %v", row, err)
			}
			out = append(out, math.Abs(n))
		}
		return out
	}

	defaults := lines("")
	got := distances(defaults)
	if len(got) < 4 || !slices.IsSorted(got) || got[len(got)-1] > zoneDefaultDistance {
		t.Fatalf("default distances = %v", got)
	}
	// The untouched [99.5, 101.5] block is 3.06% below the close: outside the
	// default, inside 5%.
	if lineWith(defaults, "KRW-UP", "99,500 – 101,500") || !lineWith(lines("&distance=5"), "KRW-UP", "99,500 – 101,500", "-3.06%") {
		t.Error("the distance filter did not decide the far block")
	}
	if near := distances(lines("&distance=0.7")); len(near) == 0 || near[len(near)-1] > 0.7 || len(near) >= len(got) {
		t.Errorf("distance=0.7 rows = %v", near)
	}
	// [103.8, 104] is 0.19% wide.
	if wide := lines("&width=0.5"); lineWith(wide, "103,800 – 104,000") || !lineWith(wide, "103,000 – 103,600") {
		t.Errorf("width=0.5 rows = %q", wide)
	}
	for _, c := range []struct{ query, has, lacks string }{
		{"&direction=bull", "상승(지지)", "하락(저항)"},
		{"&direction=bear", "하락(저항)", "상승(지지)"},
		{"&kind=ob", "<td>오더블록</td>", "<td>FVG</td>"},
		{"&kind=fvg", "<td>FVG</td>", "<td>오더블록</td>"},
	} {
		rows := lines(c.query)
		if !lineWith(rows, c.has) || lineWith(rows, c.lacks) {
			t.Errorf("%s rows = %q", c.query, rows)
		}
	}
	for _, query := range []string{"?distance=-1", "?width=wide", "?distance=NaN", "?market=nyse", "?kind=x", "?direction=up"} {
		request(t, h, "GET", "/zones"+query, false, http.StatusNotFound)
	}
	// The market filter decides which groups are read at all.
	only := section(t, zonePage(t, h, "?market=upbit"), "대상과 조회 시각")
	if strings.Count(only, `<th scope="row">`) != 1 || !strings.Contains(only, "업비트 KRW</th>") {
		t.Errorf("market=upbit sources = %s", only)
	}
	body := zonePage(t, h, "")
	for _, want := range []string{`value="3"`, `value="0.1"`, `<a href="/zones">구간</a>`, "01-02 23:30:00 KST",
		"바이낸스 현물", "차트 봉 읽기가 설정되지 않았습니다", "국내", "저장된 점수 회차가 없습니다"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

func TestZonesShowWhyASymbolCouldNotBeRead(t *testing.T) {
	h, _, source, markets, advance := upbitZones(t)
	markets.markets = []string{"KRW-EMPTY", "KRW-FAIL", "KRW-PANIC", "KRW-SLOW", "KRW-UP"}
	source.fail = map[string]bool{"KRW-FAIL": true}
	source.hang = map[string]bool{"KRW-SLOW": true}
	budget := zoneSymbolBudget
	zoneSymbolBudget = 50 * time.Millisecond
	t.Cleanup(func() { zoneSymbolBudget = budget })

	body := zonePage(t, h, "?market=upbit")
	failures := strings.Split(section(t, body, "읽지 못한 종목"), "</tr>")
	for _, c := range [][2]string{
		{"KRW-EMPTY", "저장 봉이 없습니다"},
		{"KRW-FAIL", "차트 봉을 불러오지 못했습니다"},
		{"KRW-SLOW", "시간 초과"},
		{"KRW-PANIC", "계산하지 못했습니다"},
	} {
		if !lineWith(failures, c[0], c[1]) {
			t.Errorf("%s has no reason %q in %q", c[0], c[1], failures)
		}
		if lineWith(zoneLines(t, body), c[0]) {
			t.Errorf("%s is listed as a zone", c[0])
		}
	}
	if !lineWith(zoneLines(t, body), "KRW-UP") {
		t.Error("a failing symbol removed the readable one")
	}

	markets.err = errors.New("synthetic")
	advance(2 * time.Minute)
	if body := zonePage(t, h, "?market=upbit"); !strings.Contains(body, "업비트 저장 분봉 시장 목록을 불러오지 못했습니다") {
		t.Error("a failing market list has no reason")
	}
}

func TestZonesCacheSharesOneScanForAMinute(t *testing.T) {
	h, _, source, markets, advance := upbitZones(t)
	zonePage(t, h, "?market=upbit")
	if source.count("KRW-UP") != 1 || markets.calls != 1 {
		t.Fatalf("first scan reads = %d, lists = %d", source.count("KRW-UP"), markets.calls)
	}
	if want := nowFunc().Add(-24 * time.Hour); !markets.since.Equal(want) {
		t.Errorf("market list since %v, want %v", markets.since, want)
	}
	// Past the chart's 30 s cache and with other filters: still no new read,
	// and the legend keeps the scan's own time.
	advance(45 * time.Second)
	body := zonePage(t, h, "?market=upbit&distance=1&kind=ob")
	if source.count("KRW-UP") != 1 || markets.calls != 1 || !strings.Contains(body, "01-02 23:30:00 KST") {
		t.Fatalf("cached scan reads = %d, lists = %d", source.count("KRW-UP"), markets.calls)
	}
	advance(61 * time.Second)
	zonePage(t, h, "?market=upbit")
	if source.count("KRW-UP") != 2 || markets.calls != 2 {
		t.Errorf("expired scan reads = %d, lists = %d", source.count("KRW-UP"), markets.calls)
	}
}

// KR and US read the symbols of the newest run's buy and sell boards once each.
func TestZonesBoardUniverse(t *testing.T) {
	zoneClock(t, zoneStart.AddDate(0, 0, 20))
	source := &zoneSource{bars: map[string][]chartseries.Bar{
		"005930": zoneBars("kr", 24*time.Hour, zoneStart, false),
		"000660": zoneBars("kr", 24*time.Hour, zoneStart, false),
	}}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930", Name: "가상전자"}, {Symbol: "005930", Name: "가상전자", RowKind: "add_on"}}
	run.Boards["sell"] = []at.ScoringRow{{Symbol: "000660", Name: "가상반도체"}, {Symbol: "005930", Name: "가상전자"}}
	run.Boards["cash_raising"] = []at.ScoringRow{{Symbol: "999999", Name: "대상 아님"}}
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, WithChart(source), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := zonePage(t, h, "?market=kr&distance=10")
	if source.count("005930") != 1 || source.count("000660") != 1 || source.count("999999") != 0 {
		t.Fatalf("reads = %v", source.reads)
	}
	lines := zoneLines(t, body)
	link := `href="/symbol/chart?market=kr&symbol=005930&tf=1d"`
	if !lineWith(lines, "005930", "가상전자", "<td>1d</td>", "103,800 – 104,000", link) || !lineWith(lines, "000660", "가상반도체") {
		t.Errorf("board symbols missing from %q", lines)
	}
}

// Binance reads its six symbols on 1h and 1d, and one failing symbol keeps its
// reason beside the others.
func TestZonesBinanceUniverseAndCache(t *testing.T) {
	advance := zoneClock(t, time.Date(2025, 12, 13, 10, 0, 0, 0, time.UTC))
	var mu sync.Mutex
	seen := map[string]int{}
	recorded, _ := klineFixtureReader(t)
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		mu.Lock()
		seen[q.Get("symbol")+" "+q.Get("interval")]++
		mu.Unlock()
		if q.Get("symbol") == "SOLUSDT" {
			return &http.Response{StatusCode: 500, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		if q.Get("interval") != "1h" {
			return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("[]")), Request: r}, nil
		}
		klines, err := recorded.ClosedUntil(r.Context(), "BTCUSDT", "1h", nowFunc(), 10)
		if err != nil {
			return nil, err
		}
		var rows [][]any
		for _, k := range klines {
			rows = append(rows, []any{k.Open.UnixMilli(), k.O, k.H, k.L, k.C, k.BaseVolume, k.Close.UnixMilli() - 1})
		}
		body, err := json.Marshal(rows)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(body))), Request: r}, nil
	}))
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: reader}))
	if err != nil {
		t.Fatal(err)
	}
	body := zonePage(t, h, "?market=binance")
	failures := strings.Split(section(t, body, "읽지 못한 종목"), "</tr>")
	if !lineWith(failures, "SOLUSDT", "<td>1h</td>", "바이낸스 현물 봉을 불러오지 못했습니다") ||
		!lineWith(failures, "BTCUSDT", "<td>1d</td>", "저장 봉이 없습니다") || lineWith(failures, "BTCUSDT", "<td>1h</td>") {
		t.Errorf("failures = %q", failures)
	}
	want := map[string]int{}
	for _, symbol := range []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT", "BNBUSDT", "DOGEUSDT"} {
		want[symbol+" 1h"], want[symbol+" 1d"] = 1, 1
	}
	if !reflect.DeepEqual(seen, want) {
		t.Fatalf("kline reads = %v", seen)
	}
	advance(45 * time.Second)
	zonePage(t, h, "?market=binance")
	mu.Lock()
	defer mu.Unlock()
	if !reflect.DeepEqual(seen, want) {
		t.Errorf("a cached scan read again: %v", seen)
	}
}

// A daily bar dated today is still forming: the distance and the shown close
// come from the previous day, the newest bar the order block rule reads. The
// chart's own KR daily close time (00:00 of the bar's day) does not say so.
func TestZonesLastClosedCloseSkipsTodaysDailyBar(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
	zoneClock(t, start.AddDate(0, 0, len(zonePrices)-1).Add(11*time.Hour))
	source := &zoneSource{bars: map[string][]chartseries.Bar{"005930": zoneBars("kr", 24*time.Hour, start, false)}}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930", Name: "가상전자"}}
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, WithChart(source), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	lines := zoneLines(t, zonePage(t, h, "?market=kr&distance=10"))
	if !lineWith(lines, "005930", "104,600 (2026-01-14 봉)") || lineWith(lines, "104,700") {
		t.Errorf("rows = %q", lines)
	}
}
