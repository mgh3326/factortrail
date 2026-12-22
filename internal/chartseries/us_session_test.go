package chartseries

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// A US intraday request with Session asks the chart API for that one series
// and keeps only bars of that segment.
func TestFillwireUSSessionAsksOnlyChosenSeries(t *testing.T) {
	pre := at("2026-12-10T13:00:00Z")
	regular := at("2026-12-10T15:00:00Z")
	post := at("2026-12-10T22:00:00Z")
	day := at("2026-12-10T02:00:00Z")
	q := Request{Market: "us", Symbol: "F", TF: "1h",
		From: at("2026-12-10T00:00:00Z"), Until: at("2026-12-11T00:00:00Z"), AsOf: at("2026-12-11T00:00:00Z")}
	for _, tc := range []struct {
		session        string
		venue, apiSess string
		segment        string
		keep, drop     time.Time
	}{
		{"US_REGULAR", "NYSE", "", "US_REGULAR", at("2026-12-10T14:30:00Z"), pre},
		{"US_PRE", "NYSE", "pre", "US_PRE", pre, regular},
		{"US_POST", "NYSE", "post", "US_POST", post, pre},
		{"US_DAY", "BAY", "", "US_DAY", day, regular},
	} {
		t.Run(tc.session, func(t *testing.T) {
			var asked []chartapi.Query
			q := q
			q.Session = tc.session
			src := Readers{API: apiFunc(func(_ context.Context, query chartapi.Query) (chartapi.Response, error) {
				asked = append(asked, query)
				return chartapi.Response{Bars: []chartapi.BarStatus{
					minuteBar(pre, "9"), minuteBar(regular, "10"), minuteBar(post, "8"), minuteBar(day, "7"),
				}}, nil
			}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
				t.Error("stored source called while the chosen series answered")
				return Result{}, errors.New("unexpected stored read")
			}), Listing: listingFunc(func(context.Context, string) (string, error) { return "NYSE", nil })}
			out, err := src.ReadChart(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			if len(asked) == 0 {
				t.Fatal("no chart API query")
			}
			for _, query := range asked {
				if query.Venue != tc.venue || query.Session != tc.apiSess {
					t.Errorf("queried %s/%s, want only %s/%s", query.Venue, query.Session, tc.venue, tc.apiSess)
				}
			}
			if len(out.Bars) != 1 || out.Bars[0].Segment != tc.segment || !out.Bars[0].At.Equal(tc.keep) {
				t.Fatalf("bars = %+v, want only %s at %s", out.Bars, tc.segment, tc.keep)
			}
			if out.Bars[0].At.Equal(tc.drop) {
				t.Fatalf("kept a bar outside %s", tc.session)
			}
		})
	}
}

// A session read that falls back to stored bars still returns only its
// segment.
func TestFillwireUSSessionStoredFallbackKeepsOnlySegment(t *testing.T) {
	q := Request{Market: "us", Symbol: "F", TF: "1h", Session: "US_PRE",
		From: at("2026-12-10T00:00:00Z"), Until: at("2026-12-11T00:00:00Z"), AsOf: at("2026-12-11T00:00:00Z")}
	stored := []Bar{
		{Row: Row{At: at("2026-12-10T13:00:00Z"), Venue: "NYSE", Segment: "US_PRE", Open: "1", High: "1", Low: "1", Close: "1"}},
		{Row: Row{At: at("2026-12-10T15:00:00Z"), Venue: "NYSE", Segment: "US_REGULAR", Open: "2", High: "2", Low: "2", Close: "2"}},
		{Row: Row{At: at("2026-12-10T02:00:00Z"), Venue: "TOSS_INTEGRATED", Segment: "US_DAY", Open: "3", High: "3", Low: "3", Close: "3"}},
	}
	src := Readers{API: apiFunc(func(context.Context, chartapi.Query) (chartapi.Response, error) {
		return chartapi.Response{}, chartapi.ErrUnsupported
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		return Result{Source: Database, Bars: stored}, nil
	}), Listing: listingFunc(func(context.Context, string) (string, error) { return "NYSE", nil })}
	out, err := src.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Bars) != 1 || out.Bars[0].Segment != "US_PRE" || out.Bars[0].Close != "1" {
		t.Fatalf("bars = %+v, want only the stored US_PRE bar", out.Bars)
	}
}

// A served US day code replaces stored KIS_DAY as a whole; an empty API answer
// falls back to stored KIS_DAY only, never TOSS_INTEGRATED.
func TestFillwireUSDayReplacesOrFallsBackToKisDay(t *testing.T) {
	q := Request{Market: "us", Symbol: "F", TF: "1h", Session: "US_DAY",
		From: at("2026-12-10T00:00:00Z"), Until: at("2026-12-11T00:00:00Z"), AsOf: at("2026-12-11T00:00:00Z")}
	stored := []Bar{
		{Row: Row{At: at("2026-12-10T02:00:00Z"), Venue: "KIS_DAY", Segment: "US_DAY", Open: "4", High: "4", Low: "4", Close: "4"}},
		{Row: Row{At: at("2026-12-10T02:00:00Z"), Venue: "TOSS_INTEGRATED", Segment: "US_DAY", Open: "5", High: "5", Low: "5", Close: "5"}},
	}
	served := Readers{API: apiFunc(func(context.Context, chartapi.Query) (chartapi.Response, error) {
		return chartapi.Response{Bars: []chartapi.BarStatus{minuteBar(at("2026-12-10T02:00:00Z"), "7")}}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		return Result{Source: Database, Bars: stored}, nil
	}), Listing: listingFunc(func(context.Context, string) (string, error) { return "NYSE", nil })}
	out, err := served.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Bars) != 1 || out.Bars[0].Venue != "BAY" || out.Bars[0].Close != "7" {
		t.Fatalf("served day bars = %+v, want only the chart API BAY bar", out.Bars)
	}
	fallback := Readers{API: apiFunc(func(context.Context, chartapi.Query) (chartapi.Response, error) {
		return chartapi.Response{}, nil
	}), Stored: storedFunc(func(context.Context, Request) (Result, error) {
		return Result{Source: Database, Bars: stored}, nil
	}), Listing: listingFunc(func(context.Context, string) (string, error) { return "NYSE", nil })}
	out, err = fallback.ReadChart(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Bars) != 1 || out.Bars[0].Venue != "KIS_DAY" || out.Bars[0].Close != "4" {
		t.Fatalf("fallback day bars = %+v, want only the stored KIS_DAY bar", out.Bars)
	}
}
