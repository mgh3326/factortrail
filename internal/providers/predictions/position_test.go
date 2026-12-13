package predictions

import (
	"errors"
	"strings"
	"testing"
)

func openEvent() PositionEvent {
	return PositionEvent{Type: EventOpen, Actor: "op@example.com", ChartMarket: "binance", Symbol: "BINANCE:BTCUSDT", TF: "1h",
		Side: SideShort, Quantity: "0.5", EntryKind: EntryLimit,
		Ladder: []LadderLevel{{"50433.05", "0.25"}, {"49507.815", "0.25"}, {"48582.58", "0.5"}}}
}

func later(typ string) PositionEvent {
	return PositionEvent{PositionID: 7, Type: typ, Actor: "op@example.com", ChartMarket: "binance", Symbol: "BINANCE:BTCUSDT", TF: "1h"}
}

func TestPositionEventValidation(t *testing.T) {
	mod := func(f func(*PositionEvent)) PositionEvent { e := openEvent(); f(&e); return e }
	stop := later(EventStopSet)
	stop.Price = "51100.24"
	partial := later(EventTakePartial)
	partial.Fraction = "0.5"
	cases := []struct {
		name string
		ev   PositionEvent
		bad  string // "" accepted
	}{
		{"open ladder", openEvent(), ""},
		{"open market notional", mod(func(e *PositionEvent) { e.EntryKind, e.Ladder, e.Quantity, e.Notional = EntryMarket, nil, "", "1000" }), ""},
		{"stop", stop, ""},
		{"market partial", partial, ""},
		{"limit partial", func() PositionEvent { e := partial; e.Price = "46191"; return e }(), ""},
		{"breakeven", later(EventStopToBreakeven), ""},
		{"cancel", later(EventCancelUnfilled), ""},
		{"close", later(EventClose), ""},
		{"unknown type", later("flip"), "type must be"},
		{"no actor", mod(func(e *PositionEvent) { e.Actor = " " }), "actor"},
		{"market mismatch", mod(func(e *PositionEvent) { e.ChartMarket = "upbit" }), "chart_market"},
		{"bad tf", mod(func(e *PositionEvent) { e.TF = "5m" }), "tf must"},
		{"open with position id", mod(func(e *PositionEvent) { e.PositionID = 3 }), "takes no position_id"},
		{"later without position", func() PositionEvent { e := stop; e.PositionID = 0; return e }(), "needs the position_id"},
		{"bad side", mod(func(e *PositionEvent) { e.Side = "flat" }), "side"},
		{"quantity and notional", mod(func(e *PositionEvent) { e.Notional = "10" }), "either quantity or notional"},
		{"neither size", mod(func(e *PositionEvent) { e.Quantity = "" }), "either quantity or notional"},
		{"zero quantity", mod(func(e *PositionEvent) { e.Quantity = "0" }), "quantity"},
		{"market with ladder", mod(func(e *PositionEvent) { e.EntryKind = EntryMarket }), "market entry takes no ladder"},
		{"limit without ladder", mod(func(e *PositionEvent) { e.Ladder = nil }), "ladder holds"},
		{"weights not one", mod(func(e *PositionEvent) { e.Ladder[2].Weight = "0.4" }), "sum to 1"},
		{"duplicate price", mod(func(e *PositionEvent) { e.Ladder[1].Price = e.Ladder[0].Price }), "prices must differ"},
		{"six levels", mod(func(e *PositionEvent) {
			e.Ladder = nil
			for _, p := range []string{"1", "2", "3", "4", "5", "6"} {
				e.Ladder = append(e.Ladder, LadderLevel{p, "0.1666"})
			}
		}), "ladder holds"},
		{"stop without price", later(EventStopSet), "positive decimal price"},
		{"stop with fraction", func() PositionEvent { e := stop; e.Fraction = "0.5"; return e }(), "no fraction"},
		{"partial all", func() PositionEvent { e := partial; e.Fraction = "1"; return e }(), "above 0 and below 1"},
		{"partial none", func() PositionEvent { e := partial; e.Fraction = "0"; return e }(), "above 0 and below 1"},
		{"close with price", func() PositionEvent { e := later(EventClose); e.Price = "1"; return e }(), "no price"},
		{"later with a side", func() PositionEvent { e := stop; e.Side = SideLong; return e }(), "takes no side"},
		{"long note", mod(func(e *PositionEvent) { e.Note = strings.Repeat("x", MaxPositionNote+1) }), "note"},
	}
	for _, c := range cases {
		err := c.ev.Validate()
		switch {
		case c.bad == "" && err != nil:
			t.Errorf("%s: refused: %v", c.name, err)
		case c.bad != "" && (err == nil || !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), c.bad)):
			t.Errorf("%s: err = %v, want %q", c.name, err, c.bad)
		}
	}
}

func TestPositionFilterValidation(t *testing.T) {
	if err := (PositionFilter{Symbol: "BINANCE:BTCUSDT", Limit: 5}).Validate(); err != nil {
		t.Error(err)
	}
	for _, f := range []PositionFilter{{Symbol: "btc"}, {PositionID: -1}, {Limit: MaxPositions + 1}} {
		if err := f.Validate(); err == nil {
			t.Errorf("%+v accepted", f)
		}
	}
}
