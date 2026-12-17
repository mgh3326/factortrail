package predictions

import (
	"math/big"
	"strings"
	"time"
)

// Virtual positions (hk 8872) are chains of append-only events: an `open`
// event and the later actions on it. Fills are never stored; they are decided
// from stored 1m bars when the position is read (internal/positionsim).

// Event types, the same values as the table's CHECK constraint.
const (
	EventOpen            = "open"
	EventStopSet         = "stop_set"
	EventStopMoved       = "stop_moved"
	EventTargetSet       = "target_set"
	EventTakePartial     = "take_partial"
	EventStopToBreakeven = "stop_to_breakeven"
	EventCancelUnfilled  = "cancel_unfilled"
	EventClose           = "close"

	// EntryMarket fills at the open of the next 1m bar; EntryLimit places a
	// limit ladder (one price is a ladder of one level).
	EntryMarket = "market"
	EntryLimit  = "limit"
)

// EventTypes lists every event type in the order the board offers them.
var EventTypes = []string{
	EventOpen, EventStopSet, EventStopMoved, EventTargetSet, EventTakePartial,
	EventStopToBreakeven, EventCancelUnfilled, EventClose,
}

// MaxPositionNote bounds the free-text note of an event; MaxActor the actor.
const (
	MaxPositionNote = 500
	MaxActor        = 320
	// MaxPositionEvents bounds the events one list call reads.
	MaxPositionEvents = 5000
	// DefaultPositions and MaxPositions bound the positions of a list call.
	DefaultPositions = 20
	MaxPositions     = 100
)

// ChartMarkets are the board markets a position can be placed from.
var ChartMarkets = []string{"upbit", "binance"}

// PositionEvent is what a caller writes. There is no id, position id (except
// on a later event), created_at: the database stamps them. Prices, quantity,
// notional and fraction are exact decimal strings.
type PositionEvent struct {
	// PositionID is 0 for an open event and the open event's id otherwise.
	PositionID  int64
	Type        string
	Actor       string
	ChartMarket string
	Symbol      string
	TF          string

	// open
	Side      string
	Quantity  string
	Notional  string
	EntryKind string
	Ladder    []LadderLevel
	PlanID    int64

	// stop_set, stop_moved, target_set: the price. take_partial: the limit
	// price, empty for a market partial.
	Price string
	// take_partial: the share of the open quantity, above 0 and below 1.
	Fraction string

	Note string
}

// PositionEventRow is a stored event.
type PositionEventRow struct {
	ID          int64         `json:"id"`
	PositionID  int64         `json:"position_id"`
	CreatedAt   time.Time     `json:"created_at"`
	Type        string        `json:"type"`
	Actor       string        `json:"actor"`
	ChartMarket string        `json:"chart_market"`
	Symbol      string        `json:"symbol"`
	TF          string        `json:"tf"`
	Side        string        `json:"side,omitempty"`
	Quantity    string        `json:"quantity,omitempty"`
	Notional    string        `json:"notional,omitempty"`
	EntryKind   string        `json:"entry_kind,omitempty"`
	Ladder      []LadderLevel `json:"ladder,omitempty"`
	PlanID      int64         `json:"plan_id,omitempty"`
	Price       string        `json:"price,omitempty"`
	Fraction    string        `json:"fraction,omitempty"`
	Note        string        `json:"note,omitempty"`
}

// PositionFilter selects positions for ListPositions: the newest Limit
// positions (by their open event) of Symbol, or the one PositionID, each with
// all its events.
type PositionFilter struct {
	Symbol     string
	PositionID int64
	Actor      string
	Limit      int
}

// Validate checks a list filter.
func (f PositionFilter) Validate() error {
	if f.Symbol != "" && !symbolRE.MatchString(f.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	if f.PositionID < 0 {
		return invalid("position_id must be positive")
	}
	if f.Limit < 0 || f.Limit > MaxPositions {
		return invalid("limit is 1 to %d", MaxPositions)
	}
	return nil
}

// chartMarketOf is the board market of a symbol's exchange.
func chartMarketOf(symbol string) string {
	switch {
	case strings.HasPrefix(symbol, "UPBIT:"):
		return "upbit"
	case strings.HasPrefix(symbol, "BINANCE:"):
		return "binance"
	}
	return ""
}

// LadderLevels validates entry levels without a zone: one to MaxLadderLevels
// distinct positive prices and positive weights that sum to exactly one.
func LadderLevels(levels []LadderLevel) error {
	if len(levels) < 1 || len(levels) > MaxLadderLevels {
		return invalid("ladder holds 1 to %d levels", MaxLadderLevels)
	}
	sum := new(big.Rat)
	seen := map[string]bool{}
	for i, l := range levels {
		price, ok1 := validDecimal(l.Price)
		weight, ok2 := validDecimal(l.Weight)
		if !ok1 || !ok2 || price.Sign() <= 0 || weight.Sign() <= 0 {
			return invalid("ladder level %d needs a positive decimal price and weight", i+1)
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

// Validate applies every rule that does not need the database.
func (e PositionEvent) Validate() error {
	known := false
	for _, t := range EventTypes {
		known = known || t == e.Type
	}
	if !known {
		return invalid("type must be one of %s", strings.Join(EventTypes, ", "))
	}
	if strings.TrimSpace(e.Actor) == "" || len(e.Actor) > MaxActor {
		return invalid("actor is required, at most %d bytes", MaxActor)
	}
	if !symbolRE.MatchString(e.Symbol) {
		return invalid("symbol must look like EXCHANGE:TICKER")
	}
	if want := chartMarketOf(e.Symbol); want == "" || want != e.ChartMarket {
		return invalid("chart_market must be upbit for UPBIT symbols and binance for BINANCE symbols")
	}
	if _, ok := chartTimeframes[e.TF]; !ok {
		return invalid("tf must be 15m, 1h, 4h, 12h or 1d")
	}
	if len(e.Note) > MaxPositionNote {
		return invalid("note is at most %d bytes", MaxPositionNote)
	}
	if e.Type == EventOpen {
		if e.PositionID != 0 {
			return invalid("an open event starts a position and takes no position_id")
		}
		return e.validateOpen()
	}
	if e.PositionID <= 0 {
		return invalid("%s needs the position_id of its open event", e.Type)
	}
	if e.Side != "" || e.Quantity != "" || e.Notional != "" || e.EntryKind != "" || len(e.Ladder) > 0 || e.PlanID != 0 {
		return invalid("%s takes no side, quantity, notional, entry or plan", e.Type)
	}
	switch e.Type {
	case EventStopSet, EventStopMoved, EventTargetSet:
		if p, ok := validDecimal(e.Price); !ok || p.Sign() <= 0 {
			return invalid("%s needs a positive decimal price", e.Type)
		}
		if e.Fraction != "" {
			return invalid("%s takes no fraction", e.Type)
		}
	case EventTakePartial:
		f, ok := validDecimal(e.Fraction)
		if !ok || f.Sign() <= 0 || f.Cmp(big.NewRat(1, 1)) >= 0 {
			return invalid("take_partial needs a fraction above 0 and below 1 (use close for all)")
		}
		if e.Price != "" {
			if p, ok := validDecimal(e.Price); !ok || p.Sign() <= 0 {
				return invalid("take_partial price must be a positive decimal, or empty for a market partial")
			}
		}
	default:
		if e.Price != "" || e.Fraction != "" {
			return invalid("%s takes no price or fraction", e.Type)
		}
	}
	return nil
}

func (e PositionEvent) validateOpen() error {
	if e.Side != SideLong && e.Side != SideShort {
		return invalid("side must be long or short")
	}
	if e.Price != "" || e.Fraction != "" {
		return invalid("open takes no price or fraction")
	}
	switch {
	case (e.Quantity == "") == (e.Notional == ""):
		return invalid("give either quantity or notional")
	case e.Quantity != "":
		if q, ok := validDecimal(e.Quantity); !ok || q.Sign() <= 0 {
			return invalid("quantity must be a positive decimal string")
		}
	default:
		if n, ok := validDecimal(e.Notional); !ok || n.Sign() <= 0 {
			return invalid("notional must be a positive decimal string")
		}
	}
	switch e.EntryKind {
	case EntryMarket:
		if len(e.Ladder) > 0 {
			return invalid("a market entry takes no ladder")
		}
	case EntryLimit:
		if err := LadderLevels(e.Ladder); err != nil {
			return err
		}
	default:
		return invalid("entry_kind must be market or limit")
	}
	return nil
}
