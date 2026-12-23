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
	lowQuantile  = 0.025
	highQuantile = 0.975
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
type Interval struct{ Low, High float64 }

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

	type week struct {
		net *big.Rat
		n   int
	}
	weeks := map[time.Time]*week{}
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
			weeks[monday] = &week{net: new(big.Rat)}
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
			sum, _ := weeks[monday].net.Float64()
			blocks[i] = block{sum, weeks[monday].n}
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
	case i != nil && i.Low > 0:
		out.Verdict = VerdictProfit
	case i != nil && i.High < 0:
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
	if o.TouchOpen == nil || !okGross || !okNet {
		return trade{}, fmt.Errorf("closed zone %s %s lacks its touch time or R", r.Symbol, r.FormedOpen.Format(time.RFC3339))
	}
	return trade{Record: r, touched: *o.TouchOpen, gross: gross, net: net}, nil
}

// weekOf is the Monday that starts the UTC week of at.
func weekOf(at time.Time) time.Time {
	y, m, d := at.UTC().Date()
	day := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	return day.AddDate(0, 0, -(int(day.Weekday())+6)%7)
}

// block is the trades of one week: the sum of their net R and their number.
type block struct {
	net float64
	n   int
}

// bootstrap draws as many weeks as there are, with replacement, and takes the
// mean net R per trade of each draw.
func bootstrap(blocks []block) *Interval {
	random := rand.New(rand.NewPCG(seed1, seed2))
	means := make([]float64, resamples)
	for i := range means {
		var sum float64
		var n int
		for range blocks {
			b := blocks[random.IntN(len(blocks))]
			sum += b.net
			n += b.n
		}
		means[i] = sum / float64(n)
	}
	slices.Sort(means)
	return &Interval{quantile(means, lowQuantile), quantile(means, highQuantile)}
}

// quantile reads a sorted slice with linear interpolation between neighbours.
func quantile(sorted []float64, q float64) float64 {
	at := q * float64(len(sorted)-1)
	i := int(at)
	if i+1 >= len(sorted) {
		return sorted[len(sorted)-1]
	}
	return sorted[i] + (at-float64(i))*(sorted[i+1]-sorted[i])
}

// Stopped reports that the record of a symbol is not being kept up: it was
// never looked at, or the last hour looked at closed more than three hours ago.
func Stopped(through, now time.Time) bool { return through.IsZero() || now.Sub(through) > stale }
