package chartapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

var (
	binanceBTC = Series{Market: "crypto", Venue: "binance", Symbol: "BTCUSDT"}
	upbitBTC   = Series{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC"}
	grid4h     = time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
)

// directSource answers every direct bar of a request with one status, and
// counts the requests. Bars without an entry in statuses are confirmed.
type directSource struct {
	statuses map[time.Time]BarStatus
	queries  []Query
	err      error
}

func (f *directSource) Bars(_ context.Context, q Query) (Response, error) {
	f.queries = append(f.queries, q)
	if f.err != nil {
		return Response{}, f.err
	}
	step := map[Interval]time.Duration{Interval1m: time.Minute, Interval1h: time.Hour, Interval4h: 4 * time.Hour, Interval1d: 24 * time.Hour}[q.Interval]
	var out Response
	for t := q.From; t.Before(q.To); t = t.Add(step) {
		bs, ok := f.statuses[t]
		if !ok {
			bs = confirmed(t, "1", "2", "0.5", "1.5", "1")
		}
		out.Bars = append(out.Bars, bs)
	}
	return out, nil
}

// asked lists the requests as "interval from to".
func asked(queries []Query) []string {
	var out []string
	for _, q := range queries {
		out = append(out, fmt.Sprintf("%s %s %s", q.Interval, q.From.Format("01-02T15:04"), q.To.Format("01-02T15:04")))
	}
	return out
}

// The table of hk 10401 choice 1 and hk 10410 choice 1: only the 1h and 4h bars
// of crypto/binance and of Upbit's KRW markets are read as the API's own bars,
// up to 1000 a request. Every other read is as before.
func TestWindowAsksDirectBarsForCryptoHoursOnly(t *testing.T) {
	for _, tc := range []struct {
		series   Series
		step     time.Duration
		interval Interval
		span     time.Duration
	}{
		{binanceBTC, time.Hour, Interval1h, 1000 * time.Hour},
		{binanceBTC, 4 * time.Hour, Interval4h, 4000 * time.Hour},
		{binanceBTC, 15 * time.Minute, Interval1m, 24 * time.Hour},
		{binanceBTC, 24 * time.Hour, Interval1d, 1000 * 24 * time.Hour},
		{upbitBTC, 15 * time.Minute, Interval1m, 24 * time.Hour},
		{upbitBTC, time.Hour, Interval1h, 1000 * time.Hour},
		{upbitBTC, 4 * time.Hour, Interval4h, 4000 * time.Hour},
		{upbitBTC, 24 * time.Hour, Interval1d, 1000 * 24 * time.Hour},
		// The API refuses direct bars of Upbit's other quote markets.
		{minuteSeries, time.Hour, Interval1m, 24 * time.Hour},
		{minuteSeries, 4 * time.Hour, Interval1m, 24 * time.Hour},
		{Series{Market: "us", Venue: "binance", Symbol: "X"}, time.Hour, Interval1m, 24 * time.Hour},
	} {
		name := tc.series.Market + "/" + tc.series.Venue + " " + tc.series.Symbol + " " + tc.step.String()
		t.Run(name, func(t *testing.T) {
			if got := MaxSpan(tc.series, tc.step); got != tc.span {
				t.Fatalf("MaxSpan = %v, want %v", got, tc.span)
			}
			src := &directSource{}
			if _, err := Window(context.Background(), src, tc.series, tc.step, grid4h, grid4h.Add(tc.span)); err != nil {
				t.Fatal(err)
			}
			if len(src.queries) != 1 || src.queries[0].Interval != tc.interval || src.queries[0].NoFill {
				t.Fatalf("requests = %+v, want one %s", src.queries, tc.interval)
			}
			if _, err := Window(context.Background(), src, tc.series, tc.step, grid4h, grid4h.Add(tc.span+tc.step)); !errors.Is(err, ErrInvalid) || len(src.queries) != 1 {
				t.Fatalf("one bar past the span: err = %v, requests = %d", err, len(src.queries))
			}
		})
	}
	// 12h is not a bar length this package reads; its callers fold 4h bars.
	if got := MaxSpan(binanceBTC, 12*time.Hour); got != 0 {
		t.Errorf("12h MaxSpan = %v, want 0", got)
	}
}

// The inputs agree by construction: each hand-written direct bar below is the
// open, extremes, close and volume sum of the minutes written for its bucket
// (the other minutes of a bucket had no trade), with the volume padded to eight
// decimals as the exchange sends it. So the fold of those minutes (a series
// without direct bars) and the direct read of the same bars must give the same
// answers, text for text.
func TestDirectBarsEqualTheFoldOfTheSameMinutes(t *testing.T) {
	for _, step := range []time.Duration{time.Hour, 4 * time.Hour} {
		t.Run(step.String(), func(t *testing.T) {
			open := func(i int) time.Time { return grid4h.Add(time.Duration(i) * step) }
			minutes := map[time.Time]BarStatus{}
			for at := open(0); at.Before(open(6)); at = at.Add(time.Minute) {
				minutes[at] = status(at, StatusNoTrade)
			}
			minute := func(bucket, n int, o, h, l, c, v string) {
				at := open(bucket).Add(time.Duration(n) * time.Minute)
				minutes[at] = confirmed(at, o, h, l, c, v)
			}
			// 0: two traded minutes.
			minute(0, 3, "100.50000000", "101.00000000", "99.00000000", "100.75000000", "0.10000000")
			minute(0, 40, "100.75000000", "103.00000000", "100.00000000", "102.25000000", "0.20000000")
			// 1: a whole-number volume.
			minute(1, 0, "7", "8", "6", "7.5", "2")
			// 2: every minute without a trade.
			// 3: a minute not collected.
			gap := open(3).Add(10 * time.Minute)
			minutes[gap] = status(gap, StatusNotCollected)
			minute(3, 0, "5", "5", "5", "5", "1")
			// 4: still open, its last minute forming.
			last := open(5).Add(-time.Minute)
			minutes[last] = BarStatus{Time: last, Status: StatusForming, Bar: &Bar{Open: "9", High: "9", Low: "9", Close: "9", Volume: "1"}}
			minute(4, 0, "9", "9", "9", "9", "1")
			// 5: one minute with no volume, so the bar has none.
			minute(5, 1, "3", "4", "2", "3", "")

			direct := &directSource{statuses: map[time.Time]BarStatus{
				open(0): confirmed(open(0), "100.50000000", "103.00000000", "99.00000000", "102.25000000", "0.30000000"),
				open(1): confirmed(open(1), "7", "8", "6", "7.5", "2.00000000"),
				open(2): status(open(2), StatusNoTrade),
				open(3): {Time: open(3), Status: StatusIncomplete, Bar: &Bar{Open: "5", High: "5", Low: "5", Close: "5", Volume: "1"}},
				open(4): {Time: open(4), Status: StatusForming, Bar: &Bar{Open: "9", High: "9", Low: "9", Close: "9", Volume: "2"}},
				open(5): confirmed(open(5), "3", "4", "2", "3", ""),
			}}
			folded, err := Window(context.Background(), &fakeSource{statuses: minutes}, minuteSeries, step, open(0), open(6))
			if err != nil {
				t.Fatal(err)
			}
			got, err := Window(context.Background(), direct, binanceBTC, step, open(0), open(6))
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, folded) {
				for i := range 6 {
					t.Errorf("bucket %d: direct %+v, fold %+v", i, got[open(i)], folded[open(i)])
				}
			}
			if a := got[open(0)]; a.Outcome != Confirmed || a.Bar.Volume != "0.3" || a.Bar.Open != "100.50000000" {
				t.Errorf("bucket 0 = %+v, want prices as sent and volume 0.3", a)
			}
			if len(got) != 6 || len(direct.queries) != 1 {
				t.Errorf("answers = %d, requests = %d", len(got), len(direct.queries))
			}
		})
	}
}

// One row per status of choice 4. Only a confirmed bar with values has prices;
// values sent with any other status, an unknown word included, are not prices.
func TestDirectBarStatusRows(t *testing.T) {
	values := &Bar{Open: "10", High: "11", Low: "9", Close: "10.5", Volume: "3.00"}
	for _, tc := range []struct {
		name   string
		status Status
		bar    *Bar
		absent bool
		want   Outcome
	}{
		{name: "confirmed with a bar", status: StatusConfirmed, bar: values, want: Confirmed},
		{name: "confirmed without a bar", status: StatusConfirmed, want: Incomplete},
		{name: "no_trade", status: StatusNoTrade, want: NoTrade},
		{name: "incomplete open bar with values", status: StatusIncomplete, bar: values, want: Incomplete},
		{name: "incomplete without values", status: StatusIncomplete, want: Incomplete},
		{name: "forming with values", status: StatusForming, bar: values, want: Incomplete},
		{name: "not_collected", status: StatusNotCollected, want: Incomplete},
		{name: "absent", absent: true, want: Incomplete},
		{name: "unknown word with values", status: "mystery", bar: values, want: Incomplete},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &fakeSource{statuses: map[time.Time]BarStatus{}}
			if !tc.absent {
				src.statuses[grid4h] = BarStatus{Time: grid4h, Status: tc.status, Bar: tc.bar}
			}
			got, err := Window(context.Background(), src, binanceBTC, 4*time.Hour, grid4h, grid4h.Add(4*time.Hour))
			if err != nil {
				t.Fatal(err)
			}
			want := Answer{Open: grid4h, Outcome: tc.want}
			if tc.want == Confirmed {
				want.Bar = Bucket{OpenAt: grid4h, CloseAt: grid4h.Add(4 * time.Hour), Open: "10", High: "11", Low: "9", Close: "10.5", Volume: "3"}
			}
			if got[grid4h] != want {
				t.Fatalf("answer = %+v, want %+v", got[grid4h], want)
			}
		})
	}
}

// The client passes incomplete through with its values, and the read of it
// gives no price.
func TestClientDecodesIncomplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"bars":[{"time":"2026-03-01T00:00:00Z","status":"incomplete","open":"10","high":"11","low":"9","close":"10","volume":"1"}]}`))
	}))
	t.Cleanup(srv.Close)
	client, err := New(srv.URL, strings.Repeat("t", MinTokenLength))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Bars(context.Background(), Query{Market: "crypto", Venue: "binance", Symbol: "BTCUSDT", Interval: Interval4h, From: grid4h, To: grid4h.Add(4 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Bars) != 1 || resp.Bars[0].Status != StatusIncomplete || resp.Bars[0].Bar == nil || resp.Bars[0].Bar.Close != "10" {
		t.Fatalf("bars = %+v", resp.Bars)
	}
	got, err := Window(context.Background(), client, binanceBTC, 4*time.Hour, grid4h, grid4h.Add(4*time.Hour))
	if err != nil || got[grid4h].Outcome != Incomplete || got[grid4h].Bar != (Bucket{}) {
		t.Fatalf("answer = %+v, err = %v", got[grid4h], err)
	}
}

// A walk of direct bars asks for the bars it still needs plus 20, never more
// than one request holds.
func TestWalkBoundsDirectRequestsByTheCount(t *testing.T) {
	cutoff := time.Date(2026, 3, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		step  time.Duration
		count int
		// The bar counts of the requests, newest first.
		want []int
	}{
		{"one bar", time.Hour, 1, []int{21}},
		{"fifty 1h", time.Hour, 50, []int{70}},
		{"fifty 4h", 4 * time.Hour, 50, []int{70}},
		{"the tool's largest count", 4 * time.Hour, 500, []int{520}},
		{"past one request", time.Hour, 1200, []int{1000, 220}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src := &directSource{}
			bars, unknown, err := Walk(context.Background(), src, binanceBTC, tc.step, cutoff, tc.count)
			if err != nil || len(bars) != tc.count || unknown != 0 {
				t.Fatalf("bars = %d, unknown = %d, err = %v", len(bars), unknown, err)
			}
			var got []int
			for _, q := range src.queries {
				got = append(got, int(q.To.Sub(q.From)/tc.step))
			}
			if !slices.Equal(got, tc.want) || src.queries[0].To != cutoff {
				t.Fatalf("requests = %v (%v), want bar counts %v", got, asked(src.queries), tc.want)
			}
		})
	}

	// Ten of the first window's bars are missing, so the next request is for
	// those ten and the margin.
	t.Run("after gaps", func(t *testing.T) {
		src := &directSource{statuses: map[time.Time]BarStatus{}}
		for i := 1; i <= 30; i++ {
			at := cutoff.Add(-time.Duration(i) * time.Hour)
			src.statuses[at] = status(at, StatusIncomplete)
		}
		bars, unknown, err := Walk(context.Background(), src, binanceBTC, time.Hour, cutoff, 50)
		if err != nil || len(bars) != 50 || unknown != 30 {
			t.Fatalf("bars = %d, unknown = %d, err = %v", len(bars), unknown, err)
		}
		var got []int
		for _, q := range src.queries {
			got = append(got, int(q.To.Sub(q.From)/time.Hour))
		}
		if !slices.Equal(got, []int{70, 30}) {
			t.Fatalf("requests = %v, want [70 30]", got)
		}
	})

	// A folded walk still asks a day of minutes, whatever the count.
	t.Run("folded", func(t *testing.T) {
		src := &directSource{statuses: map[time.Time]BarStatus{}}
		if _, _, err := Walk(context.Background(), src, minuteSeries, 4*time.Hour, cutoff, 1); err != nil {
			t.Fatal(err)
		}
		if len(src.queries) != 1 || src.queries[0].Interval != Interval1m || src.queries[0].To.Sub(src.queries[0].From) != 24*time.Hour {
			t.Fatalf("requests = %v", asked(src.queries))
		}
	})
}

// Scoring reads through Opens, which stays on 1m and 1d bars for every series.
func TestOpensStaysOnMinutesForDirectSeries(t *testing.T) {
	for _, series := range []Series{binanceBTC, upbitBTC} {
		for _, step := range []time.Duration{15 * time.Minute, time.Hour, 4 * time.Hour} {
			src := &directSource{}
			Opens(context.Background(), src, series, step, []time.Time{grid4h, grid4h.Add(step)})
			if len(src.queries) != 1 || src.queries[0].Interval != Interval1m || src.queries[0].To.Sub(src.queries[0].From) != 2*step {
				t.Errorf("%s %v: requests = %v", series.Venue, step, asked(src.queries))
			}
		}
	}
}

// A refused direct read is not asked again, as 1m bars or otherwise.
func TestRefusedDirectReadIsNotRetried(t *testing.T) {
	src := &directSource{err: ErrInvalid}
	if _, err := Window(context.Background(), src, binanceBTC, time.Hour, grid4h, grid4h.Add(time.Hour)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Window err = %v", err)
	}
	if _, _, err := Walk(context.Background(), src, binanceBTC, time.Hour, grid4h.Add(time.Hour), 5); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Walk err = %v", err)
	}
	if len(src.queries) != 2 || src.queries[0].Interval != Interval1h || src.queries[1].Interval != Interval1h {
		t.Fatalf("requests = %v, want one 1h each", asked(src.queries))
	}
}

// The API answers a failed kline fetch with 200, the fill state and bars with
// no values. Window has no other way to tell its caller, so those direct bars
// are an error and not missing bars. A series folded from 1m is as before.
func TestWindowFailsADirectReadWhoseFillFailed(t *testing.T) {
	for _, step := range []time.Duration{time.Hour, 4 * time.Hour} {
		for _, state := range []FillState{FillTimeout, FillRateLimited, FillBusy, FillErrorState, FillUnavailable, FillOK, FillNone, FillPartial} {
			t.Run(step.String()+" "+string(state), func(t *testing.T) {
				gap := map[time.Time]BarStatus{grid4h: status(grid4h, StatusIncomplete)}
				got, err := Window(context.Background(), &fakeSource{statuses: gap, fill: state}, binanceBTC, step, grid4h, grid4h.Add(step))
				var fillErr *FillError
				if FillFailed(state) {
					if !errors.As(err, &fillErr) || fillErr.State != state || got != nil {
						t.Fatalf("got %v, err = %v, want a FillError", got, err)
					}
				} else if err != nil || got[grid4h].Outcome != Incomplete {
					t.Fatalf("got %v, err = %v, want an incomplete bar", got, err)
				}

				// Bars that did arrive stand whatever the state says.
				whole := map[time.Time]BarStatus{grid4h: confirmed(grid4h, "1", "1", "1", "1", "1")}
				got, err = Window(context.Background(), &fakeSource{statuses: whole, fill: state}, binanceBTC, step, grid4h, grid4h.Add(step))
				if err != nil || got[grid4h].Outcome != Confirmed {
					t.Fatalf("complete read: got %v, err = %v", got, err)
				}
				// The page reads the state itself.
				if _, report, err := WindowFill(context.Background(), &fakeSource{statuses: gap, fill: state}, binanceBTC, step, grid4h, grid4h.Add(step)); err != nil || report.State != state {
					t.Fatalf("WindowFill: report = %+v, err = %v", report, err)
				}
				if _, err := Window(context.Background(), &fakeSource{fill: state}, minuteSeries, step, grid4h, grid4h.Add(step)); err != nil {
					t.Fatalf("folded read: err = %v", err)
				}
			})
		}
	}
}
