package board

import (
	"context"
	"strconv"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/topdown"
)

const (
	binanceSourceLabel     = "바이낸스 현물 공개 시세(api.binance.com) · 마감된 봉만"
	binanceNoPivotNote     = "바이낸스 현물 마감 봉에서 계산한 확정 피벗으로 채널을 구성할 수 없습니다"
	binanceUSDmSourceLabel = "바이낸스 USD-M 선물 공개 시세(fapi.binance.com) · 마감된 봉만"
	binanceUSDmNoPivotNote = "바이낸스 USD-M 선물 마감 봉에서 계산한 확정 피벗으로 채널을 구성할 수 없습니다"
)

// binanceBars reads the closed spot klines of one Binance symbol.
// It reports false, with the reason on the view, when no bar could be read.
func (s server) binanceBars(ctx context.Context, view *chartView, symbol, tf string, days int, now time.Time, warmup bool) (chartInput, bool) {
	return s.binanceProductBars(ctx, view, s.binance, "", symbol, tf, days, now, warmup)
}

func (s server) binanceProductBars(ctx context.Context, view *chartView, reader BinanceKlineSource, product, symbol, tf string, days int, now time.Time, warmup bool) (chartInput, bool) {
	view.Source = binanceSourceLabel
	pivotNote := binanceNoPivotNote
	if product == "futures" {
		view.Source = binanceUSDmSourceLabel
		pivotNote = binanceUSDmNoPivotNote
	}
	displayCount := binanceDisplayCount(tf, days)
	if reader == nil {
		if product == "futures" {
			view.Err = "바이낸스 USD-M 선물 봉을 불러오지 못했습니다"
		} else {
			view.Err = "바이낸스 현물 봉을 불러오지 못했습니다"
		}
		return chartInput{}, false
	}
	var klines []binancepublic.Kline
	var err error
	if view.practiceSearch {
		// Backward navigation needs only the newest closed candle. The caller
		// discards it if it opens before the window being searched.
		klines, err = reader.ClosedUntil(ctx, symbol, tf, now, 1)
	} else {
		klines, err = binanceChartWindow(ctx, reader, symbol, tf, now, displayCount)
	}
	if err != nil {
		if product == "futures" {
			view.Err = "바이낸스 USD-M 선물 봉을 불러오지 못했습니다"
		} else {
			view.Err = "바이낸스 현물 봉을 불러오지 못했습니다"
		}
		return chartInput{}, false
	}
	display := binanceChartBars(klines)
	var warmupBars []chartBar
	if warmup && len(display) > 0 {
		// The chart window is the newest displayCount bars; read enough earlier
		// closed bars for the 200-period presets without widening that request.
		older, err := reader.ClosedUntil(ctx, symbol, tf, display[0].At, indicatorMaxMAPeriod+1)
		if err == nil {
			for _, bar := range binanceChartBars(older) {
				if bar.At.Before(display[0].At) {
					warmupBars = append(warmupBars, bar)
				}
			}
		}
	}
	in := chartInput{bars: display, warmup: warmupBars, continuous: true, currency: "USDT", pivotNote: pivotNote}
	if view.Practice != nil {
		return in, true
	}
	received := nowFunc()
	series := make([]chartseries.Bar, len(display))
	for i := range display {
		b := &display[i]
		b.Received = received
		series[i] = chartseries.Bar{
			Row: chartseries.Row{At: b.At, Open: b.OpenS, High: b.HighS, Low: b.LowS, Close: b.CloseS, Volume: b.VolumeS},
			End: b.End, Complete: b.Known,
		}
	}
	q := chartseries.Request{Market: "crypto", TF: tf, From: now.AddDate(0, 0, -days), Until: now, AsOf: now}
	if len(display) > 0 {
		q.From = display[0].At
	}
	if tf == "1d" {
		// Daily detection uses an exclusive UTC date boundary.
		q.Until = now.UTC().Truncate(24 * time.Hour)
	}
	detection := chartseries.Detect(q, series)
	in.pivots = chartPivotRows(detection.Pivots, in.currency)
	in.patterns = q.DetectPatterns(series, detection.Pivots)
	in.series, in.swings = series, detection.Pivots
	return in, true
}

func binanceDisplayCount(tf string, days int) int {
	if tf == "15m" {
		return min(days*int(24*time.Hour/topdown.Step("binance", tf)), chartMaxSlot)
	}
	return topdown.BinanceCount(tf, days)
}

// binanceWindowFrom is where a 15m chart of count bars ending at cutoff
// starts: a time range, so a missing candle does not pull in an older one.
func binanceWindowFrom(tf string, cutoff time.Time, count int) time.Time {
	step := topdown.Step("binance", tf)
	return cutoff.UTC().Truncate(step).Add(-time.Duration(count) * step)
}

// binanceChartWindow fetches disjoint pages by their exclusive end, oldest first.
func binanceChartWindow(ctx context.Context, reader BinanceKlineSource, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	if tf != "15m" || count <= 0 {
		return reader.ClosedUntil(ctx, symbol, tf, cutoff, count)
	}

	step := topdown.Step("binance", tf)
	from := binanceWindowFrom(tf, cutoff, count)
	rows := make([]binancepublic.Kline, 0, count)
	for remaining := count; remaining > 0; {
		size := min(remaining, binancepublic.MaxCount)
		end := from.Add(time.Duration(size) * step)
		page, err := reader.ClosedRange(ctx, symbol, tf, from, end)
		if err != nil {
			return nil, err
		}
		rows = append(rows, page...)
		from = end
		remaining -= size
	}
	return rows, nil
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
