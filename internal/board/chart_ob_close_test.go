package board

import (
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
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
	if formed := got.obBlocks[0].FormedAt; !formed.Equal(closeAt) {
		t.Fatalf("order block FormedAt = %s, want %s", formed.In(kst), closeAt.In(kst))
	}
	if formedT := got.OB[0].FormedT; formedT != closeAt.Unix() {
		t.Fatalf("order block FormedT = %s, want %s", time.Unix(formedT, 0).In(kst), closeAt.In(kst))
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

func TestShortEngulfingBarKeepsPivotConfirmedAtItsNominalCloseUsable(t *testing.T) {
	start := time.Date(2026, 1, 5, 12, 0, 0, 0, kst)
	closeAt := start.Add(3*time.Hour + 30*time.Minute)
	bar := func(slot int, end time.Time, open, high, low, closePrice string) chartBar {
		at := start.Add(time.Duration(slot) * time.Hour)
		return chartBar{At: at, End: end, Known: true, Follows: slot > 0,
			OpenS: open, HighS: high, LowS: low, CloseS: closePrice}
	}
	bars := []chartBar{
		bar(0, start.Add(time.Hour), "100", "106", "98", "101"),
		bar(1, start.Add(2*time.Hour), "101", "104", "99", "102"),
		bar(2, start.Add(3*time.Hour), "100", "105", "97", "110"),
		bar(3, closeAt, "110.1", "114", "98", "99"),
	}
	confirmedAt := start.Add(4 * time.Hour) // nominal 16:00 close of the short 15:00 bar
	pivot := func(kind autotrader.PivotRowKind, slot int, price string) autotrader.PivotRow {
		at := start.Add(time.Duration(slot) * time.Hour)
		confirmed := confirmedAt
		p := price
		return autotrader.PivotRow{BarTime: at, ConfirmedAt: &confirmed, Currency: "KRW", Kind: kind, Price: &p}
	}
	v := &chartView{Market: "kr", Symbol: "005930", TF: "1h"}
	buildChartData(v, chartInput{bars: bars, pivots: []autotrader.PivotRow{
		pivot("high", 0, "104"), pivot("low", 1, "99"), pivot("high", 2, "105"),
	}, step: time.Hour, tf: "1h", now: closeAt})
	if v.Data == nil || len(v.Data.obBlocks) != 1 {
		t.Fatalf("order blocks = %+v, want one", v.Data)
	}
	ob := v.Data.obBlocks[0]
	if !ob.FormedAt.Equal(closeAt) {
		t.Fatalf("FormedAt = %s, want %s", ob.FormedAt.In(kst), closeAt.In(kst))
	}
	if ob.T1 == nil || ob.T1.RatString() != "99" || !ob.Swept || !ob.AtChannel {
		t.Fatalf("T1/Swept/AtChannel = %v/%v/%v, want 99/true/true", ob.T1, ob.Swept, ob.AtChannel)
	}
	if got := v.Data.Pivots[0].confirmedAt; !got.Equal(confirmedAt) {
		t.Fatalf("displayed pivot confirmation = %s, want nominal %s", got.In(kst), confirmedAt.In(kst))
	}
}
