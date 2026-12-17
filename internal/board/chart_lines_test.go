package board

import (
	"math/big"
	"testing"
	"time"
)

func rat(t *testing.T, s string) *big.Rat {
	t.Helper()
	r, ok := exactPrice(s)
	if !ok {
		t.Fatalf("bad decimal %q", s)
	}
	return r
}

func pp(t *testing.T, idx int, high bool, price string) pivotPoint {
	return pivotPoint{Idx: idx, High: high, Price: rat(t, price)}
}

func wantPrice(t *testing.T, name string, got *big.Rat, want string) {
	t.Helper()
	if got == nil || got.Cmp(rat(t, want)) != 0 {
		t.Errorf("%s = %v, want %s", name, got, want)
	}
}

func TestChannelV1DescendingFromTwoHighsAndTheLowestLowBetween(t *testing.T) {
	ch, ok := channelV1([]pivotPoint{
		pp(t, 10, true, "90"), pp(t, 5, false, "70"), pp(t, 2, true, "100"), pp(t, 7, false, "75"), pp(t, 12, false, "60"),
	})
	if !ok {
		t.Fatal("no channel, want descending")
	}
	if ch.Rising || ch.Basis != "고점 2·저점 1" || ch.First != 2 || ch.Last != 10 {
		t.Errorf("channel = %+v", ch)
	}
	// slope (90-100)/(10-2) = -1.25 per bar; the lower line goes through the
	// lowest low between the highs (70 at slot 5), not the later low at 12.
	wantPrice(t, "upper at 10", ch.Upper.At(10), "90")
	wantPrice(t, "upper at 14", ch.Upper.At(14), "85")
	wantPrice(t, "lower at 5", ch.Lower.At(5), "70")
	wantPrice(t, "lower at 14", ch.Lower.At(14), "58.75")
}

func TestChannelV1AscendingHighsAlsoMakeAChannel(t *testing.T) {
	ch, ok := channelV1([]pivotPoint{pp(t, 1, true, "10"), pp(t, 3, false, "8"), pp(t, 5, true, "14")})
	if !ok || !ch.Rising {
		t.Fatalf("channel = %+v ok=%v, want rising", ch, ok)
	}
	wantPrice(t, "upper at 9", ch.Upper.At(9), "18")
	wantPrice(t, "lower at 9", ch.Lower.At(9), "14") // slope 1: 8 at slot 3
}

func TestChannelV1RisingFromTwoLowsAndTheHighestHighBetween(t *testing.T) {
	ch, ok := channelV1([]pivotPoint{
		pp(t, 3, false, "50"), pp(t, 11, false, "58"), pp(t, 6, true, "80"), pp(t, 8, true, "85"),
	})
	if !ok {
		t.Fatal("no channel, want rising")
	}
	if !ch.Rising || ch.Basis != "저점 2·고점 1" || ch.First != 3 || ch.Last != 11 {
		t.Errorf("channel = %+v", ch)
	}
	// slope (58-50)/8 = 1 per bar.
	wantPrice(t, "lower at 15", ch.Lower.At(15), "62")
	wantPrice(t, "upper at 8", ch.Upper.At(8), "85")
	wantPrice(t, "upper at 15", ch.Upper.At(15), "92")
}

func TestChannelV1FallingLowsGiveNoMirrorChannel(t *testing.T) {
	if ch, ok := channelV1([]pivotPoint{pp(t, 3, false, "58"), pp(t, 11, false, "50"), pp(t, 6, true, "80")}); ok {
		t.Errorf("channel = %+v, want none for falling lows with one high", ch)
	}
}

func TestChannelV1NeedsTwoHighsAndOneLowBetween(t *testing.T) {
	cases := map[string][]pivotPoint{
		"one high":       {pp(t, 1, true, "10"), pp(t, 3, false, "8")},
		"no low between": {pp(t, 1, true, "10"), pp(t, 5, true, "9"), pp(t, 7, false, "8")},
		"low on a high":  {pp(t, 1, true, "10"), pp(t, 5, true, "9"), pp(t, 5, false, "8")},
		"flat highs":     {pp(t, 1, true, "10"), pp(t, 3, false, "8"), pp(t, 5, true, "10")},
		"empty":          nil,
		"only lows":      {pp(t, 1, false, "5"), pp(t, 3, false, "6"), pp(t, 5, false, "7")},
		"nil price":      {{Idx: 1, High: true}, {Idx: 2, High: true}, pp(t, 1, false, "1")},
	}
	for name, pivots := range cases {
		if ch, ok := channelV1(pivots); ok {
			t.Errorf("%s: channel = %+v, want none", name, ch)
		}
	}
}

func TestChannelV1UsesTheTwoMostRecentHighsOnly(t *testing.T) {
	ch, ok := channelV1([]pivotPoint{
		pp(t, 1, true, "200"), pp(t, 4, false, "100"), pp(t, 6, true, "120"), pp(t, 9, false, "90"), pp(t, 12, true, "110"),
	})
	if !ok || ch.First != 6 || ch.Last != 12 {
		t.Fatalf("channel = %+v ok=%v, want highs at 6 and 12", ch, ok)
	}
	wantPrice(t, "lower at 9", ch.Lower.At(9), "90")
}

func TestChannelV1WhenBothExistTheNewerLatestPivotWins(t *testing.T) {
	// Alternating pivots H2 L4 H6 L8 H10: A = highs 6,10 + low 8 (latest 10);
	// B = lows 4,8 + high 6 (latest 8). A is newer.
	base := []pivotPoint{
		pp(t, 2, true, "100"), pp(t, 4, false, "50"), pp(t, 6, true, "95"), pp(t, 8, false, "60"), pp(t, 10, true, "90"),
	}
	ch, ok := channelV1(base)
	if !ok || ch.Basis != "고점 2·저점 1" || ch.Last != 10 {
		t.Fatalf("channel = %+v ok=%v, want the high-based channel", ch, ok)
	}
	// One more low at 12 makes B = lows 8,12 + high 10 (latest 12) newer than
	// A = highs 6,10 + low 8 (latest 10).
	ch, ok = channelV1(append(base, pp(t, 12, false, "70")))
	if !ok || ch.Basis != "저점 2·고점 1" || !ch.Rising || ch.Last != 12 {
		t.Fatalf("channel = %+v ok=%v, want the low-based rising channel", ch, ok)
	}
}

func TestExactPriceKeepsDecimalsAndRejectsOtherForms(t *testing.T) {
	r := rat(t, "0.1")
	r.Add(r, rat(t, "0.2"))
	if r.Cmp(rat(t, "0.3")) != 0 {
		t.Error("0.1+0.2 != 0.3: prices are not exact")
	}
	for _, bad := range []string{"", "1/2", "1e3", "x"} {
		if _, ok := exactPrice(bad); ok {
			t.Errorf("exactPrice(%q) accepted", bad)
		}
	}
	if got := ratString(rat(t, "58.750000")); got != "58.75" {
		t.Errorf("ratString = %q", got)
	}
	if got := ratString(big.NewRat(100, 1)); got != "100" {
		t.Errorf("ratString = %q", got)
	}
}

// closes builds closed bars at slots 1.. from closes; "" is an unknown bar.
func closes(t *testing.T, values ...string) []barClose {
	t0 := time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)
	var out []barClose
	for i, v := range values {
		b := barClose{Idx: i + 1, At: t0.Add(time.Duration(i+1) * time.Hour)}
		if v != "" {
			b.Close = rat(t, v)
		}
		out = append(out, b)
	}
	return out
}

func flat(t *testing.T, price string) func(int) *big.Rat {
	p := rat(t, price)
	return func(int) *big.Rat { return p }
}

func TestLineStatusLatestClose(t *testing.T) {
	cases := []struct {
		name      string
		high      bool
		last      string
		wantSide  string
		wantCross bool
	}{
		{"high line, close above", true, "101", sideAbove, true},
		{"high line, close below", true, "99.99", sideBelow, false},
		{"high line, equal is not above", true, "100.00", sideEqual, false},
		{"low line, close below", false, "99", sideBelow, true},
		{"low line, equal is not below", false, "100", sideEqual, false},
	}
	for _, c := range cases {
		st := lineStatus(flat(t, "100"), c.high, 0, closes(t, "100.5", c.last), nil)
		if c.high && c.name != "high line, close above" {
			st = lineStatus(flat(t, "100"), true, 0, closes(t, "99", c.last), nil)
		}
		if !c.high {
			st = lineStatus(flat(t, "100"), false, 0, closes(t, "101", c.last), nil)
		}
		if st.Side != c.wantSide {
			t.Errorf("%s: side = %q, want %q", c.name, st.Side, c.wantSide)
		}
		if st.Crossed != c.wantCross {
			t.Errorf("%s: crossed = %v, want %v", c.name, st.Crossed, c.wantCross)
		}
	}
}

func TestLineStatusCrossThenReenter(t *testing.T) {
	bars := closes(t, "99", "101", "102", "99.5", "98")
	st := lineStatus(flat(t, "100"), true, 0, bars, nil)
	if !st.Crossed || !st.CrossAt.Equal(bars[1].At) {
		t.Errorf("crossed at %v (%v), want the first close above (%v)", st.CrossAt, st.Crossed, bars[1].At)
	}
	if !st.Reentered || !st.ReenterAt.Equal(bars[3].At) {
		t.Errorf("reentered at %v (%v), want %v", st.ReenterAt, st.Reentered, bars[3].At)
	}
	if st.Side != sideBelow {
		t.Errorf("side = %q, want 아래", st.Side)
	}
	stay := lineStatus(flat(t, "100"), true, 0, closes(t, "99", "101", "102"), nil)
	if !stay.Crossed || stay.Reentered {
		t.Errorf("stay above: crossed=%v reentered=%v", stay.Crossed, stay.Reentered)
	}
	// Only bars after the line's start count.
	late := lineStatus(flat(t, "100"), true, 3, bars, nil)
	if late.Crossed {
		t.Errorf("bars at or before the start must not count, crossed at %v", late.CrossAt)
	}
}

func TestLineStatusFormingBarIsNeverAClose(t *testing.T) {
	closed := closes(t, "99", "99.5")
	forming := barClose{Idx: 3, At: closed[1].At.Add(time.Hour), Close: rat(t, "105")}
	st := lineStatus(flat(t, "100"), true, 0, closed, &forming)
	if st.Side != sideBelow || st.Crossed {
		t.Errorf("a forming close above counted: side=%q crossed=%v", st.Side, st.Crossed)
	}
	if st.Forming != sideAbove {
		t.Errorf("forming = %q, want 위", st.Forming)
	}
	forming.Close = nil
	if st := lineStatus(flat(t, "100"), true, 0, closed, &forming); st.Forming != sideUnknown {
		t.Errorf("unknown forming = %q, want 불명", st.Forming)
	}
	if st := lineStatus(flat(t, "100"), true, 0, closed, nil); st.Forming != "" {
		t.Errorf("no forming bar = %q, want empty", st.Forming)
	}
}

func TestLineStatusMissingBarIsUnknownNeverAboveOrBelow(t *testing.T) {
	st := lineStatus(flat(t, "100"), true, 0, closes(t, "101", ""), nil)
	if st.Side != sideUnknown {
		t.Errorf("latest bar missing: side = %q, want 불명", st.Side)
	}
	if st.Unknown != 1 || !st.Crossed {
		t.Errorf("unknown=%d crossed=%v; the known earlier close above still counts", st.Unknown, st.Crossed)
	}
	if st := lineStatus(flat(t, "100"), true, 0, nil, nil); st.Side != sideUnknown || st.HaveLatest || st.Price != nil {
		t.Errorf("no closed bar: %+v", st)
	}
}

func TestLineStatusUsesTheChannelPriceAtEachBar(t *testing.T) {
	// Upper line 100 at slot 1 falling 10 per bar: a close of 95 at slot 2 is
	// above 90 though below the first anchor's 100.
	line := priceLine{Idx0: 1, P0: rat(t, "100"), Slope: rat(t, "-10")}
	st := lineStatus(line.At, true, 0, closes(t, "95", "95", "95"), nil)
	if !st.Crossed || st.Side != sideAbove {
		t.Errorf("crossed=%v side=%q, want a close above the falling line", st.Crossed, st.Side)
	}
	wantPrice(t, "line at the latest bar", st.Price, "80")
}

func TestChannelValidityChecksBothWicksBeforeThirdTouch(t *testing.T) {
	ch, ok := channelV1([]pivotPoint{pp(t, 1, true, "10"), pp(t, 3, false, "8"), pp(t, 5, true, "14")})
	if !ok {
		t.Fatal("missing candidate")
	}
	bars := make([]slotBar, 7)
	for i := ch.First; i <= ch.Last; i++ {
		bars[i] = slotBar{High: ch.Upper.At(i), Low: ch.Lower.At(i), Known: true, Closed: true}
	}
	bars[6] = slotBar{High: rat(t, "20"), Low: rat(t, "1"), Known: true, Closed: true}
	if got := ch.validity(bars); got != channelValid {
		t.Errorf("touches and post-formation breach: %s", got)
	}
	bars[2].Known = false
	if got := ch.validity(bars); got != channelUnverified {
		t.Errorf("missing candle: %s", got)
	}
	for _, breach := range []slotBar{
		{High: rat(t, "11.01"), Low: ch.Lower.At(2), Known: true, Closed: true},
		{High: ch.Upper.At(2), Low: rat(t, "6.99"), Known: true, Closed: true},
	} {
		bars[2] = breach
		if got := ch.validity(bars); got != channelInvalid {
			t.Errorf("wick breach: %s", got)
		}
	}
}
