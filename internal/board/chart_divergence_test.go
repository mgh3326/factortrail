package board

import (
	"math/big"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

func TestRSIDivergenceRule(t *testing.T) {
	for _, test := range []struct {
		name, kind string
		price      int64
		rsi        float64
		want       string
	}{
		{"bearish", "high", 101, 45, "하락 다이버전스"},
		{"bullish", "low", 99, 55, "상승 다이버전스"},
		{"higher high and higher RSI", "high", 101, 55, ""},
		{"lower low and lower RSI", "low", 99, 45, ""},
		{"lower high", "high", 99, 45, ""},
		{"higher low", "low", 101, 55, ""},
		{"equal prices", "high", 100, 45, ""},
		{"equal RSI", "low", 99, 50, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := rsiDivergence(test.kind, big.NewRat(100, 1), big.NewRat(test.price, 1), 50, test.rsi); got != test.want {
				t.Fatalf("got %q, want %q", got, test.want)
			}
		})
	}
}

func TestRSIDivergenceConsecutiveConfirmedSwings(t *testing.T) {
	at := func(slot int64) time.Time { return time.Unix(100+slot*60, 0) }
	pivot := func(kind, price string, slot int64) chartseries.Pivot {
		return chartseries.Pivot{Kind: kind, Price: price, At: at(slot), ConfirmedAt: at(slot + 3)}
	}
	first := pivot("high", "100", 0)
	middle := pivot("high", "110", 4)
	second := pivot("high", "105", 8)
	low := pivot("low", "90", 6)
	point := func(slot int64, value float64) jIndicatorPoint {
		return jIndicatorPoint{T: at(slot).Unix(), V: &value}
	}
	points := []jIndicatorPoint{point(0, 70), point(4, 55), point(6, 25), point(8, 50)}
	confirmingBar := map[time.Time]int64{at(11).UTC(): at(10).Unix()}
	detect := func(pivots []chartseries.Pivot, cutoff time.Time) []jDivergence {
		return detectRSIDivergences(pivots, points, confirmingBar, cutoff, "USD")
	}

	if got := detect([]chartseries.Pivot{first, middle, low, second}, at(11)); len(got) != 0 {
		t.Fatalf("skipped the intervening high: %+v", got)
	}
	if got := detect([]chartseries.Pivot{first, low, second}, at(11).Add(-time.Second)); len(got) != 0 {
		t.Fatalf("mark before confirmation: %+v", got)
	}
	provisional := middle
	provisional.ConfirmedAt = time.Time{}
	got := detect([]chartseries.Pivot{first, provisional, low, second}, at(11))
	if len(got) != 1 || got[0].T != at(10).Unix() || got[0].Points != [2]jDivergencePoint{
		{at(0).Unix(), 100, 70}, {at(8).Unix(), 105, 50},
	} {
		t.Fatalf("wrong swing pair or confirmation bar: %+v", got)
	}
	for _, phrase := range []string{"100", "105", "RSI 70.00 → 50.00", "모멘텀 둔화 (구조 전환 아님)"} {
		if !strings.Contains(got[0].Tip, phrase) {
			t.Errorf("tooltip missing %q: %q", phrase, got[0].Tip)
		}
	}
	provisional = second
	provisional.ConfirmedAt = time.Time{}
	if got := detect([]chartseries.Pivot{first, low, provisional}, at(11)); len(got) != 0 {
		t.Fatalf("mark from a provisional swing: %+v", got)
	}
}

func TestRSIDivergencePracticeCutoff(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	closes := []int{80, 81, 82, 83, 84, 85, 86, 87, 88, 89, 90, 91, 92, 93, 94, 95, 96, 97, 98, 99, 94, 90, 92, 94, 96, 93, 92}
	var bars []chartBar
	for i, close := range closes {
		at := start.Add(time.Duration(i) * time.Hour)
		high := close + 1
		if i == 24 {
			high = 105
		}
		bars = append(bars, chartBar{
			At: at, End: at.Add(time.Hour), Known: true, Follows: i > 0,
			OpenS: strconv.Itoa(close), HighS: strconv.Itoa(high),
			LowS: strconv.Itoa(close - 1), CloseS: strconv.Itoa(close),
		})
	}
	for _, market := range []string{"upbit", "binance"} {
		t.Run(market, func(t *testing.T) {
			in := chartInput{bars: bars, step: time.Hour, tf: "1h", continuous: true}
			for _, index := range []int{23, 24, 25, 26} {
				v := &chartView{Market: market, Practice: &practiceView{}}
				buildPracticeChart(v, in, index)
				for _, period := range v.Data.RSI.Periods {
					if period.Period != 14 {
						continue
					}
					marks := period.Divergences
					if index < 26 {
						if len(marks) != 0 {
							t.Fatalf("cutoff %d: unexpected mark: %+v", index, marks)
						}
					} else if len(marks) != 1 || marks[0].Kind != "high" || marks[0].T != bars[26].At.Unix() ||
						marks[0].Points[0].T != bars[19].At.Unix() || marks[0].Points[1].T != bars[24].At.Unix() {
						t.Fatalf("cutoff %d: mark should connect the swings and appear on the confirmation bar: %+v", index, marks)
					}
				}
			}
		})
	}
}
