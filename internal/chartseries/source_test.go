package chartseries

import (
	"context"
	"errors"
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

func TestFillwirePreferredWithBoundedWindows(t *testing.T) {
	start := at("2026-12-10T01:00:00Z")
	q := Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h", From: start, Until: start.Add(48 * time.Hour), AsOf: start.Add(26*time.Hour + 30*time.Second)}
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
