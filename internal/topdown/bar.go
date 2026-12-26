// Package topdown holds the rules of the three-timeframe (top-down) practice
// that the board and the MCP server share: the chart bars it reads, the checks
// a plan must pass before it is stored and the scoring of a stored plan.
package topdown

import (
	"context"
	"math/big"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/markettime"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Bar is one chart bar. Prices are exact decimal strings beside their float
// values, which are only for drawing.
type Bar struct {
	At              time.Time
	End, Received   time.Time
	Volume          *float64
	Open, High      float64
	Low, Close      float64
	OpenS, HighS    string
	LowS, CloseS    string
	VolumeS         string // exact source volume, for the pattern volume labels
	Known, Partial  bool
	UnknownReason   string
	CoverageMissing bool
	NoTradeGap      bool // the gap since the previous bar is proven trade-free
	Follows         bool // consecutive with the preceding plotted bar
	EndsSeries      bool // the bar closes its session; no later bar continues it
}

// Timeframe is one chart timeframe and the days of bars one read of it covers.
type Timeframe struct {
	TF, Label string
	Days      int
	Step      time.Duration
}

// Timeframes are the chart timeframes, shortest first. Every market's chart
// offers them all except 12h, which only the round-the-clock markets have.
//
// 40 days is the most a stored Upbit read of 4h and 12h bars can cover: they
// are built from 1m rows and one read takes 60,000 of them (57,600 in 40 days).
var Timeframes = []Timeframe{
	{"15m", "15m", 14, markettime.Step("15m")},
	{"1h", "1h", 14, markettime.Step("1h")},
	{"4h", "4h", 40, markettime.Step("4h")},
	{"12h", "12h", 40, markettime.Step("12h")},
	{"1d", "1d", 180, markettime.Step("1d")},
}

// Step is the bar length of tf on a market's chart, or zero when the chart does
// not offer it.
func Step(market, tf string) time.Duration {
	if tf == "12h" && market != "upbit" && market != "binance" {
		return 0
	}
	for _, t := range Timeframes {
		if t.TF == tf {
			return t.Step
		}
	}
	return 0
}

// MarketDays is how many days of tf bars one chart read of a market covers:
// Days, except that Binance serves 4h itself and keeps 14 days of it.
func MarketDays(market, tf string) int {
	if market == "binance" && tf == "4h" {
		return 14
	}
	return Days(tf)
}

// Days is how many days of tf bars one chart read covers.
func Days(tf string) int {
	for _, t := range Timeframes {
		if t.TF == tf {
			return t.Days
		}
	}
	return 14
}

// Intervals lists a market's top-down practice timeframes, longest first, and
// those that can be the higher timeframe of a practice. A practice takes three
// and only Binance has them: its plans are also recorded and scored outside the
// board, from Binance klines.
func Intervals(market string) (all, highs []string) {
	all = []string{"1d", "1h"}
	if market == "binance" {
		all = []string{"1d", "12h", "4h", "1h"}
	}
	return all, []string{"1d"}
}

// TimeframesOrdered reports whether the three timeframes run from long to short.
func TimeframesOrdered(market, htf, zoneTF, triggerTF string) bool {
	high := Step(market, htf)
	zone := Step(market, zoneTF)
	trigger := Step(market, triggerTF)
	return high > zone && zone > trigger && trigger > 0
}

// ValidTimeframes reports whether a market's chart can replay these three.
func ValidTimeframes(market, htf, zoneTF, triggerTF string) bool {
	all, highs := Intervals(market)
	return slices.Contains(highs, htf) && slices.Contains(all, zoneTF) && slices.Contains(all, triggerTF) &&
		TimeframesOrdered(market, htf, zoneTF, triggerTF)
}

// ExactPrice parses a provider decimal string without float conversion.
func ExactPrice(s string) (*big.Rat, bool) {
	if s == "" || strings.ContainsAny(s, "/eE") {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok
}

// ExactDecimal prints price exactly, or with 12 decimals when it does not end.
func ExactDecimal(price *big.Rat) string {
	if price == nil {
		return ""
	}
	digits, exact := price.FloatPrec()
	if !exact {
		digits = 12
	}
	text := price.FloatString(digits)
	if strings.Contains(text, ".") {
		text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	}
	return text
}

// BarIndex is the index of the last bar that opens at or before at, or -1.
func BarIndex(bars []Bar, at time.Time) int {
	return sort.Search(len(bars), func(i int) bool { return bars[i].At.After(at) }) - 1
}

// BarAt is the complete bar that opens exactly at at.
func BarAt(bars []Bar, at time.Time) (Bar, bool) {
	i := BarIndex(bars, at)
	if i < 0 || i >= len(bars) || !bars[i].At.Equal(at) || !bars[i].Known || bars[i].Partial {
		return Bar{}, false
	}
	return bars[i], true
}

// Consecutive reports whether no bar is missing between previous and bar.
func Consecutive(market, tf string, previous, bar Bar) bool {
	if market == "upbit" || market == "binance" {
		return bar.At.Equal(previous.End)
	}
	if tf == "1d" {
		return bar.Follows
	}
	return bar.Follows || chartseries.RegularSessionRollover(market, previous.At, previous.End, bar.At)
}

// BinanceBars turns closed klines into chart bars. Prices keep the exact
// decimal strings the API sent; a bar whose price does not parse is unknown.
// Volume is left to the caller that draws it.
func BinanceBars(klines []binancepublic.Kline) []Bar {
	bars := make([]Bar, 0, len(klines))
	parse := func(s string) (float64, bool) {
		n, err := strconv.ParseFloat(s, 64)
		return n, err == nil
	}
	for i, k := range klines {
		bar := Bar{At: k.Open, End: k.Close, OpenS: k.O, HighS: k.H, LowS: k.L, CloseS: k.C, VolumeS: k.BaseVolume}
		bar.Follows = i > 0 && klines[i-1].Close.Equal(k.Open)
		var okO, okH, okL, okC bool
		bar.Open, okO = parse(k.O)
		bar.High, okH = parse(k.H)
		bar.Low, okL = parse(k.L)
		bar.Close, okC = parse(k.C)
		bar.Known = okO && okH && okL && okC
		if !bar.Known {
			bar.OpenS, bar.HighS, bar.LowS, bar.CloseS = "", "", "", ""
			bar.UnknownReason = "missing_data"
		}
		bars = append(bars, bar)
	}
	return bars
}

// Klines reads closed Binance spot klines.
type Klines interface {
	ClosedUntil(ctx context.Context, symbol, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error)
}

// BinanceCount is how many closed tf bars a read of days of them asks for.
func BinanceCount(tf string, days int) int {
	step := Step("binance", tf)
	if step == 0 || days <= 0 {
		return 0
	}
	return min(days*int(24*time.Hour/step), binancepublic.MaxCount)
}

// Window reads the bars the replay of a Binance symbol shows at cutoff: those
// closed by then, oldest first.
func Window(ctx context.Context, klines Klines, symbol, tf string, cutoff time.Time) ([]Bar, error) {
	count := BinanceCount(tf, MarketDays("binance", tf))
	if count == 0 {
		return nil, binancepublic.ErrInvalid
	}
	rows, err := klines.ClosedUntil(ctx, symbol, tf, cutoff, count)
	if err != nil {
		return nil, err
	}
	return closedBy(BinanceBars(rows), cutoff), nil
}

// ObservationEnd is when the last bar a plan is observed over closes.
func ObservationEnd(row predictions.TopDownPracticeRow) time.Time {
	return row.TriggerAt.Add(time.Duration(row.Deadline+1) * Step(row.Market, row.TriggerTF))
}

// Observation reads the bars a Binance plan is scored over: the trigger bar
// and the Deadline bars after it, as far as they have closed by now.
func Observation(ctx context.Context, klines Klines, row predictions.TopDownPracticeRow, now time.Time) ([]Bar, error) {
	until := ObservationEnd(row)
	if now.Before(until) {
		until = now
	}
	rows, err := klines.ClosedUntil(ctx, row.Symbol, row.TriggerTF, until, min(row.Deadline+1, binancepublic.MaxCount))
	if err != nil {
		return nil, err
	}
	return closedBy(BinanceBars(rows), now), nil
}

func closedBy(bars []Bar, at time.Time) []Bar {
	closed := make([]Bar, 0, len(bars))
	for _, b := range bars {
		if !b.End.IsZero() && !b.End.After(at) {
			closed = append(closed, b)
		}
	}
	return closed
}
