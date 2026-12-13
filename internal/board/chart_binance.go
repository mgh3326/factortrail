package board

import (
	"context"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

// binanceSourceLabel names the bars of a Binance spot chart.
const binanceSourceLabel = "바이낸스 현물 공개 시세(api.binance.com) · 마감된 봉만"

// binanceNoPivotNote is why a Binance chart has no pivots, channel or
// Fibonacci levels: AT computes pivots for its own bars (Upbit, KR, US) and
// does not know a Binance symbol, so they are shown as unavailable instead of
// being asked of AT with a Binance symbol. Order blocks come from the bars
// alone and are drawn, without the swing target a pivot would give.
const binanceNoPivotNote = "피벗·채널·피보나치 없음: 피벗은 AT가 업비트·국내·미국 봉으로만 계산하며 바이낸스 현물 봉에는 아직 계산하지 않습니다 · 오더블록은 봉만으로 계산해 표시하고 스윙 기반 1차 목표는 표시하지 않습니다"

// binanceBars reads the closed spot klines of one Binance symbol for a chart
// window of days days. The pivots stay empty on purpose (binanceNoPivotNote).
// It reports false, with the reason on the view, when no bar could be read.
func (s server) binanceBars(ctx context.Context, view *chartView, symbol, tf string, days int, now time.Time) (chartInput, bool) {
	view.Source = binanceSourceLabel
	count := min(days*int(24*time.Hour/chartStep(tf)), binancepublic.MaxCount)
	klines, err := s.binance.ClosedUntil(ctx, symbol, tf, now, count)
	if err != nil {
		view.Err = "바이낸스 현물 봉을 불러오지 못했습니다"
		return chartInput{}, false
	}
	bars := binanceChartBars(klines)
	in := chartInput{bars: bars, continuous: true, currency: "USDT", pivotNote: binanceNoPivotNote}
	if view.Practice != nil {
		return in, true
	}
	received := nowFunc()
	series := make([]chartseries.Bar, len(bars))
	for i := range bars {
		b := &bars[i]
		b.Received = received
		series[i] = chartseries.Bar{
			Row: chartseries.Row{At: b.At, High: b.HighS, Low: b.LowS},
			End: b.End, Complete: b.Known,
		}
	}
	q := chartseries.Request{Market: "crypto", TF: tf, From: now.AddDate(0, 0, -days), Until: now, AsOf: now}
	if len(bars) > 0 {
		q.From = bars[0].At
	}
	in.fvgSwings = chartseries.Detect(q, series).Pivots
	return in, true
}

// binanceChartBars turns closed klines into chart bars. Prices keep the exact
// decimal strings the API sent; a bar whose price does not parse is unknown.
func binanceChartBars(klines []binancepublic.Kline) []chartBar {
	bars := make([]chartBar, 0, len(klines))
	for i, k := range klines {
		bar := chartBar{At: k.Open, End: k.Close, Volume: paneNumber(&k.BaseVolume), OpenS: k.O, HighS: k.H, LowS: k.L, CloseS: k.C}
		bar.Follows = i > 0 && klines[i-1].Close.Equal(k.Open)
		var okO, okH, okL, okC bool
		bar.Open, okO = parseFloat(k.O)
		bar.High, okH = parseFloat(k.H)
		bar.Low, okL = parseFloat(k.L)
		bar.Close, okC = parseFloat(k.C)
		bar.Known = okO && okH && okL && okC
		if !bar.Known {
			bar.OpenS, bar.HighS, bar.LowS, bar.CloseS = "", "", "", ""
			bar.UnknownReason = "missing_data"
		}
		bars = append(bars, bar)
	}
	return bars
}

func parseFloat(s string) (float64, bool) {
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil
}
