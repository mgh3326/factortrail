package board

import (
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

func TestLiquidityEqualSwingTolerance(t *testing.T) {
	for _, tc := range []struct {
		name, second, third string
		high                bool
		count               int
		outer               string
	}{
		{"equal high at tolerance", "100.1", "", true, 1, "100.1"},
		{"high outside tolerance", "100.1001", "", true, 2, "100.1001"},
		{"equal low at tolerance", "100.1", "", false, 1, "100"},
		{"low outside tolerance", "100.1001", "", false, 2, "100"},
		{"chains do not widen a group", "100.1", "100.2", true, 2, "100.2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var swings []liquiditySwing
			for i, raw := range []string{"100", tc.second, tc.third} {
				if price, ok := exactPrice(raw); ok {
					swings = append(swings, liquiditySwing{price: price, confirmed: practiceBase.Add(time.Duration(i) * time.Hour)})
				}
			}
			levels := liquidityLevels(swings, tc.high)
			if len(levels) != tc.count || exactDecimal(levels[0].price) != tc.outer ||
				levels[0].equal != (len(swings) > tc.count) || (levels[0].equal && !levels[0].from.Equal(swings[len(swings)-1].confirmed)) {
				t.Fatalf("levels = %+v", levels)
			}
		})
	}
}

func TestLiquiditySweepDetection(t *testing.T) {
	for _, tc := range []struct {
		name, high, low, close, side, stop, target string
		filter                                     string
	}{
		{"low wick only", "105", "89", "95", "bull", "89", "110", ""},
		{"high wick only", "111", "95", "105", "bear", "111", "90", ""},
		{"low touch", "105", "90", "95", "", "", "", ""},
		{"high touch", "110", "95", "105", "", "", "", ""},
		{"close on low", "105", "89", "90", "", "", "", ""},
		{"close on high", "111", "95", "110", "", "", "", ""},
		{"close stays below", "105", "89", "89", "", "", "", ""},
		{"close stays above", "111", "95", "111", "", "", "", ""},
		{"ignore provisional low", "105", "89", "95", "", "", "", "provisional"},
		{"low confirmed at signal close is too late", "105", "89", "95", "", "", "", "late"},
		{"ignore partial signal", "105", "89", "95", "", "", "", "partial"},
		{"ignore open signal candle", "105", "89", "95", "", "", "", "open"},
		{"target not yet confirmed", "105", "89", "95", "bull", "89", "", "late-target"},
		{"skip target touched before entry", "110", "89", "95", "bull", "89", "120", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bars := liquidityTestBars([][4]string{
				{"100", "110", "90", "100"},
				{"100", "105", "95", "100"},
				{"100", tc.high, tc.low, tc.close},
			})
			pivots := []chartseries.Pivot{
				{Kind: "low", Price: "90", At: bars[0].At, ConfirmedAt: bars[2].At},
				{Kind: "high", Price: "110", At: bars[0].At, ConfirmedAt: bars[2].At},
				{Kind: "high", Price: "120", At: bars[0].At, ConfirmedAt: bars[2].At},
			}
			now := bars[2].End
			switch tc.filter {
			case "provisional":
				pivots[0].ConfirmedAt = time.Time{}
			case "late":
				pivots[0].ConfirmedAt = now
			case "late-target":
				pivots[1].ConfirmedAt, pivots[2].ConfirmedAt = now, now
			case "open":
				now = now.Add(-time.Second)
			case "partial":
				bars[2].Partial = true
			}
			got := scanLiquidity(bars, pivots, now).sweeps
			if tc.side == "" {
				if len(got) != 0 {
					t.Fatalf("unexpected sweep: %+v", got)
				}
				return
			}
			if len(got) != 1 || got[0].direction() != tc.side || !got[0].at.Equal(bars[2].At) ||
				exactDecimal(got[0].entry) != tc.close || exactDecimal(got[0].stop) != tc.stop || exactDecimal(got[0].target) != tc.target {
				t.Fatalf("sweeps = %+v", got)
			}
		})
	}
}

func liquidityTestBars(candles [][4]string) []chartBar {
	bars := make([]chartBar, 0, len(candles))
	for i, c := range candles {
		bar := practiceTestBar(i, c[1], c[2], c[3])
		bar.OpenS = c[0]
		bars = append(bars, bar)
	}
	return bars
}
