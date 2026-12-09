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

// industryOfficialFrom is the oldest session with an official close in the
// fixtures: the newest ten sessions, like the stored table.
func fixtureOfficialFrom(sessions []string) string { return sessions[len(sessions)-10] }

// fixtureOfficialDays are the sessions whose official closes are complete.
func fixtureOfficialDays(sessions []string) []string { return sessions[len(sessions)-10:] }

// industryMember grows its close by the daily growth g, so a sector's return
// order is its growth order in every period.
func industryMember(symbol, sector, name string, sessions []string, g float64) IndustryMember {
	m := IndustryMember{Symbol: symbol, Name: symbol + "종목", SectorKey: sector, SectorName: name, Bars: map[string]IndustryBar{}}
	price := 10000.0
	for _, d := range sessions {
		at, _ := industrySettledAt(d)
		bar := IndustryBar{Close: price, StoredAt: at.Add(10 * time.Hour)} // next morning
		if d >= fixtureOfficialFrom(sessions) {
			official := price
			bar.Official = &official
		}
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
	// board falls back to the session before, whose bars are all official.
	for i := range f.bars.Members {
		bar := f.bars.Members[i].Bars[last]
		bar.Official = nil
		bar.StoredAt = time.Date(2026, 12, 9, 20, 5, 0, 0, kst)
		f.bars.Members[i].Bars[last] = bar
	}
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if v.State != "ready" || v.AsOf != prev {
		t.Fatalf("as-of = %q state %q, want fallback to %s", v.AsOf, v.State, prev)
	}
	for _, sector := range []string{"S1", "S4"} {
		members := request2(t, f, sector, v)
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

	// Older than the official table: a bar stored the evening of its own
	// session is not evidence; one stored after the session day is.
	f = newIndustryFixture()
	base := f.sessions[len(f.sessions)-1-21]
	for i := range f.bars.Members {
		if f.bars.Members[i].SectorKey == "S3" {
			bar := f.bars.Members[i].Bars[base]
			at, _ := industrySettledAt(base)
			bar.StoredAt = at.Add(time.Hour)
			f.bars.Members[i].Bars[base] = bar
			for gap := 1; gap <= industryAnchorGap; gap++ {
				delete(f.bars.Members[i].Bars, f.sessions[len(f.sessions)-1-21-gap])
			}
		}
	}
	v = BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row = industryRowByName(t, v, "다업종")
	if row.Rank != 0 || !strings.Contains(row.Strength.Reason, "1m") {
		t.Errorf("same-evening old bars were trusted: rank %d %+v", row.Rank, row.Strength)
	}

	// No official table at all: nothing can be confirmed.
	f = newIndustryFixture()
	f.bars.OfficialDays = nil
	if v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow); v.State != "unavailable" || !strings.Contains(v.Reason, "krx_official_daily") {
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
	// Half of the members lack the newest two sessions' bars: neither may
	// serve as the as-of session.
	f = newIndustryFixture()
	last, prev := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	for i := range f.bars.Members {
		if i%2 == 0 {
			delete(f.bars.Members[i].Bars, last)
			delete(f.bars.Members[i].Bars, prev)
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

type industryCountingFake struct {
	industryFake
	calls  int
	cancel func()
	sawErr func(context.Context) error
}

func (f *industryCountingFake) ReadIndustryBars(ctx context.Context, now time.Time) (IndustryBars, error) {
	f.calls++
	if f.cancel != nil {
		f.cancel() // the initiating client disconnects while the read runs
	}
	if err := ctx.Err(); err != nil {
		return IndustryBars{}, err
	}
	return f.industryFake.ReadIndustryBars(ctx, now)
}

func TestIndustryCacheIgnoresClientCancelAndSettlementBoundary(t *testing.T) {
	f := newIndustryFixture()
	ctx, cancel := context.WithCancel(context.Background())
	src := &industryCountingFake{industryFake: industryFake{bars: f.bars}, cancel: cancel}
	c := &industryCache{}
	bars, _, err := c.load(ctx, src, industryNow)
	if err != nil || len(bars.Members) == 0 {
		t.Fatalf("a canceled client must not fail the shared read: %v", err)
	}
	if _, _, err := c.load(context.Background(), src, industryNow.Add(time.Second)); err != nil || src.calls != 1 {
		t.Errorf("second load: err %v, %d reads, want a cached success", err, src.calls)
	}

	// A fill just before the 12-09 settlement is not reused after it: the
	// bar dates and Toss snapshot were chosen for the older session.
	src = &industryCountingFake{industryFake: industryFake{bars: f.bars}}
	c = &industryCache{}
	before := time.Date(2026, 12, 9, 19, 59, 59, 0, kst)
	c.load(context.Background(), src, before)
	c.load(context.Background(), src, before.Add(500*time.Millisecond))
	if src.calls != 1 {
		t.Fatalf("reads before the boundary = %d, want 1", src.calls)
	}
	c.load(context.Background(), src, time.Date(2026, 12, 9, 20, 0, 1, 0, kst))
	if src.calls != 2 {
		t.Errorf("reads after the boundary = %d, want a fresh read", src.calls)
	}

	// A failed read is retried soon, not held for the full TTL.
	bad := &industryCountingFake{industryFake: industryFake{err: errors.New("down")}}
	c = &industryCache{}
	c.load(context.Background(), bad, industryNow)
	c.load(context.Background(), bad, industryNow.Add(time.Second))
	c.load(context.Background(), bad, industryNow.Add(industryFailTTL+time.Second))
	if bad.calls != 2 {
		t.Errorf("failed reads = %d, want 2 (cached briefly, then retried)", bad.calls)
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

// An isolated official import far from the recent feed must not move the
// feed's start: the stored bars between them keep their evidence.
func TestIndustryOldOfficialBackfillDoesNotMoveTheFeedStart(t *testing.T) {
	f := newIndustryFixture()
	base := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	old := f.sessions[100]
	f.bars.OfficialDays = append([]string{old}, f.bars.OfficialDays...)
	for i := range f.bars.Members {
		bar := f.bars.Members[i].Bars[old]
		official := bar.Close
		bar.Official = &official
		f.bars.Members[i].Bars[old] = bar
	}
	got := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	if got.State != "ready" || len(got.Rows) != len(base.Rows) {
		t.Fatalf("a historical import changed the board: %+v", got)
	}
	for i := range got.Rows {
		if got.Rows[i].Rank != base.Rows[i].Rank || got.Rows[i].Strength != base.Rows[i].Strength {
			t.Errorf("row %d changed after an old official import: %+v vs %+v", i, got.Rows[i], base.Rows[i])
		}
	}
	if from := industryOfficialFrom(f.sessions, f.bars.OfficialDays); from != fixtureOfficialFrom(f.sessions) {
		t.Errorf("feed start = %s, want %s", from, fixtureOfficialFrom(f.sessions))
	}
	// An official row that disagrees still removes that one bar, nothing else.
	wrong := f.member("S100").Bars[old].Close * 2
	bar := f.member("S100").Bars[old]
	bar.Official = &wrong
	f.member("S100").Bars[old] = bar
	if v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow); industryRowByName(t, v, "가업종").Rank != 1 {
		t.Errorf("one bad historical bar must not remove the sector: %+v", v.Rows[0])
	}
}

func TestIndustryOfficialFeedStartIsTheUnbrokenRun(t *testing.T) {
	sessions := industrySessions("2026-12-09", 30)
	days := append([]string{sessions[2]}, sessions[20:28]...) // an old import, then the run
	if got := industryOfficialFrom(sessions, days); got != sessions[20] {
		t.Errorf("start = %s, want %s", got, sessions[20])
	}
	days = append(days, sessions[18]) // a gap at 19 keeps 18 out of the run
	if got := industryOfficialFrom(sessions, days); got != sessions[20] {
		t.Errorf("start with a gap = %s, want %s", got, sessions[20])
	}
	days = append(days, sessions[19]) // adjacent import extends the run
	if got := industryOfficialFrom(sessions, days); got != sessions[18] {
		t.Errorf("start with adjacent import = %s, want %s", got, sessions[18])
	}
	if got := industryOfficialFrom(sessions, nil); got != "" {
		t.Errorf("no official days: %q", got)
	}
}

// A split puts the previous session's close on another price basis. Official
// closes are raw and the stored bar may or may not be adjusted; neither case
// may become a fictitious move.
func TestIndustrySplitIsNotAMove(t *testing.T) {
	f := newIndustryFixture()
	last, prev := f.sessions[len(f.sessions)-1], f.sessions[len(f.sessions)-2]
	set := func(m *IndustryMember, date string, close, official float64) {
		bar := m.Bars[date]
		bar.Close, bar.Official = close, &official
		m.Bars[date] = bar
	}
	// S200: 2-for-1 split, stored bar not yet adjusted: raw 100 then 50.
	set(f.member("S200"), prev, 100, 100)
	set(f.member("S200"), last, 50, 50)
	// S201: stored bar adjusted (50) but the official row is raw (100).
	set(f.member("S201"), prev, 50, 100)
	set(f.member("S201"), last, 51, 51)
	// S202, S203 are ordinary; S203 falls 2%.
	set(f.member("S202"), prev, 100, 100)
	set(f.member("S202"), last, 101, 101)
	set(f.member("S203"), prev, 100, 100)
	set(f.member("S203"), last, 98, 98)
	v := BuildIndustry(f.bars, tossFixed(nil, ""), industryNow)
	row := industryRowByName(t, v, "나업종")
	if row.Rising.Text != "" || !strings.Contains(row.Rising.Reason, "2/4") {
		t.Errorf("rising = %+v: the split pair and the unconfirmed pair must be left out (2/4 is below 70%%)", row.Rising)
	}
	for _, l := range row.Leaders {
		if l.Symbol == "S200" || l.Symbol == "S201" || strings.HasPrefix(l.Change, "-50") {
			t.Errorf("a split pair led: %+v", l)
		}
	}
	members := industryMemberList(f.bars, v, "S2", industryNow)
	for _, m := range members.Members {
		if m.Symbol == "S200" && strings.Contains(m.Change.Text, "-50") {
			t.Errorf("member list shows the split as a move: %+v", m.Change)
		}
	}
}

type industrySlowFake struct {
	industryFake
	calls int
	delay time.Duration
}

func (f *industrySlowFake) ReadIndustryBars(ctx context.Context, now time.Time) (IndustryBars, error) {
	f.calls++
	time.Sleep(f.delay)
	return f.industryFake.ReadIndustryBars(ctx, now)
}

// The failure TTL counts from the end of the refresh: a slow failed read must
// not be repeated by the next request.
func TestIndustryFailureTTLStartsWhenTheRefreshEnds(t *testing.T) {
	src := &industrySlowFake{industryFake: industryFake{err: errors.New("down")}, delay: 80 * time.Millisecond}
	c := &industryCache{failTTL: 50 * time.Millisecond}
	c.load(context.Background(), src, industryNow)
	c.load(context.Background(), src, industryNow.Add(60*time.Millisecond))
	if src.calls != 1 {
		t.Errorf("reads = %d, want 1: the TTL must start when the 80 ms refresh finished", src.calls)
	}
	c.load(context.Background(), src, industryNow.Add(200*time.Millisecond))
	if src.calls != 2 {
		t.Errorf("reads = %d, want a retry once the failure TTL has passed", src.calls)
	}

	// A Toss failure alone keeps the healthy bar read for the full TTL.
	f := newIndustryFixture()
	toss := &industrySlowFake{industryFake: industryFake{bars: f.bars, tossEr: errors.New("down")}}
	c = &industryCache{failTTL: 50 * time.Millisecond}
	c.load(context.Background(), toss, industryNow)
	c.load(context.Background(), toss, industryNow.Add(time.Second))
	if toss.calls != 1 {
		t.Errorf("bar reads = %d, want 1: a Toss failure must not repeat the bar read", toss.calls)
	}
}
