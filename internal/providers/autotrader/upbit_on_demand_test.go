package autotrader

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUpbitCoinCallsUseExpectedRoutesGatesAndShapes(t *testing.T) {
	tests := []struct {
		name, path, header, response string
		call                         func(*KRResearch) error
	}{
		{
			name:     "upbit market snapshot",
			path:     upbitMarketSnapshotPath + "?limit=20&view=rankings",
			header:   "X-Research-Minutes-Ingest-Token",
			response: `{"snapshot_id":"snap-1","first_received_at":"2026-12-11T00:00:01+00:00","published_at":"2026-12-11T00:00:02+00:00","rankings":{"gainers":[{"market":"KRW-BTC","korean_name":"비트코인","english_name":"Bitcoin","trade_price":"123000000","signed_change_rate":"0.0123","acc_trade_price_24h":"98765432100","acc_trade_volume_24h":"1.5","provider_time":"2026-12-11T00:00:00+00:00","first_received_at":"2026-12-11T00:00:01+00:00"}],"losers":[],"traded_value":[]}}`,
			call: func(c *KRResearch) error {
				_, err := c.UpbitMarketSnapshot(context.Background(), 20)
				return err
			},
		},
		{
			name:     "coin temperature",
			path:     coinTemperaturePath + "?from=2026-12-04&to=2026-12-11",
			header:   krScoringTokenHeader,
			response: `{"schema_version":"crypto-market-temperature/v1","sessions":[{"session_date":"2026-12-11","definition_version":"crypto-market-temperature/v1","long_trend":55.5,"short_trend":40,"rising_share":null,"near_high":30,"overheat_minus_oversold":12.5,"composite":41.2}]}`,
			call: func(c *KRResearch) error {
				_, err := c.CoinMarketTemperatures(context.Background(), "2026-12-04", "2026-12-11")
				return err
			},
		},
		{
			name:     "coin signals",
			path:     coinSignalsPath + "?basis=confirmed&date=2026-12-11&limit=100&market=coin",
			header:   krScoringTokenHeader,
			response: `{"schema_version":"coin-signals/v1","session_date":"2026-12-11","total":1,"signals":[{"basis":"confirmed","symbol":"KRW-ETH","name":"이더리움","exchange":"UPBIT","signal":"high52","stage":"near","first_captured_at":"2026-12-11T00:10:00+00:00"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.CoinSignals(context.Background(), "2026-12-11")
				return err
			},
		},
		{
			name:     "coin benchmark compare",
			path:     benchmarkPrefix + "/compare?date=2026-12-11&market=coin&preset=vol&provider=quantus_signals",
			header:   krScoringTokenHeader,
			response: `{"provider":"quantus_signals","preset":"vol","session_date":"2026-12-11","market":"coin","benchmark_run_id":"run-1","benchmark_status":"complete","benchmark_total":12,"benchmark_observed":12,"benchmark_comparable_observed":10,"ours_run_id":"run-2","status":"complete","overlap_at_10":null,"overlap_all":8,"ours_only":["KRW-XRP"],"theirs_only":[{"symbol":"KRW-SOL","reason":"provider_null"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.CoinBenchmarkCompare(context.Background(), "quantus_signals", "vol", "2026-12-11")
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Method + " " + r.URL.RequestURI(); got != http.MethodGet+" "+tt.path {
					t.Errorf("request = %q, want %q", got, http.MethodGet+" "+tt.path)
				}
				if got := r.Header.Get(tt.header); got != "synthetic-token" {
					t.Errorf("%s = %q", tt.header, got)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()
			client, err := NewKRResearch(server.URL, "synthetic-token", "synthetic-token")
			if err != nil {
				t.Fatal(err)
			}
			if err := tt.call(client); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestUpbitCoinReadsDecodeRowsAndSessions(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case upbitMarketSnapshotPath:
			_, _ = w.Write([]byte(`{"snapshot_id":"snap-1","rankings":{"gainers":[{"market":"KRW-BTC","korean_name":"비트코인","trade_price":"123000000","signed_change_rate":"-0.0250","acc_trade_price_24h":"1000","provider_time":"2026-12-11T00:00:00+00:00"}],"losers":[],"traded_value":[]}}`))
		case coinTemperaturePath:
			_, _ = w.Write([]byte(`{"schema_version":"crypto-market-temperature/v1","sessions":[{"session_date":"2026-12-11","long_trend":null,"composite":41.25}]}`))
		case coinSignalsPath:
			_, _ = w.Write([]byte(`{"schema_version":"coin-signals/v1","session_date":"2026-12-11","total":1,"signals":[{"symbol":"KRW-ETH","name":"이더리움","exchange":"UPBIT","signal":"vol","stage":"surge"}]}`))
		}
	}))
	defer server.Close()
	client, err := NewKRResearch(server.URL, "synthetic-token", "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.UpbitMarketSnapshot(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Rankings.Gainers[0]; got.Market != "KRW-BTC" || got.TradePrice.String() != "123000000" || got.SignedChangeRate.String() != "-0.0250" {
		t.Fatalf("gainer = %#v", got)
	}
	temps, err := client.CoinMarketTemperatures(context.Background(), "2026-12-04", "2026-12-11")
	if err != nil {
		t.Fatal(err)
	}
	if temps.Sessions[0].LongTrend != "" || temps.Sessions[0].Composite.String() != "41.25" {
		t.Fatalf("session = %#v", temps.Sessions[0])
	}
	signals, err := client.CoinSignals(context.Background(), "2026-12-11")
	if err != nil {
		t.Fatal(err)
	}
	if len(signals.Signals) != 1 || signals.Signals[0].Symbol != "KRW-ETH" || signals.Signals[0].Stage != "surge" {
		t.Fatalf("signals = %#v", signals)
	}
}

func TestUpbitCoinReadsRejectSchemaDriftAndSessionMismatch(t *testing.T) {
	tests := []struct {
		name, response string
		call           func(*KRResearch) error
	}{
		{
			name:     "snapshot without rankings",
			response: `{"snapshot_id":"snap-1"}`,
			call: func(c *KRResearch) error {
				_, err := c.UpbitMarketSnapshot(context.Background(), 20)
				return err
			},
		},
		{
			name:     "temperature wrong version",
			response: `{"schema_version":"kr-market-temperature/v1","sessions":[]}`,
			call: func(c *KRResearch) error {
				_, err := c.CoinMarketTemperatures(context.Background(), "2026-12-04", "2026-12-11")
				return err
			},
		},
		{
			name:     "signals for another session",
			response: `{"schema_version":"coin-signals/v1","session_date":"2026-12-10","signals":[]}`,
			call: func(c *KRResearch) error {
				_, err := c.CoinSignals(context.Background(), "2026-12-11")
				return err
			},
		},
		{
			name:     "compare reports the KR market",
			response: `{"provider":"quantus_signals","preset":"vol","session_date":"2026-12-11","benchmark_run_id":"run-1"}`,
			call: func(c *KRResearch) error {
				_, err := c.CoinBenchmarkCompare(context.Background(), "quantus_signals", "vol", "2026-12-11")
				return err
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()
			client, err := NewKRResearch(server.URL, "synthetic-token", "synthetic-token")
			if err != nil {
				t.Fatal(err)
			}
			callErr, ok := tt.call(client).(*CallError)
			if !ok || callErr.Code != ErrorCodeSchemaMismatch {
				t.Fatalf("error = %#v, want schema mismatch", callErr)
			}
		})
	}
}

func TestUpbitCompareKeepsSessionConflictAndRejectsTossCoin(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("market") != "coin" {
			t.Errorf("market = %q, want coin", r.URL.Query().Get("market"))
		}
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"detail":"session_mismatch"}`))
	}))
	defer server.Close()
	client, err := NewKRResearch(server.URL, "synthetic-read-token", "synthetic-minutes-token", "capture-token")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CoinBenchmarkCompare(context.Background(), "tradingview_screener", "rs", "2026-12-11")
	callErr, ok := err.(*CallError)
	if !ok || callErr.Status != http.StatusConflict || callErr.Reason != "session_mismatch" {
		t.Fatalf("compare error = %#v", err)
	}
}

func TestUpbitCoinCallsRejectInvalidInputsWithoutCallingServer(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	client, err := NewKRResearch(server.URL, "synthetic-token", "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := client.UpbitMarketSnapshot(ctx, 101); err == nil {
		t.Fatal("expected snapshot limit above 100 to fail")
	}
	if _, err := client.CoinMarketTemperatures(ctx, "2026-12-11", "2026-12-04"); err == nil {
		t.Fatal("expected reversed temperature range to fail")
	}
	if _, err := client.CoinSignals(ctx, "not-a-date"); err == nil {
		t.Fatal("expected invalid signal date to fail")
	}
	if _, err := client.CoinBenchmarkCompare(ctx, "toss_screener", "high52", "2026-12-11"); err == nil {
		t.Fatal("expected toss coin benchmark to be refused before any call")
	}
	if _, err := client.CoinBenchmarkCompare(ctx, "quantus_signals", strings.Repeat("x", 3), "2026-12-11"); err == nil {
		t.Fatal("expected unknown coin preset to fail")
	}
	if called {
		t.Fatal("invalid coin input reached upstream")
	}
}
