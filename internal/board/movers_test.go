package board

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func kstAt(h, m, s int) time.Time { return time.Date(2026, 12, 3, h, m, s, 0, kst) }

// minuteBars builds KRX bars for [from, to] minutes at 09:xx, each retrieved
// `arrive` after its minute ended, except those listed in late.
func minuteBars(fromMin, toMin int, open, step float64, arrive time.Duration, late map[int]time.Time) []MoverBar {
	var out []MoverBar
	value := 1e9
	for m := fromMin; m <= toMin; m++ {
		at := kstAt(9, m, 0)
		price := open + step*float64(m-fromMin)
		received := at.Add(time.Minute + arrive)
		if t, ok := late[m]; ok {
			received = t
		}
		out = append(out, MoverBar{At: at, ReceivedAt: received, Venue: "KRX", Open: price, Close: price + step, Value: &value})
	}
	return out
}

// moversFixture reproduces 2026-12-03 as stored: 267260 first seen 09:06:12 but
// its 09:06 bar was retrieved 09:21:58 (Dagu runs 09:10/09:15 lost); 034020
// first seen 09:25:14 with its 09:25 bar retrieved 09:26:27; 012330 is listed by
// a ranking source but has no mover rows and no minute rows.
func moversFixture() (MoverData, time.Time) {
	now := kstAt(9, 30, 30)
	late := map[int]time.Time{}
	for m := 0; m <= 20; m++ {
		late[m] = kstAt(9, 21, 58)
	}
	hd := minuteBars(0, 29, 500000, 700, 20*time.Second, late)
	doosan := minuteBars(0, 29, 49000, 90, 20*time.Second, map[int]time.Time{25: kstAt(9, 26, 27)})
	usual := func(v float64, n int) []SessionValue {
		var out []SessionValue
		for i := 0; i < n; i++ {
			out = append(out, SessionValue{Date: time.Date(2026, 12, 2-i, 0, 0, 0, 0, kst).Format("2006-01-02"), Value: v})
		}
		return out
	}
	return MoverData{
		Date: "2026-12-03",
		Captures: []MoverCapture{
			{Symbol: "267260", Name: "HD현대일렉트릭", CapturedAt: kstAt(9, 6, 12)},
			{Symbol: "034020", Name: "두산에너빌리티", CapturedAt: kstAt(9, 25, 14)},
		},
		Listed: []ListedSymbol{{Symbol: "012330", Name: "현대모비스", Source: "토스 투자자 순위"}},
		Bars:   map[string][]MoverBar{"267260": hd, "034020": doosan},
		PrevClose: map[string]PrevClose{
			"267260": {Close: 493000, Date: "2026-12-02", Source: "krx_official_daily"},
			"034020": {Close: 48700, Date: "2026-12-02", Source: "krx_official_daily"},
		},
		UsualCutoff: kstAt(9, 30, 0),
		// 10 bars/min of 1e9 each over 09:00-09:29 = 3e10 today; prior sessions 1.5e10.
		Usual:   map[string][]SessionValue{"267260": usual(1.5e10, 5), "034020": usual(1.5e10, 2)},
		Sectors: map[string]SymbolSector{"267260": {ID: "S1", Name: "전력기기"}, "034020": {ID: "S1", Name: "전력기기"}},
	}, now
}

func rowOf(t *testing.T, section moverSection, symbol string) moverRow {
	t.Helper()
	for _, r := range section.Rows {
		if r.Symbol == symbol {
			return r
		}
	}
	t.Fatalf("no row for %s in %+v", symbol, section.Rows)
	return moverRow{}
}

func TestMoverCoverageStates(t *testing.T) {
	for _, tc := range []struct {
		name, symbol, want string
		age                time.Duration
		noBars             bool
		failedInput        string
	}{
		{name: "target without bars", symbol: "267260", want: CoverageNotCollected, noBars: true},
		{name: "ranking only", symbol: "012330", want: CoverageNotTarget},
		{name: "old minute", symbol: "267260", want: CoverageDelayed, age: 16 * time.Minute},
		{name: "minute query failure with cached bars", symbol: "267260", want: CoverageFetchFailed, failedInput: "분봉"},
		{name: "ranking existence failure", symbol: "012330", want: CoverageFetchFailed, failedInput: "분봉 존재 여부"},
		{name: "fresh minute has no exception", symbol: "267260"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, now := moversFixture()
			if tc.noBars {
				delete(data.Bars, tc.symbol)
			}
			if tc.failedInput != "" {
				data.Gaps = map[string]string{tc.failedInput: "읽을 수 없음"}
			}
			row := rowOf(t, buildMovers(data, now.Add(tc.age)), tc.symbol)
			if row.State != tc.want {
				t.Errorf("state = %q, want %q", row.State, tc.want)
			}
		})
	}

	data, now := moversFixture()
	section := buildMovers(data, now)
	hd := rowOf(t, section, "267260")
	if hd.CapturedAt != "09:06:12" || hd.FirstReceipt != "09:21:58" || hd.ReceiptDelay != "15분 46초" {
		t.Errorf("267260 capture/receipt = %s / %s / %s", hd.CapturedAt, hd.FirstReceipt, hd.ReceiptDelay)
	}
	if got := rowOf(t, section, "034020").FirstReceipt; got != "09:26:27" {
		t.Errorf("034020 first receipt = %s", got)
	}
	if rowOf(t, section, "012330").ListedSource != "토스 투자자 순위" {
		t.Error("ranking row must name the source that listed it")
	}
}

func TestMoverMinuteCellShowsSparklineOrShortReason(t *testing.T) {
	data, now := moversFixture()
	section := buildMovers(data, now)
	bar := rowOf(t, section, "267260").MinuteBar
	if !strings.Contains(bar, "· 09:29 521,000") || !strings.ContainsAny(bar, "▁▂▃▄▅▆▇█") {
		t.Fatalf("minute bar summary = %q, want sparkline and last bar", bar)
	}
	data.Bars["267260"] = nil
	section = buildMovers(data, now)
	if got := rowOf(t, section, "267260").Last.Reason; got != "미수집" {
		t.Fatalf("missing minute reason = %q, want 미수집", got)
	}
	data.Gaps = map[string]string{"분봉": "읽을 수 없음"}
	section = buildMovers(data, now)
	if got := rowOf(t, section, "267260").Last.Reason; got != "조회 실패" {
		t.Fatalf("failed minute reason = %q, want 조회 실패", got)
	}
	data.Gaps = nil
	data.Captures[0].CapturedAt = kstAt(7, 30, 0)
	section = buildMovers(data, now)
	if got := rowOf(t, section, "267260").Last.Reason; got != "세션 밖" {
		t.Fatalf("out of session reason = %q, want 세션 밖", got)
	}
}

func TestMoverMissingMinuteReasonsUseTheRowQueryGap(t *testing.T) {
	data, now := moversFixture()
	data.Bars["267260"] = nil
	data.Gaps = map[string]string{"분봉 존재 여부": "읽을 수 없음"}
	section := buildMovers(data, now)
	if got := rowOf(t, section, "267260").Last.Reason; got != "미수집" {
		t.Fatalf("captured row reason = %q after listed-only query failure, want 미수집", got)
	}
	if got := rowOf(t, section, "012330").Last.Reason; got != "조회 실패" {
		t.Fatalf("listed row reason = %q after its query failure, want 조회 실패", got)
	}
	data.Gaps = map[string]string{"분봉": "읽을 수 없음"}
	section = buildMovers(data, now)
	if got := rowOf(t, section, "267260").Last.Reason; got != "조회 실패" {
		t.Fatalf("captured row reason = %q after its query failure, want 조회 실패", got)
	}
	if got := rowOf(t, section, "012330").Last.Reason; got != "미수집" {
		t.Fatalf("listed row reason = %q after captured-only query failure, want 미수집", got)
	}
}

func TestMoverNotCollectedWhenCapturedWithoutMinuteRows(t *testing.T) {
	data, now := moversFixture()
	delete(data.Bars, "034020")
	row := rowOf(t, buildMovers(data, now), "034020")
	if row.State != CoverageNotCollected || row.Last.Reason == "" || row.ChangePrevClose.Text != "" {
		t.Errorf("row = %+v", row)
	}
}

func TestMoverListedSymbolWithMinuteRowsIsNotAGap(t *testing.T) {
	data, now := moversFixture()
	data.Bars["012330"] = []MoverBar{{}}
	for _, r := range buildMovers(data, now).Rows {
		if r.Symbol == "012330" {
			t.Fatalf("collected listed symbol shown as mover: %+v", r)
		}
	}
}

func TestMoverTwoReferenceChangesAreSeparateFields(t *testing.T) {
	data, now := moversFixture()
	hd := rowOf(t, buildMovers(data, now), "267260")
	// last close = 500000+700*29+700 = 521000; prev close 493000; open 500000.
	wantPrevClose := "기준 2026-12-02 KRX 정규장 종가 493,000 · 출처 krx_official_daily"
	if hd.ChangePrevClose.Text != "+5.68%" || hd.ChangePrevClose.Reason != wantPrevClose {
		t.Errorf("vs prev close = %+v, want reason %q", hd.ChangePrevClose, wantPrevClose)
	}
	if hd.ChangeOpen.Text != "+4.20%" || !strings.Contains(hd.ChangeOpen.Reason, "시가 500,000") {
		t.Errorf("vs open = %+v", hd.ChangeOpen)
	}
	if hd.ChangePrevClose.Text == hd.ChangeOpen.Text {
		t.Error("two references collapsed into one number")
	}
	if hd.Venue != "KRX" || hd.Session != "장중(KRX 정규장)" {
		t.Errorf("venue/session = %s/%s", hd.Venue, hd.Session)
	}
	if hd.Move5.Text != "+0.68%" || hd.Move15.Text != "+2.06%" {
		t.Errorf("5/15 minute = %s / %s", hd.Move5.Text, hd.Move15.Text)
	}
}

func TestMoverPrevCloseLabelsSourceAndNeverFallsBack(t *testing.T) {
	data, now := moversFixture()
	data.PrevClose["267260"] = PrevClose{Close: 493000, Date: "2026-12-02", Source: "kr_candles_1d"}
	delete(data.PrevClose, "034020")
	section := buildMovers(data, now)
	if got := rowOf(t, section, "267260").ChangePrevClose.Reason; got != "기준 2026-12-02 저장 일봉 값(KRX 공식 미확인) 493,000 · 출처 kr_candles_1d" {
		t.Errorf("stored daily reason = %q", got)
	}
	if row := rowOf(t, section, "034020"); row.ChangePrevClose.Text != "" || row.ChangePrevClose.Reason != "기준 미확인" {
		t.Errorf("missing prev close = %+v, want 기준 미확인", row.ChangePrevClose)
	}
	data.Gaps = map[string]string{"전일 종가": "읽을 수 없음"}
	if row := rowOf(t, buildMovers(data, now), "034020"); row.ChangePrevClose.Reason != "조회 실패" {
		t.Errorf("failed prev close read = %q, want 조회 실패", row.ChangePrevClose.Reason)
	}
}

func TestBoardMoversMissingReferenceRendersOnce(t *testing.T) {
	data, now := moversFixture()
	data.PrevClose = map[string]PrevClose{}
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(f, nil, WithMovers(moverFake{data: data}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, `<span class="muted">기준 미확인</span>`)
	rejectText(t, body, `미확인</span><small>기준 미확인`)
}

func TestMoverShowsPriceWhenTurnoverIsMissing(t *testing.T) {
	data, now := moversFixture()
	data.Bars["267260"][10].Value = nil
	section := buildMovers(data, now)
	row := rowOf(t, section, "267260")
	if row.Last.Text != "521,000" || row.Move15.Text != "+2.06%" || row.FirstReceipt != "09:21:58" {
		t.Fatalf("missing turnover hid price or receipt data: %+v", row)
	}
	if row.ValueUsual.Text != "" || row.ValueUsual.Reason != "오늘 KRX 분봉 거래대금 일부 없음" {
		t.Errorf("reported a comparison from partial turnover: %+v", row.ValueUsual)
	}
	if row := rowOf(t, section, "034020"); row.Last.Text == "" {
		t.Error("missing turnover hid another symbol's price")
	}
}

func TestMoverRecentBarsDoNotSupplyTheSessionOpen(t *testing.T) {
	data, now := moversFixture()
	data.Bars["267260"] = data.Bars["267260"][1:]
	row := rowOf(t, buildMovers(data, now), "267260")
	if row.Last.Text != "521,000" || row.Move5.Text != "+0.68%" {
		t.Fatalf("partial session hid recent prices: %+v", row)
	}
	if row.ChangeOpen.Text != "" || row.ChangeOpen.Reason != "세션 시가 분봉 없음" {
		t.Errorf("used a later price as the session open: %+v", row.ChangeOpen)
	}
	if row.ValueUsual.Text != "" || row.ValueUsual.Reason != "오늘 KRX 정규장 시작 분봉 없음" {
		t.Errorf("reported session turnover without the opening bar: %+v", row.ValueUsual)
	}
}

func TestMoverValueVsUsualOmittedWithReason(t *testing.T) {
	data, now := moversFixture()
	section := buildMovers(data, now)
	hd, doosan := rowOf(t, section, "267260"), rowOf(t, section, "034020")
	if hd.ValueUsual.Text != "2.0배" {
		t.Errorf("267260 value vs usual = %+v", hd.ValueUsual)
	}
	if doosan.ValueUsual.Text != "" || !strings.Contains(doosan.ValueUsual.Reason, "이전 장 2개") {
		t.Errorf("034020 must omit the ratio with a reason, got %+v", doosan.ValueUsual)
	}
	data.UsualCutoff = kstAt(8, 30, 0)
	if r := rowOf(t, buildMovers(data, now), "267260").ValueUsual; r.Text != "" || r.Reason == "" {
		t.Errorf("before the open: %+v", r)
	}
}

func TestMoverSectorCoMovement(t *testing.T) {
	data, now := moversFixture()
	hd := rowOf(t, buildMovers(data, now), "267260")
	if hd.Sector.Text != "전력기기" || !strings.Contains(hd.Sector.Reason, "동반 1종목") {
		t.Errorf("sector = %+v", hd.Sector)
	}
	data.Gaps = map[string]string{"섹터": "섹터 자료를 읽을 수 없음"}
	if r := rowOf(t, buildMovers(data, now), "267260").Sector; r.Text != "" || r.Reason == "" {
		t.Errorf("sector gap = %+v", r)
	}
}

func TestMoverBarMissingForMinuteWindowIsAReasonNotZero(t *testing.T) {
	data, now := moversFixture()
	data.Bars["034020"] = data.Bars["034020"][25:]
	row := rowOf(t, buildMovers(data, now), "034020")
	if row.Move15.Text != "" || !strings.Contains(row.Move15.Reason, "15분 전 분봉 없음") {
		t.Errorf("15m = %+v", row.Move15)
	}
}
func TestMergeMoverGapsKeepsFailedInputs(t *testing.T) {
	fetch := kstAt(9, 30, 15)
	bars := minuteBars(0, 29, 500000, 700, 20*time.Second, nil)
	prev := MoverData{
		Date:   "2026-12-03",
		Listed: []ListedSymbol{{Symbol: "012330", Source: tossInvestorRankings}, {Symbol: "005930", Source: tossSectorRankings}},
		Bars:   map[string][]MoverBar{"267260": bars},
		PrevClose: map[string]PrevClose{
			"267260": {Close: 493000, Date: "2026-12-02", Source: "krx_official_daily"},
		},
		UsualCutoff: kstAt(9, 30, 0),
		Usual:       map[string][]SessionValue{"267260": {{Date: "2026-12-02", Value: 1.5e10}}},
		Names:       map[string]string{"012330": "현대모비스"},
		Sectors:     map[string]SymbolSector{"012330": {ID: "S1", Name: "전력기기"}},
	}
	next := MoverData{
		Date:   "2026-12-03",
		Listed: []ListedSymbol{{Symbol: "005930", Source: tossSectorRankings}},
		Bars:   map[string][]MoverBar{},
		Gaps: map[string]string{
			tossInvestorRankings: "읽을 수 없음",
			"분봉":                 "읽을 수 없음",
			"전일 종가":              "읽을 수 없음",
			"동시각 거래대금":           "읽을 수 없음",
			"섹터":                 "섹터 자료를 읽을 수 없음",
		},
		UsualCutoff: kstAt(9, 31, 0),
	}
	got := mergeMoverGaps(prev, fetch, next)
	if len(got.Listed) != 2 {
		t.Fatalf("kept listings = %+v, want the fresh sector entry and the kept investor entry", got.Listed)
	}
	seen := map[string]bool{}
	for _, l := range got.Listed {
		if seen[l.Symbol] {
			t.Fatalf("duplicated listing %q", l.Symbol)
		}
		seen[l.Symbol] = true
	}
	for _, key := range []string{tossInvestorRankings, "분봉", "전일 종가", "동시각 거래대금", "섹터"} {
		if got.Stale[key] != fetch {
			t.Errorf("stale %q = %v, want the previous fetch %v", key, got.Stale[key], fetch)
		}
	}
	if _, ok := got.Stale[tossSectorRankings]; ok {
		t.Error("a succeeded input must not be marked stale")
	}
	if len(got.Bars["267260"]) != len(bars) {
		t.Errorf("kept bars = %d, want %d", len(got.Bars["267260"]), len(bars))
	}
	if got.PrevClose["267260"].Close != 493000 {
		t.Errorf("kept prev close = %+v", got.PrevClose["267260"])
	}
	if got.UsualCutoff != kstAt(9, 30, 0) || len(got.Usual["267260"]) != 1 {
		t.Errorf("kept usual = %+v at %v", got.Usual, got.UsualCutoff)
	}
	if got.Names["012330"] != "현대모비스" || got.Sectors["012330"].Name != "전력기기" {
		t.Errorf("kept names/sectors = %+v / %+v", got.Names, got.Sectors)
	}
	section := buildMovers(got, kstAt(9, 31, 30))
	wantGap := tossInvestorRankings + " 갱신 실패 (마지막 성공 09:30:15) · 읽을 수 없음"
	found := false
	for _, gap := range section.Gap {
		if gap == wantGap {
			found = true
		}
		if strings.Contains(gap, "미수집") {
			t.Errorf("kept input rendered as missing: %q", gap)
		}
	}
	if !found {
		t.Errorf("gaps = %q, want %q", section.Gap, wantGap)
	}
	if section.StoredMinuteAt != "09:29:00" {
		t.Errorf("stored minute time = %q, want 09:29:00", section.StoredMinuteAt)
	}
}

func TestMergeMoverGapsWithoutPreviousSuccessShowsMissing(t *testing.T) {
	fetch := kstAt(9, 30, 15)
	prev := MoverData{
		Date: "2026-12-03",
		Gaps: map[string]string{tossInvestorRankings: "읽을 수 없음"},
	}
	next := MoverData{
		Date: "2026-12-03",
		Gaps: map[string]string{tossInvestorRankings: "읽을 수 없음"},
	}
	got := mergeMoverGaps(prev, fetch, next)
	if len(got.Listed) != 0 || len(got.Stale) != 0 {
		t.Fatalf("without a previous success nothing is kept: %+v", got)
	}
	section := buildMovers(got, kstAt(9, 30, 30))
	wantGap := tossInvestorRankings + " 미수집 · 읽을 수 없음"
	found := false
	for _, gap := range section.Gap {
		if gap == wantGap {
			found = true
		}
		if strings.Contains(gap, "갱신 실패") {
			t.Errorf("never-read input rendered as a refresh failure: %q", gap)
		}
	}
	if !found {
		t.Errorf("gaps = %q, want %q", section.Gap, wantGap)
	}
}

// An outage longer than one snapshot cycle reuses the same kept values with
// the first failure's basis instead of dropping them as missing.
func TestMergeMoverGapsKeepsValuesAcrossRepeatedFailures(t *testing.T) {
	first := kstAt(9, 30, 15)
	second := kstAt(9, 31, 0)
	bars := minuteBars(0, 29, 500000, 700, 20*time.Second, nil)
	prev := MoverData{
		Date:   "2026-12-03",
		Listed: []ListedSymbol{{Symbol: "012330", Source: tossInvestorRankings}},
		Bars:   map[string][]MoverBar{"267260": bars},
	}
	fail := func() MoverData {
		return MoverData{
			Date: "2026-12-03",
			Bars: map[string][]MoverBar{},
			Gaps: map[string]string{
				tossInvestorRankings: "읽을 수 없음",
				"분봉":                 "읽을 수 없음",
			},
		}
	}
	once := mergeMoverGaps(prev, first, fail())
	if len(once.Listed) != 1 || len(once.Bars["267260"]) != len(bars) {
		t.Fatalf("first failure kept %+v", once)
	}
	again := mergeMoverGaps(once, second, fail())
	kept := false
	for _, l := range again.Listed {
		if l.Symbol == "012330" && l.Source == tossInvestorRankings {
			kept = true
		}
	}
	if !kept || len(again.Bars["267260"]) != len(bars) {
		t.Fatalf("second failure dropped the kept values: %+v", again)
	}
	for _, key := range []string{tossInvestorRankings, "분봉"} {
		if again.Stale[key] != first {
			t.Errorf("stale basis %q = %v, want the first failure's fetch %v", key, again.Stale[key], first)
		}
	}
	section := buildMovers(again, kstAt(9, 32, 0))
	for _, gap := range section.Gap {
		if strings.Contains(gap, "미수집") {
			t.Errorf("repeated failure rendered as missing: %q", gap)
		}
	}
}

// A failure for an input the previous fetch never held values for records
// no 갱신 실패 basis: the gap stays 미수집 even though the previous fetch
// itself succeeded (e.g. usual skipped before the open, or no symbols yet).
func TestMergeMoverGapsMarksStaleOnlyWhenValuesCarried(t *testing.T) {
	fetch := kstAt(9, 5, 0)
	prev := MoverData{Date: "2026-12-03"}
	next := MoverData{
		Date: "2026-12-03",
		Gaps: map[string]string{
			"동시각 거래대금": "읽을 수 없음",
			"분봉":       "읽을 수 없음",
		},
	}
	got := mergeMoverGaps(prev, fetch, next)
	if len(got.Stale) != 0 {
		t.Fatalf("stale without carried values = %+v, want none", got.Stale)
	}
	section := buildMovers(got, kstAt(9, 6, 0))
	for _, gap := range section.Gap {
		if strings.Contains(gap, "갱신 실패") {
			t.Errorf("valueless input rendered as a refresh failure: %q", gap)
		}
		if !strings.Contains(gap, "미수집") {
			t.Errorf("valueless input must read 미수집: %q", gap)
		}
	}
}

// A double bar outage labels both inputs 갱신 실패 on the first failure and
// keeps both labels on repeated failures: the two keys share one Bars map,
// so the label must not depend on which key copies first.
func TestMergeMoverGapsMarksBothBarInputsOnRepeatedDoubleFailures(t *testing.T) {
	first := kstAt(9, 30, 15)
	second := kstAt(9, 31, 0)
	bars := minuteBars(0, 29, 500000, 700, 20*time.Second, nil)
	prev := MoverData{
		Date: "2026-12-03",
		Bars: map[string][]MoverBar{"267260": bars, "012330": {{}}},
	}
	fail := func() MoverData {
		return MoverData{
			Date: "2026-12-03",
			Bars: map[string][]MoverBar{},
			Gaps: map[string]string{
				"분봉":       "읽을 수 없음",
				"분봉 존재 여부": "읽을 수 없음",
			},
		}
	}
	for round, fetch := range []time.Time{first, second} {
		prev = mergeMoverGaps(prev, fetch, fail())
		for _, key := range []string{"분봉", "분봉 존재 여부"} {
			if prev.Stale[key] != first {
				t.Fatalf("round %d: stale basis %q = %v, want the first fetch %v", round, key, prev.Stale[key], first)
			}
		}
		if len(prev.Bars["267260"]) != len(bars) || len(prev.Bars["012330"]) != 1 {
			t.Fatalf("round %d: kept bars = %+v", round, prev.Bars)
		}
		section := buildMovers(prev, kstAt(9, 32, 0))
		for _, gap := range section.Gap {
			if strings.Contains(gap, "미수집") {
				t.Fatalf("round %d: kept input rendered as missing: %q", round, gap)
			}
		}
	}
}

type moverFake struct {
	data    MoverData
	capture *MoverCapture
	err     error
}

func (f moverFake) ReadMovers(context.Context, time.Time) (MoverData, error) { return f.data, f.err }
func (f moverFake) ReadCapture(_ context.Context, _, _ string) (*MoverCapture, error) {
	return f.capture, nil
}

func TestBoardRendersMoversAboveCandidatesAndOnlyForKR(t *testing.T) {
	data, now := moversFixture()
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	rank := 1
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930", Name: "삼성전자", Rank: &rank, BuyStrength: "377/500"}}
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(f, nil, WithMovers(moverFake{data: data}), withTestLatest(run))
	if err != nil {
		t.Fatal(err)
	}
	board := request(t, h, "GET", "/", false, 200)
	requireText(t, board, "후보 점수표", `<a href="/movers?market=kr`)
	rejectText(t, board, `id="movers"`, "HD현대일렉트릭", `hx-get="/movers`)
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, "오늘 움직임", "HD현대일렉트릭", "15분 46초", "수집됨", "수집 대상 아님", "출처 · 토스 투자자 순위", "분봉", "▁", "09:29 521,000", "전일 대비", "세션 시가 대비", `href="/symbol?board=buy&amp;market=kr&amp;name=HD%ED%98%84%EB%8C%80%EC%9D%BC%EB%A0%89%ED%8A%B8%EB%A6%AD&amp;symbol=267260"`, "후보 점수표", `movers-cards`)
	data.Bars["267260"] = nil
	body = request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, `<span class="muted">미수집</span>`)
	requireText(t, request(t, h, "GET", "/movers?market=kr&run="+runID, false, 200), "오늘 움직임", `href="/?board=buy&amp;market=kr&amp;run=`+runID)
	rejectText(t, request(t, h, "GET", "/?market=kr&run="+runID, true, 200), `id="movers"`, "오늘 움직임")
	usMovers, usErr := NewWithDataUseReader(&fixture{run: testRun("us")}, nil, WithMovers(moverFake{data: data}), withTestLatest(testRun("us")))
	if usErr != nil {
		t.Fatal(usErr)
	}
	usBody := request(t, usMovers, "GET", "/movers?market=us", false, 200)
	requireText(t, usBody, "국내부터 제공합니다")
	rejectText(t, usBody, `id="movers"`)
	request(t, usMovers, "GET", "/movers?market=us", true, 404)
}

func TestBoardMoversReadFailureStillRendersBoard(t *testing.T) {
	run := testRun("kr")
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, _ := NewWithDataUseReader(f, nil, WithMovers(moverFake{err: errors.New("boom")}), withTestLatest(run))
	board := request(t, h, "GET", "/", false, 200)
	requireText(t, board, "후보 컷오프")
	rejectText(t, board, "움직임 자료를 불러올 수 없습니다")
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, "움직임 자료를 불러올 수 없습니다")
	rejectText(t, body, "boom")
}

func TestBoardWithoutMoverSourceIsUnchanged(t *testing.T) {
	run := testRun("kr")
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h := handlerFor(t, f)
	rejectText(t, request(t, h, "GET", "/", false, 200), `id="movers"`)
	body := request(t, h, "GET", "/movers?market=kr", false, 200)
	requireText(t, body, "오늘 움직임 자료가 연결되지 않았습니다", "후보 점수표는 그대로 볼 수 있습니다")
	rejectText(t, body, `id="movers"`)
	request(t, h, "GET", "/movers?market=kr", true, 404)
}

func timelineRun(id string, cutoff time.Time, rows map[string][]at.ScoringRow) at.ScoringRun {
	return at.ScoringRun{
		ScoringRunSummary: at.ScoringRunSummary{ID: id, Market: "kr", Session: "regular", CutoffAt: cutoff, StoredAt: cutoff},
		Boards:            rows,
		States:            map[string]at.ScoringBoardState{"buy": {State: "ranked"}, "sell": {State: "ranked"}},
	}
}

func TestSymbolTimelineSeparatesNewEntryAndAddOn(t *testing.T) {
	r1, r2 := 3, 5
	early := timelineRun("aaaaaaaa-1111-4111-8111-111111111111", kstAt(9, 0, 0), map[string][]at.ScoringRow{
		"buy": {{Symbol: "267260", Rank: &r1, BuyStrength: "300/500"}},
	})
	later := timelineRun("bbbbbbbb-1111-4111-8111-111111111111", kstAt(9, 10, 0), map[string][]at.ScoringRow{
		"buy": {
			{Symbol: "267260", RowKind: "new_entry", Rank: &r1, BuyStrength: "377/500"},
			{Symbol: "267260", RowKind: "add_on", Rank: &r2, BuyStrength: "250/500", ExclusionReason: "market_risk"},
		},
		"sell": {{Symbol: "267260", ReduceBasis: "100/500", ReduceReason: "insufficient_coverage"}},
	})
	capture := &MoverCapture{Symbol: "267260", CapturedAt: kstAt(9, 6, 12)}
	// Supplied out of order: the builder sorts by cutoff.
	section := buildTimeline("2026-12-03", "267260", capture, []at.ScoringRun{later, early})
	if len(section.Entries) != 4 || !section.Entries[0].Capture {
		t.Fatalf("entries = %+v", section.Entries)
	}
	if section.SkippedBeforeCapture != 1 {
		t.Errorf("skipped = %d", section.SkippedBeforeCapture)
	}
	var kinds []string
	for _, e := range section.Entries[1:] {
		kinds = append(kinds, e.Board+"/"+e.RowKind+"/"+e.Rank)
		if e.RunID != "bbbbbbbb" {
			t.Errorf("entry from run %s", e.RunID)
		}
	}
	want := []string{"매수 후보/신규 진입/3", "매수 후보/추가 매수/5", "감축//—"}
	if strings.Join(kinds, "|") != strings.Join(want, "|") {
		t.Errorf("entries = %v, want %v", kinds, want)
	}
	if got := strings.Join(section.Entries[2].Reasons, ","); !strings.Contains(got, "순위 제외") {
		t.Errorf("add_on reasons = %q", got)
	}
}

func TestSymbolPageRendersTimelineInTimeOrder(t *testing.T) {
	r1, r2 := 3, 5
	run := timelineRun(runID, kstAt(9, 10, 0), map[string][]at.ScoringRow{
		"buy": {
			{Symbol: "267260", Name: "HD현대일렉트릭", RowKind: "new_entry", Rank: &r1, BuyStrength: "377/500"},
			{Symbol: "267260", Name: "HD현대일렉트릭", RowKind: "add_on", Rank: &r2, BuyStrength: "250/500"},
		},
	})
	nowFunc = func() time.Time { return kstAt(9, 30, 0) }
	t.Cleanup(func() { nowFunc = time.Now })
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(f, nil, WithMovers(moverFake{capture: &MoverCapture{Symbol: "267260", CapturedAt: kstAt(9, 6, 12)}}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/symbol?detail=retro&market=kr&run="+runID+"&symbol=267260", false, 200)
	requireText(t, body, "발견 → 판단 시간축", "09:06:12</strong> 최초 포착", "신규 진입", "추가 매수")
	if strings.Count(body, `data-kind="candidate"`) != 2 {
		t.Errorf("want two separate judgements, body has %d", strings.Count(body, `data-kind="candidate"`))
	}
	if strings.Index(body, `data-kind="capture"`) > strings.Index(body, `data-kind="candidate"`) {
		t.Error("capture must precede candidate rows")
	}
	rejectText(t, request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?detail=retro&market=kr&run="+runID+"&symbol=267260", false, 200), "발견 → 판단")
}

func TestMoverDelayUsesObservedVenueSession(t *testing.T) {
	for _, tc := range []struct {
		name, venue, segment string
		bar, now             time.Time
		want                 string
	}{
		{"KRX close before KRX after", "KRX", "KRX_REGULAR", kstAt(15, 29, 0), kstAt(15, 47, 0), ""},
		{"KRX regular-only symbol during NXT after", "KRX", "KRX_REGULAR", kstAt(15, 29, 0), kstAt(17, 0, 0), ""},
		{"KRX after minute overdue", "KRX", "KRX_AFTER", kstAt(16, 0, 0), kstAt(16, 17, 0), CoverageDelayed},
		{"NXT after minute overdue", "NTX", "NXT_POST", kstAt(15, 40, 0), kstAt(15, 57, 0), CoverageDelayed},
		{"NXT overlap finished before KRX", "NTX", "NXT_OVERLAP", kstAt(15, 19, 0), kstAt(15, 50, 0), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const symbol = "425420"
			data := MoverData{
				Captures: []MoverCapture{{Symbol: symbol, CapturedAt: tc.bar}},
				Bars:     map[string][]MoverBar{symbol: {{At: tc.bar, Venue: tc.venue, Segment: tc.segment, Close: 54600}}},
			}
			if got := rowOf(t, buildMovers(data, tc.now), symbol).State; got != tc.want {
				t.Errorf("state = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestMoverRefreshSeconds(t *testing.T) {
	day := func(d, h, m, s int) time.Time { return time.Date(2026, 12, d, h, m, s, 0, kst) }
	for _, tc := range []struct {
		name string
		now  time.Time
		want int
	}{
		{"Thursday 07:59:50", day(3, 7, 59, 50), 15},
		{"Thursday 07:50", day(3, 7, 50, 0), 300},
		{"Thursday 08:00", day(3, 8, 0, 0), 15},
		{"Thursday 07:59:59", day(3, 7, 59, 59), 15},
		{"Thursday 20:00", day(3, 20, 0, 0), 15},
		{"Thursday 20:00:01", day(3, 20, 0, 1), 15},
		{"Thursday 20:00:59", day(3, 20, 0, 59), 15},
		{"Thursday 20:01:00", day(3, 20, 1, 0), 300},
		{"Friday 21:00", day(4, 21, 0, 0), 300},
		{"Saturday", day(5, 10, 0, 0), 300},
		{"Sunday 23:58", day(6, 23, 58, 0), 300},
		{"Monday 07:58", day(7, 7, 58, 0), 120},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := moverRefreshSeconds(tc.now); got != tc.want {
				t.Errorf("moverRefreshSeconds(%v) = %d, want %d", tc.now, got, tc.want)
			}
		})
	}
}

func TestMoverLagCellShowsEndedSession(t *testing.T) {
	const symbol = "005930"
	for _, tc := range []struct {
		name, venue, segment string
		bar, now             time.Time
		wantLag, wantState   string
	}{
		{"KRX regular before end", "KRX", "KRX_REGULAR", kstAt(15, 0, 0), kstAt(15, 10, 0), "9분 00초", ""},
		{"KRX regular at end within basis", "KRX", "KRX_REGULAR", kstAt(15, 21, 0), kstAt(15, 30, 0), "세션 종료", ""},
		{"KRX regular after end within basis", "KRX", "KRX_REGULAR", kstAt(15, 21, 0), kstAt(18, 0, 0), "세션 종료", ""},
		{"KRX regular at end beyond basis", "KRX", "KRX_REGULAR", kstAt(15, 10, 0), kstAt(15, 30, 0), "세션 종료 때 19분 00초", CoverageDelayed},
		{"KRX after before end", "KRX", "KRX_AFTER", kstAt(19, 0, 0), kstAt(19, 10, 0), "9분 00초", ""},
		{"KRX after at end within basis", "KRX", "KRX_AFTER", kstAt(19, 51, 0), kstAt(20, 0, 0), "세션 종료", ""},
		{"KRX after at end beyond basis", "KRX", "KRX_AFTER", kstAt(19, 40, 0), kstAt(20, 0, 0), "세션 종료 때 19분 00초", CoverageDelayed},
		{"NXT after before end", "NTX", "NXT_POST", kstAt(19, 0, 0), kstAt(19, 10, 0), "9분 00초", ""},
		{"NXT after at end within basis", "NTX", "NXT_POST", kstAt(19, 51, 0), kstAt(20, 0, 0), "세션 종료", ""},
		{"NXT after at end beyond basis", "NTX", "NXT_POST", kstAt(19, 40, 0), kstAt(20, 0, 0), "세션 종료 때 19분 00초", CoverageDelayed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := MoverData{
				Captures: []MoverCapture{{Symbol: symbol, CapturedAt: tc.bar}},
				Bars:     map[string][]MoverBar{symbol: {{At: tc.bar, Venue: tc.venue, Segment: tc.segment, Close: 54600}}},
			}
			row := rowOf(t, buildMovers(data, tc.now), symbol)
			if row.CurrentLag != tc.wantLag || row.State != tc.wantState {
				t.Errorf("lag/state = %q/%q, want %q/%q", row.CurrentLag, row.State, tc.wantLag, tc.wantState)
			}
		})
	}
}

func TestMoverUnknownNTXBarsUseNXTPostSession(t *testing.T) {
	at := func(h, m int) time.Time { return kstAt(h, m, 0) }
	data := MoverData{
		Captures: []MoverCapture{
			{Symbol: "A", CapturedAt: at(15, 40)},
			{Symbol: "B", CapturedAt: at(15, 25)},
			{Symbol: "C", CapturedAt: at(15, 45)},
		},
		Bars: map[string][]MoverBar{
			"A": {
				{At: at(15, 40), Venue: "NTX", Segment: "UNKNOWN", Open: 100, Close: 105},
				{At: at(15, 45), Venue: "NTX", Segment: "UNKNOWN", Open: 105, Close: 110},
			},
			"B": {{At: at(15, 25), Venue: "NTX", Segment: "UNKNOWN", Open: 100, Close: 105}},
			"C": {{At: at(15, 45), Venue: "KRX", Segment: "UNKNOWN", Open: 100, Close: 105}},
		},
	}
	section := buildMovers(data, at(15, 50))
	a := rowOf(t, section, "A")
	if a.Session != "세션 미확인" || !strings.Contains(a.MinuteBasis, "세션 미확인") || strings.Contains(a.MinuteBasis, "NXT 애프터") {
		t.Errorf("stored session changed: session=%q basis=%q", a.Session, a.MinuteBasis)
	}
	if a.Move5.Text != "+4.76%" {
		t.Errorf("Move5 = %q/%q, want +4.76%%", a.Move5.Text, a.Move5.Reason)
	}
	if a.ChangeOpen.Text != "+10.00%" {
		t.Errorf("ChangeOpen = %q/%q, want +10.00%%", a.ChangeOpen.Text, a.ChangeOpen.Reason)
	}
	if a.CurrentLag != "4분 00초" || a.State != "" {
		t.Errorf("lag/state = %q/%q, want 4분 00초/empty", a.CurrentLag, a.State)
	}
	for _, symbol := range []string{"B", "C"} {
		row := rowOf(t, section, symbol)
		if row.CurrentLag != "" || row.State != "" {
			t.Errorf("%s lag/state = %q/%q, want no basis", symbol, row.CurrentLag, row.State)
		}
	}
}
