package board

import (
	"math/big"
	"testing"
	"time"
)

var obStart = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)

func obTime(slot int) time.Time { return obStart.Add(time.Duration(slot) * time.Hour) }

// obCandle is open, high, low, close.
type obCandle [4]string

// bars builds closed, fully covered bars from candles.
func obBarsOf(t *testing.T, candles ...obCandle) []obBar {
	t.Helper()
	out := make([]obBar, len(candles))
	for i, c := range candles {
		out[i] = obBar{Open: rat(t, c[0]), High: rat(t, c[1]), Low: rat(t, c[2]), Close: rat(t, c[3]), Closed: true, OK: true}
	}
	return out
}

func obInputOf(bars []obBar, pivots ...obPivot) obInput {
	return obInput{bars: bars, pivots: pivots, times: obTime, step: time.Hour, tick: big.NewRat(1, 10)}
}

// obSwing is a confirmed swing pivot at slot, usable from the close of slot+2.
func obSwing(t *testing.T, high bool, slot int, price string) obPivot {
	t.Helper()
	return obPivot{High: high, Price: rat(t, price), BarTime: obTime(slot), Confirmed: obTime(slot + 2), Idx: slot}
}

// Base fixture. Slot 0 is a quiet bull candle, slot 1 the bearish box candle
// (body 100-110, wick down to 96 and up to 112), slot 2 the engulfing bull
// candle. The box is 100-110, middle 105, stop 96.
var (
	obQuiet  = obCandle{"100", "101", "99", "100.5"}
	obBox    = obCandle{"110", "112", "96", "100"}
	obEngulf = obCandle{"99.9", "115", "99", "111"}
)

func wantBlockCount(t *testing.T, got []orderBlock, n int) {
	t.Helper()
	if len(got) != n {
		t.Fatalf("got %d blocks, want %d: %+v", len(got), n, got)
	}
}

func TestOBBullishEngulfJudgedByCloseWithTheBoxBeingTheBodyAndTheStopTheWick(t *testing.T) {
	got := orderBlocksV1(obInputOf(obBarsOf(t, obQuiet, obBox, obEngulf)))
	wantBlockCount(t, got, 1)
	ob := got[0]
	if !ob.Bull || ob.Slot != 1 || ob.Engulf != 2 {
		t.Fatalf("block = %+v, want a bullish block on slot 1 engulfed at slot 2", ob)
	}
	// The wicks (high 112, low 96) are not the box: the box is the body.
	wantPrice(t, "top", ob.Top, "110")
	wantPrice(t, "bottom", ob.Bottom, "100")
	wantPrice(t, "stop", ob.Stop, "96")
	if !ob.FormedAt.Equal(obTime(3)) {
		t.Errorf("FormedAt = %s, want the engulfing candle's close %s", ob.FormedAt, obTime(3))
	}
}

func TestOBNeedsTheEngulfingCloseBeyondTheOtherBodyNotJustItsWick(t *testing.T) {
	// Wick above the bear open (115) but the close stays inside the body.
	inside := obCandle{"99.9", "115", "99", "109"}
	wantBlockCount(t, orderBlocksV1(obInputOf(obBarsOf(t, obQuiet, obBox, inside))), 0)
	// A bearish engulfing candle after a bearish box candle is no pair.
	bear := obCandle{"101", "103", "90", "92"}
	wantBlockCount(t, orderBlocksV1(obInputOf(obBarsOf(t, obQuiet, obBox, bear))), 0)
	// Close exactly at the bear open does not engulf (strictly beyond).
	equal := obCandle{"99.9", "115", "99", "110"}
	wantBlockCount(t, orderBlocksV1(obInputOf(obBarsOf(t, obQuiet, obBox, equal))), 0)
}

func TestOBEngulfOpenToleranceIsTheLargerOfTwoTicksAndHalfAPermille(t *testing.T) {
	// Price 100: 0.05% is 0.05, two ticks of 0.1 are 0.2 -> tolerance 0.2.
	at := func(open string) []orderBlock {
		return orderBlocksV1(obInputOf(obBarsOf(t, obQuiet, obBox, obCandle{open, "115", "99", "111"})))
	}
	wantBlockCount(t, at("100.2"), 1) // open == close + tol
	wantBlockCount(t, at("100.3"), 0) // beyond it
	wantBlockCount(t, at("99"), 1)    // opening deep inside the body is fine
}

func TestOBBTCUSDT12hExampleOfTheAmendment(t *testing.T) {
	// BINANCE:BTCUSDT 12h: bull bar 2026-12-09 12:00Z O 48,582.58 C 50,433.05,
	// next bear bar O 50,431.94 C 48,240.18. The strict open test misses it by
	// 1.11 USDT; the close-only rule makes it a bearish order block.
	bars := obBarsOf(t,
		obCandle{"48500", "48700", "48400", "48582.58"},
		obCandle{"48582.58", "51100.24", "48300", "50433.05"},
		obCandle{"50431.94", "50500", "48100", "48240.18"},
	)
	in := obInputOf(bars)
	in.step, in.tick = 12*time.Hour, big.NewRat(1, 100)
	in.times = func(s int) time.Time {
		return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC).Add(time.Duration(s-1) * 12 * time.Hour)
	}
	got := orderBlocksV1(in)
	wantBlockCount(t, got, 1)
	ob := got[0]
	if ob.Bull {
		t.Fatalf("block is bullish, want a bearish (resistance) block")
	}
	wantPrice(t, "bottom", ob.Bottom, "48582.58")
	wantPrice(t, "top", ob.Top, "50433.05")
	wantPrice(t, "stop (the bull bar's high)", ob.Stop, "51100.24")
	// The 12:00Z bull bar is slot 1, so the bear bar opens 2026-12-10 00:00Z.
	if want := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC); !ob.FormedAt.Equal(want) {
		t.Errorf("FormedAt = %s, want %s", ob.FormedAt, want)
	}
	// The strict rule would have rejected it: the bear open is below the bull close.
	if bars[2].Open.Cmp(bars[1].Close) >= 0 {
		t.Fatal("fixture no longer shows the open below the close")
	}
}

func TestOBBearishBlockMirrorsTheLadderTargetAndTouches(t *testing.T) {
	bull := obCandle{"100", "114", "98", "110"}    // box: body 100-110, stop = high 114
	engulf := obCandle{"110.1", "111", "89", "99"} // bear: close 99 < 100, open within tol of 110
	bars := obBarsOf(t, obQuiet, bull, engulf,
		obCandle{"99", "104", "97", "103"},   // high 104 < 105: nothing touched
		obCandle{"103", "106", "101", "102"}, // high 106 >= 105 (mid), < 110 (top)
	)
	swingLow := obSwing(t, false, 0, "92") // most recent confirmed swing low: T1 for a bearish block
	got := orderBlocksV1(obInputOf(bars, swingLow))
	wantBlockCount(t, got, 1)
	ob := got[0]
	if ob.Bull {
		t.Fatal("want a bearish block")
	}
	wantPrice(t, "top", ob.Top, "110")
	wantPrice(t, "bottom", ob.Bottom, "100")
	wantPrice(t, "stop", ob.Stop, "114")
	wantPrice(t, "t1", ob.T1, "92")
	// Ladder is mirrored: bottom 25%, middle 25%, top 50%.
	for i, want := range []struct {
		name  string
		price string
		pct   int
	}{{"top", "110", 50}, {"mid", "105", 25}, {"bottom", "100", 25}} {
		l := ob.Ladder[i]
		if l.Name != want.name || l.Percent != want.pct {
			t.Errorf("ladder[%d] = %s %d%%, want %s %d%%", i, l.Name, l.Percent, want.name, want.pct)
		}
		wantPrice(t, "ladder "+want.name, l.Price, want.price)
	}
	if ob.State != obTouchedMid || !ob.Ladder[1].TouchedAt.Equal(obTime(4)) || !ob.Ladder[0].TouchedAt.IsZero() {
		t.Errorf("state %s, mid touched %s, top touched %s; want touched_mid at slot 4 and the top untouched", ob.State, ob.Ladder[1].TouchedAt, ob.Ladder[0].TouchedAt)
	}
}

func TestOBLadderPricesAreTheBoxTopMiddleAndBottomWithTheirShares(t *testing.T) {
	ob := orderBlocksV1(obInputOf(obBarsOf(t, obQuiet, obBox, obEngulf)))[0]
	for i, want := range []struct {
		name, price string
		pct         int
	}{{"top", "110", 25}, {"mid", "105", 25}, {"bottom", "100", 50}} {
		l := ob.Ladder[i]
		if l.Name != want.name || l.Percent != want.pct {
			t.Errorf("ladder[%d] = %s %d%%, want %s %d%%", i, l.Name, l.Percent, want.name, want.pct)
		}
		wantPrice(t, "ladder "+want.name, l.Price, want.price)
	}
}

func TestOBFirstTargetIsTheLatestSwingHighConfirmedBeforeFormation(t *testing.T) {
	bars := obBarsOf(t, obQuiet, obBox, obEngulf)
	older := obSwing(t, true, 0, "118")
	// Confirmed after the engulfing candle closed: unknown at formation.
	late := obPivot{High: true, Price: rat(t, "130"), BarTime: obTime(0), Confirmed: obTime(3).Add(time.Minute), Idx: 0}
	// Not a swing high, not usable, or provisional.
	low := obSwing(t, false, 0, "150")
	noTime := obPivot{High: true, Price: rat(t, "140"), BarTime: obTime(0), Idx: 0}
	got := orderBlocksV1(obInputOf(bars, older, late, low, noTime))[0]
	wantPrice(t, "T1 with only the older pivot usable", got.T1, "118")

	// The newest pivot by bar time wins, not the highest price.
	earlier := obPivot{High: true, Price: rat(t, "125"), BarTime: obTime(-3), Confirmed: obTime(-1), Idx: -1}
	got = orderBlocksV1(obInputOf(bars, earlier, older))[0]
	wantPrice(t, "T1 is the most recent swing, not the highest", got.T1, "118")

	// A pivot confirmed exactly when the engulfing candle closes counts.
	exact := obPivot{High: true, Price: rat(t, "119"), BarTime: obTime(0), Confirmed: obTime(3), Idx: 0}
	wantPrice(t, "T1 confirmed at FormedAt", orderBlocksV1(obInputOf(bars, exact))[0].T1, "119")

	if none := orderBlocksV1(obInputOf(bars))[0]; none.T1 != nil {
		t.Errorf("T1 = %v without any confirmed swing, want none", none.T1)
	}
}

func TestOBBoxExistsOnlyFromTheEngulfingCandleCloseAndNeverMoves(t *testing.T) {
	full := obBarsOf(t, obQuiet, obBox, obEngulf,
		obCandle{"111", "113", "109", "112"},
		obCandle{"112", "114", "104", "113"},
	)
	// Cut before the engulfing candle: no box. Cut at it: the box exists.
	wantBlockCount(t, orderBlocksV1(obInputOf(full[:2])), 0)
	at := orderBlocksV1(obInputOf(full[:3]))
	wantBlockCount(t, at, 1)
	// A candle that has not closed yet is no engulfing candle.
	forming := obBarsOf(t, obQuiet, obBox, obEngulf)
	forming[2].Closed = false
	wantBlockCount(t, orderBlocksV1(obInputOf(forming)), 0)
	// The box is the same as more bars arrive; only the state changes.
	later := orderBlocksV1(obInputOf(full))
	wantBlockCount(t, later, 1)
	a, b := at[0], later[0]
	if a.Top.Cmp(b.Top) != 0 || a.Bottom.Cmp(b.Bottom) != 0 || a.Stop.Cmp(b.Stop) != 0 || !a.FormedAt.Equal(b.FormedAt) || a.Slot != b.Slot {
		t.Errorf("the box moved: at formation %+v, later %+v", a, b)
	}
	if a.State != obUntouched || b.State != obTouchedMid {
		t.Errorf("states = %s then %s, want untouched then touched_mid", a.State, b.State)
	}
}

// after returns the base fixture followed by the given candles.
func after(t *testing.T, candles ...obCandle) orderBlock {
	t.Helper()
	all := append([]obCandle{obQuiet, obBox, obEngulf}, candles...)
	got := orderBlocksV1(obInputOf(obBarsOf(t, all...)))
	if len(got) == 0 {
		t.Fatalf("no block for %v", candles)
	}
	return got[0]
}

func TestOBStateIsTheDeepestLadderLevelReached(t *testing.T) {
	cases := []struct {
		name    string
		candles []obCandle
		state   string
		touched [3]int // slot of the first touch per level, 0 for none
	}{
		{"untouched", []obCandle{{"112", "114", "111", "113"}}, obUntouched, [3]int{}},
		{"top", []obCandle{{"112", "114", "109", "111"}}, obTouchedTop, [3]int{3, 0, 0}},
		{"mid", []obCandle{{"112", "114", "109", "111"}, {"111", "112", "104", "106"}}, obTouchedMid, [3]int{3, 4, 0}},
		{"bottom", []obCandle{{"112", "114", "109", "111"}, {"111", "112", "99", "101"}}, obTouchedBot, [3]int{3, 4, 4}},
		// A pullback that does not go back up keeps the deepest level.
		{"deepest stays", []obCandle{{"112", "114", "99", "101"}, {"101", "109", "100.5", "108"}}, obTouchedBot, [3]int{3, 3, 3}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ob := after(t, tc.candles...)
			if ob.State != tc.state {
				t.Errorf("state = %s, want %s", ob.State, tc.state)
			}
			for i, slot := range tc.touched {
				got := ob.Ladder[i].TouchedAt
				if (slot == 0) != got.IsZero() || (slot != 0 && !got.Equal(obTime(slot))) {
					t.Errorf("ladder %s touched at %v, want slot %d", ob.Ladder[i].Name, got, slot)
				}
			}
			if !ob.EndAt.IsZero() {
				t.Errorf("EndAt = %s, want the box still live", ob.EndAt)
			}
		})
	}
}

func TestOBStoppedAndInvalidatedAreDifferentEnds(t *testing.T) {
	// Reaches the stop (96) inside a candle that closes back inside the box.
	stopped := after(t, obCandle{"112", "113", "95", "101"})
	if stopped.State != obStopped || !stopped.EndAt.Equal(obTime(3)) {
		t.Errorf("stopped = %s at %s, want stopped at slot 3", stopped.State, stopped.EndAt)
	}
	// Closes below the box bottom with no earlier touch: failed, never entered.
	inval := after(t, obCandle{"112", "113", "97", "98"})
	if inval.State != obInvalidated || !inval.EndAt.Equal(obTime(3)) {
		t.Errorf("invalidated = %s at %s, want invalidated at slot 3", inval.State, inval.EndAt)
	}
	for _, l := range inval.Ladder {
		if !l.TouchedAt.IsZero() {
			t.Errorf("invalidated box records a touch of %s", l.Name)
		}
	}
	// The same close below the bottom with the low through the stop is still
	// invalidated, not stopped, while untouched.
	both := after(t, obCandle{"112", "113", "95", "98"})
	if both.State != obInvalidated {
		t.Errorf("state = %s, want invalidated (close below the box bottom before any touch)", both.State)
	}
	// After an earlier touch the same close is no invalidation: it stays
	// touched until the stop is reached.
	touched := after(t, obCandle{"112", "113", "104", "106"}, obCandle{"106", "107", "97", "98"})
	if touched.State != obTouchedBot || !touched.EndAt.IsZero() {
		t.Errorf("after a touch, close below = %s (end %s), want touched_bottom and live", touched.State, touched.EndAt)
	}
	later := after(t, obCandle{"112", "113", "104", "106"}, obCandle{"106", "107", "97", "98"}, obCandle{"98", "99", "95", "96"})
	if later.State != obStopped || !later.EndAt.Equal(obTime(5)) {
		t.Errorf("then low <= stop: %s at %s, want stopped at slot 5", later.State, later.EndAt)
	}
	// Nothing counts after the box ended.
	end := after(t, obCandle{"112", "113", "95", "101"}, obCandle{"101", "113", "100", "112"})
	if end.State != obStopped {
		t.Errorf("a later recovery changed a stopped box to %s", end.State)
	}
}

func TestOBExpiresAfterTheConfiguredBarsAndKeepsTheTouchRecord(t *testing.T) {
	if obExpireBars != 48 {
		t.Fatalf("default expiry = %d bars, want 48", obExpireBars)
	}
	quiet := obCandle{"112", "114", "111", "113"}
	candles := []obCandle{obQuiet, obBox, obEngulf, {"112", "114", "109", "111"}} // touches the top at slot 3
	for i := 0; i < 5; i++ {
		candles = append(candles, quiet)
	}
	in := obInputOf(obBarsOf(t, candles...))
	in.expiry = 4
	ob := orderBlocksV1(in)[0]
	// Engulf at slot 2, expiry 4: ends at slot 6.
	if ob.State != obExpired || !ob.EndAt.Equal(obTime(6)) {
		t.Errorf("state = %s at %s, want expired at slot 6", ob.State, ob.EndAt)
	}
	if touchState(ob) != obTouchedTop {
		t.Errorf("deepest = %s, want touched_top kept after expiry", touchState(ob))
	}
	// One bar short of the expiry the box is still live.
	short := obInputOf(obBarsOf(t, candles[:6]...))
	short.expiry = 4
	if got := orderBlocksV1(short)[0]; got.State != obTouchedTop {
		t.Errorf("one bar before expiry state = %s, want touched_top", got.State)
	}
}

func TestOBIgnoresCandlesThatAreStillFormingOrUnknown(t *testing.T) {
	bars := obBarsOf(t, obQuiet, obBox, obEngulf, obCandle{"112", "114", "95", "101"})
	bars[3].Closed = false
	if got := orderBlocksV1(obInputOf(bars))[0]; got.State != obUntouched {
		t.Errorf("forming candle counted: state %s", got.State)
	}
	bars[3].Closed, bars[3].OK = true, false // closed but prices unknown
	if got := orderBlocksV1(obInputOf(bars))[0]; got.State != obUntouched {
		t.Errorf("unknown candle counted: state %s", got.State)
	}
	// An unknown candle between the pair breaks it.
	gap := obBarsOf(t, obQuiet, obBox, obEngulf)
	gap[1].OK = false
	wantBlockCount(t, orderBlocksV1(obInputOf(gap)), 0)
}

func TestOBContextFlagsAreRecordedAndNeverRequired(t *testing.T) {
	bars := obBarsOf(t, obQuiet, obBox, obEngulf)
	plain := orderBlocksV1(obInputOf(bars))[0]
	if plain.Swept || plain.AtChannel {
		t.Fatalf("flags set without any pivot: %+v", plain)
	}
	// Box candle low 96 went below the swing low 97 and the engulfing candle
	// closed (111) back above it.
	swept := orderBlocksV1(obInputOf(bars, obSwing(t, false, 0, "97")))[0]
	if !swept.Swept {
		t.Error("swept_prior_low not set for low 96 < swing low 97 < close 111")
	}
	// A swing low the wick did not reach.
	if got := orderBlocksV1(obInputOf(bars, obSwing(t, false, 0, "95")))[0]; got.Swept {
		t.Error("swept set although the wick (96) stayed above the swing low (95)")
	}
	// A swing low the engulfing candle did not close back above.
	if got := orderBlocksV1(obInputOf(bars, obSwing(t, false, 0, "112")))[0]; got.Swept {
		t.Error("swept set although the engulfing close (111) is below the swing low (112)")
	}
	// A swing low confirmed after formation is not known yet.
	late := obPivot{Price: rat(t, "97"), BarTime: obTime(0), Confirmed: obTime(4), Idx: 0}
	if got := orderBlocksV1(obInputOf(bars, late))[0]; got.Swept {
		t.Error("swept set from a swing confirmed after the box formed")
	}
	// The flags are context only: the box exists with or without them.
	wantBlockCount(t, orderBlocksV1(obInputOf(bars, obSwing(t, false, 0, "97"))), 1)
}

func TestOBAtChannelBottomWhenTheBoxOverlapsTheLowerLineAtTheEngulfingBar(t *testing.T) {
	// Rising channel from lows (slot 0, 95) and (slot 4, 98): slope 0.75, so the
	// lower line at the engulfing slot 7 is 100.25. The highest high between them
	// (120 at slot 2) sets the upper line.
	quiet := obCandle{"100", "101", "99", "100.5"}
	box := obCandle{"110", "112", "99", "100"}
	engulf := obCandle{"99.9", "115", "99", "111"}
	candles := []obCandle{quiet, quiet, quiet, quiet, quiet, quiet, box, engulf}
	pivots := []obPivot{
		obSwing(t, false, 0, "95"), obSwing(t, true, 2, "120"), obSwing(t, false, 4, "98"),
	}
	ob := orderBlocksV1(obInputOf(obBarsOf(t, candles...), pivots...))
	wantBlockCount(t, ob, 1)
	if !ob[0].AtChannel {
		t.Error("at_channel not set although the lower line (100.25) lies in the box 100-110")
	}
	// The lower line below the box: not at the channel.
	low := []obPivot{obSwing(t, false, 0, "85"), obSwing(t, true, 2, "120"), obSwing(t, false, 4, "88")}
	if got := orderBlocksV1(obInputOf(obBarsOf(t, candles...), low...)); got[0].AtChannel {
		t.Error("at_channel set although the lower line (90.25) is below the box")
	}
	// A pivot that confirms only after formation does not make the channel yet.
	lateLow := obPivot{Price: rat(t, "98"), BarTime: obTime(4), Confirmed: obTime(9), Idx: 4}
	withLate := []obPivot{obSwing(t, false, 0, "95"), obSwing(t, true, 2, "120"), lateLow}
	if got := orderBlocksV1(obInputOf(obBarsOf(t, candles...), withLate...)); got[0].AtChannel {
		t.Error("at_channel set from a pivot confirmed after the box formed")
	}
}

func TestOBKeepsAtMostTheLastTwentyBoxes(t *testing.T) {
	var candles []obCandle
	for i := 0; i < 30; i++ {
		candles = append(candles, obCandle{"110", "112", "98", "100"}, obCandle{"99.9", "115", "99", "111"})
	}
	got := orderBlocksV1(obInputOf(obBarsOf(t, candles...)))
	wantBlockCount(t, got, 20)
	if got[0].Slot != 20 || got[19].Slot != 58 {
		t.Errorf("kept slots %d..%d, want the last 20 boxes (slots 20..58)", got[0].Slot, got[19].Slot)
	}
}
