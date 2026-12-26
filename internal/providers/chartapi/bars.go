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
// said the fill failed, so another try may give its bars. It wraps
// ErrUnavailable and names the state.
type FillError struct {
	State FillState
}

func (e *FillError) Error() string { return "chart API fill failed: " + string(e.State) }

func (e *FillError) Unwrap() error { return ErrUnavailable }

// FillFailed reports whether a response fill state means the put failed and
// another try may succeed. Every other state, including none, skipped, ok, partial,
// an empty state and an unknown word, lets the walk continue.
func FillFailed(s FillState) bool {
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

// barRead is which API bars answer a timeframe and the longest range one
// request for them may cover.
type barRead struct {
	interval Interval
	span     time.Duration
}

// maxDirectBars is the most direct 1h or 4h bars the API answers in one
// request.
const maxDirectBars = 1000

// walkMargin is how many bars beyond the ones it still needs Walk asks for in
// one request of direct bars.
const walkMargin = 20

// Direct returns the interval Window, WindowFill and Walk ask the API for when
// they read s's step bars as they are. It is the one place that picks which
// series those are: the API answers Binance and Upbit KRW 1h and 4h from the
// exchange's own candles, and stores none of them. It refuses those of Upbit's
// other quote markets.
func Direct(s Series, step time.Duration) (Interval, bool) {
	if s.Market != "crypto" || s.Venue != "binance" && (s.Venue != "upbit" || !strings.HasPrefix(s.Symbol, "KRW-")) {
		return "", false
	}
	switch step {
	case time.Hour:
		return Interval1h, true
	case 4 * time.Hour:
		return Interval4h, true
	}
	return "", false
}

// plan is the read of Window, WindowFill and Walk: the direct bars of the
// series Direct names, else what basePlan reads.
func plan(s Series, step time.Duration) (barRead, bool) {
	if interval, ok := Direct(s, step); ok {
		return barRead{interval, maxDirectBars * step}, true
	}
	return basePlan(step)
}

// basePlan reads any series from its 1m or 1d bars, up to the API's
// per-request caps of one day of minutes or 1000 days. Opens uses it for every
// series, so scoring stays on minutes.
func basePlan(step time.Duration) (barRead, bool) {
	switch step {
	case 24 * time.Hour:
		return barRead{Interval1d, 1000 * 24 * time.Hour}, true
	case 15 * time.Minute, time.Hour, 4 * time.Hour:
		return barRead{Interval1m, 1440 * time.Minute}, true
	}
	return barRead{}, false
}

// MaxSpan is the longest range one Window read of s's step bars may cover, or
// zero for a bar length Window does not read.
func MaxSpan(s Series, step time.Duration) time.Duration {
	read, _ := plan(s, step)
	return read.span
}

// Outcome is what one bar of a timeframe comes to.
type Outcome int

const (
	// Confirmed: a closed bar with prices (Answer.Bar).
	Confirmed Outcome = iota
	// NoTrade: every minute (or the day) had no trade, so there are no prices.
	NoTrade
	// Incomplete: a minute or the bar the API answers is forming, incomplete,
	// not collected or absent.
	Incomplete
)

// Bucket is one closed bar of a timeframe. Prices and volume are exact decimal
// text: High and Low are the extreme values as the API sent them.
type Bucket struct {
	OpenAt, CloseAt                time.Time
	Open, High, Low, Close, Volume string
	// NoTradeGap says that every bucket between the previous bucket returned
	// with this one and this one had no trade. Only Walk, WalkSince and Range
	// set it.
	NoTradeGap bool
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
// are aligned to step, and the span must fit one request (MaxSpan). It returns
// an Answer for every bucket open in the range. A refused request is
// ErrInvalid; a direct read is not asked again as 1m bars.
//
// A direct read with an incomplete bucket whose fill failed is a *FillError:
// nothing stores those bars, so the API answers a failed fetch of them with no
// values, and a caller that does not see the fill state (the quiz save check
// and the reveal) would take that for bars that do not exist.
func Window(ctx context.Context, src Source, s Series, step time.Duration, from, until time.Time) (map[time.Time]Answer, error) {
	out, report, err := WindowFill(ctx, src, s, step, from, until)
	if err != nil {
		return nil, err
	}
	if _, direct := Direct(s, step); direct {
		if err := DirectFillError(out, report); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// DirectFillError is what a read that WindowFill answered comes to: a
// *FillError when its fill failed and left a bucket incomplete, else nil. Window
// asks it of direct reads only; Range asks it of every series.
func DirectFillError(answers map[time.Time]Answer, report FillReport) error {
	if !FillFailed(report.State) {
		return nil
	}
	for _, a := range answers {
		if a.Outcome == Incomplete {
			return &FillError{State: report.State}
		}
	}
	return nil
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
	read, ok := plan(s, step)
	if !ok {
		return nil, FillReport{}, ErrInvalid
	}
	return window(ctx, src, s, read, step, from, until)
}

// window makes the one request of read and answers the step buckets in
// [from, until) from it.
func window(ctx context.Context, src Source, s Series, read barRead, step time.Duration, from, until time.Time) (map[time.Time]Answer, FillReport, error) {
	if !from.Before(until) || until.Sub(from) > read.span || !from.Truncate(step).Equal(from) || !until.Truncate(step).Equal(until) {
		return nil, FillReport{}, ErrInvalid
	}
	resp, err := src.Bars(ctx, Query{Market: s.Market, Venue: s.Venue, Symbol: s.Symbol, Interval: read.interval, From: from, To: until})
	if err != nil {
		return nil, FillReport{}, err
	}
	report := FillReport{State: resp.Fill, Inserted: resp.Inserted, Continuing: resp.Continuing}
	out := make(map[time.Time]Answer, int(until.Sub(from)/step))
	byOpen := make(map[time.Time]BarStatus, len(resp.Bars))
	for _, bs := range resp.Bars {
		byOpen[bs.Time] = bs
	}
	at := func(t time.Time) (BarStatus, bool) {
		bs, ok := byOpen[t]
		return bs, ok
	}
	for o := from; o.Before(until); o = o.Add(step) {
		switch {
		case read.interval == Interval1m:
			out[o] = fold(o, step, at)
		case read.interval.Direct():
			bs, ok := at(o)
			out[o] = fromDirect(o, step, bs, ok)
		default:
			bs, ok := at(o)
			out[o] = fromBar(o, step, bs, ok)
		}
	}
	return out, report, nil
}

// fromDirect answers one direct 1h or 4h bar with the texts fold would give:
// prices as sent and volume as decimalText writes it.
func fromDirect(open time.Time, step time.Duration, bs BarStatus, ok bool) Answer {
	a := fromBar(open, step, bs, ok)
	if a.Outcome != Confirmed {
		return a
	}
	_, okH := new(big.Rat).SetString(a.Bar.High)
	_, okL := new(big.Rat).SetString(a.Bar.Low)
	if !okH || !okL {
		return Answer{Open: open, Outcome: Incomplete}
	}
	if v, ok := new(big.Rat).SetString(a.Bar.Volume); ok {
		a.Bar.Volume = decimalText(v)
	} else {
		a.Bar.Volume = ""
	}
	return a
}

// fromBar answers one bar the API answers as it is. Only a confirmed bar has
// prices, whatever values came with another status.
func fromBar(open time.Time, step time.Duration, bs BarStatus, ok bool) Answer {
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
	read, ok := basePlan(step)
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
		for j+1 < len(sorted) && sorted[j+1].Add(step).Sub(start) <= read.span {
			j++
		}
		until := sorted[j].Add(step)
		m, _, err := window(ctx, src, s, read, step, start, until)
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
// bucket, or walkLimit passed. A window of direct bars covers the bars still
// needed plus walkMargin, at most MaxSpan; any other window covers MaxSpan.
//
// A window with an incomplete bucket whose fill state failed is judged by the
// bars collected so far, this window included:
//   - at least count bars, and every incomplete bucket older than the count-th
//     newest bar: the walk answers the count newest bars with no error;
//   - at least count bars with an incomplete bucket newer than that bar, or
//     fewer than count bars: the walk ends with a *FillError.
//
// It returns the bars oldest first and the number of incomplete buckets at or
// after the oldest bar returned (all incomplete buckets when none is
// returned). A no_trade bucket has no prices and is left out without being
// counted; the NoTradeGap of the bar after it keeps that it was one.
func Walk(ctx context.Context, src Source, s Series, step time.Duration, cutoff time.Time, count int) ([]Bucket, int, error) {
	return WalkSince(ctx, src, s, step, time.Time{}, cutoff, count)
}

// WalkSince is Walk bounded below: the walk stops at since, and a bucket that
// opens earlier is neither returned nor counted, so it cannot end the walk with
// a *FillError. A zero since bounds nothing.
func WalkSince(ctx context.Context, src Source, s Series, step time.Duration, since, cutoff time.Time, count int) ([]Bucket, int, error) {
	read, ok := plan(s, step)
	if !ok {
		return nil, 0, ErrInvalid
	}
	wctx, cancel := context.WithTimeout(ctx, walkLimit)
	defer cancel()
	end := cutoff.Add(-step).Truncate(step).Add(step)
	var (
		bars       []Bucket
		incomplete []time.Time
		noTrade    = map[int64]bool{}
		quiet      int
	)
	for w := 0; w < MaxWalkWindows && len(bars) < count && end.After(since); w++ {
		span := read.span
		if read.interval.Direct() {
			span = min(span, time.Duration(count-len(bars)+walkMargin)*step)
		}
		from := end.Add(-span)
		m, fill, err := window(wctx, src, s, read, step, from, end)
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
		for o := end.Add(-step); !o.Before(from) && !o.Before(since); o = o.Add(-step) {
			a := m[o]
			switch a.Outcome {
			case Confirmed:
				bars = append(bars, a.Bar)
				confirmed = true
			case Incomplete:
				windowIncomplete = append(windowIncomplete, o)
			case NoTrade:
				noTrade[o.Unix()] = true
			}
		}
		incomplete = append(incomplete, windowIncomplete...)
		if len(windowIncomplete) > 0 && FillFailed(fill.State) && !olderThanCount(windowIncomplete, bars, count) {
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
	markNoTradeGaps(bars, step, noTrade)
	unknown := 0
	for _, o := range incomplete {
		if len(bars) == 0 || !o.Before(bars[0].OpenAt) {
			unknown++
		}
	}
	return bars, unknown, nil
}

// Range reads the confirmed buckets of [from, until) in one request, oldest
// first. from and until are as Window takes them. Unlike Walk it judges
// nothing: a bucket without prices is left out whatever the fill state says.
// fill is what the read's fill came to over the range, DirectFillError for
// every series: a *FillError when the fill failed and a bucket is incomplete,
// else nil. The bars and err are the same whatever fill is.
func Range(ctx context.Context, src Source, s Series, step time.Duration, from, until time.Time) (bars []Bucket, fill error, err error) {
	answers, report, err := WindowFill(ctx, src, s, step, from, until)
	if err != nil {
		return nil, nil, err
	}
	fill = DirectFillError(answers, report)
	noTrade := map[int64]bool{}
	for o := from; o.Before(until); o = o.Add(step) {
		switch a := answers[o]; a.Outcome {
		case Confirmed:
			bars = append(bars, a.Bar)
		case NoTrade:
			noTrade[o.Unix()] = true
		}
	}
	markNoTradeGaps(bars, step, noTrade)
	return bars, fill, nil
}

// markNoTradeGaps sets NoTradeGap on each bucket of bars (oldest first) that
// has empty slots since the previous one, all of them in noTrade (by the Unix
// second of their open).
func markNoTradeGaps(bars []Bucket, step time.Duration, noTrade map[int64]bool) {
	for i := 1; i < len(bars); i++ {
		at := bars[i-1].CloseAt
		if !at.Before(bars[i].OpenAt) {
			continue
		}
		for at.Before(bars[i].OpenAt) && noTrade[at.Unix()] {
			at = at.Add(step)
		}
		bars[i].NoTradeGap = at.Equal(bars[i].OpenAt)
	}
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
