package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"os"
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
	mu      sync.Mutex
	bars    map[string][]chartseries.Bar
	reasons map[string][]string
	fail    map[string]bool
	hang    map[string]bool
	reads   map[string]int
}

func (z *zoneSource) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	z.mu.Lock()
	if z.reads == nil {
		z.reads = map[string]int{}
	}
	z.reads[q.Symbol]++
	bars, fail, hang := z.bars[q.Symbol], z.fail[q.Symbol], z.hang[q.Symbol]
	reasons := z.reasons[q.Symbol]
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
	return chartseries.Result{Source: chartseries.Database, Bars: slices.Clone(bars), Reasons: reasons}, nil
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

type zoneStore struct {
	*zoneSource
	*zoneMarkets
}

func zoneStored(source *zoneSource) Option {
	return WithZoneStore(zoneStore{source, &zoneMarkets{}})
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
	h, err := New(&fixture{}, WithChart(source), WithZoneStore(zoneStore{source, markets}), func(s *server) { srv = s })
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
		"바이낸스 현물", "바이낸스 봉 읽기가 설정되지 않았습니다", "국내", "저장된 점수 회차가 없습니다"} {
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

	// A failed coverage read leaves priced bars that are all partial.
	partial := zoneBars("crypto", time.Hour, zoneStart, false)
	for i := range partial {
		partial[i].Expected, partial[i].Complete = 60, false
	}
	source.bars["KRW-NOCOVER"] = partial
	source.reasons = map[string][]string{"KRW-NOCOVER": {"coverage_unavailable"}}
	markets.markets = []string{"KRW-NOCOVER"}
	advance(2 * time.Minute)
	body = zonePage(t, h, "?market=upbit")
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "KRW-NOCOVER", "업비트 분봉 수집 범위 확인 불가") {
		t.Errorf("partial bars lost the coverage reason: %q", section(t, body, "읽지 못한 종목"))
	}

	markets.err = errors.New("synthetic")
	advance(4 * time.Minute)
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
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, WithChart(source), zoneStored(source), withTestLatest(run))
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
	// Read once: the scan asks from several goroutines at a time.
	recorded, err := os.ReadFile("../providers/binancepublic/testdata/klines_btcusdt_1h.json")
	if err != nil {
		t.Fatal(err)
	}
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
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(recorded)), Request: r}, nil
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

// A daily bar is closed for the FVG rule at its own end and for the order block
// rule 24 hours after it starts. Each row measures from the last bar its own
// rule has seen.
func TestZonesDailyReferenceCloseFollowsEachRule(t *testing.T) {
	for _, m := range []struct {
		market, symbol string
		start          time.Time
		length         time.Duration // start to the bar's own end
	}{
		{"kr", "005930", time.Date(2026, 1, 2, 0, 0, 0, 0, kst), 20 * time.Hour},
		{"us", "AAPL", time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), 21 * time.Hour},
	} {
		today := m.start.AddDate(0, 0, len(zonePrices)-1)
		for _, c := range []struct {
			name    string
			now     time.Time
			ob, fvg string // the reference close's bar date
		}{
			{"forming", today.Add(m.length - time.Second), "01-14", "01-14"},
			{"ended", today.Add(m.length), "01-14", "01-15"},
			{"next day", today.Add(24 * time.Hour), "01-15", "01-15"},
		} {
			t.Run(m.market+" "+c.name, func(t *testing.T) {
				h := dailyZones(t, m.market, m.symbol, m.start, m.length, c.now, zonePrices)
				lines := zoneLines(t, zonePage(t, h, "?distance=10&market="+m.market))
				for kind, want := range map[string]string{"<td>오더블록</td>": c.ob, "<td>FVG</td>": c.fvg} {
					var rows []string
					for _, line := range lines {
						if strings.Contains(line, kind) {
							rows = append(rows, line)
						}
					}
					if len(rows) == 0 {
						t.Fatalf("no %s row in %q", kind, lines)
					}
					for _, row := range rows {
						if !strings.Contains(row, "(2026-"+want+" 봉)") {
							t.Errorf("%s row does not measure from %s: %q", kind, want, row)
						}
					}
				}
			})
		}
	}
}

// Today's bar has no prices. After the session close the gap rule has ended it
// and skips it, so the gaps are not known to be open; the order block rule has
// not ended it yet.
func TestZonesDropGapsWhenTheEndedDailyBarIsUnreadable(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
	today := start.AddDate(0, 0, len(zonePrices)-1)
	h := dailyZones(t, "kr", "005930", start, 20*time.Hour, today.Add(21*time.Hour), zonePrices, func(bars []chartseries.Bar) {
		last := &bars[len(bars)-1]
		last.Open, last.High, last.Low, last.Close = "", "", "", ""
	})
	body := zonePage(t, h, "?market=kr&distance=10")
	lines := zoneLines(t, body)
	if !lineWith(lines, "<td>오더블록</td>") || lineWith(lines, "<td>FVG</td>") {
		t.Errorf("rows = %q, want order blocks and no gap", lines)
	}
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "005930", "확인되지 않은 봉") {
		t.Errorf("no reason for the dropped gaps: %q", section(t, body, "읽지 못한 종목"))
	}
}

// Today's candle ends the bullish block at 103,800–104,000. Until the order
// block rule counts that candle the block is listed as open, measured from the
// previous close; then it is gone.
func TestZonesOrderBlockEndsWithItsOwnClose(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
	today := start.AddDate(0, 0, len(zonePrices)-1)
	prices := slices.Clone(zonePrices)
	prices[len(prices)-1] = [4]float64{104.6, 104.8, 102, 102.5}
	blocks := func(now time.Time) []string {
		h := dailyZones(t, "kr", "005930", start, 20*time.Hour, now, prices)
		return zoneLines(t, zonePage(t, h, "?market=kr&distance=10&kind=ob&direction=bull"))
	}
	before := blocks(today.Add(21 * time.Hour))
	if len(before) == 0 {
		t.Fatal("no open block before the rule counts today's candle")
	}
	for _, row := range before {
		if !strings.Contains(row, "104,600") || strings.Contains(row, "102,500") {
			t.Errorf("block measured from a close its state has not seen: %q", row)
		}
	}
	if !lineWith(before, "103,800 – 104,000") {
		t.Fatalf("the block is not listed before the rule counts today's candle: %q", before)
	}
	if after := blocks(today.Add(24 * time.Hour)); lineWith(after, "103,800 – 104,000") {
		t.Errorf("the ended block is still listed: %q", after)
	}
}

// coveredBars is the fixture with every hour proven complete.
func coveredBars() []chartseries.Bar {
	bars := zoneBars("crypto", time.Hour, zoneStart, false)
	for i := range bars {
		bars[i].Expected = 60
	}
	return bars
}

// A failed coverage read is shown beside the rows it left standing: here the
// unproven hour comes before every box formed.
func TestZonesWarnWhenCoverageCouldNotBeRead(t *testing.T) {
	h, _, source, markets, _ := upbitZones(t)
	bars := coveredBars()
	bars[0].Complete = false
	source.bars["KRW-MIXED"] = bars
	source.reasons = map[string][]string{"KRW-MIXED": {"coverage_unavailable"}}
	markets.markets = []string{"KRW-MIXED", "KRW-UP"}
	lines := zoneLines(t, zonePage(t, h, "?market=upbit&distance=10"))
	mixed := 0
	for _, line := range lines {
		warned := strings.Contains(line, "업비트 분봉 수집 범위 확인 불가")
		if !strings.Contains(line, "KRW-MIXED") {
			if warned {
				t.Errorf("a fully covered symbol is warned: %q", line)
			}
			continue
		}
		mixed++
		if !warned || !strings.Contains(line, "104,700") {
			t.Errorf("row = %q, want the close and the warning", line)
		}
	}
	if mixed == 0 {
		t.Fatalf("no row for the mixed symbol: %q", lines)
	}
	// Filters that drop every one of its rows must not drop the reason.
	body := zonePage(t, h, "?market=upbit&width=50")
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "KRW-MIXED", "업비트 분봉 수집 범위 확인 불가") {
		t.Errorf("a filtered symbol lost its coverage reason: %q", section(t, body, "읽지 못한 종목"))
	}
}

// The coverage read succeeds and still leaves one hour unproven, with a low
// under every stop. The detectors skip that hour, so no box formed before it is
// known to be open.
func TestZonesDropBoxesWithAnUnprovenHourAfterThem(t *testing.T) {
	h, _, source, markets, _ := upbitZones(t)
	bars := coveredBars()
	bars[9].Complete, bars[9].Low = false, "90000"
	source.bars["KRW-GAP"] = bars
	source.bars["KRW-UP"] = coveredBars()
	markets.markets = []string{"KRW-GAP", "KRW-UP"}
	body := zonePage(t, h, "?market=upbit&distance=10")
	lines := zoneLines(t, body)
	if !lineWith(lines, "KRW-UP", "<td>오더블록</td>") || !lineWith(lines, "KRW-UP", "<td>FVG</td>") {
		t.Fatalf("the fully covered symbol lists no order block and gap: %q", lines)
	}
	if lineWith(lines, "KRW-GAP") {
		t.Errorf("a box with an unproven hour after it is listed as open: %q", lines)
	}
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "KRW-GAP", "확인되지 않은 봉") {
		t.Errorf("no reason for the dropped boxes: %q", section(t, body, "읽지 못한 종목"))
	}
}

// Crypto trades around the clock: ended hours after the newest stored bar are
// unproven too.
func TestZonesDropBoxesWhenTheStoredBarsStop(t *testing.T) {
	h, _, _, _, advance := upbitZones(t)
	if lines := zoneLines(t, zonePage(t, h, "?market=upbit&distance=10")); !lineWith(lines, "KRW-UP") {
		t.Fatalf("no row while the bars are current: %q", lines)
	}
	advance(2 * time.Hour)
	body := zonePage(t, h, "?market=upbit&distance=10")
	if lines := zoneLines(t, body); lineWith(lines, "KRW-UP") {
		t.Errorf("rows from bars that stopped two hours ago: %q", lines)
	}
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "KRW-UP", "확인되지 않은 봉") {
		t.Errorf("no reason: %q", section(t, body, "읽지 못한 종목"))
	}
}

func dailyZones(t *testing.T, market, symbol string, start time.Time, length time.Duration, now time.Time, prices [][4]float64, edits ...func([]chartseries.Bar)) http.Handler {
	t.Helper()
	zoneClock(t, now)
	held := zonePrices
	zonePrices = prices
	bars := zoneBars(market, 24*time.Hour, start, false)
	zonePrices = held
	for i := range bars {
		bars[i].End = bars[i].At.Add(length)
	}
	for _, edit := range edits {
		edit(bars)
	}
	source := &zoneSource{bars: map[string][]chartseries.Bar{symbol: bars}}
	run := testRun(market)
	run.Boards["buy"] = []at.ScoringRow{{Symbol: symbol, Name: "가상종목"}}
	run.Boards["sell"] = nil
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, WithChart(source), zoneStored(source), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// A zone exactly at a limit stays and one just outside does not. From a close of
// 1,000 a box top of 993 is 0.7% away, and a box of 995 to 1,005 is 1% wide.
func TestZonesFilterKeepsTheExactLimit(t *testing.T) {
	for _, c := range []struct {
		top, bottom float64
		query       string
		want        bool
	}{
		{993, 986, "distance=0.7", true},
		{993, 986, "distance=7e-1", true},
		{993, 986, "distance=0.7000000001", true},
		{993, 986, "distance=0.6999999995", false},
		{993, 986, "distance=1e-400", false},
		{1005, 995, "width=1", true},
		{1005, 995, "width=0.9999999999", true},
		{1005, 995, "width=1.0000000001", false},
	} {
		gap := jFVG{Bull: true, State: "untouched", TopY: c.top, BottomY: c.bottom}
		zones := openZones(&chartData{FVG: []jFVG{gap}}, zone{}, nil, &reference{close: big.NewRat(1000, 1), text: "1000"})
		values, err := url.ParseQuery(c.query)
		if err != nil {
			t.Fatal(err)
		}
		f, ok := parseZoneFilter(values)
		if !ok || len(zones) != 1 || f.match(zones[0]) != c.want {
			t.Errorf("%s with box %v-%v: match = %v, want %v", c.query, c.bottom, c.top, !c.want, c.want)
		}
	}
}

// The chart asks the chart API first, which fills missing bars from the
// exchange. A cold zone scan reads the stored bars and never that reader.
func TestZonesReadStoredBarsOnly(t *testing.T) {
	zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	chart := &zoneSource{}
	stored := &zoneSource{bars: map[string][]chartseries.Bar{
		"KRW-UP": zoneBars("crypto", time.Hour, zoneStart, false),
		"005930": zoneBars("kr", 24*time.Hour, zoneStart.AddDate(0, 0, -20), false),
	}}
	markets := &zoneMarkets{markets: []string{"KRW-SPARSE", "KRW-UP"}}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930", Name: "가상전자"}}
	run.Boards["sell"] = nil
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}},
		WithChart(chart), WithZoneStore(zoneStore{stored, markets}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := zonePage(t, h, "?distance=10")
	// The fixture's run answers both markets, so 005930 is read as KR and as US.
	for symbol, want := range map[string]int{"KRW-SPARSE": 1, "KRW-UP": 1, "005930": 2} {
		if stored.count(symbol) != want {
			t.Errorf("%s: stored reads = %d, want %d", symbol, stored.count(symbol), want)
		}
	}
	if len(chart.reads) != 0 {
		t.Errorf("the chart reader was asked: %v", chart.reads)
	}
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "KRW-SPARSE", "저장 봉이 없습니다") {
		t.Errorf("a symbol without stored bars has no reason: %q", section(t, body, "읽지 못한 종목"))
	}

	// A chart reader without a store is not a fallback: it fills what is missing.
	h, err = New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}},
		WithChart(chart), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body = zonePage(t, h, "?market=kr")
	if !strings.Contains(body, "저장 봉 읽기가 설정되지 않았습니다") || len(chart.reads) != 0 {
		t.Errorf("without a store: chart reads = %v, page lacks the reason: %v", chart.reads,
			!strings.Contains(body, "저장 봉 읽기가 설정되지 않았습니다"))
	}
}
