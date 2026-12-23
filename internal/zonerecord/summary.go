package zonerecord

import (
	"cmp"
	"fmt"
	"math/big"
	"math/rand/v2"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/zonev1"
)

// Group is the one bucket a record is counted in. Only GroupJudged counts
// toward the sample and enters an average.
type Group string

const (
	GroupWaiting    Group = "waiting"    // no outcome
	GroupUnfilled   Group = "unfilled"   // never filled
	GroupGap        Group = "gap"        // minutes are missing
	GroupIneligible Group = "ineligible" // closed, but a condition failed
	GroupJudged     Group = "judged"     // closed and eligible
)

// GroupOf returns the group of one record.
func GroupOf(r Record) Group {
	o := r.Outcome
	switch {
	case o == nil:
		return GroupWaiting
	case o.State == zonev1.Unfilled:
		return GroupUnfilled
	case o.State == zonev1.GapMinutes:
		return GroupGap
	case o.State != zonev1.Closed:
		return GroupWaiting
	case !o.Eligible:
		return GroupIneligible
	}
	return GroupJudged
}

const (
	// SampleSize is how many judged trades the verdict is made of.
	SampleSize = 50
	// The interval of the study the rule came from.
	resamples    = 10000
	lowPerMille  = 25
	highPerMille = 975
	// The same records must give the same interval.
	seed1, seed2 = 0x7a6f6e65, 0x76657264
	// stale is how old the last hour looked at may be.
	stale = 3 * time.Hour
)

// Verdict is what the sample says about mean net R.
type Verdict string

const (
	VerdictNone    Verdict = "" // the sample is not settled
	VerdictProfit  Verdict = "profit"
	VerdictLoss    Verdict = "loss"
	VerdictUnknown Verdict = "unknown"
)

// Interval is the 95% interval of mean net R.
type Interval struct{ Low, High *big.Rat }

// Summary is what the records say so far.
type Summary struct {
	// Counts holds every record by group, Ineligible those of GroupIneligible
	// by reason.
	Counts     map[Group]int
	Ineligible map[string]int
	// Sample is the number of judged trades in the sample, at most SampleSize.
	// Every figure below is of the sample. Later counts the judged trades
	// after it.
	Sample, Later int
	Wins, Losses  int      // net R above zero, not above zero
	MeanNet       *big.Rat // nil without a trade
	MeanGross     *big.Rat // nil without a trade
	// Weeks is the number of UTC weeks with a confirmation in the sample.
	Weeks    int
	Interval *Interval // nil with fewer than two weeks
	Verdict  Verdict
}

type trade struct {
	Record
	touched    time.Time
	gross, net *big.Rat
}

// Summarize counts the records and judges the first SampleSize judged trades by
// touch time, then symbol. The verdict is made once the sample is full and no
// zone confirmed by the last touch in it is still without an outcome. The order
// of records does not matter.
func Summarize(records []Record) (Summary, error) {
	out := Summary{Counts: map[Group]int{}, Ineligible: map[string]int{}}
	var judged []trade
	for _, r := range records {
		group := GroupOf(r)
		out.Counts[group]++
		switch group {
		case GroupIneligible:
			out.Ineligible[r.Outcome.Reason]++
		case GroupJudged:
			t, err := judgedTrade(r)
			if err != nil {
				return Summary{}, err
			}
			judged = append(judged, t)
		}
	}
	slices.SortFunc(judged, func(a, b trade) int {
		return cmp.Or(a.touched.Compare(b.touched), cmp.Compare(a.Symbol, b.Symbol), a.FormedOpen.Compare(b.FormedOpen))
	})
	sample := judged[:min(len(judged), SampleSize)]
	out.Sample, out.Later = len(sample), len(judged)-len(sample)
	if len(sample) == 0 {
		return out, nil
	}

	weeks := map[time.Time]*block{}
	net, gross := new(big.Rat), new(big.Rat)
	for _, t := range sample {
		net.Add(net, t.net)
		gross.Add(gross, t.gross)
		if t.net.Sign() > 0 {
			out.Wins++
		} else {
			out.Losses++
		}
		monday := weekOf(t.ConfirmedAt)
		if weeks[monday] == nil {
			weeks[monday] = &block{net: new(big.Rat)}
		}
		weeks[monday].net.Add(weeks[monday].net, t.net)
		weeks[monday].n++
	}
	count := big.NewRat(int64(len(sample)), 1)
	out.MeanNet, out.MeanGross = net.Quo(net, count), gross.Quo(gross, count)
	out.Weeks = len(weeks)
	if out.Weeks >= 2 {
		starts := make([]time.Time, 0, len(weeks))
		for monday := range weeks {
			starts = append(starts, monday)
		}
		slices.SortFunc(starts, time.Time.Compare)
		blocks := make([]block, len(starts))
		for i, monday := range starts {
			blocks[i] = *weeks[monday]
		}
		out.Interval = bootstrap(blocks)
	}

	if len(sample) < SampleSize {
		return out, nil
	}
	last := sample[SampleSize-1].touched
	if slices.ContainsFunc(records, func(r Record) bool {
		return GroupOf(r) == GroupWaiting && !r.ConfirmedAt.After(last)
	}) {
		return out, nil
	}
	switch i := out.Interval; {
	case i != nil && i.Low.Sign() > 0:
		out.Verdict = VerdictProfit
	case i != nil && i.High.Sign() < 0:
		out.Verdict = VerdictLoss
	default:
		out.Verdict = VerdictUnknown
	}
	return out, nil
}

func judgedTrade(r Record) (trade, error) {
	o := r.Outcome
	gross, okGross := new(big.Rat).SetString(o.GrossR)
	net, okNet := new(big.Rat).SetString(o.NetR)
	touched, okTouch := touchedAt(*o)
	if !okTouch || !okGross || !okNet {
		return trade{}, fmt.Errorf("closed zone %s %s lacks its touch time or R", r.Symbol, r.FormedOpen.Format(time.RFC3339))
	}
	return trade{Record: r, touched: touched, gross: gross, net: net}, nil
}

// touchedAt is the hour in which the price reached the zone: the earlier of the
// stored touch hour and the hour of the first fill. They are the same with
// every hour served. When the exchange lacks the hour of the touch, the minutes
// still fill, and the stored touch is absent or is a later hour.
func touchedAt(o Outcome) (time.Time, bool) {
	var at time.Time
	if o.TouchOpen != nil {
		at = *o.TouchOpen
	}
	if first, ok := FirstFill(o); ok {
		if hour := first.Truncate(time.Hour); at.IsZero() || hour.Before(at) {
			at = hour
		}
	}
	return at, !at.IsZero()
}

// FirstFill is the time of the earliest stored fill, and false without one.
func FirstFill(o Outcome) (time.Time, bool) {
	var first time.Time
	for _, e := range o.Executions {
		if e.Kind == "fill" && (first.IsZero() || e.At.Before(first)) {
			first = e.At
		}
	}
	return first, !first.IsZero()
}

// weekOf is the Monday that starts the UTC week of at.
func weekOf(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
}

// block is the trades of one week: the sum of their net R and their number.
type block struct {
	net *big.Rat
	n   int
}

// bootstrap draws as many weeks as there are, with replacement, and takes the
// mean net R per trade of each draw. It is exact, so an end of the interval
// that is zero has the sign of zero.
func bootstrap(blocks []block) *Interval {
	// The week sums over one denominator, so that a draw adds integers.
	denom := big.NewInt(1)
	for _, b := range blocks {
		d := b.net.Denom()
		denom.Mul(denom, new(big.Int).Quo(d, new(big.Int).GCD(nil, nil, denom, d)))
	}
	sums := make([]*big.Int, len(blocks))
	for i, b := range blocks {
		sums[i] = new(big.Int).Mul(b.net.Num(), new(big.Int).Quo(denom, b.net.Denom()))
	}
	random := rand.New(rand.NewPCG(seed1, seed2))
	means := make([]*big.Rat, resamples)
	sum := new(big.Int)
	for i := range means {
		sum.SetInt64(0)
		n := 0
		for range blocks {
			drawn := random.IntN(len(blocks))
			sum.Add(sum, sums[drawn])
			n += blocks[drawn].n
		}
		means[i] = new(big.Rat).SetFrac(sum, new(big.Int).Mul(denom, big.NewInt(int64(n))))
	}
	slices.SortFunc(means, (*big.Rat).Cmp)
	return &Interval{quantile(means, lowPerMille), quantile(means, highPerMille)}
}

// quantile reads a sorted slice at perMille/1000, with linear interpolation
// between neighbours.
func quantile(sorted []*big.Rat, perMille int) *big.Rat {
	at := perMille * (len(sorted) - 1)
	i := at / 1000
	out := new(big.Rat).Set(sorted[i])
	if i+1 < len(sorted) {
		step := new(big.Rat).Sub(sorted[i+1], sorted[i])
		out.Add(out, step.Mul(step, big.NewRat(int64(at%1000), 1000)))
	}
	return out
}

// Stopped reports that the record of a symbol is not being kept up: it was
// never looked at, or the last hour looked at closed more than three hours ago.
func Stopped(through, now time.Time) bool { return through.IsZero() || now.Sub(through) > stale }
