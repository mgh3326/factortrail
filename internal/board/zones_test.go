package board

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

// zonePrices is fourteen hourly bars (open, high, low, close) with, in order:
// a bearish order block invalidated before entry, two bullish blocks and a
// bullish gap that stay open, a gap a candle closes through, and a bearish
// block touched and stopped. The last close is 104.7.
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

// zoneStart opens the first hour, on 2026-01-02 09:00 KST.
var zoneStart = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

// zoneFeed is Binance's public klines by symbol: a symbol without prices has
// none. It counts the reads.
type zoneFeed struct {
	mu     sync.Mutex
	prices map[string][][4]float64
	// gapAt opens the bar at that index, and all after it, an hour late. edit
	// changes a symbol's kline rows before they are served.
	gapAt             map[string]int
	edit              map[string]func([]string) []string
	fail, hang, panik map[string]bool
	reads             map[string]int
}

func (f *zoneFeed) count() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]int{}
	for k, v := range f.reads {
		out[k] = v
	}
	return out
}

func (f *zoneFeed) roundTrip(r *http.Request) (*http.Response, error) {
	symbol, tf := r.URL.Query().Get("symbol"), r.URL.Query().Get("interval")
	f.mu.Lock()
	if f.reads == nil {
		f.reads = map[string]int{}
	}
	f.reads[symbol+" "+tf]++
	prices, gap, edit := f.prices[symbol], f.gapAt[symbol], f.edit[symbol]
	fail, hang, panik := f.fail[symbol], f.hang[symbol], f.panik[symbol]
	f.mu.Unlock()
	switch {
	case panik:
		panic("synthetic")
	case hang:
		<-r.Context().Done()
		return nil, r.Context().Err()
	}
	var rows []string
	for i, p := range prices {
		open := zoneStart.Add(time.Duration(i) * time.Hour)
		if gap > 0 && i >= gap {
			open = open.Add(time.Hour)
		}
		rows = append(rows, fmt.Sprintf(`[%d,"%.2f","%.2f","%.2f","%.2f","1",%d,"1",1,"1","1","0"]`,
			open.UnixMilli(), p[0], p[1], p[2], p[3], open.Add(time.Hour).UnixMilli()-1))
	}
	if edit != nil {
		rows = edit(rows)
	}
	status := http.StatusOK
	if fail {
		status = http.StatusInternalServerError
	}
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("[" + strings.Join(rows, ",") + "]")), Request: r}, nil
}

// mirrored reflects the prices at 100, which turns every support below the
// close into resistance above it.
func mirrored() [][4]float64 {
	var out [][4]float64
	for _, p := range zonePrices {
		out = append(out, [4]float64{200 - p[0], 200 - p[2], 200 - p[1], 200 - p[3]})
	}
	return out
}

func zoneClock(t *testing.T, now time.Time) func(time.Duration) {
	t.Helper()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	return func(d time.Duration) {
		now = now.Add(d)
		next := now
		nowFunc = func() time.Time { return next }
	}
}

// binanceZones is a board half an hour after the last bar closed, with BTCUSDT
// on the fixture prices and ETHUSDT on their mirror.
func binanceZones(t *testing.T) (http.Handler, *server, *zoneFeed, func(time.Duration)) {
	t.Helper()
	advance := zoneClock(t, zoneStart.Add(14*time.Hour+30*time.Minute))
	feed := &zoneFeed{prices: map[string][][4]float64{"BTCUSDT": zonePrices, "ETHUSDT": mirrored()},
		gapAt: map[string]int{}, edit: map[string]func([]string) []string{}, fail: map[string]bool{}, hang: map[string]bool{}, panik: map[string]bool{}}
	var srv *server
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: binancepublic.NewWithTransport(roundTrip(feed.roundTrip))}),
		func(s *server) { srv = s })
	if err != nil {
		t.Fatal(err)
	}
	return h, srv, feed, advance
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

func failureRows(t *testing.T, body string) []string {
	t.Helper()
	return strings.Split(section(t, body, "읽지 못한 종목"), "</tr>")
}

// The listed zones are the chart payload's own boxes: same bars, same box and
// state, and only the live ones.
func TestZonesMatchTheChartPayload(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	scan := srv.readZones(context.Background(), zoneGroup{"binance", "1h"})
	if scan.Symbols != 6 {
		t.Fatalf("scan = %+v", scan)
	}
	ended := map[string]bool{}
	for _, symbol := range []string{"BTCUSDT", "ETHUSDT"} {
		var poll chartPoll
		body := request(t, h, "GET", "/symbol/chart/data?market=binance&tf=1h&symbol="+symbol, false, http.StatusOK)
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

	lines := zoneLines(t, zonePage(t, h, "?distance=10"))
	link := `href="/symbol/chart?market=binance&symbol=BTCUSDT&tf=1h"`
	// The open bullish block below the close: box, stop, state and distance.
	if !lineWith(lines, "BTCUSDT", "오더블록", "상승(지지)", "103.8 – 104", "<td>103.4</td>", "미진입", "-0.67%", "0.19%", "104.7", link) {
		t.Errorf("open bullish block missing from %q", lines)
	}
	if !lineWith(lines, "BTCUSDT", "FVG", "상승(지지)", "103 – 103.6", "상단 접촉", "-1.05%") {
		t.Errorf("open bullish gap missing from %q", lines)
	}
	if !lineWith(lines, "ETHUSDT", "오더블록", "하락(저항)", "96 – 96.2", "+0.73%") {
		t.Errorf("open bearish block missing from %q", lines)
	}
	// The invalidated [100, 101.5] and stopped [104.4, 104.8] blocks and the
	// gap closed through [104, 105] are not listed.
	for _, gone := range []string{"100 – 101.5", "104.4 – 104.8", "104 – 105"} {
		if lineWith(lines, "BTCUSDT", "상승(지지)", gone) || lineWith(lines, "BTCUSDT", "<td>오더블록</td>", gone) {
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
	h, _, _, _ := binanceZones(t)
	lines := func(query string) []string {
		t.Helper()
		return zoneLines(t, zonePage(t, h, "?market=binance"+query))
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
	if lineWith(defaults, "BTCUSDT", "99.5 – 101.5") || !lineWith(lines("&distance=5"), "BTCUSDT", "99.5 – 101.5", "-3.06%") {
		t.Error("the distance filter did not decide the far block")
	}
	if near := distances(lines("&distance=0.7")); len(near) == 0 || near[len(near)-1] > 0.7 || len(near) >= len(got) {
		t.Errorf("distance=0.7 rows = %v", near)
	}
	// [103.8, 104] is 0.19% wide.
	if wide := lines("&width=0.5"); lineWith(wide, "103.8 – 104") || !lineWith(wide, "103 – 103.6") {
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
	for _, query := range []string{"?distance=-1", "?width=wide", "?distance=NaN", "?market=nyse", "?market=kr", "?market=us", "?market=upbit", "?kind=x", "?direction=up"} {
		request(t, h, "GET", "/zones"+query, false, http.StatusNotFound)
	}
	body := zonePage(t, h, "")
	for _, want := range []string{`value="3"`, `value="0.1"`, `<a href="/zones">구간</a>`, "01-02 23:30:00 KST", "바이낸스 현물"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	bare, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	if body := zonePage(t, bare, ""); !strings.Contains(body, "바이낸스 봉 읽기가 설정되지 않았습니다") {
		t.Error("a board without Binance has no reason")
	}
}

// KR and US daily bars and Upbit are not in v1: one source, no other market
// choice, and the page says they wait.
func TestZonesCoverBinanceHoursOnly(t *testing.T) {
	h, _, feed, _ := binanceZones(t)
	body := zonePage(t, h, "")
	var sources []string
	for _, row := range strings.Split(section(t, body, "대상과 조회 시각"), `<tr><th scope="row">`)[1:] {
		cells := strings.SplitN(row, "</td>", 2)
		sources = append(sources, strings.ReplaceAll(cells[0], "</th><td>", " "))
	}
	if want := []string{"바이낸스 현물 1h"}; !slices.Equal(sources, want) {
		t.Errorf("sources = %q, want %q", sources, want)
	}
	if !strings.Contains(body, "국내·미국 일봉과 업비트는 준비 중입니다(hk 8939)") {
		t.Error("the page does not say what is pending")
	}
	for _, market := range []string{"kr", "us", "upbit"} {
		if strings.Contains(body, `value="`+market+`"`) {
			t.Errorf("%s is still offered as a market", market)
		}
	}
	want := map[string]int{}
	for _, symbol := range []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT", "BNBUSDT", "DOGEUSDT"} {
		want[symbol+" 1h"] = 1
	}
	if got := feed.count(); !reflect.DeepEqual(got, want) {
		t.Errorf("kline reads = %v", got)
	}
}

func TestZonesShowWhyASymbolCouldNotBeRead(t *testing.T) {
	h, _, feed, _ := binanceZones(t)
	feed.fail["SOLUSDT"], feed.panik["BNBUSDT"], feed.hang["DOGEUSDT"] = true, true, true
	budget := zoneSymbolBudget
	zoneSymbolBudget = 50 * time.Millisecond
	t.Cleanup(func() { zoneSymbolBudget = budget })

	body := zonePage(t, h, "")
	for _, c := range [][2]string{
		{"XRPUSDT", "저장 봉이 없습니다"},
		{"SOLUSDT", "바이낸스 현물 봉을 불러오지 못했습니다"},
		{"DOGEUSDT", "시간 초과"},
		{"BNBUSDT", "계산하지 못했습니다"},
	} {
		if !lineWith(failureRows(t, body), c[0], c[1]) {
			t.Errorf("%s has no reason %q in %q", c[0], c[1], failureRows(t, body))
		}
		if lineWith(zoneLines(t, body), c[0]) {
			t.Errorf("%s is listed as a zone", c[0])
		}
	}
	if !lineWith(zoneLines(t, body), "BTCUSDT") {
		t.Error("a failing symbol removed the readable one")
	}
}

func TestZonesCacheSharesOneScanForAMinute(t *testing.T) {
	h, _, feed, advance := binanceZones(t)
	zonePage(t, h, "")
	if n := feed.count()["BTCUSDT 1h"]; n != 1 {
		t.Fatalf("first scan reads = %d", n)
	}
	// Later and with other filters: still no new read, and the legend keeps the
	// scan's own time.
	advance(45 * time.Second)
	body := zonePage(t, h, "?distance=1&kind=ob")
	if n := feed.count()["BTCUSDT 1h"]; n != 1 || !strings.Contains(body, "01-02 23:30:00 KST") {
		t.Fatalf("cached scan reads = %d", n)
	}
	advance(61 * time.Second)
	zonePage(t, h, "")
	if n := feed.count()["BTCUSDT 1h"]; n != 2 {
		t.Errorf("expired scan reads = %d", n)
	}
}

// Crypto trades around the clock: an hour without a readable bar after a box
// formed, or ended hours after the newest bar, could hide a stop.
func TestZonesDropBoxesAcrossUnreadHours(t *testing.T) {
	// The bar at index 12 has a low the detectors cannot read.
	badLow := func(rows []string) []string {
		rows[12] = strings.Replace(rows[12], `"104.15"`, `"1e2"`, 1)
		return rows
	}
	// Rows repeated by the source leave no room for the missing hour's slot.
	repeated := func(rows []string) []string {
		return slices.Concat(rows[:11], []string{rows[10], rows[10]}, rows[11:])
	}
	for _, c := range []struct {
		name   string
		gapAt  int
		edit   func([]string) []string
		later  time.Duration
		listed bool
	}{
		{"every hour read", 0, nil, 0, true},
		{"an hour missing before the boxes formed", 1, nil, time.Hour, true},
		{"an hour missing after the boxes formed", 12, nil, time.Hour, false},
		{"an unreadable price after the boxes formed", 0, badLow, 0, false},
		{"a missing hour beside repeated rows", 12, repeated, time.Hour, false},
		{"the bars stopped two hours ago", 0, nil, 2 * time.Hour, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _, feed, advance := binanceZones(t)
			feed.gapAt["BTCUSDT"], feed.edit["BTCUSDT"] = c.gapAt, c.edit
			advance(c.later)
			body := zonePage(t, h, "?distance=10")
			lines := zoneLines(t, body)
			block := lineWith(lines, "BTCUSDT", "<td>오더블록</td>", "103.8 – 104")
			gap := lineWith(lines, "BTCUSDT", "<td>FVG</td>", "103 – 103.6")
			reason := lineWith(failureRows(t, body), "BTCUSDT", "상태를 알 수 없는 구간")
			if block != c.listed || gap != c.listed || (!c.listed && !reason) {
				t.Errorf("block = %v, gap = %v, reason = %v, want listed %v", block, gap, reason, c.listed)
			}
		})
	}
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
		zones := openZones(&chartData{FVG: []jFVG{gap}}, zone{}, &reference{close: big.NewRat(1000, 1), text: "1000"})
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
