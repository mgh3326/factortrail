package board

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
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

func TestLiquidityPracticeOutcome(t *testing.T) {
	signal := [4]string{"100", "106", "95", "100"}
	for _, tc := range []struct {
		name, event, first, second, total string
		future                            [][4]string
		deadline                          int
		ambiguous                         bool
	}{
		{"signal wick cannot stop close entry", "pending", "", "", "0.00", nil, 3, false},
		{"stop and target touched", "stopped", "-0.50", "-0.50", "-1.00",
			[][4]string{{"101", "110", "95", "107"}}, 4, true},
		{"gap through stop", "stopped", "-0.70", "-0.70", "-1.40",
			[][4]string{{"93", "112", "91", "100"}}, 4, false},
		{"target then next bar break even touch", "tp1_then_stop", "1.00", "0.00", "1.00",
			[][4]string{{"103", "110", "101", "109"}, {"109", "111", "100", "107"}}, 4, false},
		{"target then gap through break even", "tp1_then_stop", "1.00", "-0.20", "0.80",
			[][4]string{{"103", "110", "101", "109"}, {"98", "108", "96", "103"}}, 4, false},
		{"target gap precedes stop touch", "tp1_then_stop", "1.20", "0.00", "1.20",
			[][4]string{{"112", "115", "95", "101"}}, 4, false},
		{"target then close proves break even touch", "tp1_then_stop", "1.00", "0.00", "1.00",
			[][4]string{{"103", "110", "99", "99"}}, 4, false},
		{"target and break even wick order unknown", "unresolved", "1.00", "", "1.00",
			[][4]string{{"103", "110", "99", "105"}}, 4, false},
		{"no target by deadline exits both at close", "deadline_exit", "0.40", "0.40", "0.80",
			[][4]string{{"102", "105", "99", "104"}, {"104", "113", "97", "110"}}, 1, false},
		{"target on deadline exits remainder at close", "deadline_exit", "1.00", "0.40", "1.40",
			[][4]string{{"103", "110", "101", "104"}}, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, direction := range []string{"bull", "bear"} {
				bars := liquidityTestBars(append([][4]string{signal}, tc.future...))
				row := predictions.PracticeRow{Kind: predictions.PracticeLiquiditySweep, Market: "upbit", TF: "1h",
					CursorAt: bars[0].At, Direction: direction, Stop: "95", Target: "110", Deadline: tc.deadline,
					Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "97"}, Entry: "100"}}
				if direction == "bear" {
					mirror := func(raw string) string {
						price, _ := exactPrice(raw)
						return exactDecimal(new(big.Rat).Sub(big.NewRat(200, 1), price))
					}
					row.Stop, row.Target, row.Fakeout.Boundary.Price = "105", "90", "103"
					for i := range bars {
						b := &bars[i]
						b.OpenS, b.HighS, b.LowS, b.CloseS = mirror(b.OpenS), mirror(b.LowS), mirror(b.HighS), mirror(b.CloseS)
					}
				}
				got := observeFakeout(row, bars, bars[len(bars)-1].End)
				if got.Event.Key != tc.event || got.Entry != "100" || got.First.R != tc.first ||
					got.Second.R != tc.second || got.R != tc.total || got.Ambiguous != tc.ambiguous {
					t.Errorf("%s: got %+v", direction, got)
				}
			}
		})
	}
}

func TestLiquidityBoardAndPracticeRender(t *testing.T) {
	for _, tf := range chartTimeframes {
		t.Run(tf.TF, func(t *testing.T) {
			candles := [][4]string{
				{"100", "105", "95", "100"}, {"100", "108", "94", "100"},
				{"100", "110", "92", "100"}, {"100", "107", "94", "100"},
				{"100", "106", "95", "100"}, {"100", "105", "92.05", "100"},
				{"100", "104", "94", "100"}, {"100", "103", "95", "100"},
				{"100", "106", "90", "96"}, {"100", "110", "97", "106"},
				{"106", "108", "96", "106"},
			}
			source := practiceChartSource{}
			for i, c := range candles {
				at := practiceBase.Add(time.Duration(i) * tf.Step)
				source = append(source, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit",
					Open: c[0], High: c[1], Low: c[2], Close: c[3]}, End: at.Add(tf.Step), Complete: true})
			}
			nowFunc = func() time.Time { return source[len(source)-1].End }
			t.Cleanup(func() { nowFunc = time.Now })
			mem := &practiceMemory{}
			handler, err := New(&fixture{}, WithChart(source), WithChartPractice(mem), WithCriteria(&boardCriteriaMemory{}))
			if err != nil {
				t.Fatal(err)
			}
			h := withOperator(handler, "op@example.com")
			live := request(t, h, http.MethodGet, chartLink("upbit", "KRW-BTC", tf.TF), false, http.StatusOK)
			requireText(t, live, "chart-liquidity-toggle", "유동성 스윕")
			if marks := chartJSON(t, live).Sweeps; len(marks) != 1 || !marks[0].Bull || marks[0].T != source[8].At.Unix() {
				t.Fatalf("live sweep mismatch: %+v", marks)
			}
			replayAt := func(i int) string {
				return practiceURL("upbit", "KRW-BTC", tf.TF, strconv.FormatInt(source[i].At.Unix(), 10), 0)
			}
			before := request(t, h, http.MethodGet, replayAt(7), false, http.StatusOK)
			rejectText(t, before, `name="kind" value="liquidity_sweep"`)
			beforeData := chartJSON(t, before)
			if len(beforeData.Sweeps) != 0 || !slices.ContainsFunc(beforeData.Liquidity, func(l jLiquidityLevel) bool {
				return l.Equal && !l.High && l.Price == 92 && l.From == source[7].At.Unix()
			}) {
				t.Fatalf("replay before sweep: %+v / %+v", beforeData.Sweeps, beforeData.Liquidity)
			}
			signal := request(t, h, http.MethodGet, replayAt(8), false, http.StatusOK)
			requireText(t, signal, `name="kind" value="liquidity_sweep"`, "동일 저점 92", "종가 진입 96 · 손절 90 · 1차 목표 110")
			save := strings.Replace(replayAt(8), "/symbol/chart?", "/symbol/chart/practice?", 1)
			post := func(direction string) *httptest.ResponseRecorder {
				form := url.Values{"kind": {"liquidity_sweep"}, "direction": {direction}, "deadline": {"3"}, "target": {"999"}}
				r := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
				r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
				r.Header.Set("Origin", "http://example.com")
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, r)
				return rec
			}
			if rejected := post("bear"); rejected.Code != http.StatusUnprocessableEntity || len(mem.rows) != 0 {
				t.Fatalf("accepted a direction without a sweep: %d, %+v", rejected.Code, mem.rows)
			}
			rec := post("bull")
			if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].Target != "110" {
				t.Fatalf("save sweep: %d, %+v", rec.Code, mem.rows)
			}
			page := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
			requireText(t, page, `data-outcome="pending"`, "concept=liquidity_sweep")
			criteria := request(t, h, http.MethodGet, practicePageLink(t, page, "이 기록으로 기준 만들기"), false, http.StatusOK)
			requireText(t, criteria, `<option selected>liquidity_sweep</option>`)
			result := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
			requireText(t, result, `data-outcome="tp1_then_stop"`, "첫 절반 청산 110 · 1.17R", "둘째 절반 청산 96 · 0.00R")
		})
	}
}

func TestLiquidityRetiresABreachedOrExpiredSwing(t *testing.T) {
	bars := liquidityTestBars([][4]string{
		{"100", "105", "90", "100"},
		{"100", "105", "88", "88"}, // closes through the level
		{"95", "105", "89", "96"},  // cannot sweep the already breached level
	})
	pivot := chartseries.Pivot{Kind: "low", Price: "90", At: bars[0].At, ConfirmedAt: bars[1].At}
	if got := scanLiquidity(bars, []chartseries.Pivot{pivot}, bars[2].End); len(got.sweeps) != 0 || len(got.levels) != 0 {
		t.Fatalf("breached swing still active: %+v", got)
	}

	bars = bars[:1]
	for i := 1; i <= liquidityLookback; i++ {
		bars = append(bars, practiceTestBar(i, "105", "95", "100"))
	}
	if got := scanLiquidity(bars, []chartseries.Pivot{pivot}, bars[liquidityLookback-1].End); len(got.levels) != 1 {
		t.Fatalf("recent swing is missing: %+v", got)
	}
	if got := scanLiquidity(bars, []chartseries.Pivot{pivot}, bars[liquidityLookback].End); len(got.levels) != 0 {
		t.Fatalf("expired swing remains: %+v", got)
	}
}
