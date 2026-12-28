// Package predictions stores the chart predictions Factortrail owns: an
// append-only table in the factortrail schema, written through its own pool
// (never the read-only board pool), with embedded ordered migrations.
package predictions

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/markettime"
)

// Closed vocabularies. The same values are CHECK constraints in the schema.
const (
	ModeLive  = "live"
	ModeBlind = "blind"

	KindCloseAbove = "close_above"
	KindCloseBelow = "close_below"
	KindTouchAbove = "touch_above"
	KindTouchBelow = "touch_below"
)

// Timeframes maps each timeframe to its bar length.
var Timeframes = markettime.Steps("15m", "1h", "4h", "1d")

// chartTimeframes are the timeframes of a saved line and a virtual position:
// every chart timeframe, 12h included. Predictions and trade plans are scored
// on Timeframes only.
var chartTimeframes = markettime.Steps("15m", "1h", "4h", "12h", "1d")

// Limits on free text, so one row stays small.
const (
	MaxAuthor       = 64
	MaxInvalidation = 1000
	MaxRationale    = 4000
	MaxContext      = 8 << 10
)

// Prediction is what a caller writes. There is no created_at: the database
// stamps it from its own clock. Level and Probability are exact decimal
// strings. For a live prediction CutoffAt must be zero; the database sets it
// to created_at.
type Prediction struct {
	Mode            string
	Author          string
	Symbol          string
	TF              string
	CutoffAt        time.Time
	TargetBarOpenAt time.Time
	Kind            string
	Level           string
	Probability     string
	Invalidation    string
	Rationale       string
	Context         json.RawMessage
}

// Row is a stored prediction. Decimals are the stored text, for example
// "65000000.50", never a float.
type Row struct {
	ID              int64           `json:"id"`
	CreatedAt       time.Time       `json:"created_at"`
	Mode            string          `json:"mode"`
	Author          string          `json:"author"`
	Symbol          string          `json:"symbol"`
	TF              string          `json:"tf"`
	CutoffAt        time.Time       `json:"cutoff_at"`
	TargetBarOpenAt time.Time       `json:"target_bar_open_at"`
	Kind            string          `json:"kind"`
	Level           string          `json:"level"`
	Probability     string          `json:"probability"`
	Invalidation    *string         `json:"invalidation"`
	Rationale       *string         `json:"rationale"`
	Context         json.RawMessage `json:"context"`
}

// Filter selects rows for List. Empty fields do not filter. From is inclusive
// and To exclusive, both on created_at.
type Filter struct {
	Symbol string
	Mode   string
	Author string
	From   *time.Time
	To     *time.Time
	Limit  int
}

// MaxListLimit and DefaultListLimit bound List.
const (
	MaxListLimit     = 200
	DefaultListLimit = 50
)

// ErrInvalid marks a prediction or filter that is refused before any write.
var ErrInvalid = errors.New("invalid prediction")

// Rejected is a write the database refused through a constraint. Constraint
// is the constraint's name, for example chart_predictions_live_timing.
type Rejected struct{ Constraint string }

func (r *Rejected) Error() string { return "prediction rejected by " + r.Constraint }

var (
	symbolRE  = regexp.MustCompile(`^[A-Z0-9]+:[A-Z0-9._-]+$`)
	decimalRE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?$`)
)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}

// Validate applies every rule that does not need the database clock. The
// store checks live stock timing against the returned database timestamp.
func (p Prediction) Validate() error {
	switch p.Mode {
	case ModeLive, ModeBlind:
	default:
		return invalid("mode must be live or blind")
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
	if IsQuizStock(p.Symbol) {
		if p.TF != "1d" {
			return invalid("stock predictions require tf 1d")
		}
		if p.stockClose().IsZero() {
			return invalid("target_bar_open_at must be a stock trading day")
		}
	}
	switch p.Kind {
	case KindCloseAbove, KindCloseBelow, KindTouchAbove, KindTouchBelow:
	default:
		return invalid("kind must be close_above, close_below, touch_above or touch_below")
	}
	if p.TargetBarOpenAt.IsZero() || p.TargetBarOpenAt.Nanosecond() != 0 || p.TargetBarOpenAt.Unix()%int64(step/time.Second) != 0 {
		return invalid("target_bar_open_at must be aligned to %s in UTC", p.TF)
	}
	switch p.Mode {
	case ModeLive:
		if !p.CutoffAt.IsZero() {
			return invalid("a live prediction takes no cutoff; the server clock is its cutoff")
		}
	case ModeBlind:
		if p.CutoffAt.IsZero() {
			return invalid("a blind prediction needs cutoff_at")
		}
		if p.CutoffAt.After(p.TargetBarOpenAt) {
			return invalid("cutoff_at must not be after target_bar_open_at")
		}
	}
	level, ok := new(big.Rat).SetString(p.Level)
	if !decimalRE.MatchString(p.Level) || !ok || level.Sign() <= 0 || len(p.Level) > 40 {
		return invalid("level must be a positive decimal string")
	}
	prob, ok := new(big.Rat).SetString(p.Probability)
	if !decimalRE.MatchString(p.Probability) || !ok || prob.Cmp(big.NewRat(1, 1)) > 0 || len(p.Probability) > 20 {
		return invalid("probability must be a decimal string from 0 to 1")
	}
	if len(p.Invalidation) > MaxInvalidation {
		return invalid("invalidation is at most %d bytes", MaxInvalidation)
	}
	if len(p.Rationale) > MaxRationale {
		return invalid("rationale is at most %d bytes", MaxRationale)
	}
	if len(p.Context) > 0 {
		var obj map[string]any
		if len(p.Context) > MaxContext || json.Unmarshal(p.Context, &obj) != nil || obj == nil {
			return invalid("context must be a JSON object of at most %d bytes", MaxContext)
		}
	}
	return nil
}

// Validate checks a list filter.
func (f Filter) Validate() error {
	if f.Mode != "" && f.Mode != ModeLive && f.Mode != ModeBlind {
		return invalid("mode must be live or blind")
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

func (p Prediction) stockClose() time.Time {
	exchange, _, _ := strings.Cut(p.Symbol, ":")
	market, _ := chartseries.StockRoute(exchange)
	_, closeAt, _ := chartseries.StockDay(market, p.TargetBarOpenAt.UTC())
	return closeAt
}
