package board

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		row := chartseries.Row{At: start.Add(time.Duration(i) * step),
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
	if q.Symbol == "000003" {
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

func zoneStored(source *zoneSource) Option { return WithZoneStore(source) }

func zoneClock(t *testing.T, now time.Time) func(time.Duration) {
	t.Helper()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	return func(d time.Duration) {
		next := now.Add(d)
		nowFunc = func() time.Time { return next }
	}
}

// krZones is a board whose newest run holds the given KR symbols, with stored
// daily bars for 005930 and, mirrored, 000660, long closed.
func krZones(t *testing.T, symbols ...string) (http.Handler, *server, *zoneSource, func(time.Duration)) {
	t.Helper()
	if len(symbols) == 0 {
		symbols = []string{"005930", "000660"}
	}
	advance := zoneClock(t, zoneStart.AddDate(0, 0, 14))
	source := &zoneSource{bars: map[string][]chartseries.Bar{
		"005930": zoneBars("kr", 24*time.Hour, zoneStart, false),
		"000660": zoneBars("kr", 24*time.Hour, zoneStart, true),
	}}
	run := testRun("kr")
	run.Boards["buy"], run.Boards["sell"] = nil, nil
	for _, symbol := range symbols {
		run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{Symbol: symbol, Name: "가상종목"})
	}
	var srv *server
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}},
		WithChart(source), zoneStored(source), withTestLatest(run), func(s *server) { srv = s })
	if err != nil {
		t.Fatal(err)
	}
	return h, srv, source, advance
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
	h, srv, _, _ := krZones(t)
	scan := srv.readZones(context.Background(), zoneGroup{"kr", "1d"})
	if len(scan.Failures) != 0 || scan.Symbols != 2 {
		t.Fatalf("scan = %+v", scan)
	}
	ended := map[string]bool{}
	for _, symbol := range []string{"005930", "000660"} {
		var poll chartPoll
		body := request(t, h, "GET", "/symbol/chart/data?market=kr&tf=1d&symbol="+symbol, false, http.StatusOK)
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

	lines := zoneLines(t, zonePage(t, h, "?market=kr"))
	link := `href="/symbol/chart?market=kr&symbol=005930&tf=1d"`
	// The open bullish block below the close: box, stop, state and distance.
	if !lineWith(lines, "005930", "오더블록", "상승(지지)", "103,800 – 104,000", "<td>103,400</td>", "미진입", "-0.67%", "0.19%", "104,700", link) {
		t.Errorf("open bullish block missing from %q", lines)
	}
	if !lineWith(lines, "005930", "FVG", "상승(지지)", "103,000 – 103,600", "상단 접촉", "-1.05%") {
		t.Errorf("open bullish gap missing from %q", lines)
	}
	if !lineWith(lines, "000660", "오더블록", "하락(저항)", "96,000 – 96,200", "+0.73%") {
		t.Errorf("open bearish block missing from %q", lines)
	}
	// The invalidated [100, 101.5] and stopped [104.4, 104.8] blocks and the
	// gap closed through [104, 105] are not listed.
	for _, gone := range []string{"100,000 – 101,500", "104,400 – 104,800", "104,000 – 105,000"} {
		if lineWith(lines, "005930", "상승(지지)", gone) || lineWith(lines, "005930", "<td>오더블록</td>", gone) {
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
	h, _, source, _ := krZones(t)
	lines := func(query string) []string {
		t.Helper()
		return zoneLines(t, zonePage(t, h, "?market=kr"+query))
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
	if lineWith(defaults, "005930", "99,500 – 101,500") || !lineWith(lines("&distance=5"), "005930", "99,500 – 101,500", "-3.06%") {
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
	for _, query := range []string{"?distance=-1", "?width=wide", "?distance=NaN", "?market=nyse", "?market=upbit", "?kind=x", "?direction=up"} {
		request(t, h, "GET", "/zones"+query, false, http.StatusNotFound)
	}
	// The market filter decides which groups are read at all.
	only := section(t, zonePage(t, h, "?market=kr"), "대상과 조회 시각")
	if strings.Count(only, `<th scope="row">`) != 1 || !strings.Contains(only, "국내</th>") {
		t.Errorf("market=kr sources = %s", only)
	}
	body := zonePage(t, h, "")
	for _, want := range []string{`value="3"`, `value="0.1"`, `<a href="/zones">구간</a>`, "01-16 09:00:00 KST",
		"바이낸스 현물", "바이낸스 봉 읽기가 설정되지 않았습니다", "국내", "미국"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	empty, err := New(&fixture{}, zoneStored(source))
	if err != nil {
		t.Fatal(err)
	}
	if body := zonePage(t, empty, "?market=kr"); !strings.Contains(body, "저장된 점수 회차가 없습니다") {
		t.Error("a board without a run has no reason")
	}
}

// Upbit is not in v1: no group, no market choice, and the page says it waits.
func TestZonesLeaveUpbitForLater(t *testing.T) {
	h, _, _, _ := krZones(t)
	body := zonePage(t, h, "")
	var groups []string
	for _, row := range strings.Split(section(t, body, "대상과 조회 시각"), `<tr><th scope="row">`)[1:] {
		cells := strings.SplitN(row, "</td>", 2)
		groups = append(groups, strings.ReplaceAll(cells[0], "</th><td>", " "))
	}
	if want := []string{"바이낸스 현물 1h", "국내 1d", "미국 1d"}; !slices.Equal(groups, want) {
		t.Errorf("sources = %q, want %q", groups, want)
	}
	if !strings.Contains(body, "업비트는 준비 중입니다(hk 8939)") {
		t.Error("the page does not say that Upbit is pending")
	}
	if strings.Contains(body, `value="upbit"`) {
		t.Error("Upbit is still offered as a market")
	}
}

func TestZonesShowWhyASymbolCouldNotBeRead(t *testing.T) {
	// No bars, a failing read, a panic, a hang, and one readable symbol.
	h, _, source, _ := krZones(t, "000001", "000002", "000003", "000004", "005930")
	source.fail = map[string]bool{"000002": true}
	source.hang = map[string]bool{"000004": true}
	budget := zoneSymbolBudget
	zoneSymbolBudget = 50 * time.Millisecond
	t.Cleanup(func() { zoneSymbolBudget = budget })

	body := zonePage(t, h, "?market=kr")
	failures := strings.Split(section(t, body, "읽지 못한 종목"), "</tr>")
	for _, c := range [][2]string{
		{"000001", "저장 봉이 없습니다"},
		{"000002", "차트 봉을 불러오지 못했습니다"},
		{"000004", "시간 초과"},
		{"000003", "계산하지 못했습니다"},
	} {
		if !lineWith(failures, c[0], c[1]) {
			t.Errorf("%s has no reason %q in %q", c[0], c[1], failures)
		}
		if lineWith(zoneLines(t, body), c[0]) {
			t.Errorf("%s is listed as a zone", c[0])
		}
	}
	if !lineWith(zoneLines(t, body), "005930") {
		t.Error("a failing symbol removed the readable one")
	}
}

func TestZonesCacheSharesOneScanForAMinute(t *testing.T) {
	h, _, source, advance := krZones(t)
	zonePage(t, h, "?market=kr")
	if source.count("005930") != 1 {
		t.Fatalf("first scan reads = %d", source.count("005930"))
	}
	// Past the chart's 30 s cache and with other filters: still no new read,
	// and the legend keeps the scan's own time.
	advance(45 * time.Second)
	body := zonePage(t, h, "?market=kr&distance=1&kind=ob")
	if source.count("005930") != 1 || !strings.Contains(body, "01-16 09:00:00 KST") {
		t.Fatalf("cached scan reads = %d", source.count("005930"))
	}
	advance(61 * time.Second)
	zonePage(t, h, "?market=kr")
	if source.count("005930") != 2 {
		t.Errorf("expired scan reads = %d", source.count("005930"))
	}
}

// KR and US read the symbols of the newest run's buy and sell boards once each.
func TestZonesBoardUniverse(t *testing.T) {
	zoneClock(t, zoneStart.AddDate(0, 0, 14))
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

// Binance reads its six symbols on 1h, and a failing or empty symbol keeps its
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
		if q.Get("symbol") == "ETHUSDT" {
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
		!lineWith(failures, "ETHUSDT", "<td>1h</td>", "저장 봉이 없습니다") || lineWith(failures, "BTCUSDT") {
		t.Errorf("failures = %q", failures)
	}
	want := map[string]int{}
	for _, symbol := range []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT", "BNBUSDT", "DOGEUSDT"} {
		want[symbol+" 1h"] = 1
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
			{"ended", today.Add(m.length), "", "01-15"},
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
					if want == "" {
						if len(rows) != 0 {
							t.Errorf("%s rows before the rule counted the closed session: %q", kind, rows)
						}
						continue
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

// Today's bar has no prices and its session has closed, so nothing formed
// before it is known to be open.
func TestZonesDropBoxesWhenTheClosedDailyBarIsUnreadable(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
	today := start.AddDate(0, 0, len(zonePrices)-1)
	h := dailyZones(t, "kr", "005930", start, 20*time.Hour, today.Add(21*time.Hour), zonePrices, func(bars []chartseries.Bar) {
		last := &bars[len(bars)-1]
		last.Open, last.High, last.Low, last.Close = "", "", "", ""
	})
	body := zonePage(t, h, "?market=kr&distance=10")
	lines := zoneLines(t, body)
	if len(lines) != 0 {
		t.Errorf("rows = %q, want none", lines)
	}
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "005930", "확인되지 않은 봉") {
		t.Errorf("no reason for the dropped boxes: %q", section(t, body, "읽지 못한 종목"))
	}
}

// Today's candle ends the bullish block at 103,800–104,000. From the session
// close until the order block rule counts that candle, a day after it starts, the
// block is not known to be open.
func TestZonesOrderBlockIsWithheldUntilItsRuleCountsTheClose(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
	today := start.AddDate(0, 0, len(zonePrices)-1)
	prices := slices.Clone(zonePrices)
	prices[len(prices)-1] = [4]float64{104.6, 104.8, 102, 102.5}
	for _, c := range []struct {
		name           string
		now            time.Time
		listed, reason bool
	}{
		{"session open", today.Add(20*time.Hour - time.Second), true, false},
		{"session closed, not yet counted", today.Add(20 * time.Hour), false, true},
		{"counted and stopped", today.Add(24 * time.Hour), false, false},
	} {
		h := dailyZones(t, "kr", "005930", start, 20*time.Hour, c.now, prices)
		body := zonePage(t, h, "?market=kr&distance=10&kind=ob&direction=bull")
		lines := zoneLines(t, body)
		listed := lineWith(lines, "103,800 – 104,000")
		reason := strings.Contains(body, "알 수 없는 구간")
		if listed != c.listed || reason != c.reason {
			t.Errorf("%s: listed = %v, reason = %v, want %v, %v: %q", c.name, listed, reason, c.listed, c.reason, lines)
		}
		if listed && !lineWith(lines, "103,800 – 104,000", "104,600") {
			t.Errorf("%s: not measured from the previous close: %q", c.name, lines)
		}
	}
}

// A row on a day without a session is never ended for the gap rule, which skips
// it, so what it shows is unknown.
func TestZonesDropBoxesBeforeARowOnAClosedDay(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, kst) }
	// Thirteen sessions, then a row dated Saturday the 24th.
	days := []int{7, 8, 9, 12, 13, 14, 15, 16, 19, 20, 21, 22, 23, 24}
	h := dailyZones(t, "kr", "005930", day(7), 20*time.Hour, day(26), zonePrices, func(bars []chartseries.Bar) {
		for i := range bars {
			bars[i].At, bars[i].End = day(days[i]), day(days[i]).Add(20*time.Hour)
		}
		// The stored read gives a row on a closed day no end.
		bars[13].End = time.Time{}
	})
	body := zonePage(t, h, "?market=kr&distance=10")
	if lines := zoneLines(t, body); len(lines) != 0 || !strings.Contains(body, "알 수 없는 구간") {
		t.Errorf("rows = %q, want none and a reason", lines)
	}
}

// A bar nobody can read hides nothing from a box that formed after it.
func TestZonesKeepBoxesFormedAfterAnUnreadBar(t *testing.T) {
	h, _, source, _ := krZones(t, "005930")
	first := &source.bars["005930"][0]
	first.Open, first.High, first.Low, first.Close = "", "", "", ""
	body := zonePage(t, h, "?market=kr&distance=10")
	lines := zoneLines(t, body)
	if !lineWith(lines, "<td>오더블록</td>", "103,800 – 104,000") || !lineWith(lines, "<td>FVG</td>", "103,000 – 103,600") {
		t.Errorf("rows = %q", lines)
	}
	if strings.Contains(body, "알 수 없는 구간") {
		t.Errorf("boxes were counted as left out: %q", section(t, body, "읽지 못한 종목"))
	}
}

// Daily rows exist for trading days only. A session that has closed without one
// could have stopped a box, so the box is not listed; weekends, holidays and a
// session still open are not missing.
func TestZonesDailyGapOnATradingDayMakesBoxesUnknown(t *testing.T) {
	for _, m := range []struct {
		market, symbol string
		zone           *time.Location
		length         time.Duration // start of the day to the session close
		days           []int         // January 2026 sessions that have a row
		next           int           // the session after the newest row
	}{
		{"kr", "005930", kst, 20 * time.Hour, []int{5, 6, 7, 8, 9, 12, 13, 14, 15, 16, 19, 20, 21, 22}, 23},
		// January 19 is a US holiday.
		{"us", "AAPL", time.UTC, 21 * time.Hour, []int{5, 6, 7, 8, 9, 12, 13, 14, 15, 16, 20, 21, 22, 23}, 26},
	} {
		day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, m.zone) }
		newest := day(m.days[len(m.days)-1])
		for _, c := range []struct {
			name    string
			now     time.Time
			missing int // index of the row that was not stored, -1 for none
			listed  bool
		}{
			{"every session stored", newest.Add(24 * time.Hour), -1, true},
			{"next session still open", day(m.next).Add(m.length - time.Second), -1, true},
			{"next session closed without a row", day(m.next).Add(m.length), -1, false},
			{"newest session missing", newest.Add(24 * time.Hour), 13, false},
			{"earlier session missing", newest.Add(24 * time.Hour), 12, false},
			{"session missing before the gap formed", newest.Add(24 * time.Hour), 1, true},
		} {
			t.Run(m.market+" "+c.name, func(t *testing.T) {
				zoneClock(t, c.now)
				bars := zoneBars(m.market, 24*time.Hour, day(5), false)
				for i := range bars {
					bars[i].At, bars[i].End = day(m.days[i]), day(m.days[i]).Add(m.length)
				}
				if c.missing >= 0 {
					bars = slices.Delete(bars, c.missing, c.missing+1)
				}
				source := &zoneSource{bars: map[string][]chartseries.Bar{m.symbol: bars}}
				run := testRun(m.market)
				run.Boards["buy"] = []at.ScoringRow{{Symbol: m.symbol, Name: "가상종목"}}
				run.Boards["sell"] = nil
				h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}, WithChart(source), zoneStored(source), withTestLatest(run))
				if err != nil {
					t.Fatal(err)
				}
				body := zonePage(t, h, "?distance=10&market="+m.market)
				// A gap formed before every row left out here. US prices carry cents.
				listed := lineWith(zoneLines(t, body), "103,000", "103,600")
				reason := lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), m.symbol, "확인되지 않은 봉")
				if listed != c.listed || reason == c.listed {
					t.Errorf("listed = %v, reason = %v, want listed %v: %q", listed, reason, c.listed, zoneLines(t, body))
				}
			})
		}
	}
}

// The block at 103,800–104,000 is the candle of January 15 engulfed by the next
// row. With no row for the session between them, that row is not the next candle.
func TestZonesDropABlockFormedAcrossAMissingSession(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 1, d, 0, 0, 0, 0, kst) }
	for _, c := range []struct {
		name   string
		days   []int
		listed bool
	}{
		{"consecutive sessions", []int{5, 6, 7, 8, 9, 12, 13, 14, 15, 16, 19, 20, 21, 22}, true},
		{"January 16 has no row", []int{5, 6, 7, 8, 9, 12, 13, 14, 15, 19, 20, 21, 22, 23}, false},
	} {
		h := dailyZones(t, "kr", "005930", day(5), 20*time.Hour, day(c.days[13]+1), zonePrices, func(bars []chartseries.Bar) {
			for i := range bars {
				bars[i].At, bars[i].End = day(c.days[i]), day(c.days[i]).Add(20*time.Hour)
			}
		})
		lines := zoneLines(t, zonePage(t, h, "?market=kr&distance=10&kind=ob"))
		if got := lineWith(lines, "103,800 – 104,000"); got != c.listed {
			t.Errorf("%s: listed = %v, want %v: %q", c.name, got, c.listed, lines)
		}
	}
}

// binanceZones serves the fixture prices as hourly klines, without the hour at
// index skip (-1 skips none).
func binanceZones(t *testing.T, skip int) (http.Handler, func(time.Duration)) {
	t.Helper()
	advance := zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	var rows []string
	for i, p := range zonePrices {
		if i == skip {
			continue
		}
		open := zoneStart.Add(time.Duration(i) * time.Hour).UnixMilli()
		rows = append(rows, fmt.Sprintf(`[%d,"%v","%v","%v","%v","1",%d,"1",1,"1","1","0"]`,
			open, p[0], p[1], p[2], p[3], open+time.Hour.Milliseconds()-1))
	}
	klines := "[" + strings.Join(rows, ",") + "]"
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(klines)), Request: r}, nil
	}))
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: reader}))
	if err != nil {
		t.Fatal(err)
	}
	return h, advance
}

// Crypto trades around the clock: a missing hour after a box formed, or ended
// hours after the newest bar, could hide a stop.
func TestZonesDropBinanceBoxesAcrossUnreadHours(t *testing.T) {
	read := func(h http.Handler) ([]string, bool) {
		body := zonePage(t, h, "?market=binance&distance=10&width=0")
		return zoneLines(t, body), lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "BTCUSDT", "확인되지 않은 봉")
	}
	h, advance := binanceZones(t, -1)
	if lines, dropped := read(h); !lineWith(lines, "BTCUSDT", "<td>오더블록</td>") || !lineWith(lines, "BTCUSDT", "<td>FVG</td>") || dropped {
		t.Fatalf("complete bars: rows = %q, dropped = %v", lines, dropped)
	}
	advance(2 * time.Hour)
	if lines, dropped := read(h); lineWith(lines, "BTCUSDT") || !dropped {
		t.Errorf("bars that stopped two hours ago: rows = %q, dropped = %v", lines, dropped)
	}
	h, _ = binanceZones(t, 9)
	if lines, dropped := read(h); lineWith(lines, "BTCUSDT") || !dropped {
		t.Errorf("a missing hour after the boxes: rows = %q, dropped = %v", lines, dropped)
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
		"005930": zoneBars("kr", 24*time.Hour, zoneStart.AddDate(0, 0, -20), false),
	}}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930", Name: "가상전자"}, {Symbol: "000001", Name: "봉 없음"}}
	run.Boards["sell"] = nil
	h, err := New(&fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}},
		WithChart(chart), zoneStored(stored), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := zonePage(t, h, "?distance=10")
	// The fixture's run answers both markets, so each is read as KR and as US.
	for symbol, want := range map[string]int{"000001": 2, "005930": 2} {
		if stored.count(symbol) != want {
			t.Errorf("%s: stored reads = %d, want %d", symbol, stored.count(symbol), want)
		}
	}
	if len(chart.reads) != 0 {
		t.Errorf("the chart reader was asked: %v", chart.reads)
	}
	if !lineWith(strings.Split(section(t, body, "읽지 못한 종목"), "</tr>"), "000001", "저장 봉이 없습니다") {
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
