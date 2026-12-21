package predictionscore

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Symbol is a symbol of a supported exchange, split for the reader that
// serves it. ATSymbol is the symbol AT's get_bars knows (UPBIT only).
type Symbol struct {
	Exchange string // UPBIT or BINANCE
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
type Bars interface {
	GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)
}

// Klines is the Binance public klines reader.
type Klines interface {
	ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error)
}

// Reader reads target bars: AT's stored bars for UPBIT, Binance public klines
// for BINANCE. A nil source answers ErrNotConfigured for its exchange.
//
// When Chart is set it serves every symbol it routes (UPBIT KRW quotes,
// BINANCE USDT pairs) and AT and Klines are not read at all. A symbol it does
// not route answers ErrNotConfigured.
type Reader struct {
	AT     Bars
	Klines Klines
	Chart  chartapi.Source
}

const (
	atWindowDays = 20 // days of bars one AT read spans; far under get_bars' 366-day limit
	atPageLimit  = 500
	atMaxPages   = 8
	klineRounds  = 6
)

var kst = time.FixedZone("KST", 9*60*60)

// TargetBars implements BarReader.
func (r Reader) TargetBars(ctx context.Context, sym Symbol, tf string, opens []time.Time) map[time.Time]Lookup {
	out := make(map[time.Time]Lookup, len(opens))
	step, ok := predictions.Timeframes[tf]
	if !ok {
		return fail(out, opens, ErrBarMissing)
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

// upbit reads AT's stored bars for the opens in windows of atWindowDays. The
// date range covers both the UTC and the KST date of each end, so it holds the
// bar whichever calendar AT filters by; rows are matched on their exact time.
func (r Reader) upbit(ctx context.Context, out map[time.Time]Lookup, atSymbol, tf string, step time.Duration, opens []time.Time) {
	market := autotrader.GetBarsParamsMarket("crypto")
	for len(opens) > 0 {
		end := 1
		for end < len(opens) && opens[end].Sub(opens[0]) < atWindowDays*24*time.Hour {
			end++
		}
		window := opens[:end]
		opens = opens[end:]
		first, last := window[0], window[len(window)-1]
		from := dateOf(first)
		if d := kstDateOf(first); d.Before(from) {
			from = d
		}
		to := dateOf(last)
		if d := kstDateOf(last); d.After(to) {
			to = d
		}
		rows, err := readBars(ctx, r.AT, &market, atSymbol, tf, from, to)
		if err != nil {
			fail(out, window, err)
			continue
		}
		byOpen := make(map[time.Time]autotrader.BarRow, len(rows))
		for _, row := range rows {
			byOpen[row.Time.UTC()] = row
		}
		for _, o := range window {
			row, ok := byOpen[o]
			switch {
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

func readBars(ctx context.Context, at Bars, market *autotrader.GetBarsParamsMarket, symbol, tf string, from, to time.Time) ([]autotrader.BarRow, error) {
	var rows []autotrader.BarRow
	var cursor *string
	for page := 0; page < atMaxPages; page++ {
		limit := atPageLimit
		res, err := at.GetBars(ctx, &autotrader.GetBarsParams{
			Symbol: symbol, Market: market, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
		if err != nil {
			return nil, errRead
		}
		raw, err := json.Marshal(res)
		if err != nil {
			return nil, errRead
		}
		var decoded struct {
			Data       []autotrader.BarRow `json:"data"`
			NextCursor *string             `json:"next_cursor"`
			Unknowns   []struct {
				Field  string `json:"field"`
				Reason string `json:"reason"`
			} `json:"unknowns"`
		}
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return nil, errRead
		}
		for _, unknown := range decoded.Unknowns {
			if unknown.Field == "total" && unknown.Reason == "count_unavailable" {
				return nil, errRead
			}
			if unknown.Field == "data" && (unknown.Reason == "upstream_error" || unknown.Reason == "unavailable" || unknown.Reason == "incomplete_evidence") {
				return nil, errRead
			}
		}
		rows = append(rows, decoded.Data...)
		if decoded.NextCursor == nil || *decoded.NextCursor == "" {
			return rows, nil
		}
		cursor = decoded.NextCursor
	}
	return nil, errRead // more pages than one read follows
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
