package board

import (
	"context"
	"errors"
	"math"
	"net/http"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/topdown"
)

func indicatorTestBars(closes []string, start time.Time) []chartBar {
	bars := make([]chartBar, len(closes))
	for i, close := range closes {
		at := start.Add(time.Duration(i) * time.Hour)
		bars[i] = chartBar{
			At: at, End: at.Add(time.Hour), Known: true,
			OpenS: close, HighS: close, LowS: close, CloseS: close,
		}
	}
	return bars
}

func indicatorTestInput(start time.Time, n int) (slots []int, slotTime func(int) time.Time, step time.Duration, now time.Time) {
	step = time.Hour
	slots = make([]int, n)
	for i := range slots {
		slots[i] = i
	}
	slotTime = func(slot int) time.Time { return start.Add(time.Duration(slot) * step) }
	now = start.Add(time.Duration(n)*step + time.Minute)
	return slots, slotTime, step, now
}

func referenceRSI(closes []float64, period int) []float64 {
	out := make([]float64, len(closes))
	for i := range out {
		out[i] = math.NaN()
	}
	if len(closes) <= period {
		return out
	}
	var gain, loss float64
	for i := 1; i <= period; i++ {
		delta := closes[i] - closes[i-1]
		if delta > 0 {
			gain += delta
		} else {
			loss -= delta
		}
	}
	gain /= float64(period)
	loss /= float64(period)
	out[period] = refRSIValue(gain, loss)
	for i := period + 1; i < len(closes); i++ {
		delta := closes[i] - closes[i-1]
		g, l := 0.0, 0.0
		if delta > 0 {
			g = delta
		} else {
			l = -delta
		}
		gain = (gain*float64(period-1) + g) / float64(period)
		loss = (loss*float64(period-1) + l) / float64(period)
		out[i] = refRSIValue(gain, loss)
	}
	return out
}

func refRSIValue(gain, loss float64) float64 {
	if loss == 0 {
		if gain == 0 {
			return 50
		}
		return 100
	}
	return 100 - 100/(1+gain/loss)
}

func refSMA(closes []float64, period int) []float64 {
	out := make([]float64, len(closes))
	for i := range out {
		out[i] = math.NaN()
	}
	for i := period - 1; i < len(closes); i++ {
		sum := 0.0
		for j := i - period + 1; j <= i; j++ {
			sum += closes[j]
		}
		out[i] = sum / float64(period)
	}
	return out
}

func refEMA(closes []float64, period int) []float64 {
	out := make([]float64, len(closes))
	for i := range out {
		out[i] = math.NaN()
	}
	if len(closes) < period {
		return out
	}
	sum := 0.0
	for i := 0; i < period; i++ {
		sum += closes[i]
	}
	ema := sum / float64(period)
	out[period-1] = ema
	alpha := 2 / float64(period+1)
	for i := period; i < len(closes); i++ {
		ema = alpha*closes[i] + (1-alpha)*ema
		out[i] = ema
	}
	return out
}

func assertSeriesValues(t *testing.T, name string, points []jIndicatorPoint, start time.Time, want []float64) {
	t.Helper()
	got := map[int64]*float64{}
	for _, pt := range points {
		got[pt.T] = pt.V
	}
	for i, value := range want {
		tm := start.Add(time.Duration(i) * time.Hour).Unix()
		point, ok := got[tm]
		if math.IsNaN(value) {
			if ok && point != nil {
				t.Errorf("%s[%d] = %v, want no value", name, i, *point)
			}
			continue
		}
		if !ok || point == nil {
			t.Errorf("%s[%d] missing value, want %v", name, i, value)
			continue
		}
		if math.Abs(*point-value) > 1e-6 {
			t.Errorf("%s[%d] = %v, want %v", name, i, *point, value)
		}
	}
}

func TestWilderRSIMatchesReference(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	// The brief's 2:1 example: 14 alternating changes (+2, -1) give avg gain 1
	// and avg loss 0.5, so RSI(14) = 100 - 100/(1+2) = 66.67.
	closesS := []string{"100"}
	cur := 100.0
	for i := 1; i <= 14; i++ {
		if i%2 == 1 {
			cur += 2
		} else {
			cur -= 1
		}
		closesS = append(closesS, strconv.FormatFloat(cur, 'f', 0, 64))
	}
	bars := indicatorTestBars(closesS, start)
	slots, slotTime, step, now := indicatorTestInput(start, len(bars))
	rsi, ma := buildChartIndicators(bars, nil, slots, slotTime, len(bars), true, "upbit", "1h", step, now)
	if rsi == nil || rsi.Default != 14 || len(rsi.Periods) != len(rsiPeriods) {
		t.Fatalf("rsi = %+v", rsi)
	}
	if len(rsi.Levels) != 3 || rsi.Levels[0] != 30 || rsi.Levels[1] != 50 || rsi.Levels[2] != 70 {
		t.Fatalf("rsi levels = %v, want 30/50/70", rsi.Levels)
	}
	byPeriod := map[int]jRSIPeriod{}
	for _, entry := range rsi.Periods {
		byPeriod[entry.Period] = entry
	}
	entry := byPeriod[14]
	if len(entry.Points) != 1 || entry.Points[0].V == nil || math.Abs(*entry.Points[0].V-66.6666667) > 0.001 {
		t.Fatalf("2:1 RSI(14) = %+v, want about 66.7", entry.Points)
	}
	if len(ma) != len(maPeriods)*len(maKinds) {
		t.Fatalf("ma series = %d, want %d", len(ma), len(maPeriods)*len(maKinds))
	}

	// A longer fixed set checks all selectable periods against the reference.
	longS := make([]string, 60)
	long := make([]float64, 60)
	for i := range long {
		longS[i] = strconv.FormatFloat(100+float64(i)*0.25+8*math.Sin(float64(i)/4), 'f', 6, 64)
		long[i], _ = strconv.ParseFloat(longS[i], 64)
	}
	bars = indicatorTestBars(longS, start)
	slots, slotTime, step, now = indicatorTestInput(start, len(bars))
	rsi, _ = buildChartIndicators(bars, nil, slots, slotTime, len(bars), true, "upbit", "1h", step, now)
	for _, entry := range rsi.Periods {
		assertSeriesValues(t, "rsi"+strconv.Itoa(entry.Period), entry.Points, start, referenceRSI(long, entry.Period))
	}
}

func TestRSIGapsBreakTheLineAndResetSmoothing(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	const n = 26
	var bars []chartBar
	for i := range n {
		if i == 10 || i == 11 {
			continue // one missing slot and one partial bar below
		}
		at := start.Add(time.Duration(i) * time.Hour)
		value := 100 + float64(i) + 3*math.Sin(float64(i)/3)
		bars = append(bars, chartBar{At: at, End: at.Add(time.Hour), Known: true, CloseS: strconv.FormatFloat(value, 'f', 6, 64)})
	}
	closes := make([]float64, 0, 10)
	for i := range 10 {
		value, _ := strconv.ParseFloat(strconv.FormatFloat(100+float64(i)+3*math.Sin(float64(i)/3), 'f', 6, 64), 64)
		closes = append(closes, value)
	}
	slots := make([]int, len(bars))
	for i, b := range bars {
		slots[i] = int(b.At.Sub(start) / time.Hour)
	}
	// Add a partial bar at slot 11 so both a missing slot and a partial bar are gaps.
	at11 := start.Add(11 * time.Hour)
	bars = append(bars, chartBar{At: at11, End: at11.Add(time.Hour), Known: true, Partial: true, CloseS: "999"})
	slots = append(slots, 11)
	slotTime := func(slot int) time.Time { return start.Add(time.Duration(slot) * time.Hour) }
	now := start.Add(time.Duration(n)*time.Hour + time.Minute)
	rsi, _ := buildChartIndicators(bars, nil, slots, slotTime, n, true, "upbit", "1h", time.Hour, now)
	var entry jRSIPeriod
	for _, item := range rsi.Periods {
		if item.Period == 7 {
			entry = item
		}
	}
	points := map[int64]*float64{}
	present := map[int64]bool{}
	for _, pt := range entry.Points {
		points[pt.T] = pt.V
		present[pt.T] = true
	}
	timeAt := func(slot int) int64 { return start.Add(time.Duration(slot) * time.Hour).Unix() }
	if points[timeAt(7)] == nil {
		t.Fatalf("RSI(7) should start at slot 7, got %+v", entry.Points)
	}
	for _, slot := range []int{10, 11} {
		tm := timeAt(slot)
		if !present[tm] || points[tm] != nil {
			t.Errorf("gap slot %d must be a whitespace break, got present=%v value=%v", slot, present[tm], points[tm])
		}
	}
	for slot := 12; slot < 19; slot++ {
		tm := timeAt(slot)
		if !present[tm] || points[tm] != nil {
			t.Errorf("slot %d after gap before warmup ends must stay blank, got present=%v value=%v", slot, present[tm], points[tm])
		}
	}
	if points[timeAt(19)] == nil {
		t.Errorf("RSI(7) should resume at slot 19 after seven new deltas, got %+v", entry.Points)
	}
	// Pre-gap values match the contiguous reference over slots 0..9.
	pre := referenceRSI(closes[:10], 7)
	for slot := 7; slot < 10; slot++ {
		if got := points[timeAt(slot)]; got == nil || math.Abs(*got-pre[slot]) > 1e-6 {
			t.Errorf("pre-gap RSI slot %d = %v, want %v", slot, got, pre[slot])
		}
	}
}

func TestRSIFormingBarIsSeparateAndProvisional(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	closes := make([]string, 21)
	values := make([]float64, 21)
	for i := range values {
		closes[i] = strconv.FormatFloat(100+10*math.Sin(float64(i)/3)+float64(i)*0.4, 'f', 6, 64)
		values[i], _ = strconv.ParseFloat(closes[i], 64)
	}
	bars := indicatorTestBars(closes, start)
	slots, slotTime, step, _ := indicatorTestInput(start, len(bars))
	now := start.Add(20*time.Hour + 30*time.Minute) // slot 20 is still forming
	rsi, _ := buildChartIndicators(bars, nil, slots, slotTime, len(bars), true, "upbit", "1h", step, now)
	var entry jRSIPeriod
	for _, item := range rsi.Periods {
		if item.Period == 14 {
			entry = item
		}
	}
	if entry.Forming == nil || entry.Forming.V == nil {
		t.Fatalf("forming bar has no RSI: %+v", entry)
	}
	if entry.Forming.T != start.Add(20*time.Hour).Unix() {
		t.Errorf("forming T = %d", entry.Forming.T)
	}
	// The confirmed series stops at slot 19; slot 20 is whitespace.
	foundFormingWhitespace := false
	var lastConfirmed *float64
	for _, pt := range entry.Points {
		if pt.T == start.Add(20*time.Hour).Unix() {
			if pt.V != nil {
				t.Errorf("forming slot must not be in confirmed RSI: %+v", pt)
			}
			foundFormingWhitespace = true
		} else if pt.V != nil {
			lastConfirmed = pt.V
		}
	}
	if !foundFormingWhitespace || lastConfirmed == nil {
		t.Errorf("confirmed points = %+v", entry.Points)
	}
	// Provisional RSI uses the confirmed smoothings up to slot 19 plus slot 20.
	ref := referenceRSI(values[:20], 14)
	if lastConfirmed == nil || math.Abs(*lastConfirmed-ref[19]) > 1e-6 {
		t.Errorf("last confirmed RSI = %v, want %v", lastConfirmed, ref[19])
	}
	// Continue the reference one smoothing step with the forming close.
	gain, loss := 0.0, 0.0
	for i := 1; i <= 14; i++ {
		d := values[i] - values[i-1]
		if d > 0 {
			gain += d
		} else {
			loss -= d
		}
	}
	gain /= 14
	loss /= 14
	for i := 15; i <= 19; i++ {
		d := values[i] - values[i-1]
		g, l := 0.0, 0.0
		if d > 0 {
			g = d
		} else {
			l = -d
		}
		gain = (gain*13 + g) / 14
		loss = (loss*13 + l) / 14
	}
	d := values[20] - values[19]
	g, l := 0.0, 0.0
	if d > 0 {
		g = d
	} else {
		l = -d
	}
	gain = (gain*13 + g) / 14
	loss = (loss*13 + l) / 14
	wantForming := refRSIValue(gain, loss)
	if math.Abs(*entry.Forming.V-wantForming) > 1e-6 {
		t.Errorf("forming RSI = %v, want %v", *entry.Forming.V, wantForming)
	}
}

func TestMovingAverageValuesAndSlopeLabels(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	const n = 230
	values := make([]float64, n)
	closes := make([]string, n)
	for i := range values {
		closes[i] = strconv.FormatFloat(100+float64(i)*0.7+6*math.Sin(float64(i)/9), 'f', 6, 64)
		values[i], _ = strconv.ParseFloat(closes[i], 64)
	}
	bars := indicatorTestBars(closes, start)
	slots, slotTime, step, now := indicatorTestInput(start, len(bars))
	_, ma := buildChartIndicators(bars, nil, slots, slotTime, len(bars), true, "upbit", "1h", step, now)
	for _, entry := range ma {
		switch entry.Kind {
		case "sma":
			assertSeriesValues(t, "sma"+strconv.Itoa(entry.Period), entry.Points, start, refSMA(values, entry.Period))
		case "ema":
			assertSeriesValues(t, "ema"+strconv.Itoa(entry.Period), entry.Points, start, refEMA(values, entry.Period))
		}
		wantSlope := "평평"
		// Read the reference values' last five and classify with the stated 0.1% threshold.
		ref := refSMA(values, entry.Period)
		if entry.Kind == "ema" {
			ref = refEMA(values, entry.Period)
		}
		var seriesVals []float64
		for _, v := range ref {
			if !math.IsNaN(v) {
				seriesVals = append(seriesVals, v)
			}
		}
		if len(seriesVals) >= 2 {
			tail := seriesVals[max(0, len(seriesVals)-5):]
			first, last := tail[0], tail[len(tail)-1]
			change := (last - first) / math.Abs(first)
			if change > maSlopeThreshold {
				wantSlope = "상승"
			} else if change < -maSlopeThreshold {
				wantSlope = "하락"
			}
		}
		if entry.Slope != wantSlope {
			t.Errorf("%s%d slope = %q, want %q", entry.Kind, entry.Period, entry.Slope, wantSlope)
		}
	}
	if ma[0].Slope != "상승" {
		t.Errorf("rising fixture slope = %q, want 상승", ma[0].Slope)
	}

	// The slope reads the last N=5 values and uses the 0.1% threshold.
	cases := []struct {
		values []float64
		want   string
	}{
		{[]float64{1, 2, 3, 4, 5}, "상승"},
		{[]float64{5, 4, 3, 2, 1}, "하락"},
		{[]float64{5, 5, 5, 5, 5}, "평평"},
		{[]float64{100, 200, 300, 100, 100.09}, "평평"},
		{[]float64{100, 200, 300, 100, 100.11}, "상승"},
		{[]float64{10, 20, 30, 40, 30, 20, 10}, "하락"},
		{[]float64{10, 20, 30, 40, 40, 40, 40, 40, 40}, "평평"},
	}
	for _, tc := range cases {
		if got := maSlopeLabel(tc.values); got != tc.want {
			t.Errorf("maSlopeLabel(%v) = %q, want %q", tc.values, got, tc.want)
		}
	}
}

func TestChartDataHasIndicatorControlsAndSeries(t *testing.T) {
	body := request(t, chartHandler(t, newChartUpstream(t)), "GET", chartPath+"1h", true, 200)
	d := chartJSON(t, body)
	if d.RSI == nil || len(d.RSI.Periods) != 3 || d.RSI.Default != 14 {
		t.Fatalf("rsi = %+v", d.RSI)
	}
	periods := map[int]bool{}
	for _, entry := range d.RSI.Periods {
		periods[entry.Period] = true
	}
	for _, p := range []int{7, 14, 21} {
		if !periods[p] {
			t.Errorf("rsi period %d missing: %+v", p, d.RSI.Periods)
		}
	}
	if len(d.MA) != 6 {
		t.Fatalf("ma series = %d, want 6", len(d.MA))
	}
	kinds := map[string]map[int]string{}
	for _, entry := range d.MA {
		if kinds[entry.Kind] == nil {
			kinds[entry.Kind] = map[int]string{}
		}
		kinds[entry.Kind][entry.Period] = entry.Slope
	}
	for _, kind := range []string{"sma", "ema"} {
		for _, period := range []int{20, 50, 200} {
			if _, ok := kinds[kind][period]; !ok {
				t.Errorf("%s%d missing: %+v", kind, period, d.MA)
			}
		}
	}
	requireText(t, body,
		`class="chart-tools chart-indicators"`,
		`class="chart-rsi-period-select"`,
		`<option value="7"`,
		`<option value="14" selected`,
		`<option value="21"`,
		`class="chart-ma-kind"`,
		`class="chart-ma-period"`,
		`aria-label="이동평균선"`,
		`<option value="20"`,
		`<option value="50"`,
		`<option value="200"`,
	)
	// The phone width comes first: the indicator controls keep their touch
	// height and wrap inside the chart tools at phone width.
	css, err := os.ReadFile("assets/app.css")
	if err != nil {
		t.Fatal(err)
	}
	_, phone, found := strings.Cut(string(css), "@media (max-width: 599.98px) {")
	if !found {
		t.Fatal("app.css has no phone block")
	}
	phone, _, _ = strings.Cut(phone, "\n}\n")
	requireText(t, phone,
		".chart-rsi-period, .chart-ma-slot { min-height: 36px; }",
		".chart-indicators select { min-height: 36px; max-width: 7.5rem; }",
	)
}

func TestTrailingFormingBarKeepsConfirmedMASlope(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	closes := make([]string, 40)
	for i := range closes {
		closes[i] = strconv.FormatFloat(100+float64(i)*2, 'f', 0, 64)
	}
	bars := indicatorTestBars(closes, start)
	slots, slotTime, step, _ := indicatorTestInput(start, len(bars))
	now := start.Add(time.Duration(len(bars)-1)*time.Hour + 30*time.Minute)
	rsi, ma := buildChartIndicators(bars, nil, slots, slotTime, len(bars), true, "upbit", "1h", step, now)
	for _, period := range rsi.Periods {
		if period.Forming == nil || period.Forming.V == nil {
			t.Errorf("forming RSI(%d) missing: %+v", period.Period, period)
		}
	}
	for _, entry := range ma {
		if entry.Period == 20 && entry.Slope != "상승" {
			t.Errorf("trailing forming bar changed %s20 slope to %q, want 상승", entry.Kind, entry.Slope)
		}
	}

	// A missing/unknown final bar still clears the slope samples as before.
	gapped := append([]chartBar(nil), bars...)
	last := len(gapped) - 1
	gapped[last].Partial = true
	_, ma = buildChartIndicators(gapped, nil, slots, slotTime, len(gapped), true, "upbit", "1h", step, now)
	for _, entry := range ma {
		if entry.Period == 20 && entry.Slope != "평평" {
			t.Errorf("partial final bar %s20 slope = %q, want 평평", entry.Kind, entry.Slope)
		}
	}
}

func TestIndicatorConfirmationUsesActualBarEnd(t *testing.T) {
	start := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	closes := make([]string, 22)
	for i := range closes {
		closes[i] = strconv.FormatFloat(100+float64(i)*1.5, 'f', 0, 64)
	}
	bars := indicatorTestBars(closes, start)
	for i := range bars {
		bars[i].End = bars[i].At.Add(30 * time.Minute) // session-length buckets close early
	}
	slots, slotTime, step, _ := indicatorTestInput(start, len(bars))
	now := bars[len(bars)-1].End.Add(15 * time.Minute) // after close, before at+step
	rsi, _ := buildChartIndicators(bars, nil, slots, slotTime, len(bars), true, "upbit", "1h", step, now)
	for _, period := range rsi.Periods {
		if period.Forming != nil {
			t.Errorf("closed bar with End <= now classified forming: %+v", period.Forming)
		}
		if period.Period == 7 {
			last := period.Points[len(period.Points)-1]
			if last.V == nil {
				t.Errorf("closed final bar excluded from RSI(7): %+v", period.Points)
			}
		}
	}
}

func TestDailyChartLoadsHistoryFor200Presets(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	var requested time.Time
	src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		requested = q.From
		out := chartseries.Result{Source: chartseries.Database}
		for at, i := q.From, 0; at.Before(q.Until); at, i = at.Add(24*time.Hour), i+1 {
			s := strconv.FormatFloat(100+float64(i)*0.2, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "upbit", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(24 * time.Hour), Complete: true, Expected: 1440, Present: 1440,
			})
		}
		return out, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartPath+"1d", true, 200))
	from, _ := chartDateWindow(now, 180)
	// 14-day read margin plus the indicator warmup before the window.
	warmupFrom := from.Add(-14*24*time.Hour - indicatorWarmupSpan("upbit", "1d"))
	if !requested.Equal(warmupFrom) {
		t.Fatalf("daily read started at %s, want warmup start %s", requested, warmupFrom)
	}
	firstT, lastT := d.FirstT, d.LastT
	foundSMA, foundEMA := false, false
	for _, entry := range d.MA {
		if entry.Period != 200 {
			continue
		}
		var firstValue *float64
		for _, pt := range entry.Points {
			if pt.T < firstT || pt.T > lastT {
				t.Errorf("%s200 point %d outside display window %d..%d", entry.Kind, pt.T, firstT, lastT)
			}
			if pt.T == firstT && pt.V != nil {
				firstValue = pt.V
			}
		}
		if firstValue == nil {
			t.Errorf("%s200 has no value at the first displayed bar: %+v", entry.Kind, entry.Points[:min(2, len(entry.Points))])
		} else if entry.Kind == "sma" {
			foundSMA = true
		} else {
			foundEMA = true
		}
	}
	if !foundSMA || !foundEMA {
		t.Errorf("SMA200=%v EMA200=%v at first displayed bar", foundSMA, foundEMA)
	}
}

type indicatorBinanceSource struct {
	klines []binancepublic.Kline
}

func (f indicatorBinanceSource) SpotInstruments(context.Context, string) ([]binancepublic.Instrument, error) {
	return nil, nil
}

func (f indicatorBinanceSource) ClosedUntil(_ context.Context, _ string, _ string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	var fit []binancepublic.Kline
	for _, k := range f.klines {
		if !k.Close.After(cutoff) {
			fit = append(fit, k)
		}
	}
	if len(fit) > count {
		fit = fit[len(fit)-count:]
	}
	return fit, nil
}

func (f indicatorBinanceSource) ClosedRange(_ context.Context, _, _ string, from, until time.Time) ([]binancepublic.Kline, error) {
	var fit []binancepublic.Kline
	for _, k := range f.klines {
		if !k.Open.Before(from) && !k.Close.After(until) {
			fit = append(fit, k)
		}
	}
	return fit, nil
}

func TestChartWarmupFailureDegradesChart(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 180)
	displayFrom := from.Add(-14 * 24 * time.Hour)
	src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		if q.From.Before(displayFrom) {
			return chartseries.Result{}, errors.New("historical read failed")
		}
		out := chartseries.Result{Source: chartseries.Database}
		for at, i := q.From, 0; at.Before(q.Until); at, i = at.Add(24*time.Hour), i+1 {
			s := strconv.FormatFloat(100+float64(i)*0.2, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "upbit", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(24 * time.Hour), Complete: true, Expected: 1440, Present: 1440,
			})
		}
		return out, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartPath+"1d", true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("displayed bars dropped after historical read failure: %+v", d)
	}
}

func TestEquityWarmupReadsStayChunkedAndKeepRecentBars(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var maxSpan time.Duration
	src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		mu.Lock()
		if span := q.Until.Sub(q.From); span > maxSpan {
			maxSpan = span
		}
		mu.Unlock()
		// Simulate the stored reader's 60,000-minute row cap: a single long
		// request only covers its oldest 41 days.
		end := q.Until
		if end.Sub(q.From) > 41*24*time.Hour {
			end = q.From.Add(41 * 24 * time.Hour)
		}
		out := chartseries.Result{Source: chartseries.Database}
		for at, i := q.From, 0; at.Before(end); at, i = at.Add(time.Hour), i+1 {
			s := strconv.FormatFloat(100+float64(i)*0.1, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(time.Hour), Complete: true, Expected: 60, Present: 60,
			})
		}
		return out, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartLink("kr", "005930", "1h"), true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("recent displayed bars were pushed out by warmup")
	}
	if maxSpan > 32*24*time.Hour {
		t.Fatalf("warmup/display request span = %v, want bounded chunks", maxSpan)
	}
	found := false
	for _, entry := range d.MA {
		if entry.Period != 200 {
			continue
		}
		for _, pt := range entry.Points {
			if pt.T == d.FirstT && pt.V != nil {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("200-period overlay missing after chunked warmup: %+v", d.MA)
	}
}

func TestContextFirstCacheStillLoadsDailyWarmup(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	var reads []chartseries.Request
	src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		mu.Lock()
		reads = append(reads, q)
		mu.Unlock()
		out := chartseries.Result{Source: chartseries.Database}
		for at, i := q.From, 0; at.Before(q.Until); at, i = at.Add(24*time.Hour), i+1 {
			s := strconv.FormatFloat(100+float64(i)*0.2, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "upbit", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(24 * time.Hour), Complete: true, Expected: 1440, Present: 1440,
			})
		}
		return out, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	_ = request(t, h, "GET", chartDataLink("upbit", "KRW-BTC", "1d")+"&panels=context", false, 200)
	d := chartJSON(t, request(t, h, "GET", chartPath+"1d", true, 200))
	from, _ := chartDateWindow(now, 180)
	extended := false
	mu.Lock()
	for _, q := range reads {
		if q.From.Before(from.Add(-200 * 24 * time.Hour)) {
			extended = true
		}
	}
	readCount := len(reads)
	mu.Unlock()
	if !extended {
		t.Fatalf("context/full cache result carried no indicator warmup: reads=%d", readCount)
	}
	for _, entry := range d.MA {
		if entry.Period != 200 {
			continue
		}
		found := false
		for _, pt := range entry.Points {
			if pt.T == d.FirstT && pt.V != nil {
				found = true
			}
		}
		if !found {
			t.Errorf("%s200 missing after context-first request", entry.Kind)
		}
	}
}

func TestBinanceHourlyChart200OverlaysStartAtFirstCandle(t *testing.T) {
	start := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(600 * time.Hour)
	klines := make([]binancepublic.Kline, 600)
	for i := range klines {
		open := start.Add(time.Duration(i) * time.Hour)
		price := strconv.FormatFloat(100+float64(i)*0.2, 'f', 2, 64)
		klines[i] = binancepublic.Kline{Open: open, Close: open.Add(time.Hour), O: price, H: price, L: price, C: price, BaseVolume: "1"}
	}
	s := server{binance: indicatorBinanceSource{klines: klines}}
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	view := chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
	in, ok := s.binanceBars(context.Background(), &view, "BTCUSDT", "1h", 14, now, true)
	if !ok {
		t.Fatalf("binanceBars failed: %s", view.Err)
	}
	if len(in.warmup) < indicatorMaxMAPeriod {
		t.Fatalf("hourly warmup bars = %d, want at least %d", len(in.warmup), indicatorMaxMAPeriod)
	}
	in.step, in.tf, in.now = time.Hour, "1h", now
	buildView := chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
	buildChartData(&buildView, in)
	if buildView.Data == nil {
		t.Fatal("chart data missing")
	}
	for _, entry := range buildView.Data.MA {
		if entry.Period != 200 {
			continue
		}
		found := false
		for _, pt := range entry.Points {
			if pt.T == buildView.Data.FirstT && pt.V != nil {
				found = true
			}
		}
		if !found {
			t.Errorf("%s200 does not start at first displayed candle: %+v", entry.Kind, entry.Points[:min(2, len(entry.Points))])
		}
	}
}

func TestBinanceDailyChartLoadsWarmupHistory(t *testing.T) {
	start := time.Date(2025, 11, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(400 * 24 * time.Hour)
	klines := make([]binancepublic.Kline, 400)
	for i := range klines {
		open := start.Add(time.Duration(i) * 24 * time.Hour)
		price := strconv.FormatFloat(100+float64(i)*0.5, 'f', 2, 64)
		klines[i] = binancepublic.Kline{Open: open, Close: open.Add(24 * time.Hour), O: price, H: price, L: price, C: price, BaseVolume: "1"}
	}
	s := server{binance: indicatorBinanceSource{klines: klines}}
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	view := chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1d"}
	in, ok := s.binanceBars(context.Background(), &view, "BTCUSDT", "1d", 180, now, true)
	if !ok {
		t.Fatalf("binanceBars failed: %s", view.Err)
	}
	if len(in.bars) != topdown.BinanceCount("1d", 180) {
		t.Fatalf("display bars = %d, want %d", len(in.bars), topdown.BinanceCount("1d", 180))
	}
	if len(in.warmup) < indicatorMaxMAPeriod {
		t.Fatalf("warmup bars = %d, want at least %d", len(in.warmup), indicatorMaxMAPeriod)
	}
	if !in.warmup[len(in.warmup)-1].At.Before(in.bars[0].At) {
		t.Fatalf("warmup tail overlaps display: %s >= %s", in.warmup[len(in.warmup)-1].At, in.bars[0].At)
	}
}

func TestCompactEquityGapsBreakIndicators(t *testing.T) {
	// Ten consecutive 1h bars, a missing mid-session bar, then ten more bars.
	// Follows is true only inside each contiguous run; the gap between the runs
	// is detected by topdown.Consecutive, while a normal overnight rollover
	// (last session bar ending 15:30 KST to 09:00 KST next day) stays continuous.
	var bars []chartBar
	var slots []int
	appendRun := func(day time.Time, firstHour, count int, base float64) {
		for i := range count {
			at := day.Add(time.Duration(firstHour+i) * time.Hour)
			close := strconv.FormatFloat(base+float64(i), 'f', 0, 64)
			b := chartBar{At: at, End: at.Add(time.Hour), Known: true, CloseS: close}
			b.Follows = i > 0
			slots = append(slots, len(bars))
			bars = append(bars, b)
		}
	}
	day1 := time.Date(2026, 1, 5, 0, 0, 0, 0, kst).Add(9 * time.Hour)
	appendRun(day1, 0, 10, 100)
	// Same session: missing one hour between the runs, so Follows on the first
	// bar of the second run is false and it is not a regular session rollover.
	appendRun(day1, 12, 10, 200)
	slotTime := func(slot int) time.Time { return bars[slot].At }
	now := bars[len(bars)-1].At.Add(2 * time.Hour)
	timeline := indicatorTimelineAll(bars, nil, slots, slotTime, len(bars), false, "kr", "1h", time.Hour, now)
	if len(timeline) != len(bars)+1 {
		t.Fatalf("compact timeline = %d entries, want %d with one synthetic gap", len(timeline), len(bars)+1)
	}
	if timeline[10].state != indicatorGap || !timeline[10].at.Equal(bars[9].At.Add(time.Hour)) {
		t.Fatalf("missing mid-session bar did not insert a gap: %+v", timeline[10])
	}
	rsi, _ := buildChartIndicators(bars, nil, slots, slotTime, len(bars), false, "kr", "1h", time.Hour, now)
	var entry jRSIPeriod
	for _, item := range rsi.Periods {
		if item.Period == 7 {
			entry = item
		}
	}
	points := map[int64]*float64{}
	present := map[int64]bool{}
	for _, pt := range entry.Points {
		points[pt.T], present[pt.T] = pt.V, true
	}
	// The gap whitespace separates the two runs, and the second run restarts
	// from its own closes.
	gapT := bars[9].At.Add(time.Hour).Unix()
	if !present[gapT] || points[gapT] != nil {
		t.Errorf("gap point = present %v value %v", present[gapT], points[gapT])
	}
	if points[entry.Points[0].T] == nil {
		t.Errorf("pre-gap run missing values: %+v", entry.Points)
	}
	last := entry.Points[len(entry.Points)-1]
	if last.V == nil {
		t.Errorf("post-gap run missing values: %+v", entry.Points)
	}

	// Normal session rollover must not insert a gap.
	prev := chartBar{At: time.Date(2026, 1, 2, 15, 0, 0, 0, kst), End: time.Date(2026, 1, 2, 15, 30, 0, 0, kst), Known: true, CloseS: "100"}
	next := chartBar{At: time.Date(2026, 1, 5, 9, 0, 0, 0, kst), End: time.Date(2026, 1, 5, 10, 0, 0, 0, kst), Known: true, CloseS: "101"}
	roll := indicatorTimelineAll([]chartBar{prev, next}, nil, []int{0, 1}, func(i int) time.Time { return []time.Time{prev.At, next.At}[i] }, 2, false, "kr", "1h", time.Hour, next.End.Add(time.Hour))
	if len(roll) != 2 {
		t.Fatalf("normal session rollover inserted a gap: %+v", roll)
	}
}

func isKRTradingDay(day time.Time) bool {
	return chartseries.RegularBarsBetween("kr", day.AddDate(0, 0, -1), day, 24*time.Hour) == 1
}

func TestEquityWarmupSelectsDisplayVenueAndJoinGapResets(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 180)
	closeFor := func(day time.Time, venue string) string {
		n := float64(day.Unix() / 86400)
		if venue == "KRX" {
			return strconv.FormatFloat(100+n*0.1, 'f', 4, 64)
		}
		return strconv.FormatFloat(1000+n*7, 'f', 4, 64)
	}
	source := func(skip time.Time) testChartSource {
		return func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
			out := chartseries.Result{Source: chartseries.Database}
			for at := q.From; at.Before(q.Until); at = at.AddDate(0, 0, 1) {
				local := at.In(kst)
				day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, kst)
				if !isKRTradingDay(day) {
					continue
				}
				if !skip.IsZero() && day.Equal(skip) {
					continue
				}
				for _, venue := range []string{"KRX", "NTX"} {
					s := closeFor(day, venue)
					out.Bars = append(out.Bars, chartseries.Bar{
						Row: chartseries.Row{At: day, Venue: venue, Open: s, High: s, Low: s, Close: s, Volume: "1"},
						End: day.Add(24 * time.Hour), Complete: true, Expected: 1, Present: 1,
					})
				}
			}
			return out, nil
		}
	}
	handler := func(src testChartSource) http.Handler {
		h := chartHandler(t, newChartUpstream(t), WithChart(src))
		nowFunc = func() time.Time { return now }
		t.Cleanup(func() { nowFunc = time.Now })
		return h
	}
	d := chartJSON(t, request(t, handler(source(time.Time{})), "GET", chartLink("kr", "005930", "1d"), true, 200))
	firstDisplay := time.Unix(d.FirstT, 0).In(kst)
	firstDisplay = time.Date(firstDisplay.Year(), firstDisplay.Month(), firstDisplay.Day(), 0, 0, 0, 0, kst)
	start := from.Add(-indicatorWarmupSpan("kr", "1d"))
	var closes []float64
	for day := start.In(kst); !day.After(firstDisplay); day = day.AddDate(0, 0, 1) {
		day = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, kst)
		if !isKRTradingDay(day) {
			continue
		}
		v, _ := strconv.ParseFloat(closeFor(day, "KRX"), 64)
		closes = append(closes, v)
	}
	if len(closes) < indicatorMaxMAPeriod {
		t.Fatalf("fixture closes = %d, want at least %d", len(closes), indicatorMaxMAPeriod)
	}
	sma := refSMA(closes, indicatorMaxMAPeriod)
	ema := refEMA(closes, indicatorMaxMAPeriod)
	wantSMA, wantEMA := sma[len(closes)-1], ema[len(closes)-1]
	check200 := func(t *testing.T, d chartData, wantSMA, wantEMA float64) {
		t.Helper()
		found := map[string]float64{}
		for _, entry := range d.MA {
			if entry.Period != indicatorMaxMAPeriod {
				continue
			}
			for _, pt := range entry.Points {
				if pt.T == d.FirstT && pt.V != nil {
					found[entry.Kind] = *pt.V
				}
			}
		}
		for kind, want := range map[string]float64{"sma": wantSMA, "ema": wantEMA} {
			got, ok := found[kind]
			if !ok {
				t.Errorf("%s200 missing at first displayed bar (KRX venue selected): %+v", kind, d.MA)
				continue
			}
			if math.Abs(got-want) > 1e-6 {
				t.Errorf("%s200 = %v, want KRX reference %v", kind, got, want)
			}
		}
	}
	check200(t, d, wantSMA, wantEMA)

	// Remove the candle at the history/display join: both indicator windows
	// reset, so the 200-period overlays cannot appear inside the short display.
	join := firstDisplay.AddDate(0, 0, -1)
	for !isKRTradingDay(join) {
		join = join.AddDate(0, 0, -1)
	}
	d2 := chartJSON(t, request(t, handler(source(join)), "GET", chartLink("kr", "005930", "1d"), true, 200))
	for _, entry := range d2.MA {
		if entry.Period != indicatorMaxMAPeriod {
			continue
		}
		for _, pt := range entry.Points {
			if pt.T >= d2.FirstT && pt.V != nil {
				t.Errorf("join gap did not reset %s200: %+v", entry.Kind, pt)
			}
		}
	}
}

type slowHistoryAPI struct {
	mu      sync.Mutex
	calls   int
	slowCut time.Time
}

func (a *slowHistoryAPI) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	a.mu.Lock()
	a.calls++
	slow := q.From.Before(a.slowCut)
	a.mu.Unlock()
	if slow {
		<-ctx.Done()
		return chartapi.Response{}, ctx.Err()
	}
	return chartapi.Response{}, chartapi.ErrUnsupported
}

func TestEquityWarmupUsesStoredHistoryWhenFillwireIsSlow(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 180)
	stored := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		out := chartseries.Result{Source: chartseries.Database}
		for at, i := q.From, 0; at.Before(q.Until); at, i = at.Add(24*time.Hour), i+1 {
			local := at.In(kst)
			day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, kst)
			if !isKRTradingDay(day) {
				continue
			}
			s := strconv.FormatFloat(100+float64(i)*0.1, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "KRX", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(24 * time.Hour), Complete: true, Expected: 1, Present: 1,
			})
		}
		return out, nil
	})
	api := &slowHistoryAPI{slowCut: from.Add(-30 * 24 * time.Hour)}
	readers := chartseries.Readers{API: api, Stored: stored}
	h := chartHandler(t, newChartUpstream(t), WithChart(readers))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartLink("kr", "005930", "1d"), true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("chart failed when history Fillwire was slow: %+v", d)
	}
	found := false
	for _, entry := range d.MA {
		if entry.Period != indicatorMaxMAPeriod {
			continue
		}
		for _, pt := range entry.Points {
			if pt.T == d.FirstT && pt.V != nil {
				found = true
			}
		}
	}
	if !found {
		t.Errorf("healthy stored history did not seed the 200-period overlays")
	}
	api.mu.Lock()
	calls := api.calls
	api.mu.Unlock()
	if calls != 1 {
		t.Errorf("warmup called slow Fillwire (%d API calls); want display read only (1)", calls)
	}
}

type dailyFillwireAPI struct {
	mu    sync.Mutex
	calls int
}

func (a *dailyFillwireAPI) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	a.mu.Lock()
	a.calls++
	a.mu.Unlock()
	if q.Interval != chartapi.Interval1d {
		return chartapi.Response{}, chartapi.ErrUnsupported
	}
	out := chartapi.Response{}
	at := q.From.UTC().Truncate(24 * time.Hour)
	if at.Before(q.From) {
		at = at.Add(24 * time.Hour)
	}
	for ; at.Before(q.To); at = at.Add(24 * time.Hour) {
		local := at.In(kst)
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, kst)
		if !isKRTradingDay(day) {
			continue
		}
		price := strconv.FormatFloat(100+float64(at.Unix()/86400)*0.1, 'f', 4, 64)
		bar := chartapi.Bar{Open: price, High: price, Low: price, Close: price, Volume: "1"}
		out.Bars = append(out.Bars, chartapi.BarStatus{Time: at, Status: chartapi.StatusConfirmed, Bar: &bar})
	}
	return out, nil
}

func TestEquityWarmupFallsBackToFillwireWhenStoredIsEmpty(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	storedCalls := 0
	stored := testChartSource(func(_ context.Context, _ chartseries.Request) (chartseries.Result, error) {
		storedCalls++
		return chartseries.Result{Source: chartseries.Database, Reasons: []string{"stored_unavailable"}}, nil
	})
	api := &dailyFillwireAPI{}
	readers := chartseries.Readers{API: api, Stored: stored}
	h := chartHandler(t, newChartUpstream(t), WithChart(readers))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartLink("kr", "005930", "1d"), true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("chart has no bars: %+v", d)
	}
	found := map[string]bool{}
	for _, entry := range d.MA {
		if entry.Period != indicatorMaxMAPeriod {
			continue
		}
		for _, pt := range entry.Points {
			if pt.T == d.FirstT && pt.V != nil {
				found[entry.Kind] = true
			}
		}
	}
	if !found["sma"] || !found["ema"] {
		t.Errorf("Fillwire fallback did not seed 200-period overlays after stored_unavailable: %+v", d.MA)
	}
	api.mu.Lock()
	apiCalls := api.calls
	api.mu.Unlock()
	if storedCalls == 0 || apiCalls == 0 {
		t.Errorf("storedCalls=%d apiCalls=%d, want stored-first then Fillwire fallback", storedCalls, apiCalls)
	}
}

func TestChartWarmupEmptyResultKeepsDisplayRead(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 180)
	displayFrom := from.Add(-14 * 24 * time.Hour)
	src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		if q.From.Before(displayFrom) {
			return chartseries.Result{Source: chartseries.Database, Reasons: []string{"stored_unavailable"}}, nil
		}
		out := chartseries.Result{Source: chartseries.Database}
		for at, i := q.From, 0; at.Before(q.Until); at, i = at.Add(24*time.Hour), i+1 {
			s := strconv.FormatFloat(100+float64(i)*0.2, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "upbit", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(24 * time.Hour), Complete: true, Expected: 1440, Present: 1440,
			})
		}
		return out, nil
	})
	h := chartHandler(t, newChartUpstream(t), WithChart(src))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartPath+"1d", true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("displayed bars dropped after empty warmup read without error: %+v", d)
	}
}

func require200OverlaysAtFirst(t *testing.T, d chartData) {
	t.Helper()
	found := map[string]bool{}
	for _, entry := range d.MA {
		if entry.Period != indicatorMaxMAPeriod {
			continue
		}
		for _, pt := range entry.Points {
			if pt.T == d.FirstT && pt.V != nil {
				found[entry.Kind] = true
			}
		}
	}
	if !found["sma"] || !found["ema"] {
		t.Errorf("200-period overlays missing at first displayed bar: sma=%v ema=%v; %+v", found["sma"], found["ema"], d.MA)
	}
}

func krGapDay(from time.Time, days int) time.Time {
	day := from.In(kst).AddDate(0, 0, -days)
	for !isKRTradingDay(day) {
		day = day.AddDate(0, 0, -1)
	}
	return time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
}

func krDailyStoredSource(skip, partial time.Time, latestFrom time.Time) testChartSource {
	return func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		out := chartseries.Result{Source: chartseries.Database}
		at := q.From.UTC().Truncate(24 * time.Hour)
		if at.Before(q.From) {
			at = at.Add(24 * time.Hour)
		}
		for ; at.Before(q.Until); at = at.Add(24 * time.Hour) {
			local := at.In(kst)
			day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, kst)
			if !isKRTradingDay(day) || (!skip.IsZero() && at.Equal(skip)) || (!latestFrom.IsZero() && at.Before(latestFrom)) {
				continue
			}
			s := strconv.FormatFloat(100+float64(at.Unix()/86400)*0.1, 'f', 4, 64)
			bar := chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "KRX", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(24 * time.Hour), Complete: true, Expected: 1, Present: 1,
			}
			if !partial.IsZero() && at.Equal(partial) {
				bar.Complete, bar.Expected, bar.Present = false, 1, 0
			}
			out.Bars = append(out.Bars, bar)
		}
		return out, nil
	}
}

func TestEquityWarmupFallsBackWhenStoredRunHasGap(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 180)
	gap := krGapDay(from, 30)
	stored := krDailyStoredSource(gap, time.Time{}, time.Time{})
	api := &dailyFillwireAPI{}
	h := chartHandler(t, newChartUpstream(t), WithChart(chartseries.Readers{API: api, Stored: stored}))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartLink("kr", "005930", "1d"), true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("chart has no bars: %+v", d)
	}
	require200OverlaysAtFirst(t, d)
}

func TestEquityWarmupMergeReplacesPartialStoredOverlap(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from, _ := chartDateWindow(now, 180)
	partial := krGapDay(from, 30)
	stored := krDailyStoredSource(time.Time{}, partial, from.AddDate(0, 0, -50))
	api := &dailyFillwireAPI{}
	h := chartHandler(t, newChartUpstream(t), WithChart(chartseries.Readers{API: api, Stored: stored}))
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	d := chartJSON(t, request(t, h, "GET", chartLink("kr", "005930", "1d"), true, 200))
	if len(d.Bars) == 0 {
		t.Fatalf("chart has no bars: %+v", d)
	}
	require200OverlaysAtFirst(t, d)
}

func TestWarmupOlderChunkFailureKeepsSuffixAndRetries(t *testing.T) {
	now := time.Date(2026, 12, 19, 3, 0, 0, 0, time.UTC)
	from := now.Truncate(time.Hour).Add(-2 * time.Hour)
	span := indicatorWarmupSpan("kr", "1h")
	var mu sync.Mutex
	failOld := true
	calls := 0
	olderErrors := 0
	src := testChartSource(func(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
		mu.Lock()
		calls++
		older := q.From.Before(from.Add(-indicatorWarmupChunk - 2*time.Hour))
		if older && failOld {
			olderErrors++
			mu.Unlock()
			return chartseries.Result{}, errors.New("older chunk failed")
		}
		mu.Unlock()
		out := chartseries.Result{Source: chartseries.Database}
		for at := q.From.Truncate(time.Hour); at.Before(q.Until); at = at.Add(time.Hour) {
			s := strconv.FormatFloat(100+float64(at.Unix()/3600%97)*0.1, 'f', 4, 64)
			out.Bars = append(out.Bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "KRX", Segment: "KRX_REGULAR", Open: s, High: s, Low: s, Close: s, Volume: "1"},
				End: at.Add(time.Hour), Complete: true, Expected: 60, Present: 60,
			})
		}
		return out, nil
	})
	s := server{chart: src, reads: newRunReads()}
	q := chartseries.Request{Market: "kr", Symbol: "005930", TF: "1h", From: from, Until: from.Add(14 * 24 * time.Hour), AsOf: now}
	first := s.indicatorWarmupBars(context.Background(), q, from, span, "KRX", "KRX_REGULAR")
	if len(first) == 0 {
		t.Fatal("newer suffix was discarded after an older chunk failed")
	}
	for _, b := range first {
		if b.At.Before(from.Add(-indicatorWarmupChunk)) {
			t.Errorf("older failed chunk leaked into suffix: %s", b.At)
		}
	}
	mu.Lock()
	failOld = false
	callsBefore := calls
	mu.Unlock()
	second := s.indicatorWarmupBars(context.Background(), q, from, span, "KRX", "KRX_REGULAR")
	mu.Lock()
	callsAfter := calls
	mu.Unlock()
	if callsAfter == callsBefore {
		t.Errorf("incomplete warmup coverage stayed cached instead of retrying (older errors=%d)", olderErrors)
	}
	if len(second) <= len(first) {
		t.Errorf("retry did not load the older chunk: %d -> %d bars", len(first), len(second))
	}
}

func TestChartIndicatorScript(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node is not installed")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, node, "--test", "chart-indicators.test.cjs").CombinedOutput()
	if err != nil {
		t.Fatalf("node --test chart-indicators.test.cjs: %v\n%s", err, out)
	}
}

func TestBinanceFifteenMinuteWarmupSurvivesDisplayGap(t *testing.T) {
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	step := 15 * time.Minute
	first := now.Add(-24 * time.Hour)
	gap := first.Add(60 * step)
	source := indicatorBinanceSource{}
	for at := first.Add(-201 * step); at.Before(now); at = at.Add(step) {
		if !at.Equal(gap) {
			source.klines = append(source.klines, binancepublic.Kline{Open: at, Close: at.Add(step), O: "100", H: "102", L: "98", C: "100"})
		}
	}
	v := chartView{Market: "binance", Symbol: "BTCUSDT", TF: "15m"}
	s := server{binance: source}
	in, ok := s.binanceBars(context.Background(), &v, v.Symbol, v.TF, 1, now, true)
	if !ok {
		t.Fatal("display read failed")
	}
	in.step, in.tf, in.now = step, v.TF, now
	buildChartData(&v, in)
	found := map[string]bool{}
	for _, ma := range v.Data.MA {
		if ma.Period != 200 {
			continue
		}
		for _, pt := range ma.Points {
			if pt.V == nil {
				continue
			}
			if pt.T >= gap.Unix() {
				t.Errorf("%s200 crosses the gap at %d", ma.Kind, pt.T)
			}
			if pt.T == first.Unix() {
				found[ma.Kind] = true
			}
		}
	}
	if !found["sma"] || !found["ema"] {
		t.Fatalf("200-period values at first displayed candle = %v", found)
	}
}
