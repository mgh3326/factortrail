// Package zonerecord keeps what the zone rule finds on new bars: every zone
// once, and the final outcome of each zone once. What a run stores does not
// depend on when it runs: only FirstSeenAt and Backfilled do.
package zonerecord

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/mgh3326/factortrail/internal/zonev1"
)

// Rule names the records. A changed rule gets a new name in zonev1.
const Rule = zonev1.Version

// symbols are the spot pairs the rule runs on.
var symbols = []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT", "BNBUSDT", "DOGEUSDT"}

// Symbols returns the spot pairs a run looks at.
func Symbols() []string { return slices.Clone(symbols) }

// bound is where the forward record starts: only zones confirmed after it
// exist. Nothing configures it.
var bound = time.Date(2026, 12, 23, 5, 3, 0, 0, time.UTC)

// Bound returns the start of the forward record.
func Bound() time.Time { return bound }

// Candidate is one zone as the run that found it stored it. Prices are exact
// decimals; StopPercent is rounded to 12 decimal places.
type Candidate struct {
	Rule        string
	Symbol      string
	FormedOpen  time.Time
	ConfirmedAt time.Time
	Top         string
	Mid         string
	Bottom      string
	Stop        string
	Average     string
	Risk        string
	StopPercent string
	FirstSeenAt time.Time
	// Backfilled marks a zone first seen more than two hours after its
	// confirmation.
	Backfilled bool
}

// Execution is one fill or exit. Weight is a share of the whole planned position.
type Execution struct {
	Kind   string    `json:"kind"` // fill or exit
	At     time.Time `json:"at"`
	Price  string    `json:"price"`
	Weight string    `json:"weight"`
	Reason string    `json:"reason"`
}

// Outcome is the final result of one candidate: closed, unfilled or
// gap_minutes. TouchOpen, T1, Reward, Eligible and Reason are those of the
// first touch; an untouched zone keeps its last provisional values.
type Outcome struct {
	Rule       string
	Symbol     string
	FormedOpen time.Time
	State      string
	Exit       string // set when closed
	TouchOpen  *time.Time
	T1         string
	Reward     string // 12 decimal places
	Eligible   bool
	Reason     string
	GrossR     string // 12 decimal places, empty for gap_minutes
	NetR       string // 12 decimal places, empty for gap_minutes
	Executions []Execution
	// ResolvedAsOf is the first closed hour that made the outcome final.
	ResolvedAsOf time.Time
	RecordedAt   time.Time // stamped by the store
}

// Record is a stored candidate with its outcome, when it has one.
type Record struct {
	Candidate
	Outcome *Outcome
}

// Cursor is the last record of a page. Pages run newest formation first, and
// by symbol within one hour.
type Cursor struct {
	FormedOpen time.Time
	Symbol     string
}

// SymbolState is what a run needs to know about one symbol.
type SymbolState struct {
	// HoursThrough is that of the latest scan, zero before the first.
	HoursThrough time.Time
	// Unresolved are the stored candidates without an outcome.
	Unresolved []Candidate
}

// Batch is what one run adds for one symbol.
type Batch struct {
	Candidates []Candidate
	Outcomes   []Outcome
	// HoursThrough is the close of the last hour the run looked at.
	HoursThrough time.Time
}

// ErrLocked reports that another process is recording that rule and symbol.
var ErrLocked = errors.New("another process is recording this symbol")

// Store keeps the records.
type Store interface {
	// ZoneState reads the state and writes nothing.
	ZoneState(ctx context.Context, rule, symbol string) (SymbolState, error)
	// RecordZones locks the rule and symbol, reads the state, calls plan and
	// writes its batch with the scan row, all in one transaction. An error of
	// plan is returned and nothing is written. ErrLocked: the lock is taken.
	// plan's context carries a deadline for its exchange reads.
	RecordZones(ctx context.Context, rule, symbol string, plan func(context.Context, SymbolState) (Batch, error)) error
}
