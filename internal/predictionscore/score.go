// Package predictionscore scores stored chart predictions against the bar they
// name, at read time. Nothing is stored and nothing runs on a schedule: every
// call reads the target bars again, so a score is never older than its bars.
//
// A prediction is a hit or a miss only when its target bar is closed and its
// prices are known. Open bars and absent stock bars in their first 24 hours
// after close are pending. Missing evidence never counts as a miss.
package predictionscore

import (
	"context"
	"errors"
	"math"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// Results.
const (
	Hit     = "hit"
	Miss    = "miss"
	Pending = "pending"
	Unknown = "unknown"
)

// Closed reasons. Every result carries exactly one.
const (
	ReasonConditionMet       = "condition_met"
	ReasonConditionNotMet    = "condition_not_met"
	ReasonTargetBarOpen      = "target_bar_open"
	ReasonTargetBarNotStored = "target_bar_not_stored"
	ReasonBarMissing         = "bar_missing"
	ReasonCoverageUnknown    = "coverage_unknown"
	ReasonSourceError        = "source_unavailable"
	ReasonNotConfigured      = "source_not_configured"
)

// Bar is one closed bar. Prices are exact decimal strings.
type Bar struct {
	OpenAt, CloseAt        time.Time
	Open, High, Low, Close string
	// Partial marks an AT bar built from fewer stored minutes than its bucket
	// holds, without proof that the exchange simply had no trades.
	Partial bool
}

// Lookup is what a reader found for one target bar: the bar, or why not.
type Lookup struct {
	Bar Bar
	Err error
}

// The errors a reader gives for one target bar. Any other error is a failed
// read and scores as unknown with ReasonSourceError.
var (
	// ErrBarMissing: the source holds no bar at that open time.
	ErrBarMissing = errors.New("bar missing")
	// ErrCoverageUnknown: the source holds a row for the bar, without its prices.
	ErrCoverageUnknown = errors.New("bar coverage unknown")
	// ErrNotConfigured: no reader serves the symbol's exchange in this process.
	ErrNotConfigured = errors.New("bar source not configured")
)

// BarReader reads the target bars of one symbol and timeframe. The map it
// returns holds an entry for every requested open time.
type BarReader interface {
	TargetBars(ctx context.Context, symbol Symbol, tf string, opens []time.Time) map[time.Time]Lookup
}

// BarValues are the prices a result was judged on.
type BarValues struct {
	High  string `json:"high"`
	Low   string `json:"low"`
	Close string `json:"close"`
}

// Scored is a stored prediction with its result.
type Scored struct {
	predictions.Row
	Result    string     `json:"result"`
	Reason    string     `json:"reason"`
	TargetBar *BarValues `json:"target_bar,omitempty"`
}

// Aggregate summarizes one (mode, symbol, tf, author). Live and blind
// predictions are never in the same aggregate.
type Aggregate struct {
	Mode    string `json:"mode"`
	Symbol  string `json:"symbol"`
	TF      string `json:"tf"`
	Author  string `json:"author"`
	Count   int    `json:"count"`
	Hits    int    `json:"hits"`
	Misses  int    `json:"misses"`
	Pending int    `json:"pending"`
	Unknown int    `json:"unknown"`
	// HitRate is hits over hits plus misses; null while nothing is scored.
	HitRate *float64 `json:"hit_rate"`
	// AvgProbability is the mean stated probability of all Count rows.
	AvgProbability float64 `json:"avg_probability"`
	// Brier is the mean of (probability - outcome)^2 over hit and miss rows,
	// outcome 1 for a hit and 0 for a miss; null while nothing is scored.
	Brier *float64 `json:"brier"`
}

// Report is the result of scoring a set of rows.
type Report struct {
	Rows       []Scored
	Aggregates []Aggregate
}

// Score scores rows at now, in the order given, and aggregates them. The
// reader is asked once per symbol and timeframe, and only for target bars that
// are closed at now.
func Score(ctx context.Context, reader BarReader, rows []predictions.Row, now time.Time) Report {
	type group struct {
		symbol Symbol
		tf     string
		opens  map[time.Time]bool
		err    error
	}
	groups := map[[2]string]*group{}
	ends := make([]time.Time, len(rows))
	for i, row := range rows {
		ends[i] = targetEnd(row)
		if closed(ends[i], now) {
			key := [2]string{row.Symbol, row.TF}
			g := groups[key]
			if g == nil {
				g = &group{tf: row.TF, opens: map[time.Time]bool{}}
				g.symbol, g.err = ParsePredictionSymbol(row.Symbol)
				groups[key] = g
			}
			g.opens[row.TargetBarOpenAt.UTC()] = true
		}
	}
	found := map[[2]string]map[time.Time]Lookup{}
	for key, g := range groups {
		if g.err != nil {
			continue
		}
		opens := make([]time.Time, 0, len(g.opens))
		for o := range g.opens {
			opens = append(opens, o)
		}
		sort.Slice(opens, func(i, j int) bool { return opens[i].Before(opens[j]) })
		if reader == nil {
			found[key] = map[time.Time]Lookup{}
			continue
		}
		found[key] = reader.TargetBars(ctx, g.symbol, g.tf, opens)
	}
	report := Report{Rows: make([]Scored, 0, len(rows))}
	for i, row := range rows {
		s := Scored{Row: row}
		switch {
		case !closed(ends[i], now):
			s.Result, s.Reason = Pending, ReasonTargetBarOpen
		case reader == nil || groups[[2]string{row.Symbol, row.TF}].err != nil:
			s.Result, s.Reason = Unknown, ReasonNotConfigured
		default:
			lookup, ok := found[[2]string{row.Symbol, row.TF}][row.TargetBarOpenAt.UTC()]
			s.Result, s.Reason, s.TargetBar = judge(row, lookup, ok)
			if s.Reason == ReasonBarMissing && predictions.IsQuizStock(row.Symbol) && now.Before(ends[i].Add(24*time.Hour)) {
				s.Result, s.Reason = Pending, ReasonTargetBarNotStored
			}
		}
		report.Rows = append(report.Rows, s)
	}
	report.Aggregates = aggregate(report.Rows)
	return report
}

func closed(end, now time.Time) bool {
	return !end.IsZero() && !now.Before(end)
}

func targetEnd(row predictions.Row) time.Time {
	if predictions.IsQuizStock(row.Symbol) {
		if row.TF != "1d" {
			return time.Time{}
		}
		exchange, _, _ := strings.Cut(row.Symbol, ":")
		market, _ := chartseries.StockRoute(exchange)
		_, _, end := chartseries.StockDay(market, row.TargetBarOpenAt)
		return end
	}
	step, ok := predictions.Timeframes[row.TF]
	if !ok {
		return time.Time{}
	}
	return row.TargetBarOpenAt.Add(step)
}

func judge(row predictions.Row, lookup Lookup, found bool) (string, string, *BarValues) {
	switch {
	case !found || errors.Is(lookup.Err, ErrBarMissing):
		return Unknown, ReasonBarMissing, nil
	case errors.Is(lookup.Err, ErrCoverageUnknown):
		return Unknown, ReasonCoverageUnknown, nil
	case errors.Is(lookup.Err, ErrNotConfigured):
		return Unknown, ReasonNotConfigured, nil
	case lookup.Err != nil:
		return Unknown, ReasonSourceError, nil
	}
	bar := lookup.Bar
	level, ok1 := rat(row.Level)
	high, ok2 := rat(bar.High)
	low, ok3 := rat(bar.Low)
	closing, ok4 := rat(bar.Close)
	if !ok1 || !ok2 || !ok3 || !ok4 {
		return Unknown, ReasonCoverageUnknown, nil
	}
	values := &BarValues{High: bar.High, Low: bar.Low, Close: bar.Close}
	var met, touch bool
	switch row.Kind {
	case predictions.KindCloseAbove:
		met = closing.Cmp(level) > 0
	case predictions.KindCloseBelow:
		met = closing.Cmp(level) < 0
	case predictions.KindTouchAbove:
		met, touch = high.Cmp(level) >= 0, true
	case predictions.KindTouchBelow:
		met, touch = low.Cmp(level) <= 0, true
	default:
		return Unknown, ReasonCoverageUnknown, nil
	}
	// A partly covered bar can hide the minute that decides the answer. Only a
	// touch that happened in the minutes we do hold is certain.
	if bar.Partial && !(touch && met) {
		return Unknown, ReasonCoverageUnknown, values
	}
	if met {
		return Hit, ReasonConditionMet, values
	}
	return Miss, ReasonConditionNotMet, values
}

func rat(s string) (*big.Rat, bool) { return new(big.Rat).SetString(s) }

func aggregate(rows []Scored) []Aggregate {
	type sums struct {
		a           Aggregate
		prob, brier *big.Rat
	}
	groups := map[[4]string]*sums{}
	for _, r := range rows {
		key := [4]string{r.Mode, r.Symbol, r.TF, r.Author}
		g := groups[key]
		if g == nil {
			g = &sums{a: Aggregate{Mode: r.Mode, Symbol: r.Symbol, TF: r.TF, Author: r.Author}, prob: new(big.Rat), brier: new(big.Rat)}
			groups[key] = g
		}
		g.a.Count++
		p, _ := rat(r.Probability)
		if p == nil {
			p = new(big.Rat)
		}
		g.prob.Add(g.prob, p)
		switch r.Result {
		case Hit, Miss:
			outcome := new(big.Rat)
			if r.Result == Hit {
				g.a.Hits++
				outcome.SetInt64(1)
			} else {
				g.a.Misses++
			}
			d := new(big.Rat).Sub(p, outcome)
			g.brier.Add(g.brier, d.Mul(d, d))
		case Pending:
			g.a.Pending++
		default:
			g.a.Unknown++
		}
	}
	out := make([]Aggregate, 0, len(groups))
	for _, g := range groups {
		a := g.a
		a.AvgProbability = Round6(RatFloat(new(big.Rat).Quo(g.prob, big.NewRat(int64(a.Count), 1))))
		if scored := a.Hits + a.Misses; scored > 0 {
			rate := Round6(float64(a.Hits) / float64(scored))
			brier := Round6(RatFloat(new(big.Rat).Quo(g.brier, big.NewRat(int64(scored), 1))))
			a.HitRate, a.Brier = &rate, &brier
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Mode != b.Mode {
			return a.Mode < b.Mode
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		if a.TF != b.TF {
			return a.TF < b.TF
		}
		return a.Author < b.Author
	})
	return out
}

// RatFloat is r as the nearest float64.
func RatFloat(r *big.Rat) float64 { f, _ := r.Float64(); return f }

// Round6 rounds a published score to six decimals.
func Round6(f float64) float64 { return math.Round(f*1e6) / 1e6 }
