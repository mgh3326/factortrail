package board

import (
	"context"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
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
			got := scanLiquidity("upbit", "1h", bars, pivots, now).sweeps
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

var liquidityFingerprintField = regexp.MustCompile(`name="liquidity_fingerprint" value="([0-9a-f]{64})"`)

func liquidityFormFingerprint(t *testing.T, body string) string {
	t.Helper()
	match := liquidityFingerprintField.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("missing liquidity fingerprint in %.500s", body)
	}
	return match[1]
}

func TestLiquiditySaveRejectsChangedPlan(t *testing.T) {
	base := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	source1 := liquidityReplayPracticeSource(base)
	source2 := slices.Clone(source1)
	source2[2].High = "120"
	nowFunc = func() time.Time { return source1[len(source1)-1].End }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	handlerFor := func(source practiceChartSource) http.Handler {
		h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
		if err != nil {
			t.Fatal(err)
		}
		return withOperator(h, "op@example.com")
	}
	shown, changed := handlerFor(source1), handlerFor(source2)
	signal := source1[8]
	cursor := strconv.FormatInt(signal.At.Unix(), 10)
	urlFor := practiceURL("upbit", "KRW-BTC", "1h", cursor, 0)
	save := strings.Replace(urlFor, "/symbol/chart?", "/symbol/chart/practice?", 1)
	page := request(t, shown, http.MethodGet, urlFor, false, http.StatusOK)
	requireText(t, page, "1차 목표 110")
	shownPrint := liquidityFormFingerprint(t, page)
	post := func(handler http.Handler, form url.Values) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	form := url.Values{"kind": {"liquidity_sweep"}, "direction": {"bull"}, "deadline": {"7"}, "note": {"확인 메모"}, "liquidity_fingerprint": {shownPrint}}
	rec := post(changed, form)
	if rec.Code != http.StatusConflict || len(mem.rows) != 0 {
		t.Fatalf("changed plan returned %d, rows %d: %.500s", rec.Code, len(mem.rows), rec.Body.String())
	}
	body := rec.Body.String()
	requireText(t, body, "차트 구간이 바뀌어 표시된 계획과 달라졌습니다. 새 계획을 다시 확인하세요.", "1차 목표 120",
		`name="deadline" min="1" max="180" value="7"`, `name="note" maxlength="500" value="확인 메모"`)
	rejectText(t, body, "1차 목표 110")
	changedPrint := liquidityFormFingerprint(t, body)
	form.Del("liquidity_fingerprint")
	if rec := post(changed, form); rec.Code != http.StatusConflict || len(mem.rows) != 0 {
		t.Fatalf("missing fingerprint returned %d, rows %d", rec.Code, len(mem.rows))
	}
	form.Set("liquidity_fingerprint", changedPrint)
	if rec := post(changed, form); rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].Target != "120" ||
		mem.rows[0].Deadline != 7 || mem.rows[0].Note != "확인 메모" {
		t.Fatalf("shown plan returned %d, rows %+v", rec.Code, mem.rows)
	}
}

func TestLiquiditySaveRejectsChangedPlanWithinCacheTTL(t *testing.T) {
	base := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	source := liquidityReplayPracticeSource(base)
	nowFunc = func() time.Time { return source[len(source)-1].End }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	h, err := New(&fixture{}, WithChart(testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
		return chartseries.Result{Source: chartseries.Database, Bars: slices.Clone(source)}, nil
	})), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	op := withOperator(h, "op@example.com")
	signal := source[8]
	cursor := strconv.FormatInt(signal.At.Unix(), 10)
	urlFor := practiceURL("upbit", "KRW-BTC", "1h", cursor, 0)
	save := strings.Replace(urlFor, "/symbol/chart?", "/symbol/chart/practice?", 1)
	page := request(t, op, http.MethodGet, urlFor, false, http.StatusOK)
	requireText(t, page, "1차 목표 110")
	shownPrint := liquidityFormFingerprint(t, page)
	source[2].High = "120"
	form := url.Values{"kind": {"liquidity_sweep"}, "direction": {"bull"}, "deadline": {"3"}, "liquidity_fingerprint": {shownPrint}}
	req := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	op.ServeHTTP(rec, req)
	if rec.Code != http.StatusConflict || len(mem.rows) != 0 {
		t.Fatalf("cached revision returned %d, rows %d: %.500s", rec.Code, len(mem.rows), rec.Body.String())
	}
	requireText(t, rec.Body.String(), "1차 목표 120")
}

func TestLiquiditySaveConflictWhenTargetLostOrSweepVanished(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func([]chartseries.Bar)
		want   string
	}{
		{"target lost", func(bars []chartseries.Bar) { bars[7].High = "110" }, "맞은편 목표 없음"},
		{"sweep vanished", func(bars []chartseries.Bar) { bars[8].Low = "93" }, "차트 구간이 바뀌어 표시된 계획과 달라졌습니다. 새 계획을 다시 확인하세요."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
			source := liquidityReplayPracticeSource(base)
			nowFunc = func() time.Time { return source[len(source)-1].End }
			t.Cleanup(func() { nowFunc = time.Now })
			mem := &practiceMemory{}
			h, err := New(&fixture{}, WithChart(testChartSource(func(context.Context, chartseries.Request) (chartseries.Result, error) {
				return chartseries.Result{Source: chartseries.Database, Bars: slices.Clone(source)}, nil
			})), WithChartPractice(mem))
			if err != nil {
				t.Fatal(err)
			}
			op := withOperator(h, "op@example.com")
			signal := source[8]
			cursor := strconv.FormatInt(signal.At.Unix(), 10)
			urlFor := practiceURL("upbit", "KRW-BTC", "1h", cursor, 0)
			save := strings.Replace(urlFor, "/symbol/chart?", "/symbol/chart/practice?", 1)
			page := request(t, op, http.MethodGet, urlFor, false, http.StatusOK)
			shownPrint := liquidityFormFingerprint(t, page)
			tc.mutate(source)
			form := url.Values{"kind": {"liquidity_sweep"}, "direction": {"bull"}, "deadline": {"3"}, "liquidity_fingerprint": {shownPrint}}
			req := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			req.Header.Set("Origin", "http://example.com")
			rec := httptest.NewRecorder()
			op.ServeHTTP(rec, req)
			if rec.Code != http.StatusConflict || len(mem.rows) != 0 {
				t.Fatalf("%s returned %d, rows %d: %.500s", tc.name, rec.Code, len(mem.rows), rec.Body.String())
			}
			requireText(t, rec.Body.String(), tc.want)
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
			fingerprint := liquidityFormFingerprint(t, signal)
			save := strings.Replace(replayAt(8), "/symbol/chart?", "/symbol/chart/practice?", 1)
			post := func(direction string) *httptest.ResponseRecorder {
				form := url.Values{"kind": {"liquidity_sweep"}, "direction": {direction}, "deadline": {"3"}, "target": {"999"}, "liquidity_fingerprint": {fingerprint}}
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
			atSave := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
			requireText(t, atSave, `data-outcome="pending"`)
			result := request(t, h, http.MethodGet, practicePageLink(t, atSave, "끝으로"), false, http.StatusOK)
			requireText(t, result, `data-outcome="tp1_then_stop"`, "첫 절반 청산 110 · 1.17R", "둘째 절반 청산 96 · 0.00R")
		})
	}
}

// liquidityReplayPracticeSource builds the 1h candles of
// TestLiquidityBoardAndPracticeRender starting at base. The low at slot 2 is
// confirmed when slot 4 closes, the equal low at slot 5 when slot 7 closes,
// and the bar at slot 8 sweeps both.
func liquidityReplayPracticeSource(base time.Time) practiceChartSource {
	candles := [][4]string{
		{"100", "105", "95", "100"}, {"100", "108", "94", "100"},
		{"100", "110", "92", "100"}, {"100", "107", "94", "100"},
		{"100", "106", "95", "100"}, {"100", "105", "92.05", "100"},
		{"100", "104", "94", "100"}, {"100", "103", "95", "100"},
		{"100", "106", "90", "96"}, {"100", "110", "97", "106"},
		{"106", "108", "96", "106"},
	}
	source := make(practiceChartSource, 0, len(candles))
	for i, c := range candles {
		at := base.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: c[0], High: c[1], Low: c[2], Close: c[3]},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	return source
}

// The liquidity pivot window ends at the replay cutoff, so an old replay
// finds the same levels and sweep choice as the live page that holds the
// candles.
func TestLiquidityPreservesSwingsAcrossNoTradeGap(t *testing.T) {
	base := time.Date(2025, 1, 2, 3, 0, 0, 0, time.UTC)
	q := chartseries.Request{Market: "crypto", Symbol: "KRW-BTC", TF: "1h", From: base, Until: base.Add(4 * time.Hour), AsOf: base.Add(4 * time.Hour)}
	var rows []chartseries.Row
	var coverage []chartseries.Span
	appendHour := func(start time.Time, open, high, low, closePrice string, trades bool) {
		for minute := range 60 {
			at := start.Add(time.Duration(minute) * time.Minute)
			if trades {
				rows = append(rows, chartseries.Row{At: at, Venue: "upbit", Open: open, High: high, Low: low, Close: closePrice, Volume: "1"})
			} else {
				coverage = append(coverage, chartseries.Span{From: at, Until: at.Add(time.Minute)})
			}
		}
	}
	appendHour(base, "100", "105", "90", "100", true)
	appendHour(base.Add(time.Hour), "100", "110", "95", "100", true)
	appendHour(base.Add(2*time.Hour), "", "", "", "", false)
	appendHour(base.Add(3*time.Hour), "96", "99", "89", "95", true)
	empty := coverage
	pivots := []chartseries.Pivot{
		{Kind: "low", Price: "90", At: base, ConfirmedAt: base.Add(2 * time.Hour)},
		{Kind: "high", Price: "110", At: base.Add(time.Hour), ConfirmedAt: base.Add(2 * time.Hour)},
	}
	chartBars := func(raw []chartseries.Bar) []chartBar {
		out := make([]chartBar, 0, len(raw))
		var previous *chartseries.Bar
		for i := range raw {
			out = append(out, chartBarFromSeries(q, previous, raw[i]))
			previous = &raw[i]
		}
		return out
	}

	full, _ := chartseries.Aggregate(q, rows, time.Hour, empty, time.Time{})
	missing := append([]chartseries.Span(nil), empty...)
	missing = append(missing[:30], missing[31:]...)
	without, _ := chartseries.Aggregate(q, rows, time.Hour, missing, time.Time{})
	if len(full) != 3 || len(without) != 3 || !full[2].At.Equal(base.Add(3*time.Hour)) || !without[2].At.Equal(base.Add(3*time.Hour)) {
		t.Fatalf("empty hour must stay absent: full %+v, partial %+v", full, without)
	}
	got := scanLiquidity("upbit", "1h", chartBars(full), pivots, base.Add(4*time.Hour)).sweeps
	if len(got) != 1 || !got[0].at.Equal(base.Add(3*time.Hour)) || got[0].direction() != "bull" || exactDecimal(got[0].target) != "110" {
		t.Fatalf("covered no-trade gap lost the sweep: %+v", got)
	}
	if resets := scanLiquidity("upbit", "1h", chartBars(without), pivots, base.Add(4*time.Hour)).sweeps; len(resets) != 0 {
		t.Fatalf("an uncovered minute must still reset swings: %+v", resets)
	}
}

func TestLiquidityPracticeReplayWindowEndsAtReadUntil(t *testing.T) {
	base := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	source := liquidityReplayPracticeSource(base)
	signal := source[8]
	nowFunc = func() time.Time { return source[len(source)-1].End }
	t.Cleanup(func() { nowFunc = time.Now })
	handler, err := New(&fixture{}, WithChart(source), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(handler, "op@example.com")
	cursor := strconv.FormatInt(signal.At.Unix(), 10)
	live := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", cursor, 0), false, http.StatusOK)
	liveData := chartJSON(t, live)
	if len(liveData.Liquidity) == 0 || len(liveData.Sweeps) != 1 || !liveData.Sweeps[0].Bull || liveData.Sweeps[0].T != signal.At.Unix() {
		t.Fatalf("live liquidity = %+v / %+v", liveData.Liquidity, liveData.Sweeps)
	}
	requireText(t, live, `name="kind" value="liquidity_sweep"`, "동일 저점 92", "종가 진입 96 · 손절 90 · 1차 목표 110")
	// Move the clock far enough that these candles are outside today's window.
	nowFunc = func() time.Time { return base.AddDate(0, 0, 40) }
	old := request(t, h, http.MethodGet, practiceWindowURL("upbit", "KRW-BTC", "1h", cursor, 0, signal.End), false, http.StatusOK)
	oldData := chartJSON(t, old)
	if !slices.Equal(oldData.Liquidity, liveData.Liquidity) || !slices.Equal(oldData.Sweeps, liveData.Sweeps) {
		t.Fatalf("old replay liquidity = %+v / %+v, live = %+v / %+v",
			oldData.Liquidity, oldData.Sweeps, liveData.Liquidity, liveData.Sweeps)
	}
	requireText(t, old, `name="kind" value="liquidity_sweep"`, "동일 저점 92", "종가 진입 96 · 손절 90 · 1차 목표 110")
}

// The pivot window does not move AsOf: in an old replay one bar before the
// swing is confirmed, that level is not shown yet.
func TestLiquidityPracticeReplayHidesLevelUntilConfirmed(t *testing.T) {
	base := time.Date(2025, 1, 2, 0, 0, 0, 0, time.UTC)
	source := liquidityReplayPracticeSource(base)
	nowFunc = func() time.Time { return base.AddDate(0, 0, 40) }
	t.Cleanup(func() { nowFunc = time.Now })
	handler, err := New(&fixture{}, WithChart(source), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(handler, "op@example.com")
	// Swing low 92 at slot 2 is confirmed when slot 4 closes; the old replay
	// window shown on slot 3 must not carry the level yet.
	link := practiceWindowURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(source[3].At.Unix(), 10), 0, source[8].End) + "&keep_cursor=1"
	page := request(t, h, http.MethodGet, link, false, http.StatusOK)
	requireShownBar(t, page, source[3].At)
	data := chartJSON(t, page)
	if slices.ContainsFunc(data.Liquidity, func(l jLiquidityLevel) bool { return l.Price == 92 }) {
		t.Fatalf("level shown before confirmation: %+v", data.Liquidity)
	}
	rejectText(t, page, `name="kind" value="liquidity_sweep"`)
}

func TestLiquidityRetiresABreachedOrExpiredSwing(t *testing.T) {
	bars := liquidityTestBars([][4]string{
		{"100", "105", "90", "100"},
		{"100", "105", "88", "88"}, // closes through the level
		{"95", "105", "89", "96"},  // cannot sweep the already breached level
	})
	pivot := chartseries.Pivot{Kind: "low", Price: "90", At: bars[0].At, ConfirmedAt: bars[1].At}
	if got := scanLiquidity("upbit", "1h", bars, []chartseries.Pivot{pivot}, bars[2].End); len(got.sweeps) != 0 || len(got.levels) != 0 {
		t.Fatalf("breached swing still active: %+v", got)
	}

	bars = bars[:1]
	for i := 1; i <= liquidityLookback; i++ {
		bars = append(bars, practiceTestBar(i, "105", "95", "100"))
	}
	if got := scanLiquidity("upbit", "1h", bars, []chartseries.Pivot{pivot}, bars[liquidityLookback-1].End); len(got.levels) != 1 {
		t.Fatalf("recent swing is missing: %+v", got)
	}
	if got := scanLiquidity("upbit", "1h", bars, []chartseries.Pivot{pivot}, bars[liquidityLookback].End); len(got.levels) != 0 {
		t.Fatalf("expired swing remains: %+v", got)
	}
}

func TestLiquidityCoverageBreakRetiresUnverifiedLevels(t *testing.T) {
	for _, name := range []string{"closed partial breach", "closed partial without breach", "missing row", "missing interval"} {
		t.Run(name, func(t *testing.T) {
			bars := []chartBar{
				practiceTestBar(0, "105", "90", "100"),
				practiceTestBar(1, "105", "94", "100"),
				practiceTestBar(2, "105", "89", "95"),
			}
			pivot := chartseries.Pivot{Kind: "low", Price: "90", At: bars[0].At, ConfirmedAt: bars[1].At}
			switch name {
			case "closed partial breach":
				bars[1].Partial, bars[1].LowS = true, "88"
			case "closed partial without breach":
				bars[1].Partial = true
			case "missing row":
				bars[1].Known, bars[1].LowS = false, ""
			case "missing interval":
				bars = []chartBar{bars[0], bars[2]}
			}
			got := scanLiquidity("upbit", "1h", bars, []chartseries.Pivot{pivot}, bars[len(bars)-1].End)
			if len(got.sweeps) != 0 || len(got.levels) != 0 {
				t.Fatalf("coverage break left an eligible level: %+v", got)
			}
		})
	}
}

func TestLiquidityExactTouchRetiresOnlyTargetEligibility(t *testing.T) {
	bars := []chartBar{
		practiceTestBar(0, "110", "90", "100"),
		practiceTestBar(1, "110", "94", "100"), // touches the high exactly
		practiceTestBar(2, "105", "89", "95"),  // low sweep cannot target the touched high
		practiceTestBar(3, "111", "95", "105"), // strict high sweep is still eligible
	}
	pivots := []chartseries.Pivot{
		{Kind: "low", Price: "90", At: bars[0].At, ConfirmedAt: bars[1].At},
		{Kind: "high", Price: "110", At: bars[0].At, ConfirmedAt: bars[1].At},
		{Kind: "high", Price: "120", At: bars[0].At, ConfirmedAt: bars[1].At},
	}
	got := scanLiquidity("upbit", "1h", bars, pivots, bars[3].End).sweeps
	if len(got) != 2 || got[0].direction() != "bull" || exactDecimal(got[0].target) != "120" ||
		got[1].direction() != "bear" || exactDecimal(got[1].level.price) != "110" {
		if len(got) > 0 {
			t.Fatalf("first target = %q, all sweeps = %+v", exactDecimal(got[0].target), got)
		}
		t.Fatal("no sweeps")
	}
}

func TestLiquidityReplayUsesPivotsConfirmedAtWindowEdge(t *testing.T) {
	now := time.Date(2026, 3, 20, 5, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 14)
	source := practiceChartSource{}
	for i, c := range [][2]string{
		{"108", "96"}, {"109", "95"}, {"107", "90"}, {"108", "94"},
		{"110", "95"}, {"108", "94"}, {"107", "95"}, {"105", "89"},
	} {
		at := from.Add(time.Duration(i-2) * time.Hour)
		source = append(source, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit",
			Open: "100", High: c[0], Low: c[1], Close: "100"}, End: at.Add(time.Hour), Complete: true})
	}
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	handler, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(handler, "op@example.com")
	live := request(t, h, http.MethodGet, chartLink("upbit", "KRW-BTC", "1h"), false, http.StatusOK)
	signal := source[7]
	expected := []jLiquidityMark{{T: signal.At.Unix(), Bull: true}}
	if got := chartJSON(t, live).Sweeps; !slices.Equal(got, expected) {
		t.Fatalf("live marks: %+v", got)
	}
	replayAt := func(at time.Time) string {
		return practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(at.Unix(), 10), 0)
	}
	early := chartJSON(t, request(t, h, http.MethodGet, replayAt(source[3].At), false, http.StatusOK))
	if len(early.Sweeps) != 0 || len(early.Liquidity) != 0 {
		t.Fatalf("left-edge pivot became visible before confirmation: %+v / %+v", early.Sweeps, early.Liquidity)
	}
	replay := request(t, h, http.MethodGet, replayAt(signal.At), false, http.StatusOK)
	if got := chartJSON(t, replay).Sweeps; !slices.Equal(got, expected) {
		t.Fatalf("replay marks: %+v, want %+v", got, expected)
	}
	requireText(t, replay, `name="kind" value="liquidity_sweep"`, "종가 진입 100 · 손절 89 · 1차 목표 110")
	fingerprint := liquidityFormFingerprint(t, replay)
	save := strings.Replace(replayAt(signal.At), "/symbol/chart?", "/symbol/chart/practice?", 1)
	form := url.Values{"kind": {"liquidity_sweep"}, "direction": {"bull"}, "deadline": {"3"}, "liquidity_fingerprint": {fingerprint}}
	req := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].Target != "110" {
		t.Fatalf("save at left edge: %d, %+v", rec.Code, mem.rows)
	}
}

// A liquidity save made inside a historical replay window redirects back into
// that window, not to the current one.
func TestLiquiditySaveRedirectKeepsReplayCutoff(t *testing.T) {
	now := time.Date(2026, 3, 20, 5, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 14)
	source := practiceChartSource{}
	for i, c := range [][2]string{
		{"108", "96"}, {"109", "95"}, {"107", "90"}, {"108", "94"},
		{"110", "95"}, {"108", "94"}, {"107", "95"}, {"105", "89"},
	} {
		at := from.Add(time.Duration(i-2) * time.Hour)
		source = append(source, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit",
			Open: "100", High: c[0], Low: c[1], Close: "100"}, End: at.Add(time.Hour), Complete: true})
	}
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	handler, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(handler, "op@example.com")
	signal := source[7]
	cursor := strconv.FormatInt(signal.At.Unix(), 10)
	cutoff := strconv.FormatInt(signal.End.Unix(), 10)
	save := practiceWindowURL("upbit", "KRW-BTC", "1h", cursor, 0, signal.End)
	page := request(t, h, http.MethodGet, save, false, http.StatusOK)
	fingerprint := liquidityFormFingerprint(t, page)
	save = strings.Replace(save, "/symbol/chart?", "/symbol/chart/practice?", 1)
	form := url.Values{"kind": {"liquidity_sweep"}, "direction": {"bull"}, "deadline": {"3"}, "liquidity_fingerprint": {fingerprint}}
	req := httptest.NewRequest(http.MethodPost, save, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 {
		t.Fatalf("save: %d, %+v: %.200s", rec.Code, mem.rows, rec.Body.String())
	}
	loc, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || loc.Query().Get("cutoff") != cutoff || loc.Query().Get("cursor") != cursor {
		t.Fatalf("redirect = %q, want cursor %s and cutoff %s", rec.Header().Get("Location"), cursor, cutoff)
	}
}

func TestLiquidityPreservesSwingAcrossScheduledSessionRollover(t *testing.T) {
	before := practiceTestBar(0, "105", "90", "100")
	before.At = time.Date(2025, 12, 30, 6, 0, 0, 0, time.UTC)
	before.End = before.At.Add(30 * time.Minute)
	after := practiceTestBar(1, "105", "89", "95")
	after.At = time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC)
	after.End, after.Follows = after.At.Add(time.Hour), false

	pivot := chartseries.Pivot{Kind: "low", Price: "90", At: before.At, ConfirmedAt: before.End}
	got := scanLiquidity("kr", "1h", []chartBar{before, after}, []chartseries.Pivot{pivot}, after.End).sweeps
	if len(got) != 1 || got[0].at != after.At || got[0].direction() != "bull" {
		t.Fatalf("scheduled rollover lost the eligible low: %+v", got)
	}
}
