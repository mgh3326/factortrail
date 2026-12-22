package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/collectionusage"
	"github.com/mgh3326/factortrail/internal/config"
	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/observe"
)

// fakeStoredChart stands in for the stored-chart pool: one daily bar, and
// every read check passes.
type fakeStoredChart struct{ queries []getbars.StoreQuery }

func (f *fakeStoredChart) ReadGetBars(_ context.Context, q getbars.StoreQuery) (getbars.StoreData, error) {
	f.queries = append(f.queries, q)
	venue, open, high, low, closed, volume, source := "KRX", "70100", "71900", "69800", "71234", "12345", "synthetic"
	return getbars.StoreData{Daily: []getbars.DailyBar{{
		Time:  time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		Venue: &venue, Open: &open, High: &high, Low: &low, Close: &closed, Volume: &volume, Source: &source,
	}}}, nil
}

func (*fakeStoredChart) ReadStoredChart(context.Context, chartseries.Request) (chartseries.Result, error) {
	return chartseries.Result{}, errors.New("not used")
}

func (*fakeStoredChart) ReadChart(context.Context, chartseries.Request) (chartseries.Result, error) {
	return chartseries.Result{}, errors.New("not used")
}

func (*fakeStoredChart) CheckGetBarsReads(context.Context) error { return nil }

func (*fakeStoredChart) Close() {}

func useStoredChart(t *testing.T, pool storedChartPool) {
	t.Helper()
	original := openStoredChart
	openStoredChart = func(context.Context, string) (storedChartPool, error) { return pool, nil }
	t.Cleanup(func() { openStoredChart = original })
}

// dbBarsHandler is the served retro handler in db mode with no AT base URL,
// no token and no minute request token.
func dbBarsHandler(t *testing.T, store *fakeStoredChart, usage *collectionusage.Usage) http.Handler {
	t.Helper()
	useStoredChart(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	cfg := config.Config{Profile: "retro", AutoTraderReads: "db",
		StoredChartDSN: "postgres://reader:synthetic@db.example.test/chart"}
	h, err := newHandler(ctx, cfg, slog.New(slog.DiscardHandler), observe.NewMetrics(), nil, nil, nil, nil, usage)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// callGetBars runs tools/call get_bars through /mcp and returns the rows.
func callGetBars(t *testing.T, h http.Handler) []map[string]any {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/mcp", strings.NewReader(
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_bars","arguments":`+
			`{"symbol":"005930","market":"kr","tf":"1d","from":"2026-01-02","to":"2026-01-02"}}}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Accept", "application/json, text/event-stream")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var body struct {
		Result struct {
			IsError           bool `json:"isError"`
			StructuredContent struct {
				Data []map[string]any `json:"data"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); w.Code != http.StatusOK || err != nil || body.Result.IsError {
		t.Fatalf("get_bars = %d err=%v %.500s", w.Code, err, w.Body.String())
	}
	return body.Result.StructuredContent.Data
}

func TestGetBarsWiringServesStoredBars(t *testing.T) {
	store := &fakeStoredChart{}
	rows := callGetBars(t, dbBarsHandler(t, store, collectionusage.New()))
	if len(rows) != 1 || rows[0]["symbol"] != "005930" || rows[0]["time"] != "2026-01-02T00:00:00Z" ||
		rows[0]["open_price"] != "70100" || rows[0]["high_price"] != "71900" || rows[0]["low_price"] != "69800" ||
		rows[0]["close_price"] != "71234" || rows[0]["quantity"] != "12345" {
		t.Fatalf("get_bars rows = %v, want the stored bar", rows)
	}
	if len(store.queries) != 1 || store.queries[0].Market != "kr" || store.queries[0].Symbol != "005930" || store.queries[0].TF != "1d" {
		t.Fatalf("store queries = %+v", store.queries)
	}
}

func TestGetBarsCollectionReadWithoutUpstream(t *testing.T) {
	usage := collectionusage.New()
	callGetBars(t, dbBarsHandler(t, &fakeStoredChart{}, usage))
	for _, collection := range []string{"endpoint:get_bars", "public.kr_candles_1d"} {
		if _, ok := usage.LastUsed("mcp", collection); !ok {
			t.Errorf("collection read %q was not observed", collection)
		}
	}
}
