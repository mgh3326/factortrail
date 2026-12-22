package getbars

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestDecodeStoredBarPage(t *testing.T) {
	dataUnknown := func(reason string) autotrader.MinutesUnknown {
		return autotrader.MinutesUnknown{Field: "data", Reason: reason}
	}
	for _, tc := range []struct {
		name     string
		unknowns []autotrader.MinutesUnknown
		want     error
	}{
		{name: "none"},
		{name: "unrelated", unknowns: []autotrader.MinutesUnknown{{Field: "coverage", Reason: "upstream_error"}}},
		{name: "missing", unknowns: []autotrader.MinutesUnknown{dataUnknown("missing_data")}},
		{name: "cut", unknowns: []autotrader.MinutesUnknown{dataUnknown("incomplete_evidence")}, want: ErrIncomplete},
		{name: "upstream", unknowns: []autotrader.MinutesUnknown{dataUnknown("upstream_error")}, want: errData},
		{name: "unavailable", unknowns: []autotrader.MinutesUnknown{dataUnknown("unavailable")}, want: errData},
		{name: "unrecognized", unknowns: []autotrader.MinutesUnknown{dataUnknown("future_reason")}, want: errData},
		{name: "failure takes precedence", unknowns: []autotrader.MinutesUnknown{dataUnknown("incomplete_evidence"), dataUnknown("unavailable")}, want: errData},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rows, next, err := decodePage(autotrader.Result{
				"data": []autotrader.BarRow{{Time: time.Unix(60, 0)}}, "next_cursor": "page-2", "unknowns": tc.unknowns,
			})
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			if tc.want == nil && (len(rows) != 1 || next == nil || *next != "page-2") {
				t.Fatalf("complete page = %v, %v", rows, next)
			}
			if tc.want != nil && (rows != nil || next != nil) {
				t.Fatalf("unread page exposed rows or cursor: %v, %v", rows, next)
			}
		})
	}
	for _, data := range []any{make(chan int), "invalid rows"} {
		if _, _, err := decodePage(autotrader.Result{"data": data}); err != errEnvelope {
			t.Errorf("error decoding %T = %v, want %v", data, err, errEnvelope)
		}
	}
}

type testBarReader func(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)

func (f testBarReader) GetBars(ctx context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
	return f(ctx, q)
}

func TestReadUpbitDiscardsEarlierPagesOnCutOrFailure(t *testing.T) {
	down := errors.New("transport failed")
	for _, tc := range []struct {
		name string
		page autotrader.Result
		send error
		want error
	}{
		{name: "transport", send: down, want: down},
		{name: "deadline", send: context.DeadlineExceeded, want: context.DeadlineExceeded},
		{name: "decode", page: autotrader.Result{"data": "invalid"}, want: errEnvelope},
		{name: "cut", page: autotrader.Result{"data": []any{}, "unknowns": []autotrader.MinutesUnknown{{Field: "data", Reason: "incomplete_evidence"}}}, want: ErrIncomplete},
		{name: "failed", page: autotrader.Result{"data": []any{}, "unknowns": []autotrader.MinutesUnknown{{Field: "data", Reason: "upstream_error"}}}, want: errData},
		{name: "page limit", page: autotrader.Result{"data": []any{}, "next_cursor": "next"}, want: ErrPageLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			venue := "upbit"
			calls := 0
			read := testBarReader(func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
				calls++
				if q.Cursor == nil {
					return autotrader.Result{"data": []autotrader.BarRow{{Time: day, Venue: &venue}}, "next_cursor": "next"}, nil
				}
				return tc.page, tc.send
			})
			rows, _, err := ReadUpbit(ctx, read, "KRW-BTC", "1h", day, day)
			if rows != nil || !errors.Is(err, tc.want) {
				t.Fatalf("read = %v, %v, want no rows and %v", rows, err, tc.want)
			}
			wantCalls := 2
			if tc.want == ErrPageLimit {
				wantCalls = 8
			}
			if calls != wantCalls {
				t.Errorf("pages = %d, want %d", calls, wantCalls)
			}
		})
	}
}

func TestDecodeUpbitRequiresDataAndContinuation(t *testing.T) {
	for _, result := range []autotrader.Result{
		{}, {"data": nil}, {"data": []any{}, "truncated": true}, {"data": []any{}, "truncated": true, "next_cursor": ""},
	} {
		if _, _, err := decodePage(result); err != errEnvelope {
			t.Errorf("decode(%v) = %v, want malformed envelope", result, err)
		}
	}
	if _, _, err := decodePage(autotrader.Result{"data": []any{}}); err != nil {
		t.Fatalf("explicit empty data array: %v", err)
	}
}

func TestReadUpbitFiltersHTTPVenues(t *testing.T) {
	open := time.Unix(60, 0).UTC()
	venueUpbit, venueBinance := "upbit", "binance"
	fixture := testBarReader(func(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error) {
		return autotrader.Result{"data": []autotrader.BarRow{
			{Time: open, Venue: &venueUpbit}, {Time: open, Venue: &venueBinance}, {Time: open.Add(time.Hour), Venue: &venueBinance},
		}}, nil
	})
	rows, _, err := ReadUpbit(context.Background(), fixture, "KRW-BTC", "1h", open, open)
	if err != nil || len(rows) != 1 || rows[0].Venue == nil || *rows[0].Venue != "upbit" {
		t.Fatalf("Upbit rows = %+v, %v", rows, err)
	}
}

func TestReadUpbitReportsUnattributedOpens(t *testing.T) {
	day := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	confirmedLater, unnamed, other := day, day.Add(time.Hour), day.Add(2*time.Hour)
	upbit, binance, empty := "upbit", "binance", ""
	for _, tc := range []struct {
		name string
		cut  bool
	}{{name: "complete"}, {name: "cut", cut: true}} {
		t.Run(tc.name, func(t *testing.T) {
			read := testBarReader(func(_ context.Context, q *autotrader.GetBarsParams) (autotrader.Result, error) {
				if q.Cursor == nil {
					return autotrader.Result{"data": []autotrader.BarRow{
						{Time: confirmedLater}, {Time: unnamed, Venue: &empty}, {Time: other, Venue: &binance},
					}, "next_cursor": "next"}, nil
				}
				result := autotrader.Result{"data": []autotrader.BarRow{{Time: confirmedLater, Venue: &upbit}}}
				if tc.cut {
					result["unknowns"] = []autotrader.MinutesUnknown{{Field: "data", Reason: "incomplete_evidence"}}
				}
				return result, nil
			})
			rows, unattributed, err := ReadUpbit(context.Background(), read, "KRW-BTC", "1h", day, day)
			if tc.cut {
				if !errors.Is(err, ErrIncomplete) || rows != nil || unattributed != nil {
					t.Fatalf("cut window = %v, %v, %v", rows, unattributed, err)
				}
				return
			}
			if err != nil || len(rows) != 1 || !rows[0].Time.Equal(confirmedLater) || len(unattributed) != 1 || !unattributed[unnamed] {
				t.Fatalf("read = %+v, %v, %v", rows, unattributed, err)
			}
		})
	}
}
