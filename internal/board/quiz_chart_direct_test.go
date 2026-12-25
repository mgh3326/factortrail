package board

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// quizDirectSource is a synthetic chart API for direct 1h and 4h bars. Every
// asked bar is confirmed unless open names it: an open bar, answered as
// incomplete with values that are not its prices.
type quizDirectSource struct {
	mu      sync.Mutex
	queries []chartapi.Query
	open    map[time.Time]bool
}

func (f *quizDirectSource) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.queries = append(f.queries, q)
	step := map[chartapi.Interval]time.Duration{chartapi.Interval1h: time.Hour, chartapi.Interval4h: 4 * time.Hour}[q.Interval]
	if step == 0 {
		return chartapi.Response{}, chartapi.ErrInvalid
	}
	out := chartapi.Response{Fill: chartapi.FillOK, WriteMode: "dry"}
	for at := q.From; at.Before(q.To); at = at.Add(step) {
		bs := chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
			Bar: &chartapi.Bar{Open: "100", High: "110", Low: "90", Close: "101", Volume: "1"}}
		if f.open[at] {
			bs.Status = chartapi.StatusIncomplete
			bs.Bar = &chartapi.Bar{Open: "0.70701", High: "0.70702", Low: "0.70703", Close: "0.70704", Volume: "0.70705"}
		}
		out.Bars = append(out.Bars, bs)
	}
	return out, nil
}

type minuteSource func(context.Context, chartapi.Query) (chartapi.Response, error)

func (f minuteSource) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	return f(ctx, q)
}

// directOfMinutes answers a direct 1h or 4h query of a fake as the fold of its
// minutes, which is how the exchange's candle relates to them.
func directOfMinutes(ctx context.Context, q chartapi.Query, minutes chartapi.Source) (chartapi.Response, error) {
	step := time.Hour
	if q.Interval == chartapi.Interval4h {
		step = 4 * time.Hour
	}
	// A BTC market has no direct bars, so Window folds it from the minutes.
	folded := chartapi.Series{Market: q.Market, Venue: q.Venue, Symbol: "BTC-ETH"}
	var out chartapi.Response
	for at := q.From.UTC(); at.Before(q.To); at = at.Add(step) {
		read, err := chartapi.Window(ctx, minutes, folded, step, at, at.Add(step))
		if err != nil {
			return chartapi.Response{}, err
		}
		bs := chartapi.BarStatus{Time: at, Status: chartapi.StatusIncomplete}
		switch a := read[at]; a.Outcome {
		case chartapi.NoTrade:
			bs.Status = chartapi.StatusNoTrade
		case chartapi.Confirmed:
			bs.Status = chartapi.StatusConfirmed
			bs.Bar = &chartapi.Bar{Open: a.Bar.Open, High: a.Bar.High, Low: a.Bar.Low, Close: a.Bar.Close, Volume: a.Bar.Volume}
		}
		out.Bars = append(out.Bars, bs)
	}
	return out, nil
}

func quizOn(symbol, tf string) predictions.QuizDetail {
	d := quizAllKinds()
	d.Question.Symbol, d.Question.TF = symbol, tf
	return d
}

func quizBinance(tf string) predictions.QuizDetail { return quizOn("BINANCE:BTCUSDT", tf) }

// A Binance or Upbit 1h, 4h or 12h page reads its base history in one request
// of direct bars, for the stored read and the filling one alike, and never asks
// for 1m.
func TestQuizPageReadsCryptoHourBarsInOneDirectRequest(t *testing.T) {
	for _, market := range []struct{ symbol, venue, series string }{
		{"BINANCE:BTCUSDT", "binance", "BTCUSDT"}, {"UPBIT:BTCKRW", "upbit", "KRW-BTC"},
	} {
		for _, tc := range []struct {
			tf       string
			interval chartapi.Interval
			history  time.Duration
			slots    int
		}{
			{"1h", chartapi.Interval1h, 520 * time.Hour, 520},
			{"4h", chartapi.Interval4h, 520 * 4 * time.Hour, 520},
			{"12h", chartapi.Interval4h, 187 * 12 * time.Hour, 187},
		} {
			for _, fill := range []bool{false, true} {
				name := market.venue + " " + tc.tf + " stored"
				if fill {
					name = market.venue + " " + tc.tf + " fill"
				}
				t.Run(name, func(t *testing.T) {
					src := &quizDirectSource{}
					reply := (server{quizBars: src}).quizChartFor(context.Background(), quizOn(market.symbol, tc.tf).View(), quizUntil, fill)
					want := []chartapi.Query{{Market: "crypto", Venue: market.venue, Symbol: market.series, Interval: tc.interval,
						From: quizCutoff.Add(-tc.history), To: quizCutoff}}
					if !slices.Equal(src.queries, want) {
						t.Fatalf("requests = %+v, want %+v", src.queries, want)
					}
					if reply.Chart == nil || len(reply.Chart.Bars) != tc.slots || reply.Missing || reply.Wait || reply.Gained {
						t.Fatalf("reply = %+v", reply)
					}
					for _, bar := range reply.Chart.Bars {
						if bar.S != "ok" {
							t.Fatalf("bar = %+v", bar)
						}
					}
				})
			}
		}
	}
}

// The stored read of a series without direct bars still asks for stored bars
// only.
func TestQuizStoredReadKeepsFillNoneForMinuteBars(t *testing.T) {
	src := &quizBarSource{}
	(server{quizBars: src}).quizChartFor(context.Background(), quizBinance("15m").View(), quizUntil, false)
	if len(src.queries) == 0 {
		t.Fatal("no request")
	}
	for _, q := range src.queries {
		if q.Interval != chartapi.Interval1m || !q.NoFill {
			t.Fatalf("request = %+v, want a stored 1m read", q)
		}
	}
}

// An incomplete bar that came with values is an empty slot on the page.
func TestQuizPageNeverDrawsAnOpenDirectBar(t *testing.T) {
	for _, tf := range []string{"1h", "4h", "12h"} {
		t.Run(tf, func(t *testing.T) {
			step := quizSourceStep(predictions.QuizTimeframes[tf])
			src := &quizDirectSource{open: map[time.Time]bool{quizCutoff.Add(-step): true}}
			reply := (server{quizBars: src}).quizChartFor(context.Background(), quizBinance(tf).View(), quizUntil, true)
			if reply.Chart == nil {
				t.Fatalf("reply = %+v", reply)
			}
			last := reply.Chart.Bars[len(reply.Chart.Bars)-1]
			if last.S != "unknown" || last.O+last.H+last.L+last.C != "" || reply.MissingBars != 1 {
				t.Fatalf("last bar = %+v, missing = %d", last, reply.MissingBars)
			}
			body, err := json.Marshal(reply)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(body), "0.707") {
				t.Fatal("the values of an open bar reached the page")
			}
		})
	}
}

// A 400 for a direct request is not asked again in any form, and the bars it
// was for are unread.
func TestQuizPageShowsARefusedDirectReadAsUnread(t *testing.T) {
	for _, tf := range []string{"1h", "4h"} {
		t.Run(tf, func(t *testing.T) {
			var mu sync.Mutex
			var asked []string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				asked = append(asked, r.URL.Query().Get("interval")+" fill="+r.URL.Query().Get("fill"))
				w.WriteHeader(http.StatusBadRequest)
			}))
			t.Cleanup(srv.Close)
			client, err := chartapi.New(srv.URL, strings.Repeat("t", chartapi.MinTokenLength))
			if err != nil {
				t.Fatal(err)
			}
			want := []string{tf + " fill="}
			for _, fill := range []bool{false, true} {
				asked = nil
				reply := (server{quizBars: client}).quizChartFor(context.Background(), quizBinance(tf).View(), quizUntil, fill)
				if !slices.Equal(asked, want) {
					t.Fatalf("requests = %q, want %q", asked, want)
				}
				if reply.Chart != nil || !reply.Missing || reply.MissingBars != 520 ||
					!slices.Equal(reply.Notes, []string{"저장 봉을 읽지 못해 차트가 없습니다. 잠시 뒤 다시 열어 주세요."}) {
					t.Fatalf("reply = %+v", reply)
				}
			}

			step := predictions.QuizTimeframes[tf]
			series := chartapi.Series{Market: "crypto", Venue: "binance", Symbol: "BTCUSDT"}
			slots, _ := readQuizSlots(context.Background(), client, series, step, quizCutoff.Add(-10*step), quizCutoff)
			if len(slots) != 10 {
				t.Fatalf("slots = %d", len(slots))
			}
			for _, slot := range slots {
				if slot.S != "unread" {
					t.Fatalf("slot = %+v, want unread", slot)
				}
			}
		})
	}
}
