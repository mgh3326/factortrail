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

func TestMoverCoverageStatesFor20261203(t *testing.T) {
	data, now := moversFixture()
	section := buildMovers(data, now)
	got := map[string]string{
		"267260": rowOf(t, section, "267260").State,
		"034020": rowOf(t, section, "034020").State,
		"012330": rowOf(t, section, "012330").State,
	}
	want := map[string]string{"267260": CoverageReceiptDelayed, "034020": CoverageCaptured, "012330": CoverageNotSelected}
	for symbol, state := range want {
		if got[symbol] != state {
			t.Errorf("%s = %s, want %s", symbol, got[symbol], state)
		}
	}
	hd := rowOf(t, section, "267260")
	if hd.CapturedAt != "09:06:12" || hd.FirstReceipt != "09:21:58" || hd.ReceiptDelay != "15분 46초" {
		t.Errorf("267260 capture/receipt = %s / %s / %s", hd.CapturedAt, hd.FirstReceipt, hd.ReceiptDelay)
	}
	doosan := rowOf(t, section, "034020")
	if doosan.FirstReceipt != "09:26:27" {
		t.Errorf("034020 first receipt = %s", doosan.FirstReceipt)
	}
	if rowOf(t, section, "012330").ListedSource != "토스 투자자 순위" {
		t.Error("not_selected row must name the source that listed it")
	}
}

func TestMoverMinuteCellShowsSparklineOrShortReason(t *testing.T) {
	data, now := moversFixture()
	section := buildMovers(data, now)
	bar := rowOf(t, section, "267260").MinuteBar
	if !strings.Contains(bar, "· 09:29 521000") || !strings.ContainsAny(bar, "▁▂▃▄▅▆▇█") {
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
	wantPrevClose := "기준 2026-12-02 KRX 정규장 종가 493000 (KRX 공식)"
	if hd.ChangePrevClose.Text != "+5.68%" || hd.ChangePrevClose.Reason != wantPrevClose {
		t.Errorf("vs prev close = %+v, want reason %q", hd.ChangePrevClose, wantPrevClose)
	}
	if hd.ChangeOpen.Text != "+4.20%" || !strings.Contains(hd.ChangeOpen.Reason, "시가 500000") {
		t.Errorf("vs open = %+v", hd.ChangeOpen)
	}
	if hd.ChangePrevClose.Text == hd.ChangeOpen.Text {
		t.Error("two references collapsed into one number")
	}
	if hd.Venue != "KRX" || hd.Session != "KRX 정규장" {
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
	if got := rowOf(t, section, "267260").ChangePrevClose.Reason; got != "기준 2026-12-02 KRX 정규장 종가 493000 (저장 일봉)" {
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
	if row.Last.Text != "521000" || row.Move15.Text != "+2.06%" || row.FirstReceipt != "09:21:58" {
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
	if row.Last.Text != "521000" || row.Move5.Text != "+0.68%" {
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
	requireText(t, body, "오늘 움직임", "HD현대일렉트릭", "수신 지연", "수집됨", "수집 대상 아님", "출처 · 토스 투자자 순위", "분봉", "▁", "09:29 521000", "전일 종가 대비", "세션 시가 대비", `href="/symbol?board=buy&amp;market=kr&amp;name=HD%ED%98%84%EB%8C%80%EC%9D%BC%EB%A0%89%ED%8A%B8%EB%A6%AD&amp;symbol=267260"`, "후보 점수표", `movers-cards`)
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
	body := request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=267260", false, 200)
	requireText(t, body, "발견 → 판단 시간축", "09:06:12</strong> 최초 포착", "신규 진입", "추가 매수")
	if strings.Count(body, `data-kind="candidate"`) != 2 {
		t.Errorf("want two separate judgements, body has %d", strings.Count(body, `data-kind="candidate"`))
	}
	if strings.Index(body, `data-kind="capture"`) > strings.Index(body, `data-kind="candidate"`) {
		t.Error("capture must precede candidate rows")
	}
	rejectText(t, request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=kr&run="+runID+"&symbol=267260", false, 200), "발견 → 판단")
}
