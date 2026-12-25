package board

import (
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// layerCandle is one slot's prices.
type layerCandle struct{ o, h, l, c int }

// layerSource is a chart API over one walk of step bars: a 1m bar holds its
// slot's prices, so the fold of a slot's minutes is the slot's candle.
type layerSource struct {
	step    time.Duration
	candles map[time.Time]layerCandle
	status  map[time.Time]chartapi.Status // by slot open
	fail    func(chartapi.Query) error
	fill    chartapi.FillState
	// past is how many slots after the asked range the source sends anyway.
	past      int
	pastShift int // added to the prices of those slots

	mu      sync.Mutex
	queries []chartapi.Query
}

// newLayerSource walks step bars from 1500 slots before cutoff to 100 after.
func newLayerSource(seed int64, step time.Duration, cutoff time.Time) *layerSource {
	r := rand.New(rand.NewSource(seed))
	f := &layerSource{step: step, candles: map[time.Time]layerCandle{}, status: map[time.Time]chartapi.Status{}}
	price := 10000
	for i := -1500; i < 100; i++ {
		o := price
		c := o + r.Intn(201) - 100
		f.candles[cutoff.Add(time.Duration(i)*step)] = layerCandle{o, max(o, c) + r.Intn(60), min(o, c) - r.Intn(60), c}
		price = c
	}
	return f
}

func (f *layerSource) volume() string { return strconv.Itoa(int(f.step / time.Minute)) }

func (f *layerSource) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.mu.Unlock()
	if f.fail != nil {
		if err := f.fail(q); err != nil {
			return chartapi.Response{}, err
		}
	}
	each, volume := f.step, f.volume()
	if q.Interval == chartapi.Interval1m {
		each, volume = time.Minute, "1"
	}
	out := chartapi.Response{Fill: f.fill}
	for at := q.From.UTC(); at.Before(q.To.Add(time.Duration(f.past) * f.step)); at = at.Add(each) {
		slot, shift := at.Truncate(f.step), 0
		if !at.Before(q.To) {
			shift = f.pastShift
		}
		if status, ok := f.status[slot]; ok {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: status})
			continue
		}
		c, ok := f.candles[slot]
		if !ok {
			continue
		}
		text := func(v int) string { return strconv.Itoa(v + shift) }
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
			Bar: &chartapi.Bar{Open: text(c.o), High: text(c.h), Low: text(c.l), Close: text(c.c), Volume: volume}})
	}
	return out, nil
}

// rows are the bars of [from, until) as one unsplit read gives them: a
// trade-free slot is skipped and the bar after it says so, and one of any other
// status is skipped.
func (f *layerSource) rows(from, until time.Time, flagged bool) []chartseries.Bar {
	var out []chartseries.Bar
	noTrade, unknown := false, false
	for at := from; at.Before(until); at = at.Add(f.step) {
		status, odd := f.status[at]
		c, ok := f.candles[at]
		switch {
		case odd && status == chartapi.StatusNoTrade:
			noTrade = true
		case odd || !ok:
			unknown = true
		default:
			out = append(out, chartseries.Bar{
				Row: chartseries.Row{At: at, Open: strconv.Itoa(c.o), High: strconv.Itoa(c.h), Low: strconv.Itoa(c.l),
					Close: strconv.Itoa(c.c), Volume: f.volume()},
				End: at.Add(f.step), Complete: true, NoTradeGap: flagged && len(out) > 0 && noTrade && !unknown,
			})
			noTrade, unknown = false, false
		}
	}
	return out
}

// The window and margin of a question whose cutoff is quizCutoff
// (2026-05-20T12:00Z), written out apart from the code that computes them.
func layerFirstSlot(venue, tf string) time.Time {
	at := func(month time.Month, day, hour int) time.Time {
		return time.Date(2026, month, day, hour, 0, 0, 0, time.UTC)
	}
	switch venue + " " + tf {
	case "upbit 15m", "upbit 1h": // 14 KST days from 05-07, and 2h
		return at(5, 6, 13)
	case "upbit 4h": // 40 KST days from 04-11 is 04-10T15:00Z, less 4h, on the grid
		return at(4, 10, 12)
	case "upbit 1d": // 180 KST days from 2025-11-22, less 14 days, on the grid
		return time.Date(2025, 11, 8, 0, 0, 0, 0, time.UTC)
	case "binance 15m", "binance 1h": // the newest 1344 and 336 bars
		return at(5, 6, 12)
	}
	panic("no window for " + venue + " " + tf)
}

func layerQuestion(symbol, tf string) predictions.QuizDetail {
	d := quizAllKinds()
	d.Question.Symbol, d.Question.TF = symbol, tf
	return d
}

// layerGet answers GET /quiz/9/layers for the state the question is in.
func layerGet(t *testing.T, detail predictions.QuizDetail, src chartapi.Source, extra string) string {
	t.Helper()
	drawn := "0"
	if detail.RevealedAt != nil {
		drawn = "1"
	}
	w := quizGet(t, detail, src, "/quiz/9/layers?revealed="+drawn+extra, &quizOperator)
	if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-store" ||
		!strings.HasPrefix(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("layers = %d %v %s", w.Code, w.Header(), w.Body.String())
	}
	return w.Body.String()
}

func layerReply(t *testing.T, body string) quizLayersReply {
	t.Helper()
	var reply quizLayersReply
	if err := json.Unmarshal([]byte(body), &reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

// layersOfRows is the body the route sends for an upbit question whose bars are rows.
func layersOfRows(t *testing.T, tf string, rows []chartseries.Bar) string {
	t.Helper()
	body, err := json.Marshal(quizLayersReply{Layers: quizLayersOf(ChartAnnotations("upbit", "BTCKRW", tf, quizCutoff, rows), rows)})
	if err != nil {
		t.Fatal(err)
	}
	return string(body) + "\n"
}

func layerNoLayers(reason string) string {
	return `{"layers":{"structure":[],"neckline":[],"ob":[],"confirm":[]},"reason":"` + reason + `"}` + "\n"
}

func TestQuizLayersAreTheSameInBothStates(t *testing.T) {
	src := newLayerSource(11, time.Hour, quizCutoff)
	blind := quizAllKinds()
	body := layerGet(t, blind, src, "")
	reply := layerReply(t, body)
	if reply.Reason != "" || len(reply.Layers.Structure) == 0 || len(reply.Layers.Neckline) == 0 ||
		len(reply.Layers.OB) == 0 || len(reply.Layers.Confirm) == 0 {
		t.Fatalf("layers = %s", body)
	}
	asked := slices.Clone(src.queries)
	if open := layerGet(t, revealed(quizAllKinds()), src, ""); open != body {
		t.Errorf("revealed = %s, unrevealed = %s", open, body)
	}
	src.queries = nil
	extra := "&cutoff=2026-05-01T00:00:00Z&tf=15m&limit=1&fill=1&symbol=UPBIT:ETHKRW"
	if got := layerGet(t, blind, src, extra); got != body || !slices.Equal(src.queries, asked) {
		t.Errorf("parameters changed the answer: %s %+v", got, src.queries)
	}

	src.queries = nil
	for path, detail := range map[string]predictions.QuizDetail{
		"/quiz/9/layers?revealed=1": blind,
		"/quiz/9/layers":            blind,
		"/quiz/9/layers?revealed=0": revealed(quizAllKinds()),
	} {
		if w := quizGet(t, detail, src, path, &quizOperator); w.Code != http.StatusConflict || strings.Contains(w.Body.String(), "layers") {
			t.Errorf("GET %s = %d %s", path, w.Code, w.Body.String())
		}
	}
	for path, want := range map[string]int{"/quiz/10/layers?revealed=0": http.StatusNotFound, "/quiz/x/layers?revealed=0": http.StatusNotFound} {
		if w := quizGet(t, blind, src, path, &quizOperator); w.Code != want {
			t.Errorf("GET %s = %d, want %d", path, w.Code, want)
		}
	}
	if w := quizGet(t, blind, src, "/quiz/9/layers?revealed=0", nil); w.Code != http.StatusForbidden {
		t.Errorf("no identity = %d", w.Code)
	}
	if len(src.queries) != 0 {
		t.Errorf("a refused request read bars: %+v", src.queries)
	}
}

func TestQuizLayersReadTheBoardsWindowOfStoredBars(t *testing.T) {
	for _, c := range []struct {
		venue, symbol, tf string
		interval          chartapi.Interval
		cutoff            time.Time
	}{
		{"upbit", "UPBIT:BTCKRW", "15m", chartapi.Interval1m, quizCutoff},
		{"upbit", "UPBIT:BTCKRW", "1h", chartapi.Interval1h, quizCutoff},
		{"upbit", "UPBIT:BTCKRW", "4h", chartapi.Interval4h, quizCutoff},
		{"upbit", "UPBIT:BTCKRW", "1d", chartapi.Interval1d, quizCutoff.Truncate(24 * time.Hour)},
		{"binance", "BINANCE:BTCUSDT", "15m", chartapi.Interval1m, quizCutoff},
		{"binance", "BINANCE:BTCUSDT", "1h", chartapi.Interval1h, quizCutoff},
	} {
		t.Run(c.venue+" "+c.tf, func(t *testing.T) {
			src := &layerSource{step: time.Hour} // holds no bar
			if got := layerGet(t, layerQuestion(c.symbol, c.tf), src, "&fill=1"); got != layerNoLayers("no_bars") {
				t.Errorf("layers = %s", got)
			}
			slices.SortFunc(src.queries, func(a, b chartapi.Query) int { return a.From.Compare(b.From) })
			at := layerFirstSlot(c.venue, c.tf)
			for _, q := range src.queries {
				// A direct bar is never stored, so no read of it asks for stored bars only.
				if !q.From.Equal(at) || q.Interval != c.interval || q.NoFill != !q.Interval.Direct() || q.Venue != c.venue {
					t.Fatalf("query %+v, want from %s", q, at)
				}
				at = q.To
			}
			if !at.Equal(c.cutoff) {
				t.Errorf("read to %s, want %s", at, c.cutoff)
			}
		})
	}
}

// The four lists hold what ChartAnnotations draws on the same bars, picked here
// apart from the route's own picking.
func TestQuizLayersHoldTheChartsPrices(t *testing.T) {
	for _, c := range []struct {
		venue, symbol string
		seed          int64
		direction     string // of the newest false breakout
	}{
		{"upbit", "UPBIT:BTCKRW", 11, "bear"},
		{"upbit", "UPBIT:BTCKRW", 3, "bull"},
		{"binance", "BINANCE:BTCUSDT", 11, ""},
	} {
		t.Run(c.venue+" "+strconv.FormatInt(c.seed, 10), func(t *testing.T) {
			src := newLayerSource(c.seed, time.Hour, quizCutoff)
			rows := src.rows(layerFirstSlot(c.venue, "1h"), quizCutoff, c.venue == "upbit")
			found := ChartAnnotations(c.venue, "BTCKRW", "1h", quizCutoff, rows)
			got := layerReply(t, layerGet(t, layerQuestion(c.symbol, "1h"), src, "")).Layers

			var structure []quizLevelLayer
			seen := map[string]int{}
			var passed int // pivots the chart draws and the layer leaves out
			for _, p := range found.Pivots {
				if p.Scale == "major" && !p.ClosedBeyond && seen[p.Kind] < 2 {
					label := map[string]string{"high": "고점", "low": "저점"}[p.Kind]
					if seen[p.Kind] == 0 {
						label = "직전 " + label
					}
					seen[p.Kind]++
					structure = append(structure, quizLevelLayer{label, p.Price, p.BarTime.UTC.Unix()})
					continue
				}
				passed++
			}
			if !slices.Equal(got.Structure, structure) || len(structure) == 0 || passed == 0 {
				t.Errorf("structure = %+v, chart %+v", got.Structure, structure)
			}

			var necked []AnnotationPattern
			var rejected int
			for _, p := range found.Patterns {
				switch {
				case p.Neckline != "" && p.Rejected == "":
					necked = append(necked, p)
				case p.Neckline != "":
					rejected++
				}
			}
			slices.SortStableFunc(necked, func(a, b AnnotationPattern) int { return b.FormedAt.UTC.Compare(a.FormedAt.UTC) })
			if len(necked) <= 2 || rejected == 0 || len(got.Neckline) != 2 {
				t.Fatalf("fixture: %d necklines, %d rejected, layer %+v", len(necked), rejected, got.Neckline)
			}
			for i, l := range got.Neckline {
				// The formed-at bar is the one whose close formed the pattern.
				if l.Label != "넥라인" || l.Price != necked[i].Neckline || l.T != necked[i].FormedAt.UTC.Add(-time.Hour).Unix() {
					t.Errorf("neckline %d = %+v, chart %+v", i, l, necked[i])
				}
			}

			var blocks []quizBlockLayer
			var ended, live int
			for _, ob := range found.OrderBlocks {
				if ob.EndBarTime != nil {
					ended++
					continue
				}
				if live++; live <= 3 {
					blocks = append(blocks, quizBlockLayer{"오더 블록", ob.Side, ob.Top, ob.Bottom, ob.BarTime.UTC.Unix()})
				}
			}
			if !slices.Equal(got.OB, blocks) || len(blocks) == 0 || ended == 0 {
				t.Errorf("ob = %+v, chart %+v", got.OB, blocks)
			}

			newest := found.FalseBreakouts[0]
			i := slices.IndexFunc(rows, func(b chartseries.Bar) bool { return b.At.Equal(newest.BarTime.UTC) })
			price := rows[i].High
			if newest.Direction == "bear" {
				price = rows[i].Low
			}
			if c.direction != "" && newest.Direction != c.direction {
				t.Fatalf("fixture: newest false breakout is %s", newest.Direction)
			}
			if len(found.FalseBreakouts) < 2 || !slices.Equal(got.Confirm, []quizConfirmLayer{{"확인선", price}}) {
				t.Errorf("confirm = %+v, want %s", got.Confirm, price)
			}
		})
	}
}

// The chart lists patterns by their anchors, so the last formed need not come
// first there.
func TestQuizLayersTakeTheNecklinesFormedLast(t *testing.T) {
	open := func(n int) time.Time { return quizCutoff.Add(-time.Duration(n) * time.Hour) }
	var bars []chartseries.Bar
	for n := 10; n > 0; n-- {
		bars = append(bars, chartseries.Bar{Row: chartseries.Row{At: open(n)}, End: open(n - 1)})
	}
	formed := func(price string, at time.Time) AnnotationPattern {
		return AnnotationPattern{Neckline: price, FormedAt: annotationTime(at)}
	}
	got := quizLayersOf(Annotations{Patterns: []AnnotationPattern{
		formed("1", open(6)), formed("2", quizCutoff), formed("3", open(2)),
	}}, bars).Neckline
	// The one the last bar's close formed is named by that bar, not the cutoff.
	want := []quizLevelLayer{{"넥라인", "2", open(1).Unix()}, {"넥라인", "3", open(3).Unix()}}
	if !slices.Equal(got, want) {
		t.Errorf("neckline = %+v, want %+v", got, want)
	}
}

// seamSource is an up flag (the chart_annotations tool fixture) with a bar that
// tests its boundary after the breakout, placed so that the slot without a
// trade, inside the flag, ends one day's read and the next bar starts another.
func seamSource() (src *layerSource, listed, hole time.Time) {
	const step = 15 * time.Minute
	seam := quizCutoff.Add(-24 * time.Hour)
	listed, hole = seam.Add(-30*step), seam.Add(-step)
	shape := [][3]int{} // high, low, close
	for range 21 {
		shape = append(shape, [3]int{101, 99, 100})
	}
	for c := 105; c <= 130; c += 5 {
		shape = append(shape, [3]int{c + 1, c - 1, c})
	}
	shape = append(shape, [3]int{129, 123, 127}, [3]int{127, 121, 125}, [3]int{134, 123, 132}, [3]int{134, 122, 133},
		[3]int{162, 131, 160}, [3]int{161, 159, 160}, [3]int{161, 130, 132})
	src = &layerSource{step: step, candles: map[time.Time]layerCandle{}, status: map[time.Time]chartapi.Status{}}
	for i, at := 0, listed; at.Before(quizCutoff); i, at = i+1, at.Add(step) {
		bar := [3]int{161, 159, 160}
		if i < len(shape) {
			bar = shape[i]
		}
		src.candles[at] = layerCandle{bar[2], bar[0], bar[1], bar[2]}
	}
	// Nothing is stored before the listing.
	for at := layerFirstSlot("upbit", "15m"); at.Before(listed); at = at.Add(step) {
		src.status[at] = chartapi.StatusNotCollected
	}
	return src, listed, hole
}

func TestQuizLayersProveATradeFreeSlotAcrossTwoReads(t *testing.T) {
	src, listed, hole := seamSource()
	src.status[hole] = chartapi.StatusNoTrade
	rows := src.rows(listed, quizCutoff, true)
	got := layerGet(t, layerQuestion("UPBIT:BTCKRW", "15m"), src, "")
	if want := layersOfRows(t, "15m", rows); got != want {
		t.Errorf("layers = %s, one read %s", got, want)
	}
	seam := hole.Add(15 * time.Minute)
	if !slices.ContainsFunc(src.queries, func(q chartapi.Query) bool { return q.To.Equal(seam) }) ||
		!slices.ContainsFunc(src.queries, func(q chartapi.Query) bool { return q.From.Equal(seam) }) {
		t.Fatalf("fixture: the slot is not at the end of a read: %+v", src.queries)
	}
	for i := range rows {
		rows[i].NoTradeGap = false
	}
	if confirm := layerReply(t, got).Layers.Confirm; layersOfRows(t, "15m", rows) == got ||
		!slices.Equal(confirm, []quizConfirmLayer{{"확인선", "159"}}) {
		t.Errorf("fixture: the proof decides nothing: confirm %+v", confirm)
	}
}

func TestQuizLayersMarkOnlyProvenUpbitGaps(t *testing.T) {
	quiet, unstored := chartapi.StatusNoTrade, chartapi.StatusNotCollected
	for _, c := range []struct {
		name, venue, tf string
		step            time.Duration
		margin          bool              // the next bar is the window's first, so the slots are the margin's
		status          []chartapi.Status // of the slots before the next bar, newest first
		want            bool
	}{
		{"upbit no trade", "upbit", "1h", time.Hour, false, []chartapi.Status{quiet, quiet}, true},
		{"upbit no trade and not stored", "upbit", "15m", 15 * time.Minute, true, []chartapi.Status{quiet, unstored}, false},
		{"upbit not stored and no trade", "upbit", "15m", 15 * time.Minute, true, []chartapi.Status{unstored, quiet}, false},
		{"upbit no trade in the margin", "upbit", "15m", 15 * time.Minute, true, []chartapi.Status{quiet, quiet}, true},
		{"binance", "binance", "1h", time.Hour, false, []chartapi.Status{quiet}, false},
		{"upbit days", "upbit", "1d", 24 * time.Hour, false, []chartapi.Status{quiet}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cutoff := quizCutoff.Truncate(c.step)
			src := newLayerSource(1, c.step, cutoff)
			next := cutoff.Add(-10 * c.step)
			if c.margin {
				_, next = quizLayerRange(c.venue, c.tf, c.step, cutoff)
			}
			for i, status := range c.status {
				src.status[next.Add(-time.Duration(i+1)*c.step)] = status
			}
			symbol := map[string]string{"upbit": "KRW-BTC", "binance": "BTCUSDT"}[c.venue]
			bars, reason := readQuizLayerBars(context.Background(), src,
				chartapi.Series{Market: "crypto", Venue: c.venue, Symbol: symbol}, c.tf, c.step, cutoff)
			i := slices.IndexFunc(bars, func(b chartseries.Bar) bool { return b.At.Equal(next) })
			if reason != "" || i < 1 || bars[i].NoTradeGap != c.want {
				t.Fatalf("reason %q, bar %d of %d, want gap proven = %v", reason, i, len(bars), c.want)
			}
		})
	}
}

func TestQuizLayersReasons(t *testing.T) {
	first, window := layerFirstSlot("upbit", "1h"), time.Date(2026, 5, 6, 15, 0, 0, 0, time.UTC)
	before := func(n int) time.Time { return quizCutoff.Add(-time.Duration(n) * time.Hour) }
	source := func(status chartapi.Status, at ...time.Time) *layerSource {
		src := newLayerSource(11, time.Hour, quizCutoff)
		for _, open := range at {
			src.status[open] = status
		}
		return src
	}
	listing := before(100)
	var beforeListing []time.Time
	for at := first; at.Before(listing); at = at.Add(time.Hour) {
		beforeListing = append(beforeListing, at)
	}
	failing := func(err error) *layerSource {
		src := source("")
		src.fail = func(chartapi.Query) error { return err }
		return src
	}
	without := func(src *layerSource, from time.Time) string {
		return layersOfRows(t, "1h", src.rows(from, quizCutoff, true))
	}
	margin := source(chartapi.StatusNotCollected, first)
	quiet := source(chartapi.StatusNoTrade, before(30))
	listed := source(chartapi.StatusNotCollected, beforeListing...)
	for _, c := range []struct {
		name string
		src  *layerSource
		want string
	}{
		{"a bar of the margin is not stored", margin, without(margin, first)},
		{"a trade-free slot", quiet, without(quiet, first)},
		{"a new listing", listed, without(listed, listing)},
		{"the window's first bar", source(chartapi.StatusNotCollected, window), layerNoLayers("missing_bars")},
		{"a bar inside the window", source(chartapi.StatusNotCollected, before(50)), layerNoLayers("missing_bars")},
		{"the newest bar, forming", source(chartapi.StatusForming, before(1)), layerNoLayers("missing_bars")},
		{"a failed read", failing(chartapi.ErrUnavailable), layerNoLayers("unread")},
		{"a series the API does not serve", failing(chartapi.ErrUnsupported), layerNoLayers("unsupported")},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := layerGet(t, quizAllKinds(), c.src, ""); got != c.want {
				t.Errorf("layers = %s, want %s", got, c.want)
			}
		})
	}
	// The margin and the new listing still give layers.
	for _, src := range []*layerSource{margin, listed} {
		if reply := layerReply(t, layerGet(t, quizAllKinds(), src, "")); reply.Reason != "" || len(reply.Layers.Confirm) != 1 {
			t.Errorf("layers = %+v", reply)
		}
	}

	// A day's read that fails leaves the others' bars; before them it is no new listing.
	old := newLayerSource(11, 15*time.Minute, quizCutoff)
	old.fail = func(q chartapi.Query) error {
		if q.From.Equal(layerFirstSlot("upbit", "15m")) {
			return chartapi.ErrUnavailable
		}
		return nil
	}
	if got := layerGet(t, layerQuestion("UPBIT:BTCKRW", "15m"), old, ""); got != layerNoLayers("unread") {
		t.Errorf("the oldest read fails: %s", got)
	}

	for _, symbol := range []string{"UPBIT:BTCKRW", "NASDAQ:AAPL", "UPBIT:ETHBTC"} {
		tf := "1h"
		if symbol == "UPBIT:BTCKRW" {
			tf = "12h"
		}
		src := newLayerSource(11, time.Hour, quizCutoff)
		if got := layerGet(t, layerQuestion(symbol, tf), src, ""); got != layerNoLayers("unsupported") || len(src.queries) != 0 {
			t.Errorf("%s %s: %s after %d reads", symbol, tf, got, len(src.queries))
		}
	}
	if got := layerGet(t, quizAllKinds(), nil, ""); got != layerNoLayers("unsupported") {
		t.Errorf("no source: %s", got)
	}
}

func TestQuizLayersHoldNothingAfterTheCutoffOrFromTheAnswers(t *testing.T) {
	source := func() *layerSource { return newLayerSource(11, time.Hour, quizCutoff) }
	want := layerGet(t, quizAllKinds(), source(), "")

	later, moved := source(), source()
	later.past, moved.past, moved.pastShift = 48, 48, 50000
	gone := source()
	for at := range gone.candles {
		if !at.Before(quizCutoff) {
			delete(gone.candles, at)
		}
	}
	for name, src := range map[string]*layerSource{"sent": later, "changed": moved, "absent": gone} {
		if got := layerGet(t, quizAllKinds(), src, ""); got != want {
			t.Errorf("bars after the cutoff %s: %s", name, got)
		}
		for _, q := range src.queries {
			if q.To.After(quizCutoff) {
				t.Errorf("read past the cutoff: %+v", q)
			}
		}
	}

	var raw struct {
		Layers map[string][]map[string]any `json:"layers"`
	}
	if err := json.Unmarshal([]byte(want), &raw); err != nil {
		t.Fatal(err)
	}
	times := 0
	for name, list := range raw.Layers {
		for _, item := range list {
			if at, ok := item["t"].(float64); ok {
				times++
				if int64(at) >= quizCutoff.Unix() {
					t.Errorf("%s names a bar at or after the cutoff: %v", name, item)
				}
			}
		}
	}
	confirm := raw.Layers["confirm"]
	if times == 0 || len(confirm) != 1 || len(confirm[0]) != 2 || confirm[0]["label"] == nil || confirm[0]["price"] == nil {
		t.Errorf("%d times, confirm %v", times, confirm)
	}

	other := quizAllKinds()
	other.Question.Prompt, other.Question.Author = "다른 본문 "+quizAt(3), "other"
	other.Question.OutcomeUntil = other.Question.OutcomeUntil.Add(72 * time.Hour)
	for i := range other.Items {
		item := &other.Items[i]
		item.AnswerKey = json.RawMessage(`{"entry":"9999","stop":"9000","anchors":[{"bar_open_at":"` + quizAt(900) + `"}]}`)
		item.Evidence = json.RawMessage(`{"anchors":[{"bar_open_at":"` + quizAt(800) + `","price":"1"}]}`)
		item.FirstHit, item.Explanation, item.Question, item.Hints = nil, "다른 설명", "다른 질문", []string{"다른 힌트"}
		item.Focus = &predictions.QuizFocus{From: quizCutoff.Add(-900 * time.Hour), Until: quizCutoff, ReferencePrices: []string{"1"}}
	}
	other.Answers = []predictions.QuizAnswerRow{{ID: 1, QuestionID: 9, ItemSeq: 3, AnsweredBy: predictions.AnsweredByOperator,
		Answer: json.RawMessage(`{"entry":"103","stop":"96","tp1":"123","decision":"enter"}`)}}
	other.Grades = []predictions.QuizGradeRow{{ID: 1, QuestionID: 9, ItemSeq: 3, AnswerID: 1, Result: "correct"}}
	for _, detail := range []predictions.QuizDetail{other, revealed(other)} {
		src := source()
		got := layerGet(t, detail, src, "")
		if got != want || len(src.queries) != 1 || !src.queries[0].From.Equal(layerFirstSlot("upbit", "1h")) {
			t.Errorf("the question's answers changed the layers: %s %+v", got, src.queries)
		}
	}
}
