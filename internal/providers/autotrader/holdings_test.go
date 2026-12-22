package autotrader

import (
	"context"
	"errors"
	"fmt"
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

func TestHoldingNumericFields(t *testing.T) {
	read := func(t *testing.T, body string) Holdings {
		t.Helper()
		s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(body))
		}))
		defer s.Close()
		p := newProvider(t, s.URL, nil)
		result, err := p.ReadHoldings(context.Background(), "kr")
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	single := func(position string) string {
		return `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":null,"accounts":[{"account":"kis_live","status":"ok","positions":[` + position + `]}]}`
	}
	str := func(s *string) string {
		if s == nil {
			return "<nil>"
		}
		return *s
	}

	t.Run("table", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			position string
			kept     bool
			quantity string
			others   [5]string
		}{
			{"matching long", `{"symbol":"005930","quantity":"9007199254740993.0100","average_cost":"98765.432100","current_price":"0","evaluation_amount":"123456789012345678901234567890.000001","profit_loss":"-0.00000001","profit_rate":"12.50"}`, true,
				"9007199254740993.0100", [5]string{"98765.432100", "0", "123456789012345678901234567890.000001", "-0.00000001", "12.50"}},
			{"matching negative", `{"symbol":"BTCUSDT","side":"short","quantity":"-0.125","average_cost":"-1","current_price":"-2.50","evaluation_amount":"-0","profit_loss":"-123.45","profit_rate":"-100.00"}`, true,
				"-0.125", [5]string{"-1", "-2.50", "-0", "-123.45", "-100.00"}},
			{"null", `{"symbol":"005930","quantity":null,"average_cost":null,"current_price":null,"evaluation_amount":null,"profit_loss":null,"profit_rate":null}`, true,
				"<nil>", [5]string{"<nil>", "<nil>", "<nil>", "<nil>", "<nil>"}},
			{"others absent", `{"symbol":"005930","quantity":"1"}`, true,
				"1", [5]string{"<nil>", "<nil>", "<nil>", "<nil>", "<nil>"}},
			{"quantity absent", `{"symbol":"005930","average_cost":"2"}`, false, "", [5]string{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				result := read(t, single(tc.position))
				positions := result.Accounts[0].Positions
				if !tc.kept {
					if len(positions) != 0 || result.Skipped != 1 {
						t.Fatalf("positions = %+v, skipped = %d", positions, result.Skipped)
					}
					return
				}
				if len(positions) != 1 || result.Skipped != 0 {
					t.Fatalf("positions = %+v, skipped = %d", positions, result.Skipped)
				}
				position := positions[0]
				got := [5]string{str(position.AverageCost), str(position.CurrentPrice), str(position.EvaluationAmount), str(position.ProfitLoss), str(position.ProfitRate)}
				if str(position.Quantity) != tc.quantity || got != tc.others {
					t.Fatalf("position = %+v, quantity = %q, others = %v", position, str(position.Quantity), got)
				}
			})
		}
	})

	t.Run("any other string", func(t *testing.T) {
		for _, value := range []string{"", " 1", "1 ", "+1", ".5", "1.", "1e3", "NaN", "Infinity", "1,000", "0x10"} {
			t.Run(fmt.Sprintf("%q", value), func(t *testing.T) {
				result := read(t, single(fmt.Sprintf(`{"symbol":"005930","quantity":%q}`, value)))
				if len(result.Accounts[0].Positions) != 0 || result.Skipped != 1 {
					t.Fatalf("value %q: positions = %+v, skipped = %d", value, result.Accounts[0].Positions, result.Skipped)
				}
			})
		}
	})

	t.Run("each field NaN", func(t *testing.T) {
		for _, field := range []string{"quantity", "average_cost", "current_price", "evaluation_amount", "profit_loss", "profit_rate"} {
			t.Run(field, func(t *testing.T) {
				v := func(name string) string {
					if name == field {
						return "NaN"
					}
					return "1"
				}
				position := fmt.Sprintf(`{"symbol":"005930","quantity":%q,"average_cost":%q,"current_price":%q,"evaluation_amount":%q,"profit_loss":%q,"profit_rate":%q}`,
					v("quantity"), v("average_cost"), v("current_price"), v("evaluation_amount"), v("profit_loss"), v("profit_rate"))
				result := read(t, single(position))
				if len(result.Accounts[0].Positions) != 0 || result.Skipped != 1 {
					t.Fatalf("field %s: positions = %+v, skipped = %d", field, result.Accounts[0].Positions, result.Skipped)
				}
			})
		}
	})

	t.Run("bad row between good rows and second account", func(t *testing.T) {
		body := `{"market":"kr","read_at":"2026-12-21T07:52:00+09:00","cache_age_seconds":null,"accounts":[
			{"account":"kis_live","status":"ok","positions":[
				{"symbol":"005930","quantity":"9007199254740993.0100","average_cost":"-12.3450"},
				{"symbol":"000660","quantity":"2","average_cost":"NaN","profit_rate":"1,000"},
				{"symbol":"035720","quantity":"-3.5","current_price":"0.10"}
			]},
			{"account":"toss_live","status":"ok","positions":[{"symbol":"AAPL","quantity":"1.000000","average_cost":"200.00"}]}
		]}`
		result := read(t, body)
		if result.Skipped != 1 || len(result.Accounts) != 2 {
			t.Fatalf("result = %+v", result)
		}
		first, second := result.Accounts[0], result.Accounts[1]
		if first.Status != "ok" || first.Source != HoldingSourceBroker || len(first.Positions) != 2 {
			t.Fatalf("first account = %+v", first)
		}
		if p := first.Positions[0]; p.Symbol != "005930" || str(p.Quantity) != "9007199254740993.0100" || str(p.AverageCost) != "-12.3450" {
			t.Fatalf("first good position = %+v", p)
		}
		if p := first.Positions[1]; p.Symbol != "035720" || str(p.Quantity) != "-3.5" || str(p.CurrentPrice) != "0.10" {
			t.Fatalf("second good position = %+v", p)
		}
		if second.Status != "ok" || second.Label != "계좌 2" || len(second.Positions) != 1 ||
			second.Positions[0].Symbol != "AAPL" || str(second.Positions[0].Quantity) != "1.000000" ||
			str(second.Positions[0].AverageCost) != "200.00" {
			t.Fatalf("second account = %+v", second)
		}
	})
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
