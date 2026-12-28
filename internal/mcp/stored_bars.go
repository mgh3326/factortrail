package mcp

import (
	"context"
	"errors"
	"fmt"
	"regexp"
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

func stockRoute(exchange string) (string, string) { return chartseries.StockRoute(exchange) }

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
	storedBars, skipped, err := chartseries.StoredBarsUntil(ctx, stored, chartseries.Request{
		Market: market, Symbol: sym.Ticker, TF: tf, From: since, Until: cutoff,
	}, venue, count)
	if err == chartseries.ErrStockTimeframe {
		return nil, 0, toolErr(codeInvalidArgument, err.Error())
	}
	if err != nil {
		return nil, 0, toolErr(codeUpstream, "stored stock bars could not be read")
	}
	if len(storedBars) == 0 {
		return nil, skipped, fmt.Errorf("%w for %s:%s (%s) at or before cutoff", errNoStoredBars, sym.Exchange, sym.Ticker, tf)
	}
	bars := make([]chartBarOut, 0, len(storedBars))
	for _, b := range storedBars {
		bars = append(bars, chartBarOut{OpenAt: b.At.UTC(), CloseAt: b.End.UTC(),
			Open: b.Open, High: b.High, Low: b.Low, Close: b.Close, Volume: b.Volume, endsSeries: b.EndsSeries, noTradeGap: b.NoTradeGap})
	}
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
