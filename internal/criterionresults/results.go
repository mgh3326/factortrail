// Package criterionresults reads what happened under each version of a saved
// criterion: practice plans, journal entries and mock fills. The board's
// criterion page and the MCP tool criterion_results both read through here, so
// they give the same numbers. Nothing is stored.
package criterionresults

import (
	"context"
	"math/big"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// Periods is the closed list of period names, the journal dashboard's. An empty
// name means all.
var Periods = []string{"all", "month", "quarter"}

// PracticeEvents are the outcome events a practice plan is counted under.
var PracticeEvents = []string{"pending", "not_entered", "stopped", "tp1_then_stop", "tp1_then_tp2", "deadline_exit", "unknown"}

var kst = time.FixedZone("KST", 9*60*60)

// Store is the Factortrail-owned data a result is computed from.
type Store interface {
	ListCriterionVersions(context.Context, string) ([]predictions.CriterionVersion, error)
	ListOwnedTopDownPractice(context.Context, string) ([]predictions.TopDownPracticeRow, error)
	ListTradeJournalEntries(context.Context, string) ([]predictions.TradeJournalEntry, error)
}

// Reader computes results. A nil Klines leaves practice outcomes unknown and a
// nil Mock leaves mock fills unavailable.
type Reader struct {
	Store  Store
	Klines topdown.Klines
	Mock   MockSource
	Now    func() time.Time
}

// Query selects one owner's results of one criterion. Version 0 selects every
// version.
type Query struct {
	Owner, Key, Period string
	Version            int
}

// Results lists the selected versions, oldest first.
type Results struct {
	Key    string `json:"key"`
	Period string `json:"period"`
	// From is the start of the period in KST, null for all. Practice plans are
	// placed by when they were saved; journal entries and mock fills by when
	// they closed, or opened while still open.
	From        *time.Time `json:"from"`
	EvaluatedAt time.Time  `json:"evaluated_at"`
	Versions    []Version  `json:"versions"`
}

// Version is one saved version and what was recorded against it.
type Version struct {
	Version    int       `json:"version"`
	StrategyID string    `json:"strategy_id"`
	State      string    `json:"state"`
	CreatedAt  time.Time `json:"created_at"`
	// Changes are the fields that differ from the version before this one.
	Changes  []Change `json:"changes"`
	Practice Practice `json:"practice"`
	Journal  Journal  `json:"journal"`
	Mock     Mock     `json:"mock"`

	// Fields are the version's rules by field name, for side by side display.
	Fields map[string]string `json:"-"`
}

// Practice sums the top-down practice plans saved against a version. AverageR
// is the mean R after the round trip cost of the decided plans, those that
// filled and exited: the rule of chart_practice_topdown_list. UnknownR counts
// plans whose outcome cannot be read; they are in no average.
type Practice struct {
	Count    int            `json:"count"`
	Outcomes map[string]int `json:"outcomes"`
	Decided  int            `json:"decided"`
	AverageR *string        `json:"average_r"`
	UnknownR int            `json:"unknown_r"`
}

// Totals are the journal values of a set of entries. Results counts entries
// with a win, draw or loss; WinRate is the share of those that won. UnknownR
// counts entries without an R; they are not in AverageR.
type Totals struct {
	Count    int     `json:"count"`
	Results  int     `json:"results"`
	WinRate  *string `json:"win_rate"`
	AverageR *string `json:"average_r"`
	UnknownR int     `json:"unknown_r"`
}

// CurrencyTotals are one currency's journal values. PnL is null when no entry
// has one; UnknownPnL counts the entries left out of it.
type CurrencyTotals struct {
	Currency string `json:"currency"`
	Totals
	PnL        *string `json:"pnl"`
	UnknownPnL int     `json:"unknown_pnl"`
}

// Journal sums the journal entries saved against a version, by the journal's
// derived values.
type Journal struct {
	Totals
	Currencies []CurrencyTotals `json:"currencies"`
}

// Read computes the results. A version that is not saved is
// predictions.CriterionNotFound.
func (r Reader) Read(ctx context.Context, q Query) (Results, error) {
	now := time.Now
	if r.Now != nil {
		now = r.Now
	}
	at := now()
	if q.Period == "" {
		q.Period = "all"
	}
	if !slices.Contains(Periods, q.Period) || q.Key == "" || q.Version < 0 || q.Owner == "" {
		return Results{}, predictions.CriterionInvalidArgument
	}
	out := Results{Key: q.Key, Period: q.Period, From: periodStart(q.Period, at), EvaluatedAt: at.UTC(), Versions: []Version{}}
	saved, err := r.Store.ListCriterionVersions(ctx, q.Key)
	if err != nil {
		return Results{}, err
	}
	var previous map[string]string
	for _, v := range saved {
		fields, err := ruleFields(v.CriterionDraft)
		if err != nil {
			return Results{}, err
		}
		if q.Version == 0 || q.Version == v.Version {
			version := Version{Version: v.Version, StrategyID: v.StrategyID, State: v.State, CreatedAt: v.CreatedAt.UTC(),
				Changes: []Change{}, Fields: fields}
			if previous != nil {
				version.Changes = changes(previous, fields)
			}
			out.Versions = append(out.Versions, version)
		}
		previous = fields
	}
	if len(out.Versions) == 0 {
		return Results{}, predictions.CriterionNotFound
	}
	practice, err := r.Store.ListOwnedTopDownPractice(ctx, q.Owner)
	if err != nil {
		return Results{}, err
	}
	entries, err := r.Store.ListTradeJournalEntries(ctx, q.Owner)
	if err != nil {
		return Results{}, err
	}
	in := func(t time.Time) bool { return out.From == nil || !t.Before(*out.From) }
	for i := range out.Versions {
		v := &out.Versions[i]
		ref := predictions.CriterionRef{Key: q.Key, Version: v.Version}
		v.Practice = r.practice(ctx, practice, ref, in, at)
		v.Journal = journal(entries, ref, in)
	}
	mockCtx, cancelMock := context.WithTimeout(ctx, mockReadBudget)
	defer cancelMock()
	mock := mockReader{source: r.Mock}
	for i := range out.Versions {
		v := &out.Versions[i]
		v.Mock = mock.read(mockCtx, v.StrategyID, out.From)
	}
	return out, ctx.Err()
}

func periodStart(period string, now time.Time) *time.Time {
	local := now.In(kst)
	start := time.Date(local.Year(), local.Month(), 1, 0, 0, 0, 0, kst)
	switch period {
	case "month":
	case "quarter":
		start = start.AddDate(0, -2, 0)
	default:
		return nil
	}
	return &start
}

func (r Reader) practice(ctx context.Context, rows []predictions.TopDownPracticeRow, ref predictions.CriterionRef, in func(time.Time) bool, now time.Time) Practice {
	out := Practice{Outcomes: map[string]int{}}
	for _, event := range PracticeEvents {
		out.Outcomes[event] = 0
	}
	var sum big.Rat
	for _, row := range rows {
		if row.Criterion != ref || !in(row.SavedAt) {
			continue
		}
		e := topdown.Evaluate(ctx, r.Klines, row, now)
		out.Count++
		out.Outcomes[e.Event]++
		if e.Event == "unknown" {
			out.UnknownR++
		}
		if e.NetR != nil {
			out.Decided++
			sum.Add(&sum, e.NetR)
		}
	}
	out.AverageR = average(&sum, out.Decided, 2)
	return out
}

// tally accumulates journal entries into Totals.
type tally struct {
	count, results, wins, known int
	sumR                        big.Rat
}

func (t *tally) add(d predictions.TradeJournalDerived) {
	t.count++
	if d.R != nil {
		t.known++
		t.sumR.Add(&t.sumR, d.R)
	}
	if result := d.Outcome(); result != "" {
		t.results++
		if result == "win" {
			t.wins++
		}
	}
}

func (t *tally) totals() Totals {
	return Totals{Count: t.count, Results: t.results, UnknownR: t.count - t.known,
		WinRate: average(big.NewRat(int64(t.wins), 1), t.results, 4), AverageR: average(&t.sumR, t.known, 2)}
}

// average is sum/count to places decimals, or nil when there is nothing to
// average: an unknown value is never written as zero.
func average(sum *big.Rat, count, places int) *string {
	if count == 0 {
		return nil
	}
	s := new(big.Rat).Quo(sum, big.NewRat(int64(count), 1)).FloatString(places)
	return &s
}

func journal(entries []predictions.TradeJournalEntry, ref predictions.CriterionRef, in func(time.Time) bool) Journal {
	type currency struct {
		tally
		pnl     big.Rat
		unknown int
	}
	var total tally
	byCurrency := map[string]*currency{}
	for _, entry := range entries {
		at := entry.OpenedAt
		if entry.ClosedAt != nil {
			at = *entry.ClosedAt
		}
		if entry.Criterion != ref || !in(at) {
			continue
		}
		d := predictions.DeriveTradeJournal(entry)
		total.add(d)
		c := byCurrency[entry.Currency]
		if c == nil {
			c = &currency{}
			byCurrency[entry.Currency] = c
		}
		c.add(d)
		if d.PnL == nil {
			c.unknown++
		} else {
			c.pnl.Add(&c.pnl, d.PnL)
		}
	}
	out := Journal{Totals: total.totals(), Currencies: []CurrencyTotals{}}
	for name, c := range byCurrency {
		row := CurrencyTotals{Currency: name, Totals: c.totals(), UnknownPnL: c.unknown}
		if c.unknown < c.count {
			pnl := topdown.ExactDecimal(&c.pnl)
			row.PnL = &pnl
		}
		out.Currencies = append(out.Currencies, row)
	}
	slices.SortFunc(out.Currencies, func(a, b CurrencyTotals) int { return compare(a.Currency, b.Currency) })
	return out
}
