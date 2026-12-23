// Package binancepublic reads closed spot and USD-M klines from Binance's public market
// data API. It sends GET requests to one fixed host, follows no redirect,
// sends no key and no account identifier, and returns prices as the exact
// decimal strings the API gives.
package binancepublic

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"time"
)

// Host is the only host the reader contacts.
const Host = "api.binance.com"

const (
	klinesPath    = "/api/v3/klines"
	maxBodyBytes  = 4 << 20
	requestBudget = 10 * time.Second
	// MaxCount is the most closed bars one call returns.
	MaxCount = 500
)

// Intervals maps a timeframe to the API interval and its length. The API
// names are the same as ours.
var Intervals = map[string]time.Duration{
	"1m":  time.Minute,
	"15m": 15 * time.Minute,
	"1h":  time.Hour,
	"4h":  4 * time.Hour,
	"12h": 12 * time.Hour,
	"1d":  24 * time.Hour,
	"1w":  7 * 24 * time.Hour,
}

var (
	symbolRE = regexp.MustCompile(`^[A-Z0-9]{5,20}$`)
	assetRE  = regexp.MustCompile(`^[A-Z0-9]{2,15}$`)
)

// ErrUnavailable is returned for every failed read: a transport error, a
// non-200 status, a redirect or a body that is not klines. The reason is not
// carried, so nothing from the response can leak.
var ErrUnavailable = errors.New("binance klines unavailable")

// ErrRateLimited is the ErrUnavailable of a klines request answered with 429
// or 418: the caller must stop asking for now.
var ErrRateLimited = fmt.Errorf("%w: rate limited", ErrUnavailable)

// ErrInvalid marks a request the reader refuses before sending it.
var ErrInvalid = errors.New("invalid klines request")

// Kline is one closed bar. Prices and volume are decimal strings as sent.
// Close is the end of the bar: the API's closeTime plus one millisecond,
// because the API reports the last millisecond the bar covers.
type Kline struct {
	Open                   time.Time
	Close                  time.Time
	O, H, L, C, BaseVolume string
}

// Reader fetches klines.
type Reader struct {
	client *http.Client
	base   string // scheme://host, overridable in tests only
	path   string
}

// New returns a Reader for the public API.
func New() *Reader { return newReader("https://"+Host, klinesPath, nil) }

// NewUSDm returns a read-only reader for Binance USD-M futures klines.
func NewUSDm() *Reader { return newReader("https://fapi.binance.com", usdmKlinesPath, nil) }

// NewWithTransport is New with the HTTP transport replaced, so a test can
// answer the request without a network. The host stays api.binance.com.
func NewWithTransport(rt http.RoundTripper) *Reader {
	return newReader("https://"+Host, klinesPath, rt)
}

// NewUSDmWithTransport is NewUSDm with an injected transport for tests.
func NewUSDmWithTransport(rt http.RoundTripper) *Reader {
	return newReader("https://fapi.binance.com", usdmKlinesPath, rt)
}

// newReader builds a Reader for base. A nil transport uses the default one.
const usdmKlinesPath = "/fapi/v1/klines"

func newReader(base, path string, rt http.RoundTripper) *Reader {
	return &Reader{
		base: base,
		path: path,
		client: &http.Client{
			Timeout:       requestBudget,
			Transport:     rt,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// ClosedUntil returns up to count bars of symbol (for example BTCUSDT) and
// timeframe tf whose Close is at or before cutoff, oldest first. A bar that is
// still open at cutoff is never returned, even when the API sends it.
func (r *Reader) ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]Kline, error) {
	step, ok := Intervals[tf]
	if !ok || !symbolRE.MatchString(symbol) || count < 1 || count > MaxCount || cutoff.IsZero() {
		return nil, ErrInvalid
	}
	q := url.Values{}
	q.Set("symbol", symbol)
	q.Set("interval", tf)
	// endTime selects bars by open time, so the newest candidate is the bar
	// that opens at cutoff; it is dropped below. Ask for one more than count so
	// that dropping it still leaves count bars.
	q.Set("endTime", strconv.FormatInt(cutoff.UnixMilli(), 10))
	q.Set("limit", strconv.Itoa(count+1))
	return r.readClosed(ctx, q, step, time.Time{}, cutoff, count)
}

// ClosedRange returns the closed candles of a page of aligned slots in [from, until).
// A missing candle does not pull an older candle into the page.
func (r *Reader) ClosedRange(ctx context.Context, symbol, tf string, from, until time.Time) ([]Kline, error) {
	step, ok := Intervals[tf]
	if !ok || !symbolRE.MatchString(symbol) || from.IsZero() ||
		!from.Equal(from.Truncate(step)) || !until.Equal(until.Truncate(step)) {
		return nil, ErrInvalid
	}
	count := int(until.Sub(from) / step)
	if count < 1 || count > MaxCount {
		return nil, ErrInvalid
	}
	q := url.Values{
		"symbol": {symbol}, "interval": {tf},
		"startTime": {strconv.FormatInt(from.UnixMilli(), 10)},
		"endTime":   {strconv.FormatInt(until.UnixMilli()-1, 10)},
		"limit":     {strconv.Itoa(count)},
	}
	return r.readClosed(ctx, q, step, from, until, count)
}

func (r *Reader) readClosed(ctx context.Context, q url.Values, step time.Duration, from, cutoff time.Time, count int) ([]Kline, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+r.path+"?"+q.Encode(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusTeapot {
		return nil, ErrRateLimited
	}
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil || len(body) > maxBodyBytes {
		return nil, ErrUnavailable
	}
	all, err := parseKlines(body, step)
	if err != nil {
		return nil, ErrUnavailable
	}
	closed := all[:0:0]
	for _, k := range all {
		if (from.IsZero() || !k.Open.Before(from)) && !k.Close.After(cutoff) {
			closed = append(closed, k)
		}
	}
	if len(closed) > count {
		closed = closed[len(closed)-count:]
	}
	return closed, nil
}

// parseKlines decodes the API's array-of-arrays. Each row is
// [openTime, open, high, low, close, volume, closeTime, ...]. A row whose
// times do not span exactly one step is refused: the cutoff rule depends on it.
func parseKlines(body []byte, step time.Duration) ([]Kline, error) {
	var rows [][]json.RawMessage
	if err := json.Unmarshal(body, &rows); err != nil {
		return nil, err
	}
	out := make([]Kline, 0, len(rows))
	for _, row := range rows {
		if len(row) < 7 {
			return nil, errors.New("short row")
		}
		var openMs, closeMs int64
		if err := json.Unmarshal(row[0], &openMs); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(row[6], &closeMs); err != nil {
			return nil, err
		}
		k := Kline{Open: time.UnixMilli(openMs).UTC(), Close: time.UnixMilli(closeMs + 1).UTC()}
		for i, dst := range []*string{&k.O, &k.H, &k.L, &k.C, &k.BaseVolume} {
			if err := json.Unmarshal(row[i+1], dst); err != nil || *dst == "" {
				return nil, fmt.Errorf("column %d", i+1)
			}
		}
		if k.Close.Sub(k.Open) != step {
			return nil, errors.New("bar length differs from its interval")
		}
		out = append(out, k)
	}
	return out, nil
}

const (
	exchangeInfoPath = "/api/v3/exchangeInfo"
	// maxExchangeInfoBytes bounds the spot symbol list, which is several MB.
	maxExchangeInfoBytes = 32 << 20
)

// Instrument is one spot pair that trades now, for example BTC and USDT for
// BTCUSDT.
type Instrument struct {
	Symbol, Base, Quote string
}

// SpotInstruments returns the spot pairs quoted in quote (for example USDT)
// whose status is TRADING, sorted by symbol. It is one request for the whole
// list; callers cache the answer (the list changes by days, not minutes).
func (r *Reader) SpotInstruments(ctx context.Context, quote string) ([]Instrument, error) {
	if r.path != klinesPath || !assetRE.MatchString(quote) {
		return nil, ErrInvalid
	}
	q := url.Values{}
	q.Set("permissions", "SPOT")
	q.Set("symbolStatus", "TRADING")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.base+exchangeInfoPath+"?"+q.Encode(), nil)
	if err != nil {
		return nil, ErrUnavailable
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.client.Do(req)
	if err != nil {
		return nil, ErrUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, ErrUnavailable
	}
	var body struct {
		Symbols []struct {
			Symbol string `json:"symbol"`
			Status string `json:"status"`
			Base   string `json:"baseAsset"`
			Quote  string `json:"quoteAsset"`
		} `json:"symbols"`
	}
	limited := io.LimitReader(resp.Body, maxExchangeInfoBytes+1)
	if err := json.NewDecoder(limited).Decode(&body); err != nil || len(body.Symbols) == 0 {
		return nil, ErrUnavailable
	}
	out := make([]Instrument, 0, len(body.Symbols)/4)
	for _, s := range body.Symbols {
		if s.Status != "TRADING" || s.Quote != quote || !symbolRE.MatchString(s.Symbol) || !assetRE.MatchString(s.Base) {
			continue
		}
		out = append(out, Instrument{Symbol: s.Symbol, Base: s.Base, Quote: s.Quote})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Symbol < out[j].Symbol })
	return out, nil
}
