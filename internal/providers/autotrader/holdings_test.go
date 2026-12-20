package autotrader

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReadHoldings(t *testing.T) {
	for _, tc := range []struct {
		market string
		status int
		body   string
		code   ErrorCode
	}{
		{"kr", 200, `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0.5,"accounts":[{"account":"raw-123456789","status":"ok","positions":[{"symbol":"005930","quantity":"9007199254740993.0100","average_cost":null},{"symbol":"000660"},{"symbol":"035720","quantity":null}]},{"account":"raw-987654321","status":"error","error_class":"timeout","positions":[]}]}`, ""},
		{"us", 200, `{"market":"us","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":0,"accounts":[]}`, ""},
		{"crypto", 404, `{"detail":"feature disabled"}`, ErrorCodeFeatureOff},
		{"kr", 200, `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","accounts":[]}`, ErrorCodeSchemaMismatch},
	} {
		t.Run(tc.market+"/"+string(tc.code), func(t *testing.T) {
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
				return
			}
			if result.CacheAgeSeconds != 0.5 || len(result.Accounts) != 2 || result.Skipped != 1 {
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
