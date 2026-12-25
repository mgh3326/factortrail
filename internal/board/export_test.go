package board

import (
	"context"
	"errors"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// BoardPathAnnotations is what the live chart itself draws at cutoff, read as
// the server reads it (marketBars or binanceProductBars, then buildChartData
// and detectFakeouts), for the comparison with the MCP tool in package
// board_test.
func BoardPathAnnotations(market, symbol, tf string, cutoff time.Time, source chartseries.Source, klines BinanceKlineSource) (Annotations, error) {
	s := server{chart: source}
	v := &chartView{Market: market, Symbol: symbol, TF: tf}
	days := topdown.MarketDays(market, tf)
	var in chartInput
	var ok bool
	if market == "binance" {
		in, ok = s.binanceProductBars(context.Background(), v, klines, "", symbol, tf, days, cutoff, false)
	} else {
		from, until := chartDateWindow(cutoff, days)
		in, _, ok = s.marketBars(context.Background(), v, market, symbol, tf, from, until, cutoff, false)
	}
	if !ok {
		return Annotations{}, errors.New(v.Err)
	}
	in.step, in.tf, in.now = chartMarketStep(market, tf), tf, cutoff
	buildChartData(v, in)
	d := v.Data
	if d == nil {
		return Annotations{}, errors.New("the chart drew nothing")
	}
	return Annotations{
		BarsUsed: len(in.bars), FirstBarTime: annotationTime(in.bars[0].At), LastBarTime: annotationTime(in.bars[len(in.bars)-1].At),
		Pivots: annotationPivots(d, cutoff), OrderBlocks: annotationOrderBlocks(d), FairValueGaps: annotationGaps(d),
		Patterns: annotationPatterns(d), FalseBreakouts: annotationFalseBreakouts(detectFakeouts(d, in, 0)), Channel: annotationChannel(d),
	}, nil
}
