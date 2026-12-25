package board_test

import (
	"context"
	"encoding/json"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/mcp"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// One fixture source read two ways: by the board's own server path and by the
// MCP tool chart_annotations (hk 10746). The two must draw the same things.

// candle is one bar of a reproducible walk.
type candle struct {
	at         time.Time
	o, h, l, c int
}

// walk is one candle per open, seeded.
func walk(seed int64, opens []time.Time) []candle {
	r := rand.New(rand.NewSource(seed))
	price := 10000
	out := make([]candle, len(opens))
	for i, at := range opens {
		o := price
		c := o + r.Intn(201) - 100
		out[i] = candle{at, o, max(o, c) + r.Intn(60), min(o, c) - r.Intn(60), c}
		price = c
	}
	return out
}

func every(from, until time.Time, step time.Duration) []time.Time {
	var out []time.Time
	for at := from; at.Before(until); at = at.Add(step) {
		out = append(out, at)
	}
	return out
}

// spike makes candles[i] the highest high and candles[i+1] the lowest low of
// their neighbours.
func spike(candles []candle, i int) {
	candles[i].h = 30000
	candles[i+1].l = 100
}

// flatAfter levels the candles from index i on, which leaves no pivot among
// them, so the pivots at the window's left edge stay within the tool's limit.
func flatAfter(candles []candle, i int) {
	c := candles[i-1].c
	for ; i < len(candles); i++ {
		candles[i] = candle{candles[i].at, c, c, c, c}
	}
}

// chartAPI is a chart API over candles: a slot holds its candle, the status
// set for it, or nothing.
type chartAPI struct {
	bars   map[time.Time]candle
	status map[time.Time]chartapi.Status
}

func newChartAPI(candles []candle) *chartAPI {
	a := &chartAPI{bars: map[time.Time]candle{}, status: map[time.Time]chartapi.Status{}}
	for _, c := range candles {
		a.bars[c.at] = c
	}
	return a
}

func (a *chartAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	step := map[chartapi.Interval]time.Duration{
		chartapi.Interval1m: time.Minute, chartapi.Interval1h: time.Hour,
		chartapi.Interval4h: 4 * time.Hour, chartapi.Interval1d: 24 * time.Hour,
	}[q.Interval]
	var out chartapi.Response
	at := q.From.UTC().Truncate(step)
	if at.Before(q.From) {
		at = at.Add(step)
	}
	for ; at.Before(q.To); at = at.Add(step) {
		if st, ok := a.status[at]; ok {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: st})
		} else if c, ok := a.bars[at]; ok {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed, Bar: &chartapi.Bar{
				Open: strconv.Itoa(c.o), High: strconv.Itoa(c.h), Low: strconv.Itoa(c.l), Close: strconv.Itoa(c.c), Volume: "10"}})
		}
	}
	return out, nil
}

// storedBars is a stored reader over bars, oldest first.
type storedBars []chartseries.Bar

func (s storedBars) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	var out []chartseries.Bar
	for _, b := range s {
		if !b.At.Before(q.From) && b.At.Before(q.Until) && !b.End.After(q.AsOf) {
			out = append(out, b)
		}
	}
	return chartseries.Result{Bars: out}, nil
}

// session is the stored 1h bars of the regular session of each day that opens
// at open (UTC) and lasts hours.
func session(seed int64, venue, segment string, days []time.Time, hours time.Duration) storedBars {
	var opens, ends []time.Time
	for _, open := range days {
		for at := open; at.Before(open.Add(hours)); at = at.Add(time.Hour) {
			end := at.Add(time.Hour)
			if end.After(open.Add(hours)) {
				end = open.Add(hours)
			}
			opens, ends = append(opens, at), append(ends, end)
		}
	}
	var out storedBars
	for i, c := range walk(seed, opens) {
		out = append(out, chartseries.Bar{
			Row: chartseries.Row{At: c.at, Venue: venue, Segment: segment, Open: strconv.Itoa(c.o), High: strconv.Itoa(c.h),
				Low: strconv.Itoa(c.l), Close: strconv.Itoa(c.c), Volume: "10"},
			End: ends[i], Complete: true, EndsSeries: ends[i].Sub(days[0])%(24*time.Hour) == hours%(24*time.Hour),
		})
	}
	return out
}

func weekdays(from, until time.Time) []time.Time {
	var out []time.Time
	for _, at := range every(from, until, 24*time.Hour) {
		if at.Weekday() != time.Saturday && at.Weekday() != time.Sunday {
			out = append(out, at)
		}
	}
	return out
}

// klines serves a Binance series as the public reader does.
type klines []binancepublic.Kline

func (k klines) ClosedUntil(_ context.Context, _, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	var out []binancepublic.Kline
	for _, bar := range k {
		if !bar.Close.After(cutoff) {
			out = append(out, bar)
		}
	}
	return out[max(0, len(out)-count):], nil
}

func (k klines) ClosedRange(_ context.Context, _, _ string, from, until time.Time) ([]binancepublic.Kline, error) {
	var out []binancepublic.Kline
	for _, bar := range k {
		if !bar.Open.Before(from) && !bar.Close.After(until) {
			out = append(out, bar)
		}
	}
	return out, nil
}

type noPredictions struct{ mcp.PredictionStore }

type toolAnswer struct {
	IsError bool `json:"isError"`
	Content []struct {
		Text string `json:"text"`
	} `json:"content"`
	Out struct {
		BarsUsed            int                             `json:"bars_used"`
		FirstBarTime        *board.AnnotationTime           `json:"first_bar_time"`
		LastBarTime         *board.AnnotationTime           `json:"last_bar_time"`
		Pivots              []board.AnnotationPivot         `json:"pivots"`
		PivotsTotal         int                             `json:"pivots_total"`
		OrderBlocks         []board.AnnotationOrderBlock    `json:"order_blocks"`
		OrderBlocksTotal    int                             `json:"order_blocks_total"`
		FairValueGaps       []board.AnnotationGap           `json:"fair_value_gaps"`
		FairValueGapsTotal  int                             `json:"fair_value_gaps_total"`
		Patterns            []board.AnnotationPattern       `json:"patterns"`
		PatternsTotal       int                             `json:"patterns_total"`
		FalseBreakouts      []board.AnnotationFalseBreakout `json:"false_breakouts"`
		FalseBreakoutsTotal int                             `json:"false_breakouts_total"`
		Channel             *board.AnnotationChannel        `json:"channel"`
		DataNote            string                          `json:"data_note"`
	} `json:"structuredContent"`
}

const limit = 50

// callTool calls chart_annotations over the MCP server's HTTP handler.
func callTool(t *testing.T, o mcp.Options, symbol, tf string, cutoff time.Time) toolAnswer {
	t.Helper()
	o.Profile, o.Version, o.Predictions = "retro", "test", noPredictions{}
	h, err := mcp.NewHandler(o)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{
		"name": "chart_annotations", "arguments": map[string]any{"symbol": symbol, "tf": tf, "cutoff": cutoff.Format(time.RFC3339), "limit": limit}}})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, srv.URL, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Result toolAnswer `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if out.Result.IsError || out.Result.Out.DataNote != "" {
		t.Fatalf("%s %s: %+v %q", symbol, tf, out.Result.Content, out.Result.Out.DataNote)
	}
	return out.Result
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func first[T any](list []T) []T { return list[:min(len(list), limit)] }

// kinds counts what was compared, so an empty chart proves nothing.
type kinds struct{ pivots, blocks, gaps, patterns, channels, fakeouts int }

func assertSame(t *testing.T, got toolAnswer, want board.Annotations, seen *kinds) {
	t.Helper()
	o := got.Out
	for _, c := range []struct {
		name      string
		got, want any
	}{
		{"bars_used", o.BarsUsed, want.BarsUsed},
		{"first_bar_time", o.FirstBarTime, want.FirstBarTime},
		{"last_bar_time", o.LastBarTime, want.LastBarTime},
		{"pivots_total", o.PivotsTotal, len(want.Pivots)},
		{"pivots", o.Pivots, first(want.Pivots)},
		{"order_blocks_total", o.OrderBlocksTotal, len(want.OrderBlocks)},
		{"order_blocks", o.OrderBlocks, first(want.OrderBlocks)},
		{"fair_value_gaps_total", o.FairValueGapsTotal, len(want.FairValueGaps)},
		{"fair_value_gaps", o.FairValueGaps, first(want.FairValueGaps)},
		{"patterns_total", o.PatternsTotal, len(want.Patterns)},
		{"patterns", o.Patterns, first(want.Patterns)},
		{"false_breakouts_total", o.FalseBreakoutsTotal, len(want.FalseBreakouts)},
		{"false_breakouts", o.FalseBreakouts, first(want.FalseBreakouts)},
		{"channel", o.Channel, want.Channel},
	} {
		if got, want := asJSON(t, c.got), asJSON(t, c.want); got != want {
			t.Errorf("%s: tool %s\nboard %s", c.name, got, want)
		}
	}
	seen.pivots += len(want.Pivots)
	seen.blocks += len(want.OrderBlocks)
	seen.gaps += len(want.FairValueGaps)
	seen.patterns += len(want.Patterns)
	seen.fakeouts += len(want.FalseBreakouts)
	if want.Channel != nil {
		seen.channels++
	}
}

func pivotOn(t *testing.T, list []board.AnnotationPivot, at time.Time, kind string) {
	t.Helper()
	if !slices.ContainsFunc(list, func(p board.AnnotationPivot) bool { return p.BarTime.UTC.Equal(at) && p.Kind == kind }) {
		t.Errorf("no %s pivot on %s", kind, at)
	}
}

func assertNoneBefore(t *testing.T, got toolAnswer, from time.Time) {
	t.Helper()
	o := got.Out
	var times []*board.AnnotationTime
	times = append(times, o.FirstBarTime)
	for _, p := range o.Pivots {
		times = append(times, p.BarTime)
	}
	for _, p := range o.OrderBlocks {
		times = append(times, p.BarTime)
	}
	for _, p := range o.FairValueGaps {
		times = append(times, p.BarTime)
	}
	for _, p := range o.Patterns {
		for _, a := range p.Anchors {
			times = append(times, a.BarTime)
		}
	}
	for _, p := range o.FalseBreakouts {
		times = append(times, p.BarTime)
	}
	for _, at := range times {
		if at != nil && at.UTC.Before(from) {
			t.Errorf("an item on %s, before the window at %s", at.UTC, from)
		}
	}
}

func utc(month time.Month, day, hour int) time.Time {
	return time.Date(2026, month, day, hour, 0, 0, 0, time.UTC)
}

// sameAsBoard reads one source both ways and compares, with the bars of the
// window's first two slots as pivots: they need the margin bars.
func sameAsBoard(t *testing.T, market, boardSymbol, toolSymbol, tf string, cutoff time.Time, o mcp.Options, source chartseries.Source, seen *kinds) toolAnswer {
	t.Helper()
	want, err := board.BoardPathAnnotations(market, boardSymbol, tf, cutoff, source, nil)
	if err != nil {
		t.Fatal(err)
	}
	got := callTool(t, o, toolSymbol, tf, cutoff)
	assertSame(t, got, want, seen)
	return got
}

func TestChartAnnotationsToolMatchesTheBoard(t *testing.T) {
	var seen kinds
	// The 1h window ending 2026-03-20 opens at 15:00 UTC 13 KST days earlier.
	t.Run("upbit 1h", func(t *testing.T) {
		from, cutoff := utc(3, 6, 15), utc(3, 20, 3)
		for seed := int64(1); seed <= 3; seed++ {
			candles := walk(seed, every(from.Add(-48*time.Hour), cutoff, time.Hour))
			spike(candles, 48)
			flatAfter(candles, 48+120)
			api := newChartAPI(candles)
			got := sameAsBoard(t, "upbit", "BTC", "UPBIT:BTCKRW", "1h", cutoff, mcp.Options{Chart: api}, chartseries.Readers{API: api}, &seen)
			pivotOn(t, got.Out.Pivots, from, "high")
			pivotOn(t, got.Out.Pivots, from.Add(time.Hour), "low")
			assertNoneBefore(t, got, from)
		}
	})
	t.Run("upbit 1d", func(t *testing.T) {
		cutoff := utc(9, 20, 0)
		from := utc(3, 25, 0) // the first daily open at or after the window's KST date
		candles := walk(4, every(from.AddDate(0, 0, -30), cutoff, 24*time.Hour))
		spike(candles, 30)
		flatAfter(candles, 30+120)
		api := newChartAPI(candles)
		got := sameAsBoard(t, "upbit", "BTC", "UPBIT:BTCKRW", "1d", cutoff, mcp.Options{Chart: api}, chartseries.Readers{API: api}, &seen)
		if !got.Out.FirstBarTime.UTC.Equal(from) {
			t.Fatalf("first bar %s", got.Out.FirstBarTime.UTC)
		}
		pivotOn(t, got.Out.Pivots, from, "high")
		pivotOn(t, got.Out.Pivots, from.AddDate(0, 0, 1), "low")
		assertNoneBefore(t, got, from)
	})
	// The 1d margin is 14 days of stored bars.
	t.Run("kr 1d", func(t *testing.T) {
		var opens, ends []time.Time
		for end := chartseries.DailyEndAfter("kr", utc(3, 1, 0)); end.Before(utc(9, 19, 0)); end = chartseries.DailyEndAfter("kr", end) {
			opens, ends = append(opens, end.Truncate(24*time.Hour)), append(ends, end)
		}
		cutoff := ends[len(ends)-1]
		from := time.Date(cutoff.Year(), cutoff.Month(), cutoff.Day()-179, 0, 0, 0, 0, time.FixedZone("KST", 9*60*60))
		i := slices.IndexFunc(opens, func(at time.Time) bool { return !at.Before(from) })
		if i < 2 {
			t.Fatalf("no margin bars before %s", from)
		}
		candles := walk(6, opens)
		spike(candles, i)
		flatAfter(candles, i+100)
		var bars storedBars
		for n, c := range candles {
			bars = append(bars, chartseries.Bar{Row: chartseries.Row{At: c.at, Venue: "KRX", Open: strconv.Itoa(c.o), High: strconv.Itoa(c.h),
				Low: strconv.Itoa(c.l), Close: strconv.Itoa(c.c), Volume: "10"}, End: ends[n], Complete: true})
		}
		got := sameAsBoard(t, "kr", "005930", "KRX:005930", "1d", cutoff, mcp.Options{StoredChart: bars}, bars, &seen)
		pivotOn(t, got.Out.Pivots, opens[i], "high")
		assertNoneBefore(t, got, from)
	})
	// The KRX session does not reach the margin before a KST midnight.
	t.Run("kr 1h", func(t *testing.T) {
		for seed := int64(1); seed <= 3; seed++ {
			bars := session(seed, "KRX", "KRX_REGULAR", weekdays(utc(3, 3, 0), utc(3, 14, 0)), 390*time.Minute)
			cutoff := bars[len(bars)-1].End
			sameAsBoard(t, "kr", "005930", "KRX:005930", "1h", cutoff, mcp.Options{StoredChart: bars}, bars, &seen)
		}
	})
	// A KST midnight is inside the US session, so the margin has a bar: it and
	// the window's first bar confirm a pivot on the second.
	t.Run("us 1h", func(t *testing.T) {
		bars := session(5, "NASD", "US_REGULAR", weekdays(time.Date(2026, 1, 28, 14, 30, 0, 0, time.UTC), utc(2, 13, 0)), 390*time.Minute)
		cutoff := bars[len(bars)-1].End
		from := utc(1, 30, 15) // 00:00 KST on 2026-01-31
		second := time.Date(2026, 1, 30, 16, 30, 0, 0, time.UTC)
		i := slices.IndexFunc(bars, func(b chartseries.Bar) bool { return b.At.Equal(second) })
		bars[i].High = "30000"
		got := sameAsBoard(t, "us", "AAPL", "NASDAQ:AAPL", "1h", cutoff, mcp.Options{StoredChart: bars}, bars, &seen)
		pivotOn(t, got.Out.Pivots, second, "high")
		assertNoneBefore(t, got, from)
	})
	if seen.pivots == 0 || seen.blocks == 0 || seen.gaps == 0 || seen.patterns == 0 || seen.channels == 0 || seen.fakeouts == 0 {
		t.Fatalf("a kind was never compared: %+v", seen)
	}
}

// The Binance 15m chart is a time range: a missing candle leaves it shorter
// and pulls in nothing older.
func TestChartAnnotationsToolMatchesTheBoardBinanceMissingCandles(t *testing.T) {
	cutoff := utc(3, 20, 3)
	from := cutoff.Add(-1344 * 15 * time.Minute)
	candles := walk(2, every(from.Add(-100*15*time.Minute), cutoff, 15*time.Minute))
	spike(candles, 90) // a pivot just before the range
	flatAfter(candles, 100+400)
	var rows klines
	for i, c := range candles {
		if i >= 100 && i%97 == 50 {
			continue // missing inside the range
		}
		rows = append(rows, binancepublic.Kline{Open: c.at, Close: c.at.Add(15 * time.Minute), O: strconv.Itoa(c.o),
			H: strconv.Itoa(c.h), L: strconv.Itoa(c.l), C: strconv.Itoa(c.c), BaseVolume: "10"})
	}
	want, err := board.BoardPathAnnotations("binance", "BTCUSDT", "15m", cutoff, nil, rows)
	if err != nil {
		t.Fatal(err)
	}
	if want.BarsUsed >= 1344 {
		t.Fatalf("the board reads %d bars, so nothing is missing", want.BarsUsed)
	}
	var seen kinds
	got := callTool(t, mcp.Options{Klines: rows}, "BINANCE:BTCUSDT", "15m", cutoff)
	assertSame(t, got, want, &seen)
	assertNoneBefore(t, got, from)
	if seen.pivots == 0 || seen.patterns == 0 {
		t.Fatalf("nothing compared: %+v", seen)
	}
}

// flagCandles is an up flag at the window's start: 21 level bars, a pole, four
// bars of flag and the breakout, then level bars.
func flagCandles(from, cutoff time.Time) []candle {
	shape := [][3]int{} // high, low, close
	for range 21 {
		shape = append(shape, [3]int{101, 99, 100})
	}
	for c := 105; c <= 130; c += 5 {
		shape = append(shape, [3]int{c + 1, c - 1, c})
	}
	shape = append(shape, [3]int{129, 123, 127}, [3]int{127, 121, 125}, [3]int{134, 123, 132}, [3]int{134, 122, 133}, [3]int{162, 131, 160})
	var out []candle
	for i, at := range every(from, cutoff, time.Hour) {
		bar := [3]int{161, 159, 160}
		if i < len(shape) {
			bar = shape[i]
		}
		out = append(out, candle{at, bar[2], bar[0], bar[1], bar[2]})
	}
	return out
}

// A slot the chart API says had no trade does not end a pattern; the same slot
// not collected does.
func TestChartAnnotationsToolMatchesTheBoardAcrossATradeFreeSlot(t *testing.T) {
	from, cutoff := utc(3, 6, 15), utc(3, 20, 3)
	hole := from.Add(29 * time.Hour) // inside the flag
	candles := flagCandles(from, cutoff)
	empty, unread := newChartAPI(candles), newChartAPI(candles)
	empty.status[hole], unread.status[hole] = chartapi.StatusNoTrade, chartapi.StatusNotCollected
	brokenUp := func(api *chartAPI) (board.Annotations, bool) {
		a, err := board.BoardPathAnnotations("upbit", "BTC", "1h", cutoff, chartseries.Readers{API: api}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return a, slices.ContainsFunc(a.Patterns, func(p board.AnnotationPattern) bool {
			return p.Kind == chartseries.PatternFlag && p.BreakSide == "up"
		})
	}
	want, drawn := brokenUp(empty)
	if _, other := brokenUp(unread); !drawn || other {
		t.Fatalf("broken-up flag: trade-free %v, not collected %v", drawn, other)
	}
	var seen kinds
	got := callTool(t, mcp.Options{Chart: empty}, "UPBIT:BTCKRW", "1h", cutoff)
	assertSame(t, got, want, &seen)
	if seen.patterns == 0 {
		t.Fatal("no pattern compared")
	}
}
