package board

import (
	"fmt"
	"math/big"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

type jDivergencePoint struct {
	T     int64   `json:"t"`
	Price float64 `json:"price"`
	RSI   float64 `json:"rsi"`
}

type jDivergence struct {
	T      int64               `json:"t"`
	Kind   string              `json:"kind"`
	Label  string              `json:"label"`
	Tip    string              `json:"tip"`
	Points [2]jDivergencePoint `json:"points"`
}

func rsiDivergence(kind string, first, second *big.Rat, rsi1, rsi2 float64) string {
	switch {
	case kind == "high" && second.Cmp(first) > 0 && rsi2 < rsi1:
		return "하락 다이버전스"
	case kind == "low" && second.Cmp(first) < 0 && rsi2 > rsi1:
		return "상승 다이버전스"
	default:
		return ""
	}
}

func addRSIDivergences(d *chartData, pivots []chartseries.Pivot, cutoff time.Time) {
	if d.RSI == nil || len(pivots) == 0 {
		return
	}
	// Pivot confirmation is the close of the second right neighbour.
	closedAt := make(map[time.Time]int64, len(d.Bars))
	for _, bar := range d.Bars {
		if bar.S == "ok" && !bar.end.IsZero() && !bar.end.After(cutoff) {
			closedAt[bar.end.UTC()] = bar.T
		}
	}
	for i := range d.RSI.Periods {
		period := &d.RSI.Periods[i]
		period.Divergences = detectRSIDivergences(pivots, period.Points, closedAt, cutoff, d.Currency)
	}
}

func crossesRSIBreak(breaks []int64, from, to int64) bool {
	i := sort.Search(len(breaks), func(i int) bool { return breaks[i] >= from })
	return i < len(breaks) && breaks[i] <= to
}

func detectRSIDivergences(pivots []chartseries.Pivot, points []jIndicatorPoint, closedAt map[time.Time]int64, cutoff time.Time, currency string) []jDivergence {
	rsi := make(map[int64]*float64, len(points))
	var breaks []int64
	for _, point := range points {
		rsi[point.T] = point.V
		if point.V == nil {
			breaks = append(breaks, point.T)
		}
	}
	sort.Slice(breaks, func(i, j int) bool { return breaks[i] < breaks[j] })
	type swingKind struct{ kind, venue, segment string }
	previous := make(map[swingKind]chartseries.Pivot)
	var marks []jDivergence
	// Detect supplies chronological pivots from the chart's timeframe.
	for _, pivot := range pivots {
		if !pivot.ConfirmedAt.After(pivot.At) || pivot.ConfirmedAt.After(cutoff) {
			continue
		}
		key := swingKind{pivot.Kind, pivot.Venue, pivot.Segment}
		first, exists := previous[key]
		previous[key] = pivot
		if !exists || !first.At.Before(pivot.At) {
			continue
		}
		t, visible := closedAt[pivot.ConfirmedAt.UTC()]
		t1, t2 := first.At.Unix(), pivot.At.Unix()
		rsi1, rsi2 := rsi[t1], rsi[t2]
		if !visible || rsi1 == nil || rsi2 == nil {
			continue
		}
		// Two swings pair only within one unbroken Wilder smoothing run: a
		// point in [first, second] without an RSI value separates their runs.
		if crossesRSIBreak(breaks, t1, t2) {
			continue
		}
		price1, ok1 := exactPrice(first.Price)
		price2, ok2 := exactPrice(pivot.Price)
		if !ok1 || !ok2 {
			continue
		}
		label := rsiDivergence(pivot.Kind, price1, price2, *rsi1, *rsi2)
		if label == "" {
			continue
		}
		marks = append(marks, jDivergence{
			T: t, Kind: pivot.Kind, Label: label,
			Tip: fmt.Sprintf("%s · 가격 %s → %s · RSI %.2f → %.2f · 모멘텀 둔화 (구조 전환 아님)",
				label, displayNumber(first.Price, currency, displayPrice), displayNumber(pivot.Price, currency, displayPrice), *rsi1, *rsi2),
			Points: [2]jDivergencePoint{{t1, ratFloat(price1), *rsi1}, {t2, ratFloat(price2), *rsi2}},
		})
	}
	sort.SliceStable(marks, func(i, j int) bool { return marks[i].T < marks[j].T })
	return marks
}
