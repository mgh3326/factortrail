package predictions

import (
	"encoding/json"
	"math"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

var (
	criterionConcepts = []string{"fakeout", "order_block", "fvg", "liquidity_sweep", "adam_eve", "diamond", "cup_handle", "head_shoulders", "trendline", "channel", "double", "trap"}
	criterionTFs      = []string{"15m", "1h", "4h", "12h", "1d"}
	// criterionEntryRules: only limit_at_level takes an entry ladder.
	criterionEntryRules = []string{"retest", "close_back_inside", "limit_at_level", "breakout_touch", "close_beyond"}
	// criterionAnchors are the levels a projection target measures its height from.
	criterionAnchors  = []string{"neckline", "breakout_level", "pattern_low", "pattern_high"}
	criterionAccounts = map[string]string{
		"kiwoom_mock": "kr", "kiwoom_mock_us": "us", "binance_spot_demo": "binance", "alpaca_paper": "us",
	}
	criterionKeyPattern    = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,63}$`)
	criterionSymbolPattern = regexp.MustCompile(`^[A-Z0-9][A-Z0-9._:-]{0,39}$`)
)

// CriterionError is the closed set of errors returned to callers for criteria.
type CriterionError string

const (
	CriterionInvalidArgument      CriterionError = "invalid_argument"
	CriterionInvalidConcept       CriterionError = "invalid_concept"
	CriterionInvalidMarketAccount CriterionError = "invalid_market_account"
	CriterionInvalidConditions    CriterionError = "invalid_conditions"
	CriterionInvalidRules         CriterionError = "invalid_rules"
	CriterionInvalidRisk          CriterionError = "invalid_risk"
	CriterionInvalidState         CriterionError = "invalid_state"
	CriterionNotFound             CriterionError = "not_found"
	CriterionStoreUnavailable     CriterionError = "store_unavailable"
)

func (e CriterionError) Error() string { return string(e) }

func CriterionConcepts() []string   { return slices.Clone(criterionConcepts) }
func CriterionTimeframes() []string { return slices.Clone(criterionTFs) }

func ValidCriterionConcept(concept string) bool { return slices.Contains(criterionConcepts, concept) }

type CriterionConditions struct {
	AllowedStructures []string `json:"allowed_structures,omitempty"`
	MinR              *float64 `json:"min_r,omitempty"`
	MaxBarsBetween    *int     `json:"max_bars_between,omitempty"`
	MinBoxHeightPct   *float64 `json:"min_box_height_pct,omitempty"`
	Direction         string   `json:"direction,omitempty"`
}

func (c *CriterionConditions) UnmarshalJSON(data []byte) error {
	var keys map[string]json.RawMessage
	if json.Unmarshal(data, &keys) != nil || keys == nil {
		return CriterionInvalidConditions
	}
	for key, value := range keys {
		switch key {
		case "allowed_structures", "min_r", "max_bars_between", "min_box_height_pct", "direction":
			if string(value) != "null" {
				continue
			}
		}
		return CriterionInvalidConditions
	}
	type fields CriterionConditions
	var decoded struct {
		*fields
		MaxBars json.Number `json:"max_bars_between"`
	}
	var result fields
	decoded.fields = &result
	if err := json.Unmarshal(data, &decoded); err != nil {
		return CriterionInvalidConditions
	}
	if _, present := keys["direction"]; present && result.Direction == "" {
		return CriterionInvalidConditions
	}
	if raw, present := keys["max_bars_between"]; present {
		// JSONB preserves decimal scale, so an integral value may arrive as 3.0.
		if raw[0] == '"' {
			return CriterionInvalidConditions
		}
		approx, err := decoded.MaxBars.Float64()
		if err != nil || approx < 1 || approx > math.MaxInt32 {
			return CriterionInvalidConditions
		}
		exact, ok := new(big.Rat).SetString(decoded.MaxBars.String())
		if !ok || !exact.IsInt() {
			return CriterionInvalidConditions
		}
		n := int(exact.Num().Int64())
		result.MaxBarsBetween = &n
	}
	*c = CriterionConditions(result)
	return nil
}

type CriterionTargets struct {
	Kind       string    `json:"kind" jsonschema:"r_multiple, opposite_level, or projection (multiples of a measured pattern height, such as cup depth)."`
	RMultiples []float64 `json:"r_multiples,omitempty" jsonschema:"Positive R multiples in target order. Supply for r_multiple only."`
	Multiples  []float64 `json:"multiples,omitempty" jsonschema:"1 to 4 distinct multiples of the pattern height, each greater than 0 and at most 5, in target order, for example [0.5, 1]. A repeated multiple is refused. Supply for projection only."`
	Anchor     string    `json:"anchor,omitempty" jsonschema:"Level the height is measured from: neckline, breakout_level, pattern_low, or pattern_high. Supply for projection only."`
}

type CriterionRisk struct {
	Kind  string  `json:"kind" jsonschema:"fraction or fixed_amount."`
	Value float64 `json:"value"`
}

type CriterionStopBuffer struct {
	Kind  string  `json:"kind" jsonschema:"none, atr (ATR(14) on the lowest timeframe), or pct (percent of stop distance). Applied beyond the stop rule price."`
	Value float64 `json:"value,omitempty" jsonschema:"Omit for none. Greater than 0 and at most 3 for atr or 5 for pct."`
}

type CriterionEntryLevel struct {
	Position string  `json:"position" jsonschema:"top, mid, or bottom of the zone."`
	Weight   float64 `json:"weight" jsonschema:"Positive fraction of the entry. Level weights sum to 1."`
}

// WithRuleDefaults resolves omitted rules for storage and display.
func (d CriterionDraft) WithRuleDefaults() CriterionDraft {
	if d.StopTrigger == "" {
		d.StopTrigger = "touch"
	}
	if d.StopBuffer.Kind == "" {
		d.StopBuffer.Kind = "none"
	}
	if d.Partial == "" {
		d.Partial = "none"
	}
	return d
}

// CriterionDraft is a complete snapshot. The store derives all version metadata.
type CriterionDraft struct {
	Key            string                `json:"key" jsonschema:"Lowercase key beginning with a letter. Reuse the key to append a version."`
	Concept        string                `json:"concept" jsonschema:"fakeout, order_block, fvg, liquidity_sweep, adam_eve, diamond, cup_handle, head_shoulders, trendline, channel, double (double bottom or top), or trap."`
	Markets        []string              `json:"markets" jsonschema:"One market served by the mock account: kr, us, or binance."`
	WatchedSymbols map[string][]string   `json:"watched_symbols" jsonschema:"Map from market to watched symbols, for example {\"kr\":[\"005930\"]}."`
	Timeframes     []string              `json:"timeframes" jsonschema:"One or more of 15m, 1h, 4h, 12h, and 1d."`
	Conditions     CriterionConditions   `json:"conditions"`
	EntryRule      string                `json:"entry_rule" jsonschema:"retest, close_back_inside, limit_at_level, breakout_touch (enter as price trades through the level), or close_beyond (enter on a bar close beyond the level)."`
	StopRule       string                `json:"stop_rule" jsonschema:"beyond_extreme or box_edge."`
	StopTrigger    string                `json:"stop_trigger,omitempty" jsonschema:"touch (default): first trade at the stop price. close: bar closes beyond the stop price."`
	StopBuffer     CriterionStopBuffer   `json:"stop_buffer,omitempty" jsonschema:"Optional stop buffer. Defaults to none."`
	Partial        string                `json:"partial,omitempty" jsonschema:"none (default) or half_at_t1_then_stop_to_entry (exit half at T1 and move the stop to entry)."`
	EntryLadder    []CriterionEntryLevel `json:"entry_ladder,omitempty" jsonschema:"Optional 1 to 5 levels, only with limit_at_level. Weights sum to 1."`
	Targets        CriterionTargets      `json:"targets"`
	Risk           CriterionRisk         `json:"risk_per_trade"`
	MockAccount    string                `json:"mock_account"`
	State          string                `json:"state" jsonschema:"draft, active, or paused."`
	Note           string                `json:"note,omitempty"`
}

type CriterionVersion struct {
	CriterionDraft
	CriterionID int64     `json:"criterion_id"`
	Version     int       `json:"version"`
	CreatedAt   time.Time `json:"created_at"`
	StrategyID  string    `json:"strategy_id"`
}

func ValidCriterionState(state string) bool {
	return state == "draft" || state == "active" || state == "paused"
}

func (d CriterionDraft) Validate() error {
	if !criterionKeyPattern.MatchString(d.Key) || len(d.Note) > 4000 || strings.ContainsRune(d.Note, 0) {
		return CriterionInvalidArgument
	}
	if !ValidCriterionConcept(d.Concept) {
		return CriterionInvalidConcept
	}
	market, validAccount := criterionAccounts[d.MockAccount]
	// Each currently supported mock account serves exactly one market.
	if !validAccount || len(d.Markets) != 1 || d.Markets[0] != market {
		return CriterionInvalidMarketAccount
	}
	symbols := d.WatchedSymbols[market]
	if len(d.WatchedSymbols) != 1 || len(symbols) == 0 || len(symbols) > 100 ||
		!criterionUnique(symbols, criterionSymbolPattern.MatchString) ||
		len(d.Timeframes) == 0 || !criterionUnique(d.Timeframes, func(tf string) bool { return slices.Contains(criterionTFs, tf) }) {
		return CriterionInvalidArgument
	}
	c := d.Conditions
	if len(c.AllowedStructures) > 100 ||
		!criterionUnique(c.AllowedStructures, func(s string) bool {
			return strings.TrimSpace(s) != "" && !strings.ContainsRune(s, 0) && len(s) <= 80
		}) ||
		(c.MinR != nil && !criterionPositive(*c.MinR)) ||
		(c.MaxBarsBetween != nil && (*c.MaxBarsBetween <= 0 || *c.MaxBarsBetween > math.MaxInt32)) ||
		(c.MinBoxHeightPct != nil && (!criterionPositive(*c.MinBoxHeightPct) || *c.MinBoxHeightPct > 100)) ||
		(c.Direction != "" && c.Direction != "long" && c.Direction != "short" && c.Direction != "both") {
		return CriterionInvalidConditions
	}
	if !slices.Contains(criterionEntryRules, d.EntryRule) ||
		!slices.Contains([]string{"beyond_extreme", "box_edge"}, d.StopRule) || !d.Targets.valid() || !d.WithRuleDefaults().executionRulesValid() {
		return CriterionInvalidRules
	}
	if !criterionPositive(d.Risk.Value) ||
		!((d.Risk.Kind == "fraction" && d.Risk.Value <= 1) || d.Risk.Kind == "fixed_amount") {
		return CriterionInvalidRisk
	}
	if !ValidCriterionState(d.State) {
		return CriterionInvalidState
	}
	return nil
}

func (d CriterionDraft) executionRulesValid() bool {
	if d.StopTrigger != "touch" && d.StopTrigger != "close" ||
		d.Partial != "none" && d.Partial != "half_at_t1_then_stop_to_entry" {
		return false
	}
	value := d.StopBuffer.Value
	switch d.StopBuffer.Kind {
	case "none":
		if value != 0 {
			return false
		}
	case "atr":
		if !criterionPositive(value) || value > 3 {
			return false
		}
	case "pct":
		if !criterionPositive(value) || value > 5 {
			return false
		}
	default:
		return false
	}
	if d.EntryLadder == nil {
		return true
	}
	if d.EntryRule != "limit_at_level" || len(d.EntryLadder) < 1 || len(d.EntryLadder) > 5 {
		return false
	}
	total := new(big.Rat)
	for _, level := range d.EntryLadder {
		if !slices.Contains([]string{"top", "mid", "bottom"}, level.Position) ||
			!criterionPositive(level.Weight) || level.Weight > 1 {
			return false
		}
		// Add the decimal the store sends to PostgreSQL, not the float:
		// criterion_ladder_ok adds those as numerics.
		weight, ok := new(big.Rat).SetString(strconv.FormatFloat(level.Weight, 'g', -1, 64))
		if !ok {
			return false
		}
		total.Add(total, weight)
	}
	// The same test and tolerance as criterion_ladder_ok.
	off := total.Sub(total, big.NewRat(1, 1))
	return off.Abs(off).Cmp(big.NewRat(1, 1_000_000_000_000)) <= 0
}

func (t CriterionTargets) valid() bool {
	noProjection := len(t.Multiples) == 0 && t.Anchor == ""
	switch t.Kind {
	case "opposite_level":
		return len(t.RMultiples) == 0 && noProjection
	case "r_multiple":
		return noProjection && len(t.RMultiples) > 0 && len(t.RMultiples) <= 20 &&
			criterionUnique(t.RMultiples, criterionPositive)
	case "projection":
		return len(t.RMultiples) == 0 && len(t.Multiples) > 0 && len(t.Multiples) <= 4 &&
			criterionUnique(t.Multiples, func(m float64) bool { return m > 0 && m <= 5 }) &&
			slices.Contains(criterionAnchors, t.Anchor)
	default:
		return false
	}
}

func criterionPositive(n float64) bool { return n > 0 && !math.IsInf(n, 0) }

func criterionUnique[T comparable](values []T, valid func(T) bool) bool {
	seen := make(map[T]bool, len(values))
	for _, value := range values {
		if seen[value] || !valid(value) {
			return false
		}
		seen[value] = true
	}
	return true
}
