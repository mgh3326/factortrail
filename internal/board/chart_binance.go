package board

import (
	"context"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// binanceSourceLabel names the bars of a Binance spot chart.
const binanceSourceLabel = "바이낸스 현물 공개 시세(api.binance.com) · 마감된 봉만"

const binanceNoPivotNote = "바이낸스 현물 마감 봉에서 계산한 확정 피벗으로 채널을 구성할 수 없습니다"

// binanceBars reads the closed spot klines of one Binance symbol.
// It reports false, with the reason on the view, when no bar could be read.
func (s server) binanceBars(ctx context.Context, view *chartView, symbol, tf string, days int, now time.Time) (chartInput, bool) {
	view.Source = binanceSourceLabel
	count := topdown.BinanceCount(tf, days)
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
			Row: chartseries.Row{At: b.At, Open: b.OpenS, High: b.HighS, Low: b.LowS, Close: b.CloseS, Volume: b.VolumeS},
			End: b.End, Complete: b.Known,
		}
	}
	q := chartseries.Request{Market: "crypto", TF: tf, From: now.AddDate(0, 0, -days), Until: now, AsOf: now}
	if len(bars) > 0 {
		q.From = bars[0].At
	}
	if tf == "1d" {
		// Daily detection uses an exclusive UTC date boundary.
		q.Until = now.UTC().Truncate(24 * time.Hour)
	}
	detection := chartseries.Detect(q, series)
	in.pivots = chartPivotRows(detection.Pivots, in.currency)
	in.patterns = chartseries.DetectPatterns(q.AsOf, series, detection.Pivots)
	in.series, in.swings = series, detection.Pivots
	return in, true
}

// binanceChartBars is topdown.BinanceBars with the volumes the panes draw.
func binanceChartBars(klines []binancepublic.Kline) []chartBar {
	bars := topdown.BinanceBars(klines)
	for i := range bars {
		bars[i].Volume = paneNumber(&klines[i].BaseVolume)
	}
	return bars
}

func parseFloat(s string) (float64, bool) {
	n, err := strconv.ParseFloat(s, 64)
	return n, err == nil
}
