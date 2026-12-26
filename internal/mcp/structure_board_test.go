package mcp

import (
	"encoding/json"
	"math/big"
	"slices"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

func samePrice(t *testing.T, a, b string) bool {
	t.Helper()
	x, okX := new(big.Rat).SetString(a)
	y, okY := new(big.Rat).SetString(b)
	if !okX || !okY {
		t.Fatalf("prices %q and %q are not decimals", a, b)
	}
	return x.Cmp(y) == 0
}

// krSessionBars are KRX regular-session bars: two 4h bars, or one, a day.
func krSessionBars(days []time.Time, tf string) []chartseries.Bar {
	var out []chartseries.Bar
	prices := walkPrices(7, 2*len(days), "")
	add := func(p [4]string, at, end time.Time, segment string, last bool) {
		out = append(out, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "KRX", Segment: segment, Open: p[0], High: p[1], Low: p[2], Close: p[3], Volume: "10"},
			End: end, Complete: true, EndsSeries: last,
		})
	}
	for i, day := range days {
		if tf == "4h" {
			add(prices[2*i], day, day.Add(4*time.Hour), "KRX_REGULAR", false)
			add(prices[2*i+1], day.Add(4*time.Hour), day.Add(390*time.Minute), "KRX_REGULAR", true)
			continue
		}
		midnight := day.Add(-9 * time.Hour)
		add(prices[i], midnight, chartseries.DailyEndAfter("kr", midnight), "", false)
	}
	return out
}

// TestChartStructureUntilAgreesWithChartAnnotations: on the same bars the two
// tools name the same newest pivots, untouched zones and broken levels, and
// every fakeout is a false breakout the board lists. The rows hold equal highs
// and lows, and one series has holes, where ft-structure-v1 differed.
func TestChartStructureUntilAgreesWithChartAnnotations(t *testing.T) {
	const n = 340
	start := structStart
	end := start.Add(n * time.Hour)
	hours := klinesOf(start, time.Hour, walkPrices(11, n, "")...)
	holed := slices.Clone(hours)
	for i := n - 5; i > 0; i -= 17 {
		holed = slices.Delete(holed, i, i+1)
	}
	days := klinesOf(end.Truncate(24*time.Hour).Add(-60*24*time.Hour), 24*time.Hour, walkPrices(13, 60, "")...)
	binance := func(rows []binancepublic.Kline) func(*testing.T) *retroServer {
		return func(t *testing.T) *retroServer {
			monday := mondayUTC(end)
			return predServer(t, Options{Predictions: &memStore{}, Klines: &structureKlines{rows: map[string][]binancepublic.Kline{
				"1h": rows, "1d": days, "1w": klinesOf(monday.Add(-structureWeek), structureWeek, barRow("1", "2", "1", "1")),
			}}})
		}
	}
	krOpens := krDays(11, 2, 3, 4, 5, 6, 9, 10, 11, 12, 13)
	kr := func(bars []chartseries.Bar) func(*testing.T) *retroServer {
		return func(t *testing.T) *retroServer { return krServer(t, bars) }
	}
	kr1h, kr4h, kr1d := krHours(krOpens, 5), krSessionBars(krOpens, "4h"), krSessionBars(krOpens, "1d")
	for _, tc := range []struct {
		name, symbol, tf string
		cutoff           time.Time
		server           func(*testing.T) *retroServer
		noPivots         bool
	}{
		{name: "binance 1h", symbol: "BINANCE:BTCUSDT", tf: "1h", cutoff: end, server: binance(hours)},
		{name: "binance 1h with holes", symbol: "BINANCE:BTCUSDT", tf: "1h", cutoff: end, server: binance(holed)},
		{name: "binance 1d", symbol: "BINANCE:BTCUSDT", tf: "1d", cutoff: days[len(days)-1].Close, server: binance(hours)},
		{name: "kr 1h", symbol: "KRX:005930", tf: "1h", cutoff: kr1h[len(kr1h)-1].End, server: kr(kr1h)},
		// Two bars a session never hold a pivot's five.
		{name: "kr 4h", symbol: "KRX:005930", tf: "4h", cutoff: kr4h[len(kr4h)-1].End, server: kr(kr4h), noPivots: true},
		{name: "kr 1d", symbol: "KRX:005930", tf: "1d", cutoff: kr1d[len(kr1d)-1].End, server: kr(kr1d)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			annotationsNow(t, tc.cutoff)
			args := map[string]any{"symbol": tc.symbol, "tf": tc.tf, "cutoff": tc.cutoff.Format(time.RFC3339)}
			s := tc.server(t)
			tr := s.call(t, "chart_structure_until", args)
			if tr.IsError {
				t.Fatalf("tool error: %s", tr.text())
			}
			var got structureUntilOut
			if err := json.Unmarshal(tr.StructuredContent, &got); err != nil {
				t.Fatal(err)
			}
			args["limit"] = 50
			drawn, _ := callAnnotations(t, s, args)

			levels := func(kind string, side []structureLevelOut) {
				var want []board.AnnotationPivot
				for _, p := range drawn.Pivots {
					if p.Kind == kind && len(want) < maxMaxLevels {
						want = append(want, p)
					}
				}
				slices.Reverse(want)
				if len(side) != len(want) || (len(want) == 0) != tc.noPivots {
					t.Fatalf("%s levels = %+v, board draws %+v", kind, side, want)
				}
				for i, p := range want {
					lv := side[i]
					if !lv.PivotTime.Equal(p.BarTime.UTC) || !lv.ConfirmedAt.Equal(p.ConfirmedAt.UTC) || !samePrice(t, lv.Price, p.Price) || lv.Broken != p.ClosedBeyond {
						t.Errorf("%s level %d = %+v, board draws %+v", kind, i, lv, p)
					}
				}
			}
			levels("high", got.Levels.Resistance)
			levels("low", got.Levels.Support)

			type zone struct {
				formed      time.Time
				bottom, top string
			}
			zones := func(name string, side []structureZoneOut, want []zone) {
				want = want[:min(len(want), structureZonesPerSide)]
				slices.Reverse(want)
				if len(side) != len(want) {
					t.Fatalf("%s = %+v, board draws %+v", name, side, want)
				}
				for i, w := range want {
					if !side[i].FormedBarOpenAt.Equal(w.formed) || !samePrice(t, side[i].ZoneLo, w.bottom) || !samePrice(t, side[i].ZoneHi, w.top) {
						t.Errorf("%s %d = %+v, board draws %+v", name, i, side[i], w)
					}
				}
			}
			blocks, gaps := map[string][]zone{}, map[string][]zone{}
			for _, ob := range drawn.OrderBlocks {
				if ob.State == "untouched" {
					blocks[ob.Side] = append(blocks[ob.Side], zone{ob.EngulfBarTime.UTC, ob.Bottom, ob.Top})
				}
			}
			formedBar := map[time.Time]time.Time{}
			for _, z := range slices.Concat(got.Gaps.Bullish, got.Gaps.Bearish) {
				formedBar[z.FormedAt.UTC()] = z.FormedBarOpenAt
			}
			for _, g := range drawn.FairValueGaps {
				if g.State == "untouched" {
					gaps[g.Side] = append(gaps[g.Side], zone{formedBar[g.ConfirmedAt.UTC], g.Bottom, g.Top})
				}
			}
			zones("bullish blocks", got.OrderBlocks.Bullish, blocks["bull"])
			zones("bearish blocks", got.OrderBlocks.Bearish, blocks["bear"])
			zones("bullish gaps", got.Gaps.Bullish, gaps["bull"])
			zones("bearish gaps", got.Gaps.Bearish, gaps["bear"])

			if len(drawn.FalseBreakouts) < drawn.FalseBreakoutsTotal && len(got.Fakeouts) > 0 {
				oldest := drawn.FalseBreakouts[len(drawn.FalseBreakouts)-1].BarTime.UTC
				got.Fakeouts = slices.DeleteFunc(got.Fakeouts, func(f structureFakeoutOut) bool { return f.BarTime.Before(oldest) })
			}
			for _, f := range got.Fakeouts {
				direction := map[string]string{"resistance": "bear", "support": "bull"}[f.Side]
				if !slices.ContainsFunc(drawn.FalseBreakouts, func(b board.AnnotationFalseBreakout) bool {
					return b.BarTime.UTC.Equal(f.BarTime) && b.Direction == direction &&
						slices.ContainsFunc(b.Structures, func(s board.AnnotationStructure) bool {
							return s.Type == "pivot" && samePrice(t, s.Price, f.Level)
						})
				}) {
					t.Errorf("fakeout %+v is no false breakout of the board", f)
				}
			}
			t.Logf("%d fakeouts, blocks %d, gaps %d", len(got.Fakeouts), len(blocks["bull"])+len(blocks["bear"]), len(gaps["bull"])+len(gaps["bear"]))
		})
	}
}
