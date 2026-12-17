package chartseries

import (
	"testing"
	"time"
)

// A provisional pivot stays while the bar after the last closed one is still
// forming: a whole bar on 4h and 12h, and two hours on 1h as before.
func TestProvisionalPivotStaysWhileTheNextBarForms(t *testing.T) {
	base := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		tf          string
		step, after time.Duration
		want        bool
	}{
		{"1h", time.Hour, 90 * time.Minute, true},
		{"1h", time.Hour, 3 * time.Hour, false},
		{"4h", 4 * time.Hour, 3 * time.Hour, true},
		{"4h", 4 * time.Hour, 4 * time.Hour, false},
		{"12h", 12 * time.Hour, 11 * time.Hour, true},
		{"12h", 12 * time.Hour, 12 * time.Hour, false},
	} {
		var bars []Bar
		for i, high := range []string{"10", "12"} {
			at := base.Add(time.Duration(i) * tc.step)
			bars = append(bars, Bar{Row: Row{At: at, Venue: "upbit", Open: "9", High: high, Low: "8", Close: "9"}, End: at.Add(tc.step), Complete: true})
		}
		q := Request{Market: "crypto", TF: tc.tf, From: base, Until: base.Add(48 * time.Hour), AsOf: bars[1].End.Add(tc.after)}
		if got := len(Detect(q, bars).Pivots) != 0; got != tc.want {
			t.Errorf("%s %s after the last close: provisional=%v, want %v", tc.tf, tc.after, got, tc.want)
		}
	}
}
