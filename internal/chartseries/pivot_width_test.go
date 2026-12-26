package chartseries

import (
	"slices"
	"strconv"
	"testing"
	"time"
)

func TestConfirmedPivotsWidth(t *testing.T) {
	start := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	highs := []int{10, 11, 15, 12, 13, 20, 14, 13, 12, 11}
	var bars []Bar
	for i, h := range highs {
		at := start.Add(time.Duration(i) * time.Hour)
		bars = append(bars, Bar{Row: Row{At: at, Venue: "upbit", Open: "9", High: strconv.Itoa(h), Low: "5", Close: "9"}, End: at.Add(time.Hour), Complete: true})
	}
	end := bars[len(bars)-1].End
	q := Request{Market: "crypto", TF: "1h", From: start, Until: end, AsOf: end}
	for width, want := range map[int][]string{0: nil, 1: {"15", "20"}, 2: {"15", "20"}, 3: {"20"}, 5: nil} {
		var got []string
		for _, p := range ConfirmedPivots(q, bars, width) {
			got = append(got, p.Price)
			if i := int(p.At.Sub(start) / time.Hour); !p.ConfirmedAt.Equal(bars[i+width].End) {
				t.Errorf("width %d: %s confirmed at %s", width, p.Price, p.ConfirmedAt)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("width %d: pivots %v, want %v", width, got, want)
		}
	}
}

func TestConsecutiveWeeks(t *testing.T) {
	day := func(month time.Month, d int) time.Time { return time.Date(2026, month, d, 0, 0, 0, 0, time.UTC) }
	week := func(market string, monday time.Time) Bar {
		first := DailyEndAfter(market, monday)
		out := Bar{Row: Row{At: first.Add(-6 * time.Hour)}, End: first}
		for end := first; end.Before(monday.AddDate(0, 0, 7)); end = DailyEndAfter(market, end) {
			out.End = end
		}
		return out
	}
	for _, market := range []string{"kr", "us"} {
		q := Request{Market: market, TF: "1w"}
		a, b, c := week(market, day(11, 2)), week(market, day(11, 9)), week(market, day(11, 16))
		if !Consecutive(q, a, b) || Consecutive(q, a, c) || Consecutive(q, b, a) {
			t.Errorf("%s: next %v, skipped %v, back %v", market, Consecutive(q, a, b), Consecutive(q, a, c), Consecutive(q, b, a))
		}
	}
	q := Request{Market: "crypto", TF: "1w"}
	a, b := Bar{Row: Row{At: day(11, 2)}, End: day(11, 9)}, Bar{Row: Row{At: day(11, 9)}, End: day(11, 16)}
	if !Consecutive(q, a, b) || Consecutive(q, b, a) {
		t.Error("crypto weeks do not follow by their ends")
	}
}
