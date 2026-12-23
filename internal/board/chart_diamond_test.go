package board

import (
	"context"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestDiamondCongestionUsesZonesOpenAtBreakout(t *testing.T) {
	price := func(n int64) *big.Rat { return big.NewRat(n, 1) }
	p := chartseries.Pattern{
		FirstAt: time.Unix(100, 0), BreakAt: time.Unix(200, 0), BreakUp: true,
		DiamondEntry: price(100), Diamond: &chartseries.DiamondPriceLevels{LongTarget: price(140)},
	}
	d := &chartData{
		OB: []jOB{
			{FormedT: 99, EndT: 201}, // open at breakout, ended by the chart's cutoff
			{FormedT: 100},           // formed during the diamond
			{FormedT: 99, EndT: 200}, // ended by breakout close
			{FormedT: 90},            // starts at target
		},
		obEdges: []zoneEdges{
			{price(125), price(120)}, {price(110), price(101)},
			{price(110), price(101)}, {price(150), price(140)},
		},
		FVG: []jFVG{
			{ConfirmedT: 99, Bull: true, First: map[string]int64{"touched_bottom": 201}},
			{ConfirmedT: 99, Bull: true, First: map[string]int64{"touched_bottom": 199}},
		},
		fvgEdges: []zoneEdges{{price(109), price(107)}, {price(104), price(102)}},
	}
	pivot := func(at, confirmed, level int64) obPivot {
		return obPivot{High: true, BarTime: time.Unix(at, 0), Confirmed: time.Unix(confirmed, 0), Price: price(level)}
	}
	pivots := []obPivot{pivot(80, 83, 106), pivot(86, 89, 106), pivot(95, 101, 105), pivot(96, 102, 105)}
	for _, tc := range []struct {
		name   string
		pivots []obPivot
		data   *chartData
		source string
		price  int64
	}{
		{"cluster is nearest", pivots, d, "pivot_cluster", 106},
		{"gap open at breakout", pivots[2:], d, "fvg", 107},
		{"block open at breakout", nil, &chartData{OB: d.OB, obEdges: d.obEdges}, "order_block", 120},
		{"unconfirmed and late evidence ignored", pivots[2:], &chartData{OB: d.OB[1:], obEdges: d.obEdges[1:], FVG: d.FVG[1:], fvgEdges: d.fvgEdges[1:]}, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := priorDiamondCongestion(tc.data, p, tc.pivots)
			if got.source != tc.source || tc.price == 0 && got.price != nil ||
				tc.price != 0 && (got.price == nil || got.price.Cmp(price(tc.price)) != 0) {
				t.Fatalf("warning = %+v, want %s at %d", got, tc.source, tc.price)
			}
		})
	}
	p.BreakUp, p.Diamond.ShortTarget = false, price(60)
	d = &chartData{OB: []jOB{{FormedT: 90}, {FormedT: 80}}, obEdges: []zoneEdges{
		{price(95), price(93)}, {price(90), price(87)},
	}}
	if got := priorDiamondCongestion(d, p, nil); got.source != "order_block" || got.price.Cmp(price(95)) != 0 {
		t.Fatalf("short warning = %+v", got)
	}
	d = &chartData{
		FVG: []jFVG{
			{ConfirmedT: 99, First: map[string]int64{"touched_bottom": 195, "touched_top": 201}},
			{ConfirmedT: 99, First: map[string]int64{"touched_bottom": 195, "touched_top": 199}},
		},
		fvgEdges: []zoneEdges{{price(95), price(93)}, {price(98), price(96)}},
	}
	if got := priorDiamondCongestion(d, p, nil); got.source != "fvg" || got.price.Cmp(price(95)) != 0 {
		t.Fatalf("bearish gap warning = %+v, want the gap with only its lower edge touched at breakout", got)
	}

}

func TestDiamondVolumeAndExitsReachChartAndLiveCandidates(t *testing.T) {
	h, srv, _, _ := binanceZones(t)
	bars, _, _ := patternFixtures(t)
	now := bars[len(bars)-1].End
	for i := range bars {
		bars[i].Follows = i > 0
	}
	high := [3]chartseries.DiamondPoint{{At: bars[1].At, Price: big.NewRat(100, 1)}, {At: bars[3].At, Price: big.NewRat(120, 1)}, {At: bars[5].At, Price: big.NewRat(110, 1)}}
	low := [3]chartseries.DiamondPoint{{At: bars[2].At, Price: big.NewRat(90, 1)}, {At: bars[4].At, Price: big.NewRat(80, 1)}, {At: bars[6].At, Price: big.NewRat(85, 1)}}
	entry := big.NewRat(98, 1)
	levels, ok := chartseries.DiamondLevels(high, low, entry)
	if !ok {
		t.Fatal("invalid synthetic diamond")
	}
	p := chartseries.Pattern{
		Kind: chartseries.PatternDiamondTop, Rule: chartseries.PatternRule, State: chartseries.PatBrokenUp,
		FirstAt: high[0].At, FormedAt: bars[8].End, Diamond: &levels,
		BreakAt: bars[9].At, BreakUp: true, StateAt: bars[9].At, DiamondEntry: entry,
		DiamondVolume: chartseries.DiamondVolumeSequence,
		DiamondTrades: &[2]chartseries.DiamondTrade{
			chartseries.NewDiamondTrade(entry, levels.LongApexStop, levels.Height, true),
			chartseries.NewDiamondTrade(entry, levels.LongSwingStop, levels.Height, true),
		},
	}
	v := &chartView{Market: "binance", Symbol: "BTCUSDT", TF: "1h"}
	oldPrice := "115"
	oldConfirmation := bars[0].At
	pivots := []autotrader.PivotRow{
		{Kind: "high", Price: &oldPrice, BarTime: bars[0].At.Add(-4 * time.Hour), ConfirmedAt: &oldConfirmation},
		{Kind: "high", Price: &oldPrice, BarTime: bars[0].At.Add(-2 * time.Hour), ConfirmedAt: &oldConfirmation},
	}
	buildChartData(v, chartInput{bars: bars, pivots: pivots, patterns: []chartseries.Pattern{p},
		continuous: true, step: time.Hour, tf: "1h", now: now})
	overlay := v.Data.Patterns[0]
	if overlay.VolumeLabel != p.DiamondVolume || !strings.Contains(overlay.Badge, "돌파 급증") {
		t.Fatalf("chart overlay = %+v", overlay)
	}
	if overlay.Congestion == nil || overlay.Congestion.Price != "115" || overlay.Congestion.Source != "pivot_cluster" {
		t.Fatalf("chart warning = %+v", overlay.Congestion)
	}
	terms := []string{"거래량 확산기 많음", "반대 꼭짓점 기준 전량", "최근 스윙 기준 전량", "절반 후 본전 손절",
		"목표 전 선행 매물대 115 (확정 피벗 군집)"}
	requireText(t, v.PatternRows[0].Flags, terms...)
	candidates, dropped := openPatterns(v.Data, patternCandidate{Market: v.Market, Symbol: v.Symbol, TF: v.TF}, newestPatternClose(v.Data, now), now)
	if len(candidates) != 1 || dropped != 0 {
		t.Fatalf("candidates = %v, dropped = %d", candidates, dropped)
	}
	if _, err := srv.patterns.scans.Get(context.Background(), patternGroup{"binance", "1h"}, func(context.Context) (patternScan, error) {
		return patternScan{ReadAt: now, Patterns: candidates}, nil
	}); err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?market=binance&tf=1h&kind=diamond_top", false, 200)
	requireText(t, section(t, body, "패턴 후보"), terms...)
}

func TestPracticeDiamondRendersBothExitStrategies(t *testing.T) {
	h, mem, source := diamondPracticeFixture(t, false, false)
	source[22].Open, source[22].Low = "121", "121" // T1 reached and runner definitely open
	point := func(i int, price string) predictions.PracticeDiamondPoint {
		return predictions.PracticeDiamondPoint{At: source[i].At, Price: price}
	}
	mem.rows = append(mem.rows, predictions.PracticeRow{
		ID: 1, OwnerEmail: "op@example.com", Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: predictions.PracticeDiamond,
		Direction: "bull", CursorAt: source[19].At, Deadline: 3, Top: "130", Bottom: "90", Stop: "90",
		Diamond: &predictions.PracticeDiamondAnchors{
			Start: point(14, "110"), High: point(15, "130"), Low: point(16, "90"),
			LowerHigh: point(17, "124"), HigherLow: point(18, "100"),
		},
	})
	body := request(t, h, "GET", diamondPracticeURL(22), false, 200)
	requireText(t, body, "2차 목표 200", "전량 1차 목표 도달 · 실현 1.333333R",
		"절반 후 본전 손절 절반 청산 · 잔여 보유 중 · 실현 0.666667R",
		"전량 손절 도달 · 실현 -1R", "절반 후 본전 손절 손절 도달 · 실현 -1R")
}

func TestPracticeDiamondRunnerGapKeepsKnownFullExit(t *testing.T) {
	_, _, source := diamondPracticeFixture(t, false, false)
	source[21].Low = "105"
	source[22].Open, source[22].Low = "121", "121"
	point := func(i int, price string) predictions.PracticeDiamondPoint {
		return predictions.PracticeDiamondPoint{At: source[i].At, Price: price}
	}
	row := predictions.PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: predictions.PracticeDiamond,
		Direction: "bull", CursorAt: source[19].At, Deadline: 4,
		Diamond: &predictions.PracticeDiamondAnchors{
			Start: point(14, "110"), High: point(15, "130"), Low: point(16, "90"),
			LowerHigh: point(17, "124"), HigherLow: point(18, "100"),
		},
	}
	var bars []chartBar
	for i, bar := range source {
		bars = append(bars, chartBar{At: bar.At, End: bar.End, Known: true, Follows: i > 0,
			OpenS: bar.Open, HighS: bar.High, LowS: bar.Low, CloseS: bar.Close})
	}
	last := bars[len(bars)-1]
	bars = append(bars, chartBar{At: last.End, End: last.End.Add(time.Hour)})
	out := observePractice(row, bars, bars[len(bars)-1].End, false)
	if out.Result.Key != "evaluation_complete" || !out.Result.At.Equal(last.At) {
		t.Fatalf("full exit result lost after gap: %+v", out.Result)
	}
	for _, variant := range out.Diamond.Variants {
		if variant.Exit.Key != "target_first" || !strings.Contains(variant.Half, "이후 봉 자료 부족") {
			t.Fatalf("full exit or runner gap obscured: %+v", variant)
		}
	}
}
