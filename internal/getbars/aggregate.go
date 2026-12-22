package getbars

import (
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

type aggBar struct {
	Symbol          string
	Start, End      time.Time
	Venue           *string
	SessionSegment  *string
	Open            string
	High            string
	Low             string
	Close           string
	Volume          *string
	Value           *string
	HasValueField   bool
	Source          *string
	SourceMixed     bool
	MinutesExpected int
	MinutesPresent  int
	CoverageReason  *string
}

type aggregation struct {
	bars      []aggBar
	unaligned int
}

func usableMinute(b MinuteBar) bool {
	return b.Open != nil && b.High != nil && b.Low != nil && b.Close != nil
}

func placeMinute(b MinuteBar, market string, size time.Duration) (time.Time, time.Time, string, bool) {
	t := b.Time.UTC()
	if market == "crypto" {
		start := t.Truncate(size)
		return start, start.Add(size), "", true
	}
	if b.SessionSegment == nil || *b.SessionSegment == "" {
		return time.Time{}, time.Time{}, "", false
	}
	segment := *b.SessionSegment
	windowStart, windowEnd, ok := chartseries.BarSessionWindow(market, segment, t)
	if !ok || windowStart.IsZero() || windowEnd.IsZero() {
		return time.Time{}, time.Time{}, "", false
	}
	if t.Before(windowStart) || !t.Before(windowEnd) {
		return time.Time{}, time.Time{}, "", false
	}
	since := t.Sub(windowStart)
	start := windowStart.Add(since - since%size)
	end := start.Add(size)
	if end.After(windowEnd) {
		end = windowEnd
	}
	return start, end, segment, true
}

func aggregateMinutes(symbol string, minutes []MinuteBar, market, tf string) aggregation {
	size := aggregated[tf]
	type groupKey struct {
		venue, segment string
		start          time.Time
	}
	groups := map[groupKey][]MinuteBar{}
	ends := map[groupKey]time.Time{}
	unaligned := 0
	for _, b := range minutes {
		if !usableMinute(b) {
			continue
		}
		start, end, segment, ok := placeMinute(b, market, size)
		if !ok {
			unaligned++
			continue
		}
		venue := ""
		if b.Venue != nil {
			venue = *b.Venue
		}
		key := groupKey{venue: venue, segment: segment, start: start}
		groups[key] = append(groups[key], b)
		ends[key] = end
	}
	out := make([]aggBar, 0, len(groups))
	for key, rows := range groups {
		out = append(out, reduceMinuteGroup(symbol, key.venue, key.segment, key.start, ends[key], rows, market))
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if !a.Start.Equal(b.Start) {
			return a.Start.Before(b.Start)
		}
		if venueOf(a.Venue) != venueOf(b.Venue) {
			return venueOf(a.Venue) < venueOf(b.Venue)
		}
		return segmentOf(a.SessionSegment) < segmentOf(b.SessionSegment)
	})
	return aggregation{bars: out, unaligned: unaligned}
}

func reduceMinuteGroup(symbol, venue, segment string, start, end time.Time, rows []MinuteBar, market string) aggBar {
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].Time.Before(rows[j].Time) })
	first, last := rows[0], rows[len(rows)-1]
	high, low := *first.High, *first.Low
	for _, r := range rows {
		if decimalCompare(*r.High, high) > 0 {
			high = *r.High
		}
		if decimalCompare(*r.Low, low) < 0 {
			low = *r.Low
		}
	}
	volumes := make([]*string, len(rows))
	for i := range rows {
		volumes[i] = rows[i].Volume
	}
	volume := decimalSum(volumes)
	var value *string
	hasValue := market != "crypto"
	if hasValue {
		values := make([]*string, len(rows))
		for i := range rows {
			values[i] = rows[i].Value
		}
		value = decimalSum(values)
	}
	sources := map[string]bool{}
	for _, r := range rows {
		if r.Source == nil {
			sources["\x00nil"] = true
		} else {
			sources[*r.Source] = true
		}
	}
	mixed := len(sources) > 1
	var source *string
	if !mixed {
		source = first.Source
	}
	present := map[int64]bool{}
	for _, r := range rows {
		present[r.Time.UTC().UnixNano()] = true
	}
	var venuePtr, segmentPtr *string
	if venue != "" {
		venuePtr = new(venue)
	}
	if segment != "" {
		segmentPtr = new(segment)
	}
	return aggBar{
		Symbol: symbol, Start: start.UTC(), End: end.UTC(),
		Venue: venuePtr, SessionSegment: segmentPtr,
		Open: *first.Open, High: high, Low: low, Close: *last.Close,
		Volume: volume, Value: value, HasValueField: hasValue,
		Source: source, SourceMixed: mixed,
		MinutesExpected: int(end.Sub(start) / time.Minute), MinutesPresent: len(present),
	}
}

func selectClosed(bars []aggBar, from, until, asOf, loadedUntil time.Time) []aggBar {
	out := make([]aggBar, 0, len(bars))
	for _, bar := range bars {
		if bar.Start.Before(from) || !bar.Start.Before(until) || bar.End.After(asOf) {
			continue
		}
		if !loadedUntil.IsZero() && bar.End.After(loadedUntil) {
			continue
		}
		out = append(out, bar)
	}
	return out
}

func needsCoverage(bar aggBar) bool {
	return bar.MinutesPresent < bar.MinutesExpected
}

func coverageCovers(ranges []CoverageRange, from, until time.Time) bool {
	for _, r := range ranges {
		if !r.From.After(from) && !r.Until.Before(until) {
			return true
		}
	}
	return false
}

func coverReason(bar aggBar, ok bool, ranges []CoverageRange) string {
	if !needsCoverage(bar) {
		return ""
	}
	proven := false
	if ok && bar.Venue != nil && *bar.Venue == "upbit" {
		for _, r := range ranges {
			if !r.From.After(bar.Start) && !bar.End.After(r.Until) {
				proven = true
				break
			}
		}
	}
	if proven {
		return "no_trade_minutes"
	}
	return "collection_unproven"
}

func applyCoverage(bars []aggBar, market string, ranges []CoverageRange, rangesOK bool) {
	if market != "crypto" {
		return
	}
	for i := range bars {
		if reason := coverReason(bars[i], rangesOK, ranges); reason != "" {
			bars[i].CoverageReason = new(reason)
		}
	}
}

func venueOf(v *string) string {
	if v == nil {
		return ""
	}
	return *v
}

func segmentOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
