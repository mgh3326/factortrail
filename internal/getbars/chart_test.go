package getbars

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

type fakeChart struct {
	resp    chartapi.Response
	err     error
	queries []chartapi.Query
}

func (f *fakeChart) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.queries = append(f.queries, q)
	if f.err != nil {
		return chartapi.Response{}, f.err
	}
	return f.resp, nil
}

type fakeListing struct {
	venue string
	err   error
	calls []string
}

func (f *fakeListing) ReadListingVenue(_ context.Context, symbol string) (string, error) {
	f.calls = append(f.calls, symbol)
	if f.err != nil {
		return "", f.err
	}
	return f.venue, nil
}

func barParams(symbol, market, tf, from, to string) *autotrader.GetBarsParams {
	fromDate, _ := time.Parse(time.DateOnly, from)
	toDate, _ := time.Parse(time.DateOnly, to)
	m := autotrader.GetBarsParamsMarket(market)
	return &autotrader.GetBarsParams{
		Symbol: symbol,
		Market: &m,
		Tf:     autotrader.GetBarsParamsTf(tf),
		From:   openapi_types.Date{Time: fromDate},
		To:     openapi_types.Date{Time: toDate},
	}
}

func confirmedStatus(at time.Time, source string) chartapi.BarStatus {
	return chartapi.BarStatus{
		Time: at, Status: chartapi.StatusConfirmed, Source: source,
		Bar: &chartapi.Bar{Open: "1", High: "2", Low: "0.5", Close: "1.5", Volume: "3"},
	}
}

func dataRows(t *testing.T, result autotrader.Result) []map[string]any {
	t.Helper()
	rows, ok := result["data"].([]map[string]any)
	if !ok {
		t.Fatalf("data = %T", result["data"])
	}
	return rows
}

func unknownItems(t *testing.T, result autotrader.Result) []map[string]any {
	t.Helper()
	items, ok := result["unknowns"].([]map[string]any)
	if !ok {
		t.Fatalf("unknowns = %T", result["unknowns"])
	}
	return items
}

func fixedNow() time.Time { return time.Date(2026, 12, 21, 4, 0, 0, 0, time.UTC) }

func TestChartServesCryptoDailyWithoutStore(t *testing.T) {
	chart := &fakeChart{resp: chartapi.Response{
		Venue: "upbit",
		Bars: []chartapi.BarStatus{
			confirmedStatus(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), "upbit"),
			{Time: time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), Status: chartapi.StatusForming},
		},
	}}
	store := &fakeStore{}
	reader := Reader{Chart: chart, Store: store, Now: fixedNow}
	result, err := reader.GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 0 {
		t.Fatalf("chart-covered request read store: %+v", store.calls)
	}
	if len(chart.queries) != 1 {
		t.Fatalf("chart queries = %+v", chart.queries)
	}
	q := chart.queries[0]
	if q.Market != "crypto" || q.Venue != "upbit" || q.Symbol != "KRW-BTC" || q.Interval != chartapi.Interval1d ||
		!q.From.Equal(time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC)) || !q.To.Equal(time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("chart query = %+v", q)
	}
	rows := dataRows(t, result)
	if len(rows) != 1 {
		t.Fatalf("data = %+v", rows)
	}
	row := rows[0]
	if row["symbol"] != "KRW-BTC" || row["time"] != "2026-01-02T00:00:00Z" || row["source"] != "upbit" || row["venue"] != "upbit" ||
		row["quantity"] != "3" || row["currency"] != "KRW" || row["unit"] != "base_asset" || row["adjusted"] != false {
		t.Fatalf("row = %+v", row)
	}
	if result["total"] != 1 || result["data_as_of"] != "2026-01-02T00:00:00Z" {
		t.Fatalf("envelope = %+v", result)
	}
}

func TestChartServesCryptoMinuteWithUnavailableReceipt(t *testing.T) {
	at := time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC)
	chart := &fakeChart{resp: chartapi.Response{
		Venue: "upbit",
		Bars:  []chartapi.BarStatus{confirmedStatus(at, "upbit_rest")},
	}}
	reader := Reader{Chart: chart, Now: fixedNow}
	result, err := reader.GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1m", "2026-01-02", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	rows := dataRows(t, result)
	if len(rows) != 1 {
		t.Fatal(rows)
	}
	row := rows[0]
	if row["first_received_reason"] != "unavailable" || row["source"] != "upbit_rest" || row["venue"] != "upbit" {
		t.Fatalf("row = %+v", row)
	}
	if _, exists := row["first_received_at"]; exists {
		t.Fatalf("chart minute row has first_received_at: %+v", row)
	}
	if chart.queries[0].Interval != chartapi.Interval1m || chart.queries[0].Venue != "upbit" {
		t.Fatalf("query = %+v", chart.queries[0])
	}
}

func TestChartUsesListingVenueForUSDaily(t *testing.T) {
	listing := &fakeListing{venue: "NASDAQ"}
	chart := &fakeChart{resp: chartapi.Response{
		Venue: "NASD",
		Bars:  []chartapi.BarStatus{confirmedStatus(time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), "kis")},
	}}
	reader := Reader{Chart: chart, Listing: listing, Now: fixedNow}
	result, err := reader.GetBars(context.Background(), barParams("AAPL", "us", "1d", "2026-01-02", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	if len(listing.calls) != 1 || listing.calls[0] != "AAPL" {
		t.Fatalf("listing calls = %+v", listing.calls)
	}
	if chart.queries[0].Venue != "NASD" || chart.queries[0].Symbol != "AAPL" || chart.queries[0].Market != "us" {
		t.Fatalf("query = %+v", chart.queries[0])
	}
	rows := dataRows(t, result)
	if len(rows) != 1 || rows[0]["venue"] != "NASD" || rows[0]["currency"] != "USD" || rows[0]["adjusted"] != false {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestChartErrorFallsBackToStoreAndNotesChartUnavailable(t *testing.T) {
	chart := &fakeChart{err: chartapi.ErrUnavailable}
	lo := time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC)
	store := &fakeStore{data: StoreData{Daily: []DailyBar{{
		Time:   time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC),
		Venue:  new("upbit"),
		Open:   new("1.2000"),
		High:   new("1.3000"),
		Low:    new("1.1000"),
		Close:  new("1.2500"),
		Volume: new("100.0000"),
		Source: new("upbit"),
	}}}}
	_ = lo
	reader := Reader{Chart: chart, Store: store, Now: fixedNow}
	result, err := reader.GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	if len(store.calls) != 1 {
		t.Fatalf("store calls = %d, want 1", len(store.calls))
	}
	unknowns := unknownItems(t, result)
	if len(unknowns) < 1 || unknowns[0]["field"] != "chart" || unknowns[0]["reason"] != "unavailable" {
		t.Fatalf("unknowns = %+v", unknowns)
	}
	if rows := dataRows(t, result); len(rows) != 1 || rows[0]["close_price"] != "1.2500" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestChartEmptyAndBadResponseFallBackToStore(t *testing.T) {
	t.Run("empty without chart unknown", func(t *testing.T) {
		chart := &fakeChart{resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{
			{Time: time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC), Status: chartapi.StatusNotCollected},
		}}}
		store := &fakeStore{data: StoreData{Daily: []DailyBar{}}}
		result, err := (Reader{Chart: chart, Store: store, Now: fixedNow}).GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
		if err != nil {
			t.Fatal(err)
		}
		if len(store.calls) != 1 {
			t.Fatalf("store calls = %d", len(store.calls))
		}
		if items := unknownItems(t, result); len(items) != 1 || items[0]["field"] != "data" || items[0]["reason"] != "missing_data" {
			t.Fatalf("unknowns = %+v", items)
		}
	})
	t.Run("out of window confirmed bar", func(t *testing.T) {
		chart := &fakeChart{resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{
			confirmedStatus(time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC), "upbit"),
		}}}
		store := &fakeStore{data: StoreData{Daily: []DailyBar{}}}
		result, err := (Reader{Chart: chart, Store: store, Now: fixedNow}).GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
		if err != nil {
			t.Fatal(err)
		}
		if len(store.calls) != 1 {
			t.Fatalf("store calls = %d", len(store.calls))
		}
		items := unknownItems(t, result)
		if len(items) < 1 || items[0]["field"] != "chart" || items[0]["reason"] != "unavailable" {
			t.Fatalf("unknowns = %+v", items)
		}
	})
}

func TestKRAndUSMinuteDoNotUseChartAPI(t *testing.T) {
	for _, tc := range []struct {
		market, symbol string
	}{
		{"kr", "005930"},
		{"us", "AAPL"},
	} {
		t.Run(tc.market, func(t *testing.T) {
			chart := &fakeChart{}
			store := &fakeStore{data: StoreData{Minutes: []MinuteBar{}}}
			reader := Reader{Chart: chart, Store: store, Now: fixedNow}
			_, err := reader.GetBars(context.Background(), barParams(tc.symbol, tc.market, "1m", "2026-11-25", "2026-11-25"))
			if err != nil {
				t.Fatal(err)
			}
			if len(chart.queries) != 0 {
				t.Fatalf("chart queried: %+v", chart.queries)
			}
			if len(store.calls) != 1 || !store.calls[0].NeedEarliest {
				t.Fatalf("store calls = %+v", store.calls)
			}
		})
	}
}

func TestBoardKSTDateParamsAreAccepted(t *testing.T) {
	from := time.Date(2026, 1, 2, 0, 0, 0, 0, kst)
	to := time.Date(2026, 1, 2, 14, 23, 0, 0, kst)
	m := autotrader.GetBarsParamsMarket("crypto")
	store := &fakeStore{data: StoreData{Daily: []DailyBar{}}}
	result, err := (Reader{Store: store, Now: fixedNow}).GetBars(context.Background(), &autotrader.GetBarsParams{
		Symbol: "KRW-BTC", Market: &m, Tf: "1d",
		From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
	})
	if err != nil {
		t.Fatalf("KST Date params rejected: %v", err)
	}
	if len(store.calls) != 1 || !store.calls[0].From.Equal(time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC)) ||
		!store.calls[0].Until.Equal(time.Date(2026, 1, 2, 15, 0, 0, 0, time.UTC)) {
		t.Fatalf("store calls = %+v", store.calls)
	}
	if !reflect.DeepEqual(result["unknowns"], []map[string]any{{"field": "data", "reason": "missing_data"}}) {
		t.Fatalf("unknowns = %+v", result["unknowns"])
	}
}

func TestValidationAndStoreTimeout(t *testing.T) {
	for _, tc := range []struct {
		name   string
		params func() *autotrader.GetBarsParams
	}{
		{"bad tf", func() *autotrader.GetBarsParams {
			return barParams("KRW-BTC", "crypto", "2h", "2026-01-02", "2026-01-02")
		}},
		{"bad span", func() *autotrader.GetBarsParams {
			return barParams("KRW-BTC", "crypto", "1d", "2025-01-01", "2026-01-02")
		}},
		{"reversed", func() *autotrader.GetBarsParams {
			return barParams("KRW-BTC", "crypto", "1d", "2026-01-03", "2026-01-02")
		}},
		{"bad limit", func() *autotrader.GetBarsParams {
			p := barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02")
			p.Limit = new(501)
			return p
		}},
		{"bad symbol", func() *autotrader.GetBarsParams {
			return barParams("bad symbol", "crypto", "1d", "2026-01-02", "2026-01-02")
		}},
		{"bad market shape", func() *autotrader.GetBarsParams { return barParams("KRW-BTC", "kr", "1d", "2026-01-02", "2026-01-02") }},
		{"bad cursor", func() *autotrader.GetBarsParams {
			p := barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02")
			p.Cursor = new("o0-deadbeef")
			return p
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := (Reader{Store: &fakeStore{}, Now: fixedNow}).GetBars(context.Background(), tc.params())
			var callErr *autotrader.CallError
			if !errors.As(err, &callErr) || callErr.Code != autotrader.ErrorCodeValidationError {
				t.Fatalf("err = %v, want validation_error", err)
			}
		})
	}
	t.Run("store timeout", func(t *testing.T) {
		store := &fakeStore{err: &ReadError{Timeout: true}}
		_, err := (Reader{Store: store, Now: fixedNow}).GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
		var callErr *autotrader.CallError
		if !errors.As(err, &callErr) || callErr.Code != autotrader.ErrorCodeTimeout {
			t.Fatalf("err = %v, want timeout", err)
		}
	})
	t.Run("nil store", func(t *testing.T) {
		_, err := (Reader{Now: fixedNow}).GetBars(context.Background(), barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
		var callErr *autotrader.CallError
		if !errors.As(err, &callErr) || callErr.Code != autotrader.ErrorCodeUpstreamUnavailable {
			t.Fatalf("err = %v, want upstream_unavailable", err)
		}
	})
}
