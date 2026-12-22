package board

import (
	"cmp"
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
)

// BinanceSource is what the board reads from Binance's public market data:
// closed spot klines for the chart and the spot USDT pair list for search.
type BinanceSource interface {
	ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error)
	ClosedRange(ctx context.Context, symbol, tf string, from, until time.Time) ([]binancepublic.Kline, error)
	SpotInstruments(ctx context.Context, quote string) ([]binancepublic.Instrument, error)
}

type BinanceKlineSource interface {
	ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error)
	ClosedRange(ctx context.Context, symbol, tf string, from, until time.Time) ([]binancepublic.Kline, error)
}

// WithBinance enables the Binance spot chart and puts Binance spot USDT pairs
// into the crypto symbol search (hk 8882). The pair list is read once a day;
// a search never calls Binance.
func WithBinance(src BinanceSource) Option {
	return func(s *server) {
		s.binance = src
		s.catalog = &binanceCatalog{src: src}
	}
}

// WithBinanceUSDm enables the USD-M chart candle reader.
func WithBinanceUSDm(src BinanceKlineSource) Option {
	return func(s *server) { s.binanceUSDm = src }
}

// binanceCatalogTTL is how long the spot pair list is kept; a failed read is
// retried after binanceCatalogRetry, and the last good list keeps serving.
const (
	binanceCatalogTTL   = 24 * time.Hour
	binanceCatalogRetry = 10 * time.Minute
	binanceQuote        = "USDT"
)

type binanceCatalog struct {
	src       BinanceSource
	mu        sync.Mutex
	items     []binancepublic.Instrument
	fetchedAt time.Time // last good read
	triedAt   time.Time // last attempt, good or not
}

// instruments returns the cached list, refreshing it first when it is a day
// old (or when the last attempt failed and the retry time has passed).
func (c *binanceCatalog) instruments(ctx context.Context, now time.Time) []binancepublic.Instrument {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	due := c.fetchedAt.IsZero() || now.Sub(c.fetchedAt) >= binanceCatalogTTL
	if due && (c.triedAt.IsZero() || now.Sub(c.triedAt) >= binanceCatalogRetry) {
		c.triedAt = now
		if items, err := c.src.SpotInstruments(ctx, binanceQuote); err == nil {
			c.items, c.fetchedAt = items, now
		}
	}
	return c.items
}

// cryptoMarket reports whether a board market is a crypto venue tab.
func cryptoMarket(market string) bool { return market == "upbit" || market == "binance" }

// venueLabel is the venue and product of a crypto market, as shown on a
// search result.
func venueLabel(market string) string {
	if market == "binance" {
		return "바이낸스 현물"
	}
	return "업비트 현물"
}

// cryptoEntry is one tradable pair of one venue. Market is the board market,
// which is the venue: it goes into the link so BTC/KRW 업비트 and BTC/USDT
// 바이낸스 never share a page, a line or a plan.
type cryptoEntry struct {
	Market, Symbol, Base, Quote string
	Names                       []string
}

func (e cryptoEntry) pair() string { return e.Base + "/" + e.Quote }

// upbitPair splits an Upbit market code (KRW-BTC) into base and quote.
func upbitPair(symbol string) (base, quote string, ok bool) {
	quote, base, ok = strings.Cut(symbol, "-")
	return base, quote, ok && base != "" && quote != "" && !strings.Contains(base, "-")
}

// binancePair splits a Binance spot symbol quoted in USDT.
func binancePair(symbol string) (base, quote string, ok bool) {
	base, ok = strings.CutSuffix(symbol, binanceQuote)
	return base, binanceQuote, ok && base != ""
}

// cryptoRunEntries adds the pairs of a market's cached latest run and returns
// a notice when that run could not be searched. The cache is the board's own;
// searchRun reads it, or in the legacy mode reads the run once when this market
// has never been opened.
func (s server) cryptoRunEntries(ctx context.Context, market string, add func(cryptoEntry)) string {
	run, notice := s.searchRun(ctx, market)
	for board, rows := range run.Boards {
		// A futures board lists USD-M contracts; the chart reads spot only
		// (futures charts are out of scope), so they are not offered here.
		if strings.HasPrefix(board, "futures") {
			continue
		}
		for _, row := range rows {
			symbol := strings.ToUpper(strings.TrimSpace(row.Symbol))
			var base, quote string
			var ok bool
			if market == "binance" {
				base, quote, ok = binancePair(symbol)
			} else {
				base, quote, ok = upbitPair(symbol)
			}
			if ok {
				add(cryptoEntry{Market: market, Symbol: symbol, Base: base, Quote: quote, Names: []string{strings.TrimSpace(row.Name)}})
			}
		}
	}
	return notice
}

// cryptoEntries is the search index of both venues: the cached latest runs
// plus the Binance spot list, with the notice of a venue whose run was not
// searched.
func (s server) cryptoEntries(ctx context.Context) ([]cryptoEntry, string) {
	byKey := make(map[string]*cryptoEntry)
	var order []string
	add := func(e cryptoEntry) {
		key := e.Market + "\x00" + e.Symbol
		cur, ok := byKey[key]
		if !ok {
			byKey[key] = &e
			order = append(order, key)
			return
		}
		for _, name := range e.Names {
			if name != "" && !containsFold(cur.Names, name) {
				cur.Names = append(cur.Names, name)
			}
		}
	}
	upbitNotice := s.cryptoRunEntries(ctx, "upbit", add)
	binanceNotice := s.cryptoRunEntries(ctx, "binance", add)
	for _, in := range s.catalog.instruments(ctx, nowFunc()) {
		add(cryptoEntry{Market: "binance", Symbol: in.Symbol, Base: in.Base, Quote: in.Quote})
	}
	out := make([]cryptoEntry, 0, len(order))
	for _, key := range order {
		out = append(out, *byKey[key])
	}
	return out, cmp.Or(upbitNotice, binanceNotice)
}

func containsFold(list []string, value string) bool {
	for _, item := range list {
		if strings.EqualFold(item, value) {
			return true
		}
	}
	return false
}

const maxCryptoChoices = 30

// findCryptoSymbols answers one crypto query across both venues. A pair is
// listed per venue with its quote and venue in the label, exact base or code
// matches first.
func (s server) findCryptoSymbols(ctx context.Context, term string) ([]symbolChoice, string) {
	needle := strings.ToLower(strings.TrimSpace(term))
	type ranked struct {
		rank   int
		choice symbolChoice
		base   string
	}
	var found []ranked
	entries, notice := s.cryptoEntries(ctx)
	for _, e := range entries {
		rank, name := cryptoMatch(e, needle)
		if rank < 0 {
			continue
		}
		label := e.pair() + " · " + venueLabel(e.Market)
		found = append(found, ranked{rank, symbolChoice{
			Symbol: e.Symbol, Name: name, Label: label, Pair: e.pair(), Market: e.Market,
			URL: symbolURL(e.Market, e.Symbol, name),
		}, e.Base})
	}
	sort.SliceStable(found, func(i, j int) bool {
		a, b := found[i], found[j]
		if a.rank != b.rank {
			return a.rank < b.rank
		}
		if a.base != b.base {
			return a.base < b.base
		}
		if a.choice.Market != b.choice.Market {
			return a.choice.Market == "upbit"
		}
		return a.choice.Symbol < b.choice.Symbol
	})
	if len(found) > maxCryptoChoices {
		found = found[:maxCryptoChoices]
	}
	out := make([]symbolChoice, len(found))
	for i, f := range found {
		out[i] = f.choice
	}
	return out, notice
}

// cryptoMatch ranks e against a lowercase needle: 0 for an exact code, pair or
// base, 1 for a base or code that starts with it or a name that contains it, -1 for no
// match. The second result is the display name that matched, when one did.
func cryptoMatch(e cryptoEntry, needle string) (int, string) {
	name := firstName(e.Names)
	switch {
	case strings.EqualFold(e.Symbol, needle), strings.EqualFold(e.pair(), needle), strings.EqualFold(e.Base, needle):
		return 0, name
	case strings.HasPrefix(strings.ToLower(e.Base), needle), strings.HasPrefix(strings.ToLower(e.Symbol), needle):
		return 1, name
	}
	for _, n := range e.Names {
		if n != "" && strings.Contains(strings.ToLower(n), needle) {
			return 1, n
		}
	}
	return -1, ""
}

func firstName(names []string) string {
	for _, n := range names {
		if n != "" {
			return n
		}
	}
	return ""
}
