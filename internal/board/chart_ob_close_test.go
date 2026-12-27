package board

import (
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

func krOneHourCloseBars(endAt time.Time) ([]chartBar, []chartseries.Bar) {
	day := time.Date(2026, 1, 5, 9, 0, 0, 0, kst)
	candles := []obCandle{
		{"100", "101", "99", "100.5"},
		{"110", "112", "96", "100"},
		{"99.9", "115", "99", "111"},
		{"112", "114", "111", "113"},
		{"113", "115", "112", "114"},
		{"114", "116", "112", "113"},
		{"110", "112", "99", "101"}, // the 15:00-15:30 bar trades through the block
	}
	chartBars := make([]chartBar, len(candles))
	seriesBars := make([]chartseries.Bar, len(candles))
	for i, c := range candles {
		at := day.Add(time.Duration(i) * time.Hour)
		end := at.Add(time.Hour)
		if i == len(candles)-1 {
			end = endAt
		}
		chartBars[i] = chartBar{At: at, End: end, Known: true, Follows: i > 0,
			OpenS: c[0], HighS: c[1], LowS: c[2], CloseS: c[3]}
		seriesBars[i] = chartseries.Bar{Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR",
			Open: c[0], High: c[1], Low: c[2], Close: c[3]}, End: end, Complete: true, EndsSeries: i == len(candles)-1}
	}
	return chartBars, seriesBars
}

func chartOrderBlocksAt(t *testing.T, bars []chartBar, cutoff time.Time) *chartData {
	t.Helper()
	v := &chartView{Market: "kr", Symbol: "005930", TF: "1h"}
	buildChartData(v, chartInput{bars: bars, step: time.Hour, tf: "1h", now: cutoff})
	if v.Data == nil {
		t.Fatalf("buildChartData returned no data: %v", v.Notes)
	}
	return v.Data
}

func TestShortKRLastBarTouchCountsAtItsEndForBoardAndUntouchedZones(t *testing.T) {
	closeAt := time.Date(2026, 1, 5, 15, 30, 0, 0, kst)
	chartBars, seriesBars := krOneHourCloseBars(closeAt)
	for _, tc := range []struct {
		name      string
		cutoff    time.Time
		untouched bool
	}{
		{name: "one second before close", cutoff: closeAt.Add(-time.Second), untouched: true},
		{name: "at close", cutoff: closeAt, untouched: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := chartOrderBlocksAt(t, chartBars, tc.cutoff)
			if len(data.obBlocks) != 1 {
				t.Fatalf("board blocks = %d, want 1: %+v", len(data.obBlocks), data.obBlocks)
			}
			gotUntouched := data.obBlocks[0].State == obUntouched
			if gotUntouched != tc.untouched {
				t.Fatalf("board block state = %q, untouched %v; want untouched %v", data.obBlocks[0].State, gotUntouched, tc.untouched)
			}
			blocks, _ := UntouchedZones("kr", "1h", tc.cutoff, seriesBars)
			if got := len(blocks) == 1; got != tc.untouched {
				t.Fatalf("UntouchedZones returned %d blocks; want untouched %v", len(blocks), tc.untouched)
			}
		})
	}
}

func TestShortKRLastBarCanCompleteOrderBlockAtItsEnd(t *testing.T) {
	start := time.Date(2026, 1, 5, 14, 0, 0, 0, kst)
	closeAt := start.Add(90 * time.Minute)
	bars := []chartBar{
		{At: start, End: start.Add(time.Hour), Known: true, OpenS: "100", HighS: "114", LowS: "98", CloseS: "110"},
		{At: start.Add(time.Hour), End: closeAt, Known: true, Follows: true, OpenS: "110.1", HighS: "111", LowS: "89", CloseS: "99"},
	}
	if got := chartOrderBlocksAt(t, bars, closeAt.Add(-time.Second)); len(got.OB) != 0 {
		t.Fatalf("order block formed before short bar end: %+v", got.OB)
	}
	got := chartOrderBlocksAt(t, bars, closeAt)
	if len(got.obBlocks) != 1 {
		t.Fatalf("order block at short bar end = %+v", got.obBlocks)
	}
}

func TestOrderBlockWithoutEndKeepsNominalCloseRule(t *testing.T) {
	start := time.Date(2026, 1, 5, 14, 0, 0, 0, kst)
	bars := []chartBar{
		{At: start, Known: true, OpenS: "100", HighS: "114", LowS: "98", CloseS: "110"},
		{At: start.Add(time.Hour), Known: true, Follows: true, OpenS: "110.1", HighS: "111", LowS: "89", CloseS: "99"},
	}
	if got := chartOrderBlocksAt(t, bars, start.Add(2*time.Hour-time.Second)); len(got.OB) != 0 {
		t.Fatalf("order block formed before nominal close: %+v", got.OB)
	}
	if got := chartOrderBlocksAt(t, bars, start.Add(2*time.Hour)); len(got.obBlocks) != 1 {
		t.Fatalf("order block not formed at nominal close: %+v", got.obBlocks)
	}
}
