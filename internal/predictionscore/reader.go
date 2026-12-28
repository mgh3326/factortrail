package predictionscore

import (
	"context"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/getbars"
	"github.com/mgh3326/factortrail/internal/markettime"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Symbol is a symbol of a supported exchange, split for the reader that
// serves it. ATSymbol is the symbol AT's get_bars knows (UPBIT only).
type Symbol struct {
	Exchange string
	Ticker   string // as written after the colon
	ATSymbol string // UPBIT: QUOTE-BASE, for example KRW-BTC
}

// ErrUnsupportedSymbol is returned for a symbol no reader serves.
var ErrUnsupportedSymbol = errors.New("unsupported symbol")

var (
	upbitTickerRE   = regexp.MustCompile(`^([A-Z0-9]{1,15})(KRW|BTC|USDT)$`)
	binanceTickerRE = regexp.MustCompile(`^[A-Z0-9]{5,20}$`)
)

// ParseSymbol splits UPBIT:<BASE><KRW|BTC|USDT> or BINANCE:<spot symbol>.
func ParseSymbol(s string) (Symbol, error) {
	exchange, ticker, ok := strings.Cut(s, ":")
	if ok {
		switch exchange {
		case "UPBIT":
			if m := upbitTickerRE.FindStringSubmatch(ticker); m != nil {
				return Symbol{Exchange: exchange, Ticker: ticker, ATSymbol: m[2] + "-" + m[1]}, nil
			}
		case "BINANCE":
			if binanceTickerRE.MatchString(ticker) {
				return Symbol{Exchange: exchange, Ticker: ticker}, nil
			}
		}
	}
	return Symbol{}, ErrUnsupportedSymbol
}

// ParsePredictionSymbol also accepts the stored stock symbols for predictions.
// ParseSymbol stays crypto-only for plans and board lines.
func ParsePredictionSymbol(s string) (Symbol, error) {
	if !predictions.IsQuizStock(s) {
		return ParseSymbol(s)
	}
	exchange, ticker, _ := strings.Cut(s, ":")
	market, _ := chartseries.StockRoute(exchange)
	if market == "kr" && krTicker.MatchString(ticker) || market == "us" && usTicker.MatchString(ticker) {
		return Symbol{Exchange: exchange, Ticker: ticker}, nil
	}
	return Symbol{}, ErrUnsupportedSymbol
}

var (
	krTicker = regexp.MustCompile(`^[A-Z0-9]{6}$`)
	usTicker = regexp.MustCompile(`^[A-Z0-9]+(\.[A-Z0-9]+)*$`)
)

// BoardSymbol is the prediction symbol of a board market and symbol: the
// upbit board writes KRW-BTC, the binance board BTCUSDT. It is empty for a
// market without predictions.
func BoardSymbol(market, symbol string) string {
	switch market {
	case "upbit":
		quote, base, ok := strings.Cut(symbol, "-")
		if !ok {
			return ""
		}
		if _, err := ParseSymbol("UPBIT:" + base + quote); err == nil {
			return "UPBIT:" + base + quote
		}
	case "binance":
		if _, err := ParseSymbol("BINANCE:" + symbol); err == nil {
			return "BINANCE:" + symbol
		}
	}
	return ""
}

// Bars is the AT bars API the reader uses for UPBIT symbols.
type Bars = autotrader.StoredBarReader

// Klines is the Binance public klines reader.
type Klines interface {
	ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error)
}

// Reader reads target bars: AT's stored bars for UPBIT, Binance public klines
// for BINANCE and stored daily bars for stocks. A nil source answers
// ErrNotConfigured for its exchange.
//
// For crypto, Chart serves every symbol it routes when set (UPBIT KRW quotes,
// BINANCE USDT pairs) and AT and Klines are not read at all. A symbol it does
// not route answers ErrNotConfigured.
type Reader struct {
	AT     Bars
	Klines Klines
	Chart  chartapi.Source
	Stored chartseries.Source
}

const klineRounds = 6

var kst = markettime.KST

// TargetBars implements BarReader.
func (r Reader) TargetBars(ctx context.Context, sym Symbol, tf string, opens []time.Time) map[time.Time]Lookup {
	out := make(map[time.Time]Lookup, len(opens))
	step, ok := predictions.Timeframes[tf]
	if !ok {
		return fail(out, opens, ErrBarMissing)
	}
	if market, venue := chartseries.StockRoute(sym.Exchange); market != "" {
		if tf != "1d" {
			return fail(out, opens, ErrNotConfigured)
		}
		if r.Stored == nil {
			return fail(out, opens, ErrNotConfigured)
		}
		for _, day := range opens {
			out[day] = r.stockDay(ctx, sym.Ticker, market, venue, day)
		}
		return out
	}
	if r.Chart != nil {
		r.chart(ctx, out, sym, step, opens)
		return out
	}
	switch sym.Exchange {
	case "UPBIT":
		if r.AT == nil {
			return fail(out, opens, ErrNotConfigured)
		}
		r.upbit(ctx, out, sym.ATSymbol, tf, step, opens)
	case "BINANCE":
		if r.Klines == nil {
			return fail(out, opens, ErrNotConfigured)
		}
		r.binance(ctx, out, sym.Ticker, tf, step, opens)
	default:
		return fail(out, opens, ErrNotConfigured)
	}
	return out
}

// chart answers the target bars from the chart API. A bar is a hit or miss
// input only when every minute of it is confirmed or no_trade; any other
// minute makes the bar unknown, never a miss.
func (r Reader) chart(ctx context.Context, out map[time.Time]Lookup, sym Symbol, step time.Duration, opens []time.Time) {
	series, err := chartapi.Route(sym.Exchange, sym.Ticker)
	if err != nil {
		fail(out, opens, ErrNotConfigured)
		return
	}
	answers := chartapi.Opens(ctx, r.Chart, series, step, opens)
	for _, o := range opens {
		a := answers[o]
		switch {
		case a.Err != nil && errors.Is(a.Err, chartapi.ErrUnsupported):
			out[o] = Lookup{Err: ErrNotConfigured}
		case a.Err != nil:
			out[o] = Lookup{Err: errRead}
		case a.Outcome == chartapi.Confirmed:
			b := a.Bar
			out[o] = Lookup{Bar: Bar{OpenAt: b.OpenAt, CloseAt: b.CloseAt, High: b.High, Low: b.Low, Close: b.Close}}
		case a.Outcome == chartapi.NoTrade:
			out[o] = Lookup{Err: ErrBarMissing}
		default:
			out[o] = Lookup{Err: ErrCoverageUnknown}
		}
	}
}

func fail(out map[time.Time]Lookup, opens []time.Time, err error) map[time.Time]Lookup {
	for _, o := range opens {
		out[o] = Lookup{Err: err}
	}
	return out
}

var errRead = errors.New("source read failed")

// upbit includes both the UTC and KST dates so either source calendar
// holds every requested open. An unread window fails its own opens only, and
// an unattributed open fails only itself.
func (r Reader) upbit(ctx context.Context, out map[time.Time]Lookup, atSymbol, tf string, step time.Duration, opens []time.Time) {
	remaining := append([]time.Time(nil), opens...)
	sort.Slice(remaining, func(i, j int) bool { return remaining[i].Before(remaining[j]) })
	days := getbars.WindowDays(tf)
	if tf == "1d" || tf == "15m" {
		// Keep the original daily window. Twenty days of 15m bars fit
		// under the HTTP page cap even with two matching venues.
		days = 20
	}
	for len(remaining) > 0 {
		from := dateOf(remaining[0])
		limit := from.AddDate(0, 0, days)
		end := 1
		for end < len(remaining) && kstDateOf(remaining[end]).Before(limit) {
			end++
		}
		window := remaining[:end]
		remaining = remaining[end:]
		to := kstDateOf(window[len(window)-1])
		rows, unattributed, err := getbars.ReadUpbit(ctx, r.AT, atSymbol, tf, from, to)
		if err != nil {
			fail(out, window, errRead)
			continue
		}
		byOpen := make(map[time.Time]autotrader.BarRow, len(rows))
		for _, row := range rows {
			byOpen[row.Time.UTC()] = row.BarRow
		}
		for _, o := range window {
			row, ok := byOpen[o]
			switch {
			case unattributed[o.UTC()]:
				out[o] = Lookup{Err: errRead}
			case !ok:
				out[o] = Lookup{Err: ErrBarMissing}
			case row.OpenPrice == nil || row.HighPrice == nil || row.LowPrice == nil || row.ClosePrice == nil || row.MissingReason != nil:
				out[o] = Lookup{Err: ErrCoverageUnknown}
			default:
				out[o] = Lookup{Bar: Bar{
					OpenAt: o, CloseAt: o.Add(step), Open: *row.OpenPrice, High: *row.HighPrice, Low: *row.LowPrice, Close: *row.ClosePrice,
					Partial: row.CoverageReason != nil && *row.CoverageReason == autotrader.CollectionUnproven,
				}}
			}
		}
	}
}

// binance reads closed klines newest first: each round asks for the most bars
// that end at or before the newest target still unread, and a target is found
// when its bar is among them. A round that returns fewer bars than asked has
// reached the start of the symbol's history, so older targets are missing.
func (r Reader) binance(ctx context.Context, out map[time.Time]Lookup, ticker, tf string, step time.Duration, opens []time.Time) {
	remaining := append([]time.Time(nil), opens...)
	sort.Slice(remaining, func(i, j int) bool { return remaining[i].After(remaining[j]) })
	for round := 0; len(remaining) > 0; round++ {
		if round == klineRounds {
			fail(out, remaining, errRead)
			return
		}
		newest := remaining[0]
		klines, err := r.Klines.ClosedUntil(ctx, ticker, tf, newest.Add(step), binancepublic.MaxCount)
		if err != nil {
			fail(out, remaining, errRead)
			return
		}
		byOpen := make(map[time.Time]binancepublic.Kline, len(klines))
		for _, k := range klines {
			byOpen[k.Open.UTC()] = k
		}
		oldest := newest
		if len(klines) > 0 {
			oldest = klines[0].Open.UTC()
		}
		reachedStart := len(klines) < binancepublic.MaxCount
		var left []time.Time
		for _, o := range remaining {
			if k, ok := byOpen[o]; ok {
				out[o] = Lookup{Bar: Bar{OpenAt: o, CloseAt: k.Close.UTC(), Open: k.O, High: k.H, Low: k.L, Close: k.C}}
			} else if reachedStart || o.After(oldest) {
				out[o] = Lookup{Err: ErrBarMissing} // inside the range read, or before the symbol existed
			} else {
				left = append(left, o)
			}
		}
		remaining = left
	}
}

func dateOf(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func kstDateOf(t time.Time) time.Time {
	y, m, d := t.In(kst).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

// StoredBarsUntil reports only a count for skipped bars. Bound each read to
// one market date so neither a skip nor a duplicate can affect another day.
func (r Reader) stockDay(ctx context.Context, ticker, market, venue string, day time.Time) Lookup {
	from, _, end := chartseries.StockDay(market, day)
	bars, skipped, err := chartseries.StoredBarsUntil(ctx, r.Stored, chartseries.Request{
		Market: market, Symbol: ticker, TF: "1d", From: from, Until: end, AsOf: end,
	}, venue, 2)
	switch {
	case err != nil:
		return Lookup{Err: errRead}
	case skipped > 0 || len(bars) > 1:
		return Lookup{Err: ErrCoverageUnknown}
	case len(bars) == 0:
		return Lookup{Err: ErrBarMissing}
	}
	b := bars[0]
	return Lookup{Bar: Bar{OpenAt: b.At, CloseAt: b.End, Open: b.Open, High: b.High, Low: b.Low, Close: b.Close}}
}
