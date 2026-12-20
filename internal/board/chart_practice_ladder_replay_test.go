package board

import (
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func practiceLadderReplayFixture(t *testing.T) (http.Handler, *practiceMemory) {
	t.Helper()
	h, mem, source := practiceHandler(t)
	for i, prices := range [][4]string{
		{"14", "19", "12", "14"},
		{"14", "20", "13", "19"},
		{"19", "24", "13", "23"},
	} {
		row := &source[4+i].Row
		row.Open, row.High, row.Low, row.Close = prices[0], prices[1], prices[2], prices[3]
	}
	mem.rows = []predictions.PracticeRow{{
		ID: 1, Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "order_block", Direction: "bull",
		Top: "12", Bottom: "10", Stop: "9", Target: "20", LadderTarget2: "24", Deadline: 4,
		CursorAt: practiceBase.Add(3 * time.Hour), SavedAt: practiceBase, OwnerEmail: "op@example.com",
	}}
	return h, mem
}

func TestPracticeLadderReplayProgress(t *testing.T) {
	h, mem := practiceLadderReplayFixture(t)
	saved := slices.Clone(mem.rows)
	cursor := strconv.FormatInt(practiceSlot(3), 10)
	anchor := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", cursor, 0), false, http.StatusOK)
	step := func(page, label string) string {
		return request(t, h, http.MethodGet, practicePageLink(t, page, label), false, http.StatusOK)
	}
	checkFill := func(page string) {
		t.Helper()
		requireText(t, page, "체결 비중 25% · 남은 비중 25% · 현재 손절가 9", "평균 진입가 12 · 실현 합계 0R")
		rejectText(t, page, "1차 익절 12.5%", "2차 익절 12.5%")
		levels := chartJSON(t, page).PracticeLadder
		want := []jPracticeLadderLevel{
			{Price: "12", Label: "오더블록 #1 · 25% 체결", Filled: true},
			{Price: "11", Label: "오더블록 #1 · 25%"},
			{Price: "10", Label: "오더블록 #1 · 50%"},
		}
		if !slices.Equal(levels, want) {
			t.Fatalf("chart ladder = %+v, want %+v", levels, want)
		}
	}
	touch := step(anchor, "다음 봉")
	checkFill(touch)
	firstTarget := step(touch, "다음 봉")
	requireText(t, firstTarget, "체결 비중 25% · 남은 비중 12.5% · 보유분 50% 익절 · 현재 손절가 12",
		"1차 익절 12.5% · 20 · 1.333333333333R")
	rejectText(t, firstTarget, "2차 익절 12.5%")
	checkFill(step(firstTarget, "이전 봉"))
	final := step(touch, "다음 5봉")
	requireText(t, final, "남은 비중 0%", "2차 익절 12.5% · 24")
	rejectText(t, final, "현재 손절가")
	if !slices.Equal(mem.rows, saved) {
		t.Fatalf("viewing replay changed practice records: %+v", mem.rows)
	}
}

func TestPracticeLadderEvaluateUsesCursorClose(t *testing.T) {
	h, mem := practiceLadderReplayFixture(t)
	saved := slices.Clone(mem.rows)
	cursor := strconv.FormatInt(practiceSlot(4), 10)
	for _, cutoff := range []time.Time{{}, practiceBase.Add(5 * time.Hour)} {
		page := request(t, h, http.MethodGet, practiceWindowURL("upbit", "KRW-BTC", "1h", cursor, 0, cutoff), false, http.StatusOK)
		demand := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
		requireText(t, demand, `data-outcome="touched_top"`, "체결 비중 25% · 남은 비중 25% · 현재 손절가 9")
		rejectText(t, demand, "1차 익절 12.5%", "2차 익절 12.5%")
		if got := chartJSON(t, demand).LastT; got != practiceSlot(4) {
			t.Fatalf("evaluate cursor = %d, want %d", got, practiceSlot(4))
		}
	}
	if !slices.Equal(mem.rows, saved) {
		t.Fatalf("evaluating replay changed practice records: %+v", mem.rows)
	}
}

func TestPracticeLadderProgressRequiresClosedConsecutiveBars(t *testing.T) {
	row := predictions.PracticeRow{Market: "upbit", TF: "1h", Direction: "bull",
		Top: "12", Bottom: "10", Stop: "9", Target: "20", Deadline: 4, CursorAt: practiceBase}
	bars := []chartBar{practiceTestBar(0, "19", "13", "14"),
		practiceTestBar(1, "19", "12", "14"), practiceTestBar(2, "20", "13", "19")}
	cutoff := bars[2].End.Add(-time.Nanosecond)
	if got := observePracticeLadder(row, bars, cutoff, false); got != nil {
		t.Fatalf("automatic ladder outcome before deadline: %+v", got)
	}
	got := observePracticeLadderProgress(row, bars, cutoff)
	if got.Final || got.TookHalf || got.FilledPercent != 25 || got.LiveStop != "9" || len(got.Unfilled) != 2 {
		t.Fatalf("before the target candle closes: %+v", got)
	}
	bars[1].Partial = true
	got = observePracticeLadderProgress(row, bars, bars[2].End)
	if got.Final || got.TookHalf || got.FilledPercent != 0 || got.Result.Key != "unavailable" {
		t.Fatalf("partial candle counted as evidence: %+v", got)
	}
	bars[2].Follows = false
	got = observePracticeLadderProgress(row, []chartBar{bars[0], bars[2]}, bars[2].End)
	if got.Final || got.Result.Key != "unavailable" {
		t.Fatalf("gap counted as evidence: %+v", got)
	}
}
