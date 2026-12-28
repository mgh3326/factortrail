package tradeplanscore

import (
	"context"
	"github.com/mgh3326/factortrail/internal/plancontext"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"math/big"
	"sort"
	"time"
)

// Scored is a stored plan with its result. Bars are the bars the plan was
// replayed over, for drawing; they are not part of the JSON.
type Scored struct {
	predictions.PlanRow
	State        string     `json:"state"`
	Reason       string     `json:"reason"`
	Entered      bool       `json:"entered"`
	EntryPrice   *string    `json:"entry_price"`
	EntryBarOpen *time.Time `json:"entry_bar_open_at"`
	TargetsHit   int        `json:"targets_hit"`
	ExitPrice    *string    `json:"exit_price"`
	ExitBarOpen  *time.Time `json:"exit_bar_open_at"`
	// R has four decimals and is set only for stopped, target_hit and expired_open.
	R *string `json:"r"`
	// LadderFills and FilledWeight are set for a plan with an entry ladder
	// (hk 8863): each level with whether and when it filled, and the weight
	// that filled, 0 to 1 (eight decimals). EntryPrice is then the average of the
	// filled levels and R is measured on the filled part.
	LadderFills  []LadderFill `json:"ladder_fills,omitempty"`
	FilledWeight *string      `json:"filled_weight,omitempty"`
	// ContextBuckets sorts the plan's stored context snapshot: funding (lt0,
	// ge0, na), volume (below_avg, above_avg, na). A backfilled value is na for
	// a live plan and carries a _backfilled suffix for a retro one.
	ContextBuckets map[string]string     `json:"context_buckets"`
	Bars           []predictionscore.Bar `json:"-"`
	// rat is R before rounding, for the aggregates.
	rat *big.Rat
}

// LadderFill is one entry level of a scored plan.
type LadderFill struct {
	Price     string     `json:"price"`
	Weight    string     `json:"weight"`
	Filled    bool       `json:"filled"`
	FillBarAt *time.Time `json:"fill_bar_open_at"`
}

// Aggregate summarizes one (author_kind, author, symbol, record_mode). Live and
// retro plans are never in the same aggregate.
type Aggregate struct {
	AuthorKind string `json:"author_kind"`
	Author     string `json:"author"`
	Symbol     string `json:"symbol,omitempty"`
	RecordMode string `json:"record_mode"`
	// Dimension and Bucket are set on a context-bucket aggregate only.
	Dimension string `json:"dimension,omitempty"`
	Bucket    string `json:"bucket,omitempty"`
	Plans     int    `json:"plans"`
	// Entered counts plans whose position was filled, whatever happened next.
	Entered      int `json:"entered"`
	NotTriggered int `json:"not_triggered"`
	Pending      int `json:"pending"`
	Open         int `json:"open"`
	Stopped      int `json:"stopped"`
	TargetHit    int `json:"target_hit"`
	ExpiredOpen  int `json:"expired_open"`
	Ambiguous    int `json:"ambiguous"`
	Unknown      int `json:"unknown"`
	// Decided is stopped, target_hit and expired_open: the plans with an R.
	Decided int `json:"decided"`
	Wins    int `json:"wins"`
	// TriggeredRate is entered over entered plus not_triggered; null while
	// no plan has settled either way.
	TriggeredRate *float64 `json:"triggered_rate"`
	// WinRate is wins (R above zero) over decided; null while nothing is decided.
	WinRate *float64 `json:"win_rate"`
	// AvgR is the mean R of the decided plans, four decimals; null while nothing is decided.
	AvgR *string `json:"avg_r"`
}

// Report is the result of scoring a set of plans.
type Report struct {
	Rows       []Scored
	Aggregates []Aggregate
	// BucketAggregates are per (record_mode, author_kind, author, dimension,
	// bucket): the same counts as Aggregates, so win rate and average R can be
	// compared across a context bucket. Live and retro stay apart.
	BucketAggregates []Aggregate
}

// readSpanBars bounds the bars one TargetBars call spans, under the Binance
// reader's 6 x 500 bar walk.
const readSpanBars = 2500

// Stored readers can batch the many dates of a plan. Existing bar
// readers still supply TargetBars, including the crypto replay fixtures.
type planReader interface {
	PlanBars(context.Context, predictionscore.Symbol, string, []time.Time) map[time.Time]predictionscore.Lookup
}

// Score scores rows at now, in the order given, and aggregates them. The
// reader is asked per symbol and timeframe for the union of the bars the plans
// of that pair are replayed over, in chunks no wider than readSpanBars.
func Score(ctx context.Context, reader predictionscore.BarReader, rows []predictions.PlanRow, now time.Time) Report {
	type group struct {
		symbol predictionscore.Symbol
		err    error
		opens  map[time.Time]bool
		found  map[time.Time]predictionscore.Lookup
	}
	groups := map[[2]string]*group{}
	for _, row := range rows {
		key := [2]string{row.Symbol, row.TF}
		g := groups[key]
		if g == nil {
			g = &group{opens: map[time.Time]bool{}}
			g.symbol, g.err = predictionscore.ParsePredictionSymbol(row.Symbol)
			groups[key] = g
		}
		for _, o := range Opens(row, now) {
			g.opens[o] = true
		}
	}
	for key, g := range groups {
		g.found = map[time.Time]predictionscore.Lookup{}
		if g.err != nil || reader == nil || len(g.opens) == 0 {
			continue
		}
		opens := make([]time.Time, 0, len(g.opens))
		for o := range g.opens {
			opens = append(opens, o)
		}
		sort.Slice(opens, func(i, j int) bool { return opens[i].Before(opens[j]) })
		read := reader.TargetBars
		if ranged, ok := reader.(planReader); ok {
			read = ranged.PlanBars
		}
		step := predictions.Timeframes[key[1]]
		// One read per chunk whose first and last bar lie at most readSpanBars
		// apart: the readers walk back from the newest bar they are asked for and
		// stop after a bounded number of bars (Binance: 3000), so one read over
		// every plan would turn the oldest plans into unknown as plans accumulate.
		for start := 0; start < len(opens); {
			end := start + 1
			for end < len(opens) && opens[end].Sub(opens[start]) <= readSpanBars*step {
				end++
			}
			for o, l := range read(ctx, g.symbol, key[1], opens[start:end]) {
				g.found[o] = l
			}
			start = end
		}
	}
	report := Report{Rows: make([]Scored, 0, len(rows))}
	for _, row := range rows {
		g := groups[[2]string{row.Symbol, row.TF}]
		var res Result
		if g.err != nil || reader == nil {
			res = Result{State: StateUnknown, Reason: ReasonNotConfigured}
		} else {
			res = Evaluate(row, g.found, now)
		}
		report.Rows = append(report.Rows, scored(row, res, g.found, now))
	}
	report.Aggregates = aggregate(report.Rows, "")
	report.BucketAggregates = append(aggregate(report.Rows, "funding"), aggregate(report.Rows, "volume")...)
	return report
}

func scored(row predictions.PlanRow, res Result, found map[time.Time]predictionscore.Lookup, now time.Time) Scored {
	s := Scored{ContextBuckets: plancontext.Buckets(row.Context, row.RecordMode), PlanRow: row, State: res.State, Reason: res.Reason, Entered: res.Entered,
		EntryBarOpen: res.EntryBarOpen, TargetsHit: res.TargetsHit, ExitBarOpen: res.ExitBarOpen, rat: res.R}
	if res.Entered {
		p := res.EntryPrice
		s.EntryPrice = &p
	}
	if res.ExitPrice != "" {
		p := res.ExitPrice
		s.ExitPrice = &p
	}
	if res.R != nil {
		r := res.R.FloatString(4)
		s.R = &r
	}
	for _, l := range res.Levels {
		s.LadderFills = append(s.LadderFills, LadderFill{Price: l.Price, Weight: l.Weight, Filled: l.Filled, FillBarAt: l.BarOpen})
	}
	if res.FilledWeight != nil {
		w := res.FilledWeight.FloatString(8)
		s.FilledWeight = &w
	}
	for _, o := range Opens(row, now) {
		if l, ok := found[o]; ok && l.Err == nil {
			s.Bars = append(s.Bars, l.Bar)
		}
	}
	return s
}

// aggregate groups rows by author and symbol (dim empty) or by author and one
// context dimension's bucket (dim set), always inside one record_mode.
func aggregate(rows []Scored, dim string) []Aggregate {
	type sums struct {
		a Aggregate
		r *big.Rat
	}
	groups := map[[5]string]*sums{}
	for _, row := range rows {
		a := Aggregate{AuthorKind: row.AuthorKind, Author: row.Author, Symbol: row.Symbol, RecordMode: row.RecordMode}
		if dim != "" {
			a.Symbol, a.Dimension, a.Bucket = "", dim, row.ContextBuckets[dim]
		}
		key := [5]string{a.AuthorKind, a.Author, a.Symbol, a.RecordMode, a.Bucket}
		g := groups[key]
		if g == nil {
			g = &sums{a: a, r: new(big.Rat)}
			groups[key] = g
		}
		g.a.Plans++
		if row.Entered {
			g.a.Entered++
		}
		switch row.State {
		case StateNotTriggered:
			g.a.NotTriggered++
		case StatePending:
			g.a.Pending++
		case StateOpen:
			g.a.Open++
		case StateAmbiguous:
			g.a.Ambiguous++
		case StateStopped, StateTargetHit, StateExpiredOpen:
			switch row.State {
			case StateStopped:
				g.a.Stopped++
			case StateTargetHit:
				g.a.TargetHit++
			default:
				g.a.ExpiredOpen++
			}
			g.a.Decided++
			g.r.Add(g.r, row.rat)
			if row.rat.Sign() > 0 {
				g.a.Wins++
			}
		default:
			g.a.Unknown++
		}
	}
	out := make([]Aggregate, 0, len(groups))
	for _, g := range groups {
		a := g.a
		if settled := a.Entered + a.NotTriggered; settled > 0 {
			rate := predictionscore.Round6(float64(a.Entered) / float64(settled))
			a.TriggeredRate = &rate
		}
		if a.Decided > 0 {
			rate := predictionscore.Round6(float64(a.Wins) / float64(a.Decided))
			avg := new(big.Rat).Quo(g.r, big.NewRat(int64(a.Decided), 1)).FloatString(4)
			a.WinRate, a.AvgR = &rate, &avg
		}
		out = append(out, a)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		switch {
		case a.RecordMode != b.RecordMode:
			return a.RecordMode < b.RecordMode
		case a.AuthorKind != b.AuthorKind:
			return a.AuthorKind < b.AuthorKind
		case a.Author != b.Author:
			return a.Author < b.Author
		case a.Symbol != b.Symbol:
			return a.Symbol < b.Symbol
		}
		return a.Bucket < b.Bucket
	})
	return out
}
