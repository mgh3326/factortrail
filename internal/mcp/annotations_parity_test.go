package mcp

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
)

// The margin bars before the window and the trade-free flag (hk 10746).
// internal/board compares the tool with the board's own read path.

// slotAPI is a chart API with one flat confirmed bar per slot of the request's
// interval, except the slots given a status.
type slotAPI struct {
	status map[time.Time]chartapi.Status
	prices func(time.Time) (high, low, closing string)
	fill   chartapi.FillState
	fail   func(chartapi.Query) bool
}

func (a slotAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	if a.fail != nil && a.fail(q) {
		return chartapi.Response{}, chartapi.ErrUnavailable
	}
	step := map[chartapi.Interval]time.Duration{
		chartapi.Interval1m: time.Minute, chartapi.Interval1h: time.Hour,
		chartapi.Interval4h: 4 * time.Hour, chartapi.Interval1d: 24 * time.Hour,
	}[q.Interval]
	out := chartapi.Response{Fill: a.fill}
	at := q.From.UTC().Truncate(step)
	if at.Before(q.From) {
		at = at.Add(step)
	}
	for ; at.Before(q.To); at = at.Add(step) {
		if st, ok := a.status[at]; ok {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: st})
			continue
		}
		high, low, closing := "101", "99", "100"
		if a.prices != nil {
			high, low, closing = a.prices(at)
		}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed,
			Bar: &chartapi.Bar{Open: closing, High: high, Low: low, Close: closing, Volume: "1"}})
	}
	return out, nil
}

// flagPrices is an up flag from from on: 21 level bars, a pole, four bars of
// flag and the breakout, then level bars.
func flagPrices(from time.Time) func(time.Time) (string, string, string) {
	shape := [][3]int{}
	for range 21 {
		shape = append(shape, [3]int{101, 99, 100})
	}
	for c := 105; c <= 130; c += 5 {
		shape = append(shape, [3]int{c + 1, c - 1, c})
	}
	shape = append(shape, [3]int{129, 123, 127}, [3]int{127, 121, 125}, [3]int{134, 123, 132}, [3]int{134, 122, 133}, [3]int{162, 131, 160})
	return func(at time.Time) (string, string, string) {
		i := int(at.Sub(from) / time.Hour)
		bar := [3]int{161, 159, 160}
		switch {
		case i < 0:
			bar = [3]int{101, 99, 100}
		case i < len(shape):
			bar = shape[i]
		}
		return strconv.Itoa(bar[0]), strconv.Itoa(bar[1]), strconv.Itoa(bar[2])
	}
}

// usHours is US regular-session 1h bars of the days from 2026-01-28 to
// 2026-02-12, seven a day, the last half an hour long.
func usHours() []chartseries.Bar {
	var opens []time.Time
	for d := time.Date(2026, 1, 28, 14, 30, 0, 0, time.UTC); d.Day() != 13; d = d.AddDate(0, 0, 1) {
		if d.Weekday() != time.Saturday && d.Weekday() != time.Sunday {
			opens = append(opens, d)
		}
	}
	prices := walkPrices(5, len(opens)*7, "")
	var out []chartseries.Bar
	for d, open := range opens {
		for hour := range 7 {
			p := prices[d*7+hour]
			at := open.Add(time.Duration(hour) * time.Hour)
			end := at.Add(time.Hour)
			if hour == 6 {
				end = at.Add(30 * time.Minute)
			}
			out = append(out, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "NASD", Segment: "US_REGULAR", Open: p[0], High: p[1], Low: p[2], Close: p[3], Volume: "10"},
				End: end, Complete: true, EndsSeries: hour == 6,
			})
		}
	}
	return out
}

func hasPivot(list []board.AnnotationPivot, at time.Time) bool {
	return slices.ContainsFunc(list, func(p board.AnnotationPivot) bool { return p.BarTime.UTC.Equal(at) })
}

// A KST midnight is inside the US session: the 14:30 bar of 2026-01-30 is the
// margin of a window that opens at 15:00, and only it can confirm a pivot on
// the window's second bar.
func TestChartAnnotationsStockMarginNeverRefuses(t *testing.T) {
	bars := usHours()
	cutoff := bars[len(bars)-1].End
	annotationsNow(t, cutoff)
	margin := time.Date(2026, 1, 30, 14, 30, 0, 0, time.UTC)
	second := margin.Add(2 * time.Hour)
	index := func(at time.Time) int {
		return slices.IndexFunc(bars, func(b chartseries.Bar) bool { return b.At.Equal(at) })
	}
	bars[index(second)].High = "90000"
	args := map[string]any{"symbol": "NASDAQ:AAPL", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}

	full, _ := callAnnotations(t, krServer(t, bars), args)
	if !hasPivot(full.Pivots, second) && full.PivotsTotal <= 50 {
		t.Fatalf("no pivot on the second bar: %d pivots", full.PivotsTotal)
	}
	partial := slices.Clone(bars)
	partial[index(margin)].Complete = false
	missing := slices.Delete(slices.Clone(bars), index(margin), index(margin)+1)
	for name, series := range map[string][]chartseries.Bar{"partial": partial, "missing": missing} {
		out, _ := callAnnotations(t, krServer(t, series), args)
		if out.BarsUsed != full.BarsUsed || !out.FirstBarTime.UTC.Equal(margin.Add(time.Hour)) || out.DataNote != "" {
			t.Errorf("%s margin bar: %d bars from %v, note %q", name, out.BarsUsed, out.FirstBarTime, out.DataNote)
		}
		if out.PivotsTotal != full.PivotsTotal-1 || hasPivot(out.Pivots, second) {
			t.Errorf("%s margin bar: %d pivots, %d with it", name, out.PivotsTotal, full.PivotsTotal)
		}
	}
	inside := slices.Delete(slices.Clone(bars), index(second)+3, index(second)+4)
	tr := krServer(t, inside).call(t, "chart_annotations", args)
	if !tr.IsError || !strings.HasPrefix(tr.text(), codeIncompleteHistory+" · ") {
		t.Fatalf("a missing session bar inside the window: %s", tr.text())
	}
}

func TestChartAnnotationsChartAPIMarginNeverRefuses(t *testing.T) {
	cutoff := time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)
	from := time.Date(2026, 3, 6, 15, 0, 0, 0, time.UTC)
	annotationsNow(t, cutoff)
	args := map[string]any{"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339), "limit": 50}
	call := func(api slotAPI) chartAnnotationsOut {
		out, _ := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Chart: api}), args)
		if out.BarsUsed != int(cutoff.Sub(from)/time.Hour) || !out.FirstBarTime.UTC.Equal(from) {
			t.Errorf("%d bars from %v", out.BarsUsed, out.FirstBarTime)
		}
		return out
	}
	// A margin bar whose fill failed would end a walk; here it is left out and
	// the reply says so (hk 10751). A successful fill with the same bar missing
	// says nothing.
	for _, status := range []chartapi.Status{chartapi.StatusNotCollected, chartapi.StatusIncomplete} {
		slots := map[time.Time]chartapi.Status{from.Add(-time.Hour): status}
		if out := call(slotAPI{status: slots, fill: chartapi.FillTimeout}); out.DataNote != annotationMarginNote {
			t.Errorf("%s with a failed fill: note %q", status, out.DataNote)
		}
		if out := call(slotAPI{status: slots, fill: chartapi.FillOK}); out.DataNote != "" {
			t.Errorf("%s with a successful fill: note %q", status, out.DataNote)
		}
	}
	// A failed margin read is said, and refuses nothing.
	out := call(slotAPI{fail: func(q chartapi.Query) bool { return q.To.Equal(from.Add(time.Hour)) }})
	if out.DataNote != annotationMarginNote {
		t.Errorf("note = %q", out.DataNote)
	}
}

func TestChartAnnotationsStoredUpbitMarginNeverRefuses(t *testing.T) {
	cutoff := time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)
	from := time.Date(2026, 3, 6, 15, 0, 0, 0, time.UTC)
	annotationsNow(t, cutoff)
	start := from.Add(-48 * time.Hour)
	rows := walkPrices(5, int(cutoff.Sub(start)/time.Hour), "")
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		var out []map[string]any
		for i, r := range rows {
			at := start.Add(time.Duration(i) * time.Hour)
			row := upbitRow(at, r[3], false)
			row["open_price"], row["high_price"], row["low_price"] = r[0], r[1], r[2]
			switch {
			case at.Equal(from.Add(-time.Hour)):
				row["open_price"] = nil
			case at.Equal(from.Add(-2 * time.Hour)):
				row["coverage_reason"] = string(autotrader.CollectionUnproven)
			}
			out = append(out, row)
		}
		return page(out...)
	}}
	// The public candle read fails in predServer, so the slot without prices
	// stays unknown.
	out, _ := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Retro: retro}), map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": cutoff.Format(time.RFC3339)})
	if out.BarsUsed != int(cutoff.Sub(from)/time.Hour) || !out.FirstBarTime.UTC.Equal(from) {
		t.Fatalf("%d bars from %v", out.BarsUsed, out.FirstBarTime)
	}
}

// The flag fixture with the slot 29 hours in, inside the flag, without a bar.
var (
	flagCutoff = time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)
	flagFrom   = time.Date(2026, 3, 6, 15, 0, 0, 0, time.UTC)
	flagHole   = flagFrom.Add(29 * time.Hour)
)

// flags says which of the bars around the hole carry the flag, and whether the
// detectors draw the broken-up flag on rows.
func flags(t *testing.T, bars []chartBarOut) (afterHole, others, drawn bool) {
	t.Helper()
	rows := make([]chartseries.Bar, len(bars))
	for i, b := range bars {
		if b.noTradeGap {
			if b.OpenAt.Equal(flagHole.Add(time.Hour)) {
				afterHole = true
			} else {
				others = true
			}
		}
		rows[i] = chartseries.Bar{Row: chartseries.Row{At: b.OpenAt, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume},
			End: b.CloseAt, Complete: true, NoTradeGap: b.noTradeGap}
	}
	found := board.ChartAnnotations("upbit", "BTCKRW", "1h", flagCutoff, rows)
	return afterHole, others, slices.ContainsFunc(found.Patterns, func(p board.AnnotationPattern) bool {
		return p.Kind == chartseries.PatternFlag && p.BreakSide == "up"
	})
}

func assertFlag(t *testing.T, name string, bars []chartBarOut, proven bool) {
	t.Helper()
	afterHole, others, drawn := flags(t, bars)
	if afterHole != proven || others || drawn != proven {
		t.Errorf("%s: flag after the hole %v, elsewhere %v, broken-up flag %v; want %v", name, afterHole, others, drawn, proven)
	}
}

func TestNoTradeGapFromTheChartAPI(t *testing.T) {
	annotationsNow(t, flagCutoff)
	series := chartapi.Series{Market: "crypto", Venue: "upbit", Symbol: "KRW-BTC"}
	read := func(series chartapi.Series, status chartapi.Status) []chartBarOut {
		bars, _, err := chartBarsUntil(context.Background(), slotAPI{prices: flagPrices(flagFrom),
			status: map[time.Time]chartapi.Status{flagHole: status}}, series, time.Hour, flagFrom, flagCutoff, 400)
		if err != nil {
			t.Fatal(err)
		}
		return bars
	}
	assertFlag(t, "no_trade", read(series, chartapi.StatusNoTrade), true)
	assertFlag(t, "not_collected", read(series, chartapi.StatusNotCollected), false)
	// The board flags no Binance bar.
	for _, b := range read(chartapi.Series{Market: "crypto", Venue: "binance", Symbol: "BTCUSDT"}, chartapi.StatusNoTrade) {
		if b.noTradeGap {
			t.Fatalf("a Binance bar is flagged: %s", b.OpenAt)
		}
	}
}

// The stored reader's flag comes from its own rule (chartseries.Aggregate):
// collection coverage over every minute of the hole.
func TestNoTradeGapFromTheStoredReader(t *testing.T) {
	price := flagPrices(flagFrom)
	var rows []chartseries.Row
	for at := flagFrom; at.Before(flagCutoff); at = at.Add(time.Hour) {
		if at.Equal(flagHole) {
			continue
		}
		high, low, closing := price(at)
		rows = append(rows, chartseries.Row{At: at, Venue: "upbit", Open: closing, High: high, Low: low, Close: closing, Volume: "1"})
	}
	sym := chartSymbol{Exchange: "UPBIT", Ticker: "BTCKRW"}
	read := func(covered ...chartseries.Span) []chartBarOut {
		stored := storedChartFunc(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
			q.Market = "crypto" // the stored reader's name for upbit
			bars, _ := chartseries.Aggregate(q, slices.Clone(rows), time.Hour, covered, time.Time{})
			return chartseries.Result{Bars: bars}, nil
		})
		bars, _, err := storedBarsUntil(context.Background(), stored, sym, "upbit", "upbit", "1h", flagFrom, flagCutoff, 400)
		if err != nil {
			t.Fatal(err)
		}
		return bars
	}
	assertFlag(t, "covered", read(chartseries.Span{From: flagFrom, Until: flagCutoff}), true)
	assertFlag(t, "not collected", read(chartseries.Span{From: flagFrom, Until: flagHole},
		chartseries.Span{From: flagHole.Add(time.Hour), Until: flagCutoff}), false)

	// A bar left out as incomplete is not part of a trade-free gap.
	partial := storedChartFunc(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		bar := func(hour int, complete bool) chartseries.Bar {
			at := flagFrom.Add(time.Duration(hour) * time.Hour)
			return chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit", Open: "1", High: "1", Low: "1", Close: "1"},
				End: at.Add(time.Hour), Complete: complete, NoTradeGap: hour == 3}
		}
		return chartseries.Result{Bars: []chartseries.Bar{bar(0, true), bar(1, false), bar(3, true)}}, nil
	})
	bars, skipped, err := storedBarsUntil(context.Background(), partial, sym, "upbit", "upbit", "1h", flagFrom, flagCutoff, 400)
	if err != nil || skipped != 1 || len(bars) != 2 || bars[1].noTradeGap {
		t.Fatalf("bars %+v, skipped %d, %v", bars, skipped, err)
	}
}

// AT has no row for the hole. The public candle API has no candle for a slot
// without a trade, so its page proves the hole; a failed read proves nothing.
func TestNoTradeGapFromTheUpbitCandles(t *testing.T) {
	annotationsNow(t, flagCutoff)
	price := flagPrices(flagFrom)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		var out []map[string]any
		for at := flagFrom; at.Before(flagCutoff); at = at.Add(time.Hour) {
			if at.Equal(flagHole) {
				continue
			}
			high, low, closing := price(at)
			row := upbitRow(at, closing, false)
			row["open_price"], row["high_price"], row["low_price"] = closing, high, low
			out = append(out, row)
		}
		return page(out...)
	}}
	answered := newUpbitCandles(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body, _ := json.Marshal([]any{})
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(body))), Header: http.Header{}, Request: r}, nil
	}))
	failed := newUpbitCandles(roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, io.ErrUnexpectedEOF }))
	count := int(flagCutoff.Sub(flagFrom) / time.Hour)
	read := func(upbit *upbitCandles) []chartBarOut {
		bars, _, _, err := upbitBarsUntil(context.Background(), retro, upbit, "KRW-BTC", "1h", time.Hour, flagFrom, flagCutoff, count, false)
		if err != nil {
			t.Fatal(err)
		}
		return bars
	}
	assertFlag(t, "public candles answered", read(answered), true)
	assertFlag(t, "public candles failed", read(failed), false)

	// The tool hands the flag to the detectors.
	out, _ := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Retro: retro, upbit: answered}), map[string]any{
		"symbol": "UPBIT:BTCKRW", "tf": "1h", "cutoff": flagCutoff.Format(time.RFC3339)})
	if !slices.ContainsFunc(out.Patterns, func(p board.AnnotationPattern) bool {
		return p.Kind == chartseries.PatternFlag && p.BreakSide == "up"
	}) {
		t.Fatalf("no broken-up flag: %+v", out.Patterns)
	}
}

// A partial margin bar is left out, so the bar after it follows no trade-free
// gap even where the slots between the two are proven empty.
func TestChartAnnotationsNeighboursDropPartialBars(t *testing.T) {
	annotationsNow(t, flagCutoff)
	since := flagFrom.Add(-4 * time.Hour)
	retro := &fakeRetro{get: func(*autotrader.GetBarsParams) autotrader.Result {
		// A whole bar, a partial one, an empty slot, the window's first bar.
		var out []map[string]any
		for i, hour := range []int{-4, -3, -1, 0} {
			row := upbitRow(flagFrom.Add(time.Duration(hour)*time.Hour), "100", false)
			if i == 1 {
				row["coverage_reason"] = string(autotrader.CollectionUnproven)
			}
			out = append(out, row)
		}
		return page(out...)
	}}
	answered := newUpbitCandles(roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[]")), Header: http.Header{}, Request: r}, nil
	}))
	sym, err := parseChartUntilSymbol("UPBIT:BTCKRW")
	if err != nil {
		t.Fatal(err)
	}
	first := chartBarOut{OpenAt: flagFrom, CloseAt: flagFrom.Add(time.Hour)}
	before, gap, _, err := annotationNeighbours(context.Background(), retro, nil, nil, nil, answered, sym, "1h", time.Hour, since, flagFrom, first)
	if err != nil {
		t.Fatal(err)
	}
	// -4h, then -1h after the dropped partial and an empty slot; the window's
	// first bar follows -1h with nothing between.
	if len(before) != 2 || before[1].noTradeGap || gap {
		t.Fatalf("before %+v, gap %v", before, gap)
	}
}

// The chart API's Binance walk stops at the 15m time range too.
func TestChartAnnotationsBinanceChartAPITimeRange(t *testing.T) {
	const step = 15 * time.Minute
	cutoff := time.Date(2026, 3, 20, 3, 0, 0, 0, time.UTC)
	from := cutoff.Add(-1344 * step)
	annotationsNow(t, cutoff)
	status := map[time.Time]chartapi.Status{}
	for at := from.Add(100 * step); at.Before(from.Add(110 * step)); at = at.Add(time.Minute) {
		status[at] = chartapi.StatusNoTrade
	}
	out, _ := callAnnotations(t, predServer(t, Options{Predictions: &memStore{}, Chart: slotAPI{status: status}}),
		map[string]any{"symbol": "BINANCE:BTCUSDT", "tf": "15m", "cutoff": cutoff.Format(time.RFC3339)})
	if out.BarsUsed != 1334 || !out.FirstBarTime.UTC.Equal(from) {
		t.Fatalf("%d bars from %v", out.BarsUsed, out.FirstBarTime)
	}
}
