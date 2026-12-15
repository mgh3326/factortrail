package board

import (
	"fmt"
	"math/big"
	"math/rand"
	"slices"
	"strconv"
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
func fakeoutChart(t *testing.T, in chartInput, lines []predictions.LineRow) []fakeoutCandidate {
	t.Helper()
	in.continuous, in.step, in.tf = true, time.Hour, "1h"
	if in.now.IsZero() {
		in.now = in.bars[len(in.bars)-1].End
	}
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	buildChartData(v, in)
	return detectFakeouts(v.Data, in, lines, 0)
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
	got := fakeoutChart(t, chartInput{bars: bars, pivots: pivots}, nil)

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
	short := wantCandidate(t, got, 8, structPivot, "bear", "110", "112")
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
	closed := fakeoutChart(t, chartInput{bars: bars, pivots: pivots}, nil)
	wantCandidate(t, closed, 7, structPivot, "bull", "100", "98")

	// The same prices while the bar is still open, partly covered or unknown.
	open := fakeoutChart(t, chartInput{bars: bars, pivots: pivots, now: bars[7].End.Add(-time.Second)}, nil)
	noLevel(t, open, 7, structPivot, "candidate on an unclosed bar")
	for name, edit := range map[string]func(*chartBar){
		"partial":     func(b *chartBar) { b.Partial = true },
		"unknown":     func(b *chartBar) { b.Known = false },
		"no end time": func(b *chartBar) { b.End = time.Time{} },
	} {
		changed := slices.Clone(bars)
		edit(&changed[7])
		in := chartInput{bars: changed, pivots: pivots, now: bars[7].End}
		noLevel(t, fakeoutChart(t, in, nil), 7, structPivot, "candidate on a "+name+" bar")
	}
}

func TestFakeoutIgnoresLaterPivot(t *testing.T) {
	bars := quietBars(10)
	bars[6] = ohlc(6, "105", "106", "99", "102")
	// Confirmed as bar 6 opens: known before it. One hour later: not.
	known := fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{testPivot("low", "100", 1, 6)}}, nil)
	wantCandidate(t, known, 6, structPivot, "bull", "100", "98")
	later := fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{testPivot("low", "100", 1, 7)}}, nil)
	noLevel(t, later, 6, structPivot, "pivot confirmed after the bar opened")
	provisional := testPivot("low", "100", 1, 4)
	provisional.Provisional = true
	noLevel(t, fakeoutChart(t, chartInput{bars: bars, pivots: []autotrader.PivotRow{provisional}}, nil), 6, structPivot, "provisional pivot")
}

func TestFakeoutOrderBlockEdges(t *testing.T) {
	bars := quietBars(12)
	bars[2] = ohlc(2, "105", "106", "99", "100") // bearish body 100..105
	bars[3] = ohlc(3, "100", "108", "99", "107") // engulfs it: the box exists at its close
	for i := 4; i < 12; i++ {
		bars[i] = ohlc(i, "107", "108", "106", "107")
	}
	bars[8] = ohlc(8, "107", "108", "99.5", "101") // under the box bottom 100
	got := fakeoutChart(t, chartInput{bars: bars}, nil)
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
	got := fakeoutChart(t, chartInput{bars: bars}, nil)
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
	got := fakeoutChart(t, chartInput{bars: bars, pivots: pivots}, nil)
	c := wantCandidate(t, got, 10, structChannel, "bull", "108", "106")
	if exactDecimal(c.Target) != "112" {
		t.Errorf("TP1 %s, want the pivot high 112 below the upper line 118", exactDecimal(c.Target))
	}
	// Before the second low is confirmed there is no channel.
	bars[7] = ohlc(7, "113", "114", "104", "106")
	noLevel(t, fakeoutChart(t, chartInput{bars: bars, pivots: pivots}, nil), 7, structChannel, "channel from a later pivot")
}

func TestFakeoutDrawnTrendLine(t *testing.T) {
	bars := quietBars(12)
	bars[8] = ohlc(8, "109", "110", "107", "109") // the line is at 108 here
	line := savedLine(1, practiceBase.Add(3*time.Hour), predictions.KindTrend, "",
		fixtureAnchorAt(practiceBase, "100"), fixtureAnchorAt(practiceBase.Add(2*time.Hour), "102"))
	run := func(row predictions.LineRow) []fakeoutCandidate {
		return fakeoutChart(t, chartInput{bars: bars}, []predictions.LineRow{row})
	}
	wantCandidate(t, run(line), 8, structDrawn, "bull", "108", "106")

	// Saved as bar 8 opens it counts; saved a second into the bar it does not.
	onOpen := line
	onOpen.CreatedAt = bars[8].At
	wantCandidate(t, run(onOpen), 8, structDrawn, "bull", "108", "106")
	later := line
	later.CreatedAt = bars[8].At.Add(time.Second)
	noLevel(t, run(later), 8, structDrawn, "line saved after the bar opened")

	// A line retired later still existed for this bar; one retired by the open did not.
	retired := line
	after, before := bars[8].At.Add(time.Second), bars[8].At
	retired.RetiredAt = &after
	wantCandidate(t, run(retired), 8, structDrawn, "bull", "108", "106")
	retired.RetiredAt = &before
	noLevel(t, run(retired), 8, structDrawn, "line retired before the bar opened")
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
// to a later bar and to no bar before it formed.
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
	got := fakeoutChart(t, chartInput{bars: bars}, nil)
	wantCandidate(t, got, 22, structNeckline, "bull", "88", "86")
	for _, c := range got {
		if c.Kind == structNeckline && c.At.Before(bars[21].At) {
			t.Errorf("neckline used before the pattern formed: %s", c.At)
		}
	}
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
			q, series := practiceSeries("upbit", "1h", bars)
			pivots := chartPivotRows(chartseries.Detect(q, series).Pivots, "KRW")
			return fakeoutChart(t, chartInput{bars: bars, pivots: pivots}, nil)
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
	for _, kind := range []string{structPivot, structOB, structFVG, structNeckline, structChannel} {
		if kinds[kind] == 0 {
			t.Errorf("the walk gave no %s candidate: %v", kind, kinds)
		}
	}
}
