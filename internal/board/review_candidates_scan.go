package board

import (
	"context"
	"errors"
	"math/big"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/topdown"
)

const reviewMarket = "binance"

type reviewScanKey struct {
	reviewWindow
	Higher, Lower           string
	HigherClose, LowerClose time.Time
}

type symbolReviewCandidate struct {
	Symbol string
	reviewCandidate
}

type reviewScan struct {
	scanResult[symbolReviewCandidate]
	Note string
}

func newReviewCache() *memo.Cache[reviewScanKey, reviewScan] {
	// Keep enough windows for a default view and comparisons across timeframe pairs.
	return &memo.Cache[reviewScanKey, reviewScan]{TTL: zoneCacheTTL, Max: len(topdown.Timeframes) * len(topdown.Timeframes), Now: readClock}
}

// reviewClose is the last possible close whose bar opens in or before the
// window. A historical scan includes a bar that opened by To even if it closed
// after To, provided that close was known at read time.
func reviewClose(to, now time.Time, step time.Duration) time.Time {
	last := to.Truncate(step).Add(step)
	if closed := now.Truncate(step); closed.Before(last) {
		last = closed
	}
	return last.UTC()
}

func (s server) scanReview(ctx context.Context, key reviewScanKey) (reviewScan, error) {
	return s.reviewScans.Get(ctx, key, func(ctx context.Context) (reviewScan, error) {
		ctx, cancel := context.WithTimeout(ctx, zoneScanBudget)
		defer cancel()
		if s.binance == nil {
			return reviewScan{Note: "바이낸스 봉 읽기가 설정되지 않았습니다"}, nil
		}
		if key.HigherClose.Add(-topdown.Step(reviewMarket, key.Higher)).Before(key.From) ||
			key.LowerClose.Add(-topdown.Step(reviewMarket, key.Lower)).Before(key.From) {
			return reviewScan{}, nil
		}
		input := make([]scanSymbol, len(zoneBinanceSymbols))
		for i, symbol := range zoneBinanceSymbols {
			input[i] = scanSymbol{Symbol: symbol}
		}
		out := scanUniverse(ctx, scanGroup{reviewMarket, key.Lower}, input, s.zones.reads,
			func(ctx context.Context, symbol scanSymbol) ([]symbolReviewCandidate, string) {
				return s.symbolReviews(ctx, key, symbol.Symbol)
			})
		return reviewScan{scanResult: out}, nil
	})
}

func (s server) symbolReviews(ctx context.Context, key reviewScanKey, symbol string) ([]symbolReviewCandidate, string) {
	ctx, cancel := context.WithTimeout(ctx, zoneSymbolBudget)
	defer cancel()
	higher, err := s.reviewBars(ctx, symbol, key.Higher, key.From, key.HigherClose)
	if err != nil {
		return nil, key.Higher + " · " + err.Error()
	}
	lower, err := s.reviewBars(ctx, symbol, key.Lower, key.From, key.LowerClose)
	if err != nil {
		return nil, key.Lower + " · " + err.Error()
	}

	gaps, blocks := reviewZones(higher, key.Higher)
	q, series := practiceSeries(reviewMarket, key.Lower, lower)
	pivots := chartseries.Detect(q, series).Pivots
	sweeps := scanLiquidity(reviewMarket, key.Lower, lower, pivots, key.LowerClose).sweeps
	candidates := combineReviewCandidates(key.reviewWindow, gaps, blocks, sweeps)
	if ctx.Err() != nil {
		return nil, "시간 초과로 읽지 못했습니다"
	}
	out := make([]symbolReviewCandidate, len(candidates))
	for i, candidate := range candidates {
		out[i] = symbolReviewCandidate{symbol, candidate}
	}
	return out, ""
}

// reviewBars pages backward from the window end and retains the chart's usual
// lookback before From so zones and swings can form before the selected window.
func (s server) reviewBars(ctx context.Context, symbol, tf string, from, end time.Time) ([]chartBar, error) {
	step := topdown.Step(reviewMarket, tf)
	warmup := topdown.BinanceCount(tf, topdown.MarketDays(reviewMarket, tf))
	first := from.Truncate(step).Add(-time.Duration(warmup) * step)
	var newestFirst []binancepublic.Kline
	for cutoff := end; cutoff.After(first); {
		if ctx.Err() != nil {
			return nil, errors.New("시간 초과로 읽지 못했습니다")
		}
		count := min(binancepublic.MaxCount, int(cutoff.Sub(first)/step))
		page, err := s.binance.ClosedUntil(ctx, symbol, tf, cutoff, count)
		if ctx.Err() != nil {
			return nil, errors.New("시간 초과로 읽지 못했습니다")
		}
		if err != nil {
			return nil, errors.New("바이낸스 현물 봉을 불러오지 못했습니다")
		}
		// Validate coverage and the close boundary even with an alternate source.
		want := cutoff
		for i := len(page) - 1; i >= 0; i-- {
			bar := page[i]
			if bar.Close.After(cutoff) {
				continue
			}
			if !bar.Close.Equal(want) || !bar.Open.Equal(want.Add(-step)) {
				return nil, errors.New("마감 봉이 연속되지 않습니다")
			}
			if bar.Open.Before(first) {
				break
			}
			newestFirst = append(newestFirst, bar)
			want = bar.Open
		}
		if want.Equal(cutoff) || len(page) < count {
			break
		}
		cutoff = want
	}
	if len(newestFirst) == 0 || newestFirst[len(newestFirst)-1].Open.After(from) {
		return nil, errors.New("선택 기간의 마감 봉이 부족합니다")
	}
	slices.Reverse(newestFirst)
	bars := topdown.BinanceBars(newestFirst)
	for _, bar := range bars {
		if !completedBar(bar, end) {
			return nil, errors.New("확인할 수 없는 마감 봉이 있습니다")
		}
	}
	return bars, nil
}

func reviewZones(bars []chartBar, tf string) ([]fairValueGap, []orderBlock) {
	q, series := practiceSeries(reviewMarket, tf, bars)
	pivots := chartseries.Detect(q, series).Pivots
	exact := make([]obBar, len(bars))
	gaps := make([]fvgBar, len(bars))
	for i, b := range bars {
		o, _ := exactPrice(b.OpenS)
		h, _ := exactPrice(b.HighS)
		l, _ := exactPrice(b.LowS)
		c, _ := exactPrice(b.CloseS)
		exact[i] = obBar{Open: o, High: h, Low: l, Close: c, End: b.End,
			Closed: true, OK: o != nil && h != nil && l != nil && c != nil}
		gaps[i] = fvgBar{obBar: exact[i], OpenAt: b.At, CloseAt: b.End, Follows: b.Follows}
	}
	var swings []obPivot
	for _, p := range pivots {
		if price, ok := exactPrice(p.Price); ok && !p.ConfirmedAt.IsZero() {
			swings = append(swings, obPivot{High: p.Kind == "high", Price: price,
				BarTime: p.At, Confirmed: p.ConfirmedAt, Idx: practiceIndex(bars, p.At)})
		}
	}
	precision := precisionByBar(bars)
	return fairValueGapsV1(gaps, swings), orderBlocksV1(obInput{
		bars: exact, pivots: swings, times: func(i int) time.Time { return bars[i].At },
		step: topdown.Step(reviewMarket, tf), maxKeep: len(bars),
		tickAt: func(i int) *big.Rat { return obTick(precision[i]) },
	})
}
