package chartseries

import (
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

type apiFunc func(context.Context, chartapi.Query) (chartapi.Response, error)

func (f apiFunc) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	return f(ctx, q)
}

type storedFunc func(context.Context, Request) (Result, error)

func (f storedFunc) ReadChart(ctx context.Context, q Request) (Result, error) {
	return f(ctx, q)
}

func TestStoredBarsUntilReadReasons(t *testing.T) {
	cut := at("2026-12-10T01:00:00Z")
	q := Request{Market: "kr", TF: "1d", Until: cut}
	bar := Bar{Row: Row{At: cut.Add(-24 * time.Hour), Venue: "KRX"}, End: cut, Complete: true}
	for _, reason := range []string{"stored_unavailable", "daily_unavailable"} {
		t.Run(reason, func(t *testing.T) {
			reads := 0
			src := storedFunc(func(context.Context, Request) (Result, error) {
				reads++
				if reads == 1 {
					return Result{Bars: []Bar{bar}}, nil
				}
				return Result{Reasons: []string{"revisions_unavailable", reason}}, nil
			})
			bars, _, err := StoredBarsUntil(context.Background(), src, q, "KRX", 2)
			if !errors.Is(err, ErrStoredUnavailable) || len(bars) != 0 || reads != 2 {
				t.Fatalf("reads=%d bars=%v err=%v", reads, bars, err)
			}
		})
	}
	src := storedFunc(func(context.Context, Request) (Result, error) {
		return Result{Bars: []Bar{bar}, Reasons: []string{"revisions_unavailable"}}, nil
	})
	bars, _, err := StoredBarsUntil(context.Background(), src, q, "KRX", 1)
	if err != nil || len(bars) != 1 || !bars[0].At.Equal(bar.At) {
		t.Fatalf("bars=%v err=%v", bars, err)
	}
}

func TestFillwirePreferredWithBoundedWindows(t *testing.T) {
	start := at("2026-12-10T01:00:00Z")
	// A BTC market has no direct bars, so its hours still come from minutes.
	q := Request{Market: "crypto", Symbol: "BTC-ETH", TF: "1h", From: start, Until: start.Add(48 * time.Hour), AsOf: start.Add(26*time.Hour + 30*time.Second)}
	var calls atomic.Int32
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		calls.Add(1)
		if query.Venue != "upbit" || query.Symbol != q.Symbol || query.Interval != chartapi.Interval1m || query.To.Sub(query.From) > 24*time.Hour {
			t.Errorf("unexpected request %+v", query)
		}
		var rows []chartapi.BarStatus
		for m := query.From; m.Before(query.To); m = m.Add(time.Minute) {
			b := chartapi.BarStatus{Time: m, Status: chartapi.StatusNoTrade}
			if m.Minute() == 0 {
				b.Status = chartapi.StatusConfirmed
				b.Bar = &chartapi.Bar{Open: "1", High: "3", Low: "1", Close: "2", Volume: "0.1"}
			} else if m.Equal(start.Add(3 * time.Minute)) {
				b.Status = chartapi.StatusNotCollected
			}
			rows = append(rows, b)
		}
		return chartapi.Response{Bars: rows}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		t.Error("stored source called with a served series")
		return Result{}, errors.New("unexpected stored read")
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil || out.Source != Fillwire || calls.Load() != 2 || len(out.Bars) != 26 {
		t.Fatalf("source=%s calls=%d bars=%d err=%v", out.Source, calls.Load(), len(out.Bars), err)
	}
	if out.Bars[0].Complete || !out.Bars[1].Complete || out.Bars[1].Present != 1 || out.Bars[1].Volume != "0.1" {
		t.Errorf("first buckets %+v", out.Bars[:2])
	}
}

func TestFillwireFallbackOnUnavailableUnsupportedAndEmpty(t *testing.T) {
	start := at("2026-12-10T00:00:00Z")
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1d", From: start, Until: start.Add(48 * time.Hour), AsOf: start.Add(48 * time.Hour)}
	for _, apiErr := range []error{chartapi.ErrUnavailable, chartapi.ErrUnsupported, nil} {
		reads := 0
		apiCalls := 0
		src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
			apiCalls++
			if query.Interval != chartapi.Interval1d {
				t.Errorf("daily request used %s", query.Interval)
			}
			return chartapi.Response{}, apiErr
		}), Stored: storedFunc(func(_ context.Context, query Request) (Result, error) {
			reads++
			if query != q {
				t.Errorf("fallback changed request: %+v", query)
			}
			return Result{Source: Database}, nil
		})}
		out, err := src.ReadChart(context.Background(), q)
		if err != nil || out.Source != Database || reads != 1 || apiCalls != 1 {
			t.Errorf("API %v, stored=%d API=%d source=%q err=%v", apiErr, reads, apiCalls, out.Source, err)
		}
	}
}

type listingFunc func(context.Context, string) (string, error)

func (f listingFunc) ReadListingVenue(ctx context.Context, symbol string) (string, error) {
	return f(ctx, symbol)
}

// minuteBar is one confirmed 1m answer row for the fake chart API.
func minuteBar(at time.Time, close string) chartapi.BarStatus {
	return chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
		Bar: &chartapi.Bar{Open: close, High: close, Low: close, Close: close, Volume: "1"}}
}

func barAt(bars []Bar, venue, segment string, at time.Time) *Bar {
	for i, b := range bars {
		if b.Venue == venue && b.Segment == segment && b.At.Equal(at) {
			return &bars[i]
		}
	}
	return nil
}

// A KR minute read asks chart-api for both stored venues, KRX and NTX, and
// labels the NTX bars by the KST session the stored reader would set.
func TestFillwireKRAsksKRXAndNTX(t *testing.T) {
	// KST 2026-12-10: 08:10 pre, 10:00 overlap, 16:00 post.
	pre := at("2026-12-09T23:10:00Z")
	overlap := at("2026-12-10T01:00:00Z")
	post := at("2026-12-10T07:00:00Z")
	regular := at("2026-12-10T01:30:00Z") // 10:30 KST, KRX regular
	q := Request{Market: "kr", Symbol: "005930", TF: "1h",
		From: at("2026-12-09T20:00:00Z"), Until: at("2026-12-10T10:00:00Z"), AsOf: at("2026-12-10T10:00:00Z")}
	var venues []string
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		if query.Session != "" {
			t.Errorf("KR query sent session %q", query.Session)
		}
		venues = append(venues, query.Venue)
		switch query.Venue {
		case "KRX":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(regular, "100")}}, nil
		case "NTX":
			return chartapi.Response{Bars: []chartapi.BarStatus{
				minuteBar(pre, "90"), minuteBar(overlap, "95"), minuteBar(post, "97")}}, nil
		}
		t.Errorf("unexpected venue %q", query.Venue)
		return chartapi.Response{}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		t.Error("stored source called while every venue answered")
		return Result{}, errors.New("unexpected stored read")
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	got := map[string]bool{}
	for _, v := range venues {
		got[v] = true
	}
	if !got["KRX"] || !got["NTX"] || len(venues) != 2 {
		t.Fatalf("queried venues %v, want KRX and NTX once each", venues)
	}
	if barAt(out.Bars, "KRX", "KRX_REGULAR", at("2026-12-10T01:00:00Z")) == nil {
		t.Errorf("no KRX_REGULAR bar at 10:00 KST: %+v", out.Bars)
	}
	for _, tc := range []struct {
		segment string
		at      time.Time
	}{
		{"NXT_PRE", at("2026-12-09T23:00:00Z")},
		{"NXT_OVERLAP", at("2026-12-10T01:00:00Z")},
		{"NXT_POST", at("2026-12-10T06:40:00Z")},
	} {
		if barAt(out.Bars, "NTX", tc.segment, tc.at) == nil {
			t.Errorf("no NTX %s bar at %s: %+v", tc.segment, tc.at, out.Bars)
		}
	}
}

// A US minute read asks chart-api for four series: the listing venue regular,
// its pre and post sessions, and its KIS day-market code (NYSE→BAY). The day
// bars carry US_DAY and bars outside a pre or post session window are dropped.
func TestFillwireUSAsksListingSessionsAndDayVenue(t *testing.T) {
	pre := at("2026-12-10T13:00:00Z")     // 08:00 ET, premarket
	regular := at("2026-12-10T15:00:00Z") // 10:00 ET, regular session
	post := at("2026-12-10T22:00:00Z")    // 17:00 ET, aftermarket
	day := at("2026-12-10T02:00:00Z")     // 11:00 KST, inside the day window
	q := Request{Market: "us", Symbol: "F", TF: "1h",
		From: at("2026-12-10T00:00:00Z"), Until: at("2026-12-11T00:00:00Z"), AsOf: at("2026-12-11T00:00:00Z")}
	type asked struct{ venue, session string }
	var series []asked
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		series = append(series, asked{query.Venue, query.Session})
		switch {
		case query.Venue == "NYSE" && query.Session == "":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(regular, "10")}}, nil
		case query.Venue == "NYSE" && query.Session == "pre":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(pre, "9"), minuteBar(regular, "99")}}, nil
		case query.Venue == "NYSE" && query.Session == "post":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(post, "8"), minuteBar(pre, "77")}}, nil
		case query.Venue == "BAY" && query.Session == "":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(day, "7")}}, nil
		}
		t.Errorf("unexpected series %q/%q", query.Venue, query.Session)
		return chartapi.Response{}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		t.Error("stored source called while every series answered")
		return Result{}, errors.New("unexpected stored read")
	}), Listing: listingFunc(func(_ context.Context, symbol string) (string, error) {
		if symbol != "F" {
			t.Errorf("listing read for %q", symbol)
		}
		return "NYSE", nil
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	want := []asked{{"NYSE", ""}, {"NYSE", "pre"}, {"NYSE", "post"}, {"BAY", ""}}
	if len(series) != len(want) {
		t.Fatalf("queried series %v, want %v", series, want)
	}
	for _, w := range want {
		found := 0
		for _, s := range series {
			if s == w {
				found++
			}
		}
		if found != 1 {
			t.Fatalf("queried series %v, want %v once each", series, want)
		}
	}
	if len(out.Bars) != 4 {
		t.Fatalf("bars = %+v, want four session bars", out.Bars)
	}
	for _, tc := range []struct {
		venue, segment string
		at             time.Time
		close          string
	}{
		{"NYSE", "US_PRE", pre, "9"},
		{"NYSE", "US_REGULAR", at("2026-12-10T14:30:00Z"), "10"},
		{"NYSE", "US_POST", post, "8"},
		{"BAY", "US_DAY", day, "7"},
	} {
		bar := barAt(out.Bars, tc.venue, tc.segment, tc.at)
		if bar == nil || bar.Close != tc.close {
			t.Errorf("no %s %s bar at %s close %s: %+v", tc.venue, tc.segment, tc.at, tc.close, out.Bars)
		}
	}
}

// A US 1d read asks only the listing venue, without a session.
func TestFillwireUSDailyAsksListingVenueWithoutSession(t *testing.T) {
	start := at("2026-12-10T00:00:00Z")
	q := Request{Market: "us", Symbol: "F", TF: "1d",
		From: start, Until: start.Add(24 * time.Hour), AsOf: start.Add(24 * time.Hour)}
	var asked []chartapi.Query
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		asked = append(asked, query)
		return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(start, "10")}}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		t.Error("stored source called while the listing venue answered")
		return Result{}, errors.New("unexpected stored read")
	}), Listing: listingFunc(func(context.Context, string) (string, error) { return "NYSE", nil })}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil || len(out.Bars) != 1 {
		t.Fatalf("bars = %+v, err = %v", out.Bars, err)
	}
	if len(asked) != 1 || asked[0].Venue != "NYSE" || asked[0].Session != "" || asked[0].Interval != chartapi.Interval1d {
		t.Fatalf("queries = %+v", asked)
	}
}

// A US regular read replaces only stored US_REGULAR bars; a pre read that
// fails and a post read that comes back empty keep their stored bars.
func TestFillwireUSPreAndPostSessionsMergeIndependently(t *testing.T) {
	regular := at("2026-12-10T15:00:00Z")
	day := at("2026-12-10T02:00:00Z")
	stored := []Bar{
		{Row: Row{At: at("2026-12-10T13:00:00Z"), Venue: "NYSE", Segment: "US_PRE",
			Open: "1", High: "1", Low: "1", Close: "1"}, End: at("2026-12-10T14:00:00Z"), Complete: true},
		{Row: Row{At: at("2026-12-10T14:30:00Z"), Venue: "NYSE", Segment: "US_REGULAR",
			Open: "2", High: "2", Low: "2", Close: "2"}, End: at("2026-12-10T15:30:00Z"), Complete: true},
		{Row: Row{At: at("2026-12-10T22:00:00Z"), Venue: "NYSE", Segment: "US_POST",
			Open: "3", High: "3", Low: "3", Close: "3"}, End: at("2026-12-10T23:00:00Z"), Complete: true},
	}
	q := Request{Market: "us", Symbol: "F", TF: "1h",
		From: at("2026-12-10T00:00:00Z"), Until: at("2026-12-11T00:00:00Z"), AsOf: at("2026-12-11T00:00:00Z")}
	storedReads := 0
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		switch {
		case query.Venue == "NYSE" && query.Session == "":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(regular, "10")}}, nil
		case query.Venue == "NYSE" && query.Session == "pre":
			return chartapi.Response{}, chartapi.ErrUnavailable
		case query.Venue == "NYSE" && query.Session == "post":
			return chartapi.Response{}, nil
		case query.Venue == "BAY" && query.Session == "":
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(day, "7")}}, nil
		}
		t.Errorf("unexpected series %q/%q", query.Venue, query.Session)
		return chartapi.Response{}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		storedReads++
		return Result{Source: Database, Bars: stored}, nil
	}), Listing: listingFunc(func(context.Context, string) (string, error) { return "NYSE", nil })}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if storedReads != 1 {
		t.Fatalf("stored reads = %d, want 1", storedReads)
	}
	var regularCount int
	for _, b := range out.Bars {
		if b.Venue == "NYSE" && b.Segment == "US_REGULAR" {
			regularCount++
			if b.Close != "10" {
				t.Errorf("US_REGULAR bar is not the API's: %+v", b)
			}
		}
	}
	if regularCount != 1 {
		t.Fatalf("US_REGULAR bars = %d, want the API's bar once: %+v", regularCount, out.Bars)
	}
	if barAt(out.Bars, "NYSE", "US_PRE", at("2026-12-10T13:00:00Z")) == nil {
		t.Errorf("stored US_PRE bar lost: %+v", out.Bars)
	}
	if barAt(out.Bars, "NYSE", "US_POST", at("2026-12-10T22:00:00Z")) == nil {
		t.Errorf("stored US_POST bar lost: %+v", out.Bars)
	}
	if barAt(out.Bars, "NYSE", "US_REGULAR", at("2026-12-10T14:30:00Z")) == nil {
		t.Errorf("API US_REGULAR bar missing: %+v", out.Bars)
	}
}

// When one venue's API answer is empty, that venue keeps its stored bars while
// the other venue keeps its API bars.
func TestFillwireEmptyVenueFallsBackToStored(t *testing.T) {
	regular := at("2026-12-10T01:30:00Z") // 10:30 KST
	storedBar := Bar{Row: Row{At: at("2026-12-10T07:00:00Z"), Venue: "NTX", Segment: "NXT_POST",
		Open: "1", High: "1", Low: "1", Close: "1"}, End: at("2026-12-10T08:00:00Z"), Complete: true}
	q := Request{Market: "kr", Symbol: "005930", TF: "1h",
		From: at("2026-12-10T00:00:00Z"), Until: at("2026-12-10T10:00:00Z"), AsOf: at("2026-12-10T10:00:00Z")}
	storedReads := 0
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		if query.Venue == "KRX" {
			return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(regular, "100")}}, nil
		}
		return chartapi.Response{}, nil
	}), Stored: storedFunc(func(_ context.Context, query Request) (Result, error) {
		storedReads++
		return Result{Source: Database, Bars: []Bar{storedBar}}, nil
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if storedReads != 1 {
		t.Fatalf("stored reads = %d, want 1", storedReads)
	}
	if barAt(out.Bars, "KRX", "KRX_REGULAR", at("2026-12-10T01:00:00Z")) == nil {
		t.Errorf("KRX API bar lost in the merge: %+v", out.Bars)
	}
	if barAt(out.Bars, "NTX", "NXT_POST", at("2026-12-10T07:00:00Z")) == nil || !barAt(out.Bars, "NTX", "NXT_POST", at("2026-12-10T07:00:00Z")).Complete {
		t.Errorf("stored NXT_POST bar missing after empty NTX answer: %+v", out.Bars)
	}
}

// Crypto reads ask only venue upbit: the board's Binance chart is served by
// board.binanceBars (binancepublic) and never reaches chartseries.Readers, so
// there is no binance series in this read path.
func TestFillwireCryptoAsksUpbitOnly(t *testing.T) {
	start := at("2026-12-10T00:00:00Z")
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h",
		From: start, Until: start.Add(6 * time.Hour), AsOf: start.Add(6 * time.Hour)}
	var venues []string
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		if query.Session != "" {
			t.Errorf("crypto query sent session %q", query.Session)
		}
		venues = append(venues, query.Venue)
		return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(start, "1")}}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		t.Error("stored source called while upbit answered")
		return Result{}, errors.New("unexpected stored read")
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	for _, v := range venues {
		if v != "upbit" {
			t.Fatalf("crypto read queried venue %q, want upbit only", v)
		}
	}
	if barAt(out.Bars, "upbit", "", start) == nil {
		t.Errorf("no upbit bar: %+v", out.Bars)
	}
}

func TestFillwireFourAndTwelveHourAggregateMinutes(t *testing.T) {
	for _, tc := range []struct {
		tf   string
		span time.Duration
	}{
		{"4h", 4 * time.Hour},
		{"12h", 12 * time.Hour},
	} {
		t.Run(tc.tf, func(t *testing.T) {
			start := at("2026-12-10T00:00:00Z")
			q := Request{Market: "crypto", Symbol: "BTC-ETH", TF: tc.tf,
				From: start, Until: start.Add(tc.span), AsOf: start.Add(tc.span)}
			src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
				if query.Interval != chartapi.Interval1m {
					t.Errorf("%s read used interval %s, want 1m", tc.tf, query.Interval)
				}
				var rows []chartapi.BarStatus
				for m := query.From; m.Before(query.To); m = m.Add(time.Minute) {
					if m.Minute() == 0 {
						rows = append(rows, minuteBar(m, "100"))
					} else {
						rows = append(rows, chartapi.BarStatus{Time: m, Status: chartapi.StatusNoTrade})
					}
				}
				return chartapi.Response{Bars: rows}, nil
			}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
				t.Error("stored source called while upbit answered")
				return Result{}, errors.New("unexpected stored read")
			})}
			out, err := src.ReadChart(context.Background(), q)
			if err != nil {
				t.Fatalf("read: %v", err)
			}
			if len(out.Bars) != 1 {
				t.Fatalf("%s folded into %d bars, want 1: %+v", tc.tf, len(out.Bars), out.Bars)
			}
			bar := out.Bars[0]
			if !bar.At.Equal(start) || !bar.End.Equal(start.Add(tc.span)) || !bar.Complete || bar.Open != "100" || bar.Close != "100" {
				t.Errorf("%s bar = %+v", tc.tf, bar)
			}
		})
	}
}

func TestFillwireTwelveHourCountsProvenEmptyUpbitHour(t *testing.T) {
	start := at("2026-12-10T00:00:00Z")
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "12h",
		From: start, Until: start.Add(12 * time.Hour), AsOf: start.Add(12 * time.Hour)}
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		var rows []chartapi.BarStatus
		for m := query.From; m.Before(query.To); m = m.Add(time.Minute) {
			hour := int(m.Sub(start) / time.Hour)
			if m.Minute() == 0 && hour != 5 {
				rows = append(rows, minuteBar(m, strconv.Itoa(100+hour)))
			} else {
				rows = append(rows, chartapi.BarStatus{Time: m, Status: chartapi.StatusNoTrade})
			}
		}
		return chartapi.Response{Bars: rows}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		t.Error("stored source called while upbit answered")
		return Result{}, errors.New("unexpected stored read")
	})}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil || len(out.Bars) != 1 {
		t.Fatalf("bars = %+v, err = %v", out.Bars, err)
	}
	bar := out.Bars[0]
	if !bar.At.Equal(start) || !bar.End.Equal(start.Add(12*time.Hour)) || !bar.Complete ||
		bar.Open != "100" || bar.High != "111" || bar.Low != "100" || bar.Close != "111" ||
		bar.Volume != "11" || bar.Present != 11 || bar.Expected != 12 {
		t.Fatalf("unexpected 12h bar: %+v", bar)
	}
}

func TestFillwireFifteenMinuteBucketsRequireCompleteEvidence(t *testing.T) {
	start := at("2026-12-10T00:15:00Z")
	src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
		if query.Interval != chartapi.Interval1m {
			t.Fatalf("interval = %s", query.Interval)
		}
		var rows []chartapi.BarStatus
		for i := range 45 {
			if i == 20 {
				continue
			}
			rows = append(rows, chartapi.BarStatus{Time: start.Add(time.Duration(i) * time.Minute),
				Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{Open: "2", High: "4", Low: "1", Close: "3", Volume: "0.5"}})
		}
		rows[0].Bar.Open, rows[7].Bar.High, rows[8].Bar.Low, rows[14].Bar.Close = "3", "6", "0.5", "4"
		return chartapi.Response{Bars: rows}, nil
	})}
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "15m", CompleteOnly: true,
		From: start, Until: start.Add(45 * time.Minute), AsOf: start.Add(44 * time.Minute)}
	result, err := src.ReadChart(context.Background(), q)
	if err != nil || len(result.Bars) != 1 {
		t.Fatalf("bars = %+v, err = %v", result.Bars, err)
	}
	bar := result.Bars[0]
	if !bar.At.Equal(start) || !bar.End.Equal(start.Add(15*time.Minute)) || !bar.Complete || bar.Present != 15 ||
		bar.Open != "3" || bar.High != "6" || bar.Low != "0.5" || bar.Close != "4" || bar.Volume != "7.5" {
		t.Fatalf("unexpected 15m bar: %+v", bar)
	}
}

func TestFillwireCompleteOnlyFillsMissingSlotFromStore(t *testing.T) {
	start := at("2026-12-10T00:00:00Z")
	middle, end := start.Add(15*time.Minute), start.Add(30*time.Minute)
	api := apiFunc(func(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
		var rows []chartapi.BarStatus
		for i := range 29 {
			rows = append(rows, chartapi.BarStatus{Time: start.Add(time.Duration(i) * time.Minute),
				Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{Open: "2", High: "4", Low: "1", Close: "3", Volume: "1"}})
		}
		return chartapi.Response{Bars: rows}, nil
	})
	stored := Bar{Row: Row{At: middle, Venue: "upbit", Open: "12", High: "14", Low: "11", Close: "13", Volume: "15"}, End: end, Complete: true}
	overlap := stored
	overlap.At, overlap.End = start, middle
	for _, tc := range []struct {
		name   string
		stored Result
		err    error
		want   int
	}{
		{"complete stored slot", Result{Source: Database, Bars: []Bar{overlap, stored}}, nil, 2},
		{"no stored slot", Result{}, nil, 1},
		{"store failure", Result{}, errors.New("store unavailable"), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := Readers{API: api, Stored: storedFunc(func(context.Context, Request) (Result, error) {
				return tc.stored, tc.err
			})}
			q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "15m", From: start, Until: end, AsOf: end, CompleteOnly: true}
			result, err := src.ReadChart(context.Background(), q)
			if err != nil || len(result.Bars) != tc.want || result.Bars[0].Open != "2" || !result.Bars[0].Complete {
				t.Fatalf("complete-only bars = %+v, err = %v", result.Bars, err)
			}
			if tc.want == 2 && result.Bars[1] != stored {
				t.Fatalf("second slot = %+v, want stored candle %+v", result.Bars[1], stored)
			}
			q.CompleteOnly = false
			result, err = src.ReadChart(context.Background(), q)
			if err != nil || len(result.Bars) != 2 || result.Bars[1].Complete || result.Bars[1].Open != "2" {
				t.Fatalf("ordinary bars = %+v, err = %v", result.Bars, err)
			}
		})
	}
}
