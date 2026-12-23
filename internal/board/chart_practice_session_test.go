package board

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestExceededExactUsesBarClose(t *testing.T) {
	pivotAt := time.Date(2026, 1, 5, 9, 0, 0, 0, kst)
	shortClose := time.Date(2026, 1, 5, 15, 30, 0, 0, kst)
	first := chartBar{At: pivotAt, End: pivotAt.Add(4 * time.Hour), Known: true,
		OpenS: "95", HighS: "100", LowS: "94", CloseS: "96"}
	opening := chartBar{
		At: time.Date(2026, 1, 5, 13, 0, 0, 0, kst), End: shortClose, Known: true,
		OpenS: "96", HighS: "106", LowS: "95", CloseS: "105",
	}
	price := "100"
	pivot := autotrader.PivotRow{Kind: autotrader.PivotRowKind("high"), Price: &price, BarTime: pivotAt, Currency: "KRW"}
	build := func(second chartBar, now time.Time) jPivot {
		v := &chartView{Market: "kr", Symbol: "005930", TF: "4h"}
		buildChartData(v, chartInput{bars: []chartBar{first, second}, pivots: []autotrader.PivotRow{pivot},
			step: 4 * time.Hour, tf: "4h", now: now})
		if v.Data == nil || len(v.Data.Pivots) != 1 {
			t.Fatalf("pivots = %+v", v.Data)
		}
		return v.Data.Pivots[0]
	}
	if got := build(opening, shortClose.Add(-time.Minute)); got.Dim {
		t.Fatalf("pivot dimmed at 15:29 before the shortened bar closes: %+v", got)
	}
	if got := build(opening, shortClose); !got.Dim {
		t.Fatalf("pivot not dimmed at 15:30 when the shortened bar closed beyond it: %+v", got)
	}
	noEnd := opening
	noEnd.End = time.Time{}
	fallbackClose := opening.At.Add(4 * time.Hour)
	if got := build(noEnd, fallbackClose.Add(-time.Minute)); got.Dim {
		t.Fatalf("pivot dimmed before At+step for a bar without End: %+v", got)
	}
	if got := build(noEnd, fallbackClose); !got.Dim {
		t.Fatalf("pivot not dimmed at At+step for a bar without End: %+v", got)
	}
}

// krRegularPracticeBars are hourly KRX regular-session bars that stop in the
// middle of the fifth day; extra candles (high, low, close) continue them.
func krRegularPracticeBars(extra ...[3]string) []chartseries.Bar {
	day := time.Date(2026, 1, 5, 9, 0, 0, 0, kst)
	var candles [][3]string
	for range 21 {
		candles = append(candles, [3]string{"101", "99", "100"})
	}
	for closePrice := 105; closePrice <= 130; closePrice += 5 {
		candles = append(candles, [3]string{strconv.Itoa(closePrice + 1), strconv.Itoa(closePrice - 1), strconv.Itoa(closePrice)})
	}
	candles = append(candles,
		[3]string{"129", "123", "127"},
		[3]string{"127", "121", "125"},
		[3]string{"134", "123", "132"},
		[3]string{"134", "122", "133"},
		[3]string{"162", "131", "160"},
	)
	candles = append(candles, extra...)
	var bars []chartseries.Bar
	for i, candle := range candles {
		at := day.AddDate(0, 0, i/7).Add(time.Duration(i%7) * time.Hour)
		end := at.Add(time.Hour)
		last := i%7 == 6
		if last {
			end = time.Date(at.Year(), at.Month(), at.Day(), 15, 30, 0, 0, kst)
		}
		bars = append(bars, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR",
				Open: candle[2], High: candle[0], Low: candle[1], Close: candle[2], Volume: "1"},
			End: end, Complete: true, EndsSeries: last,
		})
	}
	return bars
}

func krPracticeChartHandler(t *testing.T, bars []chartseries.Bar, now time.Time) http.Handler {
	t.Helper()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(practiceChartSource(bars)), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com")
}

func chartSubsetJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func patternTimes(pattern jPattern) []int64 {
	times := []int64{pattern.FirstT, pattern.MidT, pattern.SecondT, pattern.HandleT, pattern.FormedT, pattern.BadgeT, pattern.BreakT}
	for _, boundary := range pattern.Boundaries {
		for _, point := range boundary {
			times = append(times, point.Time)
		}
	}
	return times
}

func patternSpansDays(pattern jPattern) bool {
	seen := map[string]bool{}
	for _, t := range patternTimes(pattern) {
		if t == 0 {
			continue
		}
		seen[time.Unix(t, 0).In(kst).Format("2006-01-02")] = true
	}
	return len(seen) > 1
}

func TestPracticeReplayMatchesLiveKRXAcrossSessions(t *testing.T) {
	bars := krRegularPracticeBars()
	now := bars[len(bars)-1].End
	h := krPracticeChartHandler(t, bars, now)
	live := chartJSON(t, request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK))
	cursor := strconv.FormatInt(bars[len(bars)-1].At.Unix(), 10)
	replay := chartJSON(t, request(t, h, http.MethodGet, practiceURL("kr", "005930", "1h", cursor, 0), false, http.StatusOK))
	if want, got := chartSubsetJSON(t, live.Pivots), chartSubsetJSON(t, replay.Pivots); want != got {
		t.Fatalf("replay pivots differ from live:\nlive   %s\nreplay %s", want, got)
	}
	if want, got := chartSubsetJSON(t, live.Patterns), chartSubsetJSON(t, replay.Patterns); want != got {
		t.Fatalf("replay patterns differ from live:\nlive   %s\nreplay %s", want, got)
	}
	if !slicesContainsPattern(live.Patterns, patternSpansDays) {
		t.Fatalf("fixture produced no pattern spanning two trading days: %+v", live.Patterns)
	}
}

// The live chart ends a series on the bar that closes its session, so it
// proposes no provisional pivot there. A replay cut on that bar, with later
// bars already stored, reads it the same way (hk 10216).
func TestPracticeReplayMatchesLiveKRXAtSessionClose(t *testing.T) {
	// The fifth day runs to its close, then a sixth day opens.
	bars := krRegularPracticeBars(
		[3]string{"161", "150", "155"},
		[3]string{"158", "148", "150"},
		[3]string{"156", "145", "152"},
		[3]string{"159", "150", "158"},
	)
	const sessionClose = 34 // the 15:00 to 15:30 bar of the fifth day
	for _, tc := range []struct {
		name        string
		cut         int
		provisional int
	}{
		{"on the session-closing bar", sessionClose, 0},
		{"one bar earlier", sessionClose - 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := krPracticeChartHandler(t, bars[:tc.cut+1], bars[tc.cut].End)
			live := chartJSON(t, request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK))
			h = krPracticeChartHandler(t, bars, bars[len(bars)-1].End)
			cursor := strconv.FormatInt(bars[tc.cut].At.Unix(), 10)
			replay := chartJSON(t, request(t, h, http.MethodGet, practiceURL("kr", "005930", "1h", cursor, 0), false, http.StatusOK))
			if want, got := chartSubsetJSON(t, live.Pivots), chartSubsetJSON(t, replay.Pivots); want != got {
				t.Fatalf("replay pivots differ from live:\nlive   %s\nreplay %s", want, got)
			}
			if want, got := chartSubsetJSON(t, live.Patterns), chartSubsetJSON(t, replay.Patterns); want != got {
				t.Fatalf("replay patterns differ from live:\nlive   %s\nreplay %s", want, got)
			}
			provisional := 0
			for _, p := range replay.Pivots {
				if p.Provisional {
					provisional++
				}
			}
			if provisional != tc.provisional {
				t.Fatalf("provisional pivots = %d, want %d: %+v", provisional, tc.provisional, replay.Pivots)
			}
			if len(live.Pivots) == provisional || len(live.Patterns) == 0 {
				t.Fatalf("fixture gives no confirmed pivot or pattern to compare: %+v %+v", live.Pivots, live.Patterns)
			}
		})
	}
}

func slicesContainsPattern(patterns []jPattern, match func(jPattern) bool) bool {
	for _, pattern := range patterns {
		if match(pattern) {
			return true
		}
	}
	return false
}

func TestPracticeReplayKeepsMissingBarGap(t *testing.T) {
	all := krRegularPracticeBars()
	missingAt := all[23].At
	bars := append(append([]chartseries.Bar{}, all[:23]...), all[24:]...)
	now := all[len(all)-1].End
	h := krPracticeChartHandler(t, bars, now)
	live := chartJSON(t, request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK))
	cursor := strconv.FormatInt(bars[len(bars)-1].At.Unix(), 10)
	replay := chartJSON(t, request(t, h, http.MethodGet, practiceURL("kr", "005930", "1h", cursor, 0), false, http.StatusOK))
	if want, got := chartSubsetJSON(t, live.Pivots), chartSubsetJSON(t, replay.Pivots); want != got {
		t.Fatalf("missing-bar replay pivots differ from live:\nlive   %s\nreplay %s", want, got)
	}
	if want, got := chartSubsetJSON(t, live.Patterns), chartSubsetJSON(t, replay.Patterns); want != got {
		t.Fatalf("missing-bar replay patterns differ from live:\nlive   %s\nreplay %s", want, got)
	}
	bridges := func(pattern jPattern) bool {
		before, after := false, false
		for _, at := range patternTimes(pattern) {
			if at == 0 {
				continue
			}
			before = before || at < missingAt.Unix()
			after = after || at > missingAt.Unix()
		}
		return before && after
	}
	if slicesContainsPattern(live.Patterns, bridges) {
		t.Fatalf("live pattern bridged the missing bar at %s: %+v", missingAt, live.Patterns)
	}
}

func TestPracticeSeriesUpbitKeepsEmptySession(t *testing.T) {
	raw := krRegularPracticeBars()
	for i := range raw {
		raw[i].Venue = "upbit"
		raw[i].Segment = ""
	}
	now := raw[len(raw)-1].End
	h := krPracticeChartHandler(t, raw, now)
	cursor := strconv.FormatInt(raw[len(raw)-1].At.Unix(), 10)
	replay := chartJSON(t, request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", cursor, 0), false, http.StatusOK))
	legacy := chartseries.Request{Market: "crypto", TF: "1h", From: raw[0].At, Until: now, AsOf: now}
	var bars []chartBar
	var previous *chartseries.Bar
	for i := range raw {
		bars = append(bars, chartBarFromSeries(legacy, previous, raw[i]))
		previous = &raw[i]
	}
	legacySeries := make([]chartseries.Bar, len(bars))
	for i, b := range bars {
		legacySeries[i] = chartseries.Bar{
			Row: chartseries.Row{At: b.At, Open: b.OpenS, High: b.HighS, Low: b.LowS, Close: b.CloseS, Volume: b.VolumeS},
			End: b.End, Complete: b.Known && !b.Partial, NoTradeGap: b.NoTradeGap,
			EndsSeries: i+1 < len(bars) && !bars[i+1].Follows,
		}
	}
	detection := chartseries.Detect(legacy, legacySeries)
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	buildChartData(v, chartInput{bars: bars, pivots: chartPivotRows(detection.Pivots, "KRW"),
		patterns: legacy.DetectPatterns(legacySeries, detection.Pivots), continuous: true, step: time.Hour, tf: "1h", now: now})
	if want, got := chartSubsetJSON(t, v.Data.Pivots), chartSubsetJSON(t, replay.Pivots); want != got {
		t.Fatalf("upbit replay pivots changed:\nwant %s\ngot  %s", want, got)
	}
	if want, got := chartSubsetJSON(t, v.Data.Patterns), chartSubsetJSON(t, replay.Patterns); want != got {
		t.Fatalf("upbit replay patterns changed:\nwant %s\ngot  %s", want, got)
	}
}
