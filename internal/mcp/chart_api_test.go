package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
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
	Cutoff         string `json:"cutoff"`
	Source         string `json:"source"`
	SkippedUnknown int    `json:"skipped_unknown"`
	Bars           []struct {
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
		if at.Equal(base.Add(10 * time.Minute)) {
			return "110" // one high minute inside the first quarter hour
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

	// The first quarter hour folds its 15 minutes: the high is the 110 minute.
	out := decodeChartBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "15m", "cutoff": base.Add(15 * time.Minute).Format(time.RFC3339), "count": 1}))
	if out.Source != "chart_api" || len(out.Bars) != 1 {
		t.Fatalf("source = %s, bars = %+v", out.Source, out.Bars)
	}
	if b := out.Bars[0]; !b.OpenAt.Equal(base) || b.High != "110" || b.Low != "100" || b.Open != "100" || b.Close != "100" || b.Volume != "15" {
		t.Fatalf("quarter bar = %+v, want high 110 and volume 15", b)
	}

	// Two closed bars before a cutoff three quarters in, oldest first.
	out = decodeChartBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "15m", "cutoff": base.Add(45 * time.Minute).Format(time.RFC3339), "count": 2}))
	if out.Source != "chart_api" || len(out.Bars) != 2 || !out.Bars[0].OpenAt.Equal(base.Add(15*time.Minute)) || !out.Bars[1].OpenAt.Equal(base.Add(30*time.Minute)) {
		t.Fatalf("UPBIT bars = %+v", out.Bars)
	}
}

func TestBarsUntilClampsFutureCutoffToNow(t *testing.T) {
	now := time.Date(2026, 3, 1, 3, 0, 0, 0, time.UTC)
	future := now.AddDate(1, 0, 0)
	oldNow := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = oldNow })

	t.Run("chart api", func(t *testing.T) {
		var cutoffs []time.Time
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer "+chartTestToken {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			q := r.URL.Query()
			from, _ := time.Parse(time.RFC3339, q.Get("from"))
			to, _ := time.Parse(time.RFC3339, q.Get("to"))
			cutoffs = append(cutoffs, to)
			step := time.Minute
			if q.Get("interval") == "1d" {
				step = 24 * time.Hour
			}
			missing := to.Add(-10 * time.Minute)
			bars := []map[string]any{}
			for at := from; at.Before(to); at = at.Add(step) {
				st := "confirmed"
				if at.Equal(missing) {
					st = "not_collected"
				}
				bar := map[string]any{"time": at.Format(time.RFC3339), "status": st}
				if st == "confirmed" {
					bar["open"], bar["high"], bar["low"], bar["close"], bar["volume"] = "100", "100", "100", "100", "1"
				}
				bars = append(bars, bar)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"bars": bars})
		}))
		t.Cleanup(srv.Close)
		chart, err := chartapi.New(srv.URL, chartTestToken)
		if err != nil {
			t.Fatal(err)
		}
		s := predServer(t, Options{Predictions: &memStore{}, Retro: refusedRetro{t: t}, Klines: refusedKlines{t: t}, Chart: chart})
		call := func(cutoff time.Time) chartBars {
			return decodeChartBars(t, s.call(t, "chart_bars_until", map[string]any{
				"symbol": "UPBIT:BTCKRW", "tf": "15m", "cutoff": cutoff.Format(time.RFC3339), "count": 2,
			}))
		}
		atNow := call(now)
		atFuture := call(future)
		if !reflect.DeepEqual(atNow.Bars, atFuture.Bars) || atNow.SkippedUnknown != atFuture.SkippedUnknown {
			t.Fatalf("future cutoff changed the answer: now %+v, future %+v", atNow, atFuture)
		}
		if atNow.SkippedUnknown != 1 || len(atNow.Bars) != 2 {
			t.Fatalf("now cutoff = %+v, want 2 bars and 1 unknown", atNow)
		}
		echoed, err := time.Parse(time.RFC3339, atFuture.Cutoff)
		if err != nil || !echoed.Equal(future) {
			t.Fatalf("cutoff echo = %q, want %s", atFuture.Cutoff, future.Format(time.RFC3339))
		}
		if len(cutoffs) == 0 {
			t.Fatal("chart API was never read")
		}
		for _, to := range cutoffs {
			if to.After(now) {
				t.Errorf("chart API request went past now: to = %s, now = %s", to, now)
			}
		}
	})

	t.Run("binance", func(t *testing.T) {
		reader := &cutoffKlines{bars: []binancepublic.Kline{
			{Open: now.Add(-2 * time.Hour), Close: now.Add(-time.Hour), O: "1", H: "1", L: "1", C: "1"},
			{Open: now.Add(-time.Hour), Close: now, O: "1", H: "1", L: "1", C: "2"},
			{Open: now, Close: now.Add(time.Hour), O: "1", H: "1", L: "1", C: "3"},
		}}
		s := predServer(t, Options{Predictions: &memStore{}, Klines: reader})
		call := func(cutoff time.Time) barsUntilOut {
			return decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", map[string]any{
				"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "count": 5,
			}))
		}
		atNow := call(now)
		atFuture := call(future)
		if !reflect.DeepEqual(atNow.Bars, atFuture.Bars) || atNow.SkippedUnknown != atFuture.SkippedUnknown {
			t.Fatalf("future cutoff changed the answer: now %+v, future %+v", atNow, atFuture)
		}
		if len(atNow.Bars) != 2 || atNow.SkippedUnknown != 0 {
			t.Fatalf("now cutoff = %+v, want 2 bars and no unknown", atNow)
		}
		if !atFuture.Cutoff.Equal(future) {
			t.Fatalf("cutoff echo = %s, want %s", atFuture.Cutoff, future)
		}
		for _, seen := range reader.cutoffs {
			if !seen.Equal(now) {
				t.Errorf("Binance reader got cutoff %s, want %s", seen, now)
			}
		}
	})

	t.Run("stored stock", func(t *testing.T) {
		stored := storedChartFunc(func(context.Context, chartseries.Request) (chartseries.Result, error) {
			return chartseries.Result{Bars: []chartseries.Bar{
				{Row: chartseries.Row{At: now.Add(-48 * time.Hour), Venue: "KRX", Open: "1", High: "2", Low: "1", Close: "2"}, End: now.Add(-24 * time.Hour), Complete: true},
				{Row: chartseries.Row{At: now.Add(-24 * time.Hour), Venue: "KRX", Open: "1", High: "2", Low: "1", Close: "2"}, End: now, Complete: true},
			}}, nil
		})
		s := predServer(t, Options{Predictions: &memStore{}, StoredChart: stored})
		call := func(cutoff time.Time) barsUntilOut {
			return decodeContent[barsUntilOut](t, s.call(t, "chart_bars_until", map[string]any{
				"symbol": "KRX:005930", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339), "count": 2,
			}))
		}
		atNow := call(now)
		atFuture := call(future)
		if !reflect.DeepEqual(atNow.Bars, atFuture.Bars) || atNow.SkippedUnknown != atFuture.SkippedUnknown {
			t.Fatalf("future cutoff changed the answer: now %+v, future %+v", atNow, atFuture)
		}
		if len(atNow.Bars) != 2 || atNow.Source != "stored" {
			t.Fatalf("now cutoff = %+v, want 2 stored bars", atNow)
		}
		if !atFuture.Cutoff.Equal(future) {
			t.Fatalf("cutoff echo = %s, want %s", atFuture.Cutoff, future)
		}
	})
}

type cutoffKlines struct {
	bars    []binancepublic.Kline
	cutoffs []time.Time
}

func (r *cutoffKlines) ClosedUntil(_ context.Context, _, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	r.cutoffs = append(r.cutoffs, cutoff)
	var out []binancepublic.Kline
	for _, k := range r.bars {
		if !k.Close.After(cutoff) {
			out = append(out, k)
		}
	}
	return out, nil
}

func TestBarsUntilFailedFillNamesTheStateAndSaysRetry(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+chartTestToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		q := r.URL.Query()
		from, _ := time.Parse(time.RFC3339, q.Get("from"))
		to, _ := time.Parse(time.RFC3339, q.Get("to"))
		bars := []map[string]any{}
		for at := from; at.Before(to); at = at.Add(time.Minute) {
			bars = append(bars, map[string]any{"time": at.Format(time.RFC3339), "status": "not_collected"})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"bars": bars, "fill": map[string]any{"state": "timeout"}})
	}))
	t.Cleanup(srv.Close)
	chart, err := chartapi.New(srv.URL, chartTestToken)
	if err != nil {
		t.Fatal(err)
	}
	s := predServer(t, Options{Predictions: &memStore{}, Retro: refusedRetro{t: t}, Klines: refusedKlines{t: t}, Chart: chart})
	tr := s.call(t, "chart_bars_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": "2026-03-01T03:00:00Z", "count": 1,
	})
	if !tr.IsError {
		t.Fatalf("failed fill returned bars: %s", tr.text())
	}
	text := tr.text()
	for _, want := range []string{codeUpstream, "the missing bars could not be filled", "timeout", "a later try can succeed"} {
		if !strings.Contains(text, want) {
			t.Errorf("error = %q, want %q", text, want)
		}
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
