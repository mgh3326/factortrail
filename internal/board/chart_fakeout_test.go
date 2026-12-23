package board

import (
	"fmt"
	"math/big"
	"math/rand"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// ohlc is a closed hourly bar at slot with exact prices.
func ohlc(slot int, open, high, low, closePrice string) chartBar {
	b := practiceTestBar(slot, high, low, closePrice)
	b.OpenS = open
	b.Open, _ = parseFloat(open)
	b.High, _ = parseFloat(high)
	b.Low, _ = parseFloat(low)
	b.Close, _ = parseFloat(closePrice)
	return b
}

// quietBars are flat bars that cross none of the fixture structures.
func quietBars(n int) []chartBar {
	bars := make([]chartBar, n)
	for i := range bars {
		bars[i] = ohlc(i, "105", "106", "104", "105")
	}
	return bars
}

func testPivot(kind, price string, slot, confirmSlot int) autotrader.PivotRow {
	at := practiceBase.Add(time.Duration(confirmSlot) * time.Hour)
	return autotrader.PivotRow{Kind: autotrader.PivotRowKind(kind), Price: &price,
		BarTime: practiceBase.Add(time.Duration(slot) * time.Hour), ConfirmedAt: &at, Currency: "KRW"}
}

// fakeoutChart runs the chart builder and the detector over bars as of the
// close of the last one, unless in.now is set.
func fakeoutChart(t *testing.T, in chartInput) []fakeoutCandidate {
	t.Helper()
	in.continuous, in.step, in.tf = true, time.Hour, "1h"
	if in.now.IsZero() {
		in.now = in.bars[len(in.bars)-1].End
	}
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	buildChartData(v, in)
	return detectFakeouts(v.Data, in, 0)
}

// onBar picks the candidates of one structure type on the bar at slot.
func onBar(all []fakeoutCandidate, slot int, kind string) []fakeoutCandidate {
	var out []fakeoutCandidate
	for _, c := range all {
		if c.At.Unix() == practiceSlot(slot) && c.Kind == kind {
			out = append(out, c)
		}
	}
	return out
}

func wantCandidate(t *testing.T, all []fakeoutCandidate, slot int, kind, direction, level, stop string) fakeoutCandidate {
	t.Helper()
	for _, c := range onBar(all, slot, kind) {
		if c.Direction == direction && exactDecimal(c.Level) == level {
			if exactDecimal(c.Stop) != stop {
				t.Errorf("%s %s at %s: stop %s, want %s", kind, direction, level, exactDecimal(c.Stop), stop)
			}
			return c
		}
	}
	t.Fatalf("no %s %s candidate at %s on slot %d; got %s", direction, kind, level, slot, describeCandidates(all))
	return fakeoutCandidate{}
}

func describeCandidates(all []fakeoutCandidate) string {
	var out string
	for _, c := range all {
		out += fmt.Sprintf("\n slot %d %s %s %q level %s", int(c.At.Sub(practiceBase)/time.Hour), c.Direction, c.Kind, c.Structure, exactDecimal(c.Level))
	}
	return out
}

// noLevel asserts no candidate of the type on the bar.
func noLevel(t *testing.T, all []fakeoutCandidate, slot int, kind, why string) {
	t.Helper()
	if got := onBar(all, slot, kind); len(got) != 0 {
		t.Errorf("%s: %s", why, describeCandidates(got))
	}
}

func TestFakeoutPivotLevelBothDirections(t *testing.T) {
	bars := quietBars(12)
	bars[6] = ohlc(6, "105", "106", "99", "102")  // bear trap under the 100 low
	bars[8] = ohlc(8, "105", "111", "104", "108") // bull trap over the 110 high
	pivots := []autotrader.PivotRow{testPivot("low", "100", 1, 4), testPivot("high", "110", 2, 5), testPivot("high", "120", 3, 6)}
	got := fakeoutChart(t, chartInput{bars: bars, pivots: pivots})

	long := wantCandidate(t, got, 6, structPivot, "bull", "100", "98")
	if exactDecimal(long.Target) != "110" {
		t.Errorf("TP1 %s, want the nearest pivot high 110", exactDecimal(long.Target))
	}
	if long.Outcome.Entry != "105" {
		t.Errorf("entry %q, want the next bar's open 105", long.Outcome.Entry)
	}
	// (110−105)/(105−98)
	if r, fromClose, ok := fakeoutReward(long); !ok || fromClose || r != "0.71" {
		t.Errorf("R to TP1 = %s (from close %t, ok %t)", r, fromClose, ok)
	}
	// Bar 8 reaches 110: half is out, the rest runs, (110−105)/7/2.
	if text := fakeoutOutcomeText(long.Outcome); text != "1차 익절 · 나머지 관찰 중 · 0.36R" {
		t.Errorf("outcome %q from %+v", text, long.Outcome)
	}
	short := wantCandidate(t, got, 8, structPivot, "bear", "110", "112")
	if text := fakeoutOutcomeText(short.Outcome); text != "관찰 중" {
		t.Errorf("unresolved outcome %q", text)
	}
	if exactDecimal(short.Target) != "100" {
		t.Errorf("TP1 %s, want the pivot low 100", exactDecimal(short.Target))
	}
	if len(got) != 2 {
		t.Errorf("candidates: %s", describeCandidates(got))
	}
}

func TestFakeoutNeedsACompletedBar(t *testing.T) {
	bars := quietBars(8)
	bars[7] = ohlc(7, "105", "106", "99", "102")
	pivots := []autotrader.PivotRow{testPivot("low", "100", 1, 4)}
	closed := fakeoutChart(t, chartInput{bars: bars, pivots: pivots})
	wantCandidate(t, closed, 7, structPivot, "bull", "100", "98")

	// The same prices while the bar is still open, partly covered or unknown.
	open := fakeoutChart(t, chartInput{bars: bars, pivots: pivots, now: bars[7].End.Add(-time.Second)})
	noLevel(t, open, 7, structPivot, "candidate on an unclosed bar")
	for name, edit := range map[string]func(*chartBar){
		"partial":     func(b *chartBar) { b.Partial = true },
		"unknown":     func(b *chartBar) { b.Known = false },
		"no end time": func(b *chartBar) { b.End = time.Time{} },
	} {
		changed := slices.Clone(bars)
		edit(&changed[7])
		in := chartInput{bars: changed, pivots: pivots, now: bars[7].End}
		noLevel(t, fakeoutChart(t, in), 7, structPivot, "candidate on a "+name+" bar")
	}
}

func TestFakeoutIgnoresLaterPivot(t *testing.T) {
	bars := quietBars(10)
	bars[6] = ohlc(6, "105", "106", "99", "102")
	// Confirmed as bar 6 opens: known before it. One hour later: not.
	known := fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{testPivot("low", "100", 1, 6)}})
	wantCandidate(t, known, 6, structPivot, "bull", "100", "98")
	later := fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{testPivot("low", "100", 1, 7)}})
	noLevel(t, later, 6, structPivot, "pivot confirmed after the bar opened")
	provisional := testPivot("low", "100", 1, 4)
	provisional.Provisional = true
	noLevel(t, fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{provisional}}), 6, structPivot, "provisional pivot")
}

func TestFakeoutOrderBlockEdges(t *testing.T) {
	bars := quietBars(12)
	bars[2] = ohlc(2, "105", "106", "99", "100") // bearish body 100..105
	bars[3] = ohlc(3, "100", "108", "99", "107") // engulfs it: the box exists at its close
	for i := 4; i < 12; i++ {
		bars[i] = ohlc(i, "107", "108", "106", "107")
	}
	bars[8] = ohlc(8, "107", "108", "99.5", "101") // under the box bottom 100
	got := fakeoutChart(t, chartInput{bars: bars})
	c := wantCandidate(t, got, 8, structOB, "bull", "100", "99.4")
	if c.Target != nil || c.Outcome.Event.Key != "no_target" || c.Outcome.Entry != "107" {
		t.Errorf("no opposite structure: target %v outcome %+v", c.Target, c.Outcome)
	}
	// The engulfing bar made the box, so it cannot be tested against it.
	noLevel(t, got, 3, structOB, "box formed by the bar itself")
}

func TestFakeoutFairValueGapEdges(t *testing.T) {
	bars := quietBars(12)
	bars[2] = ohlc(2, "100", "101", "99", "100")
	bars[3] = ohlc(3, "101", "108", "100", "107")
	bars[4] = ohlc(4, "107", "110", "104", "109") // gap 101..104 between bar 2 and bar 4
	for i := 5; i < 12; i++ {
		bars[i] = ohlc(i, "109", "110", "108", "109")
	}
	bars[8] = ohlc(8, "109", "110", "100.5", "103") // under the bottom 101
	got := fakeoutChart(t, chartInput{bars: bars})
	wantCandidate(t, got, 8, structFVG, "bull", "101", "100.4")
	noLevel(t, got, 4, structFVG, "gap confirmed by the bar itself")
}

func TestFakeoutChannelLine(t *testing.T) {
	bars := make([]chartBar, 12)
	for i := range bars {
		bars[i] = ohlc(i, "113", "114", "112", "113")
	}
	// Rising channel: lows 100 at slot 2 and 104 at slot 6 (one per bar), so
	// the lower line is 108 and the upper 118 at slot 10.
	pivots := []autotrader.PivotRow{testPivot("low", "100", 2, 4), testPivot("high", "112", 4, 6), testPivot("low", "104", 6, 8)}
	bars[10] = ohlc(10, "113", "114", "107", "109")
	got := fakeoutChart(t, chartInput{bars: bars, pivots: pivots})
	c := wantCandidate(t, got, 10, structChannel, "bull", "108", "106")
	if exactDecimal(c.Target) != "112" {
		t.Errorf("TP1 %s, want the pivot high 112 below the upper line 118", exactDecimal(c.Target))
	}
	// Before the second low is confirmed there is no channel.
	bars[7] = ohlc(7, "113", "114", "104", "106")
	noLevel(t, fakeoutChart(t, chartInput{bars: bars, pivots: pivots}), 7, structChannel, "channel from a later pivot")
}

func TestFakeoutDrawnTrendLine(t *testing.T) {
	bars := quietBars(12)
	bars[8] = ohlc(8, "109", "110", "107", "109") // the line is at 108 here
	line := savedLine(1, practiceBase.Add(3*time.Hour), predictions.KindTrend, "",
		fixtureAnchorAt(practiceBase, "100"), fixtureAnchorAt(practiceBase.Add(2*time.Hour), "102"))
	run := func(row predictions.LineRow) []fakeoutCandidate {
		return fakeoutChart(t, chartInput{bars: bars, lines: []predictions.LineRow{row}})
	}
	wantCandidate(t, run(line), 8, structDrawn, "bull", "108", "106")

	// Saved as bar 8 opens it counts; saved a second into the bar it does not.
	onOpen := line
	onOpen.CreatedAt = bars[8].At
	wantCandidate(t, run(onOpen), 8, structDrawn, "bull", "108", "106")
	later := line
	later.CreatedAt = bars[8].At.Add(time.Second)
	noLevel(t, run(later), 8, structDrawn, "line saved after the bar opened")

	// A retired line is judged nowhere on the board.
	retired := line
	when := bars[8].End.Add(time.Hour)
	retired.RetiredAt = &when
	noLevel(t, run(retired), 8, structDrawn, "retired line")

	// A replay line saved after the bars is judged from replay_as_of, not from
	// the server save time.
	replay := line
	replay.CreatedAt = practiceBase.Add(9 * time.Hour)
	asOf := bars[8].At
	replay.ReplayAsOf = &asOf
	wantCandidate(t, run(replay), 8, structDrawn, "bull", "108", "106")
	replayLater := replay
	laterAsOf := bars[8].At.Add(time.Second)
	replayLater.ReplayAsOf = &laterAsOf
	noLevel(t, run(replayLater), 8, structDrawn, "replay line after the bar opened")
}

func fixtureAnchorAt(at time.Time, price string) predictions.Anchor {
	return predictions.Anchor{At: at, Price: price}
}

func TestFakeoutPatternLevelsAtTheBar(t *testing.T) {
	point := func(slot int, price int64) chartseries.DiamondPoint {
		return chartseries.DiamondPoint{At: practiceBase.Add(time.Duration(slot) * time.Hour), Price: big.NewRat(price, 1)}
	}
	at := practiceBase.Add(15 * time.Hour)
	base := chartseries.Pattern{State: chartseries.PatWaitingBreakout, FirstAt: practiceBase, FormedAt: practiceBase.Add(10 * time.Hour)}
	pattern := func(kind string, edit func(*chartseries.Pattern)) chartseries.Pattern {
		p := base
		p.Kind = kind
		edit(&p)
		return p
	}
	prices := func(levels []structLevel) string {
		var out string
		for _, l := range levels {
			out += l.Kind + " " + exactDecimal(l.Price) + ";"
		}
		return out
	}
	// A rising upper line 100→110 over slots 0..10 is 115 at slot 15.
	upper := chartseries.DiamondLine{point(0, 100), point(10, 110)}
	lower := chartseries.DiamondLine{point(0, 90), point(10, 100)}
	for _, tc := range []struct {
		name string
		p    chartseries.Pattern
		want string
	}{
		{"triangle edges", pattern(chartseries.PatternRisingWedge, func(p *chartseries.Pattern) {
			p.Lines = &chartseries.LinePatternLevels{Upper: upper, Lower: lower, Apex: practiceBase.Add(40 * time.Hour)}
		}), "pattern_edge 115;pattern_edge 105;"},
		{"past the apex", pattern(chartseries.PatternRisingWedge, func(p *chartseries.Pattern) {
			p.Lines = &chartseries.LinePatternLevels{Upper: upper, Lower: lower, Apex: practiceBase.Add(14 * time.Hour)}
		}), ""},
		{"broken triangle", pattern(chartseries.PatternRisingWedge, func(p *chartseries.Pattern) {
			p.Lines = &chartseries.LinePatternLevels{Upper: upper, Lower: lower}
			p.BreakAt = practiceBase.Add(12 * time.Hour)
		}), ""},
		{"flag edges", pattern(chartseries.PatternFlag, func(p *chartseries.Pattern) {
			p.Continuation = &chartseries.ContinuationLevels{Upper: upper, Lower: lower}
		}), "pattern_edge 115;pattern_edge 105;"},
		{"diamond right edges", pattern(chartseries.PatternDiamondTop, func(p *chartseries.Pattern) {
			p.Diamond = &chartseries.DiamondPriceLevels{UpperRight: upper, LowerRight: lower}
		}), "pattern_edge 115;pattern_edge 105;"},
		{"head and shoulders neckline", pattern(chartseries.PatternHeadAndShoulders, func(p *chartseries.Pattern) {
			p.HeadAndShoulders = &chartseries.HeadAndShouldersLevels{Neckline: upper}
		}), "neckline 115;"},
		{"double neckline", pattern(chartseries.PatternDoubleTop, func(p *chartseries.Pattern) {
			p.Neckline = big.NewRat(88, 1)
		}), "neckline 88;"},
		{"invalid double", pattern(chartseries.PatternDoubleTop, func(p *chartseries.Pattern) {
			p.Neckline, p.State = big.NewRat(88, 1), chartseries.PatInvalid
		}), ""},
		{"rejected cup", pattern(chartseries.PatternCup, func(p *chartseries.Pattern) {
			p.Neckline, p.Rejected = big.NewRat(88, 1), chartseries.PatRejectedV
		}), ""},
		{"formed after the bar", pattern(chartseries.PatternDoubleTop, func(p *chartseries.Pattern) {
			p.Neckline, p.FormedAt = big.NewRat(88, 1), at.Add(time.Hour)
		}), ""},
	} {
		if got := prices(patternStructLevels([]chartseries.Pattern{tc.p}, at, "1h")); got != tc.want {
			t.Errorf("%s: levels %q, want %q", tc.name, got, tc.want)
		}
	}
}

// A double top after a rise, detected from the bars alone, gives its neckline
// to a later bar and to no bar before it formed. A still later close that
// voids the pattern does not take the neckline back from the earlier bar.
func TestFakeoutDetectedNeckline(t *testing.T) {
	var bars []chartBar
	for i, c := range [][3]string{ // high, low, close
		{"62", "60", "61"}, {"66", "62", "65"}, {"72", "66", "71"}, {"70", "65", "66"}, {"68", "63", "67"},
		{"74", "67", "73"}, {"80", "73", "79"}, {"78", "72", "73"}, {"77", "71", "76"}, {"84", "76", "83"},
		{"90", "83", "89"}, {"95", "89", "94"}, {"100", "94", "99"}, {"97", "91", "95"}, {"94", "89", "92"},
		{"92", "88", "90"}, {"96", "90", "95"}, {"99", "94", "98"}, {"101", "96", "100"}, {"100", "95", "98"},
		{"99", "93", "96"}, // the second top is confirmed at this close
		{"96", "90", "92"},
		{"93", "87", "90"}, // under the neckline 88, closing back above it
	} {
		bars = append(bars, ohlc(i, c[2], c[0], c[1], c[2]))
	}
	got := fakeoutChart(t, chartInput{bars: bars})
	wantCandidate(t, got, 22, structNeckline, "bull", "88", "86")
	for _, c := range got {
		if c.Kind == structNeckline && c.At.Before(bars[21].At) {
			t.Errorf("neckline used before the pattern formed: %s", c.At)
		}
	}
	// A close above the second top voids the pattern from the next bar on.
	bars = append(bars, ohlc(23, "90", "104", "89", "103"), ohlc(24, "93", "94", "87", "90"))
	after := fakeoutChart(t, chartInput{bars: bars})
	wantCandidate(t, after, 22, structNeckline, "bull", "88", "86")
	noLevel(t, after, 24, structNeckline, "neckline of a voided pattern")
}

// A range between 100 and 110, detected from the bars alone as a rectangle,
// gives its boundary lines to a later bar.
func TestFakeoutDetectedPatternEdge(t *testing.T) {
	var bars []chartBar
	add := func(high, low, closePrice int) {
		bars = append(bars, ohlc(len(bars), strconv.Itoa(closePrice), strconv.Itoa(high), strconv.Itoa(low), strconv.Itoa(closePrice)))
	}
	for range 4 {
		for _, mid := range []int{105, 107, 109, 107, 105, 103, 101, 103} {
			add(mid+1, mid-1, mid)
		}
	}
	add(103, 99, 101) // under the lower line, closing back above it
	got := fakeoutChart(t, chartInput{bars: bars})
	c := wantCandidate(t, got, 32, structEdge, "bull", "100", "98")
	if !strings.HasPrefix(c.Structure, "박스 ") || !strings.HasSuffix(c.Structure, " 하단") {
		t.Errorf("structure %q", c.Structure)
	}
}

// The tick of a signal is what its own bar could know: a later bar quoted in
// cents does not move the stop, and an earlier one does set it.
func TestFakeoutLaterPrecisionKeepsStop(t *testing.T) {
	bars := quietBars(6)
	bars[5] = ohlc(5, "102", "103", "99", "102")
	pivots := []autotrader.PivotRow{testPivot("low", "100", 1, 3)}
	wantCandidate(t, fakeoutChart(t, chartInput{bars: bars, pivots: pivots}), 5, structPivot, "bull", "100", "98")

	later := append(slices.Clone(bars), ohlc(6, "105", "106", "104.25", "105"))
	wantCandidate(t, fakeoutChart(t, chartInput{bars: later, pivots: pivots}), 5, structPivot, "bull", "100", "98")

	earlier := slices.Clone(bars)
	earlier[2] = ohlc(2, "105", "106", "104.25", "105")
	wantCandidate(t, fakeoutChart(t, chartInput{bars: earlier, pivots: pivots}), 5, structPivot, "bull", "100", "98.99")
}

// An order block's engulfing tolerance is fixed when it forms.
func TestFakeoutLaterPrecisionKeepsOrderBlock(t *testing.T) {
	// 105→100 then 101→106: engulfing while the tick is 1, not while it is 0.01.
	bars := []chartBar{
		ohlc(0, "105", "106", "104", "105"),
		ohlc(1, "105", "106", "99", "100"),
		ohlc(2, "101", "107", "100", "106"),
		ohlc(3, "106", "108", "105", "107"),
		ohlc(4, "102", "103", "99", "102"),
	}
	wantCandidate(t, fakeoutChart(t, chartInput{bars: bars}), 4, structOB, "bull", "100", "98")

	later := append(slices.Clone(bars), ohlc(5, "105", "106", "104.25", "105"))
	wantCandidate(t, fakeoutChart(t, chartInput{bars: later}), 4, structOB, "bull", "100", "98")

	// Cents already quoted when it would form: no block.
	earlier := slices.Clone(bars)
	earlier[0] = ohlc(0, "105", "106", "104.25", "105")
	noLevel(t, fakeoutChart(t, chartInput{bars: earlier}), 4, structOB, "block formed on the finer tick")
}

// The chart's patterns use the two bars before the window to confirm pivots at
// its left edge; the signals use the same series.
func TestFakeoutChartUsesPivotsConfirmedBeforeTheWindow(t *testing.T) {
	now := time.Date(2026, 1, 15, 12, 0, 0, 0, kst)
	from, _ := chartDateWindow(now, chartDays("1h"))
	// A range between 100 and 110 whose first high is the window's first bar.
	mids := []int{105, 107}
	for i := range 20 {
		mids = append(mids, []int{109, 107, 105, 103, 101, 103, 105, 107}[i%8])
	}
	var source practiceChartSource
	add := func(high, low, closePrice int) {
		at := from.Add(time.Duration(len(source)-2) * time.Hour)
		text := strconv.Itoa(closePrice)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: text, High: strconv.Itoa(high), Low: strconv.Itoa(low), Close: text},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	for _, mid := range mids {
		add(mid+1, mid-1, mid)
	}
	add(103, 99, 101) // under the lower line, closing back above it
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(source))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, h, http.MethodGet, chartPath+"1h", false, http.StatusOK)
	// The chart itself draws the range.
	if d := chartJSON(t, page); len(d.Patterns) == 0 {
		t.Fatal("fixture draws no pattern")
	}
	requireText(t, fakeoutSection(t, page), "패턴 경계선 · 박스 ")
}

// A candidate is followed through every later bar, past the 180 bars a saved
// practice record is graded over.
func TestFakeoutOutcomeFollowsEveryLaterBar(t *testing.T) {
	bars := quietBars(208)
	bars[5] = ohlc(5, "102", "103", "99", "102")
	bars[207] = ohlc(207, "105", "106", "97", "105")
	got := fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{
		testPivot("low", "100", 1, 3), testPivot("high", "110", 2, 4)}})
	c := wantCandidate(t, got, 5, structPivot, "bull", "100", "98")
	if text := fakeoutOutcomeText(c.Outcome); text != "손절 · -1.00R" {
		t.Errorf("outcome %q from %+v", text, c.Outcome)
	}
}

// The first candidate can arrive with a poll, so its toggle is on the page
// before there is any.
func TestFakeoutToggleWithoutCandidates(t *testing.T) {
	at := practiceBase
	source := practiceChartSource{{
		Row: chartseries.Row{At: at, Venue: "upbit", Open: "105", High: "106", Low: "104", Close: "105"},
		End: at.Add(time.Hour), Complete: true,
	}}
	nowFunc = func() time.Time { return at.Add(2 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(source))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, h, http.MethodGet, chartPath+"1h", false, http.StatusOK)
	if len(chartJSON(t, page).Fakeouts) != 0 || strings.Contains(page, `aria-label="거짓 돌파 후보"`) {
		t.Fatal("fixture has a candidate")
	}
	requireText(t, page, `class="chart-fakeout-toggle"`)
}

// randomWalk is a reproducible series that gives pivots, boxes, gaps and
// patterns.
func randomWalk(seed int64, n int) []chartBar {
	r := rand.New(rand.NewSource(seed))
	bars := make([]chartBar, n)
	price := 10000
	for i := range bars {
		open := price
		closePrice := open + r.Intn(201) - 100
		high, low := max(open, closePrice)+r.Intn(60), min(open, closePrice)-r.Intn(60)
		price = closePrice
		bars[i] = ohlc(i, strconv.Itoa(open), strconv.Itoa(high), strconv.Itoa(low), strconv.Itoa(closePrice))
	}
	return bars
}

// What a bar is tested against does not depend on later bars: the candidates of
// a shorter series are the candidates the longer one gives for the same bars.
func TestFakeoutCandidatesDoNotRepaint(t *testing.T) {
	const n, cut = 180, 120
	signature := func(all []fakeoutCandidate, before time.Time) []string {
		var out []string
		for _, c := range all {
			if c.At.Before(before) {
				target := "—"
				if c.Target != nil {
					target = exactDecimal(c.Target)
				}
				out = append(out, fmt.Sprintf("%d %s %s %s stop %s tp %s", c.At.Unix(), c.Direction, c.Kind,
					exactDecimal(c.Level), exactDecimal(c.Stop), target))
			}
		}
		return out
	}
	kinds := map[string]int{}
	for seed := int64(1); seed <= 3; seed++ {
		bars := randomWalk(seed, n)
		build := func(bars []chartBar) []fakeoutCandidate {
			q, series := practiceSeries("upbit", "1h", "", bars)
			pivots := chartPivotRows(chartseries.Detect(q, series).Pivots, "KRW")
			return fakeoutChart(t, chartInput{bars: bars, pivots: pivots})
		}
		full, short := build(bars), build(bars[:cut])
		for _, c := range full {
			kinds[c.Kind]++
		}
		want, got := signature(full, bars[cut].At), signature(short, bars[cut].At)
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d: %d candidates from %d bars, %d from %d bars", seed, len(got), cut, len(want), n)
		}
	}
	for _, kind := range []string{structPivot, structOB, structFVG, structNeckline, structEdge, structChannel} {
		if kinds[kind] == 0 {
			t.Errorf("the walk gave no %s candidate: %v", kind, kinds)
		}
	}
}

// fakeoutBars make a confirmed pivot low at 100 and a bear trap under it at
// slot 5. Slot 7 does the same while it is still open.
func fakeoutBars() practiceChartSource {
	var source practiceChartSource
	for i, c := range [][4]string{ // open, high, low, close
		{"105", "106", "104", "105"}, {"105", "106", "103", "104"}, {"104", "104", "100", "101"},
		{"103", "106", "103", "105"}, {"105", "107", "104", "106"}, {"106", "106", "99", "102"},
		{"103", "105", "102", "104"}, {"104", "106", "99", "103"},
	} {
		at := practiceBase.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: c[0], High: c[1], Low: c[2], Close: c[3]},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	return source
}

// fakeoutServer serves fakeoutBars as of a quarter into slot 7.
func fakeoutServer(t *testing.T, opts ...Option) http.Handler {
	t.Helper()
	nowFunc = func() time.Time { return practiceBase.Add(7*time.Hour + 15*time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, append([]Option{WithChart(fakeoutBars())}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com")
}

func TestFakeoutChartPage(t *testing.T) {
	lines := &memLines{}
	h := fakeoutServer(t, WithChartLines(lines))
	page := request(t, h, http.MethodGet, chartPath+"1h", false, http.StatusOK)
	// Slot 5 takes back the pivot low and both edges of the order block; the
	// open slot 7 is not marked.
	d := chartJSON(t, page)
	if len(d.Fakeouts) != 2 {
		t.Fatalf("markers = %+v", d.Fakeouts)
	}
	for i, bull := range []bool{true, false} {
		if m := d.Fakeouts[i]; m.T != practiceSlot(5) || m.Bull != bull {
			t.Errorf("marker %d = %+v", i, m)
		}
	}
	requireText(t, page, `class="chart-fakeout-toggle"`)
	rows := fakeoutSection(t, page)
	// Long: entry at slot 6's open, stop a tick under the wick, no level above.
	long := tableRow(t, rows, `data-fakeout="bull"`)
	requireText(t, long, "하락 함정 · 롱", "저점 피벗", "상승 OB", "<td>103</td><td>98</td>", "목표 구조 없음 · 판정 안 함")
	// Short: TP1 is the pivot low below the close; (103−100)/(107−103).
	short := tableRow(t, rows, `data-fakeout="bear"`)
	requireText(t, short, "상승 함정 · 숏", "상승 OB", "<td>103</td><td>107</td>", "<td>0.75</td>", "관찰 중")
	rejectText(t, rows, "%", "승률", "적중률", "확률")
	requireText(t, request(t, h, http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h", false, http.StatusOK), `"fakeouts":[{"t":`)

	// A line saved before slot 5 opened changes the answer at once.
	lines.rows = append(lines.rows, savedLine(1, practiceBase.Add(time.Hour), predictions.KindHorizontal, "지지",
		fixtureAnchorAt(practiceBase, "101")))
	rows = fakeoutSection(t, request(t, h, http.MethodGet, chartPath+"1h", false, http.StatusOK))
	requireText(t, rows, "지지")
}

// Every marked bar has its details on the chart page: the newest ten in the
// table, the rest behind an expander.
func TestFakeoutChartPageListsEveryMarkedCandidate(t *testing.T) {
	source := fakeoutBars()[:5]
	for i := 5; i < 20; i++ {
		at := practiceBase.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: "102", High: "103", Low: "99", Close: "102"},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	nowFunc = func() time.Time { return practiceBase.Add(20*time.Hour + 15*time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(source))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, h, http.MethodGet, chartPath+"1h", false, http.StatusOK)
	marked := len(chartJSON(t, page).Fakeouts)
	if marked <= fakeoutChartRows {
		t.Fatalf("fixture marks only %d", marked)
	}
	rows := fakeoutSection(t, page)
	// Its own class: the poll tells it apart from the line list's expander.
	newest, older, found := strings.Cut(rows, `<details class="chart-fakeout-more"><summary>`)
	if !found || !strings.HasPrefix(older, "나머지 "+strconv.Itoa(marked-fakeoutChartRows)+"건 펼치기</summary>") {
		t.Fatalf("no expander for %d older candidates", marked-fakeoutChartRows)
	}
	if a, b := strings.Count(newest, `data-fakeout="`), strings.Count(older, `data-fakeout="`); a != fakeoutChartRows || a+b != marked {
		t.Errorf("rows %d + %d for %d markers", a, b, marked)
	}
}

func fakeoutSection(t *testing.T, body string) string {
	t.Helper()
	_, after, found := strings.Cut(body, `aria-label="거짓 돌파 후보">`)
	if !found {
		t.Fatalf("no candidate section")
	}
	out, _, _ := strings.Cut(after, `<p class="muted chart-note">`)
	return out
}

// tableRow cuts the table row that carries marker.
func tableRow(t *testing.T, section, marker string) string {
	t.Helper()
	_, after, found := strings.Cut(section, marker)
	if !found {
		t.Fatalf("no row %s", marker)
	}
	out, _, _ := strings.Cut(after, "</tr>")
	return out
}
