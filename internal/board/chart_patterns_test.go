package board

import (
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// patternFixtures returns matching chart bars and chartseries bars for a
// double top: H1 100 at slot 2, neckline 88 at slot 5, H2 101 at slot 8.
func patternFixtures(t *testing.T) ([]chartBar, []chartseries.Bar, []chartseries.Pivot) {
	t.Helper()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	candles := [][4]string{ // high, low, close, volume
		{"90", "88", "89", "1"}, {"95", "89", "94", "1"}, {"100", "94", "99", "1"},
		{"97", "91", "95", "1"}, {"94", "89", "92", "1"}, {"92", "88", "90", "1"},
		{"96", "90", "95", "1"}, {"99", "94", "98", "1"}, {"101", "96", "100", "1"},
		{"100", "95", "98", "1"}, {"99", "93", "96", "1"}, {"98", "91", "95", "1"},
	}
	bars := make([]chartBar, 0, len(candles))
	series := make([]chartseries.Bar, 0, len(candles))
	for i, c := range candles {
		at := base.Add(time.Duration(i) * time.Hour)
		end := at.Add(time.Hour)
		bars = append(bars, chartBar{At: at, End: end, Known: true,
			OpenS: "1", HighS: c[0], LowS: c[1], CloseS: c[2], VolumeS: c[3]})
		series = append(series, chartseries.Bar{
			Row:      chartseries.Row{At: at, High: c[0], Low: c[1], Close: c[2], Volume: c[3], Venue: "upbit"},
			End:      end,
			Complete: true,
		})
	}
	pivots := []chartseries.Pivot{
		{Kind: "high", Price: "100", Venue: "upbit", At: base.Add(2 * time.Hour), ConfirmedAt: base.Add(5 * time.Hour)},
		{Kind: "low", Price: "88", Venue: "upbit", At: base.Add(5 * time.Hour), ConfirmedAt: base.Add(8 * time.Hour)},
		{Kind: "high", Price: "101", Venue: "upbit", At: base.Add(8 * time.Hour), ConfirmedAt: base.Add(11 * time.Hour)},
	}
	return bars, series, pivots
}

func TestChartPatternOverlayAndRows(t *testing.T) {
	bars, series, pivots := patternFixtures(t)
	base := bars[0].At
	pats := chartseries.DetectPatterns(bars[len(bars)-1].End, series, pivots)
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	buildChartData(v, chartInput{bars: bars, patterns: pats,
		continuous: true, step: time.Hour, tf: "1h", now: bars[len(bars)-1].End})
	if len(v.Data.Patterns) != 2 {
		t.Fatalf("patterns = %+v, want the double top and the rejected cup on its rims", v.Data.Patterns)
	}
	var j jPattern
	for _, p := range v.Data.Patterns {
		if p.Kind == chartseries.PatternDoubleTop {
			j = p
		}
	}
	if j.Kind != chartseries.PatternDoubleTop || j.State != chartseries.PatForming || j.Rule != chartseries.PatternRule {
		t.Fatalf("pattern = %+v", j)
	}
	if j.Neck != "88" || j.NeckT != base.Add(5*time.Hour).Unix() || j.ToT != base.Add(11*time.Hour).Unix() {
		t.Errorf("neckline %s from %d to %d, want 88 over slots 5..11", j.Neck, j.NeckT, j.ToT)
	}
	// The formed badge sits at the confirmation bar of the second high.
	if j.BadgeT != base.Add(10*time.Hour).Unix() {
		t.Errorf("badge at %d, want the slot-10 bar %d", j.BadgeT, base.Add(10*time.Hour).Unix())
	}
	if len(v.PatternRows) != 2 || v.PatternRows[0].Kind != "이중 천장" {
		t.Fatalf("rows = %+v, want the double top first (newest anchor)", v.PatternRows)
	}
	row := v.PatternRows[0]
	if row.Kind != "이중 천장" || row.State != "형성 중(넥라인 미접촉)" || row.Neck != "88" {
		t.Fatalf("row = %+v", row)
	}
	if row.Anchors != "고점 100 · 저점 88 · 고점 101" {
		t.Errorf("anchors %q, want the three pivots", row.Anchors)
	}
}
