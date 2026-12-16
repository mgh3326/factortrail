package board

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// listPrices are open, high, low, close rows: a pivot low at 100 (slot 2), a
// bear trap under it at slot 5 and another at slot 28, quiet bars otherwise.
func listPrices() [][4]float64 {
	prices := [][4]float64{
		{105, 106, 104, 105}, {105, 106, 103, 104}, {104, 104, 100, 101},
		{103, 106, 103, 105}, {105, 107, 104, 106}, {106, 106, 99, 102},
	}
	for len(prices) < 31 {
		prices = append(prices, [4]float64{104, 105, 103, 104})
	}
	prices[28] = [4]float64{104, 105, 98, 103}
	return prices
}

// fakeoutList serves listPrices as BTCUSDT and their mirror at 103 as ETHUSDT,
// half an hour after the last bar closed.
func fakeoutList(t *testing.T) (http.Handler, *zoneFeed) {
	t.Helper()
	h, _, feed, advance := binanceZones(t)
	var mirror [][4]float64
	for _, p := range listPrices() {
		mirror = append(mirror, [4]float64{206 - p[0], 206 - p[2], 206 - p[1], 206 - p[3]})
	}
	feed.prices = map[string][][4]float64{"BTCUSDT": listPrices(), "ETHUSDT": mirror}
	advance(17 * time.Hour)
	return h, feed
}

func listRows(t *testing.T, h http.Handler, query string) string {
	t.Helper()
	body := request(t, h, http.MethodGet, "/fakeouts"+query, false, http.StatusOK)
	_, rows, found := strings.Cut(body, `<section aria-label="거짓 돌파 후보">`)
	if !found {
		t.Fatal("no candidate section")
	}
	rows, _, _ = strings.Cut(rows, "</section>")
	return rows
}

// bodyRows are the data rows of the list table, in page order.
func bodyRows(rows string) []string {
	var out []string
	for _, part := range strings.Split(rows, "<tr data-fakeout=")[1:] {
		row, _, _ := strings.Cut(part, "</tr>")
		out = append(out, row)
	}
	return out
}

func TestFakeoutListNewestFirstWithinTheWindow(t *testing.T) {
	h, _ := fakeoutList(t)
	rows := listRows(t, h, "?market=binance&tf=1h")
	all := bodyRows(rows)
	if len(all) < 2 {
		t.Fatalf("rows = %d: %s", len(all), rows)
	}
	// Slot 28 is 01-03 13:00 KST. Slot 5 is older than the last twenty bars.
	last := ""
	for _, row := range all {
		_, cell, _ := strings.Cut(row, "</th><td>")
		at, _, _ := strings.Cut(cell, "</td>")
		if last != "" && at > last {
			t.Errorf("rows are not most recent first: %s after %s", at, last)
		}
		last = at
	}
	requireText(t, rows, "BTCUSDT 1h 차트", "ETHUSDT 1h 차트", "</th><td>01-03 13:00</td>", "확정 피벗")
	rejectText(t, rows, "</th><td>01-02 14:00</td>", "%", "승률", "적중률", "확률")
	// The symbol chart, which tests its whole window, has both.
	chart := fakeoutSection(t, request(t, h, http.MethodGet, chartLink("binance", "BTCUSDT", "1h"), false, http.StatusOK))
	requireText(t, chart, `<th scope="row">01-03 13:00</th>`, `<th scope="row">01-02 14:00</th>`)
}

func TestFakeoutListFilters(t *testing.T) {
	h, feed := fakeoutList(t)
	long := bodyRows(listRows(t, h, "?market=binance&tf=1h&direction=bull"))
	short := bodyRows(listRows(t, h, "?market=binance&tf=1h&direction=bear"))
	if len(long) == 0 || len(short) == 0 {
		t.Fatalf("long %d, short %d", len(long), len(short))
	}
	for _, row := range long {
		requireText(t, row, "하락 함정 · 롱")
	}
	for _, row := range short {
		requireText(t, row, "상승 함정 · 숏")
	}
	for _, row := range bodyRows(listRows(t, h, "?market=binance&tf=1h&type=pivot")) {
		requireText(t, row, "<div>확정 피벗 · ")
		rejectText(t, row, "<div>오더블록", "<div>FVG", "<div>채널", "<div>패턴", "<div>그린 선")
	}
	requireText(t, listRows(t, h, "?market=binance&tf=1h&type=drawn"), "후보 0건", "조건에 맞는 거짓 돌파 후보가 없습니다.")

	// A filter that excludes a market or timeframe does not scan it.
	before := feed.count()
	requireText(t, listRows(t, h, "?market=kr"), "후보 0건")
	for key, n := range feed.count() {
		if n != before[key] {
			t.Errorf("%s read again for another market", key)
		}
	}
	// The sources table names each scanned group.
	scanned := func(query string) string {
		return section(t, request(t, h, http.MethodGet, "/fakeouts"+query, false, http.StatusOK), "대상과 조회 시각")
	}
	daily := scanned("?tf=1d")
	requireText(t, daily, "<td>1d</td>", "바이낸스 현물", "국내 주식")
	rejectText(t, daily, "<td>1h</td>")
	for _, row := range bodyRows(listRows(t, h, "?tf=1d")) {
		rejectText(t, row, "1h 차트")
	}
	hourly := scanned("?market=binance&tf=1h")
	requireText(t, hourly, "<td>1h</td>")
	rejectText(t, hourly, "<td>1d</td>", "국내 주식", "미국 주식")
	for _, bad := range []string{"?market=upbit", "?tf=4h", "?direction=up", "?type=cup", "?state=active"} {
		request(t, h, http.MethodGet, "/fakeouts"+bad, false, http.StatusNotFound)
	}
}

func TestFakeoutListReportsUnreadSymbols(t *testing.T) {
	h, _ := fakeoutList(t)
	body := request(t, h, http.MethodGet, "/fakeouts?market=binance&tf=1h", false, http.StatusOK)
	// The universe has six symbols; the feed has bars for two.
	requireText(t, body, `<a href="/fakeouts">거짓 돌파</a>`, "읽지 못한 종목 4건", "SOLUSDT 1h 차트", "마지막 마감 봉 20개")
}

// The zone and pattern scans read charts too; they must not pay for detection.
func TestOtherScansSkipFakeoutDetection(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	var reads atomic.Int64
	srv.fakeouts.cache.Now = func() time.Time { reads.Add(1); return time.Now() }
	request(t, h, http.MethodGet, "/zones?market=binance&tf=1h", false, http.StatusOK)
	request(t, h, http.MethodGet, "/patterns?market=binance&tf=1h", false, http.StatusOK)
	if n := reads.Load(); n != 0 {
		t.Fatalf("zone and pattern scans reached the detector's cache %d times", n)
	}
	request(t, h, http.MethodGet, "/fakeouts?market=binance&tf=1h", false, http.StatusOK)
	if reads.Load() == 0 {
		t.Fatal("the candidate list did not reach the detector's cache")
	}
}

// The time budget comes first, then the view's error, then its first note.
func TestUnreadChartReasonOrder(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	both := chartView{Err: "err", Notes: []string{"first", "second"}}
	for _, tc := range []struct {
		ctx  context.Context
		view chartView
		want string
	}{
		{cancelled, both, "시간 초과로 읽지 못했습니다"},
		{context.Background(), both, "err"},
		{context.Background(), chartView{Notes: both.Notes}, "first"},
		{context.Background(), chartView{}, "봉을 읽지 못했습니다"},
	} {
		if got := unreadChartReason(tc.ctx, tc.view); got != tc.want {
			t.Errorf("reason %q, want %q", got, tc.want)
		}
	}
}
