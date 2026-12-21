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
	// Chart overlays the stored population; the other stored venues stay.
	if len(store.calls) != 1 {
		t.Fatalf("chart-covered request did not read stored venues for merging: %+v", store.calls)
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
	store := &fakeStore{}
	reader := Reader{Chart: chart, Store: store, Now: fixedNow}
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
	reader := Reader{Chart: chart, Listing: listing, Store: &fakeStore{}, Now: fixedNow}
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
	t.Run("only not_collected without DB row is incomplete evidence", func(t *testing.T) {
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
		if result["total"] != nil {
			t.Fatalf("total = %v, want null", result["total"])
		}
		items := unknownItems(t, result)
		foundIncomplete := false
		for _, item := range items {
			if item["field"] == "data" && item["reason"] == "missing_data" {
				t.Fatalf("unproven collection reported as missing_data: %+v", items)
			}
			if item["field"] == "data" && item["reason"] == "incomplete_evidence" {
				foundIncomplete = true
			}
		}
		if !foundIncomplete {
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

func TestChartMergePreservesOtherStoredVenues(t *testing.T) {
	day := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	chart := &fakeChart{resp: chartapi.Response{
		Venue: "upbit",
		Bars:  []chartapi.BarStatus{confirmedStatus(day, "upbit_chart")},
	}}
	store := &fakeStore{data: StoreData{Daily: []DailyBar{
		{Time: day, Venue: new("binance"), Open: new("0.1"), High: new("0.2"), Low: new("0.05"), Close: new("0.15"), Volume: new("5"), Source: new("binance")},
		{Time: day, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.1"), Volume: new("3"), Source: new("upbit")},
	}}}
	result, err := (Reader{Chart: chart, Store: store, Now: fixedNow}).GetBars(context.Background(),
		barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	rows := dataRows(t, result)
	if len(rows) != 2 || result["total"] != 2 {
		t.Fatalf("rows=%+v total=%v", rows, result["total"])
	}
	if rows[0]["venue"] != "binance" || rows[0]["close_price"] != "0.15" {
		t.Fatalf("other stored venue dropped: %+v", rows[0])
	}
	if rows[1]["venue"] != "upbit" || rows[1]["close_price"] != "1.5" || rows[1]["source"] != "upbit_chart" {
		t.Fatalf("chart row did not overlay stored venue row: %+v", rows[1])
	}
}

func TestChartNotCollectedSlotsRequireDBResolution(t *testing.T) {
	day1 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	makeChart := func() *fakeChart {
		return &fakeChart{resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{
			confirmedStatus(day1, "upbit"),
			{Time: day2, Status: chartapi.StatusNotCollected},
		}}}
	}
	t.Run("unresolved", func(t *testing.T) {
		store := &fakeStore{data: StoreData{Daily: []DailyBar{
			{Time: day1, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.5"), Volume: new("3"), Source: new("upbit")},
		}}}
		result, err := (Reader{Chart: makeChart(), Store: store, Now: fixedNow}).GetBars(context.Background(),
			barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-03"))
		if err != nil {
			t.Fatal(err)
		}
		if result["total"] != nil {
			t.Fatalf("total = %v, want null for unresolved not_collected slot", result["total"])
		}
		found := false
		for _, item := range unknownItems(t, result) {
			if item["field"] == "data" && item["reason"] == "incomplete_evidence" {
				found = true
			}
		}
		if !found {
			t.Fatalf("unknowns = %+v", unknownItems(t, result))
		}
		if rows := dataRows(t, result); len(rows) != 1 {
			t.Fatalf("rows = %+v", rows)
		}
	})
	t.Run("only not_collected slot unresolved", func(t *testing.T) {
		chart := &fakeChart{resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{
			{Time: day1, Status: chartapi.StatusNotCollected},
		}}}
		store := &fakeStore{data: StoreData{Daily: []DailyBar{}}}
		result, err := (Reader{Chart: chart, Store: store, Now: fixedNow}).GetBars(context.Background(),
			barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-02"))
		if err != nil {
			t.Fatal(err)
		}
		if result["total"] != nil || len(dataRows(t, result)) != 0 {
			t.Fatalf("result = %+v", result)
		}
		found := false
		for _, item := range unknownItems(t, result) {
			if item["field"] == "data" && item["reason"] == "incomplete_evidence" {
				found = true
			}
			if item["field"] == "data" && item["reason"] == "missing_data" {
				t.Fatalf("not_collected-only reported missing_data: %+v", unknownItems(t, result))
			}
		}
		if !found {
			t.Fatalf("unknowns = %+v", unknownItems(t, result))
		}
	})
	t.Run("resolved by stored row", func(t *testing.T) {
		store := &fakeStore{data: StoreData{Daily: []DailyBar{
			{Time: day1, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.5"), Volume: new("3"), Source: new("upbit")},
			{Time: day2, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.6"), Volume: new("4"), Source: new("upbit")},
		}}}
		result, err := (Reader{Chart: makeChart(), Store: store, Now: fixedNow}).GetBars(context.Background(),
			barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-03"))
		if err != nil {
			t.Fatal(err)
		}
		if result["total"] != 2 || len(dataRows(t, result)) != 2 {
			t.Fatalf("result = %+v", result)
		}
		for _, item := range unknownItems(t, result) {
			if item["reason"] == "incomplete_evidence" {
				t.Fatalf("resolved gap still incomplete: %+v", unknownItems(t, result))
			}
		}
	})
}

func TestChartCryptoMinuteCarriesFirstReceipt(t *testing.T) {
	at := time.Date(2026, 1, 1, 15, 0, 0, 0, time.UTC)
	received := time.Date(2026, 1, 1, 15, 1, 2, 0, time.UTC)
	bs := confirmedStatus(at, "upbit_rest")
	bs.FirstReceivedAt = &received
	chart := &fakeChart{resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{bs}}}
	result, err := (Reader{Chart: chart, Store: &fakeStore{}, Now: fixedNow}).GetBars(context.Background(),
		barParams("KRW-BTC", "crypto", "1m", "2026-01-02", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	rows := dataRows(t, result)
	if len(rows) != 1 || rows[0]["first_received_at"] != "2026-01-01T15:01:02Z" {
		t.Fatalf("rows = %+v", rows)
	}
	if _, reason := rows[0]["first_received_reason"]; reason {
		t.Fatalf("row has first_received_reason with receipt: %+v", rows[0])
	}
}

func TestCursorBindsSourceAndRejectsSourceChange(t *testing.T) {
	day1 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	chart := &fakeChart{resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{
		confirmedStatus(day1, "upbit"), confirmedStatus(day2, "upbit"),
	}}}
	store := &fakeStore{data: StoreData{Daily: []DailyBar{
		{Time: day1, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.5"), Volume: new("3"), Source: new("upbit")},
		{Time: day2, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.6"), Volume: new("3"), Source: new("upbit")},
	}}}
	reader := Reader{Chart: chart, Store: store, Now: fixedNow}
	first := barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-03")
	first.Limit = new(1)
	result, err := reader.GetBars(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok := result["next_cursor"].(string)
	if !ok || cursor == "" {
		t.Fatalf("next_cursor = %#v", result["next_cursor"])
	}
	// Continuing a fillwire page after chart-api failure must be rejected, not
	// re-sliced over the DB population.
	chart.err = chartapi.ErrUnavailable
	second := barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-03")
	second.Limit = new(1)
	second.Cursor = &cursor
	_, err = reader.GetBars(context.Background(), second)
	var callErr *autotrader.CallError
	if !errors.As(err, &callErr) || callErr.Code != autotrader.ErrorCodeValidationError {
		t.Fatalf("source-changed continuation err = %v, want validation_error", err)
	}
	if len(store.calls) != 1 {
		t.Fatalf("store calls = %d, want only the first page", len(store.calls))
	}
}

func TestDBCursorStaysOnDBWhenChartRecovers(t *testing.T) {
	day1 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	day2 := time.Date(2026, 1, 3, 0, 0, 0, 0, time.UTC)
	chart := &fakeChart{err: chartapi.ErrUnavailable, resp: chartapi.Response{Venue: "upbit", Bars: []chartapi.BarStatus{
		confirmedStatus(day1, "upbit"), confirmedStatus(day2, "upbit"),
	}}}
	store := &fakeStore{data: StoreData{Daily: []DailyBar{
		{Time: day1, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.5"), Volume: new("3"), Source: new("upbit")},
		{Time: day2, Venue: new("upbit"), Open: new("1"), High: new("2"), Low: new("0.5"), Close: new("1.6"), Volume: new("3"), Source: new("upbit")},
	}}}
	reader := Reader{Chart: chart, Store: store, Now: fixedNow}
	first := barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-03")
	first.Limit = new(1)
	result, err := reader.GetBars(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	cursor, ok := result["next_cursor"].(string)
	if !ok || cursor == "" {
		t.Fatalf("next_cursor = %#v", result["next_cursor"])
	}
	chart.err = nil
	queriesBefore := len(chart.queries)
	second := barParams("KRW-BTC", "crypto", "1d", "2026-01-02", "2026-01-03")
	second.Limit = new(1)
	second.Cursor = &cursor
	result, err = reader.GetBars(context.Background(), second)
	if err != nil {
		t.Fatal(err)
	}
	if len(chart.queries) != queriesBefore {
		t.Fatalf("DB continuation called chart-api: %+v", chart.queries[queriesBefore:])
	}
	if len(store.calls) != 2 || len(dataRows(t, result)) != 1 || dataRows(t, result)[0]["time"] != "2026-01-03T00:00:00Z" {
		t.Fatalf("second page = %+v, calls=%d", result, len(store.calls))
	}
}

func TestInvalidCursorRejectedBeforeChartOrListing(t *testing.T) {
	chart := &fakeChart{}
	listing := &fakeListing{venue: "NASDAQ"}
	store := &fakeStore{}
	params := barParams("AAPL", "us", "1d", "2026-01-02", "2026-01-02")
	params.Cursor = new("o0-deadbeef")
	_, err := (Reader{Chart: chart, Listing: listing, Store: store, Now: fixedNow}).GetBars(context.Background(), params)
	var callErr *autotrader.CallError
	if !errors.As(err, &callErr) || callErr.Code != autotrader.ErrorCodeValidationError {
		t.Fatalf("err = %v, want validation_error", err)
	}
	if len(chart.queries) != 0 || len(listing.calls) != 0 || len(store.calls) != 0 {
		t.Fatalf("invalid cursor reached backends: chart=%d listing=%d store=%d", len(chart.queries), len(listing.calls), len(store.calls))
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
