// Package chartseries builds chart bars and pivots from closed market data.
package chartseries

import (
	"context"
	"math/big"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/markettime"
)

type Request struct {
	Market, Symbol, TF string
	// Session is an optional stored session segment for a US intraday read:
	// US_REGULAR, US_PRE, US_POST or US_DAY. Empty keeps every series.
	Session           string
	From, Until, AsOf time.Time
	// CompleteOnly withholds buckets without sufficient collection evidence.
	CompleteOnly bool
	// Patience is how long the reader waits for the chart API before a stored
	// series that has bars is served instead; the stored read starts halfway
	// through it. Zero waits for the API to finish.
	Patience time.Duration
	// Usable reports whether a stored series is worth serving early, such as
	// one with a bar the caller will plot. Nil accepts any series with bars.
	// It is a pointer so that Request stays comparable.
	Usable *func(Result) bool
}

type Source interface {
	ReadChart(context.Context, Request) (Result, error)
}

type Result struct {
	Bars   []Bar
	Source string
	// Reasons describe evidence missing from the stored read.
	Reasons []string
	// Later is set when stored bars were served because the chart API had not
	// answered in time. It yields the series the API went on to serve, and is
	// closed without one when it served nothing.
	Later <-chan Result
}

const (
	Database = "DB 저장 봉"
	Fillwire = "fillwire 차트 API"
)

type Row struct {
	At, Received           time.Time
	Venue, Segment, Source string
	Open, High, Low, Close string
	Volume, Value          string
}

type Bar struct {
	Row
	End                         time.Time
	Expected, Present           int
	Complete, EndsSeries, Mixed bool
	// NoTradeGap reports that every minute between the previous bar of this
	// series and this bar is stored as no_trade, so the gap is proven empty.
	NoTradeGap bool
}

// Consecutive reports whether two bars can share a candle window under the
// pivot rule: adjacent trading days for daily bars, adjacent trading weeks for
// weekly bars and the same uninterrupted session for intraday bars.
func Consecutive(q Request, a, b Bar) bool {
	if a.Venue != b.Venue || a.Segment != b.Segment {
		return false
	}
	switch {
	case q.TF == "1d":
		return dailyFollows(q.Market, a.At, b.At)
	case q.TF == "1w" && q.Market != "crypto":
		// No trading session closes between two weeks that follow each other.
		next := DailyEndAfter(q.Market, a.End)
		return next.After(b.At) && !next.After(b.End)
	}
	return !a.EndsSeries && a.End.Equal(b.At)
}

type Span struct{ From, Until time.Time }

func prices(row Row) bool {
	for _, s := range [...]string{row.Open, row.High, row.Low, row.Close} {
		if _, ok := new(big.Rat).SetString(s); !ok {
			return false
		}
	}
	return true
}

func (b Bar) HasPrices() bool { return prices(b.Row) }

// StoredStep is the intraday bucket that bars of tf are built in. It follows
// the session grid; 12h bars are folded from 1h bars.
func StoredStep(tf string) time.Duration {
	switch tf {
	case "15m", "4h":
		return markettime.Step(tf)
	}
	return time.Hour
}

// Align places a minute on the retro/v1 UTC or venue/segment grid.
func Align(market, segment string, at time.Time, step time.Duration) (start, end time.Time, endsSeries bool) {
	if market == "crypto" {
		start = at.UTC().Truncate(step)
		return start, start.Add(step), false
	}
	open, close := segmentBounds(market, segment, at)
	if at.Before(open) || !at.Before(close) {
		return time.Time{}, time.Time{}, false
	}
	start = open.Add(at.Sub(open).Truncate(step)).UTC()
	end = start.Add(step)
	if end.Before(close) {
		return start, end, false
	}
	return start, close.UTC(), true
}

type seriesKey struct{ venue, segment string }

type bucketKey struct {
	seriesKey
	start time.Time
}

type bucket struct {
	Bar
	high, low     *big.Rat
	volume, value decimalSum
	last          time.Time
	coverageEnd   time.Time
	uncovered     bool
}

type decimalSum struct {
	sum  big.Rat
	null bool
}

func (s *decimalSum) add(v string) {
	n, ok := new(big.Rat).SetString(v)
	if !ok {
		s.null = true
		return
	}
	s.sum.Add(&s.sum, n)
}

func (s *decimalSum) text() string {
	if s.null {
		return ""
	}
	digits, exact := s.sum.FloatPrec()
	if !exact {
		return ""
	}
	return s.sum.FloatString(digits)
}

func (b *bucket) add(row Row) {
	h, _ := new(big.Rat).SetString(row.High)
	l, _ := new(big.Rat).SetString(row.Low)
	if b.high == nil || h.Cmp(b.high) > 0 {
		b.high, b.High = h, row.High
	}
	if b.low == nil || l.Cmp(b.low) < 0 {
		b.low, b.Low = l, row.Low
	}
	if !row.At.Equal(b.last) {
		b.Present++
	}
	b.last = row.At
	b.Close = row.Close
	b.volume.add(row.Volume)
	b.value.add(row.Value)
	b.Mixed = b.Mixed || row.Source != b.Source
}

// Aggregate consumes minute observations and collection evidence from the same
// read. A proven empty minute counts toward completeness, never toward OHLCV.
func Aggregate(q Request, rows []Row, step time.Duration, covered []Span, loadedUntil time.Time) ([]Bar, int) {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.Before(rows[j].At) })
	groups := make(map[bucketKey]*bucket)
	stock := q.Market == "kr" || q.Market == "us"
	if stock {
		covered = Union(append([]Span(nil), covered...))
	}
	unaligned := 0
	for _, row := range rows {
		if !prices(row) {
			continue
		}
		start, end, ends := Align(q.Market, row.Segment, row.At, step)
		switch {
		case start.IsZero():
			unaligned++
			continue
		case start.Before(q.From), !start.Before(q.Until), end.After(q.AsOf), !loadedUntil.IsZero() && end.After(loadedUntil):
			continue
		}
		key := bucketKey{seriesKey{row.Venue, row.Segment}, start}
		b := groups[key]
		if b == nil {
			b = &bucket{Bar: Bar{Row: Row{At: start, Open: row.Open, Venue: row.Venue, Segment: row.Segment, Source: row.Source}, End: end,
				EndsSeries: ends, Expected: int(end.Sub(start) / time.Minute)}}
			b.coverageEnd = end
			// The closing auction accepts orders for the last 10 minutes.
			// Its uncross is at the session boundary, outside this bucket.
			if row.Venue == "KRX" && row.Segment == "KRX_REGULAR" && ends {
				b.coverageEnd = end.Add(-10 * time.Minute)
			}
			groups[key] = b
		}
		if stock && !b.uncovered && !row.At.Equal(b.last) {
			b.uncovered = !stockGapCovered(b, covered, row.At)
		}
		b.add(row)
	}
	out := make([]Bar, 0, len(groups))
	for _, b := range groups {
		b.Volume = b.volume.text()
		if q.Market != "crypto" {
			b.Value = b.value.text()
		}
		if b.Mixed {
			b.Source = ""
		}
		b.Complete = b.Present >= b.Expected
		if stock {
			b.Complete = !b.uncovered && stockGapCovered(b, covered, b.End)
		}
		out = append(out, b.Bar)
	}
	orderBars(out)
	if !stock {
		ApplyUpbitCoverage(out, covered)
		markNoTradeGaps(out, covered)
	}
	return out, unaligned
}

// markNoTradeGaps records on each bar whether collection coverage proves every
// minute since the previous bar of its series was trade-free. The series keep
// no empty bars; callers that must not reset across a proven-empty interval
// read this flag.
func markNoTradeGaps(bars []Bar, covered []Span) {
	spans := Union(append([]Span(nil), covered...))
	last := make(map[seriesKey]Bar)
	for i := range bars {
		b := &bars[i]
		b.NoTradeGap = false
		key := seriesKey{b.Venue, b.Segment}
		if previous, ok := last[key]; ok && b.Venue == "upbit" && previous.Complete && b.At.After(previous.End) &&
			covers(spans, previous.End, b.At) {
			b.NoTradeGap = true
		}
		last[key] = *b
	}
}

func stockGapCovered(b *bucket, covered []Span, next time.Time) bool {
	start := b.At
	if !b.last.IsZero() {
		start = b.last.Add(time.Minute)
	}
	if next.After(b.coverageEnd) {
		next = b.coverageEnd
	}
	return !start.Before(next) || covers(covered, start, next)
}

// FoldCompleteHours folds aligned, complete one-hour bars into UTC 00:00/12:00
// buckets. A bucket exists only when all twelve hours are present and complete;
// anything less is dropped rather than drawn as a partial 12h bar. For upbit,
// an hour with no bar that collection coverage proves empty counts toward
// completeness and adds nothing to OHLCV, as long as the hour ends no later
// than loadedUntil (zero means every loaded minute is known).
func FoldCompleteHours(q Request, hours []Bar, coverage []Span, loadedUntil time.Time) []Bar {
	const step = 12 * time.Hour
	ordered := append([]Bar(nil), hours...)
	sort.SliceStable(ordered, func(i, j int) bool { return ordered[i].At.Before(ordered[j].At) })
	spans := Union(append([]Span(nil), coverage...))
	type foldGroup struct {
		*bucket
		occupied map[time.Time]bool
	}
	groups := make(map[bucketKey]*foldGroup)
	for _, hour := range ordered {
		if hour.At.Minute() != 0 || hour.At.Second() != 0 || hour.At.Nanosecond() != 0 {
			continue
		}
		start := hour.At.UTC().Truncate(step)
		end := start.Add(step)
		if start.Before(q.From) || !start.Before(q.Until) || end.After(q.AsOf) {
			continue
		}
		key := bucketKey{seriesKey{hour.Venue, hour.Segment}, start}
		g := groups[key]
		if g == nil {
			g = &foldGroup{bucket: &bucket{Bar: Bar{Row: Row{At: start, Venue: hour.Venue, Segment: hour.Segment}, End: end, Expected: 12}},
				occupied: map[time.Time]bool{}}
			groups[key] = g
		}
		g.occupied[hour.At.UTC()] = true
		if !hour.Complete || !hour.End.Equal(hour.At.Add(time.Hour)) || !prices(hour.Row) {
			continue
		}
		if g.Present == 0 {
			g.Open, g.Source = hour.Open, hour.Source
		}
		g.add(hour.Row)
	}
	out := make([]Bar, 0, len(groups))
	for _, g := range groups {
		if g.Present == 0 {
			continue
		}
		present := g.Present
		if g.Venue == "upbit" {
			for k := range 12 {
				at := g.At.Add(time.Duration(k) * time.Hour)
				until := at.Add(time.Hour)
				// An hour from Until on was never read, so it is not proven empty.
				if g.occupied[at] || !at.Before(q.Until) || (!loadedUntil.IsZero() && until.After(loadedUntil)) {
					continue
				}
				if covers(spans, at, until) {
					present++
				}
			}
		}
		if present != 12 {
			continue
		}
		g.Volume = g.volume.text()
		if q.Market != "crypto" {
			g.Value = g.value.text()
		}
		if g.Mixed {
			g.Source = ""
		}
		g.Complete = true
		out = append(out, g.Bar)
	}
	orderBars(out)
	markNoTradeGaps(out, coverage)
	return out
}

// Union sorts and coalesces overlapping or adjoining collection receipts.
func Union(spans []Span) []Span {
	sort.Slice(spans, func(i, j int) bool { return spans[i].From.Before(spans[j].From) })
	out := spans[:0]
	for _, s := range spans {
		if len(out) == 0 || s.From.After(out[len(out)-1].Until) {
			out = append(out, s)
		} else if s.Until.After(out[len(out)-1].Until) {
			out[len(out)-1].Until = s.Until
		}
	}
	return out
}

// ApplyUpbitCoverage proves that missing minutes were empty, using collection
// receipts from the same snapshot as the minute rows.
func ApplyUpbitCoverage(bars []Bar, spans []Span) {
	spans = Union(append([]Span(nil), spans...))
	for i := range bars {
		b := &bars[i]
		if b.Venue == "upbit" && !b.Complete {
			b.Complete = covers(spans, b.At, b.End)
		}
	}
	markNoTradeGaps(bars, spans)
}

func covers(spans []Span, start, end time.Time) bool {
	i := sort.Search(len(spans), func(i int) bool { return spans[i].Until.After(start) })
	return i < len(spans) && !start.Before(spans[i].From) && !end.After(spans[i].Until)
}

func Daily(q Request, rows []Row) []Bar {
	out := make([]Bar, 0, len(rows))
	for _, row := range rows {
		if row.At.Before(q.From) || !row.At.Before(q.Until) {
			continue
		}
		end := dailyEnd(q.Market, dayOf(q.Market, row.At))
		out = append(out, Bar{Row: row, End: end, Complete: prices(row)})
	}
	orderBars(out)
	return out
}

func orderBars(bars []Bar) {
	sort.SliceStable(bars, func(i, j int) bool {
		a, b := bars[i], bars[j]
		if !a.At.Equal(b.At) {
			return a.At.Before(b.At)
		}
		if a.Venue != b.Venue {
			return a.Venue < b.Venue
		}
		return a.Segment < b.Segment
	})
}
