package board

import (
	"context"
	"math"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

func TestChartFVGBoxAndHistoryRender(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	at := func(i int) int64 { return start.Add(time.Duration(i) * time.Hour).Unix() }
	candles := []obCandle{
		{"10", "11", "9", "10"},
		{"10", "11", "9", "10"},
		{"10", "11", "7", "10"}, // confirmed swing before b1
		{"10", "11", "9", "10"},
		{"10", "11", "9", "10"},
		fvgA[0], fvgA[1], fvgA[2],
		{"14.5", "15", "11.6", "13"},
		{"13", "14", "11.4", "13"},
		{"13", "14", "10.7", "10.8"},
		{"10.8", "11.2", "10", "10.5"},
		{"10.5", "11", "10", "10.5"},
	}
	up := newChartUpstream(t)
	var rows []string
	for i, b := range candles {
		// Use whole-won prices while preserving the detector fixture's ratios.
		for j, price := range b {
			b[j] = new(big.Rat).Mul(rat(t, price), big.NewRat(10, 1)).FloatString(0)
		}
		rows = append(rows, chartBarJSON(time.Unix(at(i), 0), b[0], b[1], b[2], b[3], ""))
	}
	up.bars = "[" + strings.Join(rows, ",") + "]"
	h := chartHandler(t, up)
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	d := chartJSON(t, body)
	var gap jFVG
	for _, candidate := range d.FVG {
		if candidate.T == at(5) {
			gap = candidate
			break
		}
	}
	if gap.Rule != fvgRule || !gap.Bull || gap.ConfirmedT != at(8) || gap.FlipT == nil ||
		*gap.FlipT != at(10) || gap.ToT != at(11) || gap.State != "inverted_retest" {
		t.Fatalf("box geometry or state: %+v", gap)
	}
	if gap.Top != "120" || gap.Mid != "115" || gap.Bottom != "110" || gap.Stop != "70" ||
		gap.TopY != 120 || gap.MidY != 115 || gap.BottomY != 110 || gap.WidthPct == nil ||
		math.Abs(*gap.WidthPct-2.0/23) > 1e-12 {
		t.Fatalf("box prices, confirmed swing stop or width: %+v", gap)
	}
	if gap.First["touched_top"] != at(8) || gap.First["touched_mid"] != at(9) ||
		gap.First["touched_bottom"] != at(10) || gap.First["closed_through"] != at(10) ||
		gap.First["inverted_retest"] != at(11) {
		t.Fatalf("first contact times: %+v", gap.First)
	}
	requireText(t, body,
		`class="chart-fvg-toggle" checked> FVG`,
		`<tr data-fvg="bull"><th scope="row">상승</th><td>01-02 17:00 KST</td><td>120</td><td>115</td><td>110</td>`,
		"8.69565217%</td><td>70</td><td>반대편 재접촉",
		"상단 접촉 · 01-02 17:00 KST", "중간 접촉 · 01-02 18:00 KST",
		"하단 접촉 · 01-02 19:00 KST", "종가 이탈 · 01-02 19:00 KST",
		"반대편 재접촉 · 01-02 20:00 KST")
	if gap.T1 != "150" || gap.T1Y != 150 {
		t.Fatalf("FVG T1 = %q / %v", gap.T1, gap.T1Y)
	}
	requireText(t, body, "<th scope=\"col\">T1</th>", "반대편 재접촉 · 01-02 20:00 KST</div></td><td>150</td>")

	r := httptestGet(h, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h")
	requireText(t, r.Body.String(), `data-fvg=\"bull\"`, `"fvg":[{"rule":"fvg-v1"`)
}

func TestChartFVGUsesActualBarCloseAndExcludesSessionBoundaries(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	for _, boundary := range []bool{false, true} {
		name := "short close"
		if boundary {
			name = "session boundary"
		}
		t.Run(name, func(t *testing.T) {
			src := testChartSource(func(_ context.Context, _ chartseries.Request) (chartseries.Result, error) {
				out := chartseries.Result{Source: chartseries.Database}
				for i, c := range fvgA {
					at := start.Add(time.Duration(i) * time.Hour)
					end := at.Add(time.Hour)
					if i == 2 {
						end = at.Add(30 * time.Minute)
					}
					out.Bars = append(out.Bars, chartseries.Bar{
						Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR",
							Open: c[0], High: c[1], Low: c[2], Close: c[3]},
						End: end, Complete: true, EndsSeries: i == 2 || boundary && i == 1,
					})
				}
				return out, nil
			})
			h := chartHandler(t, newChartUpstream(t), WithChart(src))
			body := request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK)
			d := chartJSON(t, body)
			if boundary {
				if len(d.FVG) != 0 {
					t.Fatalf("gap across a session boundary: %+v", d.FVG)
				}
			} else if len(d.FVG) != 1 || d.FVG[0].ConfirmedT != start.Add(150*time.Minute).Unix() ||
				d.FVG[0].ToT != d.LastT || d.FVG[0].FlipT != nil {
				t.Fatalf("want one live FVG at the short session close: %+v", d.FVG)
			}
		})
	}
}

func TestChartFVGTouchedKeysAndLabelsUsePricePosition(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	at := func(i int) time.Time { return start.Add(time.Duration(i) * time.Hour) }
	for _, tc := range []struct {
		name         string
		candles      []obCandle
		keys, labels [3]string
	}{
		{"bull", append(append([]obCandle{}, fvgA...),
			obCandle{"14.5", "15", "12", "13"}, obCandle{"13", "14", "11.5", "13"},
			obCandle{"13", "14", "11", "11"}),
			[3]string{"touched_top", "touched_mid", "touched_bottom"},
			[3]string{"상단 접촉", "중간 접촉", "하단 접촉"}},
		{"bear", []obCandle{{"20", "21", "19", "19.5"}, {"19.5", "19.6", "15", "15.2"},
			{"15.2", "17", "14", "16"}, {"16", "17", "15", "16"}, {"16", "18", "15", "17"},
			{"17", "19", "16", "18"}},
			[3]string{"touched_bottom", "touched_mid", "touched_top"},
			[3]string{"하단 접촉", "중간 접촉", "상단 접촉"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			up := newChartUpstream(t)
			var rows []string
			for i, c := range tc.candles {
				rows = append(rows, chartBarJSON(at(i), c[0], c[1], c[2], c[3], ""))
			}
			for i, key := range tc.keys {
				up.bars = "[" + strings.Join(rows[:4+i], ",") + "]"
				// Create a fresh handler so the prior chart read cannot be served from its cache.
				h := chartHandler(t, up)
				body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
				d := chartJSON(t, body)
				if len(d.FVG) == 0 || d.FVG[0].T != at(0).Unix() {
					t.Fatalf("touch %d: missing original gap in %+v", i, d.FVG)
				}
				gap := d.FVG[0]
				if gap.State != key {
					t.Errorf("touch %d: state = %s, want %s", i, gap.State, key)
				}
				for j := 0; j <= i; j++ {
					touchAt := at(3 + j)
					if gap.First[tc.keys[j]] != touchAt.Unix() {
						t.Errorf("touch %d: first = %v, want %s at %s", i, gap.First, tc.keys[j], touchAt)
					}
					requireText(t, body, tc.labels[j]+" · "+touchAt.In(kst).Format("01-02 15:04")+" KST")
				}
				requireText(t, body, "<td>"+tc.labels[i])
			}
		})
	}
}
