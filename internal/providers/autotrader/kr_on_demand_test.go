package autotrader

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKRResearchCallsUseExpectedRoutesGatesAndShapes(t *testing.T) {
	const runID = "a4e11aca-8095-4a30-89a5-ae9ea1b60b1c"
	tests := []struct {
		name, method, path, header, response string
		call                                 func(*KRResearch) error
	}{
		{
			name: "market snapshot", method: http.MethodGet, path: krMarketSnapshotPath + "?limit=3",
			header:   "X-Research-Minutes-Ingest-Token",
			response: `{"snapshot_id":"snap-1","source":"naver_market_value","row_count":1,"top_gainers":[],"top_losers":[],"top_trading_value":[]}`,
			call:     func(c *KRResearch) error { _, err := c.MarketSnapshot(context.Background(), 3); return err },
		},
		{
			name: "presets", method: http.MethodGet, path: krScreenerPrefix + "/presets",
			header: krScoringTokenHeader, response: `{"schema_version":"kr-screener/v1","presets":[{"id":"quantus_v2"}]}`,
			call: func(c *KRResearch) error { _, err := c.ScreenerPresets(context.Background()); return err },
		},
		{
			name: "screener runs", method: http.MethodGet, path: krScreenerPrefix + "/runs?date=2026-12-11&preset=quantus_v2",
			header: krScoringTokenHeader, response: `{"schema_version":"kr-screener/v1","preset":"quantus_v2","session_date":"2026-12-11","runs":[]}`,
			call: func(c *KRResearch) error {
				_, err := c.ScreenerRuns(context.Background(), "quantus_v2", "2026-12-11")
				return err
			},
		},
		{
			name: "grades", method: http.MethodGet, path: krScreenerPrefix + "/grades?date=2026-12-11",
			header: krScoringTokenHeader, response: `{"schema_version":"kr-grades/v1","session_date":"2026-12-11","run":null}`,
			call: func(c *KRResearch) error { _, err := c.Grades(context.Background(), "2026-12-11"); return err },
		},
		{
			name: "temperature", method: http.MethodGet, path: "/trading/api/kr-market-temperature?from=2026-12-01&to=2026-12-11",
			header: krScoringTokenHeader, response: `{"schema_version":"kr-market-temperature/v1","sessions":[]}`,
			call: func(c *KRResearch) error {
				_, err := c.MarketTemperatures(context.Background(), "2026-12-01", "2026-12-11")
				return err
			},
		},
		{
			name: "technical ratings", method: http.MethodGet, path: "/trading/api/technical-rating?date=2026-12-11&market=kr",
			header: krScoringTokenHeader, response: `{"schema_version":"technical-rating/v1","ratings":[{"symbol":"005930","rating_all":0.75}]}`,
			call: func(c *KRResearch) error {
				_, err := c.TechnicalRatings(context.Background(), "2026-12-11")
				return err
			},
		},
		{
			name: "request screener", method: http.MethodPost, path: krScreenerPrefix + "/runs",
			header: krScoringTokenHeader, response: `{"runs":[{"run_id":"` + runID + `","status":"pending"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.RequestRun(context.Background(), krScreenerPrefix+"/runs", map[string]any{"run": true, "preset": "quantus_v2", "date": "2026-12-11"})
				return err
			},
		},
		{
			name: "request grades", method: http.MethodPost, path: krScreenerPrefix + "/grades",
			header: krScoringTokenHeader, response: `{"runs":[{"run_id":"` + runID + `","status":"pending"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.RequestRun(context.Background(), krScreenerPrefix+"/grades", map[string]any{"run": true, "date": "2026-12-11"})
				return err
			},
		},
		{
			name: "request temperature", method: http.MethodPost, path: "/trading/api/kr-market-temperature",
			header: krScoringTokenHeader, response: `{"runs":[{"run_id":"` + runID + `","status":"pending"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.RequestRun(context.Background(), "/trading/api/kr-market-temperature", map[string]any{"run": true, "date": "2026-12-11"})
				return err
			},
		},
		{
			name: "request technical rating", method: http.MethodPost, path: "/trading/api/technical-rating",
			header: krScoringTokenHeader, response: `{"runs":[{"run_id":"` + runID + `","status":"pending"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.RequestRun(context.Background(), "/trading/api/technical-rating", map[string]any{"run": true, "date": "2026-12-11"})
				return err
			},
		},
		{
			name: "status", method: http.MethodGet, path: krOnDemandStatusPath + "?run_id=" + runID,
			header: krScoringTokenHeader, response: `{"run_id":"` + runID + `","status":"computed"}`,
			call: func(c *KRResearch) error { _, err := c.RunStatus(context.Background(), runID); return err },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Method + " " + r.URL.RequestURI(); got != tt.method+" "+tt.path {
					t.Errorf("request = %q", got)
				}
				if got := r.Header.Get(tt.header); got != "synthetic-token" {
					t.Errorf("%s = %q", tt.header, got)
				}
				if r.Method == http.MethodPost {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["run"] != true {
						t.Errorf("request body = %#v, err = %v", body, err)
					}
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

func TestKRBenchmarkCallsUseCaptureAndReadGates(t *testing.T) {
	tests := []struct {
		name, method, path, header, response string
		call                                 func(*KRResearch) error
	}{
		{name: "Quantus signals", method: http.MethodPost, path: benchmarkPrefix + "/quantus_signals/runs", header: benchmarkCaptureTokenHeader,
			response: `{"run_id":"run-1","status":"complete","session":"2026-12-11"}`,
			call: func(c *KRResearch) error {
				_, err := c.CaptureBenchmark(context.Background(), "quantus_signals", "rs", "2026-12-11")
				return err
			}},
		{name: "Quantus screener", method: http.MethodPost, path: benchmarkPrefix + "/quantus_screener/runs", header: benchmarkCaptureTokenHeader,
			response: `{"run_id":"run-2","status":"complete","session":"2026-12-11","preset":"quantus_v2"}`,
			call: func(c *KRResearch) error {
				_, err := c.CaptureBenchmark(context.Background(), "quantus_screener", "quantus_v2", "2026-12-11")
				return err
			}},
		{name: "TradingView screener", method: http.MethodPost, path: benchmarkPrefix + "/tradingview_screener/runs", header: benchmarkCaptureTokenHeader,
			response: `{"run_id":"run-3","status":"partial","session":null}`,
			call: func(c *KRResearch) error {
				_, err := c.CaptureBenchmark(context.Background(), "tradingview_screener", "quantus_v2", "2026-12-11")
				return err
			}},
		{name: "compare", method: http.MethodGet, path: benchmarkPrefix + "/compare?date=2026-12-11&preset=rs&provider=quantus_signals", header: krScoringTokenHeader,
			response: `{"provider":"quantus_signals","preset":"rs","session_date":"2026-12-11","benchmark_run_id":"run-4","benchmark_status":"complete","benchmark_observed":1,"status":"complete","overlap_at_10":null,"overlap_all":1,"ours_only":[],"theirs_only":[{"symbol":"000001","reason":"not_computable"}]}`,
			call: func(c *KRResearch) error {
				_, err := c.CompareBenchmark(context.Background(), "quantus_signals", "rs", "2026-12-11")
				return err
			}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Method + " " + r.URL.RequestURI(); got != tt.method+" "+tt.path {
					t.Errorf("request = %q", got)
				}
				token := "synthetic-read-token"
				if tt.header == benchmarkCaptureTokenHeader {
					token = "synthetic-capture-token"
				}
				if got := r.Header.Get(tt.header); got != token {
					t.Errorf("%s = %q", tt.header, got)
				}
				if r.Method == http.MethodPost {
					var body map[string]any
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body["run"] != true || body["date"] != "2026-12-11" || body["preset"] == "" {
						t.Errorf("request body = %#v, err = %v", body, err)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tt.response))
			}))
			defer server.Close()
			client, err := NewKRResearch(server.URL, "synthetic-read-token", "synthetic-minutes-token", "synthetic-capture-token")
			if err != nil {
				t.Fatal(err)
			}
			if err := tt.call(client); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestKRBenchmarkCompareKeepsSessionConflictReason(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusConflict)
		_, _ = w.Write([]byte(`{"detail":"benchmark_session_unavailable"}`))
	}))
	defer server.Close()
	client, err := NewKRResearch(server.URL, "synthetic-read-token", "synthetic-minutes-token", "capture-token")
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CompareBenchmark(context.Background(), "tradingview_screener", "quantus_v2", "2026-12-11")
	callErr, ok := err.(*CallError)
	if !ok || callErr.Status != http.StatusConflict || callErr.Reason != "benchmark_session_unavailable" {
		t.Fatalf("compare error = %#v", err)
	}
}

func TestKRBenchmarkCaptureRejectsMissingTokenAndInvalidProvider(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	client, err := NewKRResearch(server.URL, "read-token", "minutes-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.CaptureBenchmark(context.Background(), "toss", "toss_10", "2026-12-11"); err == nil {
		t.Fatal("expected invalid provider")
	}
	if _, err := client.CaptureBenchmark(context.Background(), "quantus_signals", "bogus", "2026-12-11"); err == nil {
		t.Fatal("expected invalid signal")
	}
	if _, err := client.CaptureBenchmark(context.Background(), "quantus_signals", "rs", "2026-12-11"); err == nil {
		t.Fatal("expected missing capture token")
	}
	if called {
		t.Fatal("invalid or unconfigured capture reached upstream")
	}
}

func TestKRResearchRejectsInvalidInputsWithoutCallingServer(t *testing.T) {
	called := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called = true }))
	defer server.Close()
	client, err := NewKRResearch(server.URL, "synthetic-token", "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.MarketSnapshot(context.Background(), 101); err == nil {
		t.Fatal("expected invalid snapshot limit")
	}
	if _, err := client.ScreenerRuns(context.Background(), "bad", "not-a-date"); err == nil {
		t.Fatal("expected invalid screener query")
	}
	if _, err := client.RequestRun(context.Background(), "/anything", map[string]any{"run": true}); err == nil {
		t.Fatal("expected invalid request path")
	}
	if _, err := client.RunStatus(context.Background(), strings.Repeat("x", 36)); err == nil {
		t.Fatal("expected invalid run id")
	}
	if called {
		t.Fatal("invalid input reached upstream")
	}
}
