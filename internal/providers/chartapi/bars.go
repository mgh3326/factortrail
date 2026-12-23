package chartapi

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"time"
)

// ErrUnsupportedSymbol: the symbol maps to no series the API serves.
var ErrUnsupportedSymbol = errors.New("symbol not served by the chart API")

// Series is the API series of one symbol.
type Series struct {
	Market string
	Venue  string
	Symbol string
}

// MaxWalkWindows caps the requests one backward walk makes. A 4h walk of 500
// bars needs about 83 day-long windows, so the cap covers the largest count.
const MaxWalkWindows = 90

// walkLimit caps the total time one Walk spends across all its windows. It is
// a package variable so tests can shorten it.
var walkLimit = 60 * time.Second

// FillError: a window carried an incomplete bucket while the API's fill state
// said the fill failed. It wraps ErrUnavailable and names the state.
type FillError struct {
	State FillState
}

func (e *FillError) Error() string { return "chart API fill failed: " + string(e.State) }

func (e *FillError) Unwrap() error { return ErrUnavailable }

// fillFailed reports whether a response fill state means the put failed and
// another try may succeed. Every other state, including none, skipped, ok, partial,
// an empty state and an unknown word, lets the walk continue.
func fillFailed(s FillState) bool {
	switch s {
	case FillTimeout, FillRateLimited, FillBusy, FillErrorState, FillUnavailable:
		return true
	}
	return false
}

// Route maps a Factortrail symbol (exchange and ticker, as in UPBIT:BTCKRW or
// BINANCE:BTCUSDT) to its API series. UPBIT serves KRW quotes (Symbol
// KRW-<BASE>); BINANCE serves USDT spot pairs. Any other symbol is
// ErrUnsupportedSymbol.
func Route(exchange, ticker string) (Series, error) {
	switch exchange {
	case "UPBIT":
		if base, ok := strings.CutSuffix(ticker, "KRW"); ok && upperAlnum(base) {
			return Series{Market: "crypto", Venue: "upbit", Symbol: "KRW-" + base}, nil
		}
	case "BINANCE":
		if base, ok := strings.CutSuffix(ticker, "USDT"); ok && upperAlnum(base) {
			return Series{Market: "crypto", Venue: "binance", Symbol: ticker}, nil
		}
	}
	return Series{}, ErrUnsupportedSymbol
}

func upperAlnum(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

// plan returns the API interval for a bar length and the longest span one
// request may cover: one day of minutes for 1m, 1000 days for 1d (the API's
// per-request caps).
func plan(step time.Duration) (Interval, time.Duration, bool) {
	switch step {
	case 24 * time.Hour:
		return Interval1d, 1000 * 24 * time.Hour, true
	case 15 * time.Minute, time.Hour, 4 * time.Hour:
		return Interval1m, 1440 * time.Minute, true
	}
	return "", 0, false
}

// MaxSpan is the longest range one Window read of step bars may cover, or zero
// for a bar length Window does not read.
func MaxSpan(step time.Duration) time.Duration {
	_, span, _ := plan(step)
	return span
}

// Outcome is what one bar of a timeframe comes to.
type Outcome int

const (
	// Confirmed: a closed bar with prices (Answer.Bar).
	Confirmed Outcome = iota
	// NoTrade: every minute (or the day) had no trade, so there are no prices.
	NoTrade
	// Incomplete: a minute or the day is forming, not collected or absent.
	Incomplete
)

// Bucket is one closed bar of a timeframe. Prices and volume are exact decimal
// text: High and Low are the extreme values as the API sent them.
type Bucket struct {
	OpenAt, CloseAt                time.Time
	Open, High, Low, Close, Volume string
}

// Answer is the outcome of one bar open. Err is set when the read that
// should have answered it failed; then Outcome and Bar are not meaningful.
type Answer struct {
	Open    time.Time
	Outcome Outcome
	Bar     Bucket
	Err     error
}

// Window reads the buckets of one timeframe in [from, until). from and until
// are aligned to step, and the span must fit one request for that timeframe.
// It returns an Answer for every bucket open in the range.
func Window(ctx context.Context, src Source, s Series, step time.Duration, from, until time.Time) (map[time.Time]Answer, error) {
	out, _, err := window(ctx, src, s, step, from, until)
	return out, err
}

// FillReport is what the API says its gap fill of one read came to: the fill
// state, the bars it stored and whether it goes on filling.
type FillReport struct {
	State      FillState
	Inserted   int
	Continuing bool
}

// WindowFill is Window that also returns the read's fill report, which is zero
// when the read failed.
func WindowFill(ctx context.Context, src Source, s Series, step time.Duration, from, until time.Time) (map[time.Time]Answer, FillReport, error) {
	return window(ctx, src, s, step, from, until)
}

// window is Window with the response's fill report.
func window(ctx context.Context, src Source, s Series, step time.Duration, from, until time.Time) (map[time.Time]Answer, FillReport, error) {
	interval, maxSpan, ok := plan(step)
	if !ok || !from.Before(until) || until.Sub(from) > maxSpan || !from.Truncate(step).Equal(from) || !until.Truncate(step).Equal(until) {
		return nil, FillReport{}, ErrInvalid
	}
	resp, err := src.Bars(ctx, Query{Market: s.Market, Venue: s.Venue, Symbol: s.Symbol, Interval: interval, From: from, To: until})
	if err != nil {
		return nil, FillReport{}, err
	}
	report := FillReport{State: resp.Fill, Inserted: resp.Inserted, Continuing: resp.Continuing}
	out := make(map[time.Time]Answer, int(until.Sub(from)/step))
	if interval == Interval1d {
		byOpen := make(map[time.Time]BarStatus, len(resp.Bars))
		for _, bs := range resp.Bars {
			byOpen[bs.Time] = bs
		}
		for o := from; o.Before(until); o = o.Add(step) {
			bs, ok := byOpen[o]
			out[o] = fromDay(o, step, bs, ok)
		}
		return out, report, nil
	}
	byMinute := make(map[time.Time]BarStatus, len(resp.Bars))
	for _, bs := range resp.Bars {
		byMinute[bs.Time] = bs
	}
	at := func(t time.Time) (BarStatus, bool) {
		bs, ok := byMinute[t]
		return bs, ok
	}
	for o := from; o.Before(until); o = o.Add(step) {
		out[o] = fold(o, step, at)
	}
	return out, report, nil
}

// fromDay answers one daily bar directly.
func fromDay(open time.Time, step time.Duration, bs BarStatus, ok bool) Answer {
	a := Answer{Open: open, Outcome: Incomplete}
	if !ok {
		return a
	}
	switch bs.Status {
	case StatusNoTrade:
		a.Outcome = NoTrade
	case StatusConfirmed:
		if bs.Bar != nil {
			a.Outcome = Confirmed
			a.Bar = Bucket{OpenAt: open, CloseAt: open.Add(step), Open: bs.Bar.Open, High: bs.Bar.High, Low: bs.Bar.Low, Close: bs.Bar.Close, Volume: bs.Bar.Volume}
		}
	}
	return a
}

// fold builds the bucket [open, open+step) from its 1m answers. A minute that
// is absent, forming or not collected makes the bucket incomplete; a no_trade
// minute counts as present with no trade. The bucket is no_trade only when
// every minute is.
func fold(open time.Time, step time.Duration, at func(time.Time) (BarStatus, bool)) Answer {
	a := Answer{Open: open, Outcome: Incomplete}
	var (
		b        = Bucket{OpenAt: open, CloseAt: open.Add(step)}
		hi, lo   *big.Rat
		volume   = new(big.Rat)
		volumeOK = true
		traded   bool
		noTrade  int
		minutes  int
	)
	for t := open; t.Before(open.Add(step)); t = t.Add(time.Minute) {
		minutes++
		bs, ok := at(t)
		if !ok {
			return a
		}
		switch bs.Status {
		case StatusNoTrade:
			noTrade++
			continue
		case StatusConfirmed:
		default:
			return a
		}
		if bs.Bar == nil {
			return a
		}
		h, okH := new(big.Rat).SetString(bs.Bar.High)
		l, okL := new(big.Rat).SetString(bs.Bar.Low)
		if !okH || !okL {
			return a
		}
		if !traded {
			b.Open = bs.Bar.Open
			hi, lo = h, l
			b.High, b.Low = bs.Bar.High, bs.Bar.Low
			traded = true
		}
		if h.Cmp(hi) > 0 {
			hi, b.High = h, bs.Bar.High
		}
		if l.Cmp(lo) < 0 {
			lo, b.Low = l, bs.Bar.Low
		}
		b.Close = bs.Bar.Close
		if bs.Bar.Volume == "" {
			volumeOK = false
		} else if v, ok := new(big.Rat).SetString(bs.Bar.Volume); ok && volumeOK {
			volume.Add(volume, v)
		} else {
			volumeOK = false
		}
	}
	if !traded {
		if noTrade == minutes {
			a.Outcome = NoTrade
		}
		return a
	}
	if volumeOK {
		b.Volume = decimalText(volume)
	}
	a.Outcome = Confirmed
	a.Bar = b
	return a
}

// decimalText renders a sum of decimal values exactly, with the fewest digits
// after the point.
func decimalText(r *big.Rat) string {
	for k := 0; k <= 40; k++ {
		scale := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(k)), nil))
		if new(big.Rat).Mul(r, scale).IsInt() {
			return r.FloatString(k)
		}
	}
	return r.FloatString(40)
}

// Opens answers the buckets whose opens are given, with as few requests as
// the span limit allows. Every requested open gets an Answer; a failed read
// answers its opens with Err. Opens are aligned to step.
func Opens(ctx context.Context, src Source, s Series, step time.Duration, opens []time.Time) map[time.Time]Answer {
	out := make(map[time.Time]Answer, len(opens))
	_, maxSpan, ok := plan(step)
	if !ok {
		for _, o := range opens {
			out[o] = Answer{Open: o, Err: ErrInvalid}
		}
		return out
	}
	sorted := append([]time.Time(nil), opens...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Before(sorted[j]) })
	for i := 0; i < len(sorted); {
		start := sorted[i]
		j := i
		for j+1 < len(sorted) && sorted[j+1].Add(step).Sub(start) <= maxSpan {
			j++
		}
		until := sorted[j].Add(step)
		m, err := Window(ctx, src, s, step, start, until)
		for k := i; k <= j; k++ {
			o := sorted[k]
			if err != nil {
				out[o] = Answer{Open: o, Err: err}
				continue
			}
			out[o] = m[o]
		}
		i = j + 1
	}
	return out
}

// Walk reads the closed buckets of one timeframe that end at or before cutoff,
// newest first, a span at a time, until count buckets with prices are found,
// MaxWalkWindows requests were made, three windows in a row held no confirmed
// bucket, or walkLimit passed. A window with an incomplete bucket whose fill
// state failed is judged by the bars collected so far, this window included:
//   - at least count bars, and every incomplete bucket older than the count-th
//     newest bar: the walk answers the count newest bars with no error;
//   - at least count bars with an incomplete bucket newer than that bar, or
//     fewer than count bars: the walk ends with a *FillError.
//
// It returns the bars oldest first and the number of incomplete buckets at or
// after the oldest bar returned (all incomplete buckets when none is
// returned). A no_trade bucket has no prices and is left out without being
// counted.
func Walk(ctx context.Context, src Source, s Series, step time.Duration, cutoff time.Time, count int) ([]Bucket, int, error) {
	_, maxSpan, ok := plan(step)
	if !ok {
		return nil, 0, ErrInvalid
	}
	wctx, cancel := context.WithTimeout(ctx, walkLimit)
	defer cancel()
	end := cutoff.Add(-step).Truncate(step).Add(step)
	var (
		bars       []Bucket
		incomplete []time.Time
		quiet      int
	)
	for w := 0; w < MaxWalkWindows && len(bars) < count; w++ {
		from := end.Add(-maxSpan)
		m, fill, err := window(wctx, src, s, step, from, end)
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, ctx.Err()
			}
			if wctx.Err() != nil {
				return nil, 0, fmt.Errorf("%w: walk exceeded %s", ErrUnavailable, walkLimit)
			}
			return nil, 0, err
		}
		confirmed := false
		var windowIncomplete []time.Time
		for o := end.Add(-step); !o.Before(from); o = o.Add(-step) {
			a := m[o]
			switch a.Outcome {
			case Confirmed:
				bars = append(bars, a.Bar)
				confirmed = true
			case Incomplete:
				windowIncomplete = append(windowIncomplete, o)
			}
		}
		incomplete = append(incomplete, windowIncomplete...)
		if len(windowIncomplete) > 0 && fillFailed(fill.State) && !olderThanCount(windowIncomplete, bars, count) {
			return nil, 0, &FillError{State: fill.State}
		}
		if confirmed {
			quiet = 0
		} else if quiet++; quiet >= 3 {
			break
		}
		end = from
	}
	if len(bars) > count {
		bars = bars[:count]
	}
	// bars is newest first here; reverse to oldest first.
	for i, j := 0, len(bars)-1; i < j; i, j = i+1, j-1 {
		bars[i], bars[j] = bars[j], bars[i]
	}
	unknown := 0
	for _, o := range incomplete {
		if len(bars) == 0 || !o.Before(bars[0].OpenAt) {
			unknown++
		}
	}
	return bars, unknown, nil
}

// olderThanCount reports whether every open is older than the count-th newest
// bar in bars (newest first), so the count newest bars are complete without
// them. It is false while bars holds fewer than count bars.
func olderThanCount(opens []time.Time, bars []Bucket, count int) bool {
	if count < 1 || len(bars) < count {
		return false
	}
	cut := bars[count-1].OpenAt
	for _, o := range opens {
		if !o.Before(cut) {
			return false
		}
	}
	return true
}
