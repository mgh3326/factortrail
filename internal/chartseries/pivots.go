package chartseries

import (
	"math/big"
	"slices"
	"sort"
	"time"
)

type Pivot struct {
	Kind, Price, Venue, Segment string
	At, ConfirmedAt             time.Time // zero confirmation is provisional
}

type Detection struct {
	Pivots              []Pivot
	Missing, Incomplete bool
	CalendarUnknown     bool
}

type pivotBar struct {
	Bar
	high, low *big.Rat
}

func (b pivotBar) usable() bool {
	return b.Complete && b.high != nil && b.low != nil
}

// PivotWidth is how many bars on each side confirm a pivot of the chart.
const PivotWidth = 2

// Detect applies hk 8830 to the same series read for the chart. Neighbours
// may come from outside the visible window.
func Detect(q Request, bars []Bar) Detection {
	return detect(q, bars, PivotWidth)
}

// ConfirmedPivots are the confirmed pivots of Detect's rule with width bars on
// each side: a strict extreme of 2*width+1 complete bars that follow each
// other. With PivotWidth they are Detect's own.
func ConfirmedPivots(q Request, bars []Bar, width int) []Pivot {
	if width < 1 {
		return nil
	}
	return slices.DeleteFunc(detect(q, bars, width).Pivots, func(p Pivot) bool { return p.ConfirmedAt.IsZero() })
}

func detect(q Request, bars []Bar, width int) Detection {
	var out Detection
	var confirmed, provisional []Pivot
	series := make(map[seriesKey][]pivotBar)
	visible := func(b pivotBar) bool {
		if q.TF == "1d" {
			day := dayOf(q.Market, b.At)
			y, m, d := q.From.Date()
			first := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
			y, m, d = q.Until.Date()
			until := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
			return !day.Before(first) && day.Before(until)
		}
		return !b.At.Before(q.From) && b.At.Before(q.Until)
	}
	for _, b := range bars {
		if q.TF == "1d" && q.Market != "crypto" && regularClose(q.Market, dayOf(q.Market, b.At)) < 0 {
			out.CalendarUnknown = true
		}
		if b.End.IsZero() || b.End.After(q.AsOf) {
			continue
		}
		h, _ := new(big.Rat).SetString(b.High)
		l, _ := new(big.Rat).SetString(b.Low)
		key := seriesKey{b.Venue, b.Segment}
		series[key] = append(series[key], pivotBar{b, h, l})
	}
	follows := func(a, b pivotBar) bool {
		return Consecutive(q, a.Bar, b.Bar)
	}
	appendPivot := func(dst []Pivot, b pivotBar, kind, price string, end time.Time) []Pivot {
		if visible(b) {
			dst = append(dst, Pivot{kind, price, b.Venue, b.Segment, b.At, end})
		}
		return dst
	}
	for _, rows := range series {
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].At.Before(rows[j].At) })
		for i := 1; i < len(rows); i++ {
			before := rows[i-1]
			out.Missing = out.Missing || visible(before) && !before.EndsSeries && !follows(before, rows[i])
		}
		for i := width; i+width < len(rows); i++ {
			centre := rows[i]
			if !visible(centre) {
				continue
			}
			window := rows[i-width : i+width+1]
			contiguous, complete := true, true
			for j, b := range window {
				complete = complete && b.usable()
				contiguous = contiguous && (j == 0 || follows(window[j-1], b))
			}
			if !contiguous {
				continue
			}
			if !complete {
				out.Incomplete = true
				continue
			}
			high, low := true, true
			for j, b := range window {
				if j != width {
					high = high && centre.high.Cmp(b.high) > 0
					low = low && centre.low.Cmp(b.low) < 0
				}
			}
			if high {
				confirmed = appendPivot(confirmed, centre, "high", centre.High, window[2*width].End)
			}
			if low {
				confirmed = appendPivot(confirmed, centre, "low", centre.Low, window[2*width].End)
			}
		}
		if len(rows) < 2 {
			continue
		}
		last, prev := rows[len(rows)-1], rows[len(rows)-2]
		// The candidate stays while the bar after the last one is still forming:
		// two hours for 1h bars, and a whole bar for longer ones.
		live := q.TF == "1d" || !last.EndsSeries && q.AsOf.Sub(last.End) < max(2*time.Hour, last.End.Sub(last.At))
		if live && follows(prev, last) && prev.usable() && last.usable() {
			switch prev.high.Cmp(last.high) {
			case -1:
				provisional = appendPivot(provisional, last, "high", last.High, time.Time{})
			case 1:
				provisional = appendPivot(provisional, prev, "high", prev.High, time.Time{})
			}
			switch prev.low.Cmp(last.low) {
			case -1:
				provisional = appendPivot(provisional, prev, "low", prev.Low, time.Time{})
			case 1:
				provisional = appendPivot(provisional, last, "low", last.Low, time.Time{})
			}
		}
	}
	for _, rows := range [][]Pivot{confirmed, provisional} {
		sort.Slice(rows, func(i, j int) bool {
			a, b := rows[i], rows[j]
			if !a.At.Equal(b.At) {
				return a.At.Before(b.At)
			}
			if a.Venue != b.Venue {
				return a.Venue < b.Venue
			}
			if a.Segment != b.Segment {
				return a.Segment < b.Segment
			}
			return a.Kind < b.Kind
		})
	}
	out.Pivots = append(confirmed, provisional...)
	return out
}
