package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memLines is an in-memory LineStore with the store's own validation.
type memLines struct {
	rows    []predictions.LineRow
	inserts []predictions.Line
	filters []predictions.LineFilter
	failure error
}

func (m *memLines) InsertLine(_ context.Context, l predictions.Line) (predictions.LineRow, error) {
	m.inserts = append(m.inserts, l)
	if m.failure != nil {
		return predictions.LineRow{}, m.failure
	}
	l = l.Normalized()
	if err := l.Validate(); err != nil {
		return predictions.LineRow{}, err
	}
	row := predictions.LineRow{ID: int64(len(m.rows) + 1), CreatedAt: time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC), Symbol: l.Symbol, TF: l.TF, Kind: l.Kind, Anchors: l.Anchors}
	if l.ReplayAsOf != nil {
		at := l.ReplayAsOf.UTC()
		row.ReplayAsOf = &at
	}
	if l.Label != "" {
		label := l.Label
		row.Label = &label
	}
	m.rows = append(m.rows, row)
	return row, nil
}

func (m *memLines) ListLines(_ context.Context, f predictions.LineFilter) ([]predictions.LineRow, error) {
	m.filters = append(m.filters, f)
	if m.failure != nil {
		return nil, m.failure
	}
	out := []predictions.LineRow{}
	mode := f.Mode
	if mode == "" {
		mode = predictions.LineModeLive
	}
	for _, r := range m.rows {
		if mode == predictions.LineModeLive && r.ReplayAsOf != nil {
			continue
		}
		if mode == predictions.LineModeReplay && r.ReplayAsOf == nil {
			continue
		}
		if f.IncludeRetired || r.RetiredAt == nil {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memLines) RetireLine(_ context.Context, id int64) (predictions.LineRow, error) {
	if m.failure != nil {
		return predictions.LineRow{}, m.failure
	}
	for i := range m.rows {
		if m.rows[i].ID == id {
			if m.rows[i].RetiredAt != nil {
				return predictions.LineRow{}, predictions.ErrLineRetired
			}
			at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
			m.rows[i].RetiredAt = &at
			return m.rows[i], nil
		}
	}
	return predictions.LineRow{}, predictions.ErrLineNotFound
}

func TestLineToolsAreListedOnlyWithALineStore(t *testing.T) {
	names := []string{"chart_line_save", "chart_line_list", "chart_line_retire"}
	with := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Lines: &memLines{}}))
	without := toolNamesOf(t, predServer(t, Options{Retro: &fakeRetro{}, Predictions: &memStore{}}))
	have := map[string]bool{}
	for _, n := range with {
		have[n] = true
	}
	for _, n := range names {
		if !have[n] {
			t.Errorf("%s is not listed with a line store (got %v)", n, with)
		}
	}
	for _, n := range without {
		if strings.HasPrefix(n, "chart_line_") {
			t.Errorf("%s is listed without a line store", n)
		}
	}
	// A call to an absent tool is refused.
	s := predServer(t, Options{Retro: &fakeRetro{}})
	if _, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_line_save", "arguments": map[string]any{}}); rpcErr == nil {
		t.Error("chart_line_save was callable without a store")
	}
}

func trendArgs() map[string]any {
	return map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1h", "kind": "trend", "label": "상승 추세",
		"anchors": []any{
			map[string]any{"time": "2026-12-13T04:00:00Z", "price": "150000000.50"},
			map[string]any{"time": "2026-12-13T00:00:00+00:00", "price": "149000000"},
		},
	}
}

func TestSaveReturnsTheStoredLineWithDecimalStringsAndOrdersTheBaseAnchors(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	tr := s.call(t, "chart_line_save", trendArgs())
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	var row struct {
		ID        int64  `json:"id"`
		CreatedAt string `json:"created_at"`
		Kind      string `json:"kind"`
		Label     string `json:"label"`
		RetiredAt any    `json:"retired_at"`
		Anchors   []struct {
			Time  string `json:"time"`
			Price string `json:"price"`
		} `json:"anchors"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &row); err != nil {
		t.Fatal(err)
	}
	if row.ID != 1 || row.CreatedAt != "2026-12-13T09:30:00Z" || row.Kind != "trend" || row.Label != "상승 추세" || row.RetiredAt != nil {
		t.Errorf("row = %+v", row)
	}
	// The earlier anchor comes first even though it was sent second; decimals stay strings.
	if len(row.Anchors) != 2 || row.Anchors[0].Time != "2026-12-13T00:00:00Z" || row.Anchors[0].Price != "149000000" || row.Anchors[1].Price != "150000000.50" {
		t.Errorf("anchors = %+v", row.Anchors)
	}
	if len(store.inserts) != 1 || store.inserts[0].Symbol != "UPBIT:BTCKRW" || store.inserts[0].Label != "상승 추세" {
		t.Errorf("insert = %+v", store.inserts)
	}
}

func TestSaveRefusalsUseClosedCodes(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	tooFew := func(a map[string]any) { a["anchors"] = a["anchors"].([]any)[:1] }
	for name, tc := range map[string]struct {
		mutate func(map[string]any)
		want   string
	}{
		"unsupported symbol": {func(a map[string]any) { a["symbol"] = "KRX:005930" }, codeUnsupportedSymbol},
		"too few anchors":    {tooFew, codeInvalidArgument},
		"bad anchor time":    {func(a map[string]any) { a["anchors"].([]any)[0].(map[string]any)["time"] = "noon" }, codeInvalidArgument},
		"unaligned time":     {func(a map[string]any) { a["anchors"].([]any)[0].(map[string]any)["time"] = "2026-12-13T04:30:00Z" }, codeInvalidArgument},
		"same time":          {func(a map[string]any) { a["anchors"].([]any)[0].(map[string]any)["time"] = "2026-12-13T00:00:00Z" }, codeInvalidArgument},
	} {
		a := trendArgs()
		tc.mutate(a)
		tr := s.call(t, "chart_line_save", a)
		if !tr.IsError || !strings.HasPrefix(tr.text(), tc.want+" · ") {
			t.Errorf("%s: isError=%v text=%q, want prefix %q", name, tr.IsError, tr.text(), tc.want)
		}
	}
	// Schema-level refusals: an unknown field, a numeric price, a bad enum, no anchors, four anchors.
	for name, mutate := range map[string]func(map[string]any){
		"unknown field":  func(a map[string]any) { a["created_at"] = "2000-01-01T00:00:00Z" },
		"numeric price":  func(a map[string]any) { a["anchors"].([]any)[0].(map[string]any)["price"] = 150000000.5 },
		"price exponent": func(a map[string]any) { a["anchors"].([]any)[0].(map[string]any)["price"] = "1e8" },
		"bad kind":       func(a map[string]any) { a["kind"] = "ray" },
		"no anchors":     func(a map[string]any) { a["anchors"] = []any{} },
		"four anchors": func(a map[string]any) {
			x := a["anchors"].([]any)[0]
			a["anchors"] = []any{x, x, x, x}
		},
		"anchor extra field": func(a map[string]any) { a["anchors"].([]any)[0].(map[string]any)["volume"] = "1" },
	} {
		a := trendArgs()
		mutate(a)
		result, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_line_save", "arguments": a})
		var tr toolResult
		_ = json.Unmarshal(result, &tr)
		if rpcErr == nil && !tr.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(store.rows) != 0 {
		t.Errorf("%d lines stored by refused calls", len(store.rows))
	}
}

func TestSaveMapsStoreFailuresWithoutLeakingDriverText(t *testing.T) {
	store := &memLines{failure: &predictions.Rejected{Constraint: "chart_lines_channel_width"}}
	s := predServer(t, Options{Lines: store})
	if tr := s.call(t, "chart_line_save", trendArgs()); !tr.IsError || tr.text() != "rejected · channel_width" {
		t.Errorf("rejected: %q", tr.text())
	}
	store.failure = errors.New("dial tcp 10.0.0.5:5432: password authentication failed for user x")
	tr := s.call(t, "chart_line_save", trendArgs())
	if !tr.IsError || strings.Contains(tr.text(), "10.0.0.5") || !strings.HasPrefix(tr.text(), codeStoreUnavailable) {
		t.Errorf("store failure leaked or lost its code: %q", tr.text())
	}
}

func TestListPassesFiltersAndLeavesRetiredLinesOutByDefault(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	for i := 0; i < 2; i++ {
		if tr := s.call(t, "chart_line_save", trendArgs()); tr.IsError {
			t.Fatal(tr.text())
		}
	}
	if tr := s.call(t, "chart_line_retire", map[string]any{"id": 1}); tr.IsError {
		t.Fatal(tr.text())
	}
	var out struct {
		Count int `json:"count"`
		Lines []struct {
			ID        int64   `json:"id"`
			RetiredAt *string `json:"retired_at"`
		} `json:"lines"`
	}
	tr := s.call(t, "chart_line_list", map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1h", "limit": 25})
	if tr.IsError {
		t.Fatal(tr.text())
	}
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil || out.Count != 1 || out.Lines[0].ID != 2 || out.Lines[0].RetiredAt != nil {
		t.Errorf("active list = %+v, %v", out, err)
	}
	if f := store.filters[0]; f.Symbol != "UPBIT:BTCKRW" || f.TF != "1h" || f.Limit != 25 || f.IncludeRetired {
		t.Errorf("filter = %+v", f)
	}
	tr = s.call(t, "chart_line_list", map[string]any{"include_retired": true})
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil || out.Count != 2 || out.Lines[0].RetiredAt == nil {
		t.Errorf("list with retired = %+v, %v", out, err)
	}
	result, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_line_list", "arguments": map[string]any{"limit": 201}})
	var bad toolResult
	_ = json.Unmarshal(result, &bad)
	if rpcErr == nil && !bad.IsError {
		t.Error("limit 201 accepted")
	}
}

func TestRetireReturnsTheLineAndRefusesASecondRetire(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	if tr := s.call(t, "chart_line_save", trendArgs()); tr.IsError {
		t.Fatal(tr.text())
	}
	tr := s.call(t, "chart_line_retire", map[string]any{"id": 1})
	if tr.IsError {
		t.Fatalf("retire: %s", tr.text())
	}
	var row struct {
		ID        int64   `json:"id"`
		RetiredAt *string `json:"retired_at"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &row); err != nil || row.ID != 1 || row.RetiredAt == nil || *row.RetiredAt != "2026-12-13T10:00:00Z" {
		t.Errorf("retired row = %+v, %v", row, err)
	}
	for name, tc := range map[string]struct {
		id   int
		want string
	}{"again": {1, codeAlreadyRetired}, "unknown": {99, codeNotFound}} {
		tr := s.call(t, "chart_line_retire", map[string]any{"id": tc.id})
		if !tr.IsError || !strings.HasPrefix(tr.text(), tc.want+" · ") {
			t.Errorf("%s: %q, want prefix %q", name, tr.text(), tc.want)
		}
	}
	// A non-positive or non-integer id never reaches the store.
	for _, id := range []any{0, -1, 1.5, "1"} {
		result, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_line_retire", "arguments": map[string]any{"id": id}})
		var bad toolResult
		_ = json.Unmarshal(result, &bad)
		if rpcErr == nil && !bad.IsError {
			t.Errorf("id %v accepted", id)
		}
	}
	// There is no tool to edit or delete a line.
	for _, n := range toolNamesOf(t, s) {
		if strings.HasPrefix(n, "chart_line_") && n != "chart_line_save" && n != "chart_line_list" && n != "chart_line_retire" {
			t.Errorf("unexpected line tool %s", n)
		}
	}
}

func replayTrendArgs() map[string]any {
	return map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1h", "kind": "trend", "label": "리플레이",
		"as_of": "2025-06-21T12:00:00Z",
		"anchors": []any{
			map[string]any{"time": "2025-06-21T08:00:00Z", "price": "150"},
			map[string]any{"time": "2025-06-21T04:00:00Z", "price": "148"},
		},
	}
}

func TestSaveWithoutAsOfKeepsTheStoredLineJSON(t *testing.T) {
	s := predServer(t, Options{Lines: &memLines{}})
	tr := s.call(t, "chart_line_save", trendArgs())
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	want := `{"id":1,"created_at":"2026-12-13T09:30:00Z","symbol":"UPBIT:BTCKRW","tf":"1h","kind":"trend","anchors":[{"time":"2026-12-13T00:00:00Z","price":"149000000"},{"time":"2026-12-13T04:00:00Z","price":"150000000.50"}],"label":"상승 추세","retired_at":null}`
	if got := compact(t, tr.StructuredContent); got != want {
		t.Errorf("live save JSON changed:\n got %s\nwant %s", got, want)
	}
}

func TestSaveAsOfStoresReplayLineAndKeepsCreatedAt(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	tr := s.call(t, "chart_line_save", replayTrendArgs())
	if tr.IsError {
		t.Fatalf("error: %s", tr.text())
	}
	var row struct {
		ID         int64   `json:"id"`
		CreatedAt  string  `json:"created_at"`
		ReplayAsOf *string `json:"replay_as_of"`
		Anchors    []struct {
			Time string `json:"time"`
		} `json:"anchors"`
	}
	if err := json.Unmarshal(tr.StructuredContent, &row); err != nil {
		t.Fatal(err)
	}
	if row.CreatedAt != "2026-12-13T09:30:00Z" || row.ReplayAsOf == nil || *row.ReplayAsOf != "2025-06-21T12:00:00Z" ||
		len(row.Anchors) != 2 || row.Anchors[0].Time != "2025-06-21T04:00:00Z" {
		t.Errorf("replay row = %+v", row)
	}
	if len(store.inserts) != 1 || store.inserts[0].ReplayAsOf == nil || !store.inserts[0].ReplayAsOf.Equal(time.Date(2025, 6, 21, 12, 0, 0, 0, time.UTC)) {
		t.Errorf("insert = %+v", store.inserts)
	}
}

func TestSaveAsOfRefusesFutureBefore2017AndAnchorsAfterIt(t *testing.T) {
	oldNow := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 13, 9, 30, 0, 0, time.UTC) }
	t.Cleanup(func() { nowFunc = oldNow })
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"future": {func() map[string]any {
			a := trendArgs()
			a["as_of"] = "2026-12-13T10:00:00Z"
			return a
		}(), "as_of must be in the past"},
		"now is not past": {func() map[string]any {
			a := trendArgs()
			a["as_of"] = "2026-12-13T09:30:00Z"
			return a
		}(), "as_of must be in the past"},
		"before 2017": {func() map[string]any {
			a := trendArgs()
			a["as_of"] = "2016-12-31T23:59:59Z"
			return a
		}(), "2017-01-01"},
		"anchor after as_of": {func() map[string]any {
			a := replayTrendArgs()
			a["as_of"] = "2025-06-21T05:00:00Z"
			return a
		}(), "at or before as_of"},
		"bad as_of": {func() map[string]any {
			a := trendArgs()
			a["as_of"] = "yesterday"
			return a
		}(), "as_of must be RFC3339"},
	} {
		tr := s.call(t, "chart_line_save", tc.args)
		if !tr.IsError || !strings.HasPrefix(tr.text(), codeInvalidArgument+" · ") || !strings.Contains(tr.text(), tc.want) {
			t.Errorf("%s: isError=%v text=%q, want %s containing %q", name, tr.IsError, tr.text(), codeInvalidArgument, tc.want)
		}
	}
	if len(store.rows) != 0 {
		t.Errorf("refused replay saves stored %d rows", len(store.rows))
	}
}

func TestListModeDefaultsToLiveAndRowsCarryReplayAsOf(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	if tr := s.call(t, "chart_line_save", trendArgs()); tr.IsError {
		t.Fatal(tr.text())
	}
	if tr := s.call(t, "chart_line_save", replayTrendArgs()); tr.IsError {
		t.Fatal(tr.text())
	}
	list := func(args map[string]any) (int, []map[string]json.RawMessage) {
		t.Helper()
		tr := s.call(t, "chart_line_list", args)
		if tr.IsError {
			t.Fatalf("list %v: %s", args, tr.text())
		}
		var out struct {
			Count int                          `json:"count"`
			Lines []map[string]json.RawMessage `json:"lines"`
		}
		if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
			t.Fatal(err)
		}
		return out.Count, out.Lines
	}
	count, rows := list(map[string]any{})
	if count != 1 || len(rows) != 1 {
		t.Fatalf("default list = %d rows: %v", count, rows)
	}
	if raw, ok := rows[0]["replay_as_of"]; !ok || string(raw) != "null" {
		t.Errorf("live row replay_as_of = %q, present=%v; want null", raw, ok)
	}
	if store.filters[len(store.filters)-1].Mode != predictions.LineModeLive {
		t.Errorf("default mode filter = %+v", store.filters[len(store.filters)-1])
	}
	count, rows = list(map[string]any{"mode": "replay"})
	if count != 1 || len(rows) != 1 || string(rows[0]["replay_as_of"]) != `"2025-06-21T12:00:00Z"` {
		t.Errorf("replay list = %d %v", count, rows)
	}
	count, rows = list(map[string]any{"mode": "all"})
	if count != 2 || len(rows) != 2 {
		t.Errorf("all list = %d %v", count, rows)
	}
	if len(rows) == 2 && string(rows[0]["replay_as_of"]) == "null" && string(rows[1]["replay_as_of"]) == "null" {
		t.Errorf("all list lost replay_as_of: %v", rows)
	}
	result, rpcErr := s.rpc(t, "tools/call", map[string]any{"name": "chart_line_list", "arguments": map[string]any{"mode": "both"}})
	var bad toolResult
	_ = json.Unmarshal(result, &bad)
	if rpcErr == nil && !bad.IsError {
		t.Error("invalid mode accepted")
	}
}

func TestSaveRefusesAGivenEmptyAsOf(t *testing.T) {
	store := &memLines{}
	s := predServer(t, Options{Lines: store})
	if tr := s.call(t, "chart_line_save", trendArgs()); tr.IsError || len(store.rows) != 1 || store.rows[0].ReplayAsOf != nil {
		t.Fatalf("omitted as_of: %q, rows %+v, want one live line", tr.text(), store.rows)
	}
	for name, empty := range map[string]any{"empty string": "", "null": nil, "empty object": map[string]any{}} {
		a := trendArgs()
		a["as_of"] = empty
		tr := s.call(t, "chart_line_save", a)
		if !tr.IsError || !strings.HasPrefix(tr.text(), codeInvalidArgument+" · as_of ") {
			t.Errorf("%s: isError=%v text=%q, want invalid_argument naming as_of", name, tr.IsError, tr.text())
		}
	}
	if len(store.inserts) != 1 {
		t.Errorf("%d inserts, want only the omitted as_of one", len(store.inserts))
	}
}
