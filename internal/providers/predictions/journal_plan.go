package predictions

import (
	"errors"
	"math/big"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const TradeJournalOneChangeMax = 200

var ErrTradeJournalPlanLocked = errors.New("trade journal plan locked")
var ErrTradeJournalFillUnconfirmed = errors.New("trade journal entry price must be confirmed before recording a result")

var TradeJournalRuleKeys = []string{
	"plan_before_entry", "stop_at_rule_spot", "r_at_least_1_5", "size_within_budget",
	"no_unplanned_add", "no_chase", "stop_not_delayed",
}

var TradeJournalRuleStates = []string{"kept", "broken", "not_applicable"}

type TradeJournalPlanSizing struct {
	EntryLevels []TradeJournalTPLevel `json:"entry_levels,omitempty"`
	RiskPct     string                `json:"risk_pct,omitempty"`
	PlannedR    string                `json:"planned_r,omitempty"`
}

type TradeJournalPlan struct {
	TradeJournalPlanSizing
	RecordedAt  time.Time             `json:"recorded_at"`
	SetupTags   []string              `json:"setup_tags"`
	Side        string                `json:"side"`
	EntryPrice  string                `json:"entry_price,omitempty"`
	InitialStop string                `json:"initial_stop"`
	Targets     []string              `json:"targets"`
	TPLevels    []TradeJournalTPLevel `json:"tp_levels"`
	Quantity    string                `json:"quantity,omitempty"`
}

type TradeJournalRuleCheck struct {
	State string `json:"state"`
	Note  string `json:"note,omitempty"`
}

type TradeJournalOperatorReview struct {
	Checklist map[string]TradeJournalRuleCheck `json:"checklist"`
	OneChange string                           `json:"one_change"`
}

func (r *TradeJournalOperatorReview) validate() error {
	if r == nil {
		return nil
	}
	if (r.OneChange != "" && !journalCycleLine(r.OneChange, TradeJournalOneChangeMax)) ||
		strings.ContainsAny(r.OneChange, "\u0085\u2028\u2029") {
		return invalid("one_change must be one line of at most %d characters", TradeJournalOneChangeMax)
	}
	for key, check := range r.Checklist {
		if !slices.Contains(TradeJournalRuleKeys, key) || !slices.Contains(TradeJournalRuleStates, check.State) ||
			utf8.RuneCountInString(check.Note) > TradeJournalTextMax || strings.ContainsRune(check.Note, 0) {
			return invalid("invalid operator rule check")
		}
	}
	return nil
}

// PlanCutoff is the earliest recorded start or current scheduled opening.
func (e TradeJournalEntry) PlanCutoff() time.Time {
	if e.PlanLockedAt != nil && e.PlanLockedAt.Before(e.OpenedAt) {
		return *e.PlanLockedAt
	}
	return e.OpenedAt
}

func (e TradeJournalEntry) PlanRecordedLate() bool {
	return e.Plan != nil && !e.Plan.RecordedAt.Before(e.PlanCutoff())
}

func newTradeJournalPlan(e TradeJournalEntry, now time.Time) (*TradeJournalPlan, error) {
	p := &TradeJournalPlan{
		TradeJournalPlanSizing: *e.PlanUpdate, RecordedAt: now, Side: e.Side, EntryPrice: e.EntryPrice,
		InitialStop: e.InitialStop, Quantity: e.Quantity, SetupTags: e.SetupTags, Targets: e.Targets, TPLevels: e.TPLevels,
	}
	stop, ok := tradeJournalUnsigned(p.InitialStop)
	if !ok || stop.Sign() <= 0 {
		return nil, invalid("a plan requires an initial stop")
	}
	if len(p.EntryLevels) > TradeJournalTPLevelsMax {
		return nil, invalid("too many planned entry levels")
	}
	if len(p.EntryLevels) > 0 {
		weights := new(big.Rat)
		for _, level := range p.EntryLevels {
			price, priceOK := tradeJournalUnsigned(level.Price)
			weight, weightOK := tradeJournalUnsigned(level.Weight)
			if !priceOK || price.Sign() <= 0 || !weightOK || weight.Sign() <= 0 ||
				(p.Side == "long" && price.Cmp(stop) <= 0) || (p.Side == "short" && price.Cmp(stop) >= 0) {
				return nil, invalid("invalid planned entry price or weight")
			}
			weights.Add(weights, weight)
		}
		if weights.Cmp(big.NewRat(1, 1)) != 0 {
			return nil, invalid("planned entry weights must sum to 1")
		}
		p.EntryPrice = ""
	}
	if p.RiskPct != "" {
		pct, ok := tradeJournalUnsigned(p.RiskPct)
		if !ok || pct.Sign() <= 0 || pct.Cmp(big.NewRat(100, 1)) > 0 {
			return nil, invalid("planned risk percent must be greater than 0 and at most 100")
		}
		p.Quantity = ""
	}
	if p.Quantity == "" && p.RiskPct == "" {
		return nil, invalid("a plan requires quantity or risk percent")
	}
	if p.PlannedR != "" {
		r, ok := tradeJournalUnsigned(p.PlannedR)
		if !ok || r.Sign() <= 0 {
			return nil, invalid("planned R must be positive")
		}
	}
	return p, nil
}

// applyJournalPlan runs while the current version is locked. A first plan can
// be recorded after entry, but its server timestamp exposes that fact.
func applyJournalPlan(entry *TradeJournalEntry, current TradeJournalEntry, now time.Time) error {
	entry.Plan, entry.PlanLockedAt = current.Plan, current.PlanLockedAt
	if entry.OperatorReview == nil {
		entry.OperatorReview = current.OperatorReview
	}
	previous := current.PlanCutoff()
	cutoff := entry.PlanCutoff()
	if !previous.IsZero() && !now.Before(previous) && previous.Before(cutoff) {
		cutoff = previous
	}
	if entry.MarkStarted && now.Before(cutoff) {
		cutoff = now
	}
	// Persist the cutoff once it could otherwise be lost by editing opened_at.
	if cutoff.Before(entry.OpenedAt) {
		entry.PlanLockedAt = &cutoff
	}
	if entry.PlanUpdate == nil {
		return nil
	}
	if entry.Plan != nil && !now.Before(cutoff) {
		return ErrTradeJournalPlanLocked
	}
	var err error
	entry.Plan, err = newTradeJournalPlan(*entry, now)
	return err
}

// applyJournalFill tracks prices entered for pre-entry manual plans until
// the operator explicitly confirms the fill. The database price stays numeric
// for previous images and the pending state is versioned with the plan.
func applyJournalFill(entry *TradeJournalEntry, current TradeJournalEntry, now time.Time) error {
	entry.EntryPriceProvisional = current.EntryPriceProvisional
	if entry.Source == "manual" && current.Plan == nil && entry.Plan != nil &&
		(current.OpenedAt.IsZero() || (now.Before(current.PlanCutoff()) && now.Before(entry.OpenedAt))) {
		entry.EntryPriceProvisional = true
	}
	if entry.ConfirmEntryPrice {
		entry.EntryPriceProvisional = false
	}
	if entry.EntryPriceProvisional && (entry.ClosedAt != nil || entry.ExitPrice != "" || entry.PnL != "" || entry.ReviewState == "reviewed") {
		return ErrTradeJournalFillUnconfirmed
	}
	return nil
}

// ReferenceEntryPrice returns the exact planned price or weighted average.
func (p TradeJournalPlan) ReferenceEntryPrice() *big.Rat {
	if len(p.EntryLevels) == 0 {
		price, _ := tradeJournalUnsigned(p.EntryPrice)
		return price
	}
	sum := new(big.Rat)
	for _, level := range p.EntryLevels {
		price, priceOK := tradeJournalUnsigned(level.Price)
		weight, weightOK := tradeJournalUnsigned(level.Weight)
		if !priceOK || !weightOK {
			return nil
		}
		sum.Add(sum, new(big.Rat).Mul(price, weight))
	}
	return sum
}

type tradeJournalMetadata struct {
	EntryPriceProvisional bool                        `json:"entry_price_provisional,omitempty"`
	Plan                  *TradeJournalPlan           `json:"plan,omitempty"`
	PlanLockedAt          *time.Time                  `json:"plan_locked_at,omitempty"`
	OperatorReview        *TradeJournalOperatorReview `json:"operator_review,omitempty"`
}
