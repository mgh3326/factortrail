package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestUpbitKeepsStoredOHLCWithMissingReason(t *testing.T) {
	open := time.Date(2026, 4, 15, 8, 0, 0, 0, time.UTC)
	for _, reason := range []string{"source_mixed", "unavailable"} {
		t.Run(reason, func(t *testing.T) {
			row := upbitRow(open, "101", false)
			row["missing_reason"] = reason
			row["quantity"] = nil
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page(row) }}
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}})
			result := s.call(t, "chart_bars_until", map[string]any{
				"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": "2026-04-15T09:00:00Z", "count": 1,
			})
			var out struct {
				Bars []struct {
					Close         string `json:"close"`
					MissingReason string `json:"missing_reason"`
				} `json:"bars"`
				SkippedUnknown int `json:"skipped_unknown"`
			}
			if err := json.Unmarshal(result.StructuredContent, &out); result.IsError || err != nil {
				t.Fatalf("tool response: %s (%v)", result.text(), err)
			}
			if len(out.Bars) != 1 || out.Bars[0].Close != "101" || out.Bars[0].MissingReason != reason || out.SkippedUnknown != 0 {
				t.Fatalf("stored bar or reason lost: %+v", out)
			}
		})
	}
}

// Synthetic values in the documented Upbit minute candle response shape.
// https://docs.upbit.com/kr/reference/list-candles-minutes
const upbitHourFixture = `[
  {"market":"KRW-BTC","candle_date_time_utc":"2026-04-15T10:00:00","candle_date_time_kst":"2026-04-15T19:00:00","opening_price":900,"high_price":920,"low_price":890,"trade_price":910,"timestamp":1776247200000,"candle_acc_trade_price":9100,"candle_acc_trade_volume":10,"unit":60},
  {"market":"KRW-BTC","candle_date_time_utc":"2026-04-15T08:00:00","candle_date_time_kst":"2026-04-15T17:00:00","opening_price":800,"high_price":820,"low_price":790,"trade_price":810,"timestamp":1776240000000,"candle_acc_trade_price":8100,"candle_acc_trade_volume":10,"unit":60},
  {"market":"KRW-BTC","candle_date_time_utc":"2026-04-15T07:00:00","candle_date_time_kst":"2026-04-15T16:00:00","opening_price":70.123456789012345678,"high_price":72,"low_price":69,"trade_price":71,"timestamp":1776236400000,"candle_acc_trade_price":710,"candle_acc_trade_volume":0.123456789012345678,"unit":60},
  {"market":"KRW-BTC","candle_date_time_utc":"2026-04-15T06:00:00","candle_date_time_kst":"2026-04-15T15:00:00","opening_price":60,"high_price":62,"low_price":59,"trade_price":61,"timestamp":1776232800000,"candle_acc_trade_price":610,"candle_acc_trade_volume":10,"unit":60}
]`

func upbitHTTPResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestUpbitReadThroughFillsEarlierBarsAndGaps(t *testing.T) {
	start := time.Date(2026, 4, 15, 6, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		return page(upbitRow(start.Add(2*time.Hour), "101", false), upbitRow(start.Add(time.Hour), "", true))
	}}
	requests := 0
	upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		q := req.URL.Query()
		if requests > 1 {
			if q.Get("to") != "2026-04-15T06:00:00Z" || q.Get("count") != "1" {
				t.Errorf("unexpected older page: %s", req.URL)
			}
			return upbitHTTPResponse(http.StatusOK, "[]"), nil
		}
		if req.Method != http.MethodGet || req.URL.Scheme != "https" || req.URL.Host != "api.upbit.com" ||
			req.URL.Path != "/v1/candles/minutes/60" || q.Get("market") != "KRW-BTC" ||
			q.Get("to") != "2026-04-15T10:00:00Z" || q.Get("count") != "4" || req.Header.Get("Authorization") != "" {
			t.Errorf("unexpected public candle request: %s %s", req.Method, req.URL)
		}
		return upbitHTTPResponse(http.StatusOK, upbitHourFixture), nil
	}))
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	out := callUpbitBars(t, s, "1h", start.Add(4*time.Hour+30*time.Minute), 4)
	if requests != 2 || out.SkippedUnknown != 1 || out.Note != "" || len(out.Bars) != 3 {
		t.Fatalf("requests=%d chart=%+v", requests, out)
	}
	for i, bar := range out.Bars {
		open := start.Add(time.Duration(i) * time.Hour)
		if !bar.OpenAt.Equal(open) || !bar.CloseAt.Equal(open.Add(time.Hour)) {
			t.Errorf("bar %d: %+v", i, bar)
		}
	}
	if b := out.Bars[1]; b.Open != "70.123456789012345678" || b.Volume != "0.123456789012345678" || b.Source != "upbit_api" {
		t.Errorf("fetched bar: %+v", b)
	}
	if b := out.Bars[2]; b.Close != "101" || b.Source == "upbit_api" {
		t.Errorf("stored bar did not win: %+v", b)
	}
}

func TestUpbitReadThroughKeepsStoredBarsOnFailureAndRefusesRedirect(t *testing.T) {
	open := time.Date(2026, 4, 15, 8, 0, 0, 0, time.UTC)
	for _, failure := range []string{"transport", "redirect", "empty"} {
		t.Run(failure, func(t *testing.T) {
			stored := true
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
				if stored {
					return page(upbitRow(open, "101", false))
				}
				return page()
			}}
			requests := 0
			upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if req.URL.Host != "api.upbit.com" {
					t.Errorf("followed redirect to %s", req.URL.Host)
					return nil, io.ErrUnexpectedEOF
				}
				switch failure {
				case "redirect":
					resp := upbitHTTPResponse(http.StatusFound, "")
					resp.Header = http.Header{"Location": {"https://example.invalid/redirect"}}
					return resp, nil
				case "empty":
					return upbitHTTPResponse(http.StatusOK, "[]"), nil
				default:
					return nil, io.ErrUnexpectedEOF
				}
			}))
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
			cutoff := open.Add(time.Hour)
			out := callUpbitBars(t, s, "1h", cutoff, 2)
			if len(out.Bars) != 1 || out.Bars[0].Close != "101" || requests != 1 {
				t.Fatalf("requests=%d chart=%+v", requests, out)
			}
			if failure == "empty" && (out.Note != "" || out.SkippedUnknown != 1) {
				t.Errorf("successful empty upstream response: %+v", out)
			}
			if failure != "empty" && !strings.Contains(out.Note, "Upbit public candles could not be read") {
				t.Errorf("missing failure note: %+v", out)
			}
			stored = false
			result := s.call(t, "chart_bars_until", map[string]any{
				"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "count": 2,
			})
			if !result.IsError || !strings.HasPrefix(result.text(), codeUpstream+" · ") || requests != 2 {
				t.Errorf("requests=%d empty history: %s", requests, result.text())
			}
		})
	}
}

func TestUpbitReadThroughTimeframesAndPaging(t *testing.T) {
	// The daily fixture uses the documented daily candle shape with UTC opens.
	// https://docs.upbit.com/kr/reference/list-candles-days
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		tf, path string
		step     time.Duration
	}{
		{"15m", "minutes/15", 15 * time.Minute},
		{"4h", "minutes/240", 4 * time.Hour},
		{"1d", "days", 24 * time.Hour},
	} {
		t.Run(tc.tf, func(t *testing.T) {
			requests := 0
			var previous time.Time
			var upbit *upbitCandles
			upbit = newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if upbit.lastRequest.Sub(previous) < time.Second/10 {
					t.Error("requests exceeded the candle rate limit")
				}
				previous = upbit.lastRequest
				to, count := cutoff, 200
				if requests == 2 {
					to, count = cutoff.Add(-200*tc.step), 1
				}
				if req.URL.Path != "/v1/candles/"+tc.path || req.URL.Query().Get("to") != to.Format(time.RFC3339) ||
					req.URL.Query().Get("count") != strconv.Itoa(count) {
					t.Errorf("page %d: %s", requests, req.URL)
				}
				rows := make([]string, count)
				for i := range rows {
					rows[i] = syntheticUpbitCandle(to.Add(-time.Duration(i+1) * tc.step))
				}
				return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
			}))
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page() }}
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
			out := callUpbitBars(t, s, tc.tf, cutoff, 201)
			if requests != 2 || out.SkippedUnknown != 0 || len(out.Bars) != 201 ||
				!out.Bars[0].OpenAt.Equal(cutoff.Add(-201*tc.step)) || !out.Bars[200].CloseAt.Equal(cutoff) {
				t.Fatalf("requests=%d chart=%+v", requests, out)
			}
		})
	}
}

func TestUpbitStructureUsesReadThrough(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page() }}
	upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Path != "/v1/candles/days" {
			t.Errorf("unexpected route: %s", req.URL)
		}
		end, err := time.Parse(time.RFC3339, req.URL.Query().Get("to"))
		if err != nil {
			return nil, err
		}
		count, err := strconv.Atoi(req.URL.Query().Get("count"))
		if err != nil || count < 1 || count > 200 {
			return nil, fmt.Errorf("invalid page count: %d", count)
		}
		rows := make([]string, 0, count)
		for i := 1; i <= count; i++ {
			open := end.AddDate(0, 0, -i)
			if end.Equal(cutoff) {
				open = open.AddDate(0, 0, -1)
			}
			rows = append(rows, syntheticUpbitCandle(open))
		}
		return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
	}))
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	result := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
	})
	var out structureUntilOut
	if err := json.Unmarshal(result.StructuredContent, &out); result.IsError || err != nil {
		t.Fatalf("tool response: %s (%v)", result.text(), err)
	}
	if out.Meta.BarsUsed != structureHTFBars || out.Meta.LastBarTime == nil || !out.Meta.LastBarTime.Equal(cutoff.AddDate(0, 0, -2)) {
		t.Fatalf("structure coverage: %+v", out.Meta)
	}
}

func TestPlanBarsUsesOnlyStoredVolume(t *testing.T) {
	open := time.Date(2026, 4, 15, 7, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page() }}
	symbol := predictionscore.Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	bars, err := planBars(retro, nil, nil)(context.Background(), symbol, "1h", open.Add(time.Hour), 1)
	if err != nil || len(bars) != 0 {
		t.Fatalf("plan bars=%+v error=%v", bars, err)
	}
}

func TestPlanBarsRejectsUnattributedOpen(t *testing.T) {
	open := time.Date(2026, 4, 15, 7, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		return page(upbitRow(open.Add(-time.Hour), "101", false), unattributedRow(open))
	}}
	symbol := predictionscore.Symbol{Exchange: "UPBIT", ATSymbol: "KRW-BTC"}
	bars, err := planBars(retro, nil, nil)(context.Background(), symbol, "1h", open.Add(time.Hour), 2)
	if err == nil || !strings.HasPrefix(err.Error(), codeUpstream+" · ") || len(bars) != 0 {
		t.Fatalf("plan bars=%+v error=%v", bars, err)
	}
}

func syntheticUpbitCandle(open time.Time) string {
	return fmt.Sprintf(`{"market":"KRW-BTC","candle_date_time_utc":%q,"candle_date_time_kst":%q,"opening_price":10,"high_price":12,"low_price":9,"trade_price":11,"timestamp":%d,"candle_acc_trade_price":22,"candle_acc_trade_volume":2}`,
		open.Format("2006-01-02T15:04:05"), open.In(kst).Format("2006-01-02T15:04:05"), open.UnixMilli())
}

func callUpbitBars(t *testing.T, s *retroServer, tf string, cutoff time.Time, count int) barsUntilOut {
	t.Helper()
	result := s.call(t, "chart_bars_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": tf, "cutoff": cutoff.Format(time.RFC3339), "count": count,
	})
	var out barsUntilOut
	if err := json.Unmarshal(result.StructuredContent, &out); result.IsError || err != nil {
		t.Fatalf("tool response: %s (%v)", result.text(), err)
	}
	return out
}

func TestUpbitSparseReadKeepsOlderCandles(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		return page(upbitRow(cutoff.Add(-2*time.Hour), "101", false))
	}}
	upbit := newUpbitCandles(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return upbitHTTPResponse(http.StatusOK, "["+syntheticUpbitCandle(cutoff.Add(-2*time.Hour))+","+syntheticUpbitCandle(cutoff.Add(-3*time.Hour))+"]"), nil
	}))
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	out := callUpbitBars(t, s, "1h", cutoff, 2)
	if len(out.Bars) != 2 || !out.Bars[0].OpenAt.Equal(cutoff.Add(-3*time.Hour)) || out.Bars[1].Close != "101" || out.SkippedUnknown != 1 {
		t.Fatalf("sparse chart: %+v", out)
	}
}

func TestUpbitPartialPageFailureKeepsFetchedBars(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page() }}
	upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("to") != cutoff.Format(time.RFC3339) {
			return upbitHTTPResponse(http.StatusTooManyRequests, ""), nil
		}
		rows := make([]string, 200)
		for i := range rows {
			rows[i] = syntheticUpbitCandle(cutoff.AddDate(0, 0, -i-1))
		}
		return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
	}))
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	out := callUpbitBars(t, s, "1d", cutoff, 201)
	if len(out.Bars) != 200 || out.Note == "" || out.SkippedUnknown != 1 {
		t.Fatalf("bars=%d note=%q skipped=%d", len(out.Bars), out.Note, out.SkippedUnknown)
	}
	result := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
	})
	if !result.IsError || !strings.HasPrefix(result.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("structure accepted an unverified page range: %s", result.text())
	}
}

func TestUpbitFutureCutoffExcludesStillFormingCandle(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return cutoff.Add(58 * time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		return page(upbitRow(cutoff, "101", false))
	}}
	upbit := newUpbitCandles(roundTripFunc(func(*http.Request) (*http.Response, error) {
		return upbitHTTPResponse(http.StatusOK, "["+syntheticUpbitCandle(cutoff)+","+syntheticUpbitCandle(cutoff.Add(-time.Hour))+"]"), nil
	}))
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	out := callUpbitBars(t, s, "1h", cutoff.Add(time.Hour), 1)
	if len(out.Bars) != 1 || !out.Bars[0].CloseAt.Equal(cutoff) {
		t.Fatalf("forming candle in chart: %+v", out)
	}
}

// One stored hourly bar per open except the newest closed slot. The first page
// covers that slot and the 200 slots before it; later pages are refused.
func upbitNewestOnlyFixture(t *testing.T, cutoff time.Time, step time.Duration, count int) (*fakeRetro, *upbitCandles, *int) {
	t.Helper()
	stored := make([]map[string]any, 0, count-1)
	for i := 2; i <= count; i++ {
		stored = append(stored, upbitRow(cutoff.Add(-time.Duration(i)*step), "101", false))
	}
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page(stored...) }}
	requests := 0
	upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		if requests > 1 {
			return upbitHTTPResponse(http.StatusTooManyRequests, ""), nil
		}
		to, err := time.Parse(time.RFC3339, req.URL.Query().Get("to"))
		if err != nil {
			return nil, err
		}
		limit, err := strconv.Atoi(req.URL.Query().Get("count"))
		if err != nil {
			return nil, err
		}
		rows := make([]string, 0, limit)
		for i := 1; i <= limit; i++ {
			rows = append(rows, syntheticUpbitCandle(to.Add(-time.Duration(i)*step)))
		}
		return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
	}))
	return retro, upbit, &requests
}

func TestUpbitNewestMissingSlotUsesOnePage(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	const count = 201
	start := cutoff.Add(-count * time.Hour)
	retro, upbit, requests := upbitNewestOnlyFixture(t, cutoff, time.Hour, count)
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	out := callUpbitBars(t, s, "1h", cutoff, count)
	if *requests != 1 || len(out.Bars) != count || out.SkippedUnknown != 0 || out.Note != "" {
		t.Fatalf("requests=%d bars=%d skipped=%d note=%q", *requests, len(out.Bars), out.SkippedUnknown, out.Note)
	}
	if !out.Bars[0].OpenAt.Equal(start) || !out.Bars[count-1].CloseAt.Equal(cutoff) {
		t.Fatalf("coverage: first=%+v last=%+v", out.Bars[0], out.Bars[count-1])
	}
}

func TestUpbitStructureAcceptsNewestMissingSlot(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	retro, upbit, requests := upbitNewestOnlyFixture(t, cutoff, 24*time.Hour, structureHTFBars)
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	result := s.call(t, "chart_structure_until", map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
	})
	var out structureUntilOut
	if err := json.Unmarshal(result.StructuredContent, &out); result.IsError || err != nil {
		t.Fatalf("tool response: %s (%v)", result.text(), err)
	}
	if *requests != 1 || out.Meta.BarsUsed != structureHTFBars ||
		out.Meta.FirstBarTime == nil || !out.Meta.FirstBarTime.Equal(cutoff.AddDate(0, 0, -structureHTFBars)) {
		t.Fatalf("requests=%d structure coverage: %+v", *requests, out.Meta)
	}
}

func TestUpbitOlderMissingSlotIsStillRead(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	const count = 202
	const older = 201 // the slot just beyond the first page of 200
	stored := make([]map[string]any, 0, count-2)
	for i := 1; i <= count; i++ {
		if i == 1 || i == older {
			continue
		}
		stored = append(stored, upbitRow(cutoff.Add(-time.Duration(i)*time.Hour), "101", false))
	}
	for _, tc := range []struct {
		name       string
		olderFails bool
	}{
		{name: "older read fills it"},
		{name: "older read fails", olderFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page(stored...) }}
			requests := 0
			upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if requests == 1 {
					to, err := time.Parse(time.RFC3339, req.URL.Query().Get("to"))
					if err != nil {
						return nil, err
					}
					limit, err := strconv.Atoi(req.URL.Query().Get("count"))
					if err != nil {
						return nil, err
					}
					rows := make([]string, 0, limit)
					for i := 1; i <= limit; i++ {
						rows = append(rows, syntheticUpbitCandle(to.Add(-time.Duration(i)*time.Hour)))
					}
					return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
				}
				if req.URL.Query().Get("to") != cutoff.Add(-time.Duration(older-1)*time.Hour).Format(time.RFC3339) {
					t.Errorf("older slot was not read: %s", req.URL)
				}
				if tc.olderFails {
					return upbitHTTPResponse(http.StatusTooManyRequests, ""), nil
				}
				return upbitHTTPResponse(http.StatusOK, "["+syntheticUpbitCandle(cutoff.Add(-time.Duration(older)*time.Hour))+"]"), nil
			}))
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
			out := callUpbitBars(t, s, "1h", cutoff, count)
			if tc.olderFails {
				if requests != 2 || out.SkippedUnknown != 1 || out.Note == "" || len(out.Bars) != count-1 {
					t.Fatalf("requests=%d bars=%d skipped=%d note=%q", requests, len(out.Bars), out.SkippedUnknown, out.Note)
				}
				return
			}
			if requests != 2 || out.SkippedUnknown != 0 || out.Note != "" || len(out.Bars) != count {
				t.Fatalf("requests=%d bars=%d skipped=%d note=%q", requests, len(out.Bars), out.SkippedUnknown, out.Note)
			}
			if !out.Bars[1].OpenAt.Equal(cutoff.Add(-time.Duration(older) * time.Hour)) {
				t.Fatalf("older bar missing: %+v", out.Bars)
			}
		})
	}
}

func TestUpbitNoTradeSlotReadsBeforeStoredWindow(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	const count = upbitPageLimit + 2
	start := cutoff.Add(-count * time.Hour)
	older := start.Add(-time.Hour)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		return page(upbitRow(start.Add(time.Hour), "102", false),
			upbitRow(start, "101", false), upbitRow(older.Add(-time.Hour), "100", false))
	}}
	requests := 0
	upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		requests++
		switch requests {
		case 1:
			if q := req.URL.Query(); q.Get("to") != cutoff.Format(time.RFC3339) || q.Get("count") != strconv.Itoa(upbitPageLimit) {
				t.Errorf("first page: %s", req.URL)
			}
			rows := []string{syntheticUpbitCandle(cutoff.Add(-time.Hour))}
			// The second slot had no trades.
			for i := 3; i <= upbitPageLimit+1; i++ {
				rows = append(rows, syntheticUpbitCandle(cutoff.Add(-time.Duration(i)*time.Hour)))
			}
			return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
		case 2:
			if q := req.URL.Query(); q.Get("to") != start.Format(time.RFC3339) || q.Get("count") != "1" {
				t.Errorf("older page: %s", req.URL)
			}
			return upbitHTTPResponse(http.StatusOK, "["+syntheticUpbitCandle(older)+"]"), nil
		default:
			return nil, fmt.Errorf("unexpected page %d: %s", requests, req.URL)
		}
	}))
	s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
	out := callUpbitBars(t, s, "1h", cutoff, count)
	if requests != 2 || len(out.Bars) != count || out.Note != "" {
		t.Fatalf("requests=%d bars=%d note=%q", requests, len(out.Bars), out.Note)
	}
	if first := out.Bars[0]; !first.OpenAt.Equal(older) || first.Source != "upbit_api" {
		t.Fatalf("oldest bar = %+v, want Upbit candle at %s", first, older)
	}
	if out.Bars[1].Close != "101" || out.Bars[2].Close != "102" {
		t.Fatalf("stored candles were replaced: %+v", out.Bars[1:3])
	}
}

func TestUpbitFillStopsOnShortOrNonAdvancingPage(t *testing.T) {
	end := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	start := end.Add(-2 * time.Hour)
	for _, tc := range []struct {
		name     string
		body     string
		wantFrom time.Time
		wantErr  string
	}{
		{
			name:     "short page",
			body:     "[" + syntheticUpbitCandle(end.Add(-time.Hour)) + "]",
			wantFrom: start,
		},
		{
			name:    "non-advancing page",
			body:    "[" + syntheticUpbitCandle(end) + "," + syntheticUpbitCandle(end.Add(time.Hour)) + "]",
			wantErr: "Upbit candle page did not advance",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requests := 0
			upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests++
				if requests != 1 || req.URL.Query().Get("count") != "2" {
					return nil, fmt.Errorf("unexpected page %d: %s", requests, req.URL)
				}
				return upbitHTTPResponse(http.StatusOK, tc.body), nil
			}))
			coveredFrom, err := upbit.fill(context.Background(), "KRW-BTC", "1h", time.Hour, start, end, 2, make(map[time.Time]chartBarOut))
			if requests != 1 || !coveredFrom.Equal(tc.wantFrom) {
				t.Errorf("requests=%d coveredFrom=%s, want one request and %s", requests, coveredFrom, tc.wantFrom)
			}
			if tc.wantErr == "" {
				if err != nil {
					t.Errorf("short page error: %v", err)
				}
			} else if err == nil || err.Error() != tc.wantErr {
				t.Errorf("non-advancing page error = %v, want %q", err, tc.wantErr)
			}
		})
	}
}

func TestUpbitCanceledRequestDoesNotWaitForOtherHTTP(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Query().Get("count") == "2" {
			close(started)
			<-release
		}
		return upbitHTTPResponse(http.StatusOK, "[]"), nil
	}))
	end := time.Date(2026, 4, 15, 10, 0, 0, 0, time.UTC)
	done := make(chan struct{})
	go func() {
		defer close(done)
		upbit.page(context.Background(), "KRW-BTC", "1h", time.Hour, end, 2)
	}()
	t.Cleanup(func() { close(release); <-done })
	<-started
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	result := make(chan error, 1)
	go func() {
		_, err := upbit.page(ctx, "KRW-BTC", "1h", time.Hour, end, 1)
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("canceled caller waited for unrelated HTTP request")
	}
}

// A no-trade slot in the first page leaves the window short of count.
// Stored daily bars run without a hole from inside that page down past start.
func TestUpbitStoredBarsBelowStartCompleteTheCount(t *testing.T) {
	cutoff := time.Date(2026, 4, 15, 0, 0, 0, 0, time.UTC)
	const count = structureHTFBars
	const day = 24 * time.Hour
	start := cutoff.Add(-count * day)
	for _, tc := range []struct {
		name    string
		noTrade []int // slots before cutoff with no candle anywhere
		below   []int // stored slots below start: 1 is directly below it
		wantTo  time.Time
		wantErr bool
	}{
		{name: "slot below start is stored", noTrade: []int{2}, below: []int{1}},
		{name: "slot below start is empty", noTrade: []int{2}, below: []int{2}, wantTo: start, wantErr: true},
		{name: "stored bars below start stay one short", noTrade: []int{2, 4}, below: []int{1, 3}, wantTo: start.Add(-day), wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// The newest closed slot is not stored yet.
			var stored []map[string]any
			for i := 2; i <= count; i++ {
				if !slices.Contains(tc.noTrade, i) {
					stored = append(stored, upbitRow(cutoff.Add(-time.Duration(i)*day), "101", false))
				}
			}
			for _, i := range tc.below {
				stored = append(stored, upbitRow(start.Add(-time.Duration(i)*day), "101", false))
			}
			retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result { return page(stored...) }}
			var requests []string
			upbit := newUpbitCandles(roundTripFunc(func(req *http.Request) (*http.Response, error) {
				requests = append(requests, req.URL.Query().Get("to")+" "+req.URL.Query().Get("count"))
				if len(requests) > 1 {
					return upbitHTTPResponse(http.StatusTooManyRequests, ""), nil
				}
				var rows []string
				for i := 1; len(rows) < upbitPageLimit; i++ {
					if !slices.Contains(tc.noTrade, i) {
						rows = append(rows, syntheticUpbitCandle(cutoff.Add(-time.Duration(i)*day)))
					}
				}
				return upbitHTTPResponse(http.StatusOK, "["+strings.Join(rows, ",")+"]"), nil
			}))
			s := predServer(t, Options{Retro: retro, Predictions: &memStore{}, upbit: upbit})
			check := func(tool string) {
				t.Helper()
				want := []string{cutoff.Format(time.RFC3339) + " " + strconv.Itoa(upbitPageLimit)}
				if !tc.wantTo.IsZero() {
					want = append(want, tc.wantTo.Format(time.RFC3339)+" 1")
				}
				if !slices.Equal(requests, want) {
					t.Errorf("%s requests = %q, want %q", tool, requests, want)
				}
				requests = nil
			}
			out := callUpbitBars(t, s, "1d", cutoff, count)
			check("chart_bars_until")
			// The bars tool still reports the no-trade slot inside the window.
			if !tc.wantErr && (len(out.Bars) != count || out.Note != "" || out.SkippedUnknown != 1) {
				t.Errorf("bars=%d skipped=%d note=%q", len(out.Bars), out.SkippedUnknown, out.Note)
			}
			result := s.call(t, "chart_structure_until", map[string]any{
				"symbol": "UPBIT:BTCKRW", "tf": "1d", "cutoff": cutoff.Format(time.RFC3339),
			})
			check("chart_structure_until")
			incomplete := result.IsError && strings.HasPrefix(result.text(), codeIncompleteHistory+" · ")
			if incomplete != tc.wantErr || (!tc.wantErr && result.IsError) {
				t.Errorf("structure: isError=%v %s", result.IsError, result.text())
			}
		})
	}
}
