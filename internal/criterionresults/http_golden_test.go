package criterionresults

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/http_mock.golden.json")

// pageMock answers every strategy with one fixed envelope, or an error.
type pageMock struct {
	result autotrader.Result
	err    error
	calls  int
}

func (m *pageMock) MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	m.calls++
	return m.result, m.err
}

// The AT HTTP upstream (the switch unset or http) keeps main's reading of every
// envelope shape. testdata/http_mock.golden.json was written by main at
// 906ef68 with -update-golden.
func TestHTTPSourceIsUnchanged(t *testing.T) {
	v1 := "criterion.learn-a.v1"
	resting := trip(v1, "open", "USDT", nil)
	resting["reason"], resting["round_trip_ref"] = "awaiting_fill", "mock_round_trip-1"
	resting["legs"] = []any{map[string]any{"role": "entry", "status": "accepted"}}
	unknown := func(field, reason string) []any {
		return []any{map[string]any{"field": field, "reason": reason}}
	}
	cases := map[string]*pageMock{
		"resting and closed": {result: autotrader.Result{"total": 2, "truncated": false, "next_cursor": nil,
			"data": []any{resting, trip(v1, "closed", "USDT", "1.5")}}},
		"source unknown with a null total": {result: autotrader.Result{"total": nil, "truncated": false, "next_cursor": nil,
			"data": []any{}, "unknowns": unknown("source.mock_strategy_orders", "unavailable")}},
		"rows with a null total": {result: autotrader.Result{"total": nil, "truncated": false, "next_cursor": nil,
			"data": []any{trip(v1, "closed", "USDT", "2")}, "unknowns": unknown("total", "count_unavailable")}},
		"truncated without a cursor": {result: autotrader.Result{"total": 9, "truncated": true, "next_cursor": nil,
			"data": []any{trip(v1, "closed", "USDT", nil)}}},
		"truncated and empty": {result: autotrader.Result{"truncated": true, "next_cursor": nil, "data": []any{}}},
		"a cursor to the cap": {result: autotrader.Result{"truncated": true, "next_cursor": "1", "data": []any{trip(v1, "open", "USDT", nil)}}},
		"no data":             {result: autotrader.Result{"total": 0}},
		"upstream error":      {err: errors.New("down")},
	}
	got := map[string]any{}
	for name, mock := range cases {
		out := read(t, reader(twoVersions(), mock), Query{})
		var versions []Mock
		for _, v := range out.Versions {
			versions = append(versions, v.Mock)
		}
		got[name] = map[string]any{"mock": versions, "calls": mock.calls}
	}
	encoded, err := json.MarshalIndent(got, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	encoded = append(encoded, '\n')
	const path = "testdata/http_mock.golden.json"
	if *updateGolden {
		if err := os.WriteFile(path, encoded, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != string(want) {
		t.Errorf("HTTP mock results differ from main:\n%s", encoded)
	}
}
