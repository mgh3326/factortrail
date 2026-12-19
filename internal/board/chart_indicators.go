package board

import (
	"math"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/topdown"
)

// RSI and moving-average overlays (hk 9349). Everything is computed here on
// the chart's confirmed bars; the browser only selects and draws a precomputed
// series.
const (
	rsiDefaultPeriod = 14
	// indicatorMaxMAPeriod is the longest preset; the chart reads enough history
	// before its window to initialize it.
	indicatorMaxMAPeriod = 200
	// maSlopeWindow is the number of values the slope label reads.
	maSlopeWindow = 5
	// maSlopeThreshold is the relative change across those N=5 values that
	// decides a direction: |last-first|/|first| > 0.1% is up or down, else flat.
	maSlopeThreshold = 0.001
)

var (
	rsiPeriods  = []int{7, 14, 21}
	rsiLevels   = []float64{30, 50, 70}
	maPeriods   = []int{20, 50, indicatorMaxMAPeriod}
	maKinds     = []string{"sma", "ema"}
	maSlotCount = 3
)

// indicatorWarmupSpan is how much history before the chart window is read so
// the 200-period presets can initialize. Equities trade part of the day, so
// their calendar span is wider than the number of bars times step.
func indicatorWarmupSpan(market, tf string) time.Duration {
	if market == "kr" || market == "us" {
		switch tf {
		case "1d":
			return 320 * 24 * time.Hour
		case "1h":
			return 60 * 24 * time.Hour
		case "4h":
			return 180 * 24 * time.Hour
		}
	}
	return time.Duration(indicatorMaxMAPeriod+2) * chartStep(tf)
}

// jIndicatorPoint is one drawn value. A point without V is a whitespace point:
// it keeps the line broken at a gap or warmup slot instead of bridging it.
type jIndicatorPoint struct {
	T int64    `json:"t"`
	V *float64 `json:"v,omitempty"`
}

type jRSIPeriod struct {
	Period      int               `json:"period"`
	Divergences []jDivergence     `json:"divergences,omitempty"`
	Points      []jIndicatorPoint `json:"points"`
	Forming     *jIndicatorPoint  `json:"forming,omitempty"`
}

type jRSI struct {
	Periods []jRSIPeriod `json:"periods"`
	Default int          `json:"default"`
	Levels  []float64    `json:"levels"`
}

type jMA struct {
	Kind   string            `json:"kind"` // sma | ema
	Period int               `json:"period"`
	Points []jIndicatorPoint `json:"points"`
	Slope  string            `json:"slope"` // 상승 | 하락 | 평평
}

// MASlots numbers the three operator overlay selectors.
func (chartData) MASlots() []int {
	slots := make([]int, maSlotCount)
	for i := range slots {
		slots[i] = i + 1
	}
	return slots
}

const (
	indicatorGap uint8 = iota
	indicatorConfirmed
	indicatorForming
)

type indicatorBar struct {
	at    time.Time
	close float64
	state uint8
}

func indicatorBarState(b chartBar, at time.Time, step time.Duration, now time.Time) indicatorBar {
	out := indicatorBar{at: at, state: indicatorGap}
	if !b.Known || b.Partial {
		return out
	}
	close, ok := parseFloat(b.CloseS)
	if !ok || math.IsNaN(close) || math.IsInf(close, 0) {
		return out
	}
	end := b.End
	if end.IsZero() {
		end = at.Add(step)
	}
	switch {
	case !end.After(now):
		out.state, out.close = indicatorConfirmed, close
	case !at.After(now):
		out.state, out.close = indicatorForming, close
	}
	return out
}

// indicatorTimelineAll builds the indicator timeline over the warmup bars
// before the window and the displayed bars. Continuous charts (crypto) keep a
// slot per step so missing slots are gaps; compact equity charts keep their
// bars and insert a gap wherever the bars are not consecutive.
func indicatorTimelineAll(bars, warmup []chartBar, slots []int, slotTime func(int) time.Time, n int, continuous bool, market, tf string, step time.Duration, now time.Time) []indicatorBar {
	if continuous {
		base := slotTime(0)
		bySlot := map[int]chartBar{}
		minSlot := 0
		for _, b := range warmup {
			delta := b.At.Sub(base)
			if b.At.IsZero() || delta%step != 0 {
				continue
			}
			slot := int(delta / step)
			if slot < minSlot {
				minSlot = slot
			}
			bySlot[slot] = b
		}
		for i, b := range bars {
			if i >= len(slots) {
				break
			}
			bySlot[slots[i]] = b
		}
		timeline := make([]indicatorBar, 0, n-minSlot)
		for slot := minSlot; slot < n; slot++ {
			at := base.Add(time.Duration(slot) * step)
			if b, ok := bySlot[slot]; ok {
				timeline = append(timeline, indicatorBarState(b, at, step, now))
				continue
			}
			timeline = append(timeline, indicatorBar{at: at, state: indicatorGap})
		}
		return timeline
	}
	combined := make([]chartBar, 0, len(warmup)+len(bars))
	combined = append(combined, warmup...)
	combined = append(combined, bars...)
	sort.SliceStable(combined, func(i, j int) bool { return combined[i].At.Before(combined[j].At) })
	timeline := make([]indicatorBar, 0, len(combined)*2)
	var prev chartBar
	havePrev := false
	for _, b := range combined {
		if havePrev && !topdown.Consecutive(market, tf, prev, b) {
			gapAt := prev.At.Add(step)
			if !gapAt.Before(b.At) {
				gapAt = b.At.Add(-time.Second)
			}
			timeline = append(timeline, indicatorBar{at: gapAt, state: indicatorGap})
		}
		timeline = append(timeline, indicatorBarState(b, b.At, step, now))
		prev, havePrev = b, true
	}
	return timeline
}

func rsiFromAverages(gain, loss float64) float64 {
	if loss == 0 {
		if gain == 0 {
			return 50
		}
		return 100
	}
	rs := gain / loss
	return 100 - 100/(1+rs)
}

// computeRSI is Wilder's RSI over confirmed bars only. A gap resets the
// smoothing, so values do not bridge missing observations. The forming bar
// gets a provisional value from the smoothings before it, returned separately.
func computeRSI(timeline []indicatorBar, period int) ([]jIndicatorPoint, *jIndicatorPoint) {
	if period < 1 {
		return nil, nil
	}
	var points []jIndicatorPoint
	var forming *jIndicatorPoint
	started := false
	deltas := 0
	var sumGain, sumLoss, avgGain, avgLoss float64
	var last float64
	haveLast := false
	addPoint := func(t int64, value *float64) {
		if value == nil && !started {
			return
		}
		points = append(points, jIndicatorPoint{T: t, V: value})
		if value != nil {
			started = true
		}
	}
	reset := func() {
		deltas, sumGain, sumLoss, avgGain, avgLoss, haveLast = 0, 0, 0, 0, 0, false
	}
	for _, bar := range timeline {
		t := bar.at.Unix()
		switch bar.state {
		case indicatorConfirmed:
			if !haveLast {
				last, haveLast = bar.close, true
				addPoint(t, nil)
				continue
			}
			delta := bar.close - last
			last = bar.close
			gain, loss := 0.0, 0.0
			if delta > 0 {
				gain = delta
			} else if delta < 0 {
				loss = -delta
			}
			if deltas < period {
				sumGain += gain
				sumLoss += loss
				deltas++
				if deltas == period {
					avgGain = sumGain / float64(period)
					avgLoss = sumLoss / float64(period)
					value := rsiFromAverages(avgGain, avgLoss)
					addPoint(t, &value)
				} else {
					addPoint(t, nil)
				}
				continue
			}
			avgGain = (avgGain*float64(period-1) + gain) / float64(period)
			avgLoss = (avgLoss*float64(period-1) + loss) / float64(period)
			value := rsiFromAverages(avgGain, avgLoss)
			addPoint(t, &value)
		case indicatorForming:
			addPoint(t, nil)
			if haveLast && deltas >= period {
				delta := bar.close - last
				gain, loss := 0.0, 0.0
				if delta > 0 {
					gain = delta
				} else if delta < 0 {
					loss = -delta
				}
				gain = (avgGain*float64(period-1) + gain) / float64(period)
				loss = (avgLoss*float64(period-1) + loss) / float64(period)
				value := rsiFromAverages(gain, loss)
				forming = &jIndicatorPoint{T: t, V: &value}
			}
			reset()
		default:
			addPoint(t, nil)
			reset()
		}
	}
	return points, forming
}

// maSlopeLabel reads the last N=5 values of a line. A relative change greater
// than maSlopeThreshold (0.1%) is up or down; anything inside it is flat.
func maSlopeLabel(values []float64) string {
	if len(values) < 2 {
		return "평평"
	}
	n := min(len(values), maSlopeWindow)
	first, last := values[len(values)-n], values[len(values)-1]
	base := math.Abs(first)
	if base == 0 {
		base = math.Abs(last)
	}
	if base == 0 {
		return "평평"
	}
	change := (last - first) / base
	switch {
	case change > maSlopeThreshold:
		return "상승"
	case change < -maSlopeThreshold:
		return "하락"
	default:
		return "평평"
	}
}

// computeMA is the simple or exponential moving average on confirmed bars, with
// a gap resetting the window. A trailing forming bar leaves the confirmed slope
// samples alone; the slope is read from the last five values of the run.
func computeMA(timeline []indicatorBar, kind string, period int) ([]jIndicatorPoint, string) {
	if period < 1 {
		return nil, "평평"
	}
	var points []jIndicatorPoint
	started := false
	var closes []float64
	var values []float64
	count := 0
	var seedSum, ema float64
	pendingBreak := false
	appendPoint := func(t int64, value *float64) {
		if value == nil && !started {
			return
		}
		points = append(points, jIndicatorPoint{T: t, V: value})
		if value != nil {
			started = true
			values = append(values, *value)
		}
	}
	resetWindow := func() {
		closes = nil
		count = 0
		seedSum, ema = 0, 0
	}
	reset := func() {
		resetWindow()
		values = nil
		pendingBreak = false
	}
	for _, bar := range timeline {
		t := bar.at.Unix()
		switch bar.state {
		case indicatorForming:
			appendPoint(t, nil)
			resetWindow()
			pendingBreak = true
			continue
		case indicatorConfirmed:
			if pendingBreak {
				values = nil
				pendingBreak = false
			}
		default:
			appendPoint(t, nil)
			reset()
			continue
		}
		var value *float64
		switch kind {
		case "sma":
			closes = append(closes, bar.close)
			if len(closes) > period {
				closes = closes[1:]
			}
			if len(closes) == period {
				sum := 0.0
				for _, c := range closes {
					sum += c
				}
				v := sum / float64(period)
				value = &v
			}
		case "ema":
			count++
			if count < period {
				seedSum += bar.close
			} else if count == period {
				seedSum += bar.close
				ema = seedSum / float64(period)
				v := ema
				value = &v
			} else {
				alpha := 2 / float64(period+1)
				ema = alpha*bar.close + (1-alpha)*ema
				v := ema
				value = &v
			}
		}
		appendPoint(t, value)
	}
	return points, maSlopeLabel(values)
}

func trimIndicatorPoints(points []jIndicatorPoint, firstT, lastT int64) []jIndicatorPoint {
	var out []jIndicatorPoint
	for _, pt := range points {
		if pt.T < firstT || pt.T > lastT {
			continue
		}
		out = append(out, pt)
	}
	return out
}

// buildChartIndicators returns the precomputed RSI panes and moving-average
// overlays for the chart data. Warmup bars feed the calculation only; output
// is trimmed to the displayed window [slotTime(0), slotTime(n-1)].
func buildChartIndicators(bars, warmup []chartBar, slots []int, slotTime func(int) time.Time, n int, continuous bool, market, tf string, step time.Duration, now time.Time) (*jRSI, []jMA) {
	timeline := indicatorTimelineAll(bars, warmup, slots, slotTime, n, continuous, market, tf, step, now)
	firstT, lastT := slotTime(0).Unix(), slotTime(max(n-1, 0)).Unix()
	rsi := &jRSI{Default: rsiDefaultPeriod, Levels: rsiLevels}
	for _, period := range rsiPeriods {
		points, forming := computeRSI(timeline, period)
		points = trimIndicatorPoints(points, firstT, lastT)
		if forming != nil && (forming.T < firstT || forming.T > lastT) {
			forming = nil
		}
		rsi.Periods = append(rsi.Periods, jRSIPeriod{Period: period, Points: points, Forming: forming})
	}
	var ma []jMA
	for _, period := range maPeriods {
		for _, kind := range maKinds {
			points, slope := computeMA(timeline, kind, period)
			points = trimIndicatorPoints(points, firstT, lastT)
			ma = append(ma, jMA{Kind: kind, Period: period, Points: points, Slope: slope})
		}
	}
	return rsi, ma
}
