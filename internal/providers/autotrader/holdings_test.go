package autotrader

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestReadHoldings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		market string
		status int
		body   string
		code   ErrorCode
	}{
		{"known age", "kr", 200, `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0.5,"accounts":[{"account":"raw-123456789","status":"ok","positions":[{"symbol":"005930","quantity":"9007199254740993.0100","average_cost":null},{"symbol":"000660"},{"symbol":"035720","quantity":null}]},{"account":"raw-987654321","status":"error","error_class":"timeout","positions":[]}]}`, ""},
		{"zero age", "us", 200, `{"market":"us","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[]}`, ""},
		{"disabled", "crypto", 404, `{"detail":"feature disabled"}`, ErrorCodeFeatureOff},
		{"unknown age", "us", 200, `{"market":"us","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":null,"accounts":[]}`, ""},
		{"crypto futures", "crypto_futures", 200, `{"market":"crypto_futures","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[{"account":"binance","status":"ok","positions":[{"symbol":"BTCUSDT","side":"short","quantity":"0.125","average_cost":"98765.432100"}]}]}`, ""},
		{"missing read time", "kr", 200, `{"market":"kr","cache_age_seconds":null,"accounts":[]}`, ErrorCodeSchemaMismatch},
		{"missing accounts", "kr", 200, `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":null}`, ErrorCodeSchemaMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/trading/api/holdings" ||
					r.URL.RawQuery != "market="+tc.market || r.Header.Get(TokenHeader) != testToken {
					t.Error("expected the authenticated holdings GET on the configured origin")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer s.Close()
			p := newProvider(t, s.URL+"/retro-prefix", nil)
			result, err := p.ReadHoldings(context.Background(), tc.market)
			if tc.code != "" {
				var callErr *CallError
				if !errors.As(err, &callErr) || callErr.Code != tc.code {
					t.Fatalf("err = %v, want %s", err, tc.code)
				}
				return
			}
			if err != nil || result.Market != tc.market || result.ReadAt.IsZero() || result.Accounts == nil {
				t.Fatalf("result = %+v, err = %v", result, err)
			}
			if tc.market != "kr" {
				if tc.market == "crypto_futures" {
					position := result.Accounts[0].Positions[0]
					if position.Side == nil || *position.Side != "short" || position.Quantity == nil || *position.Quantity != "0.125" ||
						position.AverageCost == nil || *position.AverageCost != "98765.432100" {
						t.Fatalf("futures position lost exact values or side: %+v", position)
					}
				}
				if (tc.name == "unknown age") != (result.CacheAgeSeconds == nil) {
					t.Fatalf("unexpected cache age: %v", result.CacheAgeSeconds)
				}
				return
			}
			if result.CacheAgeSeconds == nil || *result.CacheAgeSeconds != 0.5 || len(result.Accounts) != 2 || result.Skipped != 1 {
				t.Fatalf("result = %+v", result)
			}
			ok, failed := result.Accounts[0], result.Accounts[1]
			if ok.Label != "계좌 1" || ok.Status != "ok" || len(ok.Positions) != 2 ||
				ok.Positions[0].Quantity == nil || *ok.Positions[0].Quantity != "9007199254740993.0100" ||
				ok.Positions[0].AverageCost != nil || ok.Positions[1].Quantity != nil ||
				failed.Label != "계좌 2" || failed.Status != "error" || failed.Positions != nil || failed.ErrorClass != "timeout" {
				t.Fatalf("accounts = %+v", result.Accounts)
			}
		})
	}
}

type holdingsTransport func(*http.Request) (*http.Response, error)

func (f holdingsTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestHoldingsTimeoutIsSeparateFromRetro(t *testing.T) {
	transport := holdingsTransport(func(r *http.Request) (*http.Response, error) {
		deadline, ok := r.Context().Deadline()
		want := 25 * time.Second
		if r.URL.Path != "/trading/api/holdings" {
			want = 2 * time.Second
		}
		if remaining := time.Until(deadline); !ok || remaining < want-time.Second || remaining > want {
			t.Errorf("%s deadline remaining = %v, want about %v", r.URL.Path, remaining, want)
		}
		return nil, context.DeadlineExceeded
	})
	p := newProvider(t, "https://at.example", func(cfg *Config) {
		cfg.Timeout = 2 * time.Second
		cfg.Transport = transport
	})
	_, holdingsErr := p.ReadHoldings(context.Background(), "kr")
	_, retroErr := p.RetroPositions(context.Background(), &RetroPositionsParams{})
	for _, err := range []error{holdingsErr, retroErr} {
		var callErr *CallError
		if !errors.As(err, &callErr) || callErr.Code != ErrorCodeTimeout {
			t.Fatalf("timeout error = %v", err)
		}
	}
}

func TestHoldingsKeepsBalancesWhenOnlyQuotesFail(t *testing.T) {
	result, err := decodeHoldings([]byte(`{"market":"kr","read_at":"2026-01-02T07:52:00+09:00","cache_age_seconds":null,"accounts":[
  {"account":"kis_live","status":"error","error_class":"price_unavailable","positions":[{"symbol":"005930","quantity":"1","average_cost":"3000"},{"symbol":"000660","quantity":"2","average_cost":"4000","current_price":null}]},
  {"account":"toss_live","status":"error","error_class":"read_failed","positions":[{"symbol":"005930","quantity":"3"}]},
  {"account":"unknown","status":"error","error_class":"price_unavailable","positions":null}
 ]}`), "kr")
	if err != nil {
		t.Fatal(err)
	}
	quoted, failed, empty := result.Accounts[0], result.Accounts[1], result.Accounts[2]
	if quoted.Status != "ok" || quoted.ErrorClass != "price_unavailable" || len(quoted.Positions) != 2 ||
		quoted.Positions[1].CurrentPrice != nil || failed.Status != "error" || failed.Positions != nil ||
		empty.Status != "error" || empty.Positions != nil {
		t.Fatalf("accounts = %+v", result.Accounts)
	}
}
