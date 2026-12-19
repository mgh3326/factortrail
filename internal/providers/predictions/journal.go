package predictions

import (
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/riskreward"
)

// Closed vocabularies of a trade journal entry. Values are identifiers stored
// in the database; the board maps them to Korean labels.
var (
	TradeJournalSources      = []string{"manual", "live", "practice"}
	TradeJournalMarkets      = []string{"upbit", "binance", "kr", "us"}
	TradeJournalSides        = []string{"long", "short"}
	TradeJournalEmotions     = []string{"calm", "confident", "impatient", "anxious"}
	TradeJournalStyles       = []string{"scalp", "swing", "position"}
	TradeJournalReviewStates = []string{"draft", "written", "reviewed"}
	TradeJournalResults      = []string{"win", "draw", "loss"}
)

const (
	TradeJournalOwnerMax     = 320
	TradeJournalSourceRefMax = 200
	TradeJournalSymbolMax    = 64
	TradeJournalTextMax      = 2000
	TradeJournalCurrencyMax  = 16
	TradeJournalTargetsMax   = 3
	TradeJournalTPLevelsMax  = 5
	TradeJournalTagsMax      = 10
	TradeJournalTagLimit     = 30
	TradeJournalTagMaxLength = 20
	TradeJournalDrawBandNum  = 1
	TradeJournalDrawBandDen  = 20 // |R| below 0.05 is a draw
)

// ErrTradeJournalNotFound reports a missing entry, a tombstone, an entry of
// another owner, or a missing or retired owner tag.
var ErrTradeJournalNotFound = errors.New("trade journal not found")

// ErrTradeJournalConflict reports an edit based on an older entry version;
// the caller must reload the current version before saving again.
var ErrTradeJournalConflict = errors.New("trade journal version conflict")

// ErrTradeJournalDuplicate reports a new entry for an upstream item that
// already has a non-deleted entry.
var ErrTradeJournalDuplicate = errors.New("trade journal entry already exists for this item")

const (
	tradeJournalMaxIntegerDigits  = 131072
	tradeJournalMaxFractionDigits = 16383
)

var (
	tradeJournalUnsignedRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
	tradeJournalSignedRE   = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)
)

// tradeJournalDigitsInRange rejects decimals PostgreSQL numeric cannot store
// before SetString allocates a large number.
func tradeJournalDigitsInRange(s string) bool {
	if len(s) > tradeJournalMaxIntegerDigits+tradeJournalMaxFractionDigits+2 {
		return false
	}
	if dot := strings.IndexByte(s, '.'); dot >= 0 {
		return dot <= tradeJournalMaxIntegerDigits && len(s)-dot-1 <= tradeJournalMaxFractionDigits
	}
	return len(s) <= tradeJournalMaxIntegerDigits
}

// TradeJournalTPLevel is one take-profit level: an exact decimal price and
// weight. Weights of a non-empty list sum to exactly one.
type TradeJournalTPLevel struct {
	Price  string `json:"price"`
	Weight string `json:"weight"`
}

// TradeJournalEntry is one version snapshot of an entry. Version metadata
// (Version, ReviewedAt, SavedAt, Deleted) is written by the store; EntryID is
// zero when SaveTradeJournalEntry creates a new entry.
type TradeJournalEntry struct {
	Regime      string
	CostUnknown bool
	EntryID     int64
	Version     int
	OwnerEmail  string
	Source      string
	SourceRef   string
	Market      string
	Symbol      string
	Side        string
	OpenedAt    time.Time
	ClosedAt    *time.Time
	EntryPrice  string
	ExitPrice   string
	InitialStop string
	Targets     []string
	TPLevels    []TradeJournalTPLevel
	Quantity    string
	Fee         string
	PnL         string
	Currency    string
	Emotion     string
	Style       string
	SetupTags   []string
	EntryReason string
	ExitReason  string
	Lesson      string
	ReviewState string
	ReviewedAt  *time.Time
	SavedAt     time.Time
	Deleted     bool
	// Criterion is the criterion version the trade followed, if recorded.
	Criterion      CriterionRef
	Plan           *TradeJournalPlan
	PlanLockedAt   *time.Time
	OperatorReview *TradeJournalOperatorReview
	// PlanUpdate and MarkStarted are save commands, never returned by reads.
	PlanUpdate  *TradeJournalPlanSizing
	MarkStarted bool
}

// TradeJournalTag is one owner-defined setup tag. A retired tag keeps its row
// and is hidden from new choices.
type TradeJournalTag struct {
	ID         int64
	OwnerEmail string
	Label      string
	SavedAt    time.Time
	RetiredAt  *time.Time
}

// TradeJournalDerived is computed from the stored prices and quantities; none
// of it is stored in the journal tables.
type TradeJournalDerived struct {
	// R is the realized multiple from the initial stop, nil while exit_price
	// is missing and not a valid exit.
	R *big.Rat
	// NetR is PnL after costs divided by the initial monetary risk.
	NetR *big.Rat
	// Result is win, draw, loss, or empty when R is unavailable.
	Result string
	// PnL is the supplied pnl, or the price/quantity/fee calculation when pnl
	// is empty. It is nil while exit_price is missing.
	PnL *big.Rat
	// ReturnPct is the percentage return against entry_price*quantity, for
	// example 19.5 means +19.5%. It is nil when PnL is unavailable.
	ReturnPct *big.Rat
}

// Outcome is the win, draw or loss a summary counts: Result, or the sign of PnL
// when R is unavailable. Empty when neither is known.
func (d TradeJournalDerived) Outcome() string {
	if d.Result == "" && d.PnL != nil {
		return [...]string{"loss", "draw", "win"}[d.PnL.Sign()+1]
	}
	return d.Result
}

func tradeJournalUnsigned(s string) (*big.Rat, bool) {
	if !tradeJournalDigitsInRange(s) || !tradeJournalUnsignedRE.MatchString(s) {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok
}

func tradeJournalSigned(s string) (*big.Rat, bool) {
	digits := strings.TrimPrefix(s, "-")
	if !tradeJournalDigitsInRange(digits) || !tradeJournalSignedRE.MatchString(s) {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok
}

func validateTradeJournalOwner(owner string) error {
	if strings.TrimSpace(owner) == "" || utf8.RuneCountInString(owner) > TradeJournalOwnerMax || strings.ContainsRune(owner, 0) {
		return invalid("owner_email is required and at most %d characters", TradeJournalOwnerMax)
	}
	return nil
}

// TradeJournalRef names one upstream item a journal entry or a skip is about:
// Source is live or practice and Ref is the upstream's stable id.
type TradeJournalRef struct {
	Source, Ref string
}

// Validate checks that a ref can be stored with a skip.
func (r TradeJournalRef) Validate() error {
	if r.Source != "live" && r.Source != "practice" {
		return invalid("source must be live or practice")
	}
	if r.Ref == "" || !utf8.ValidString(r.Ref) || utf8.RuneCountInString(r.Ref) > TradeJournalSourceRefMax || strings.ContainsRune(r.Ref, 0) {
		return invalid("source_ref is 1 to %d characters", TradeJournalSourceRefMax)
	}
	return nil
}

// TradeJournalSkip is an item that is skipped now, with when it was skipped.
type TradeJournalSkip struct {
	TradeJournalRef
	SavedAt time.Time
}

// Validate applies every rule that does not need the database. ownerTags is
// the owner's owner-defined label list, including retired labels, because an
// edit of an old entry may keep a tag added before it was retired.
const TradeJournalUnknownRegime = "unknown"

func TradeJournalRegimes() []string {
	return []string{"trend", "range", TradeJournalUnknownRegime}
}

func TradeJournalRegimeOrUnknown(regime string) string {
	if regime == "" {
		return TradeJournalUnknownRegime
	}
	return regime
}

func (e TradeJournalEntry) Validate(ownerTags []string) error {
	if err := validateTradeJournalOwner(e.OwnerEmail); err != nil {
		return err
	}
	if err := e.Criterion.Validate(); err != nil {
		return err
	}
	if !slices.Contains(TradeJournalSources, e.Source) {
		return invalid("source must be manual, live or practice")
	}
	if e.SourceRef != "" && (utf8.RuneCountInString(e.SourceRef) > TradeJournalSourceRefMax || strings.ContainsRune(e.SourceRef, 0)) {
		return invalid("source_ref is at most %d characters", TradeJournalSourceRefMax)
	}
	if !slices.Contains(TradeJournalMarkets, e.Market) {
		return invalid("market must be upbit, binance, kr or us")
	}
	if strings.TrimSpace(e.Symbol) == "" || utf8.RuneCountInString(e.Symbol) > TradeJournalSymbolMax || strings.ContainsRune(e.Symbol, 0) {
		return invalid("symbol is required and at most %d characters", TradeJournalSymbolMax)
	}
	if !slices.Contains(TradeJournalSides, e.Side) {
		return invalid("side must be long or short")
	}
	if e.OpenedAt.IsZero() {
		return invalid("opened_at is required")
	}
	if e.ClosedAt != nil && e.ClosedAt.Before(e.OpenedAt) {
		return invalid("closed_at must not be before opened_at")
	}
	entry, ok := tradeJournalUnsigned(e.EntryPrice)
	if !ok || entry.Sign() <= 0 {
		return invalid("entry_price must be a positive decimal")
	}
	// Only a numbers-only live draft may leave the stop unknown.
	if e.InitialStop != "" || e.Source != "live" || e.ReviewState != "draft" {
		stop, ok := tradeJournalUnsigned(e.InitialStop)
		if !ok || stop.Sign() <= 0 {
			return invalid("initial_stop must be a positive decimal")
		}
		if (e.Side == "long" && stop.Cmp(entry) >= 0) || (e.Side == "short" && stop.Cmp(entry) <= 0) {
			return invalid("initial_stop must be below entry_price for a long and above it for a short")
		}
	}
	if e.ExitPrice != "" {
		exit, ok := tradeJournalUnsigned(e.ExitPrice)
		if !ok || exit.Sign() <= 0 {
			return invalid("exit_price must be empty or a positive decimal")
		}
	}
	if len(e.Targets) > TradeJournalTargetsMax {
		return invalid("targets holds at most %d prices", TradeJournalTargetsMax)
	}
	for _, target := range e.Targets {
		if price, ok := tradeJournalUnsigned(target); !ok || price.Sign() <= 0 {
			return invalid("targets must be positive decimal prices")
		}
	}
	if len(e.TPLevels) > TradeJournalTPLevelsMax {
		return invalid("tp_levels holds at most %d levels", TradeJournalTPLevelsMax)
	}
	if len(e.TPLevels) > 0 {
		weights := new(big.Rat)
		for _, level := range e.TPLevels {
			price, ok1 := tradeJournalUnsigned(level.Price)
			weight, ok2 := tradeJournalUnsigned(level.Weight)
			if !ok1 || price.Sign() <= 0 || !ok2 || weight.Sign() <= 0 {
				return invalid("tp_levels must have positive decimal prices and weights")
			}
			weights.Add(weights, weight)
		}
		if weights.Cmp(big.NewRat(1, 1)) != 0 {
			return invalid("tp_levels weights must sum to 1")
		}
	}
	// Practice and a risk-percent plan may have no quantity.
	if e.Quantity != "" || (e.Source != "practice" && (e.Source != "manual" || e.Plan == nil || e.Plan.RiskPct == "")) {
		if quantity, ok := tradeJournalUnsigned(e.Quantity); !ok || quantity.Sign() <= 0 {
			return invalid("quantity must be a positive decimal")
		}
	}
	if fee, ok := tradeJournalUnsigned(e.Fee); !ok || fee.Sign() < 0 {
		return invalid("fee must be a zero or positive decimal")
	}
	if e.PnL != "" {
		if _, ok := tradeJournalSigned(e.PnL); !ok {
			return invalid("pnl must be empty or a finite decimal")
		}
	}
	if utf8.RuneCountInString(e.Currency) < 1 || utf8.RuneCountInString(e.Currency) > TradeJournalCurrencyMax || strings.ContainsRune(e.Currency, 0) {
		return invalid("currency is required and at most %d characters", TradeJournalCurrencyMax)
	}
	if e.Emotion != "" && !slices.Contains(TradeJournalEmotions, e.Emotion) {
		return invalid("emotion must be calm, confident, impatient, anxious or empty")
	}
	if e.Style != "" && !slices.Contains(TradeJournalStyles, e.Style) {
		return invalid("style must be scalp, swing, position or empty")
	}
	if !slices.Contains(TradeJournalRegimes(), TradeJournalRegimeOrUnknown(e.Regime)) {
		return invalid("invalid journal regime")
	}
	if err := validateTradeJournalSetupTags(e.SetupTags, ownerTags); err != nil {
		return err
	}
	for _, text := range []string{e.EntryReason, e.ExitReason, e.Lesson} {
		if utf8.RuneCountInString(text) > TradeJournalTextMax || strings.ContainsRune(text, 0) {
			return invalid("entry_reason, exit_reason and lesson are at most %d characters", TradeJournalTextMax)
		}
	}
	if !slices.Contains(TradeJournalReviewStates, e.ReviewState) {
		return invalid("review_state must be draft, written or reviewed")
	}
	return nil
}

func validateTradeJournalSetupTags(tags, ownerTags []string) error {
	if len(tags) > TradeJournalTagsMax {
		return invalid("setup_tags holds at most %d tags", TradeJournalTagsMax)
	}
	seen := make(map[string]bool, len(tags))
	for _, tag := range tags {
		if tag == "" || utf8.RuneCountInString(tag) > TradeJournalTagMaxLength || strings.ContainsRune(tag, 0) {
			return invalid("setup_tags must be 1 to %d characters", TradeJournalTagMaxLength)
		}
		if seen[tag] {
			return invalid("setup_tags must not repeat")
		}
		seen[tag] = true
		if !slices.Contains(TopDownEvidenceKeys, tag) && !slices.Contains(ownerTags, tag) {
			return invalid("setup tag %q is not in the evidence vocabulary or owner tags", tag)
		}
	}
	return nil
}

// ValidateTradeJournalTagLabel applies the owner-tag label rules that do not
// need the database: 1 to 20 characters, trimmed, and not a fixed evidence key.
func ValidateTradeJournalTagLabel(label string) error {
	if label == "" || utf8.RuneCountInString(label) > TradeJournalTagMaxLength ||
		strings.TrimSpace(label) != label || strings.ContainsRune(label, 0) {
		return invalid("tag label must be 1 to %d trimmed characters", TradeJournalTagMaxLength)
	}
	if slices.Contains(TopDownEvidenceKeys, strings.ToLower(label)) {
		return invalid("tag label must not reuse a fixed evidence key")
	}
	return nil
}

// DeriveTradeJournal computes R, result, PnL and return percentage in Go.
// Missing exit_price leaves R, result and derived PnL empty; a supplied pnl
// is kept even then and still yields a return percentage.
func DeriveTradeJournal(e TradeJournalEntry) TradeJournalDerived {
	var d TradeJournalDerived
	if e.ExitPrice != "" {
		if r, reason := riskreward.RealisedR(e.EntryPrice, e.InitialStop, e.ExitPrice, e.Side); reason == "" {
			d.R = r
			low := big.NewRat(TradeJournalDrawBandNum, TradeJournalDrawBandDen)
			negLow := new(big.Rat).Neg(low)
			switch {
			case r.Cmp(low) >= 0:
				d.Result = "win"
			case r.Cmp(negLow) <= 0:
				d.Result = "loss"
			default:
				d.Result = "draw"
			}
		}
	}
	if e.PnL != "" {
		if p, ok := tradeJournalSigned(e.PnL); ok {
			d.PnL = p
		}
	} else {
		d.PnL = tradeJournalPricePnL(e)
	}
	if d.PnL != nil {
		entry, ok1 := tradeJournalUnsigned(e.EntryPrice)
		quantity, ok2 := tradeJournalUnsigned(e.Quantity)
		if ok1 && ok2 && entry.Sign() > 0 && quantity.Sign() > 0 {
			cost := new(big.Rat).Mul(entry, quantity)
			d.ReturnPct = new(big.Rat).Mul(new(big.Rat).Quo(d.PnL, cost), big.NewRat(100, 1))
			if stop, ok := tradeJournalUnsigned(e.InitialStop); ok && stop.Sign() > 0 && stop.Cmp(entry) != 0 && (e.PnL != "" || !e.CostUnknown) {
				risk := new(big.Rat).Abs(new(big.Rat).Sub(entry, stop))
				d.NetR = new(big.Rat).Quo(d.PnL, risk.Mul(risk, quantity))
			}
		}
	}
	return d
}

func tradeJournalPricePnL(e TradeJournalEntry) *big.Rat {
	entry, ok1 := tradeJournalUnsigned(e.EntryPrice)
	exit, ok2 := tradeJournalUnsigned(e.ExitPrice)
	quantity, ok3 := tradeJournalUnsigned(e.Quantity)
	fee, ok4 := tradeJournalUnsigned(e.Fee)
	if !ok1 || !ok2 || !ok3 || !ok4 || entry.Sign() <= 0 || exit.Sign() <= 0 || quantity.Sign() <= 0 || fee.Sign() < 0 {
		return nil
	}
	if e.Side != "long" && e.Side != "short" {
		return nil
	}
	diff := new(big.Rat).Sub(exit, entry)
	if e.Side == "short" {
		diff.Neg(diff)
	}
	pnl := new(big.Rat).Mul(diff, quantity)
	return pnl.Sub(pnl, fee)
}
