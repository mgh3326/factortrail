package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

const chartUntilSymbols = "Symbols: UPBIT:<BASE>KRW, BINANCE:<BASE>USDT, KRX:<6-char code>, NASDAQ:<symbol>, NYSE:<symbol>, AMEX:<symbol> (DB dot form, e.g. NYSE:BRK.B). Stocks support 1h, 4h and 1d."

var (
	errNoStoredBars = errors.New(codeIncompleteHistory + " · no stored closed bars")
	krChartCode     = regexp.MustCompile(`^[A-Z0-9]{6}$`)
	usChartCode     = regexp.MustCompile(`^[A-Z0-9]+(\.[A-Z0-9]+)*$`)
)

func stockRoute(exchange string) (market, venue string) {
	switch exchange {
	case "KRX":
		return "kr", "KRX"
	case "NASDAQ":
		return "us", "NASD"
	case "NYSE", "AMEX":
		return "us", exchange
	default:
		return "", ""
	}
}

func parseChartUntilSymbol(value string) (chartSymbol, error) {
	exchange, ticker, _ := strings.Cut(value, ":")
	market, _ := stockRoute(exchange)
	switch market {
	case "kr":
		if krChartCode.MatchString(ticker) {
			return chartSymbol{Exchange: exchange, Ticker: ticker}, nil
		}
	case "us":
		if usChartCode.MatchString(ticker) {
			return chartSymbol{Exchange: exchange, Ticker: ticker}, nil
		}
	default:
		if sym, err := parseChartSymbol(value); err == nil {
			return sym, nil
		}
	}
	return chartSymbol{}, toolErr(codeUnsupportedSymbol, chartUntilSymbols)
}

func storedBarsUntil(ctx context.Context, stored chartseries.Source, sym chartSymbol, market, venue, tf string, since, cutoff time.Time, count int) ([]chartBarOut, int, error) {
	if stored == nil {
		return nil, 0, toolErr(codeNotConfigured, "the stored stock chart reader is not configured")
	}
	days := 14 // Bound each intraday read below the reader's minute row cap.
	segment := ""
	switch tf {
	case "1d":
		days = min(360, 2*count+7)
	case "1h", "4h":
		segment = map[string]string{"kr": "KRX_REGULAR", "us": "US_REGULAR"}[market]
	default:
		return nil, 0, toolErr(codeInvalidArgument, "stock chart timeframes are 1h, 4h and 1d")
	}
	bars := make([]chartBarOut, 0, count)
	until := cutoff
	empty, skipped := 0, 0
	for window := 0; window < 32 && empty < 4 && len(bars) < count; window++ {
		from := until.AddDate(0, 0, -days)
		// Read past the page boundary to close session buckets that start on
		// this page and end on the next. Assign each bar to the page of its open.
		readUntil := until.AddDate(0, 0, 1)
		if readUntil.After(cutoff) {
			readUntil = cutoff
		}
		result, err := stored.ReadChart(ctx, chartseries.Request{
			Market: market, Symbol: sym.Ticker, TF: tf, From: from, Until: readUntil, AsOf: cutoff,
		})
		if err != nil {
			return nil, 0, toolErr(codeUpstream, "stored stock bars could not be read")
		}
		before := len(bars)
		for i := len(result.Bars) - 1; i >= 0 && len(bars) < count; i-- {
			b := result.Bars[i]
			if b.Venue != venue || b.Segment != segment || b.At.Before(from) || !b.At.Before(until) ||
				b.At.Before(since) || !b.End.After(b.At) || b.End.After(cutoff) {
				continue
			}
			if !b.Complete {
				skipped++
				// The next bar no longer follows a trade-free gap: this one
				// is in it.
				if len(bars) > 0 {
					bars[len(bars)-1].noTradeGap = false
				}
				continue
			}
			bars = append(bars, chartBarOut{OpenAt: b.At.UTC(), CloseAt: b.End.UTC(),
				Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume, endsSeries: b.EndsSeries, noTradeGap: b.NoTradeGap})
		}
		if len(bars) == before {
			empty++
		} else {
			empty = 0
		}
		until = from
		if !until.After(since) {
			break
		}
	}
	if len(bars) == 0 {
		return nil, skipped, fmt.Errorf("%w for %s:%s (%s) at or before cutoff", errNoStoredBars, sym.Exchange, sym.Ticker, tf)
	}
	slices.Reverse(bars)
	return bars, skipped, nil
}

func kstTime(t time.Time) string {
	return t.In(kst).Format(time.RFC3339Nano)
}

func sealedBars(sym chartSymbol, cutoff time.Time, series ...[]chartBarOut) bool {
	market := strings.ToLower(sym.Exchange)
	if sealed(market, cutoff) {
		return true
	}
	for _, bars := range series {
		for _, b := range bars {
			if sealed(market, b.OpenAt, b.CloseAt) {
				return true
			}
		}
	}
	return false
}
