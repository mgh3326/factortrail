package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// industryNow is 2026-12-09 21:00 KST: the 12-09 session has settled, so the
// newest confirmed session is 12-09 unless a test marks it otherwise.
var industryNow = time.Date(2026, 12, 9, 21, 0, 0, 0, kst)

// industrySessions returns n weekday dates ending at last (ascending).
func industrySessions(last string, n int) []string {
	day, _ := time.ParseInLocation(time.DateOnly, last, kst)
	var out []string
	for len(out) < n {
		if day.Weekday() != time.Saturday && day.Weekday() != time.Sunday {
			out = append(out, day.Format(time.DateOnly))
		}
		day = day.AddDate(0, 0, -1)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// industryMember grows its close by the daily growth g, so a sector's return
// order is its growth order in every period.
func industryMember(symbol, sector, name string, sessions []string, g float64) IndustryMember {
	m := IndustryMember{Symbol: symbol, Name: symbol + "종목", SectorKey: sector, SectorName: name, Bars: map[string]IndustryBar{}}
	price := 10000.0
	for _, d := range sessions {
		at, _ := industrySettledAt(d)
		m.Bars[d] = IndustryBar{Close: price, StoredAt: at.Add(time.Hour)}
		price *= 1 + g
	}
	return m
}

type industryFixture struct {
	sessions []string
	bars     IndustryBars
}

// newIndustryFixture has four sectors whose growth orders them 가>나>다>라.
func newIndustryFixture() industryFixture {
	sessions := industrySessions("2026-12-09", 300)
	f := industryFixture{sessions: sessions}
	growth := map[string]float64{"S1": 0.004, "S2": 0.003, "S3": 0.002, "S4": 0.001}
	names := map[string]string{"S1": "가업종", "S2": "나업종", "S3": "다업종", "S4": "라업종"}
	for _, key := range []string{"S1", "S2", "S3", "S4"} {
		for i := 0; i < 4; i++ {
			f.bars.Members = append(f.bars.Members, industryMember(fmt.Sprintf("%s0%d", key, i), key, names[key], sessions, growth[key]))
		}
	}
	f.bars.Sessions = sessions
	f.bars.Universe = len(f.bars.Members)
	return f
}

func (f *industryFixture) member(symbol string) *IndustryMember {
	for i := range f.bars.Members {
		if f.bars.Members[i].Symbol == symbol {
			return &f.bars.Members[i]
		}
	}
	panic("no member " + symbol)
}

func industryRowByName(t *testing.T, v IndustryView, name string) IndustryRow {
	t.Helper()
	for _, r := range v.Rows {
		if r.Name == name {
			return r
		}
	}
	t.Fatalf("no row %s in %+v", name, v.Rows)
	return IndustryRow{}
}

func TestIndustryRankOrderFromConfirmedBars(t *testing.T) {
	f := newIndustryFixture()
	v := BuildIndustry(f.bars, nil, "토스 스냅샷 없음", industryNow)
	if v.State != "ready" || v.AsOf != "2026-12-09" {
		t.Fatalf("state %q as-of %q reason %q", v.State, v.AsOf, v.Reason)
	}
	var order []string
	for _, r := range v.Rows {
		order = append(order, fmt.Sprintf("%d:%s", r.Rank, r.Name))
	}
	if got := strings.Join(order, " "); got != "1:가업종 2:나업종 3:다업종 4:라업종" {
		t.Fatalf("rank order = %s", got)
	}
	if got := v.Rows[0].Strength.Text; got != "100.0" {
		t.Errorf("top score = %q, want 100.0", got)
	}
	if got := v.Rows[3].Strength.Text; got != "0.0" {
		t.Errorf("bottom score = %q, want 0.0", got)
	}
	if !strings.Contains(v.Rows[0].Strength.Reason, "2026-12-09") || !strings.Contains(v.Basis, "확정 일봉") {
		t.Errorf("value must carry its session date and basis: %q / %q", v.Rows[0].Strength.Reason, v.Basis)
	}
}

func TestIndustryRankIgnoresInputOrder(t *testing.T) {
	f := newIndustryFixture()
	for i, j := 0, len(f.bars.Members)-1; i < j; i, j = i+1, j-1 {
		f.bars.Members[i], f.bars.Members[j] = f.bars.Members[j], f.bars.Members[i]
	}
	v := BuildIndustry(f.bars, nil, "", industryNow)
	if v.Rows[0].Name != "가업종" || v.Rows[3].Name != "라업종" {
		t.Fatalf("order changed with input order: %+v", v.Rows)
	}
}

func TestIndustryRisingShareAndLeaders(t *testing.T) {
	f := newIndustryFixture()
	last, prev := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	// 나업종: one member falls on the as-of session, one jumps hardest.
	set := func(symbol string, pct float64) {
		m := f.member(symbol)
		bar := m.Bars[prev]
		bar.Close = 10000
		m.Bars[prev] = bar
		cur := m.Bars[last]
		cur.Close = 10000 * (1 + pct/100)
		m.Bars[last] = cur
	}
	set("S200", 12)
	set("S201", 5)
	set("S202", 1)
	set("S203", -2)
	v := BuildIndustry(f.bars, nil, "", industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text != "75% (3/4)" {
		t.Errorf("rising share = %q, want 75%% (3/4)", row.Rising.Text)
	}
	if !strings.Contains(row.Rising.Reason, last) {
		t.Errorf("rising share must name its session: %q", row.Rising.Reason)
	}
	var got []string
	for _, l := range row.Leaders {
		got = append(got, l.Symbol+" "+l.Change)
	}
	if want := "S200 +12.00% S201 +5.00% S202 +1.00%"; strings.Join(got, " ") != want {
		t.Errorf("leaders = %v, want %s", got, want)
	}
	if !strings.HasPrefix(row.Leaders[0].URL, "/symbol?") || !strings.Contains(row.Leaders[0].URL, "symbol=S200") {
		t.Errorf("leader must link to the symbol detail: %q", row.Leaders[0].URL)
	}
}

func TestIndustryTossColumnIsSeparateFromOurRank(t *testing.T) {
	f := newIndustryFixture()
	rate := 0.053
	toss := &IndustryToss{SnapshotAt: time.Date(2026, 12, 9, 15, 20, 0, 0, kst), Rows: []IndustryTossRow{
		{Rank: 1, Name: "라업종", ChangeRate: &rate},
		{Rank: 2, Name: "다 업종"},
		{Rank: 3, Name: "토스에만 있는 업종"},
	}}
	with := BuildIndustry(f.bars, toss, "", industryNow)
	without := BuildIndustry(f.bars, nil, "토스 스냅샷 없음", industryNow)
	for i := range with.Rows {
		if with.Rows[i].Name != without.Rows[i].Name || with.Rows[i].Rank != without.Rows[i].Rank || with.Rows[i].Strength != without.Rows[i].Strength {
			t.Fatalf("Toss data changed our ranking: %+v vs %+v", with.Rows[i], without.Rows[i])
		}
	}
	last := industryRowByName(t, with, "라업종")
	if last.Rank != 4 || last.Toss.Text != "1위 · +5.30%" {
		t.Errorf("라업종 rank %d toss %q: Toss rank 1 must not lift ours", last.Rank, last.Toss.Text)
	}
	if got := industryRowByName(t, with, "다업종").Toss.Text; got != "2위" {
		t.Errorf("다업종 toss = %q (name match ignores spaces)", got)
	}
	if m := industryRowByName(t, with, "가업종").Toss; m.Text != "" || m.Reason == "" {
		t.Errorf("unmatched sector must say why: %+v", m)
	}
	if !strings.Contains(with.TossBasis, "15:20") || !strings.Contains(with.TossBasis, "합치지 않") {
		t.Errorf("Toss basis = %q", with.TossBasis)
	}
	none := industryRowByName(t, without, "가업종").Toss
	if none.Text != "" || !strings.Contains(none.Reason, "판정 불가") || !strings.Contains(none.Reason, "토스 스냅샷 없음") {
		t.Errorf("missing Toss snapshot = %+v", none)
	}
}

func TestIndustryShortCoverageIsNotJudged(t *testing.T) {
	f := newIndustryFixture()
	// 라업종: only one of four members keeps the 1y base bars, and only one
	// has the previous session's bar next to the as-of one.
	last, prev := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	for _, sym := range []string{"S401", "S402", "S403"} {
		m := f.member(sym)
		for _, d := range f.sessions[:60] {
			delete(m.Bars, d)
		}
	}
	for _, sym := range []string{"S401", "S402", "S403"} {
		delete(f.member(sym).Bars, prev)
	}
	v := BuildIndustry(f.bars, nil, "", industryNow)
	row := industryRowByName(t, v, "라업종")
	if row.Rank != 0 || row.Strength.Text != "" || !strings.Contains(row.Strength.Reason, "판정 불가") || !strings.Contains(row.Strength.Reason, "1y") {
		t.Errorf("strength = %+v rank %d, want 판정 불가 naming 1y", row.Strength, row.Rank)
	}
	if row.Rising.Text != "" || !strings.Contains(row.Rising.Reason, "판정 불가") || !strings.Contains(row.Rising.Reason, "1/4") {
		t.Errorf("rising = %+v", row.Rising)
	}
	if len(row.Leaders) != 1 || row.Leaders[0].Symbol != "S400" {
		t.Errorf("leaders = %+v: only members with both bars can lead", row.Leaders)
	}
	if v.Rows[len(v.Rows)-1].Name != "라업종" || v.Rows[0].Rank != 1 {
		t.Errorf("unranked sector must sort after ranked ones: %+v", v.Rows)
	}
	// the other sectors are still ranked among themselves
	if industryRowByName(t, v, "가업종").Rank != 1 || industryRowByName(t, v, "다업종").Rank != 3 {
		t.Errorf("ranks changed: %+v", v.Rows)
	}
	_ = last
}

func TestIndustryUnconfirmedBarsAreNotUsed(t *testing.T) {
	// Before the 12-09 settlement the newest session is 12-08, even though a
	// 12-09 bar is already stored.
	f := newIndustryFixture()
	early := time.Date(2026, 12, 9, 16, 0, 0, 0, kst)
	v := BuildIndustry(f.bars, nil, "", early)
	if v.AsOf != "2026-12-08" {
		t.Errorf("as-of before settlement = %q, want 2026-12-08", v.AsOf)
	}
	// A bar whose value was last stored before its own settlement is still
	// provisional: every as-of bar like that leaves the sector unjudged.
	f = newIndustryFixture()
	last := f.sessions[len(f.sessions)-1]
	for i := range f.bars.Members {
		if f.bars.Members[i].SectorKey == "S2" {
			bar := f.bars.Members[i].Bars[last]
			bar.StoredAt = time.Date(2026, 12, 9, 15, 40, 0, 0, kst)
			f.bars.Members[i].Bars[last] = bar
		}
	}
	v = BuildIndustry(f.bars, nil, "", industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rank != 0 || row.Covered != 0 || !strings.Contains(row.Strength.Reason, "판정 불가") {
		t.Errorf("provisional bars were used: rank %d covered %d %+v", row.Rank, row.Covered, row.Strength)
	}
	if industryRowByName(t, v, "가업종").Rank != 1 {
		t.Errorf("confirmed sectors must still rank")
	}
}

func TestIndustryMarketWideShortCoverageHasNoRows(t *testing.T) {
	f := newIndustryFixture()
	f.bars.Universe = len(f.bars.Members) * 3 // two in three active symbols have no sector
	v := BuildIndustry(f.bars, nil, "", industryNow)
	if v.State != "unavailable" || len(v.Rows) != 0 || !strings.Contains(v.Reason, "매핑") {
		t.Errorf("sector mapping gap: %+v", v)
	}
	f = newIndustryFixture()
	last := f.sessions[len(f.sessions)-1]
	for i := range f.bars.Members {
		if i%2 == 0 {
			delete(f.bars.Members[i].Bars, last)
		}
	}
	v = BuildIndustry(f.bars, nil, "", industryNow)
	if v.State != "unavailable" || len(v.Rows) != 0 || !strings.Contains(v.Reason, last) {
		t.Errorf("missing newest bars: %+v", v)
	}
	if v := BuildIndustry(IndustryBars{}, nil, "", industryNow); v.State != "unavailable" || v.Reason == "" {
		t.Errorf("no sessions: %+v", v)
	}
}

func TestIndustryBarDatesCoverEveryBaseAndAnchor(t *testing.T) {
	sessions := industrySessions("2026-12-09", 300)
	dates := IndustryBarDates(sessions, industryNow)
	have := map[string]bool{}
	for _, d := range dates {
		have[d] = true
	}
	last := len(sessions) - 1
	need := []int{last, last - 1}
	for _, p := range industryPeriods {
		for gap := 0; gap <= industryAnchorGap; gap++ {
			need = append(need, last-p.Offset-gap)
		}
	}
	for _, i := range need {
		if !have[sessions[i]] {
			t.Errorf("date %s (session %d from the end) is not fetched", sessions[i], last-i)
		}
	}
	if len(dates) > 30 {
		t.Errorf("fetches %d dates, want a few dozen at most", len(dates))
	}
}

type industryFake struct {
	bars   IndustryBars
	toss   *IndustryToss
	err    error
	tossEr error
}

func (f industryFake) ReadIndustryBars(context.Context, time.Time) (IndustryBars, error) {
	return f.bars, f.err
}
func (f industryFake) ReadIndustryToss(context.Context, string) (*IndustryToss, error) {
	return f.toss, f.tossEr
}

func industryHandler(t *testing.T, opts ...Option) http.Handler {
	t.Helper()
	nowFunc = func() time.Time { return industryNow }
	t.Cleanup(func() { nowFunc = time.Now })
	run := testRun("kr")
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h, err := NewWithDataUseReader(f, nil, append(opts, withTestLatest(run))...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestIndustryTabPageLinksSectorsAndStocks(t *testing.T) {
	f := newIndustryFixture()
	rate := 0.0123
	toss := &IndustryToss{SnapshotAt: time.Date(2026, 12, 9, 15, 20, 0, 0, kst), Rows: []IndustryTossRow{{Rank: 4, Name: "가업종", ChangeRate: &rate}}}
	h := industryHandler(t, WithIndustry(industryFake{bars: f.bars, toss: toss}))

	// the tab is on the shared screen switch
	requireText(t, request(t, h, "GET", "/", false, 200), `href="/industry?market=kr"`, ">산업</a>")

	page := request(t, h, "GET", "/industry?market=kr", false, 200)
	requireText(t, page, "<h1>산업</h1>", `aria-current="page">산업`, "기준 세션 2026-12-09", "확정 일봉",
		"가업종", "나업종", "토스 비교", "4위 · &#43;1.23%", "상승 종목 비율", "대표 종목",
		`href="/industry?market=kr&amp;sector=S1"`, `href="/symbol?board=buy&amp;market=kr&amp;name=`)
	if strings.Index(page, "가업종") > strings.Index(page, "나업종") {
		t.Error("sectors must list in rank order")
	}

	members := request(t, h, "GET", "/industry?market=kr&sector=S2", false, 200)
	requireText(t, members, "나업종 구성 종목", "S200종목", "S203종목", "기준 세션 2026-12-09",
		`href="/symbol?board=buy&amp;market=kr&amp;name=`, "symbol=S200", `href="/industry?market=kr"`)
	rejectText(t, members, "S100종목")
	request(t, h, "GET", "/industry?market=kr&sector=NOPE", false, 404)
}

func TestIndustryTabStates(t *testing.T) {
	f := newIndustryFixture()
	noSource := industryHandler(t)
	requireText(t, request(t, noSource, "GET", "/industry?market=kr", false, 200), "산업 자료가 연결되지 않았습니다", "후보 점수표는 그대로 볼 수 있습니다")

	h := industryHandler(t, WithIndustry(industryFake{bars: f.bars}))
	requireText(t, request(t, h, "GET", "/industry?market=us", false, 200), "국내부터 제공합니다")
	request(t, h, "GET", "/industry?market=xx", false, 404)
	body := request(t, h, "GET", "/industry?market=kr", false, 200)
	requireText(t, body, "판정 불가 · 2026-12-09 세션에 수신한 토스 섹터 순위 스냅샷이 없습니다")

	failing := industryHandler(t, WithIndustry(industryFake{err: errors.New("boom password=secret")}))
	body = request(t, failing, "GET", "/industry?market=kr", false, 200)
	requireText(t, body, "판정 불가", "일봉 자료를 읽지 못했습니다")
	rejectText(t, body, "boom", "secret")
	request(t, failing, "GET", "/industry?market=kr&sector=S1", false, 404)

	// a Toss read failure leaves our ranking in place
	tossDown := industryHandler(t, WithIndustry(industryFake{bars: f.bars, tossEr: errors.New("down")}))
	body = request(t, tossDown, "GET", "/industry?market=kr", false, 200)
	requireText(t, body, "1", "가업종", "토스 섹터 순위를 읽지 못했습니다")
}
