package binancepublic

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

type binanceRoundTrip func(*http.Request) (*http.Response, error)

func (f binanceRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// klines_btcusdt_1h.json is a recorded answer of GET /api/v3/klines for
// BTCUSDT 1h, endTime=1765620000000, limit=6: five closed bars and the bar that
// opens at endTime (1765620000000 = 2025-12-13T10:00:00Z).
func fixture(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("testdata/klines_btcusdt_1h.json")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func serve(t *testing.T, h http.HandlerFunc) *Reader {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return newReader(srv.URL, klinesPath, nil)
}

func TestClosedUntilNeverReturnsABarThatClosesAfterCutoff(t *testing.T) {
	body := fixture(t)
	r := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	cutoff := time.UnixMilli(1765620000000).UTC() // the instant the 09:00 bar closes
	bars, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", cutoff, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 5 {
		t.Fatalf("got %d bars, want 5 (the 10:00 bar is still open)", len(bars))
	}
	for _, b := range bars {
		if b.Close.After(cutoff) {
			t.Errorf("bar %v closes at %v, after cutoff %v", b.Open, b.Close, cutoff)
		}
	}
	last := bars[len(bars)-1]
	if !last.Close.Equal(cutoff) || last.C != "90422.57000000" {
		t.Errorf("last bar = %+v", last)
	}
	if bars[0].O != "90371.81000000" || bars[0].BaseVolume != "103.66062000" {
		t.Errorf("first bar decimals = %+v", bars[0])
	}
}

func TestClosedUntilCutoffInsideABarExcludesIt(t *testing.T) {
	body := fixture(t)
	r := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	cutoff := time.UnixMilli(1765620000000 - 1).UTC() // one millisecond before the 09:00 bar closes
	bars, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", cutoff, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(bars) != 4 {
		t.Fatalf("got %d bars, want 4", len(bars))
	}
	if bars[3].Close.After(cutoff) {
		t.Errorf("returned a bar closing at %v after cutoff %v", bars[3].Close, cutoff)
	}
}

func TestClosedUntilKeepsTheNewestCountBars(t *testing.T) {
	body := fixture(t)
	r := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(body) })
	bars, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", time.UnixMilli(1765620000000).UTC(), 2)
	if err != nil || len(bars) != 2 {
		t.Fatalf("got %d, %v", len(bars), err)
	}
	if !bars[1].Close.After(bars[0].Close) {
		t.Error("bars are not oldest first")
	}
}

func TestRequestShape(t *testing.T) {
	var got *http.Request
	r := serve(t, func(w http.ResponseWriter, req *http.Request) { got = req; _, _ = w.Write([]byte("[]")) })
	if _, err := r.ClosedUntil(context.Background(), "ETHUSDT", "4h", time.UnixMilli(1765620000000), 10); err != nil {
		t.Fatal(err)
	}
	if got.Method != http.MethodGet || got.URL.Path != "/api/v3/klines" {
		t.Errorf("request = %s %s", got.Method, got.URL.Path)
	}
	want := url.Values{"symbol": {"ETHUSDT"}, "interval": {"4h"}, "endTime": {"1765620000000"}, "limit": {"11"}}
	if got.URL.RawQuery != want.Encode() {
		t.Errorf("query = %s, want %s", got.URL.RawQuery, want.Encode())
	}
	for _, h := range []string{"Authorization", "X-Mbx-Apikey", "Cookie"} {
		if got.Header.Get(h) != "" {
			t.Errorf("header %s was sent", h)
		}
	}
}

func TestRefusals(t *testing.T) {
	called := false
	r := serve(t, func(http.ResponseWriter, *http.Request) { called = true })
	now := time.Now()
	for name, f := range map[string]func() error{
		"symbol":    func() error { _, e := r.ClosedUntil(context.Background(), "btc/usdt", "1h", now, 5); return e },
		"tf":        func() error { _, e := r.ClosedUntil(context.Background(), "BTCUSDT", "5m", now, 5); return e },
		"count 0":   func() error { _, e := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", now, 0); return e },
		"count big": func() error { _, e := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", now, MaxCount+1); return e },
		"cutoff":    func() error { _, e := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", time.Time{}, 5); return e },
	} {
		if err := f(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if called {
		t.Error("an invalid request reached the network")
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hit = true }))
	defer other.Close()
	r := serve(t, func(w http.ResponseWriter, req *http.Request) { http.Redirect(w, req, other.URL, http.StatusFound) })
	if _, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", time.Now(), 5); !errors.Is(err, ErrUnavailable) {
		t.Errorf("err = %v, want ErrUnavailable", err)
	}
	if hit {
		t.Error("the redirect target was contacted")
	}
}

func TestBadAnswersAreUnavailable(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
	}{
		"5xx":              {500, `[]`},
		"429":              {429, `{"code":-1003,"msg":"too many"}`},
		"not json":         {200, `<html>`},
		"short row":        {200, `[[1,"1"]]`},
		"wrong bar length": {200, `[[1765602000000,"1","1","1","1","1",1765605599998,"0",1,"0","0","0"]]`},
		"empty price":      {200, `[[1765602000000,"","1","1","1","1",1765605599999,"0",1,"0","0","0"]]`},
	} {
		r := serve(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = w.Write([]byte(tc.body))
		})
		if _, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", time.UnixMilli(1765620000000), 5); !errors.Is(err, ErrUnavailable) {
			t.Errorf("%s: err = %v, want ErrUnavailable", name, err)
		}
	}
}

func TestNewTargetsOnlyTheFixedHost(t *testing.T) {
	r := New()
	if r.base != "https://api.binance.com" {
		t.Errorf("base = %s", r.base)
	}
	if r.client.CheckRedirect == nil {
		t.Error("redirects are not disabled")
	}
}

func TestUSDmUsesOnlyItsPublicKlineEndpoint(t *testing.T) {
	var got *http.Request
	r := NewUSDmWithTransport(binanceRoundTrip(func(req *http.Request) (*http.Response, error) {
		got = req.Clone(req.Context())
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`[]`))}, nil
	}))
	_, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", time.UnixMilli(1765620000000), 5)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.SpotInstruments(context.Background(), "USDT"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("USD-M reader accepted a spot path: %v", err)
	}
	if got.URL.Scheme != "https" || got.URL.Host != "fapi.binance.com" || got.URL.Path != "/fapi/v1/klines" || got.Method != http.MethodGet {
		t.Fatalf("request = %s %s", got.Method, got.URL)
	}
	for _, h := range []string{"Authorization", "X-Mbx-Apikey", "Cookie"} {
		if got.Header.Get(h) != "" {
			t.Errorf("header %s was sent", h)
		}
	}
}

func TestUSDmRefusesRedirect(t *testing.T) {
	hit := false
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { hit = true }))
	defer other.Close()
	r := NewUSDmWithTransport(binanceRoundTrip(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": []string{other.URL}}, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
	}))
	if _, err := r.ClosedUntil(context.Background(), "BTCUSDT", "1h", time.Now(), 5); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("redirect err = %v", err)
	}
	if hit {
		t.Fatal("redirect target was contacted")
	}
}

func TestSpotInstrumentsKeepsTradingPairsOfOneQuote(t *testing.T) {
	body, err := os.ReadFile("testdata/exchangeinfo_spot.json")
	if err != nil {
		t.Fatal(err)
	}
	var seen *http.Request
	r := serve(t, func(w http.ResponseWriter, req *http.Request) { seen = req; _, _ = w.Write(body) })
	got, err := r.SpotInstruments(context.Background(), "USDT")
	if err != nil {
		t.Fatal(err)
	}
	want := []Instrument{{"BTCUSDT", "BTC", "USDT"}, {"ETHUSDT", "ETH", "USDT"}, {"WBTCUSDT", "WBTC", "USDT"}}
	if len(got) != len(want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("instrument %d = %+v, want %+v", i, got[i], want[i])
		}
	}
	if seen.URL.Path != "/api/v3/exchangeInfo" || seen.URL.Query().Get("symbolStatus") != "TRADING" || len(seen.Header.Values("Authorization")) != 0 {
		t.Errorf("request = %v", seen.URL)
	}
}

func TestSpotInstrumentsRefusesBadQuoteAndFailedAnswers(t *testing.T) {
	r := serve(t, func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", http.StatusTeapot) })
	if _, err := r.SpotInstruments(context.Background(), "usdt"); !errors.Is(err, ErrInvalid) {
		t.Errorf("bad quote err = %v", err)
	}
	if _, err := r.SpotInstruments(context.Background(), "USDT"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("status err = %v", err)
	}
	empty := serve(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(`{"symbols":[]}`)) })
	if _, err := empty.SpotInstruments(context.Background(), "USDT"); !errors.Is(err, ErrUnavailable) {
		t.Errorf("empty list err = %v", err)
	}
}

func TestFifteenMinuteClosedUntilCountsAcrossMissingSlots(t *testing.T) {
	const step = 15 * time.Minute
	cutoff := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	r := serve(t, func(w http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()
		// Model a missing candle two slots back. A count-based request can
		// still return two candles by reaching back three slots.
		offsets := []int{3, 1, 0}
		if q.Has("startTime") {
			offsets = []int{1}
		}
		var rows [][]any
		for _, offset := range offsets {
			at := cutoff.Add(-time.Duration(offset) * step)
			rows = append(rows, []any{at.UnixMilli(), "1", "2", "1", "2", "1", at.Add(step).UnixMilli() - 1})
		}
		if err := json.NewEncoder(w).Encode(rows); err != nil {
			t.Error(err)
		}
	})
	bars, err := r.ClosedUntil(context.Background(), "BTCUSDT", "15m", cutoff, 2)
	if err != nil || len(bars) != 2 || !bars[0].Open.Equal(cutoff.Add(-3*step)) || !bars[1].Close.Equal(cutoff) {
		t.Fatalf("count-based read = %+v, %v", bars, err)
	}
}

func TestOneMinuteClosedRangeAndCutoff(t *testing.T) {
	from := time.Unix(1609459200, 0).UTC()
	cutoff := from.Add(2 * time.Minute)
	const body = `[
		[1609459200000,"10","11","9","10","1",1609459259999],
		[1609459260000,"10","12","10","11","1",1609459319999],
		[1609459320000,"11","12","10","11","1",1609459379999]
	]`
	for _, tc := range []struct {
		name  string
		query url.Values
		read  func(*Reader) ([]Kline, error)
	}{
		{
			name:  "range",
			query: url.Values{"symbol": {"BTCUSDT"}, "interval": {"1m"}, "startTime": {"1609459200000"}, "endTime": {"1609459319999"}, "limit": {"2"}},
			read: func(r *Reader) ([]Kline, error) {
				return r.ClosedRange(context.Background(), "BTCUSDT", "1m", from, cutoff)
			},
		},
		{
			name:  "cutoff inside open minute",
			query: url.Values{"symbol": {"BTCUSDT"}, "interval": {"1m"}, "endTime": {"1609459340000"}, "limit": {"3"}},
			read: func(r *Reader) ([]Kline, error) {
				return r.ClosedUntil(context.Background(), "BTCUSDT", "1m", cutoff.Add(20*time.Second), 2)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := NewWithTransport(binanceRoundTrip(func(req *http.Request) (*http.Response, error) {
				if req.URL.RawQuery != tc.query.Encode() {
					t.Errorf("query = %q, want %q", req.URL.RawQuery, tc.query.Encode())
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			}))
			bars, err := tc.read(r)
			if err != nil {
				t.Fatal(err)
			}
			if len(bars) != 2 || !bars[0].Open.Equal(from) || !bars[1].Close.Equal(cutoff) {
				t.Fatalf("closed bars = %+v, want exactly two completed minutes", bars)
			}
		})
	}
}

func TestRateLimitAnswersAreTold(t *testing.T) {
	for status, limited := range map[int]bool{429: true, 418: true, 403: false, 500: false} {
		r := serve(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) })
		from := time.UnixMilli(1765602000000).UTC()
		_, err := r.ClosedRange(context.Background(), "BTCUSDT", "1h", from, from.Add(time.Hour))
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrRateLimited) != limited {
			t.Errorf("%d: err = %v, rate limited want %v", status, err, limited)
		}
	}
}
