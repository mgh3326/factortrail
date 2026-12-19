package board

import (
	"context"
	"math"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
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
	rsi, ma := buildChartIndicators(bars, slots, slotTime, len(bars), step, now)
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
	rsi, _ = buildChartIndicators(bars, slots, slotTime, len(bars), step, now)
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
	rsi, _ := buildChartIndicators(bars, slots, slotTime, n, time.Hour, now)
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
	rsi, _ := buildChartIndicators(bars, slots, slotTime, len(bars), step, now)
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
	_, ma := buildChartIndicators(bars, slots, slotTime, len(bars), step, now)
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
