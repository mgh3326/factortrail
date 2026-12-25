package board

import (
	"context"
	"math/rand"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// countFakeoutBars records the bars the per-bar fakeout test reads from now on,
// and runs after on each.
func countFakeoutBars(t *testing.T, after func()) *[]time.Time {
	t.Helper()
	var tested []time.Time
	saved := fakeoutBarTested
	fakeoutBarTested = func(at time.Time) {
		tested = append(tested, at)
		if after != nil {
			after()
		}
	}
	t.Cleanup(func() { fakeoutBarTested = saved })
	return &tested
}

// walkFixture is one chart the walk and the full list are compared on.
type walkFixture struct {
	name, market, tf string
	cutoff           time.Time
	rows             []chartseries.Bar
}

func layerRows(venue, tf string, step time.Duration, seed int64) []chartseries.Bar {
	return newLayerSource(seed, step, quizCutoff).rows(layerFirstSlot(venue, tf), quizCutoff, venue == "upbit")
}

// wideLast makes the newest bar reach far past every price both ways and close
// where it opened, so it takes structures back above and below.
func wideLast(rows []chartseries.Bar) []chartseries.Bar {
	last := &rows[len(rows)-1]
	open, _ := strconv.Atoi(last.Open)
	last.High, last.Low, last.Close = strconv.Itoa(open+2000), strconv.Itoa(open-2000), last.Open
	return rows
}

// stillLast makes the n newest bars single prices, which take nothing back: a
// wick past a level and a close back over it need a range.
func stillLast(rows []chartseries.Bar, n int) []chartseries.Bar {
	for i := len(rows) - n; i < len(rows); i++ {
		rows[i].High, rows[i].Low, rows[i].Close = rows[i].Open, rows[i].Open, rows[i].Open
	}
	return rows
}

// flatRows are identical bars, which take nothing back.
func flatRows() []chartseries.Bar {
	rows := layerRows("upbit", "1h", time.Hour, 11)
	for i := range rows {
		rows[i].Open, rows[i].High, rows[i].Low, rows[i].Close = "105", "106", "104", "105"
	}
	return rows
}

// dayRows are KRX days, newest the one before quizCutoff's.
func dayRows(seed int64) []chartseries.Bar {
	r := rand.New(rand.NewSource(seed))
	var rows []chartseries.Bar
	price := 10000
	for day := quizCutoff.Truncate(24*time.Hour).AddDate(0, 0, -400); day.Before(quizCutoff.Truncate(24 * time.Hour)); day = day.AddDate(0, 0, 1) {
		if wd := day.Weekday(); wd == time.Saturday || wd == time.Sunday {
			continue
		}
		o := price
		c := o + r.Intn(201) - 100
		high, low := max(o, c)+r.Intn(60), min(o, c)-r.Intn(60)
		price = c
		rows = append(rows, chartseries.Bar{
			Row: chartseries.Row{At: day, Venue: "KRX", Segment: "KRX_REGULAR", Open: strconv.Itoa(o),
				High: strconv.Itoa(high), Low: strconv.Itoa(low), Close: strconv.Itoa(c), Volume: "10"},
			End: day.Add(390 * time.Minute), Complete: true, EndsSeries: true,
		})
	}
	return rows
}

func TestNewestFakeoutsAreTheLastBarOfTheFullList(t *testing.T) {
	both, none, older := 0, 0, 0
	for _, f := range []walkFixture{
		// The newest 300 bars: the full list of a whole 15m window takes seconds.
		{"upbit 15m", "upbit", "15m", quizCutoff, layerRows("upbit", "15m", 15*time.Minute, 11)[1040:]},
		{"upbit 1h still", "upbit", "1h", quizCutoff, stillLast(layerRows("upbit", "1h", time.Hour, 11), 4)},
		{"upbit 1h", "upbit", "1h", quizCutoff, layerRows("upbit", "1h", time.Hour, 11)},
		{"upbit 1h other", "upbit", "1h", quizCutoff, layerRows("upbit", "1h", time.Hour, 3)},
		{"upbit 1h both", "upbit", "1h", quizCutoff, wideLast(layerRows("upbit", "1h", time.Hour, 11))},
		{"upbit 1h flat", "upbit", "1h", quizCutoff, flatRows()},
		{"binance 1h", "binance", "1h", quizCutoff, layerRows("binance", "1h", time.Hour, 11)},
		{"kr 1d", "kr", "1d", quizCutoff, dayRows(7)},
	} {
		t.Run(f.name, func(t *testing.T) {
			_, d, in := drawnAnnotations(f.market, "BTCKRW", f.tf, f.cutoff, f.rows)
			if d == nil {
				t.Fatal("fixture: nothing drawn")
			}
			full := detectFakeouts(d, in, 0)
			var want []fakeoutCandidate
			if len(full) > 0 {
				i := slices.IndexFunc(full, func(c fakeoutCandidate) bool { return c.At.Equal(full[len(full)-1].At) })
				want = full[i:]
			}
			got := newestFakeouts(context.Background(), d, in)
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("walk:%s\nfull list's last bar:%s", describeCandidates(got), describeCandidates(want))
			}
			if len(want) == 0 {
				none++
				return
			}
			if !want[0].At.Equal(in.bars[len(in.bars)-1].At) {
				older++
			}
			first := annotationFalseBreakouts(got)[0]
			if !reflect.DeepEqual(first, annotationFalseBreakouts(full)[0]) {
				t.Errorf("first row %+v", first)
			}
			if want[0].Direction != want[len(want)-1].Direction {
				both++
			}
		})
	}
	if both == 0 || none == 0 || older == 0 {
		t.Errorf("fixtures: %d with both directions, %d with no candidate, %d whose newest is not the last bar", both, none, older)
	}
}

func TestQuizLayersTestNoBarOlderThanTheNewestCandidate(t *testing.T) {
	src := newLayerSource(11, time.Hour, quizCutoff)
	for i := 1; i <= 4; i++ { // the four newest bars take nothing back
		at := quizCutoff.Add(-time.Duration(i) * time.Hour)
		o := src.candles[at].o
		src.candles[at] = layerCandle{o, o, o, o}
	}
	_, d, in := drawnAnnotations("upbit", "BTCKRW", "1h", quizCutoff, src.rows(layerFirstSlot("upbit", "1h"), quizCutoff, true))
	full := detectFakeouts(d, in, 0)
	newest := full[len(full)-1].At
	var want []time.Time
	for i := len(in.bars) - 1; i >= 0 && !in.bars[i].At.Before(newest); i-- {
		want = append(want, in.bars[i].At)
	}
	if len(want) < 5 || len(want) > 20 || len(in.bars) < 300 {
		t.Fatalf("fixture: the candidate is %d bars back of %d", len(want), len(in.bars))
	}
	tested := countFakeoutBars(t, nil)
	reply := layerReply(t, layerGet(t, quizAllKinds(), src, ""))
	if reply.Reason != "" || len(reply.Layers.Confirm) != 1 {
		t.Fatalf("layers = %+v", reply)
	}
	if !slices.Equal(*tested, want) {
		t.Errorf("tested %d bars %v, want %d %v", len(*tested), *tested, len(want), want)
	}
}

func TestNewestFakeoutsStopOnACancelledContext(t *testing.T) {
	_, d, in := drawnAnnotations("upbit", "BTCKRW", "1h", quizCutoff, layerRows("upbit", "1h", time.Hour, 11))
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	tested := countFakeoutBars(t, nil)
	if got := newestFakeouts(cancelled, d, in); got != nil || len(*tested) != 0 {
		t.Errorf("cancelled before the walk: %d bars tested, %s", len(*tested), describeCandidates(got))
	}
	// The route hands the walk the request's context.
	src := newLayerSource(11, time.Hour, quizCutoff)
	reply := (server{quizBars: src}).quizLayersFor(cancelled, "UPBIT:BTCKRW", "1h", quizCutoff, quizUntil)
	if len(reply.Layers.OB) == 0 || len(reply.Layers.Confirm) != 0 || len(*tested) != 0 {
		t.Errorf("route: %d bars tested, %+v", len(*tested), reply)
	}

	// Cancelled during the walk of a chart with no candidate, no further bar is tested.
	_, d, in = drawnAnnotations("upbit", "BTCKRW", "1h", quizCutoff, flatRows())
	during, stop := context.WithCancel(context.Background())
	defer stop()
	tested = countFakeoutBars(t, stop)
	newestFakeouts(during, d, in)
	if len(*tested) != 1 {
		t.Errorf("cancelled on the first bar: %d bars tested", len(*tested))
	}
}

func TestReadQuizAnswersEndsOnAStepItDoesNotRead(t *testing.T) {
	series := chartapi.Series{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC"}
	for step, slots := range map[time.Duration]int{5 * time.Minute: 12, 0: 0} {
		if chartapi.MaxSpan(series, step) != 0 {
			t.Fatalf("fixture: %s is read", step)
		}
		src := &layerSource{step: time.Hour}
		answers, read := readQuizAnswers(context.Background(), src, series, step, quizCutoff.Add(-time.Hour), quizCutoff, nil)
		if len(answers) != slots || !read.failed || read.unsupported || len(src.queries) != 0 {
			t.Errorf("%s: %d answers, %+v, %d reads", step, len(answers), read, len(src.queries))
		}
		for open, answer := range answers {
			if answer.Err == nil {
				t.Errorf("%s: slot %s has no error", step, open)
			}
		}
	}
}
