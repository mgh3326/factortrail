package chartapi

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

var testToken = strings.Repeat("t", 17)

func TestNewRefusesNonLoopbackURLsAndShortTokens(t *testing.T) {
	for _, tc := range []struct{ url, token string }{
		{"http://api.example.com:8793", testToken},
		{"http://0.0.0.0:8793", testToken},
		{"ftp://127.0.0.1:8793", testToken},
		{"http://127.0.0.1:8793/v1", testToken},
		{"http://127.0.0.1:8793", "short"},
	} {
		if _, err := New(tc.url, tc.token); err == nil {
			t.Errorf("New(%q) accepted", tc.url)
		}
	}
	for _, u := range []string{"http://127.0.0.1:8793", "http://localhost:8793", "http://[::1]:8793"} {
		if _, err := New(u, testToken); err != nil {
			t.Errorf("New(%q): %v", u, err)
		}
	}
}

func TestBarsSendsBearerTokenQueryAndDecodesStatuses(t *testing.T) {
	var gotAuth string
	var gotQuery url.Values
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotQuery = r.URL.Query()
		if r.URL.Path != BarsPath {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"bars":[`+
			`{"time":"2026-03-01T00:00:00Z","status":"no_trade"},`+
			`{"time":"2026-03-01T00:01:00Z","status":"confirmed","open":"1","high":"2","low":"0.5","close":"1.5","volume":"3"},`+
			`{"time":"2026-03-01T00:02:00Z","status":"not_collected"}]}`)
	}))
	defer srv.Close()

	c, err := New(srv.URL, testToken)
	if err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	resp, err := c.Bars(context.Background(), Query{
		Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC", Interval: Interval1m,
		From: from, To: from.Add(3 * time.Minute),
	})
	if err != nil {
		t.Fatal(err)
	}
	if gotAuth != "Bearer "+testToken {
		t.Fatalf("Authorization = %q, want the bearer token", gotAuth)
	}
	if gotQuery.Get("symbol") != "KRW-BTC" || gotQuery.Get("venue") != "upbit" || gotQuery.Get("market") != "crypto" ||
		gotQuery.Get("interval") != "1m" || gotQuery.Get("from") != "2026-03-01T00:00:00Z" || gotQuery.Get("to") != "2026-03-01T00:03:00Z" {
		t.Fatalf("query = %v", gotQuery)
	}
	if _, ok := gotQuery["session"]; ok {
		t.Fatalf("empty Session sent session=%q", gotQuery.Get("session"))
	}
	if len(resp.Bars) != 3 {
		t.Fatalf("bars = %+v", resp.Bars)
	}
	if resp.Bars[0].Status != StatusNoTrade || resp.Bars[0].Bar != nil {
		t.Fatalf("no_trade bar = %+v", resp.Bars[0])
	}
	if b := resp.Bars[1].Bar; resp.Bars[1].Status != StatusConfirmed || b == nil || b.High != "2" || b.Low != "0.5" || b.Volume != "3" {
		t.Fatalf("confirmed bar = %+v", resp.Bars[1])
	}
	if resp.Bars[2].Status != StatusNotCollected || resp.Bars[2].Bar != nil {
		t.Fatalf("not_collected bar = %+v", resp.Bars[2])
	}
}

func TestBarsSendsSessionParamWhenSet(t *testing.T) {
	for _, session := range []string{"pre", "post"} {
		var gotQuery url.Values
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotQuery = r.URL.Query()
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"bars":[]}`)
		}))
		c, err := New(srv.URL, testToken)
		if err != nil {
			srv.Close()
			t.Fatal(err)
		}
		from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		_, err = c.Bars(context.Background(), Query{
			Market: "us", Venue: "NYSE", Session: session, Symbol: "F", Interval: Interval1m,
			From: from, To: from.Add(time.Minute),
		})
		srv.Close()
		if err != nil {
			t.Fatalf("%s read: %v", session, err)
		}
		if gotQuery.Get("session") != session {
			t.Errorf("session = %q, want %q (query %v)", gotQuery.Get("session"), session, gotQuery)
		}
	}
}

func TestBarsMapsHTTPFailuresToErrors(t *testing.T) {
	for code, want := range map[int]error{
		http.StatusNotFound:           ErrUnsupported,
		http.StatusBadRequest:         ErrInvalid,
		http.StatusUnauthorized:       ErrUnavailable,
		http.StatusServiceUnavailable: ErrUnavailable,
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			_, _ = io.WriteString(w, `{"error":"x","message":"secret body must not surface"}`)
		}))
		c, err := New(srv.URL, testToken)
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Bars(context.Background(), Query{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC", Interval: Interval1m,
			From: time.Unix(0, 0).UTC(), To: time.Unix(60, 0).UTC()})
		if !errors.Is(err, want) {
			t.Errorf("status %d: err = %v, want %v", code, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("status %d: error echoes the body: %v", code, err)
		}
		srv.Close()
	}
}

func TestDecodeReadsFillStateAndAcceptsABodyWithoutFill(t *testing.T) {
	for _, state := range []string{"none", "ok", "partial", "timeout", "rate_limited", "busy", "error", "unavailable", "mystery"} {
		resp, err := decode([]byte(`{"bars":[],"fill":{"state":"` + state + `"}}`))
		if err != nil || string(resp.Fill) != state {
			t.Errorf("fill state %q: fill = %q, err = %v", state, resp.Fill, err)
		}
	}
	resp, err := decode([]byte(`{"bars":[{"time":"2026-03-01T00:00:00Z","status":"no_trade"}]}`))
	if err != nil {
		t.Fatalf("body without fill: %v", err)
	}
	if len(resp.Bars) != 1 || resp.Fill != "" {
		t.Fatalf("body without fill = %+v, want one bar and an empty state", resp)
	}
}

func TestRouteMapsOnlySupportedSymbols(t *testing.T) {
	if s, err := Route("UPBIT", "BTCKRW"); err != nil || s != (Series{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC"}) {
		t.Fatalf("UPBIT:BTCKRW = %+v, %v", s, err)
	}
	if s, err := Route("BINANCE", "BTCUSDT"); err != nil || s != (Series{Market: "crypto", Venue: "binance", Symbol: "BTCUSDT"}) {
		t.Fatalf("BINANCE:BTCUSDT = %+v, %v", s, err)
	}
	for _, sym := range [][2]string{{"UPBIT", "BTCBTC"}, {"UPBIT", "BTCUSDT"}, {"UPBIT", "KRW"}, {"BINANCE", "BTCKRW"}, {"BINANCE", "USDT"}, {"KRX", "005930"}} {
		if _, err := Route(sym[0], sym[1]); !errors.Is(err, ErrUnsupportedSymbol) {
			t.Errorf("Route(%s, %s) err = %v, want unsupported", sym[0], sym[1], err)
		}
	}
}

func TestBarsNoFillAndMetadata(t *testing.T) {
	from := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	c, err := New("http://localhost:8793", testToken)
	if err != nil {
		t.Fatal(err)
	}
	const query = BarsPath + "?from=2026-03-01T00%3A00%3A00Z&interval=1m&market=crypto&symbol=KRW-BTC&to=2026-03-01T00%3A01%3A00Z&venue=upbit"
	for _, tc := range []struct {
		noFill  bool
		wantURL string
	}{
		{false, query},
		{true, strings.Replace(query, "?from", "?fill=none&from", 1)},
	} {
		c.client.Transport = chartRoundTrip(func(req *http.Request) (*http.Response, error) {
			if got := req.URL.RequestURI(); got != tc.wantURL {
				t.Errorf("request = %s, want %s", got, tc.wantURL)
			}
			const body = `{"write_mode":"write","fill":{"state":"skipped","inserted":3,"continuing":true,"write_error":"upstream text"}}`
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
		})
		resp, err := c.Bars(context.Background(), Query{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC",
			Interval: Interval1m, From: from, To: from.Add(time.Minute), NoFill: tc.noFill})
		if err != nil || resp.Fill != FillSkipped || resp.WriteMode != "write" || resp.Inserted != 3 || !resp.Continuing || !resp.WriteError {
			t.Fatalf("Bars = %+v, %v", resp, err)
		}
	}
}

type chartRoundTrip func(*http.Request) (*http.Response, error)

func (f chartRoundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }
