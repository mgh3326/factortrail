package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memStore is an in-memory PredictionStore. It applies Validate and stamps
// created_at like the database does.
type memStore struct {
	rows    []predictions.Row
	inserts []predictions.Prediction
	filters []predictions.Filter
	failure error
}

func (m *memStore) Insert(_ context.Context, p predictions.Prediction) (predictions.Row, error) {
	m.inserts = append(m.inserts, p)
	if m.failure != nil {
		return predictions.Row{}, m.failure
	}
	if err := p.Validate(); err != nil {
		return predictions.Row{}, err
	}
	now := time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC)
	row := predictions.Row{
		ID: int64(len(m.rows) + 1), CreatedAt: now, Mode: p.Mode, Author: p.Author, Symbol: p.Symbol, TF: p.TF,
		CutoffAt: p.CutoffAt, TargetBarOpenAt: p.TargetBarOpenAt, Kind: p.Kind, Level: p.Level, Probability: p.Probability,
	}
	if p.Mode == predictions.ModeLive {
		row.CutoffAt = now
	}
	m.rows = append(m.rows, row)
	return row, nil
}

func (m *memStore) List(_ context.Context, f predictions.Filter) ([]predictions.Row, error) {
	m.filters = append(m.filters, f)
	return m.rows, nil
}

// fakeRetro serves GetBars from a function; every other method panics.
type fakeRetro struct {
	Retro
	get   func(*autotrader.GetBarsParams) autotrader.Result
	calls []autotrader.GetBarsParams
}

func (f *fakeRetro) GetBars(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	f.calls = append(f.calls, *q)
	return f.get(q), nil
}

func predServer(t *testing.T, o Options) *retroServer {
	t.Helper()
	o.Profile, o.Version = "retro", "test"
	if o.upbit == nil {
		o.upbit = newUpbitCandles(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return nil, io.ErrUnexpectedEOF
		}))
	}
	h, err := NewHandler(o)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &retroServer{mcp: srv, logs: &bytes.Buffer{}}
}

func toolNamesOf(t *testing.T, s *retroServer) []string {
	t.Helper()
	result, _ := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tl := range list.Tools {
		names = append(names, tl.Name)
	}
	sort.Strings(names)
	return names
}

func TestPredictionToolsAreListedOnlyWithAStore(t *testing.T) {
	without := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}}))
	for _, n := range without {
		if strings.HasPrefix(n, "chart_") {
			t.Errorf("tool %s is listed without a prediction store", n)
		}
	}
	with := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}}))
	have := map[string]bool{}
	for _, n := range with {
		have[n] = true
	}
	for _, n := range []string{"chart_prediction_record", "chart_prediction_list", "chart_prediction_scores", "chart_bars_until", "chart_structure_until"} {
		if !have[n] {
			t.Errorf("tool %s is not listed with a prediction store (got %v)", n, with)
		}
	}
	if len(with) != len(without)+5 {
		t.Errorf("tools with store = %d, without = %d; want exactly five more", len(with), len(without))
	}
	// A call to the absent tool is refused.
	s := predServer(t, Options{Retro: &fakeRetro{}})
	_, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_prediction_record", "arguments": map[string]any{}})
	if rpcErr == nil {
		t.Error("chart_prediction_record was callable without a store")
	}
}

func liveArgs() map[string]any {
	return map[string]any{
		"mode": "live", "author": "claude", "symbol": "UPBIT:BTCKRW", "tf": "1h",
		"target_bar_open_at": "2026-12-13T09:00:00Z", "kind": "close_above",
		"level": "150000000.50", "probability": "0.62", "rationale": "pivot hold",
		"context": map[string]any{"pivot": "150000000.50"},
	}
}

func TestRecordReturnsTheStoredRowWithDecimalStrings(t *testing.T) {
	store := &memStore{}
	s := predServer(t, Options{Predictions: store})
	tr := s.call(t, "chart_prediction_record", liveArgs())
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	var row map[string]any
	if err := json.Unmarshal(tr.StructuredContent, &row); err != nil {
		t.Fatal(err)
	}
	if row["level"] != "150000000.50" || row["probability"] != "0.62" {
		t.Errorf("decimals = %v / %v, want strings", row["level"], row["probability"])
	}
	if row["created_at"] != "2026-12-13T09:30:00Z" || row["cutoff_at"] != row["created_at"] {
		t.Errorf("created_at/cutoff_at = %v / %v", row["created_at"], row["cutoff_at"])
	}
	if got := string(store.inserts[0].Context); !strings.Contains(got, "150000000.50") {
		t.Errorf("context lost its decimal text: %s", got)
	}
	if store.inserts[0].Symbol != "UPBIT:BTCKRW" || !store.inserts[0].CutoffAt.IsZero() {
		t.Errorf("insert = %+v", store.inserts[0])
	}
}

func TestRecordRefusalsUseClosedCodes(t *testing.T) {
	store := &memStore{}
	s := predServer(t, Options{Predictions: store})
	for name, tc := range map[string]struct {
		mutate func(map[string]any)
		want   string
	}{
		"unsupported symbol": {func(a map[string]any) { a["symbol"] = "KRX:005930" }, codeUnsupportedSymbol},
		"symbol shape":       {func(a map[string]any) { a["symbol"] = "BTCKRW" }, codeUnsupportedSymbol},
		"live with cutoff":   {func(a map[string]any) { a["cutoff_at"] = "2026-12-13T09:00:00Z" }, codeInvalidArgument},
		"unaligned open":     {func(a map[string]any) { a["target_bar_open_at"] = "2026-12-13T09:30:00Z" }, codeInvalidArgument},
		"bad time":           {func(a map[string]any) { a["target_bar_open_at"] = "tomorrow" }, codeInvalidArgument},
		"blind no cutoff":    {func(a map[string]any) { a["mode"] = "blind" }, codeInvalidArgument},
	} {
		a := liveArgs()
		tc.mutate(a)
		tr := s.call(t, "chart_prediction_record", a)
		if !tr.IsError || !strings.HasPrefix(tr.text(), tc.want+" · ") {
			t.Errorf("%s: isError=%v text=%q, want prefix %q", name, tr.IsError, tr.text(), tc.want)
		}
	}
	// Schema-level refusals: an unknown field and a non-string decimal.
	for name, mutate := range map[string]func(map[string]any){
		"unknown field":  func(a map[string]any) { a["created_at"] = "2000-01-01T00:00:00Z" },
		"numeric level":  func(a map[string]any) { a["level"] = 150000000.5 },
		"bad enum":       func(a map[string]any) { a["kind"] = "close_near" },
		"level exponent": func(a map[string]any) { a["level"] = "1e8" },
	} {
		a := liveArgs()
		mutate(a)
		result, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_prediction_record", "arguments": a})
		var tr toolResult
		_ = json.Unmarshal(result, &tr)
		if rpcErr == nil && !tr.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(store.rows) != 0 {
		t.Errorf("%d rows stored by refused calls", len(store.rows))
	}
}

func TestRecordMapsStoreFailures(t *testing.T) {
	store := &memStore{failure: &predictions.Rejected{Constraint: "chart_predictions_live_timing"}}
	s := predServer(t, Options{Predictions: store})
	tr := s.call(t, "chart_prediction_record", liveArgs())
	if !tr.IsError || tr.text() != "rejected · live_timing" {
		t.Errorf("rejected: %q", tr.text())
	}
	store.failure = errors.New("dial tcp 10.0.0.5:5432: password authentication failed for user x")
	tr = s.call(t, "chart_prediction_record", liveArgs())
	if !tr.IsError || strings.Contains(tr.text(), "10.0.0.5") || !strings.HasPrefix(tr.text(), codeStoreUnavailable) {
		t.Errorf("store failure leaked or lost its code: %q", tr.text())
	}
}

func TestListPassesFiltersAndReturnsRows(t *testing.T) {
	store := &memStore{}
	s := predServer(t, Options{Predictions: store})
	if tr := s.call(t, "chart_prediction_record", liveArgs()); tr.IsError {
		t.Fatal(tr.text())
	}
	tr := s.call(t, "chart_prediction_list", map[string]any{
		"symbol": "UPBIT:BTCKRW", "mode": "live", "author": "claude",
		"from": "2026-12-13T00:00:00+09:00", "to": "2026-12-14T00:00:00Z", "limit": 25,
	})
	if tr.IsError {
		t.Fatal(tr.text())
	}
	f := store.filters[0]
	if f.Symbol != "UPBIT:BTCKRW" || f.Mode != "live" || f.Author != "claude" || f.Limit != 25 {
		t.Errorf("filter = %+v", f)
	}
	if f.From == nil || !f.From.Equal(time.Date(2026, 12, 12, 15, 0, 0, 0, time.UTC)) || f.To == nil {
		t.Errorf("from/to = %v / %v", f.From, f.To)
	}
	var out struct {
		Count       int              `json:"count"`
		Predictions []map[string]any `json:"predictions"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil || out.Count != 1 || out.Predictions[0]["level"] != "150000000.50" {
		t.Errorf("out = %+v, %v", out, err)
	}
	// limit above 200 is a schema refusal.
	result, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_prediction_list", "arguments": map[string]any{"limit": 201}})
	var bad toolResult
	_ = json.Unmarshal(result, &bad)
	if rpcErr == nil && !bad.IsError {
		t.Error("limit 201 accepted")
	}
}

// --- chart_bars_until ---

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// binanceFromFixture answers like api.binance.com with the recorded klines.
func binanceFromFixture(t *testing.T) (*binancepublic.Reader, *[]*http.Request) {
	t.Helper()
	body, err := os.ReadFile("../providers/binancepublic/testdata/klines_btcusdt_1h.json")
	if err != nil {
		t.Fatal(err)
	}
	var seen []*http.Request
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = append(seen, r)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body)), Header: http.Header{}, Request: r}, nil
	})
	return binancepublic.NewWithTransport(rt), &seen
}

type barsOut struct {
	Symbol         string `json:"symbol"`
	Source         string `json:"source"`
	SkippedUnknown int    `json:"skipped_unknown"`
	Bars           []struct {
		OpenAt  time.Time `json:"open_at"`
		CloseAt time.Time `json:"close_at"`
		Open    string    `json:"open"`
		Close   string    `json:"close"`
		Partial bool      `json:"partial"`
	} `json:"bars"`
}

func decodeBars(t *testing.T, tr toolResult) barsOut {
	t.Helper()
	if tr.IsError {
		t.Fatalf("tool error: %s", tr.text())
	}
	var out barsOut
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBarsUntilBinanceFixtureNeverPassesTheCutoff(t *testing.T) {
	reader, seen := binanceFromFixture(t)
	s := predServer(t, Options{Predictions: &memStore{}, Klines: reader})
	// The fixture's last bar opens at 10:00:00Z; the one before closes then.
	for _, tc := range []struct {
		cutoff string
		bars   int
		last   string
	}{
		{"2025-12-13T10:00:00Z", 5, "90422.57000000"},
		{"2025-12-13T09:59:59.999Z", 4, "90458.19000000"},
		{"2025-12-13T10:30:00Z", 5, "90422.57000000"},
	} {
		out := decodeBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": tc.cutoff, "count": 10}))
		cutoff, _ := time.Parse(time.RFC3339, tc.cutoff)
		if len(out.Bars) != tc.bars || out.Bars[len(out.Bars)-1].Close != tc.last {
			t.Errorf("cutoff %s: %d bars, last close %q; want %d / %s", tc.cutoff, len(out.Bars), out.Bars[len(out.Bars)-1].Close, tc.bars, tc.last)
		}
		for _, b := range out.Bars {
			if b.CloseAt.After(cutoff) {
				t.Errorf("cutoff %s: bar %v closes at %v, after the cutoff", tc.cutoff, b.OpenAt, b.CloseAt)
			}
		}
		if out.Source != "binance_public" {
			t.Errorf("source = %s", out.Source)
		}
	}
	for _, r := range *seen {
		if r.URL.Host != "api.binance.com" || r.Method != http.MethodGet || r.URL.Path != "/api/v3/klines" {
			t.Errorf("request went to %s %s%s", r.Method, r.URL.Host, r.URL.Path)
		}
	}
}

// upbitBars builds a get_bars page of hourly bars [from, to) in the contract's shape.
func upbitRow(open time.Time, close string, missing bool) map[string]any {
	row := map[string]any{
		"symbol": "KRW-BTC", "market": "crypto", "time": open.Format(time.RFC3339),
		"open_price": "100.5", "high_price": "101", "low_price": "99", "close_price": close,
		"quantity": "2.5", "currency": "KRW", "unit": "base_asset", "source": "synthetic", "venue": "upbit",
		"adjusted": false, "missing_reason": nil, "basis": "inference",
	}
	if missing {
		row["open_price"], row["close_price"], row["missing_reason"] = nil, nil, "missing_data"
	}
	return row
}

func page(rows ...map[string]any) autotrader.Result {
	data := make([]any, len(rows))
	for i, r := range rows {
		data[i] = r
	}
	return autotrader.Result{"data": data, "next_cursor": nil, "unknowns": []any{}}
}

func TestBarsUntilUpbitDropsBarsClosingAfterCutoffAndMapsTheSymbol(t *testing.T) {
	base := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		var rows []map[string]any
		for i := 0; i < 8; i++ { // 06:00 .. 13:00 opens
			rows = append(rows, upbitRow(base.Add(time.Duration(i)*time.Hour), "150000000", i == 2))
		}
		// An unsorted answer must not matter.
		rows[0], rows[5] = rows[5], rows[0]
		return page(rows...)
	}}
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}})
	// 10:30: bars opening up to 09:00 are closed; the 10:00 bar closes at 11:00.
	out := decodeBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": "2026-12-13T10:30:00Z", "count": 100}))
	if got := len(out.Bars); got != 3 { // 06,07,09 (08 has no OHLC)
		t.Fatalf("got %d bars %+v, want 3", got, out.Bars)
	}
	if out.SkippedUnknown != 1 || out.Source != "auto_trader" {
		t.Errorf("skipped=%d source=%s", out.SkippedUnknown, out.Source)
	}
	cutoff := time.Date(2026, 12, 13, 10, 30, 0, 0, time.UTC)
	for i, b := range out.Bars {
		if b.CloseAt.After(cutoff) {
			t.Errorf("bar %v closes after cutoff", b.OpenAt)
		}
		if i > 0 && !b.OpenAt.After(out.Bars[i-1].OpenAt) {
			t.Error("bars are not oldest first")
		}
	}
	q := retro.calls[0]
	if q.Symbol != "KRW-BTC" || q.Market == nil || *q.Market != "crypto" || q.Tf != "1h" {
		t.Errorf("get_bars query = %+v", q)
	}
	// Exactly at a close: that bar is in.
	out = decodeBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": "2026-12-13T11:00:00Z", "count": 1}))
	if len(out.Bars) != 1 || !out.Bars[0].CloseAt.Equal(time.Date(2026, 12, 13, 11, 0, 0, 0, time.UTC)) {
		t.Errorf("cutoff at a close: %+v", out.Bars)
	}
}

func TestStoredUpbitBarsReadUnknowns(t *testing.T) {
	cutoff := time.Date(2026, 12, 13, 10, 30, 0, 0, time.UTC)
	for _, tc := range []struct {
		name       string
		unknown    map[string]any
		wantErr    bool
		incomplete bool
	}{
		{"upstream_error", map[string]any{"field": "data", "reason": "upstream_error"}, true, false},
		{"unavailable", map[string]any{"field": "data", "reason": "unavailable"}, true, false},
		{"incomplete_evidence", map[string]any{"field": "data", "reason": "incomplete_evidence"}, false, true},
		{"total_count_unavailable", map[string]any{"field": "total", "reason": "count_unavailable"}, false, true},
	} {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
				return autotrader.Result{
					"data":        []any{},
					"next_cursor": nil,
					"unknowns":    []any{tc.unknown},
				}
			}}
			_, _, incomplete, err := storedUpbitBars(context.Background(), retro, "KRW-BTC", "1h", time.Hour, cutoff, 10)
			if tc.wantErr {
				if err == nil || !strings.HasPrefix(err.Error(), codeUpstream+" · ") {
					t.Fatalf("err = %v, want %s", err, codeUpstream)
				}
				return
			}
			if err != nil || incomplete != tc.incomplete {
				t.Fatalf("incomplete = %v, err = %v; want incomplete=%v", incomplete, err, tc.incomplete)
			}
		})
	}
}

func TestPlanBarsRejectsIncompleteOnlyWhenRequiredBarsMissing(t *testing.T) {
	cutoff := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	rows := func(opens ...time.Time) autotrader.Result {
		built := make([]map[string]any, 0, len(opens))
		for _, open := range opens {
			built = append(built, upbitRow(open, "1", false))
		}
		result := page(built...)
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}
	sym := predictionscore.Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	t.Run("padding unknown with required bars present", func(t *testing.T) {
		retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
			return rows(cutoff.Add(-48*time.Hour), cutoff.Add(-24*time.Hour))
		}}
		bars, err := planBars(retro, nil)(context.Background(), sym, "1d", cutoff, 2)
		if err != nil || len(bars) != 2 || !bars[0].OpenAt.Equal(cutoff.Add(-48*time.Hour)) || !bars[1].OpenAt.Equal(cutoff.Add(-24*time.Hour)) {
			t.Fatalf("bars = %+v, err = %v", bars, err)
		}
	})
	t.Run("required bar missing", func(t *testing.T) {
		retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
			return rows(cutoff.Add(-48 * time.Hour))
		}}
		_, err := planBars(retro, nil)(context.Background(), sym, "1d", cutoff, 2)
		if err == nil || !strings.HasPrefix(err.Error(), codeUpstream+" · ") {
			t.Fatalf("err = %v, want %s", err, codeUpstream)
		}
	})
	t.Run("binance row cannot satisfy missing Upbit bar", func(t *testing.T) {
		retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
			binance := upbitRow(cutoff.Add(-24*time.Hour), "1", false)
			binance["venue"] = "binance"
			result := page(upbitRow(cutoff.Add(-48*time.Hour), "1", false), binance)
			result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
			return result
		}}
		_, err := planBars(retro, nil)(context.Background(), sym, "1d", cutoff, 2)
		if err == nil || !strings.HasPrefix(err.Error(), codeUpstream+" · ") {
			t.Fatalf("err = %v, want %s", err, codeUpstream)
		}
	})
}

func TestStoredQuizBarsRejectsIncompleteOnlyWhenRequiredBarMissing(t *testing.T) {
	open := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	cutoff := open.Add(time.Hour)
	sym := chartSymbol{Exchange: "UPBIT", Ticker: "BTCKRW", ATSymbol: "KRW-BTC"}
	for _, tc := range []struct {
		name    string
		rows    []map[string]any
		wantErr bool
	}{
		{"present", []map[string]any{upbitRow(open, "1", false)}, false},
		{"missing", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
				result := page(tc.rows...)
				result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
				return result
			}}
			_, err := storedQuizBars(context.Background(), retro, nil, sym, "1h", time.Hour, cutoff, 1)
			if tc.wantErr {
				if err == nil || !strings.HasPrefix(err.Error(), codeUpstream+" · ") {
					t.Fatalf("err = %v, want %s", err, codeUpstream)
				}
				return
			}
			if err != nil {
				t.Fatalf("err = %v", err)
			}
		})
	}
}

func TestUpbitBarsUntilAcceptsIncompleteStoredPage(t *testing.T) {
	base := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		result := page(upbitRow(base, "1", false))
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}}
	upbit := newUpbitCandles(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	}))
	bars, _, _, err := upbitBarsUntil(context.Background(), retro, upbit, "KRW-BTC", "1h", time.Hour, base.Add(2*time.Hour), 2, false)
	if err != nil {
		t.Fatalf("incomplete stored page failed the read-only chart window: %v", err)
	}
	if len(bars) != 1 || !bars[0].OpenAt.Equal(base) {
		t.Fatalf("bars = %+v", bars)
	}
}

func TestUpbitBarsUntilIncompleteStoredPageMarksCoverageGap(t *testing.T) {
	base := time.Date(2026, 12, 13, 6, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		result := page(upbitRow(base, "1", false))
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}}
	upbit := newUpbitCandles(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, io.ErrUnexpectedEOF
	}))
	_, skipped, _, err := upbitBarsUntil(context.Background(), retro, upbit, "KRW-BTC", "1h", time.Hour, base.Add(2*time.Hour), 2, false)
	if err != nil {
		t.Fatalf("incomplete stored page failed the read-only chart window: %v", err)
	}
	if skipped != 1 {
		t.Fatalf("skipped = %d, want the unverified open counted as 1", skipped)
	}
}

func TestChartStructureUntilRefusesIncompleteStoredHistoryWhenPublicFails(t *testing.T) {
	base := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	cutoff := base.Add(4 * time.Hour)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		result := page(upbitRow(base, "1", false))
		result["unknowns"] = []any{map[string]any{"field": "data", "reason": "incomplete_evidence"}}
		return result
	}}
	s := predServer(t, Options{Predictions: &memStore{}, Retro: retro})
	tr := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "4h", "cutoff": cutoff.Format(time.RFC3339),
	})
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("result isError=%v text=%q, want %s", tr.IsError, tr.text(), codeIncompleteHistory)
	}
}

func TestBarsUntilUpbitFollowsCursorsAndKeepsRangesUnder366Days(t *testing.T) {
	retro := &fakeRetro{}
	retro.get = func(q *autotrader.GetBarsParams) autotrader.Result {
		from, to := q.From.Time, q.To.Time
		if days := to.Sub(from).Hours()/24 + 1; days > 366 {
			t.Errorf("range of %.0f days", days)
		}
		var rows []map[string]any
		for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
			// 1d bars open at 00:00Z of each date in the request.
			rows = append(rows, upbitRow(d, "1", false))
		}
		if q.Cursor == nil && len(rows) > 100 {
			res := page(rows[:100]...)
			res["next_cursor"] = "c1"
			return res
		}
		if q.Cursor != nil {
			return page(rows[100:]...)
		}
		return page(rows...)
	}
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}})
	out := decodeBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": "2026-12-13T00:00:00Z", "count": 500}))
	if len(out.Bars) != 500 {
		t.Fatalf("got %d bars, want 500 (needs two windows)", len(out.Bars))
	}
	if last := out.Bars[len(out.Bars)-1]; !last.CloseAt.Equal(time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("last bar closes %v", last.CloseAt)
	}
	if len(retro.calls) < 3 {
		t.Errorf("%d upstream calls; expected cursor follow-ups and two windows", len(retro.calls))
	}
}

func TestBarsUntilClosedErrors(t *testing.T) {
	klineErr := &failingKlines{}
	s := predServer(t, Options{Predictions: &memStore{}, Klines: klineErr, Retro: &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page() }}})
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"unsupported exchange": {map[string]any{"symbol": "BYBIT:BTCUSDT", "tf": "1h", "cutoff": "2026-12-13T00:00:00Z"}, codeUnsupportedSymbol},
		"upbit quote":          {map[string]any{"symbol": "UPBIT:BTCEUR", "tf": "1h", "cutoff": "2026-12-13T00:00:00Z"}, codeUnsupportedSymbol},
		"binance down":         {map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": "2026-12-13T00:00:00Z"}, codeUpstream},
		"bad cutoff":           {map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": "yesterday"}, codeInvalidArgument},
	} {
		tr := s.call(t, "chart_bars_until", tc.args)
		if !tr.IsError || !strings.HasPrefix(tr.text(), tc.want+" · ") {
			t.Errorf("%s: isError=%v text=%q, want prefix %s", name, tr.IsError, tr.text(), tc.want)
		}
	}
	// No retro upstream: UPBIT is not_configured; BINANCE without a reader too.
	s = predServer(t, Options{Predictions: &memStore{}})
	for _, sym := range []string{"UPBIT:BTCKRW", "BINANCE:BTCUSDT"} {
		tr := s.call(t, "chart_bars_until", map[string]any{"symbol": sym, "tf": "1h", "cutoff": "2026-12-13T00:00:00Z"})
		if !tr.IsError || !strings.HasPrefix(tr.text(), codeNotConfigured) {
			t.Errorf("%s: %q", sym, tr.text())
		}
	}
}

type failingKlines struct{}

func (failingKlines) ClosedUntil(context.Context, string, string, time.Time, int) ([]binancepublic.Kline, error) {
	return nil, binancepublic.ErrUnavailable
}

func TestToolGuardsAgainstAReaderThatReturnsALateBar(t *testing.T) {
	late := lateKlines{}
	s := predServer(t, Options{Predictions: &memStore{}, Klines: late})
	out := decodeBars(t, s.call(t, "chart_bars_until", map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "1h", "cutoff": "2026-12-13T10:00:00Z"}))
	if len(out.Bars) != 1 {
		t.Fatalf("got %d bars, want only the closed one", len(out.Bars))
	}
}

type lateKlines struct{}

func (lateKlines) ClosedUntil(context.Context, string, string, time.Time, int) ([]binancepublic.Kline, error) {
	open := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	return []binancepublic.Kline{
		{Open: open, Close: open.Add(time.Hour), O: "1", H: "1", L: "1", C: "1"},
		{Open: open.Add(time.Hour), Close: open.Add(2 * time.Hour), O: "1", H: "1", L: "1", C: "1"},
	}, nil
}

// fixedKlines answers every read with the same closed bars.
type fixedKlines struct{ bars []binancepublic.Kline }

func (f fixedKlines) ClosedUntil(_ context.Context, _, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	var out []binancepublic.Kline
	for _, k := range f.bars {
		if !k.Close.After(cutoff) {
			out = append(out, k)
		}
	}
	return out, nil
}

func TestScoresToolScoresRowsFromBarsAndKeepsLiveAndBlindApart(t *testing.T) {
	open := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return open.Add(90 * time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memStore{rows: []predictions.Row{
		{ID: 1, Mode: "live", Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", TargetBarOpenAt: open, Kind: "close_above", Level: "150000000", Probability: "0.75"},
		{ID: 2, Mode: "blind", Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", TargetBarOpenAt: open, Kind: "touch_above", Level: "151000000", Probability: "0.25"},
		{ID: 3, Mode: "live", Author: "claude", Symbol: "BINANCE:BTCUSDT", TF: "1h", TargetBarOpenAt: open, Kind: "close_below", Level: "90000", Probability: "0.5"},
		{ID: 4, Mode: "live", Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", TargetBarOpenAt: open.Add(time.Hour), Kind: "close_above", Level: "1", Probability: "0.5"},
		{ID: 5, Mode: "live", Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h", TargetBarOpenAt: open.Add(-time.Hour), Kind: "close_above", Level: "1", Probability: "0.5"},
	}}
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		return page(upbitRow(open, "150500000", false)) // high 101, low 99
	}}
	klines := fixedKlines{bars: []binancepublic.Kline{{Open: open, Close: open.Add(time.Hour), O: "1", H: "91000", L: "89000", C: "90500", BaseVolume: "1"}}}
	s := predServer(t, Options{Predictions: store, Retro: retro, Klines: klines})
	tr := s.call(t, "chart_prediction_scores", map[string]any{"limit": 50})
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	var out struct {
		Count       int    `json:"count"`
		ScoredAt    string `json:"scored_at"`
		Predictions []struct {
			ID     int64  `json:"id"`
			Result string `json:"result"`
			Reason string `json:"reason"`
			Level  string `json:"level"`
		} `json:"predictions"`
		Aggregates []struct {
			Mode, Symbol, Author                  string
			Count, Hits, Misses, Pending, Unknown int
			HitRate                               *float64 `json:"hit_rate"`
			Brier                                 *float64
		} `json:"aggregates"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	// upbitRow: high 101, low 99, close as given. Row 1: close 150500000 > 150000000 hit.
	// Row 2: high 101 < 151000000 miss. Row 3: close 90500 < 90000 is false, miss.
	// Row 4's bar is still open at now; row 5's bar has no AT row.
	want := map[int64][2]string{
		1: {"hit", "condition_met"}, 2: {"miss", "condition_not_met"}, 3: {"miss", "condition_not_met"},
		4: {"pending", "target_bar_open"}, 5: {"unknown", "bar_missing"},
	}
	if out.Count != 5 || len(out.Predictions) != 5 || out.ScoredAt != "2026-12-13T10:30:00Z" {
		t.Fatalf("count=%d rows=%d scored_at=%s", out.Count, len(out.Predictions), out.ScoredAt)
	}
	for _, p := range out.Predictions {
		if w := want[p.ID]; p.Result != w[0] || p.Reason != w[1] || p.Level == "" {
			t.Errorf("row %d = %s/%s, want %v", p.ID, p.Result, p.Reason, w)
		}
	}
	live, blind := 0, 0
	for _, a := range out.Aggregates {
		switch a.Mode {
		case "live":
			live++
		case "blind":
			blind++
			if a.Count != 1 || a.Misses != 1 || a.HitRate == nil || *a.HitRate != 0 || a.Brier == nil || *a.Brier != 0.0625 {
				t.Errorf("blind aggregate = %+v", a)
			}
		}
	}
	if live != 2 || blind != 1 || len(out.Aggregates) != 3 {
		t.Errorf("aggregates = %+v, want live per symbol and blind apart", out.Aggregates)
	}
	if len(store.filters) != 1 {
		t.Errorf("store filters = %+v", store.filters)
	}
}

func TestScoresToolWithoutSourcesAnswersUnknown(t *testing.T) {
	open := time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return open.Add(2 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	store := &memStore{rows: []predictions.Row{
		{ID: 1, Mode: "live", Author: "claude", Symbol: "BINANCE:BTCUSDT", TF: "1h", TargetBarOpenAt: open, Kind: "close_above", Level: "1", Probability: "0.5"},
	}}
	s := predServer(t, Options{Predictions: store})
	tr := s.call(t, "chart_prediction_scores", map[string]any{})
	if tr.IsError || !strings.Contains(string(tr.StructuredContent), `"result":"unknown"`) || !strings.Contains(string(tr.StructuredContent), "source_not_configured") {
		t.Errorf("result = %s", tr.StructuredContent)
	}
	bad := s.call(t, "chart_prediction_scores", map[string]any{"from": "yesterday"})
	if !bad.IsError || !strings.HasPrefix(bad.text(), codeInvalidArgument+" · ") {
		t.Errorf("bad filter = %q", bad.text())
	}
}
