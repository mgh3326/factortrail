package predictions

import (
	"encoding/json"
	"math/big"
	"strings"
	"time"
)

// Closed vocabularies of a trade plan. The same values are CHECK constraints
// in the schema.
const (
	AuthorOperator = "operator"
	AuthorClaude   = "claude"
	AuthorAnalyst  = "analyst"
	AuthorRule     = "rule"

	SideLong  = "long"
	SideShort = "short"

	// RuleTouch fills at the first bar that trades into the zone.
	RuleTouch = "touch"
	// RuleCloseBack waits for a bar that has touched the zone, or a later one,
	// to close back on the favourable side of the zone edge.
	RuleCloseBack = "close_back"

	PartialNone = "none"
	PartialHalf = "half_at_t1_then_stop_to_entry"

	RecordLive  = "live"
	RecordRetro = "retro"
)

// Limits of a plan.
const (
	MaxSourceRef = 500
	MaxTargets   = 3
	// MaxLadderLevels bounds the entry levels of a ladder.
	MaxLadderLevels = 5
	// MaxPlanContext bounds the stored context snapshot.
	MaxPlanContext = 64 << 10
	// MaxPlanBars bounds the bars one plan reads: its window from published_at
	// to expires_at is at most this many bars of its timeframe.
	MaxPlanBars = 2000
	// LiveWindow is how long after published_at a plan can still be recorded as live.
	LiveWindow = 5 * time.Minute
)

// LadderLevel is one limit level of an entry ladder: the price and the share of
// the position it takes. Both are exact decimal strings.
type LadderLevel struct {
	Price  string `json:"price"`
	Weight string `json:"weight"`
}

// TradePlan is what a caller writes. There is no created_at and no
// record_mode: the database stamps both. Prices are exact decimal strings.
type TradePlan struct {
	AuthorKind  string
	Author      string
	Symbol      string
	TF          string
	Side        string
	PublishedAt time.Time
	SourceRef   string
	EntryLow    string
	EntryHigh   string
	EntryRule   string
	Stop        string
	Targets     []string
	Partial     string
	ExpiresAt   time.Time
	Rationale   string
	// Ladder splits the entry into limit levels (hk 8863); empty is the single
	// zone. Only with entry_rule touch.
	Ladder []LadderLevel
	// Context is the server-computed snapshot of what was known at
	// PublishedAt (internal/plancontext). InsertPlan requires it.
	Context json.RawMessage
}

// PlanRow is a stored plan. Decimals are the stored text.
type PlanRow struct {
	ID          int64     `json:"id"`
	CreatedAt   time.Time `json:"created_at"`
	AuthorKind  string    `json:"author_kind"`
	Author      string    `json:"author"`
	Symbol      string    `json:"symbol"`
	TF          string    `json:"tf"`
	Side        string    `json:"side"`
	PublishedAt time.Time `json:"published_at"`
	SourceRef   *string   `json:"source_ref"`
	EntryLow    string    `json:"entry_low"`
	EntryHigh   string    `json:"entry_high"`
	EntryRule   string    `json:"entry_rule"`
	Stop        string    `json:"stop"`
	Targets     []string  `json:"targets"`
	Partial     string    `json:"partial"`
	ExpiresAt   time.Time `json:"expires_at"`
	Rationale   *string   `json:"rationale"`
	// Ladder is the entry ladder; absent for a plan without one.
	Ladder []LadderLevel `json:"ladder,omitempty"`
	// Context is the snapshot stored with the plan.
	Context json.RawMessage `json:"context"`
	// RecordMode is live when created_at is at most five minutes after
	// published_at, otherwise retro. The database computes it.
	RecordMode string `json:"record_mode"`
}

// PlanFilter selects rows for ListPlans. Empty fields do not filter. From is
// inclusive and To exclusive, both on created_at.
type PlanFilter struct {
	Symbol     string
	AuthorKind string
	Author     string
	RecordMode string
	From       *time.Time
	To         *time.Time
	Limit      int
}

func validDecimal(s string) (*big.Rat, bool) {
	r, ok := new(big.Rat).SetString(s)
	if !decimalRE.MatchString(s) || !ok || len(s) > 40 {
		return nil, false
	}
	return r, true
}

// FirstBarOpen is the open of the first bar of a timeframe step that opens at
// or after t, on the UTC grid every bar is aligned to.
func FirstBarOpen(t time.Time, step time.Duration) time.Time {
	sec := int64(step / time.Second)
	first := time.Unix(t.Unix()-((t.Unix()%sec)+sec)%sec, 0).UTC()
	if first.Before(t) {
		first = first.Add(step)
	}
	return first
}

// Validate checks plan fields. The recording caller also counts stock
// sessions before insertion, using the same calendar as replay.
func (p TradePlan) Validate() error {
	switch p.AuthorKind {
	case AuthorOperator, AuthorClaude, AuthorAnalyst, AuthorRule:
	default:
		return invalid("author_kind must be operator, claude, analyst or rule")
	}
	if strings.TrimSpace(p.Author) == "" || len(p.Author) > MaxAuthor {
		return invalid("author is required, at most %d bytes", MaxAuthor)
	}
	if !symbolRE.MatchString(p.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	step, ok := Timeframes[p.TF]
	if !ok {
		return invalid("tf must be 15m, 1h, 4h or 1d")
	}
	if p.Side != SideLong && p.Side != SideShort {
		return invalid("side must be long or short")
	}
	if p.EntryRule != RuleTouch && p.EntryRule != RuleCloseBack {
		return invalid("entry_rule must be touch or close_back")
	}
	if p.Partial != PartialNone && p.Partial != PartialHalf {
		return invalid("partial must be none or half_at_t1_then_stop_to_entry")
	}
	if p.PublishedAt.IsZero() || p.ExpiresAt.IsZero() {
		return invalid("published_at and expires_at are required")
	}
	if !p.ExpiresAt.After(p.PublishedAt) {
		return invalid("expires_at must be after published_at")
	}
	// The recording tool counts whole stock sessions with the market calendar.
	if IsQuizStock(p.Symbol) {
		if p.TF != "1d" {
			return invalid("stock plans require tf 1d")
		}
	} else {
		if p.ExpiresAt.Sub(p.PublishedAt) > MaxPlanBars*step {
			return invalid("a plan spans at most %d bars of its tf", MaxPlanBars)
		}
		if FirstBarOpen(p.PublishedAt, step).Add(step).After(p.ExpiresAt) {
			return invalid("expires_at must leave room for a whole bar of tf after published_at")
		}
	}
	if len(p.SourceRef) > MaxSourceRef {
		return invalid("source_ref is at most %d bytes", MaxSourceRef)
	}
	if len(p.Rationale) > MaxRationale {
		return invalid("rationale is at most %d bytes", MaxRationale)
	}
	low, ok1 := validDecimal(p.EntryLow)
	high, ok2 := validDecimal(p.EntryHigh)
	stop, ok3 := validDecimal(p.Stop)
	if !ok1 || !ok2 || !ok3 || low.Sign() <= 0 || stop.Sign() <= 0 {
		return invalid("entry_low, entry_high and stop must be positive decimal strings")
	}
	if low.Cmp(high) > 0 {
		return invalid("entry_low must not be above entry_high")
	}
	if len(p.Targets) < 1 || len(p.Targets) > MaxTargets {
		return invalid("targets holds 1 to %d prices", MaxTargets)
	}
	prev := high // a long's first target is above the zone, a short's below it
	if p.Side == SideShort {
		prev = low
	}
	if p.Side == SideLong && stop.Cmp(low) >= 0 {
		return invalid("a long's stop must be below entry_low")
	}
	if p.Side == SideShort && stop.Cmp(high) <= 0 {
		return invalid("a short's stop must be above entry_high")
	}
	for i, t := range p.Targets {
		price, ok := validDecimal(t)
		if !ok || price.Sign() <= 0 {
			return invalid("targets must be positive decimal strings")
		}
		if p.Side == SideLong && price.Cmp(prev) <= 0 {
			return invalid("a long's targets rise, the first above entry_high (target %d)", i+1)
		}
		if p.Side == SideShort && price.Cmp(prev) >= 0 {
			return invalid("a short's targets fall, the first below entry_low (target %d)", i+1)
		}
		prev = price
	}
	return p.validateLadder(low, high)
}

// validateLadder checks the optional entry ladder: one to MaxLadderLevels
// distinct prices inside or at the zone, positive weights that sum to exactly
// one, and only with the touch rule (a ladder is limit orders).
func (p TradePlan) validateLadder(low, high *big.Rat) error {
	if len(p.Ladder) == 0 {
		return nil
	}
	if p.EntryRule != RuleTouch {
		return invalid("a ladder needs entry_rule touch")
	}
	if len(p.Ladder) > MaxLadderLevels {
		return invalid("ladder holds 1 to %d levels", MaxLadderLevels)
	}
	sum := new(big.Rat)
	seen := map[string]bool{}
	for i, l := range p.Ladder {
		price, ok1 := validDecimal(l.Price)
		weight, ok2 := validDecimal(l.Weight)
		if !ok1 || !ok2 || price.Sign() <= 0 || weight.Sign() <= 0 {
			return invalid("ladder level %d needs a positive decimal price and weight", i+1)
		}
		if price.Cmp(low) < 0 || price.Cmp(high) > 0 {
			return invalid("ladder level %d price must be inside or at the entry zone", i+1)
		}
		if seen[price.RatString()] {
			return invalid("ladder prices must differ (level %d)", i+1)
		}
		seen[price.RatString()] = true
		sum.Add(sum, weight)
	}
	if sum.Cmp(big.NewRat(1, 1)) != 0 {
		return invalid("ladder weights must sum to 1")
	}
	return nil
}

// Validate checks a list filter.
func (f PlanFilter) Validate() error {
	switch f.AuthorKind {
	case "", AuthorOperator, AuthorClaude, AuthorAnalyst, AuthorRule:
	default:
		return invalid("author_kind must be operator, claude, analyst or rule")
	}
	if f.RecordMode != "" && f.RecordMode != RecordLive && f.RecordMode != RecordRetro {
		return invalid("record_mode must be live or retro")
	}
	if f.Symbol != "" && !symbolRE.MatchString(f.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	if f.Limit < 0 || f.Limit > MaxListLimit {
		return invalid("limit is 1 to %d", MaxListLimit)
	}
	if f.From != nil && f.To != nil && !f.From.Before(*f.To) {
		return invalid("from must be before to")
	}
	return nil
}
