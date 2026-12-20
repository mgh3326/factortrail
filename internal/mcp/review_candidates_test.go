package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

type reviewBoardFeed struct {
	board.BinanceSource
	start time.Time
	reads atomic.Int32
}

func (f *reviewBoardFeed) ClosedUntil(_ context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	f.reads.Add(1)
	if symbol != "BTCUSDT" {
		return nil, errors.New("fixture feed unavailable")
	}
	step, start := 4*time.Hour, f.start
	prices := [][4]string{
		{"46000", "46222", "45800", "46100"},
		{"46100", "47000", "46000", "46900"},
		{"46900", "47300", "46804", "47100"},
		{"47100", "47200", "45900", "47000"},
	}
	if tf == "1h" {
		step, start = time.Hour, f.start.Add(8*time.Hour)
		prices = [][4]string{
			{"47100", "47300", "46804", "47000"},
			{"47000", "47100", "46300", "46600"},
			{"46600", "47000", "46250", "46400"},
			{"46400", "47200", "46300", "47100"},
			{"47100", "47200", "46800", "47000"},
			{"47000", "47300", "46900", "47100"},
			{"47100", "47200", "45900", "47000"},
			{"47000", "47200", "46900", "47100"},
		}
	}
	if tf == "1h" {
		// The sweep must lie outside the ordinary 336-candle chart window.
		for range 400 {
			prices = append(prices, [4]string{"48000", "48100", "47900", "48000"})
		}
	}
	var bars []binancepublic.Kline
	for i, p := range prices {
		at := start.Add(time.Duration(i) * step)
		if end := at.Add(step); !end.After(cutoff) {
			bars = append(bars, binancepublic.Kline{Open: at, Close: end, O: p[0], H: p[1], L: p[2], C: p[3], BaseVolume: "1"})
		}
	}
	return bars[max(0, len(bars)-count):], nil
}

func TestBoardPageReadsReviewCandidatesAndReplay(t *testing.T) {
	start := time.Date(2025, 12, 20, 0, 0, 0, 0, time.UTC)
	feed := &reviewBoardFeed{start: start}
	h, err := board.New(nil, board.WithBinance(feed))
	if err != nil {
		t.Fatal(err)
	}
	cs := boardClient(t, board.NewPageReader(h), nil)
	query := "from=2025-12-20T12:00:00Z&to=2025-12-20T15:00:00Z&higher=4h&lower=1h&kind=fvg&direction=long"
	res, err := callBoardPage(t, cs, map[string]any{"path": "/review-candidates", "query": query})
	if err != nil || res.IsError {
		t.Fatalf("board_page failed: %v, %+v", err, res)
	}
	page := resultText(t, res)
	for _, text := range []string{"review-v1", "BTCUSDT | FVG | 46222 – 46804", "45900 | 47000 | 롱", "ETHUSDT | 4h · 바이낸스 현물 봉을 불러오지 못했습니다"} {
		if !strings.Contains(page, text) {
			t.Errorf("board_page missing %q in:\n%s", text, page)
		}
	}

	reads := feed.reads.Load()
	get := func(path string) string {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s: %d %s", path, w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	body := get("/review-candidates?" + query)
	short := get("/review-candidates?" + strings.Replace(query, "direction=long", "direction=short", 1))
	if feed.reads.Load() != reads || strings.Contains(short, "BTCUSDT") {
		t.Fatal("direction filter should reuse the scan and hide the long row")
	}
	match := regexp.MustCompile(`href="([^"]+)">스윕 직전부터 연습`).FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("candidate has no replay link: %s", body)
	}
	replay := get(html.UnescapeString(match[1]))
	data := regexp.MustCompile(`(?s)<div class="chart-data" hidden>(.*?)</div>`).FindStringSubmatch(replay)
	if len(data) != 2 {
		t.Fatalf("replay has no chart data: %s", replay)
	}
	var chart struct {
		Last int64 `json:"last_t"`
		Bars []struct {
			Open int64 `json:"t"`
		} `json:"bars"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(data[1])), &chart); err != nil {
		t.Fatal(err)
	}
	sweep := start.Add(14 * time.Hour)
	if want := sweep.Add(-time.Hour).Unix(); chart.Last != want || len(chart.Bars) == 0 || chart.Bars[len(chart.Bars)-1].Open != want {
		t.Fatalf("replay ends at %d with %d bars, want last open %d", chart.Last, len(chart.Bars), want)
	}
}
