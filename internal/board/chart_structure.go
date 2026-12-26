package board

import (
	"math/big"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// The board's zone and false-breakout rules for a reader that is not a chart
// (MCP chart_structure_until). Nothing here decides a structure: the zones are
// the ones annotationChart draws and the signal is fakeoutSignal.

// StructureZone is one order block or fair-value gap that no bar has touched.
// Prices keep the text of the bars they come from.
type StructureZone struct {
	Bull bool
	// FormedBarAt is the open of the bar that completed the zone, and FormedAt
	// its close.
	FormedBarAt, FormedAt time.Time
	Bottom, Top           string
}

// UntouchedZones are the order blocks (ob-v1) and fair-value gaps (fvg-v1) the
// board draws on bars, closed bars of one series oldest first, that are still
// untouched at cutoff, oldest first. An order block that expired is not one.
func UntouchedZones(market, tf string, cutoff time.Time, bars []chartseries.Bar) (blocks, gaps []StructureZone) {
	if len(bars) == 0 {
		return nil, nil
	}
	q := chartseries.Request{Market: retroMarket(market), TF: tf}
	window := make([]chartBar, len(bars))
	index := make(map[int64]int, len(bars))
	for i, b := range bars {
		var previous *chartseries.Bar
		if i > 0 {
			previous = &bars[i-1]
		}
		window[i] = chartBarFromSeries(q, previous, b)
		index[b.At.Unix()] = i
	}
	v, _ := annotationChart(market, "", tf, cutoff, nil, window)
	d := v.Data
	if d == nil {
		return nil, nil
	}
	zone := func(bull bool, formed int, bottom, top string) StructureZone {
		return StructureZone{Bull: bull, FormedBarAt: bars[formed].At, FormedAt: bars[formed].End, Bottom: bottom, Top: top}
	}
	for i, ob := range d.obBlocks {
		if ob.State != obUntouched {
			continue
		}
		box := bars[index[d.OB[i].T]]
		bottom, top := box.Open, box.Close
		if ob.Bull {
			bottom, top = box.Close, box.Open
		}
		blocks = append(blocks, zone(ob.Bull, index[d.OB[i].EngulfT], bottom, top))
	}
	for _, g := range d.fvgGaps {
		if g.State != fvgUntouched {
			continue
		}
		// The three bars of a gap follow each other.
		first := index[g.From.Unix()]
		a, c := bars[first], bars[first+2]
		bottom, top := c.High, a.Low
		if g.Bull {
			bottom, top = a.High, c.Low
		}
		gaps = append(gaps, zone(g.Bull, first+2, bottom, top))
	}
	return blocks, gaps
}

// FalseBreakoutTest returns the board's false-breakout signal on bars: whether
// bar i went past level with its wick and closed back. bear tests the high
// against a level above the close, else the low against a level below it.
func FalseBreakoutTest(bars []chartseries.Bar) func(i int, bear bool, level *big.Rat) bool {
	window := make([]chartBar, len(bars))
	for i, b := range bars {
		window[i] = chartBar{Known: true, OpenS: b.Open, HighS: b.High, LowS: b.Low, CloseS: b.Close}
	}
	decimals := precisionByBar(window)
	return func(i int, bear bool, level *big.Rat) bool {
		direction := "bull"
		if bear {
			direction = "bear"
		}
		_, _, ok := fakeoutSignal(window[i], direction, level, obTick(decimals[i]))
		return ok
	}
}
