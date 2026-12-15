package positionsim

import (
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

var day = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

// at is a time of the fixture day, "12:00:30" or "12:00:30.5".
func at(hms string) time.Time {
	layout := "15:04:05"
	if strings.Contains(hms, ".") {
		layout = "15:04:05.999999999"
	}
	t, err := time.Parse(layout, hms)
	if err != nil {
		panic(err)
	}
	return day.Add(time.Duration(t.Hour())*time.Hour + time.Duration(t.Minute())*time.Minute + time.Duration(t.Second())*time.Second + time.Duration(t.Nanosecond()))
}

type evBuilder struct {
	rows []predictions.PositionEventRow
}

func (b *evBuilder) add(when, typ string, mod func(*predictions.PositionEventRow)) {
	row := predictions.PositionEventRow{
		ID: int64(len(b.rows) + 1), PositionID: 1, CreatedAt: at(when), Type: typ, Actor: "op@example.com",
		ChartMarket: "binance", Symbol: "BINANCE:BTCUSDT", TF: "1h",
	}
	if mod != nil {
		mod(&row)
	}
	b.rows = append(b.rows, row)
}

func (b *evBuilder) open(when, side, kind, qty string, ladder ...string) *evBuilder {
	b.add(when, predictions.EventOpen, func(r *predictions.PositionEventRow) {
		r.Side, r.EntryKind = side, kind
		if strings.HasPrefix(qty, "n") {
			r.Notional = qty[1:]
		} else {
			r.Quantity = qty
		}
		for i := 0; i+1 < len(ladder); i += 2 {
			r.Ladder = append(r.Ladder, predictions.LadderLevel{Price: ladder[i], Weight: ladder[i+1]})
		}
	})
	return b
}

func (b *evBuilder) price(when, typ, price string) *evBuilder {
	b.add(when, typ, func(r *predictions.PositionEventRow) { r.Price = price })
	return b
}

func (b *evBuilder) partial(when, fraction, price string) *evBuilder {
	b.add(when, predictions.EventTakePartial, func(r *predictions.PositionEventRow) { r.Fraction, r.Price = fraction, price })
	return b
}

func (b *evBuilder) plain(when, typ string) *evBuilder { b.add(when, typ, nil); return b }

func r(s string) *big.Rat {
	v, ok := new(big.Rat).SetString(s)
	if !ok {
		panic(s)
	}
	return v
}

// bar is a closed 1m bar opening at hms with open, high, low, close.
func bar(hms, o, h, l, c string) Minute {
	return Minute{Open: at(hms), O: r(o), H: r(h), L: r(l), C: r(c)}
}

func replay(b *evBuilder, bars ...Minute) Result {
	through := day.Add(24 * time.Hour)
	if len(bars) > 0 {
		through = bars[len(bars)-1].Open.Add(time.Minute)
	}
	return Replay(Input{Events: b.rows, Minutes: bars, Through: through})
}

func fillLine(f Fill) string {
	return strings.Join([]string{f.At.Format("15:04"), f.Kind, f.Price, f.Quantity}, " ")
}

func fillLines(res Result) []string {
	var out []string
	for _, f := range res.Fills {
		out = append(out, fillLine(f))
	}
	return out
}

func wantFills(t *testing.T, res Result, want ...string) {
	t.Helper()
	got := fillLines(res)
	if len(got) != len(want) {
		t.Fatalf("fills = %q, want %q", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("fill %d = %q, want %q (all %q)", i+1, got[i], want[i], got)
		}
	}
}

func TestMarketEntryFillsAtTheNextBarOpenAndNeverUsesEarlierBars(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "2")
	res := replay(b,
		bar("11:59:00", "80", "81", "79", "80"),
		bar("12:00:00", "90", "91", "89", "90"), // the bar the event arrived in
		bar("12:01:00", "100", "101", "99", "100"),
		bar("12:02:00", "100", "102", "98", "101"),
	)
	wantFills(t, res, "12:01 entry 100 2")
	if res.Status != StatusOpen || res.AvgEntry != "100" || res.OpenQty != "2" {
		t.Errorf("status %s avg %s open %s", res.Status, res.AvgEntry, res.OpenQty)
	}
	if !res.Events[0].Applied || res.Events[0].Actor != "op@example.com" {
		t.Errorf("open event view = %+v", res.Events[0])
	}
}

func TestAnEventAtTheBarOpenInstantTakesEffectFromTheNextBar(t *testing.T) {
	// A bar opening at the very instant of the event is not strictly after it.
	b := (&evBuilder{}).open("12:01:00", "long", "market", "1")
	res := replay(b, bar("12:01:00", "100", "101", "99", "100"), bar("12:02:00", "105", "106", "104", "105"))
	wantFills(t, res, "12:02 entry 105 1")
}

func TestNothingFillsWithoutABarAfterTheEvent(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "1")
	res := replay(b, bar("12:00:00", "90", "91", "89", "90"))
	if len(res.Fills) != 0 || res.Status != StatusPending || res.Events[0].Applied {
		t.Errorf("fills %v status %s applied %v", res.Fills, res.Status, res.Events[0].Applied)
	}
}

func TestLimitFillNeedsATradeThroughAndTouchIsNotAFill(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "1", "100", "1")
	res := replay(b,
		bar("12:00:00", "99", "100", "90", "95"),    // before the event: ignored although it traded through
		bar("12:01:00", "105", "106", "100", "104"), // touches 100 exactly
		bar("12:02:00", "104", "105", "99.99", "101"),
	)
	wantFills(t, res, "12:02 entry 100 1")
	if res.Levels[0].State != "filled" {
		t.Errorf("level state %s", res.Levels[0].State)
	}
}

func TestPartialLadderFillAveragesTheFilledLevels(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "8", "100", "0.25", "95", "0.25", "90", "0.5")
	res := replay(b,
		bar("12:01:00", "101", "102", "99", "100"), // level 100
		bar("12:02:00", "100", "100", "94", "95"),  // level 95
		bar("12:03:00", "95", "96", "90", "95"),    // touches 90: not a fill
	)
	wantFills(t, res, "12:01 entry 100 2", "12:02 entry 95 2")
	if res.FilledQty != "4" || res.AvgEntry != "97.5" || res.Status != StatusOpen {
		t.Errorf("filled %s avg %s status %s", res.FilledQty, res.AvgEntry, res.Status)
	}
	states := []string{res.Levels[0].State, res.Levels[1].State, res.Levels[2].State}
	if strings.Join(states, ",") != "filled,filled,waiting" {
		t.Errorf("levels = %v", states)
	}
}

func TestACancelledLevelNeverFills(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "8", "100", "0.25", "95", "0.25", "90", "0.5")
	b.plain("12:01:30", predictions.EventCancelUnfilled)
	res := replay(b,
		bar("12:01:00", "101", "102", "99", "100"),
		bar("12:02:00", "100", "100", "85", "86"),
	)
	wantFills(t, res, "12:01 entry 100 2")
	if res.Levels[1].State != "cancelled" || res.Levels[2].State != "cancelled" || res.Status != StatusOpen {
		t.Errorf("levels %+v status %s", res.Levels, res.Status)
	}
}

func TestCancelBeforeAnyFillCancelsThePosition(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "1", "100", "1")
	b.plain("12:00:40", predictions.EventCancelUnfilled)
	res := replay(b, bar("12:01:00", "101", "102", "90", "95"))
	if len(res.Fills) != 0 || res.Status != StatusCancelled {
		t.Errorf("fills %v status %s", res.Fills, res.Status)
	}
}

func TestStopFillsAtTheStopPrice(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "2")
	b.price("12:00:40", predictions.EventStopSet, "95")
	res := replay(b,
		bar("12:01:00", "100", "101", "99", "100"),
		bar("12:02:00", "100", "100", "94", "95"),
	)
	wantFills(t, res, "12:01 entry 100 2", "12:02 stop 95 2")
	if res.Status != StatusStopped || res.OpenQty != "0" {
		t.Errorf("status %s open %s", res.Status, res.OpenQty)
	}
	// -5 per unit on 2 units; risk is 5, so -1R; -5% of the 200 cost.
	if res.Realised.Amount != "-10" || res.Realised.R != "-1" || res.Realised.Percent != "-5" || res.Realised.PerUnit != "-5" {
		t.Errorf("realised = %+v", res.Realised)
	}
}

func TestStopFillsAtTheOpenWhenTheBarGapsThroughIt(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "1")
	b.price("12:00:40", predictions.EventStopSet, "95")
	res := replay(b,
		bar("12:01:00", "100", "101", "99", "100"),
		bar("12:02:00", "92", "93", "90", "91"), // opens below the stop
	)
	wantFills(t, res, "12:01 entry 100 1", "12:02 stop 92 1")
	if res.Realised.Amount != "-8" || res.Realised.R != "-1.6" || res.Realised.Percent != "-8" {
		t.Errorf("realised = %+v", res.Realised)
	}
}

func TestEntryAndStopInOneMinuteResolveWhenTheOrderIsKnown(t *testing.T) {
	// The bar opens above the level and falls through it to the stop below: the
	// entry is certain to come first.
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "1", "100", "1")
	b.price("12:00:40", predictions.EventStopSet, "95")
	res := replay(b, bar("12:01:00", "101", "102", "94", "95"))
	wantFills(t, res, "12:01 entry 100 1", "12:01 stop 95 1")
	if res.Ambiguous || res.Fills[0].Ambiguous || res.Fills[1].Ambiguous {
		t.Errorf("a known order was marked ambiguous: %+v", res.Fills)
	}
	if res.Status != StatusStopped || res.Realised.R != "-1" {
		t.Errorf("status %s realised %+v", res.Status, res.Realised)
	}
}

func TestStopAndTargetInOneMinuteAreAmbiguousAndTheStopIsTaken(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "2")
	b.price("12:00:40", predictions.EventStopSet, "90")
	b.partial("12:01:10", "0.5", "110")
	res := replay(b,
		bar("12:01:00", "100", "101", "99", "100"),
		bar("12:02:00", "100", "111", "89", "100"), // reaches the target and the stop
	)
	wantFills(t, res, "12:01 entry 100 2", "12:02 stop 90 2")
	if !res.Ambiguous || !res.Fills[1].Ambiguous || res.Fills[0].Ambiguous {
		t.Errorf("ambiguity flags: result %v fills %+v", res.Ambiguous, res.Fills)
	}
	if res.Status != StatusStopped {
		t.Errorf("status %s", res.Status)
	}
}

func TestAnEntryAndATargetInOneMinuteAreAmbiguousAndTheTargetIsNotCredited(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "2")
	b.partial("12:01:10", "0.5", "110")
	b.add("12:01:20", predictions.EventStopSet, func(r *predictions.PositionEventRow) { r.Price = "50" })
	// Bar 12:02 reaches the target only. Not ambiguous: the position exists.
	res := replay(b,
		bar("12:01:00", "100", "101", "99", "100"),
		bar("12:02:00", "100", "111", "99", "110"),
	)
	wantFills(t, res, "12:01 entry 100 2", "12:02 partial 110 1")
	if res.Ambiguous {
		t.Errorf("a target alone is ambiguous: %+v", res.Fills)
	}

	// A ladder level that fills on the way down in the bar that also reaches
	// the target: the level and the target have no order.
	b2 := (&evBuilder{}).open("12:00:30", "long", "limit", "2", "100", "0.5", "95", "0.5")
	b2.partial("12:00:40", "0.5", "110")
	res2 := replay(b2,
		bar("12:01:00", "101", "102", "99", "100"),
		bar("12:02:00", "100", "111", "94", "100"),
	)
	wantFills(t, res2, "12:01 entry 100 1", "12:02 entry 95 1")
	if !res2.Ambiguous || !res2.Fills[1].Ambiguous || res2.Fills[0].Ambiguous {
		t.Errorf("flags: %+v", res2.Fills)
	}
	if len(res2.Fills) != 2 {
		t.Errorf("the target was credited in an ambiguous bar: %+v", res2.Fills)
	}
}

func TestTakeHalfThenStopToAverageThenStopHit(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "4", "100", "1")
	b.price("12:00:40", predictions.EventStopSet, "90")
	b.partial("12:02:30", "0.5", "120")
	b.plain("12:03:30", predictions.EventStopToBreakeven)
	res := replay(b,
		bar("12:01:00", "105", "106", "101", "102"),
		bar("12:02:00", "102", "103", "99", "100"),  // fills 100
		bar("12:03:00", "100", "121", "99", "118"),  // half leaves at 120
		bar("12:04:00", "118", "119", "100", "105"), // stop at the average, 100
	)
	wantFills(t, res, "12:02 entry 100 4", "12:03 partial 120 2", "12:04 stop 100 2")
	if res.Status != StatusStopped || res.InitialStop != "90" || res.Stop != "100" {
		t.Errorf("status %s initial stop %s stop %s", res.Status, res.InitialStop, res.Stop)
	}
	// 2 x (+20) + 2 x 0 = +40 on 400 entered: 10%, and 40 / (4 x 10) = 1R.
	if res.Realised.Amount != "40" || res.Realised.Percent != "10" || res.Realised.R != "1" || res.Realised.PerUnit != "10" {
		t.Errorf("realised = %+v", res.Realised)
	}
	// Fees 0.1% of 400 + 240 + 200, apart from the profit.
	if res.Fees != "0.84" || res.Net != "39.16" {
		t.Errorf("fees %s net %s", res.Fees, res.Net)
	}
	for _, f := range res.Fills {
		if f.Ambiguous {
			t.Errorf("fill marked ambiguous: %+v", f)
		}
	}
}

func TestOpenProfitUsesTheLastClose(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "2")
	b.price("12:00:40", predictions.EventStopSet, "90")
	res := replay(b, bar("12:01:00", "100", "103", "99", "102"), bar("12:02:00", "102", "106", "101", "105"))
	if res.Mark != "105" || res.Open.Amount != "10" || res.Open.R != "0.5" || res.Open.Percent != "5" {
		t.Errorf("mark %s open %+v", res.Mark, res.Open)
	}
	if res.Realised.Amount != "0" {
		t.Errorf("realised %+v", res.Realised)
	}
}

func TestShortIsTheMirrorOfLong(t *testing.T) {
	// The operator's first case, scaled: a bearish order block short.
	b := (&evBuilder{}).open("12:00:30", "short", "limit", "4", "100", "1")
	b.price("12:00:40", predictions.EventStopSet, "110")
	b.partial("12:02:30", "0.5", "80")
	b.plain("12:03:30", predictions.EventStopToBreakeven)
	res := replay(b,
		bar("12:01:00", "95", "99", "94", "96"),  // does not reach 100
		bar("12:02:00", "98", "101", "97", "99"), // trades through 100
		bar("12:03:00", "99", "100", "79", "82"), // falls to 80: half out
		bar("12:04:00", "82", "100", "81", "99"), // rises to the average
	)
	wantFills(t, res, "12:02 entry 100 4", "12:03 partial 80 2", "12:04 stop 100 2")
	if res.Realised.Amount != "40" || res.Realised.R != "1" || res.Realised.Percent != "10" {
		t.Errorf("realised %+v", res.Realised)
	}
	if res.Stop != "100" || res.InitialStop != "110" || res.AvgEntry != "100" {
		t.Errorf("stop %s initial %s avg %s", res.Stop, res.InitialStop, res.AvgEntry)
	}
}

func TestNotionalSizesEveryLevelByItsOwnPrice(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "n1000", "100", "0.5", "50", "0.5")
	res := replay(b, bar("12:01:00", "101", "102", "40", "60"))
	// 500 at 100 is 5 units; 500 at 50 is 10 units.
	wantFills(t, res, "12:01 entry 100 5", "12:01 entry 50 10")
	if res.FilledQty != "15" || res.AvgEntry != "66.66666667" {
		t.Errorf("filled %s avg %s", res.FilledQty, res.AvgEntry)
	}
	m := (&evBuilder{}).open("12:00:30", "long", "market", "n1000")
	res = replay(m, bar("12:01:00", "125", "126", "124", "125"))
	wantFills(t, res, "12:01 entry 125 8")
}

// A short sized by notional divides by the real price, not the negated frame
// price: the quantity is positive, so the stop can still fire (hk 8872 review).
func TestShortSizedByNotionalHasAPositiveQuantityAndItsStopFires(t *testing.T) {
	m := (&evBuilder{}).open("12:00:30", "short", "market", "n1000")
	m.price("12:00:40", predictions.EventStopSet, "130")
	res := replay(m,
		bar("12:01:00", "125", "126", "124", "125"),
		bar("12:02:00", "126", "131", "125", "130"), // reaches the stop at 130
	)
	wantFills(t, res, "12:01 entry 125 8", "12:02 stop 130 8")
	if res.Status != StatusStopped || res.FilledQty != "8" || res.Fees != "2.04" {
		t.Errorf("status %s filled %s fees %s", res.Status, res.FilledQty, res.Fees)
	}
	// 8 x (125 - 130) = -40 on 1000 entered: -4%, and -40 / (8 x 5) = -1R.
	if res.Realised.Amount != "-40" || res.Realised.Percent != "-4" || res.Realised.R != "-1" || res.ExactRealisedR != "-1" {
		t.Errorf("realised = %+v", res.Realised)
	}

	l := (&evBuilder{}).open("12:00:30", "short", "limit", "n1000", "100", "0.5", "120", "0.5")
	l.price("12:00:40", predictions.EventStopSet, "130")
	res = replay(l, bar("12:01:00", "95", "121", "94", "110"))
	// 500 at 100 is 5 units; 500 at 120 is 25/6 units.
	wantFills(t, res, "12:01 entry 100 5", "12:01 entry 120 4.16666667")
	if res.Status != StatusOpen || res.FilledQty != "9.16666667" {
		t.Errorf("status %s filled %s", res.Status, res.FilledQty)
	}
}

func TestCloseFillsAtTheNextOpenAndCancelsTheRest(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "4", "100", "0.5", "90", "0.5")
	b.plain("12:02:30", predictions.EventClose)
	res := replay(b,
		bar("12:01:00", "101", "102", "99", "100"),
		bar("12:02:00", "100", "101", "95", "96"),
		bar("12:03:00", "97", "98", "80", "81"), // would have filled 90, but the close came first
	)
	wantFills(t, res, "12:01 entry 100 2", "12:03 close 97 2")
	if res.Status != StatusClosed || res.Levels[1].State != "cancelled" {
		t.Errorf("status %s levels %+v", res.Status, res.Levels)
	}
	if res.Realised.Amount != "-6" {
		t.Errorf("realised %+v", res.Realised)
	}
}

func TestMarketPartialTakesItsFractionAtTheNextOpen(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "4")
	b.add("12:01:30", predictions.EventTakePartial, func(r *predictions.PositionEventRow) { r.Fraction = "0.5" })
	res := replay(b, bar("12:01:00", "100", "101", "99", "100"), bar("12:02:00", "110", "111", "109", "110"))
	wantFills(t, res, "12:01 entry 100 4", "12:02 partial 110 2")
	if res.OpenQty != "2" || res.Status != StatusOpen {
		t.Errorf("open %s status %s", res.OpenQty, res.Status)
	}
}

func TestAnEventAfterTheStopIsNotApplied(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "1")
	b.price("12:00:40", predictions.EventStopSet, "95")
	b.plain("12:05:00", predictions.EventClose)
	res := replay(b, bar("12:01:00", "100", "101", "99", "100"), bar("12:02:00", "99", "99", "90", "91"), bar("12:06:00", "91", "92", "90", "91"))
	wantFills(t, res, "12:01 entry 100 1", "12:02 stop 95 1")
	last := res.Events[len(res.Events)-1]
	if last.Applied || last.Note == "" {
		t.Errorf("late event view = %+v", last)
	}
}

func TestStopToBreakevenWithoutAFillIsNotApplied(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "1", "100", "1")
	b.plain("12:00:40", predictions.EventStopToBreakeven)
	res := replay(b, bar("12:01:00", "105", "106", "104", "105"))
	if res.Events[1].Applied || res.Events[1].Note == "" || res.Stop != "" {
		t.Errorf("event %+v stop %q", res.Events[1], res.Stop)
	}
}

func TestALevelBelowTheStopNeverFills(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "2", "100", "0.5", "90", "0.5")
	b.price("12:00:40", predictions.EventStopSet, "92")
	res := replay(b, bar("12:01:00", "101", "102", "99", "100"), bar("12:02:00", "100", "100", "91", "93"))
	// 100 fills, the stop at 92 is hit before 90 can fill.
	wantFills(t, res, "12:01 entry 100 1", "12:02 stop 92 1")
	if res.Levels[1].State != "cancelled" {
		t.Errorf("levels %+v", res.Levels)
	}
}

func TestGapEntryAndGapStopInOneBar(t *testing.T) {
	// The bar opens below the buy limit and the stop: both fill at once, the
	// entry at its limit price, the stop at the open.
	b := (&evBuilder{}).open("12:00:30", "long", "limit", "1", "100", "1")
	b.price("12:00:40", predictions.EventStopSet, "95")
	res := replay(b, bar("12:01:00", "90", "91", "88", "89"))
	wantFills(t, res, "12:01 entry 100 1", "12:01 stop 90 1")
}

func TestStopMovedUpTrailsTheStop(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "1")
	b.price("12:00:40", predictions.EventStopSet, "90")
	b.price("12:02:30", predictions.EventStopMoved, "104")
	res := replay(b,
		bar("12:01:00", "100", "101", "95", "100"), // 95 does not reach the first stop... 90
		bar("12:02:00", "106", "108", "105", "107"),
		bar("12:03:00", "107", "107", "103", "104"),
	)
	wantFills(t, res, "12:01 entry 100 1", "12:03 stop 104 1")
	if res.InitialStop != "90" || res.Realised.R != "0.4" {
		t.Errorf("initial stop %s realised %+v", res.InitialStop, res.Realised)
	}
}

func TestResultCarriesTheDataLimit(t *testing.T) {
	b := (&evBuilder{}).open("12:00:30", "long", "market", "1")
	res := Replay(Input{Events: b.rows, Minutes: []Minute{bar("12:01:00", "100", "101", "99", "100")}, Through: at("12:02:00"), Stall: "분봉 누락 12:02"})
	if !res.Through.Equal(at("12:02:00")) || res.Stall != "분봉 누락 12:02" {
		t.Errorf("through %v stall %q", res.Through, res.Stall)
	}
}
