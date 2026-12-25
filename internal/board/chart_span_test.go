package board

import (
	"context"
	"net/http"
	"reflect"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// spanAPI is a chart API with a confirmed bar for every slot asked for, at the
// step of its interval, and it keeps every query it is asked.
type spanAPI struct {
	mu      sync.Mutex
	queries []chartapi.Query
}

func (f *spanAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	step := map[chartapi.Interval]time.Duration{
		chartapi.Interval1m: time.Minute, chartapi.Interval1h: time.Hour, chartapi.Interval4h: 4 * time.Hour,
	}[q.Interval]
	if step == 0 {
		return chartapi.Response{}, chartapi.ErrInvalid
	}
	out := chartapi.Response{Fill: chartapi.FillOK, WriteMode: "dry"}
	for at := q.From.UTC().Truncate(step); at.Before(q.To); at = at.Add(step) {
		price := 100 + int(at.Unix()/60*7%23)
		bar := chartapi.Bar{Open: strconv.Itoa(price), High: strconv.Itoa(price + 2),
			Low: strconv.Itoa(price - 2), Close: strconv.Itoa(price + 1), Volume: "1"}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed, Bar: &bar})
	}
	return out, nil
}

func (f *spanAPI) intervals() []chartapi.Interval {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []chartapi.Interval
	for _, q := range f.queries {
		out = append(out, q.Interval)
	}
	return out
}

// requestLog keeps every chart read that reaches the chart source under it.
type requestLog struct {
	src  chartseries.Source
	mu   sync.Mutex
	reqs []chartseries.Request
}

func (l *requestLog) ReadChart(ctx context.Context, q chartseries.Request) (chartseries.Result, error) {
	l.mu.Lock()
	l.reqs = append(l.reqs, q)
	l.mu.Unlock()
	return l.src.ReadChart(ctx, q)
}

func (l *requestLog) requests() []chartseries.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]chartseries.Request(nil), l.reqs...)
}

// spanRequest is a read of tf over [from, until) as the chart reads it: the
// chart API is asked as of now, which is after the span.
func spanRequest(market, symbol, tf string, from, until time.Time) chartseries.Request {
	return chartseries.Request{Market: market, Symbol: symbol, TF: tf, From: from, Until: until,
		AsOf: until.Add(48 * time.Hour)}
}

// A live Upbit 4h symbol chart never asks for one-minute bars: no piece of its
// read ends inside a 4h slot whose bar the piece then reads from its minutes.
func TestUpbitFourHourChartAsksNoMinuteBars(t *testing.T) {
	now := time.Date(2026, 5, 20, 12, 30, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	api := &spanAPI{}
	h, err := New(&fixture{}, WithChart(chartseries.Readers{API: api, Listing: madeListing{}}))
	if err != nil {
		t.Fatal(err)
	}
	request(t, withOperator(h, "op@example.com"), http.MethodGet, chartDataLink("upbit", "KRW-BTC", "4h"), false, http.StatusOK)
	intervals := api.intervals()
	if len(intervals) == 0 {
		t.Fatal("the chart asked the chart API for nothing")
	}
	for _, interval := range intervals {
		if interval == chartapi.Interval1m {
			t.Fatalf("intervals = %v, want no 1m request", intervals)
		}
	}
}

// The end of every piece of a long 4h or 12h read but the last is a multiple of
// 4h in UTC, so no piece cuts a 4h slot short.
func TestLongSpanPiecesEndOnAFourHourBoundary(t *testing.T) {
	from := time.Date(2026, 1, 3, 5, 30, 0, 0, time.UTC)
	until := time.Date(2026, 5, 20, 12, 30, 0, 0, time.UTC)
	for _, tf := range []string{"4h", "12h"} {
		t.Run(tf, func(t *testing.T) {
			log := &requestLog{src: chartseries.Readers{API: &spanAPI{}, Listing: madeListing{}}}
			if _, err := (server{chart: log}).readChartSpan(context.Background(), spanRequest("crypto", "KRW-BTC", tf, from, until)); err != nil {
				t.Fatal(err)
			}
			pieces := log.requests()
			if len(pieces) < 2 {
				t.Fatalf("pieces = %d, want a split read", len(pieces))
			}
			for _, p := range pieces[:len(pieces)-1] {
				if end := p.Until.UTC(); !end.Equal(end.Truncate(4 * time.Hour)) {
					t.Fatalf("piece %s-%s ends off the 4h grid", p.From, p.Until)
				}
			}
		})
	}
}

// A split read joins the same bars as one read of the whole span: none missing,
// none twice, including the bar that straddles each piece's start.
func TestLongSpanJoinsTheBarsOfOneRead(t *testing.T) {
	from := time.Date(2026, 1, 3, 5, 30, 0, 0, time.UTC)
	until := time.Date(2026, 5, 20, 12, 30, 0, 0, time.UTC)
	for _, tf := range []string{"4h", "12h"} {
		t.Run(tf, func(t *testing.T) {
			s := server{chart: chartseries.Readers{API: &spanAPI{}, Listing: madeListing{}}}
			q := spanRequest("crypto", "KRW-BTC", tf, from, until)
			joined, err := s.readChartSpan(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			whole, err := s.chart.ReadChart(context.Background(), q)
			if err != nil {
				t.Fatal(err)
			}
			if len(whole.Bars) == 0 {
				t.Fatal("the unsplit read has no bars")
			}
			seen := map[time.Time]bool{}
			for _, b := range joined.Bars {
				if seen[b.At] {
					t.Fatalf("bar %s is in the joined read twice", b.At)
				}
				seen[b.At] = true
			}
			if !reflect.DeepEqual(joined.Bars, whole.Bars) {
				t.Fatalf("joined read has %d bars, the unsplit read %d; they differ", len(joined.Bars), len(whole.Bars))
			}
		})
	}
}
