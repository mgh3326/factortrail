package board

import (
	"net/http"
	"reflect"
	"strconv"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestPracticeLadder(t *testing.T) {
	type candle struct{ open, high, low, close string }
	for _, tc := range []struct {
		name, kind, direction, t2 string
		candles                   []candle
		fills                     []string
		average, result, r        string
		legs                      []practiceLadderLeg
	}{
		{name: "T1 at open before first fill", kind: "fvg", direction: "bull",
			candles: []candle{{"21", "22", "10", "18"}}, result: "target_first"},
		{name: "T1 at open cancels deeper orders before same bar break even", kind: "fvg", direction: "bull",
			candles: []candle{{"14", "19", "12", "14"}, {"21", "22", "10", "18"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "break_even", r: "1.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "12", R: "0", Percent: "12.5"}}},
		{name: "gap beyond average stop exits at open", kind: "order_block", direction: "bull",
			candles: []candle{{"14", "20", "12", "19"}, {"10", "11", "9", "10"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "stopped", r: "1",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "10", R: "-0.333333333333", Percent: "12.5"}}},
		{name: "provider exponent prices", kind: "order_block", direction: "bull",
			candles: []candle{{"1.4e1", "1.5e1", "1.2e1", "1.4e1"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "deadline_exit", r: "0.666666666667",
			legs: []practiceLadderLeg{{Price: "14", R: "0.666666666667", Percent: "25"}}},
		{name: "independent legacy RR target is not T2", kind: "fvg", direction: "bull", t2: "24",
			candles: []candle{{"14", "20", "12", "19"}, {"19", "25", "13", "18"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "deadline_exit", r: "2.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "18", R: "1", Percent: "12.5"}}},

		{name: "partial long deadline", kind: "order_block", direction: "bull",
			candles: []candle{{"14", "15", "12", "14"}, {"14", "15", "11", "14"}},
			fills:   []string{"touched_top:25", "touched_mid:25"}, average: "11.5", result: "deadline_exit", r: "1",
			legs: []practiceLadderLeg{{Price: "14", R: "1", Percent: "50"}}},
		{name: "partial short deadline", kind: "fvg", direction: "bear",
			candles: []candle{{"8", "10", "7", "8"}, {"8", "11", "7", "8"}},
			fills:   []string{"touched_bottom:25", "touched_mid:25"}, average: "10.5", result: "deadline_exit", r: "1",
			legs: []practiceLadderLeg{{Price: "8", R: "1", Percent: "50"}}},
		{name: "stop before any fill", kind: "order_block", direction: "bull",
			candles: []candle{{"9", "20", "8", "12"}}, result: "stopped"},
		{name: "T1 before a fill", kind: "fvg", direction: "bull",
			candles: []candle{{"15", "20", "13", "18"}, {"18", "19", "10", "14"}}, result: "target_first"},
		{name: "stop wins over T1", kind: "fvg", direction: "bull",
			candles: []candle{{"14", "20", "9", "14"}},
			fills:   []string{"touched_top:25", "touched_mid:25", "touched_bottom:50"}, average: "10.75", result: "stopped", r: "-1",
			legs: []practiceLadderLeg{{Price: "9", R: "-1", Percent: "100"}}},
		{name: "T1 cancels deeper orders and break even wins over T2", kind: "order_block", direction: "bull", t2: "24",
			candles: []candle{{"14", "19", "12", "14"}, {"14", "20", "13", "19"}, {"19", "24", "10", "15"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "break_even", r: "1.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "12", R: "0", Percent: "12.5"}}},
		{name: "T2 after T1", kind: "fvg", direction: "bull", t2: "24",
			candles: []candle{{"14", "20", "12", "19"}, {"19", "24", "13", "23"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "ladder_t2", r: "3.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "24", R: "2", Percent: "12.5"}}},
		{name: "wick T1 close below average exits break even", kind: "fvg", direction: "bull",
			candles: []candle{{"14", "19", "12", "14"}, {"14", "20", "11.5", "11.5"}, {"14", "15", "13", "14"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "break_even", r: "1.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "12", R: "0", Percent: "12.5"}}},
		{name: "wick T1 close below average on deadline exits break even", kind: "fvg", direction: "bull",
			candles: []candle{{"14", "19", "12", "14"}, {"14", "20", "11.5", "11.5"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "break_even", r: "1.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "12", R: "0", Percent: "12.5"}}},
		{name: "wick T1 close below average short", kind: "fvg", direction: "bear",
			candles: []candle{{"8", "10", "7", "8"}, {"10", "10.5", "2", "10"}},
			fills:   []string{"touched_bottom:25"}, average: "10", result: "break_even", r: "1.333333333333",
			legs: []practiceLadderLeg{{Price: "2", R: "1.333333333333", Percent: "12.5"}, {Price: "10", R: "0", Percent: "12.5"}}},
		{name: "wick T1 close at average exits break even", kind: "fvg", direction: "bull",
			candles: []candle{{"14", "19", "12", "14"}, {"14", "20", "11.5", "12"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "break_even", r: "1.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "12", R: "0", Percent: "12.5"}}},
		{name: "wick T1 close on winning side stays open to deadline", kind: "fvg", direction: "bull",
			candles: []candle{{"14", "19", "12", "14"}, {"14", "20", "12", "13"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "deadline_exit", r: "1.5",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "13", R: "0.166666666667", Percent: "12.5"}}},
		{name: "wick T1 and T2 close beyond average exits ladder T2", kind: "fvg", direction: "bull", t2: "24",
			candles: []candle{{"14", "19", "12", "14"}, {"14", "24", "11.5", "11.5"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "ladder_t2", r: "3.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "24", R: "2", Percent: "12.5"}}},
		{name: "T1 then deadline with legacy RR target", kind: "order_block", direction: "bull", t2: "20",
			candles: []candle{{"14", "20", "12", "19"}, {"19", "25", "13", "18"}},
			fills:   []string{"touched_top:25"}, average: "12", result: "deadline_exit", r: "2.333333333333",
			legs: []practiceLadderLeg{{Price: "20", R: "1.333333333333", Percent: "12.5"}, {Price: "18", R: "1", Percent: "12.5"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := predictions.PracticeRow{Market: "upbit", Kind: tc.kind, Direction: tc.direction, Top: "12", Bottom: "10", Stop: "9", Target: "20", RRTarget: tc.t2, Deadline: len(tc.candles), CursorAt: practiceBase}
			if tc.direction == "bear" {
				row.Stop, row.Target = "13", "2"
			}
			if tc.name != "independent legacy RR target is not T2" && tc.name != "T1 then deadline with legacy RR target" {
				row.LadderTarget2, row.RRTarget = row.RRTarget, ""
			}
			bars := []chartBar{practiceTestBar(0, "22", "1", "10")}
			for i, c := range tc.candles {
				bar := practiceTestBar(i+1, c.high, c.low, c.close)
				bar.OpenS = c.open
				bars = append(bars, bar)
			}
			cutoff := bars[len(bars)-1].End
			outcome := observePractice(row, bars, cutoff, false)
			legacy := observePracticeContacts(row, bars, cutoff, false)
			got := outcome.Ladder
			outcome.Ladder = nil
			if !reflect.DeepEqual(outcome, legacy) {
				t.Fatalf("legacy outcome changed: %+v, want %+v", outcome, legacy)
			}
			if got == nil || got.Average != tc.average || got.Result.Key != tc.result || got.R != tc.r {
				t.Fatalf("ladder = %+v, want average %q result %q R %q", got, tc.average, tc.result, tc.r)
			}
			var fills []string
			for _, fill := range got.Fills {
				fills = append(fills, fill.Level+":"+strconv.Itoa(fill.Percent))
			}
			if !reflect.DeepEqual(fills, tc.fills) {
				t.Errorf("fills = %v, want %v", fills, tc.fills)
			}
			if len(got.Legs) != len(tc.legs) {
				t.Fatalf("legs = %+v, want %+v", got.Legs, tc.legs)
			}
			for i, leg := range got.Legs {
				wantKey := tc.result
				if i == 0 && len(tc.legs) == 2 {
					wantKey = "ladder_t1"
				}
				if leg.Exit.Key != wantKey {
					t.Errorf("leg %d exit = %q, want %q", i, leg.Exit.Key, wantKey)
				}
				leg.Exit = practiceEvent{}
				if leg != tc.legs[i] {
					t.Errorf("leg %d = %+v, want %+v", i, leg, tc.legs[i])
				}
			}
		})
	}
}

func TestPracticeLadderWickT1BreakEvenBarTime(t *testing.T) {
	for _, direction := range []string{"bull", "bear"} {
		t.Run(direction, func(t *testing.T) {
			row := predictions.PracticeRow{Market: "upbit", Kind: "fvg", Direction: direction, Top: "12", Bottom: "10", Stop: "9", Target: "20", Deadline: 3, CursorAt: practiceBase}
			candles := [][4]string{{"14", "19", "12", "14"}, {"14", "20", "11.5", "11.5"}}
			if direction == "bear" {
				row.Stop, row.Target = "13", "2"
				candles = [][4]string{{"8", "10", "7", "8"}, {"10", "10.5", "2", "10"}}
			}
			bars := []chartBar{practiceTestBar(0, "22", "1", "10")}
			for i, c := range candles {
				bar := practiceTestBar(i+1, c[1], c[2], c[3])
				bar.OpenS = c[0]
				bars = append(bars, bar)
			}
			got := observePracticeLadderProgress(row, bars, bars[len(bars)-1].End)
			if got == nil || got.Result.Key != "break_even" || len(got.Legs) != 2 {
				t.Fatalf("outcome = %+v", got)
			}
			if !got.Result.At.Equal(bars[2].At) {
				t.Errorf("result at = %v, want %v", got.Result.At, bars[2].At)
			}
			for i, leg := range got.Legs {
				if !leg.Exit.At.Equal(bars[2].At) {
					t.Errorf("leg %d exit at = %v, want %v", i, leg.Exit.At, bars[2].At)
				}
			}
		})
	}
}

func TestPracticeLadderRendersWithLegacyContacts(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	mem.rows = []predictions.PracticeRow{{
		ID: 1, Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "order_block", Direction: "bull",
		Top: "12", Bottom: "10", Stop: "9", Target: "16", Deadline: 2,
		CursorAt: practiceBase.Add(3 * chartStep("1h")), SavedAt: practiceBase, OwnerEmail: "op@example.com",
	}}
	url := practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(5), 10), 0)
	body := request(t, h, http.MethodGet, url, false, http.StatusOK)
	requireText(t, body, "같은 봉에서 순서 불명", "분할 판정 · 본전 손절 · 평균 진입가 12 · 실현 합계 0.666666666667R",
		"상단 접촉 체결 25% · 12", "1차 익절 12.5% · 16 · 0.666666666667R", "본전 손절 12.5% · 12 · 0R")
}
