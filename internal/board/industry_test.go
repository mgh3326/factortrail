package board

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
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

// fixtureOfficialDays are the sessions on which the official feed is complete.
func fixtureOfficialDays(sessions []string) []string { return sessions[len(sessions)-10:] }

// industryMember grows its close by the daily growth g, so a sector's return
// order is its growth order in every period.
func industryMember(symbol, sector, name string, sessions []string, g float64) IndustryMember {
	m := IndustryMember{Symbol: symbol, Name: symbol + "종목", SectorKey: sector, SectorName: name, Bars: map[string]IndustryBar{}}
	price := 10000.0
	for _, d := range sessions {
		at, _ := industrySettledAt(d)
		bar := IndustryBar{Close: price, StoredAt: at.Add(10 * time.Hour)} // next morning
		official, shares := price, 1e6
		bar.Official, bar.OfficialShares = &official, &shares
		m.Bars[d] = bar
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
	f.bars.OfficialDays = fixtureOfficialDays(sessions)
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

// tossFixed answers every session with the same Toss ranking or reason.
func tossFixed(toss *IndustryToss, reason string) func(string) (*IndustryToss, string) {
	return func(string) (*IndustryToss, string) { return toss, reason }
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
	v := BuildIndustry(f.bars, tossFixed(nil, "토스 스냅샷 없음"), industryNow)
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
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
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
		official := bar.Close
		bar.Official = &official
		m.Bars[prev] = bar
		cur := m.Bars[last]
		cur.Close = 10000 * (1 + pct/100)
		curOfficial := cur.Close
		cur.Official = &curOfficial
		m.Bars[last] = cur
	}
	set("S200", 12)
	set("S201", 5)
	set("S202", 1)
	set("S203", -2)
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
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
	with := BuildIndustry(f.bars, tossFixed(toss, ""), industryNow)
	without := BuildIndustry(f.bars, tossFixed(nil, "토스 스냅샷 없음"), industryNow)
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
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "라업종")
	if row.Rank != 0 || row.Strength.Text != "" || !strings.Contains(row.Strength.Reason, "판정 불가") || !strings.Contains(row.Strength.Reason, "1y") {
		t.Errorf("strength = %+v rank %d, want 판정 불가 naming 1y", row.Strength, row.Rank)
	}
	if row.Rising.Text != "" || !strings.Contains(row.Rising.Reason, "판정 불가") || !strings.Contains(row.Rising.Reason, "1/4") {
		t.Errorf("rising = %+v", row.Rising)
	}
	if len(row.Leaders) != 0 || !strings.Contains(row.LeadersReason, "판정 불가") || !strings.Contains(row.LeadersReason, "1/4") {
		t.Errorf("leaders = %+v (%q): a missing member could lead, so the column is not judged", row.Leaders, row.LeadersReason)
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
	if v := BuildIndustry(f.bars, tossFixed(nil, ""), early); v.AsOf != "2026-12-08" {
		t.Errorf("as-of before settlement = %q, want 2026-12-08", v.AsOf)
	}
	last, prev := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]

	// A candle stored after 20:00 with no official close yet may still be a
	// provisional value that a provider request wrote: not confirmed. The
	// board falls back to the session before, whose bars all have official
	// closes.
	for i := range f.bars.Members {
		bar := f.bars.Members[i].Bars[last]
		bar.Official, bar.OfficialShares = nil, nil
		bar.StoredAt = time.Date(2026, 12, 9, 20, 5, 0, 0, kst)
		f.bars.Members[i].Bars[last] = bar
	}
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if v.State != "ready" || v.AsOf != prev {
		t.Fatalf("as-of = %q state %q, want fallback to %s", v.AsOf, v.State, prev)
	}
	for _, sector := range []string{"S1", "S4"} {
		members := industryMemberList(f.bars, v, sector, industryNow)
		if members == nil || members.AsOf != prev {
			t.Fatalf("member list must use the same as-of session as the ranking: %+v", members)
		}
	}

	// An official close that disagrees with the candle leaves that bar out.
	f = newIndustryFixture()
	for i := range f.bars.Members {
		if f.bars.Members[i].SectorKey == "S2" {
			bar := f.bars.Members[i].Bars[last]
			wrong := bar.Close * 1.1
			bar.Official = &wrong
			f.bars.Members[i].Bars[last] = bar
		}
	}
	v = BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rank != 0 || row.Covered != 0 || !strings.Contains(row.Strength.Reason, "판정 불가") {
		t.Errorf("mismatching official close was trusted: rank %d covered %d %+v", row.Rank, row.Covered, row.Strength)
	}
	if industryRowByName(t, v, "가업종").Rank != 1 {
		t.Errorf("confirmed sectors must still rank")
	}

	// A base-date candle with no official close is unconfirmed however late
	// it was written: write time is not settlement evidence.
	f = newIndustryFixture()
	base := f.sessions[len(f.sessions)-1-21]
	for i := range f.bars.Members {
		if f.bars.Members[i].SectorKey == "S3" {
			bar := f.bars.Members[i].Bars[base]
			bar.Official, bar.OfficialShares = nil, nil
			bar.StoredAt = time.Date(2026, 12, 9, 12, 0, 0, 0, kst)
			f.bars.Members[i].Bars[base] = bar
			for gap := 1; gap <= industryAnchorGap; gap++ {
				delete(f.bars.Members[i].Bars, f.sessions[len(f.sessions)-1-21-gap])
			}
		}
	}
	v = BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row = industryRowByName(t, v, "다업종")
	if row.Rank != 0 || !strings.Contains(row.Strength.Reason, "1m") {
		t.Errorf("a late-written candle without an official close was trusted: rank %d %+v", row.Rank, row.Strength)
	}

	// No official close anywhere: nothing is confirmed, and the board says so.
	f = newIndustryFixture()
	for i := range f.bars.Members {
		for d, bar := range f.bars.Members[i].Bars {
			bar.Official, bar.OfficialShares = nil, nil
			f.bars.Members[i].Bars[d] = bar
		}
	}
	if v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow); v.State != "unavailable" || len(v.Rows) != 0 {
		t.Errorf("without official closes: %+v", v)
	}
}

// request2 builds the member list the way the page does.
func request2(t *testing.T, f industryFixture, key string, v IndustryView) *IndustrySector {
	t.Helper()
	return industryMemberList(f.bars, v, key, industryNow)
}

func TestIndustryMarketWideShortCoverageHasNoRows(t *testing.T) {
	f := newIndustryFixture()
	f.bars.Universe = len(f.bars.Members) * 3 // two in three active symbols have no sector
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if v.State != "unavailable" || len(v.Rows) != 0 || !strings.Contains(v.Reason, "매핑") {
		t.Errorf("sector mapping gap: %+v", v)
	}
	// Half the members lack bars for every candidate session.
	f = newIndustryFixture()
	last := f.sessions[len(f.sessions)-1]
	for i := range f.bars.Members {
		if i%2 == 0 {
			for _, date := range f.sessions[len(f.sessions)-industryAsOfCandidates:] {
				delete(f.bars.Members[i].Bars, date)
			}
		}
	}
	v = BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if v.State != "unavailable" || len(v.Rows) != 0 || !strings.Contains(v.Reason, last) {
		t.Errorf("missing newest bars: %+v", v)
	}
	if v := BuildIndustry(IndustryBars{}, tossFixed(nil, ""), industryNow); v.State != "unavailable" || v.Reason == "" {
		t.Errorf("no sessions: %+v", v)
	}
}

// One symbol with no candle on a session (a halt) must neither remove the
// session nor make the previous-session comparison use an older close.
func TestIndustryOneSymbolGapKeepsSessionOffsets(t *testing.T) {
	f := newIndustryFixture()
	prev := f.sessions[len(f.sessions)-2]
	delete(f.member("S200").Bars, prev)
	for _, d := range f.sessions[:100] {
		delete(f.member("S200").Bars, d)
	}
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text == "" || !strings.Contains(row.Rising.Text, "/3)") {
		t.Errorf("rising = %+v: the halted member is left out, the others compare with %s", row.Rising, prev)
	}
	for _, l := range row.Leaders {
		if l.Symbol == "S200" {
			t.Errorf("a member with no previous-session bar cannot lead")
		}
	}
	if row.Rank != 2 {
		t.Errorf("rank = %d, want 2: one member's gap must not move the sector", row.Rank)
	}
}

// Float addition is not associative: the same returns must give the same
// mean, and so the same tie, whatever order the members arrive in.
func TestIndustryEqualReturnsTieWhateverTheMemberOrder(t *testing.T) {
	sessions := industrySessions("2026-12-09", 300)
	growth := []float64{0.0012, 0.0031, 0.0007, 0.0049, 0.0023, 0.0017, 0.0041}
	members := func(key string, order []int) []IndustryMember {
		var out []IndustryMember
		for _, i := range order {
			out = append(out, industryMember(fmt.Sprintf("%s%d", key, i), key, key+"업종", sessions, growth[i]))
		}
		return out
	}
	// A and B hold the same returns (member symbols differ only by sector);
	// B's members arrive in the opposite order.
	in := IndustryBars{Sessions: sessions, OfficialDays: fixtureOfficialDays(sessions)}
	in.Members = append(in.Members, members("A", []int{0, 1, 2, 3, 4, 5, 6})...)
	// B's symbols run the other way round, so symbol order (the board's
	// canonical member order) lists B's returns in a different order than A's.
	for k, i := range []int{6, 5, 4, 3, 2, 1, 0} {
		in.Members = append(in.Members, industryMember(fmt.Sprintf("B%d", k), "B", "B업종", sessions, growth[i]))
	}
	in.Members = append(in.Members, industryMember("C0", "C", "C업종", sessions, 0.0001), industryMember("D0", "D", "D업종", sessions, 0.0002))
	in.Universe = len(in.Members)
	v := BuildIndustry(in, tossFixed(nil, ""), industryNow)
	ra, rb := industryRowByName(t, v, "A업종"), industryRowByName(t, v, "B업종")
	if ra.Strength.Text == "" || ra.Strength.Text != rb.Strength.Text || ra.Rank == rb.Rank {
		t.Errorf("same returns must tie on score and be split only by key: %q (rank %d) vs %q (rank %d)", ra.Strength.Text, ra.Rank, rb.Strength.Text, rb.Rank)
	}
	if ra.Rank != 1 || rb.Rank != 2 {
		t.Errorf("tie order = %d,%d, want key order 1,2", ra.Rank, rb.Rank)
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

// Official rows confirm only their own bars. A history made of isolated
// imports on exactly the needed dates ranks; losing one needed date removes
// that period for the sector, and no neighbouring day, run or row count
// stands in for it.
func TestIndustryHistoricalImportsConfirmOnlyTheirOwnRows(t *testing.T) {
	f := newIndustryFixture()
	last := len(f.sessions) - 1
	needed := map[string]bool{f.sessions[last]: true, f.sessions[last-1]: true}
	for _, p := range industryPeriods {
		needed[f.sessions[last-p.Offset]] = true
	}
	strip := func(f *industryFixture, keep func(string) bool) {
		for i := range f.bars.Members {
			for d, bar := range f.bars.Members[i].Bars {
				if !keep(d) {
					bar.Official, bar.OfficialShares = nil, nil
					f.bars.Members[i].Bars[d] = bar
				}
			}
		}
	}
	strip(&f, func(d string) bool { return needed[d] })
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if v.State != "ready" || industryRowByName(t, v, "가업종").Rank != 1 || industryRowByName(t, v, "라업종").Rank != 4 {
		t.Fatalf("isolated imports on the needed dates must rank: %+v", v.Rows)
	}
	// Remove the 3m base date for one sector: its anchors have no evidence.
	g := newIndustryFixture()
	strip(&g, func(d string) bool { return needed[d] })
	for i := range g.bars.Members {
		if g.bars.Members[i].SectorKey == "S2" {
			bar := g.bars.Members[i].Bars[g.sessions[last-63]]
			bar.Official, bar.OfficialShares = nil, nil
			g.bars.Members[i].Bars[g.sessions[last-63]] = bar
		}
	}
	v = BuildIndustry(g.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rank != 0 || !strings.Contains(row.Strength.Reason, "3m") {
		t.Errorf("a missing official close on the 3m base date must leave 나업종 unranked: %+v", row)
	}
	if industryRowByName(t, v, "가업종").Rank != 1 {
		t.Errorf("an unrelated sector must keep its rank")
	}
}

// Monday and Wednesday are official, Tuesday is a session whose official rows
// are missing or cover one market only: Tuesday's candles stay unconfirmed
// and Wednesday is never compared with Monday.
func TestIndustryMissedOfficialDayLeavesItsBarsUnconfirmed(t *testing.T) {
	f := newIndustryFixture()
	last, tue := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	mon := f.sessions[len(f.sessions)-3]
	for i := range f.bars.Members {
		m := f.bars.Members[i]
		// every symbol: Monday 100, Tuesday 90, Wednesday 99; Tuesday has no
		// official row for the whole market (the collection failed).
		set := func(date string, close float64, official bool) {
			bar := m.Bars[date]
			bar.Close = close
			o, sh := close, 1e6
			if official {
				bar.Official, bar.OfficialShares = &o, &sh
			} else {
				bar.Official, bar.OfficialShares = nil, nil
			}
			m.Bars[date] = bar
		}
		set(mon, 100, true)
		set(tue, 90, false)
		set(last, 99, true)
	}
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text != "" || !strings.Contains(row.Rising.Reason, "판정 불가") {
		t.Errorf("Wednesday was compared across the unconfirmed Tuesday: %+v", row.Rising)
	}
	if len(row.Leaders) != 0 {
		t.Errorf("leaders across the gap: %+v", row.Leaders)
	}
	// KOSPI-only Tuesday: half of the members have an official row.
	for i := range f.bars.Members {
		if i%2 == 0 {
			m := f.bars.Members[i]
			bar := m.Bars[tue]
			o, sh := bar.Close, 1e6
			bar.Official, bar.OfficialShares = &o, &sh
			m.Bars[tue] = bar
		}
	}
	v = BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row = industryRowByName(t, v, "나업종")
	if row.Rising.Text != "" || !strings.Contains(row.Rising.Reason, "2/4") {
		t.Errorf("a one-market Tuesday must not reach 70%%: %+v", row.Rising)
	}
}

// A session the basket missed but the official feed has is still a session:
// Wednesday's previous session is that Tuesday, not Monday.
func TestIndustrySessionFromOfficialDaysStaysOnTheCalendar(t *testing.T) {
	f := newIndustryFixture()
	last, tue := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	for i := range f.bars.Members {
		bar := f.bars.Members[i].Bars[tue]
		bar.Close = 100
		o := 100.0
		bar.Official = &o
		f.bars.Members[i].Bars[tue] = bar
		cur := f.bars.Members[i].Bars[last]
		cur.Close = 110
		c := 110.0
		cur.Official = &c
		f.bars.Members[i].Bars[last] = cur
	}
	var basket []string
	for _, d := range f.bars.Sessions {
		if d != tue { // the basket had an outage that day
			basket = append(basket, d)
		}
	}
	f.bars.Sessions = basket
	f.bars.OfficialDays = append(f.bars.OfficialDays, tue)
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text != "100% (4/4)" || !strings.Contains(row.Leaders[0].Change, "10.00") {
		t.Errorf("Wednesday must compare with the official-only Tuesday: %+v leaders %+v", row.Rising, row.Leaders)
	}
}

// A split changes the listed share count. Two raw closes on different share
// counts are not a move, whatever their size: the pair is left out of
// breadth, leaders and the member detail, and out of every strength period.
func TestIndustrySplitIsNotAMove(t *testing.T) {
	f := newIndustryFixture()
	last, prev := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	set := func(m *IndustryMember, date string, close, shares float64) {
		bar := m.Bars[date]
		o, sh := close, shares
		bar.Close, bar.Official, bar.OfficialShares = close, &o, &sh
		m.Bars[date] = bar
	}
	// S200: 2-for-1 split between the two sessions: raw 100 -> 50.
	set(f.member("S200"), prev, 100, 1e6)
	set(f.member("S200"), last, 50, 2e6)
	// S201: a small move on the same shares, not a split (+4%).
	set(f.member("S201"), prev, 100, 1e6)
	set(f.member("S201"), last, 104, 1e6)
	// S202: +1%. S203: no previous-session bar at all.
	set(f.member("S202"), prev, 100, 1e6)
	set(f.member("S202"), last, 101, 1e6)
	delete(f.member("S203").Bars, prev)
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text != "" || !strings.Contains(row.Rising.Reason, "2/4") {
		t.Errorf("rising = %+v: the split pair and the missing pair are left out (2/4 is below 70%%)", row.Rising)
	}
	members := industryMemberList(f.bars, v, "S2", industryNow)
	reasons := map[string]string{}
	for _, m := range members.Members {
		reasons[m.Symbol] = m.Change.Text + "|" + m.Change.Reason
	}
	if !strings.Contains(reasons["S200"], "가격 기준이 달라") || strings.Contains(reasons["S200"], "일봉이 없습니다") {
		t.Errorf("split pair reason = %q: must say the bases differ, not that a bar is missing", reasons["S200"])
	}
	if !strings.Contains(reasons["S203"], "직전 세션 확정 일봉이 없습니다") {
		t.Errorf("missing pair reason = %q", reasons["S203"])
	}
	if !strings.Contains(reasons["S201"], "+4.00%") {
		t.Errorf("an ordinary move must show: %q", reasons["S201"])
	}
	for _, l := range row.Leaders {
		if l.Symbol == "S200" {
			t.Errorf("a split pair led: %+v", l)
		}
	}

	// The same split inside a strength window: the base bar is on the old
	// share count, so the member leaves that period (and the sector, when
	// too few members remain).
	g := newIndustryFixture()
	base := g.sessions[len(g.sessions)-1-21]
	for _, sym := range []string{"S200", "S201"} {
		for gap := 0; gap <= industryAnchorGap; gap++ {
			d := g.sessions[len(g.sessions)-1-21-gap]
			bar := g.member(sym).Bars[d]
			half := 5e5
			bar.OfficialShares = &half
			g.member(sym).Bars[d] = bar
		}
	}
	_ = base
	v = BuildIndustry(g.bars, tossFixed(nil, ""), industryNow)
	row = industryRowByName(t, v, "나업종")
	if row.Rank != 0 || !strings.Contains(row.Strength.Reason, "1m") || !strings.Contains(row.Strength.Reason, "가격 기준이 달라") {
		t.Errorf("a split inside the 1m window must leave the sector unjudged for strength: %+v", row.Strength)
	}
}

// industrySource counts reads and lets a test change what they return.
type industrySource struct {
	mu                  sync.Mutex
	bars                IndustryBars
	barsErr             error
	barDelay, tossDelay time.Duration
	tossErr             error
	toss                *IndustryToss
	barCalls            int
	tossDates           []string
	onBars              func()
	sawCanceled         bool
}

func (s *industrySource) ReadIndustryBars(ctx context.Context, now time.Time) (IndustryBars, error) {
	s.mu.Lock()
	s.barCalls++
	hook, delay, bars, err := s.onBars, s.barDelay, s.bars, s.barsErr
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	time.Sleep(delay)
	if ctx.Err() != nil {
		s.mu.Lock()
		s.sawCanceled = true
		s.mu.Unlock()
		return IndustryBars{}, ctx.Err()
	}
	return bars, err
}

func (s *industrySource) ReadIndustryToss(ctx context.Context, date string) (*IndustryToss, error) {
	s.mu.Lock()
	s.tossDates = append(s.tossDates, date)
	delay, err, toss := s.tossDelay, s.tossErr, s.toss
	s.mu.Unlock()
	time.Sleep(delay)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return toss, err
}

func (s *industrySource) set(f func(*industrySource)) { s.mu.Lock(); f(s); s.mu.Unlock() }

func TestIndustryCacheIgnoresClientCancel(t *testing.T) {
	f := newIndustryFixture()
	ctx, cancel := context.WithCancel(context.Background())
	src := &industrySource{bars: f.bars, onBars: cancel}
	c := &industryCache{}
	sn := c.load(ctx, src, industryNow)
	if sn.err != nil || len(sn.bars.Members) == 0 || src.sawCanceled {
		t.Fatalf("a client that disconnects during the bar read must not fail it: err %v canceled %v", sn.err, src.sawCanceled)
	}
	// and during a Toss read
	src2 := &industrySource{bars: f.bars, tossDelay: 20 * time.Millisecond}
	ctx2, cancel2 := context.WithCancel(context.Background())
	go func() { time.Sleep(5 * time.Millisecond); cancel2() }()
	sn = c.load(ctx2, src2, industryNow)
	for date, e := range sn.toss {
		if e.failed {
			t.Errorf("a canceled client failed the Toss read for %s", date)
		}
	}
	if again := c.load(context.Background(), src, industryNow.Add(time.Second)); again != sn && src.barCalls != 1 {
		t.Errorf("cached success was read again: %d bar reads", src.barCalls)
	}
}

// The shared selection crosses 20:00 KST even when the read before it had no
// row for the session that just became eligible, and never moves backwards.
func TestIndustryCacheRefreshesAtTheSettlementBoundary(t *testing.T) {
	f := newIndustryFixture()
	// the outgoing read knows sessions only up to 12-08
	older := f.bars
	older.Sessions = f.sessions[:len(f.sessions)-1]
	older.OfficialDays = nil
	src := &industrySource{bars: older}
	c := &industryCache{}
	before := time.Date(2026, 12, 9, 19, 59, 59, 0, kst)
	c.load(context.Background(), src, before)
	c.load(context.Background(), src, before.Add(500*time.Millisecond))
	if src.barCalls != 1 {
		t.Fatalf("reads before the boundary = %d, want 1", src.barCalls)
	}
	sn := c.load(context.Background(), src, time.Date(2026, 12, 9, 20, 0, 1, 0, kst))
	if src.barCalls != 2 {
		t.Errorf("reads after the boundary = %d, want a fresh read even though no row showed the new session", src.barCalls)
	}
	// a request queued behind the refresh carries an older clock
	late := c.load(context.Background(), src, time.Date(2026, 12, 9, 19, 59, 0, 0, kst))
	if late != sn || late.selectedAt.Before(time.Date(2026, 12, 9, 20, 0, 1, 0, kst)) {
		t.Errorf("an older request moved the shared selection back to %s", late.selectedAt)
	}
}

// Failed reads retry on their own deadline, measured from the end of the
// attempt; a failed Toss read is retried alone while the bars stay cached.
func TestIndustryCacheRetriesEachFailureOnItsOwnDeadline(t *testing.T) {
	f := newIndustryFixture()
	bad := &industrySource{barsErr: errors.New("down"), barDelay: 80 * time.Millisecond}
	c := &industryCache{failTTL: 50 * time.Millisecond}
	c.load(context.Background(), bad, industryNow)
	c.load(context.Background(), bad, industryNow.Add(60*time.Millisecond))
	if bad.barCalls != 1 {
		t.Errorf("bar reads = %d, want 1: the deadline starts when the 80 ms attempt ended", bad.barCalls)
	}
	c.load(context.Background(), bad, industryNow.Add(200*time.Millisecond))
	if bad.barCalls != 2 {
		t.Errorf("bar reads = %d, want a retry after the failure deadline", bad.barCalls)
	}

	src := &industrySource{bars: f.bars, tossErr: errors.New("down"), tossDelay: 80 * time.Millisecond}
	c = &industryCache{failTTL: 50 * time.Millisecond}
	c.load(context.Background(), src, industryNow)
	firstToss := len(src.tossDates)
	c.load(context.Background(), src, industryNow.Add(60*time.Millisecond))
	if len(src.tossDates) != firstToss {
		t.Errorf("Toss reads = %d, want %d: the retry deadline starts when the slow attempt ended", len(src.tossDates), firstToss)
	}
	src.set(func(s *industrySource) {
		s.tossErr = nil
		s.toss = &IndustryToss{SnapshotAt: industryNow, Rows: []IndustryTossRow{{Rank: 1, Name: "가업종"}}}
	})
	sn := c.load(context.Background(), src, industryNow.Add(300*time.Millisecond))
	if src.barCalls != 1 {
		t.Errorf("bar reads = %d: a Toss failure must not repeat the healthy bar read", src.barCalls)
	}
	if t0, _ := sn.tossFor(f.sessions[len(f.sessions)-1]); t0 == nil {
		t.Errorf("Toss did not recover after its retry")
	}
	// a successful empty result is cached with the bars, not retried
	empty := &industrySource{bars: f.bars}
	c = &industryCache{failTTL: 50 * time.Millisecond}
	c.load(context.Background(), empty, industryNow)
	n := len(empty.tossDates)
	c.load(context.Background(), empty, industryNow.Add(time.Second))
	if len(empty.tossDates) != n {
		t.Errorf("an empty Toss snapshot was re-read: %d -> %d", n, len(empty.tossDates))
	}
}

// Production today: official closes for the newest sessions only. The page must
// say which strength windows lack evidence, for every window, and keep the
// rank 판정 불가 instead of ranking from what it could not confirm.
func TestIndustryRankGateNamesEveryWindowWithoutEvidence(t *testing.T) {
	f := newIndustryFixture()
	if v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow); !v.RankReady || !strings.Contains(v.RankGate, "1y 100%") {
		t.Fatalf("complete evidence: %q ready %v", v.RankGate, v.RankReady)
	}
	last := len(f.sessions) - 1
	for i := range f.bars.Members {
		for j, d := range f.sessions {
			if j < last-9 { // only the newest ten sessions have official rows
				bar := f.bars.Members[i].Bars[d]
				bar.Official, bar.OfficialShares = nil, nil
				f.bars.Members[i].Bars[d] = bar
			}
		}
	}
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if v.RankReady || !strings.Contains(v.RankGate, "1m 0%") || !strings.Contains(v.RankGate, "1y 0%") || !strings.Contains(v.RankGate, "판정 불가") {
		t.Errorf("gate = %q ready %v", v.RankGate, v.RankReady)
	}
	row := industryRowByName(t, v, "가업종")
	for _, w := range []string{"1m", "3m", "6m", "1y"} {
		if !strings.Contains(row.Strength.Reason, w+" 수익률") {
			t.Errorf("row reason must name the %s window: %q", w, row.Strength.Reason)
		}
	}
	if row.Rank != 0 || row.Rising.Text == "" {
		t.Errorf("breadth must still show while the rank cannot: %+v", row)
	}
	page := request(t, industryHandler(t, WithIndustry(industryFake{bars: f.bars})), "GET", "/industry?market=kr", false, 200)
	requireText(t, page, "data-rank-gate", "1m 0%")
}

// A KOSDAQ-only official import (far below 2,000 rows) still proves Tuesday
// was a session: Wednesday is compared with Tuesday where both are confirmed,
// never with Monday.
func TestIndustryPartialOfficialDayStillOnTheCalendar(t *testing.T) {
	f := newIndustryFixture()
	last, tue := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	mon := f.sessions[len(f.sessions)-3]
	for i := range f.bars.Members {
		m := f.bars.Members[i]
		set := func(date string, close float64, official bool) {
			bar := m.Bars[date]
			bar.Close = close
			if official {
				o, sh := close, 1e6
				bar.Official, bar.OfficialShares = &o, &sh
			} else {
				bar.Official, bar.OfficialShares = nil, nil
			}
			m.Bars[date] = bar
		}
		set(mon, 100, true)
		set(tue, 110, true) // every member has an official Tuesday close
		set(last, 105, true)
	}
	var basket []string
	for _, d := range f.bars.Sessions {
		if d != tue { // the basket missed Tuesday
			basket = append(basket, d)
		}
	}
	f.bars.Sessions = basket
	f.bars.OfficialDays = append(f.bars.OfficialDays, tue) // a partial import: still any valid close
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text != "0% (0/4)" || !strings.Contains(row.Leaders[0].Change, "-4.55") {
		t.Errorf("Wednesday 105 vs Tuesday 110 is down 4.55%%, not up 5%% vs Monday: %+v leaders %+v", row.Rising, row.Leaders)
	}
}

func TestIndustryRankReadinessMatchesPublication(t *testing.T) {
	for _, tc := range []struct {
		name         string
		missing      func(int) int
		extra        int
		wantCoverage string
	}{
		{"market window below threshold", func(sector int) int {
			if sector == 3 {
				return 3
			}
			return -1
		}, 4, "1y 60%"},
		{"no sector has all windows", func(sector int) int { return sector }, 0, "1y 75%"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newIndustryFixture()
			for i := 0; i < tc.extra; i++ {
				f.bars.Members = append(f.bars.Members, industryMember(fmt.Sprintf("extra%d", i), "S4", "라업종", f.sessions, 0.001))
				f.bars.Universe++
			}
			for i, m := range f.bars.Members {
				p := tc.missing(min(i/4, 3))
				if p < 0 {
					continue
				}
				idx := len(f.sessions) - 1 - industryPeriods[p].Offset
				for gap := 0; gap <= industryAnchorGap; gap++ {
					delete(m.Bars, f.sessions[idx-gap])
				}
			}
			v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
			if v.RankReady || !strings.Contains(v.RankGate, tc.wantCoverage) || !strings.Contains(v.RankGate, "판정 불가") {
				t.Errorf("ready=%v gate=%q", v.RankReady, v.RankGate)
			}
			for _, row := range v.Rows {
				if row.Rank != 0 || row.Strength.Text != "" || row.Strength.Reason == "" || row.Rising.Text == "" || len(row.Leaders) == 0 {
					t.Errorf("unexpected row %+v", row)
				}
			}
		})
	}
}

func TestIndustryAsOfSkipsPartialOfficialDay(t *testing.T) {
	f := newIndustryFixture()
	last := len(f.sessions) - 1
	mon, tue, wed := f.sessions[last-2], f.sessions[last-1], f.sessions[last]
	f.bars.Sessions = append(append([]string(nil), f.sessions[:last-1]...), wed)
	f.bars.OfficialDays = []string{mon, tue}
	for i, m := range f.bars.Members {
		delete(m.Bars, wed)
		if i > 0 {
			delete(m.Bars, tue)
		}
	}
	dates := IndustryBarDates(IndustryMergeSessions(f.bars.Sessions, f.bars.OfficialDays), industryNow)
	required := []string{mon, tue, wed}
	for _, p := range industryPeriods {
		required = append(required, f.sessions[last-2-p.Offset-industryAnchorGap])
	}
	for _, date := range required {
		if !slices.Contains(dates, date) {
			t.Errorf("missing requested date %s", date)
		}
	}
	src := &industrySource{bars: f.bars}
	c := &industryCache{}
	sn := c.load(context.Background(), src, industryNow)
	v := BuildIndustry(sn.bars, sn.tossFor, sn.selectedAt)
	if v.AsOf != mon || v.State != "ready" || industryMemberList(sn.bars, v, "S1", sn.selectedAt) == nil {
		t.Errorf("view state=%s as-of=%s, want ready on %s", v.State, v.AsOf, mon)
	}
	if !slices.Equal(src.tossDates, []string{mon}) {
		t.Errorf("Toss dates %v, want only %s", src.tossDates, mon)
	}

	h := industryHandler(t, WithIndustry(industryFake{bars: f.bars}))
	requireText(t, request(t, h, "GET", "/industry?market=kr&sector=S1", false, 200),
		"가업종 구성 종목", "기준 세션 "+mon)
}
