package zonerecord

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"slices"
	"sort"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/zonev1"
)

const (
	// history is how far before the scan start the hours are read. The rule
	// looks back 50 hours from a zone's first bar for its pivot.
	history    = 60 * time.Hour
	life       = zonev1.LifeSeconds * time.Second
	backfill   = 2 * time.Hour
	roundedTo  = 12
	hourSecond = int64(time.Hour / time.Second)
)

// The classes of a failed symbol.
const (
	classRead      = "read"              // a request failed or its answer is unusable
	classRateLimit = "rate_limited"      // 429 or 418: the run stops asking
	classNoHour    = "last_hour_missing" // the last closed hour is not in the answer
	classData      = "bad_data"          // the rule refuses the bars or a stored zone
	classDatabase  = "database"
	classCanceled  = "canceled"
	skipLocked     = "locked"
)

// Klines reads closed bars.
type Klines interface {
	ClosedRange(ctx context.Context, symbol, tf string, from, until time.Time) ([]binancepublic.Kline, error)
}

// Runner makes one pass over the symbols.
type Runner struct {
	Klines  Klines
	Store   Store
	Symbols []string      // nil means Symbols()
	Pause   time.Duration // between two requests
}

// Outcomes counts new outcomes by state.
type Outcomes struct {
	Closed     int `json:"closed"`
	Unfilled   int `json:"unfilled"`
	GapMinutes int `json:"gap_minutes"`
}

// OpenZone is one zone without a final outcome: its fixed prices and its values
// at the report's as_of, from the closed hours only. Prices are written as the
// stored records write them.
type OpenZone struct {
	FormedOpen  time.Time  `json:"formed_open"`
	ConfirmedAt time.Time  `json:"confirmed_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	Top         string     `json:"top"`
	Mid         string     `json:"mid"`
	Bottom      string     `json:"bottom"`
	Stop        string     `json:"stop"`
	Average     string     `json:"average"`
	Risk        string     `json:"risk"`
	StopPercent string     `json:"stop_percent"`
	T1          string     `json:"t1"`
	Reward      string     `json:"reward"`
	Eligible    bool       `json:"eligible"`
	Reason      string     `json:"reason,omitempty"`
	State       string     `json:"state"` // waiting, open or gap_minutes
	TouchOpen   *time.Time `json:"touch_open,omitempty"`
}

// SymbolReport is what the pass did for one symbol. A symbol that failed or was
// skipped wrote nothing, its counts are zero and Open is empty.
type SymbolReport struct {
	Symbol        string   `json:"symbol"`
	NewCandidates int      `json:"new_candidates"`
	NewOutcomes   Outcomes `json:"new_outcomes"`
	Unresolved    int      `json:"unresolved"`
	// Open lists the unresolved zones confirmed by as_of, oldest formation
	// first. A report of Run never has it nil.
	Open    []OpenZone `json:"open"`
	Skipped string     `json:"skipped,omitempty"`
	Error   string     `json:"error,omitempty"`
	cause   error
}

// Cause is the error behind Error. It is not part of the printed report.
func (r SymbolReport) Cause() error { return r.cause }

// Report is the result of one pass.
type Report struct {
	Rule    string         `json:"rule"`
	AsOf    time.Time      `json:"as_of"`
	DryRun  bool           `json:"dry_run"`
	Symbols []SymbolReport `json:"symbols"`
}

// Failed reports whether any symbol failed. A locked symbol did not: the
// process that holds it answers for it.
func (r Report) Failed() bool {
	for _, s := range r.Symbols {
		if s.Error != "" {
			return true
		}
	}
	return false
}

type failure struct {
	class string
	err   error
}

func (f *failure) Error() string { return f.class + ": " + f.err.Error() }
func (f *failure) Unwrap() error { return f.err }

type pass struct {
	Runner
	asOf, seenAt time.Time
	asked        bool
}

// Run records, for each symbol, what the closed hours before now show: the new
// zones and the outcomes that became final. With dryRun it computes the same
// and writes nothing. A 429 or 418 ends the pass.
func (r Runner) Run(ctx context.Context, now time.Time, dryRun bool) Report {
	p := &pass{Runner: r, asOf: now.UTC().Truncate(time.Hour), seenAt: now.UTC().Truncate(time.Microsecond)}
	list := r.Symbols
	if list == nil {
		list = symbols
	}
	report := Report{Rule: Rule, AsOf: p.asOf, DryRun: dryRun, Symbols: []SymbolReport{}}
	limited := false
	for _, symbol := range list {
		if limited {
			report.Symbols = append(report.Symbols, SymbolReport{Symbol: symbol, Skipped: classRateLimit})
			continue
		}
		got, err := p.symbol(ctx, symbol, dryRun)
		var f *failure
		switch {
		case errors.Is(err, ErrLocked):
			got = SymbolReport{Symbol: symbol, Skipped: skipLocked}
		case errors.As(err, &f):
			got = SymbolReport{Symbol: symbol, Error: f.class, cause: f.err}
			limited = f.class == classRateLimit
		case err != nil:
			got = SymbolReport{Symbol: symbol, Error: classDatabase, cause: err}
		}
		report.Symbols = append(report.Symbols, got)
	}
	for i := range report.Symbols {
		if report.Symbols[i].Open == nil {
			report.Symbols[i].Open = []OpenZone{}
		}
	}
	return report
}

func (p *pass) symbol(ctx context.Context, symbol string, dryRun bool) (SymbolReport, error) {
	got := SymbolReport{Symbol: symbol}
	plan := func(ctx context.Context, state SymbolState) (Batch, error) {
		batch, open, err := p.plan(ctx, symbol, state)
		if err != nil {
			return Batch{}, err
		}
		got.Open = open
		got.NewCandidates = len(batch.Candidates)
		for _, o := range batch.Outcomes {
			switch o.State {
			case zonev1.Closed:
				got.NewOutcomes.Closed++
			case zonev1.Unfilled:
				got.NewOutcomes.Unfilled++
			case zonev1.GapMinutes:
				got.NewOutcomes.GapMinutes++
			}
		}
		got.Unresolved = len(state.Unresolved) + len(batch.Candidates) - len(batch.Outcomes)
		return batch, nil
	}
	if !dryRun {
		// Call first: plan fills got while RecordZones runs.
		err := p.Store.RecordZones(ctx, Rule, symbol, plan)
		return got, err
	}
	state, err := p.Store.ZoneState(ctx, Rule, symbol)
	if err != nil {
		return got, err
	}
	_, err = plan(ctx, state)
	return got, err
}

type tracked struct {
	zone      zonev1.Zone
	confirmed time.Time
}

// plan reads the bars one symbol needs and computes what to add and which zones
// stay unresolved.
func (p *pass) plan(ctx context.Context, symbol string, state SymbolState) (Batch, []OpenZone, error) {
	// Zones confirmed at or before start are stored already or predate the bound.
	start := Bound()
	if state.HoursThrough.After(start) {
		start = state.HoursThrough.UTC()
	}
	from := start.Add(-history).Truncate(time.Hour)
	for _, c := range state.Unresolved {
		if c.FormedOpen.Before(from) {
			from = c.FormedOpen.UTC()
		}
	}
	// The last closed hour is always read, so that its absence is seen.
	if last := p.asOf.Add(-time.Hour); last.Before(from) {
		from = last
	}
	hours, err := p.read(ctx, symbol, "1h", time.Hour, from, p.asOf)
	if err != nil {
		return Batch{}, nil, err
	}
	if len(hours) == 0 || hours[len(hours)-1].At != p.asOf.Unix()-hourSecond {
		return Batch{}, nil, &failure{classNoHour, errors.New("the last closed hour is missing")}
	}
	zones, err := zonev1.Detect(hours)
	if err != nil {
		return Batch{}, nil, &failure{classData, err}
	}

	batch := Batch{HoursThrough: p.asOf}
	var open []tracked
	for _, z := range zones {
		plan := z.Plan()
		confirmed := unix(plan.ConfirmedAt)
		if !confirmed.After(start) {
			continue
		}
		batch.Candidates = append(batch.Candidates, p.candidate(symbol, plan))
		open = append(open, tracked{z, confirmed})
	}
	for _, c := range state.Unresolved {
		// Another host's later clock can have stored a zone this run cannot
		// see yet; it stays unresolved.
		if c.ConfirmedAt.After(p.asOf) {
			continue
		}
		z, err := restore(c, hours)
		if err != nil {
			return Batch{}, nil, &failure{classData, err}
		}
		open = append(open, tracked{z, c.ConfirmedAt.UTC()})
	}
	if len(open) == 0 {
		return batch, nil, nil
	}

	// One range of minutes covers every unresolved zone.
	first, end := open[0].confirmed, open[0].confirmed
	for _, t := range open {
		if t.confirmed.Before(first) {
			first = t.confirmed
		}
		if t.confirmed.After(end) {
			end = t.confirmed
		}
	}
	if end = end.Add(life); end.After(p.asOf) {
		end = p.asOf
	}
	minutes, err := p.read(ctx, symbol, "1m", time.Minute, first, end)
	if err != nil {
		return Batch{}, nil, err
	}
	var unresolved []OpenZone
	for _, t := range open {
		outcome, current, final, err := resolve(t.zone, hours, minutes, p.asOf.Unix())
		if err != nil {
			return Batch{}, nil, &failure{classData, err}
		}
		if !final {
			unresolved = append(unresolved, openZone(p.candidate(symbol, t.zone.Plan()), current))
			continue
		}
		outcome.Rule, outcome.Symbol = Rule, symbol
		batch.Outcomes = append(batch.Outcomes, outcome)
	}
	slices.SortFunc(unresolved, func(a, b OpenZone) int { return a.FormedOpen.Compare(b.FormedOpen) })
	return batch, unresolved, nil
}

// read returns the closed bars of [from, until), a page of the reader at a time.
func (p *pass) read(ctx context.Context, symbol, tf string, step time.Duration, from, until time.Time) ([]zonev1.Bar, error) {
	var bars []zonev1.Bar
	for from.Before(until) {
		end := from.Add(binancepublic.MaxCount * step)
		if end.After(until) {
			end = until
		}
		if err := p.wait(ctx); err != nil {
			return nil, &failure{classCanceled, err}
		}
		page, err := p.Klines.ClosedRange(ctx, symbol, tf, from, end)
		switch {
		case errors.Is(err, binancepublic.ErrRateLimited):
			return nil, &failure{classRateLimit, err}
		case err != nil:
			return nil, &failure{classRead, err}
		}
		for _, k := range page {
			bar, err := toBar(k)
			if err != nil {
				return nil, &failure{classRead, err}
			}
			bars = append(bars, bar)
		}
		from = end
	}
	return bars, nil
}

// wait pauses before every request but the first.
func (p *pass) wait(ctx context.Context) error {
	if p.asked && p.Pause > 0 {
		select {
		case <-ctx.Done():
		case <-time.After(p.Pause):
		}
	}
	p.asked = true
	return ctx.Err()
}

func toBar(k binancepublic.Kline) (zonev1.Bar, error) {
	bar := zonev1.Bar{At: k.Open.Unix()}
	for _, f := range []struct {
		text string
		to   **big.Rat
	}{{k.O, &bar.Open}, {k.H, &bar.High}, {k.L, &bar.Low}, {k.C, &bar.Close}} {
		price, err := parsePrice(f.text)
		if err != nil {
			return zonev1.Bar{}, err
		}
		*f.to = price
	}
	return bar, nil
}

func parsePrice(s string) (*big.Rat, error) {
	price, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil, fmt.Errorf("%q is not a price", s)
	}
	return price, nil
}

func (p *pass) candidate(symbol string, plan zonev1.Plan) Candidate {
	confirmed := unix(plan.ConfirmedAt)
	return Candidate{
		Rule: Rule, Symbol: symbol, FormedOpen: unix(plan.FormedOpen), ConfirmedAt: confirmed,
		Top: exact(plan.Top), Mid: exact(plan.Mid), Bottom: exact(plan.Bottom), Stop: exact(plan.Stop),
		Average: exact(plan.Average), Risk: exact(plan.Risk), StopPercent: rounded(plan.StopPercent),
		FirstSeenAt: p.seenAt, Backfilled: p.seenAt.Sub(confirmed) > backfill,
	}
}

// openZone lists a zone with the prices its candidate is stored with.
func openZone(c Candidate, current standing) OpenZone {
	return OpenZone{
		FormedOpen: c.FormedOpen, ConfirmedAt: c.ConfirmedAt, ExpiresAt: c.ConfirmedAt.Add(life),
		Top: c.Top, Mid: c.Mid, Bottom: c.Bottom, Stop: c.Stop,
		Average: c.Average, Risk: c.Risk, StopPercent: c.StopPercent,
		T1: exact(current.touch.T1), Reward: rounded(current.touch.Reward),
		Eligible: current.touch.Eligible, Reason: current.touch.Reason,
		State: current.state, TouchOpen: touchTime(current.touch),
	}
}

// restore rebuilds a stored candidate's zone from its own prices and the hour
// that formed it.
func restore(c Candidate, hours []zonev1.Bar) (zonev1.Zone, error) {
	at := c.FormedOpen.Unix()
	formed := between(hours, at, at+hourSecond)
	if len(formed) != 1 {
		return zonev1.Zone{}, fmt.Errorf("the hour that formed the zone of %s is missing", c.FormedOpen.Format(time.RFC3339))
	}
	var prices [3]*big.Rat
	for i, text := range []string{c.Top, c.Bottom, c.Stop} {
		price, err := parsePrice(text)
		if err != nil {
			return zonev1.Zone{}, err
		}
		prices[i] = price
	}
	return zonev1.Restore(at, prices[0], prices[1], prices[2], formed[0].High)
}

// standing is where a zone without a final outcome stands at asOf.
type standing struct {
	touch zonev1.Touch
	state string // waiting, open or gap_minutes
}

// resolve returns the outcome as the first run that could see it records it: the
// first final answer over the closed hours after the confirmation. A late run
// therefore records what an hourly run would have. Missing minutes are final
// only when the zone's life has ended. Without a final answer it returns where
// the zone stands.
func resolve(z zonev1.Zone, hours, minutes []zonev1.Bar, asOf int64) (Outcome, standing, bool, error) {
	plan := z.Plan()
	end := plan.ConfirmedAt + zonev1.LifeSeconds
	limit := min(asOf, end)
	if limit <= plan.ConfirmedAt {
		// No hour of the zone's own has closed.
		touch, err := z.Values(nil)
		return Outcome{}, standing{touch, zonev1.Waiting}, false, err
	}
	ask := func(cut int64) (zonev1.Touch, zonev1.Outcome, bool, error) {
		touch, err := z.Values(between(hours, plan.ConfirmedAt, cut))
		if err != nil {
			return touch, zonev1.Outcome{}, false, err
		}
		result, err := z.Resolve(touch, between(minutes, plan.ConfirmedAt, cut), cut)
		final := result.State == zonev1.Closed || result.State == zonev1.Unfilled ||
			result.State == zonev1.GapMinutes && cut == end
		return touch, result, final, err
	}
	touch, result, final, err := ask(limit)
	if err != nil {
		return Outcome{}, standing{}, false, err
	}
	current := standing{touch, result.State}
	own := between(minutes, plan.ConfirmedAt, limit)
	reached := slices.IndexFunc(own, func(b zonev1.Bar) bool { return b.Low.Cmp(plan.Top) <= 0 })
	// The answer at the limit holds for every earlier hour when no minute
	// reached the zone, or the hours show the touch no later than the minutes:
	// the target is then the same at every hour that has a fill.
	if reached < 0 || touch.TouchOpen != nil && *touch.TouchOpen <= own[reached].At {
		if !final {
			return Outcome{}, current, false, nil
		}
		cut := end
		if result.State == zonev1.Closed {
			cut = hourAfter(result.Exits[len(result.Exits)-1].At)
		}
		return outcome(plan, touch, result, cut), standing{}, true, nil
	}
	// An hour is missing: the target moves from hour to hour, so ask each.
	for cut := hourAfter(own[reached].At); cut <= limit; cut += hourSecond {
		touch, result, final, err := ask(cut)
		if err != nil {
			return Outcome{}, standing{}, false, err
		}
		if final {
			return outcome(plan, touch, result, cut), standing{}, true, nil
		}
	}
	if result.State == zonev1.Open {
		// The minute replay saw a fill before the hourly touch. Freeze the
		// report at that hour without changing the replay or stored outcome.
		fillHour := hourAfter(result.Fills[0].At) - hourSecond
		beforeFill, err := z.Values(between(hours, plan.ConfirmedAt, fillHour))
		if err != nil {
			return Outcome{}, standing{}, false, err
		}
		beforeFill.TouchOpen = &fillHour
		current.touch = beforeFill
	}
	return Outcome{}, current, false, nil
}

// hourAfter is the close of the hour that holds at.
func hourAfter(at int64) int64 { return at - at%hourSecond + hourSecond }

func outcome(plan zonev1.Plan, touch zonev1.Touch, result zonev1.Outcome, asOf int64) Outcome {
	o := Outcome{
		FormedOpen: unix(plan.FormedOpen), State: result.State, Exit: result.Exit, TouchOpen: touchTime(touch),
		T1: exact(touch.T1), Reward: rounded(touch.Reward), Eligible: touch.Eligible, Reason: touch.Reason,
		Executions: executions(result.Fills, result.Exits), ResolvedAsOf: unix(asOf),
	}
	if result.GrossR != nil {
		o.GrossR, o.NetR = rounded(result.GrossR), rounded(result.NetR)
	}
	return o
}

// touchTime is the open of the hour that touched the zone, nil without one.
func touchTime(t zonev1.Touch) *time.Time {
	if t.TouchOpen == nil {
		return nil
	}
	at := unix(*t.TouchOpen)
	return &at
}

// executions merges fills and exits in time order. Within one minute the rule
// fills before it exits.
func executions(fills, exits []zonev1.Execution) []Execution {
	out := []Execution{}
	add := func(kind string, e zonev1.Execution) {
		out = append(out, Execution{Kind: kind, At: unix(e.At), Price: exact(e.Price), Weight: exact(e.Weight), Reason: e.Reason})
	}
	for len(fills) > 0 || len(exits) > 0 {
		if len(exits) == 0 || len(fills) > 0 && fills[0].At <= exits[0].At {
			add("fill", fills[0])
			fills = fills[1:]
			continue
		}
		add("exit", exits[0])
		exits = exits[1:]
	}
	return out
}

// between returns the bars that open in [from, until).
func between(bars []zonev1.Bar, from, until int64) []zonev1.Bar {
	i := sort.Search(len(bars), func(i int) bool { return bars[i].At >= from })
	j := sort.Search(len(bars), func(i int) bool { return bars[i].At >= until })
	return bars[i:j]
}

func unix(at int64) time.Time { return time.Unix(at, 0).UTC() }

// exact writes a price or weight in full. A value that does not end, which the
// rule does not produce for either, is rounded.
func exact(r *big.Rat) string {
	digits, ends := r.FloatPrec()
	if !ends {
		digits = roundedTo
	}
	return r.FloatString(digits)
}

func rounded(r *big.Rat) string { return r.FloatString(roundedTo) }
