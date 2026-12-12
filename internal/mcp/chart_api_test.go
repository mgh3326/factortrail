package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

var chartTestToken = strings.Repeat("t", 17)

// chartAPIServer answers /v1/bars the way fillwire does for a fully collected
// series: bearer-checked, one confirmed bar per expected minute (or day). high
// gives each minute's high.
func chartAPIServer(t *testing.T, high func(time.Time) string) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+chartTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		from, _ := time.Parse(time.RFC3339, q.Get("from"))
		to, _ := time.Parse(time.RFC3339, q.Get("to"))
		step := time.Minute
		if q.Get("interval") == "1d" {
			step = 24 * time.Hour
		}
		bars := []map[string]any{}
		for at := from; at.Before(to); at = at.Add(step) {
			bars = append(bars, map[string]any{
				"time": at.Format(time.RFC3339), "status": "confirmed",
				"open": "100", "high": high(at), "low": "100", "close": "100", "volume": "1",
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"bars": bars})
	}))
	t.Cleanup(srv.Close)
	return srv
}

// refusedRetro and refusedKlines fail the test if the chart path reads them.
type refusedRetro struct {
	Retro
	t *testing.T
}

func (r refusedRetro) GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
	r.t.Error("AT was read while the chart API is configured")
	return nil, nil
}

type refusedKlines struct{ t *testing.T }

func (k refusedKlines) ClosedUntil(context.Context, string, string, time.Time, int) ([]binancepublic.Kline, error) {
	k.t.Error("Binance klines were read while the chart API is configured")
	return nil, nil
}

// chartBars is the chart_bars_until answer with the OHLCV fields this test reads.
type chartBars struct {
	Source string `json:"source"`
	Bars   []struct {
		OpenAt time.Time `json:"open_at"`
		Open   string    `json:"open"`
		High   string    `json:"high"`
		Low    string    `json:"low"`
		Close  string    `json:"close"`
		Volume string    `json:"volume"`
	} `json:"bars"`
}

func decodeChartBars(t *testing.T, tr toolResult) chartBars {
	t.Helper()
	if tr.IsError {
		t.Fatalf("tool error: %s", tr.text())
	}
	var out chartBars
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBarsUntilReadsTheChartAPIAndNeverTheExchanges(t *testing.T) {
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	srv := chartAPIServer(t, func(at time.Time) string {
		if at.Equal(base.Add(30 * time.Minute)) {
			return "110" // one high minute inside the first hour
		}
		return "100"
	})
	chart, err := chartapi.New(srv.URL, chartTestToken)
	if err != nil {
		t.Fatal(err)
	}
	s := predServer(t, Options{
		Predictions: &memStore{},
		Retro:       refusedRetro{t: t},
		Klines:      refusedKlines{t: t},
		Chart:       chart,
	})

	// The first hour folds its 60 minutes: the high is the 110 minute.
	out := decodeChartBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": base.Add(time.Hour).Format(time.RFC3339), "count": 1}))
	if out.Source != "chart_api" || len(out.Bars) != 1 {
		t.Fatalf("source = %s, bars = %+v", out.Source, out.Bars)
	}
	if b := out.Bars[0]; !b.OpenAt.Equal(base) || b.High != "110" || b.Low != "100" || b.Open != "100" || b.Close != "100" || b.Volume != "60" {
		t.Fatalf("hour bar = %+v, want high 110 and volume 60", b)
	}

	// Two closed bars before a cutoff three hours in, oldest first.
	out = decodeChartBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": base.Add(3 * time.Hour).Format(time.RFC3339), "count": 2}))
	if out.Source != "chart_api" || len(out.Bars) != 2 || !out.Bars[0].OpenAt.Equal(base.Add(time.Hour)) || !out.Bars[1].OpenAt.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("UPBIT bars = %+v", out.Bars)
	}
}

func TestBarsUntilUnroutedSymbolIsAClosedUnsupportedError(t *testing.T) {
	srv := chartAPIServer(t, func(time.Time) string { return "100" })
	chart, err := chartapi.New(srv.URL, chartTestToken)
	if err != nil {
		t.Fatal(err)
	}
	s := predServer(t, Options{Predictions: &memStore{}, Retro: refusedRetro{t: t}, Klines: refusedKlines{t: t}, Chart: chart})
	tr := s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCBTC", "tf": "1h", "cutoff": "2026-03-01T03:00:00Z"})
	if !tr.IsError || !strings.Contains(tr.text(), codeUnsupportedSymbol) {
		t.Fatalf("result = error %v, text %q; want %s", tr.IsError, tr.text(), codeUnsupportedSymbol)
	}
}
