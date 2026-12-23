package board

import (
	"context"
	"encoding/json"
	"math/big"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
)

// patternFixtures returns matching chart bars and chartseries bars for a
// double top: H1 100 at slot 2, neckline 88 at slot 5, H2 101 at slot 8.
func patternFixtures(t *testing.T) ([]chartBar, []chartseries.Bar, []chartseries.Pivot) {
	t.Helper()
	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	candles := [][4]string{ // high, low, close, volume
		{"90", "88", "89", "1"}, {"95", "89", "94", "1"}, {"100", "94", "99", "1"},
		{"97", "91", "95", "1"}, {"94", "89", "92", "1"}, {"92", "88", "90", "1"},
		{"96", "90", "95", "1"}, {"99", "94", "98", "1"}, {"101", "96", "100", "1"},
		{"100", "95", "98", "1"}, {"99", "93", "96", "1"}, {"98", "91", "95", "1"},
	}
	bars := make([]chartBar, 0, len(candles))
	series := make([]chartseries.Bar, 0, len(candles))
	for i, c := range candles {
		at := base.Add(time.Duration(i) * time.Hour)
		end := at.Add(time.Hour)
		bars = append(bars, chartBar{At: at, End: end, Known: true,
			OpenS: "1", HighS: c[0], LowS: c[1], CloseS: c[2], VolumeS: c[3]})
		series = append(series, chartseries.Bar{
			Row:      chartseries.Row{At: at, High: c[0], Low: c[1], Close: c[2], Volume: c[3], Venue: "upbit"},
			End:      end,
			Complete: true,
		})
	}
	pivots := []chartseries.Pivot{
		{Kind: "high", Price: "100", Venue: "upbit", At: base.Add(2 * time.Hour), ConfirmedAt: base.Add(5 * time.Hour)},
		{Kind: "low", Price: "88", Venue: "upbit", At: base.Add(5 * time.Hour), ConfirmedAt: base.Add(8 * time.Hour)},
		{Kind: "high", Price: "101", Venue: "upbit", At: base.Add(8 * time.Hour), ConfirmedAt: base.Add(11 * time.Hour)},
	}
	return bars, series, pivots
}

func TestChartPatternOverlayAndRows(t *testing.T) {
	bars, series, pivots := patternFixtures(t)
	base := bars[0].At
	lead := [][3]string{{"high", "70", "66"}, {"low", "68", "60"}, {"high", "80", "76"}, {"low", "79", "75"}}
	var leadBars []chartBar
	var leadSeries []chartseries.Bar
	for i, p := range lead {
		at := base.Add(time.Duration(i-len(lead)) * time.Hour)
		end := at.Add(time.Hour)
		price := p[1]
		if p[0] == "low" {
			price = p[2]
		}
		pivots = append(pivots, chartseries.Pivot{Kind: p[0], Price: price, Venue: "upbit", At: at, ConfirmedAt: end.Add(2 * time.Hour)})
		leadSeries = append(leadSeries, chartseries.Bar{Row: chartseries.Row{At: at, Open: price, High: p[1], Low: p[2], Close: price, Venue: "upbit"}, End: end, Complete: true})
		leadBars = append(leadBars, chartBar{At: at, End: end, Known: true, OpenS: price, HighS: p[1], LowS: p[2], CloseS: price})
	}
	bars, series = append(leadBars, bars...), append(leadSeries, series...)
	pats := chartseries.DetectPatterns(bars[len(bars)-1].End, series, pivots)
	v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
	buildChartData(v, chartInput{bars: bars, patterns: pats,
		continuous: true, step: time.Hour, tf: "1h", now: bars[len(bars)-1].End})
	if len(v.Data.Patterns) != 2 {
		t.Fatalf("patterns = %+v, want the double top and the rejected cup on its rims", v.Data.Patterns)
	}
	var j jPattern
	for _, p := range v.Data.Patterns {
		if p.Kind == chartseries.PatternDoubleTop {
			j = p
		}
	}
	if j.Kind != chartseries.PatternDoubleTop || j.State != chartseries.PatForming || j.Rule != chartseries.PatternRule {
		t.Fatalf("pattern = %+v", j)
	}
	if j.Neck != "88" || j.NeckT != base.Add(5*time.Hour).Unix() || j.ToT != base.Add(11*time.Hour).Unix() {
		t.Errorf("neckline %s from %d to %d, want 88 over slots 5..11", j.Neck, j.NeckT, j.ToT)
	}
	// The formed badge sits at the confirmation bar of the second high.
	if j.BadgeT != base.Add(10*time.Hour).Unix() {
		t.Errorf("badge at %d, want the slot-10 bar %d", j.BadgeT, base.Add(10*time.Hour).Unix())
	}
	if len(v.PatternRows) != 2 || v.PatternRows[0].Kind != "이중 천장" {
		t.Fatalf("rows = %+v, want the double top first (newest anchor)", v.PatternRows)
	}
	row := v.PatternRows[0]
	if row.Kind != "이중 천장" || row.State != "형성 중(넥라인 미접촉)" || row.Neck != "88" {
		t.Fatalf("row = %+v", row)
	}
	if row.Anchors != "고점 100 · 저점 88 · 고점 101" {
		t.Errorf("anchors %q, want the three pivots", row.Anchors)
	}
	if !strings.Contains(row.Flags, "판단 보류") || len(j.DoubleBands) != 2 || j.DoubleBands[0].Label != "?" {
		t.Errorf("double classification row = %+v, bands = %+v", row, j.DoubleBands)
	}
	wantRR := rrLevels{Side: "short", Stop: "101.13", Target: "81.5", Target2: "75"}
	if j.listLevels != wantRR {
		t.Errorf("list risk/reward = %+v, want %+v", j.listLevels, wantRR)
	}
	wantRR.Entry = "88"
	if j.rr != wantRR || j.StopY != 101.13 || j.MinY != 81.5 || j.MaxY != 75 {
		t.Errorf("chart risk/reward = %+v, stop and targets = %v %v %v", j.rr, j.StopY, j.MinY, j.MaxY)
	}

	t.Run("invalidated retest display", func(t *testing.T) {
		for i, candle := range [][3]string{{"92", "85", "86"}, {"104", "86", "103"}} {
			at := base.Add(time.Duration(12+i) * time.Hour)
			bars = append(bars, chartBar{At: at, End: at.Add(time.Hour), Known: true,
				OpenS: candle[2], HighS: candle[0], LowS: candle[1], CloseS: candle[2]})
			series = append(series, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit",
				Open: candle[2], High: candle[0], Low: candle[1], Close: candle[2]},
				End: at.Add(time.Hour), Complete: true})
		}
		now := bars[len(bars)-1].End
		pats := chartseries.DetectPatterns(now, series, pivots)
		v := &chartView{Market: "upbit", Symbol: "KRW-BTC", TF: "1h"}
		buildChartData(v, chartInput{bars: bars, patterns: pats, continuous: true, step: time.Hour, tf: "1h", now: now})
		for _, p := range v.Data.Patterns {
			if p.Kind == chartseries.PatternDoubleTop {
				if p.State != chartseries.PatInvalid || p.Retest != "unfilled" {
					t.Errorf("overlay state = %s, retest = %s", p.State, p.Retest)
				}
				requireText(t, p.Title, "리테스트 미충족")
				requireText(t, v.PatternRows[0].Flags, "리테스트 미충족")
				return
			}
		}
		t.Fatal("double top is missing from the chart")
	})

}

func TestDiamondChartOverlayAndCandidatesRoute(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	bars, _, _ := patternFixtures(t)
	base, now := bars[0].At, bars[len(bars)-1].End
	point := func(slot int, price int64) chartseries.DiamondPoint {
		return chartseries.DiamondPoint{At: base.Add(time.Duration(slot) * time.Hour), Price: big.NewRat(price, 1)}
	}
	highs := [3]chartseries.DiamondPoint{point(1, 100), point(3, 120), point(5, 110)}
	lows := [3]chartseries.DiamondPoint{point(2, 90), point(4, 80), point(6, 85)}
	for i := range bars {
		bars[i].Follows = i > 0
	}
	scan := patternScan{ReadAt: now}
	for _, kind := range []string{chartseries.PatternDiamondTop, chartseries.PatternDiamondBottom} {
		levels, ok := chartseries.DiamondLevels(highs, lows, big.NewRat(98, 1))
		if !ok {
			t.Fatal("invalid diamond fixture")
		}
		p := chartseries.Pattern{
			Kind: kind, Rule: chartseries.PatternRule, State: chartseries.PatBrokenUp,
			FirstAt: highs[0].At, FormedAt: bars[8].End, Diamond: &levels,
			BreakAt: bars[9].At, BreakUp: true, StateAt: bars[9].At, PullbackAt: bars[10].At,
		}
		v := &chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
		buildChartData(v, chartInput{bars: bars, patterns: []chartseries.Pattern{p},
			continuous: true, step: time.Hour, tf: "1h", now: now})
		overlay := v.Data.Patterns[0]
		if len(overlay.Boundaries) != 4 || overlay.BreakT != p.BreakAt.Unix() ||
			overlay.Boundaries[0][0] != (jDiamondPoint{highs[0].At.Unix(), 100}) ||
			overlay.Boundaries[3][1] != (jDiamondPoint{lows[2].At.Unix(), 85}) {
			t.Fatalf("overlay = %+v", overlay)
		}
		candidates, dropped := openPatterns(v.Data, patternCandidate{Market: v.Market, Symbol: v.Symbol, TF: v.TF}, newestPatternClose(v.Data, now), now)
		if len(candidates) != 1 || dropped != 0 {
			t.Fatalf("candidates = %v, dropped = %d", candidates, dropped)
		}
		scan.Patterns = append(scan.Patterns, candidates...)
	}
	group := patternGroup{"binance", "1h"}
	if _, err := srv.patterns.scans.Get(context.Background(), group, func(context.Context) (patternScan, error) { return scan, nil }); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, want, other string }{
		{chartseries.PatternDiamondTop, "다이아몬드 천장", "다이아몬드 바닥"},
		{chartseries.PatternDiamondBottom, "다이아몬드 바닥", "다이아몬드 천장"},
	} {
		body := request(t, h, "GET", "/patterns?market=binance&tf=1h&state=active&kind="+tc.kind, false, 200)
		rows := section(t, body, "패턴 후보")
		for _, want := range []string{tc.want, "상단 종가 돌파", "목표 138", "꼭지점 손절 80", "스윙 손절 85", "경계선 되돌림"} {
			if !strings.Contains(rows, want) {
				t.Errorf("%s: missing %q", tc.kind, want)
			}
		}
		if strings.Contains(rows, tc.other) {
			t.Errorf("%s: filter included %q", tc.kind, tc.other)
		}
	}
}

func TestLinePatternChartOverlayAndCandidatesRoute(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	bars, _, _ := patternFixtures(t)
	base, now := bars[0].At, bars[len(bars)-1].End
	for i := range bars {
		bars[i].Follows = i > 0
	}
	point := func(slot int, price int64) chartseries.DiamondPoint {
		return chartseries.DiamondPoint{At: base.Add(time.Duration(slot) * time.Hour), Price: big.NewRat(price, 1)}
	}
	scan := patternScan{ReadAt: now}
	for _, tc := range []struct {
		kind, name, bias string
		up               bool
	}{
		{chartseries.PatternAscendingTriangle, "상승 삼각형", "up", true},
		{chartseries.PatternDescendingTriangle, "하락 삼각형", "down", false},
		{chartseries.PatternSymmetricalTriangle, "대칭 삼각형", "neutral", true},
		{chartseries.PatternRisingWedge, "상승 쐐기", "down", false},
		{chartseries.PatternFallingWedge, "하락 쐐기", "up", true},
		{chartseries.PatternRectangle, "박스", "neutral", true},
	} {
		p := chartseries.Pattern{
			Kind: tc.kind, Rule: chartseries.PatternRule, State: chartseries.PatBrokenUp,
			FirstAt: bars[1].At, SecondAt: bars[5].At, FormedAt: bars[8].End,
			BreakAt: bars[9].At, StateAt: bars[9].At, PullbackAt: bars[10].At,
			BreakUp: tc.up,
			Lines: &chartseries.LinePatternLevels{
				Upper:  chartseries.DiamondLine{point(1, 100), point(5, 100)},
				Lower:  chartseries.DiamondLine{point(2, 90), point(4, 90)},
				Height: big.NewRat(10, 1), Target: big.NewRat(110, 1), Apex: base.Add(20 * time.Hour),
				PivotStop: big.NewRat(90, 1), LineStop: big.NewRat(95, 1),
				Bias: tc.bias, BreakWithBias: tc.bias != "neutral" && ((tc.bias == "up") == tc.up),
			},
		}
		if !tc.up {
			p.State = chartseries.PatBrokenDown
		}
		v := &chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
		buildChartData(v, chartInput{bars: bars, patterns: []chartseries.Pattern{p},
			continuous: true, step: time.Hour, tf: "1h", now: now})
		overlay := v.Data.Patterns[0]
		if len(overlay.Boundaries) != 2 || overlay.BreakT != p.BreakAt.Unix() {
			t.Fatalf("%s overlay = %+v", tc.kind, overlay)
		}
		for _, want := range []string{"목표 110", "피벗 손절 90", "반대선 손절 95"} {
			if !strings.Contains(overlay.reversalLevels, want) {
				t.Errorf("%s levels %q missing %q", tc.kind, overlay.reversalLevels, want)
			}
		}
		for _, want := range []string{"돌파", "편향", "경계선 되돌림"} {
			if !strings.Contains(overlay.reversalFlags, want) {
				t.Errorf("%s flags %q missing %q", tc.kind, overlay.reversalFlags, want)
			}
		}
		if row := v.PatternRows[0]; row.Kind != tc.name || !strings.HasPrefix(row.Anchors, "상단 ") {
			t.Errorf("%s row = %+v", tc.kind, row)
		}
		candidates, dropped := openPatterns(v.Data, patternCandidate{Market: v.Market, Symbol: v.Symbol, TF: v.TF}, newestPatternClose(v.Data, now), now)
		if len(candidates) != 1 || dropped != 0 {
			t.Fatalf("%s candidates = %v, dropped = %d", tc.kind, candidates, dropped)
		}
		scan.Patterns = append(scan.Patterns, candidates...)
	}
	group := patternGroup{"binance", "1h"}
	if _, err := srv.patterns.scans.Get(context.Background(), group, func(context.Context) (patternScan, error) { return scan, nil }); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, name string }{
		{chartseries.PatternAscendingTriangle, "상승 삼각형"},
		{chartseries.PatternDescendingTriangle, "하락 삼각형"},
		{chartseries.PatternSymmetricalTriangle, "대칭 삼각형"},
		{chartseries.PatternRisingWedge, "상승 쐐기"},
		{chartseries.PatternFallingWedge, "하락 쐐기"},
		{chartseries.PatternRectangle, "박스"},
	} {
		body := request(t, h, "GET", "/patterns?market=binance&tf=1h&state=active&kind="+tc.kind, false, 200)
		rows := section(t, body, "패턴 후보")
		for _, want := range []string{tc.name, "목표 110", "피벗 손절 90", "반대선 손절 95", "경계선 되돌림"} {
			if !strings.Contains(rows, want) {
				t.Errorf("%s: missing %q", tc.kind, want)
			}
		}
	}
}

func TestHeadAndShouldersChartOverlayAndCandidatesRoute(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	bars, _, _ := patternFixtures(t)
	now := bars[len(bars)-1].End
	for i := range bars {
		bars[i].Follows = i > 0
	}
	scan := patternScan{ReadAt: now}
	cases := []struct {
		kind, name, state, target, shoulder, head string
		inverse                                   bool
	}{
		{chartseries.PatternHeadAndShoulders, "머리어깨", chartseries.PatBrokenDown, "70", "110", "120", false},
		{chartseries.PatternInverseHeadAndShoulders, "역머리어깨", chartseries.PatBrokenUp, "140", "100", "90", true},
	}
	for _, tc := range cases {
		point := func(slot int, price int64) chartseries.DiamondPoint {
			if tc.inverse {
				price = 210 - price
			}
			return chartseries.DiamondPoint{At: bars[slot].At, Price: big.NewRat(price, 1)}
		}
		left, head, right := point(1, 109), point(3, 120), point(5, 110)
		p := chartseries.Pattern{
			Kind: tc.kind, Rule: chartseries.PatternRule, State: tc.state, BreakUp: tc.inverse,
			FirstAt: left.At, MiddleAt: head.At, SecondAt: right.At,
			First: left.Price, Middle: head.Price, Second: right.Price,
			FormedAt: bars[8].End, BreakAt: bars[9].At, StateAt: bars[9].At, PullbackAt: bars[10].At,
			HeadAndShoulders: &chartseries.HeadAndShouldersLevels{
				Neckline: chartseries.DiamondLine{point(2, 82), point(4, 86)},
				Height:   big.NewRat(36, 1), Target: point(9, 70).Price,
				ShoulderStop: right.Price, HeadStop: head.Price,
			},
		}
		v := &chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
		buildChartData(v, chartInput{bars: bars, patterns: []chartseries.Pattern{p},
			continuous: true, step: time.Hour, tf: "1h", now: now})
		overlay := v.Data.Patterns[0]
		neckStart, neckEnd := point(2, 82), point(9, 96)
		rightNeck := point(4, 86)
		// The neckline runs slot by slot from the first anchor to the
		// breakout: 4 outline boundaries plus 7 neckline segments (slots 2..9).
		jp := func(dp chartseries.DiamondPoint) jDiamondPoint {
			return jDiamondPoint{dp.At.Unix(), ratFloat(dp.Price)}
		}
		outline := [][2]jDiamondPoint{
			{jp(left), jp(neckStart)},
			{jp(neckStart), jp(head)},
			{jp(head), jp(rightNeck)},
			{jp(rightNeck), jp(right)},
		}
		if len(overlay.Boundaries) != 11 || overlay.BreakT != p.BreakAt.Unix() ||
			overlay.neckline.Cmp(p.HeadAndShoulders.Neckline.PriceAt(p.BreakAt)) != 0 {
			t.Fatalf("overlay = %+v", overlay)
		}
		for i, want := range outline {
			if overlay.Boundaries[i] != want {
				t.Fatalf("outline boundary %d = %+v, want %+v", i, overlay.Boundaries[i], want)
			}
		}
		for slot := 2; slot < 9; slot++ {
			want := [2]jDiamondPoint{
				{bars[slot].At.Unix(), ratFloat(p.HeadAndShoulders.Neckline.PriceAt(bars[slot].At))},
				{bars[slot+1].At.Unix(), ratFloat(p.HeadAndShoulders.Neckline.PriceAt(bars[slot+1].At))},
			}
			if overlay.Boundaries[4+slot-2] != want {
				t.Fatalf("neckline segment at slot %d = %+v, want %+v", slot, overlay.Boundaries[4+slot-2], want)
			}
		}
		if overlay.Boundaries[4][0] != jp(neckStart) || overlay.Boundaries[10][1] != jp(neckEnd) {
			t.Fatalf("neckline ends = %+v .. %+v, want %+v .. %+v",
				overlay.Boundaries[4][0], overlay.Boundaries[10][1], jp(neckStart), jp(neckEnd))
		}
		candidates, dropped := openPatterns(v.Data, patternCandidate{Market: v.Market, Symbol: v.Symbol, TF: v.TF}, newestPatternClose(v.Data, now), now)
		if len(candidates) != 1 || dropped != 0 {
			t.Fatalf("candidates = %v, dropped = %d", candidates, dropped)
		}
		scan.Patterns = append(scan.Patterns, candidates...)
	}
	group := patternGroup{"binance", "1h"}
	if _, err := srv.patterns.scans.Get(context.Background(), group, func(context.Context) (patternScan, error) { return scan, nil }); err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		body := request(t, h, "GET", "/patterns?market=binance&tf=1h&state=active&kind="+tc.kind, false, 200)
		rows := section(t, body, "패턴 후보")
		for _, want := range []string{tc.name, patStateText[tc.state], "목표 " + tc.target,
			"오른쪽 어깨 손절 " + tc.shoulder, "머리 손절 " + tc.head, "넥라인 되돌림"} {
			if !strings.Contains(rows, want) {
				t.Errorf("%s: missing %q", tc.kind, want)
			}
		}
	}
}

func TestHeadAndShouldersDailyNecklineFollowsChartSlots(t *testing.T) {
	// Daily bars skip the Dec 5-6 weekend and the Dec 8 weekday holiday.
	days := []time.Time{
		time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 9, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 10, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
	}
	bars := make([]chartBar, len(days))
	for i, day := range days {
		bars[i] = chartBar{At: day, End: day.Add(24 * time.Hour), Known: true,
			OpenS: "100", HighS: "110", LowS: "90", CloseS: "100", VolumeS: "1"}
	}
	rat := func(v int64) *big.Rat { return big.NewRat(v, 1) }
	neckline := chartseries.DiamondLine{
		{At: days[1], Price: rat(100)},
		{At: days[4], Price: rat(130)},
	}
	p := chartseries.Pattern{
		Kind: chartseries.PatternHeadAndShoulders, Rule: chartseries.PatternRule, State: chartseries.PatBrokenDown,
		FirstAt: days[0], MiddleAt: days[3], SecondAt: days[5],
		First: rat(115), Middle: rat(140), Second: rat(118),
		FormedAt: bars[6].End, BreakAt: days[7], StateAt: days[7],
		HeadAndShoulders: &chartseries.HeadAndShouldersLevels{
			Neckline: neckline, Height: rat(25), Target: rat(120),
			ShoulderStop: rat(118), HeadStop: rat(140),
		},
	}
	v := &chartView{Market: "kr", Symbol: "005930", TF: "1d"}
	buildChartData(v, chartInput{bars: bars, patterns: []chartseries.Pattern{p},
		continuous: false, step: 24 * time.Hour, tf: "1d", now: bars[7].End})
	overlay := v.Data.Patterns[0]
	neck := overlay.Boundaries[4:]
	if len(neck) != 6 {
		t.Fatalf("neckline boundaries = %+v, want 6 segments for the 7 slots 1..7", neck)
	}
	var points []jDiamondPoint
	for i, seg := range neck {
		if i == 0 {
			points = append(points, seg[0])
		} else if seg[0] != points[len(points)-1] {
			t.Fatalf("segment %d starts at %+v, previous ended at %+v", i, seg[0], points[len(points)-1])
		}
		points = append(points, seg[1])
	}
	if len(points) != 7 {
		t.Fatalf("neckline points = %+v, want one per slot 1..7", points)
	}
	for i, slot := range []int{1, 2, 3, 4, 5, 6, 7} {
		at := days[slot]
		want := jDiamondPoint{at.Unix(), ratFloat(neckline.PriceAt(at))}
		if points[i] != want {
			t.Errorf("neckline point at slot %d (%s) = %+v, want %+v", slot, at.Format("2006-01-02"), points[i], want)
		}
	}
	seen := map[int64]bool{}
	for _, point := range points {
		seen[point.Time] = true
	}
	if !seen[days[4].Unix()] || !seen[days[7].Unix()] {
		t.Errorf("neckline points %+v miss the second anchor %s or the breakout bar %s",
			points, days[4].Format("2006-01-02"), days[7].Format("2006-01-02"))
	}
}

func TestContinuationChartOverlayAndCandidatesRoute(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	bars, _, _ := patternFixtures(t)
	now := bars[len(bars)-1].End
	for i := range bars {
		bars[i].Follows = i > 0
	}
	point := func(slot int, price int64) chartseries.DiamondPoint {
		return chartseries.DiamondPoint{At: bars[slot].At, Price: big.NewRat(price, 1)}
	}
	scan := patternScan{ReadAt: now}
	for _, kind := range []string{chartseries.PatternFlag, chartseries.PatternPennant} {
		l := &chartseries.ContinuationLevels{
			Upper: chartseries.DiamondLine{point(7, 129), point(8, 127)},
			Lower: chartseries.DiamondLine{point(7, 123), point(8, 121)},
			Up:    true, PoleLength: big.NewRat(30, 1), Entry: big.NewRat(132, 1),
			Target: big.NewRat(162, 1), BoundaryStop: big.NewRat(119, 1), MidpointStop: big.NewRat(122, 1),
		}
		p := chartseries.Pattern{
			Kind: kind, Rule: chartseries.PatternRule, State: chartseries.PatBrokenUp, BreakUp: true,
			FirstAt: bars[1].At, First: big.NewRat(100, 1), MiddleAt: bars[6].At, Middle: big.NewRat(130, 1),
			SecondAt: bars[8].At, FormedAt: bars[8].End, BreakAt: bars[9].At, StateAt: bars[9].At,
			PullbackAt: bars[10].At, Continuation: l,
		}
		v := &chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
		buildChartData(v, chartInput{bars: bars, patterns: []chartseries.Pattern{p},
			continuous: true, step: time.Hour, tf: "1h", now: now})
		overlay := v.Data.Patterns[0]
		if len(overlay.Boundaries) != 3 || overlay.BreakT != p.BreakAt.Unix() ||
			overlay.Boundaries[0] != ([2]jDiamondPoint{{p.FirstAt.Unix(), 100}, {p.MiddleAt.Unix(), 130}}) ||
			overlay.Boundaries[1][1] != (jDiamondPoint{p.BreakAt.Unix(), 125}) ||
			overlay.Boundaries[2][1] != (jDiamondPoint{p.BreakAt.Unix(), 119}) {
			t.Fatalf("overlay = %+v", overlay)
		}
		if want := (rrLevels{Side: "long", Entry: "132", Stop: "119", Target: "162"}); overlay.rr != want {
			t.Errorf("risk/reward = %+v, want %+v", overlay.rr, want)
		}
		candidates, dropped := openPatterns(v.Data, patternCandidate{Market: v.Market, Symbol: v.Symbol, TF: v.TF}, newestPatternClose(v.Data, now), now)
		if len(candidates) != 1 || dropped != 0 {
			t.Fatalf("candidates = %v, dropped = %d", candidates, dropped)
		}
		scan.Patterns = append(scan.Patterns, candidates...)
	}
	group := patternGroup{"binance", "1h"}
	if _, err := srv.patterns.scans.Get(context.Background(), group, func(context.Context) (patternScan, error) { return scan, nil }); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ kind, want, other string }{
		{chartseries.PatternFlag, "깃발", "페넌트"},
		{chartseries.PatternPennant, "페넌트", "깃발"},
	} {
		body := request(t, h, "GET", "/patterns?market=binance&tf=1h&state=active&kind="+tc.kind, false, 200)
		rows := section(t, body, "패턴 후보")
		for _, want := range []string{tc.want, "상단 종가 돌파", "목표 162", "반대선 손절 119", "중간값 손절 122", "경계선 되돌림"} {
			if !strings.Contains(rows, want) {
				t.Errorf("%s: missing %q", tc.kind, want)
			}
		}
		if strings.Contains(rows, tc.other) {
			t.Errorf("%s: filter included %q", tc.kind, tc.other)
		}
	}
}

func TestContinuationDailyBoundariesPassThroughAnchors(t *testing.T) {
	bars, _, _ := patternFixtures(t)
	days := []int{1, 2, 3, 4, 7}
	bars = bars[:len(days)]
	for i, day := range days {
		bars[i].At = time.Date(2026, 12, day, 0, 0, 0, 0, time.UTC)
		bars[i].End = bars[i].At.Add(24 * time.Hour)
	}
	point := func(slot int, price int64) chartseries.DiamondPoint {
		return chartseries.DiamondPoint{At: bars[slot].At, Price: big.NewRat(price, 1)}
	}
	levels := &chartseries.ContinuationLevels{
		Upper: chartseries.DiamondLine{point(2, 129), point(3, 127)},
		Lower: chartseries.DiamondLine{point(2, 123), point(3, 121)},
		Up:    true, PoleLength: big.NewRat(30, 1),
		Entry:  big.NewRat(132, 1),
		Target: big.NewRat(162, 1), BoundaryStop: big.NewRat(115, 1), MidpointStop: big.NewRat(118, 1),
	}
	p := chartseries.Pattern{
		Kind: chartseries.PatternFlag, Rule: chartseries.PatternRule, State: chartseries.PatBrokenUp,
		FirstAt: bars[0].At, MiddleAt: bars[1].At, First: big.NewRat(100, 1), Middle: big.NewRat(130, 1),
		SecondAt: bars[3].At, FormedAt: bars[3].End, BreakAt: bars[4].At, StateAt: bars[4].At,
		Continuation: levels,
	}
	v := &chartView{Market: "kr", Symbol: "005930", TF: "1d"}
	buildChartData(v, chartInput{bars: bars, patterns: []chartseries.Pattern{p},
		step: 24 * time.Hour, tf: v.TF, now: bars[4].End})
	data, err := json.Marshal(v.Data)
	if err != nil {
		t.Fatal(err)
	}
	var d chartData
	if err := json.Unmarshal(data, &d); err != nil {
		t.Fatal(err)
	}
	slots := make(map[int64]int, len(d.Bars))
	for i, bar := range d.Bars {
		slots[bar.T] = i
	}
	for _, edge := range []chartseries.DiamondLine{levels.Upper, levels.Lower} {
		for _, at := range []time.Time{edge[0].At, edge[1].At, p.BreakAt} {
			x, want := slots[at.Unix()], ratFloat(edge.PriceAt(at))
			found := false
			for _, seg := range d.Patterns[0].Boundaries[1:] {
				a, b := slots[seg[0].Time], slots[seg[1].Time]
				if a <= x && x <= b && b > a {
					value := seg[0].Value + (seg[1].Value-seg[0].Value)*float64(x-a)/float64(b-a)
					found = found || value == want
				}
			}
			if !found {
				t.Errorf("slot %d: no boundary passes through %g in %+v", x, want, d.Patterns[0].Boundaries)
			}
		}
	}
}

func TestAutomaticPatternRewardSkipsNonpositivePrices(t *testing.T) {
	valid := rrLevels{Side: "long", Entry: "100", Stop: "90", Target: "120"}
	for _, invalid := range []rrLevels{
		{Side: "short", Entry: "20", Stop: "30", Target: "-10"},
		{Side: "long", Entry: "20", Stop: "0", Target: "30"},
	} {
		v := &chartView{Market: "binance", Data: &chartData{Patterns: []jPattern{
			{Kind: chartseries.PatternFlag, rr: valid}, {Kind: chartseries.PatternFlag, rr: invalid},
		}}}
		(server{}).prepareRiskReward(httptest.NewRequest("GET", "/symbol/chart", nil), v)
		if got := v.RiskReward.Pattern; got != valid {
			t.Errorf("with newest levels %+v, chose %+v, want %+v", invalid, got, valid)
		}
	}
}
