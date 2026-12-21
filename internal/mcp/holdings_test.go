package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestHoldingsTool(t *testing.T) {
	var disabled atomic.Bool
	var requests atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/holdings" ||
			r.Header.Get(autotrader.TokenHeader) != testToken {
			t.Error("expected an authenticated holdings GET")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if disabled.Load() {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.URL.RawQuery {
		case "market=kr":
			fmt.Fprint(w, `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":12,"accounts":[
				{"account":"123456789-01","status":"ok","cash":"999","positions":[{"symbol":"005930","quantity":"12.000","average_cost":"189400.00"},{"symbol":"000660","quantity":"1"},{"symbol":"BAD"}]},
				{"account":"987654321-02","status":"ok","positions":[{"symbol":"005930","quantity":"9007199254740993.01","average_cost":null}]},
				{"account":"9988776655","status":"error","error_class":"timeout","positions":[]}
			]}`)
		case "market=us":
			fmt.Fprint(w, `{"market":"us","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":null,"accounts":[{"account":"manual","status":"ok","positions":[{"symbol":"AAPL","quantity":"1"}]}]}`)
		case "market=crypto":
			fmt.Fprint(w, `{"market":"crypto","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[{"account":"upbit","status":"ok","positions":[{"symbol":"KRW-BTC","quantity":"1"},{"symbol":"BTC-ETH","quantity":"2"}]}]}`)
		case "market=crypto_futures":
			fmt.Fprint(w, `{"market":"crypto_futures","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[{"account":"binance","status":"ok","positions":[{"symbol":"BTCUSDT","side":"short","quantity":"0.12500000","average_cost":"98765.432100"}]}]}`)
		default:
			t.Errorf("unexpected query %s", r.URL.RawQuery)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(upstream.Close)
	tokenPath := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenPath, []byte(testToken), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := autotrader.New(autotrader.Config{BaseURL: upstream.URL, TokenFile: tokenPath})
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewHandler(Options{Profile: "retro", Version: "test", Holdings: reader})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(h)
	t.Cleanup(httpServer.Close)
	s := &retroServer{mcp: httpServer}

	result := s.call(t, "holdings", map[string]any{"market": "kr", "symbol": "005930"})
	got := decode[holdingsOutput](t, result)
	if got.Market != "kr" || got.Skipped != 1 || len(got.Accounts) != 3 || got.CacheAgeSeconds == nil || *got.CacheAgeSeconds != 12 || got.ReadAt.IsZero() {
		t.Fatalf("result = %+v", got)
	}
	first, second, failed := got.Accounts[0], got.Accounts[1], got.Accounts[2]
	if first.Label != "계좌 1" || second.Label != "계좌 2" || first.Source != "unknown" ||
		len(first.Positions) != 1 || len(second.Positions) != 1 ||
		first.Positions[0].AverageCost == nil || *first.Positions[0].AverageCost != "189400.00" ||
		second.Positions[0].Quantity == nil || *second.Positions[0].Quantity != "9007199254740993.01" ||
		second.Positions[0].AverageCost != nil ||
		first.CacheAgeSeconds == nil || *first.CacheAgeSeconds != *got.CacheAgeSeconds || !failed.ReadAt.Equal(got.ReadAt) ||
		failed.Status != "error" || failed.Positions != nil || failed.ErrorClass != "timeout" {
		t.Fatalf("accounts = %+v", got.Accounts)
	}
	for _, private := range []string{`"cash"`, `"account"`, "123456789", "987654321", "9988776655"} {
		if strings.Contains(string(result.StructuredContent), private) || strings.Contains(result.text(), private) {
			t.Errorf("result exposes %q", private)
		}
	}
	defaults := decode[holdingsOutput](t, s.call(t, "holdings", map[string]any{}))
	if defaults.Market != "kr" || len(defaults.Accounts) == 0 || len(defaults.Accounts[0].Positions) != 2 {
		t.Fatalf("default result = %+v", defaults)
	}
	unknownAge := decode[holdingsOutput](t, s.call(t, "holdings", map[string]any{"market": "us"}))
	if len(unknownAge.Accounts) != 1 || len(unknownAge.Accounts[0].Positions) != 1 || unknownAge.CacheAgeSeconds != nil ||
		unknownAge.Accounts[0].CacheAgeSeconds != nil || unknownAge.Accounts[0].Source != autotrader.HoldingSourceManual || !strings.Contains(unknownAge.Note, "unknown") {
		t.Fatalf("result with unknown cache age = %+v", unknownAge)
	}
	for _, tc := range []struct{ market, input, want string }{
		{"us", "aapl", "AAPL"}, {"crypto", "btc", "KRW-BTC"}, {"crypto", "btc-eth", "BTC-ETH"},
	} {
		got := decode[holdingsOutput](t, s.call(t, "holdings", map[string]any{"market": tc.market, "symbol": tc.input}))
		if len(got.Accounts) != 1 || len(got.Accounts[0].Positions) != 1 || got.Accounts[0].Positions[0].Symbol != tc.want {
			t.Errorf("%s %s returned %+v", tc.market, tc.input, got.Accounts)
		}
	}
	futures := decode[holdingsOutput](t, s.call(t, "holdings", map[string]any{"market": "crypto_futures", "symbol": "btcusdt"}))
	if futures.Market != "crypto_futures" || len(futures.Accounts) != 1 || len(futures.Accounts[0].Positions) != 1 ||
		futures.Accounts[0].Positions[0].Quantity == nil || *futures.Accounts[0].Positions[0].Quantity != "0.12500000" ||
		futures.Accounts[0].Positions[0].AverageCost == nil || *futures.Accounts[0].Positions[0].AverageCost != "98765.432100" ||
		futures.Accounts[0].Positions[0].Side == nil || *futures.Accounts[0].Positions[0].Side != "short" {
		t.Fatalf("crypto futures result = %+v", futures)
	}
	t.Run("reject explicit blank symbol before reading holdings", func(t *testing.T) {
		before := requests.Load()
		for _, symbol := range []string{"", "   ", "\u00a0"} {
			got := s.call(t, "holdings", map[string]any{"market": "kr", "symbol": symbol})
			if !got.IsError || !strings.Contains(got.text(), "종목 코드가 올바르지 않습니다.") {
				t.Errorf("symbol %q: expected invalid input, isError = %t", symbol, got.IsError)
			}
		}
		if got := requests.Load() - before; got != 0 {
			t.Errorf("blank symbols triggered %d holdings requests", got)
		}
	})
	disabled.Store(true)
	if off := s.call(t, "holdings", map[string]any{"market": "crypto"}); !off.IsError || !strings.Contains(off.text(), "꺼져") {
		t.Fatalf("disabled result = %+v", off)
	}
}
