package board

import (
	"context"
	"fmt"
	"github.com/mgh3326/factortrail/internal/observe"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// The KR industry tab (hk 7828) ranks sectors from confirmed daily bars only.
// The strength score is a Go port of AT's sector strength (hk 7325,
// app/services/invest_sector_strength.py): the equal-weight 1m/3m/6m/1y return
// of each sector's members, turned into a percentile among sectors, then
// weighted 15/25/30/30. Toss's sector ranking is read from the same stored
// tables as the movers section and shown beside our rank, never inside it.
const (
	// industrySettlement is when a KR session's daily bar settles (AT's
	// KR_DAILY_SETTLEMENT, 20:00 KST). A bar stored before it may still be a
	// provisional value, so it is not "confirmed".
	industrySettlement = 20 * time.Hour
	// industryMinMapped is the least share of active symbols that must map to
	// a sector (AT: 0.60 for KR).
	industryMinMapped = 0.60
	// industryMinCovered is the least share of a sector's members that must
	// carry the bars a value needs (AT: 0.70).
	industryMinCovered = 0.70
	industryMinSectors = 3
	// industryAnchorGap is how many sessions before a base date a member's
	// base bar may sit (AT: 3).
	industryAnchorGap = 3
	industryLeaders   = 3
	industryTTL       = 60 * time.Second
	// industryFailTTL keeps a failed or partial read from being retried on
	// every request without holding it for the full TTL.
	industryFailTTL = 5 * time.Second
	// industryReadTimeout bounds one shared refresh. It runs on its own
	// context, so one client's disconnect cannot fail it for everyone.
	industryReadTimeout = 7 * time.Second
	// industryAsOfCandidates is how many of the newest settled sessions may
	// serve as the as-of session. Allow an unpublished newest session and
	// one partial collection before falling back to the last usable date.
	industryAsOfCandidates = 3
	// IndustryMinSessionBasket is how many of IndustrySessionBasket must have
	// a stored daily bar for a date to count as a KRX session.
	IndustryMinSessionBasket = 18
)

// industryPeriods are the strength inputs: label, sessions back, weight.
var industryPeriods = []struct {
	Label  string
	Offset int
	Weight float64
}{{"1m", 21, 0.15}, {"3m", 63, 0.25}, {"6m", 126, 0.30}, {"1y", 252, 0.30}}

// IndustrySessionBasket is a set of large KRX stocks. A date is a session when
// most of them have a daily bar: market-wide evidence that survives one
// symbol's halt, delisting or late write.
var IndustrySessionBasket = []string{
	"005930", "000660", "035420", "005380", "051910", "006400", "035720", "068270", "105560", "055550",
	"012330", "066570", "003670", "028260", "096770", "034730", "003550", "017670", "015760", "032830",
	"000270", "009150", "010130", "011200", "086790", "316140", "018260", "033780", "034020", "207940",
}

// IndustryBar is one stored daily bar of a member. StoredAt is when its
// current value was last written; it proves the bar settled.
type IndustryBar struct {
	Close    float64
	StoredAt time.Time
	// Official is KRX's official close for the same symbol and session
	// (public.krx_official_daily), nil when none is stored. That table is
	// insert-only, so a match proves the candle holds the settled close.
	Official *float64
	// OfficialShares is the listed share count of that official row. Two
	// bars share a price basis only when it is the same on both sessions: a
	// split or other capital change moves it, and the raw closes then
	// describe different share units.
	OfficialShares *float64
}

// IndustryMember is an active KR symbol mapped to a sector, with its daily
// bars keyed by KST session date (2006-01-02).
type IndustryMember struct {
	Symbol, Name, SectorKey, SectorName string
	Bars                                map[string]IndustryBar
}

// IndustryBars is what the daily-bar read returns.
type IndustryBars struct {
	// Sessions are KRX session dates (ascending): the dates on which at least
	// IndustryMinSessionBasket of IndustrySessionBasket have a daily bar.
	Sessions []string
	// OfficialDays are the dates with any valid official close stored. KRX
	// published a close, so each was a session even if an import covered one
	// market or the basket missed it. They join the session calendar and grant
	// no eligibility to any bar.
	OfficialDays []string
	// Universe is the number of active KR symbols, mapped or not.
	Universe int
	// Members are the sector-mapped active symbols. Bars hold only the dates
	// IndustryBarDates asked for.
	Members []IndustryMember
}

// IndustryTossRow is one row of Toss's sector ranking.
type IndustryTossRow struct {
	Rank       int
	Name       string
	ChangeRate *float64 // fraction: 0.0654 is +6.54%
}

// IndustryToss is Toss's 1-day top-gainers sector ranking for one session:
// the last snapshot received on that date before the daily settlement.
type IndustryToss struct {
	SnapshotAt time.Time
	Rows       []IndustryTossRow
}

// IndustrySource reads the stored inputs of the industry tab with the board's
// read-only role. It never writes.
type IndustrySource interface {
	ReadIndustryBars(ctx context.Context, now time.Time) (IndustryBars, error)
	// ReadIndustryToss returns nil, nil when no snapshot exists for the date.
	ReadIndustryToss(ctx context.Context, date string) (*IndustryToss, error)
}

// WithIndustry enables the KR industry tab.
func WithIndustry(source IndustrySource) Option {
	return func(s *server) { s.industry = source; s.industryCache = &industryCache{} }
}

// IndustryMergeSessions is the session calendar the board uses: the dates the
// basket of large caps traded plus the dates with a complete official feed.
func IndustryMergeSessions(a, b []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, list := range [][]string{a, b} {
		for _, d := range list {
			if !seen[d] {
				seen[d] = true
				out = append(out, d)
			}
		}
	}
	sort.Strings(out)
	return out
}

func industrySettledAt(date string) (time.Time, bool) {
	day, err := time.ParseInLocation(time.DateOnly, date, kst)
	if err != nil {
		return time.Time{}, false
	}
	return day.Add(industrySettlement), true
}

// industrySettledSessions keeps the sessions whose daily bar has settled.
func industrySettledSessions(sessions []string, now time.Time) []string {
	var out []string
	for _, d := range sessions {
		if at, ok := industrySettledAt(d); ok && !at.After(now) {
			out = append(out, d)
		}
	}
	sort.Strings(out)
	return out
}

// IndustryBarDates lists the session dates a read must fetch. For each
// session that may serve as as-of (the newest settled ones) it covers the
// session, the one before it, and each strength base date with its anchor
// fallbacks. Fetching only these keeps the read to a few dozen thousand rows.
func IndustryBarDates(sessions []string, now time.Time) []string {
	settled := industrySettledSessions(sessions, now)
	want := map[string]bool{}
	add := func(idx int) {
		for gap := 0; gap <= industryAnchorGap; gap++ {
			if i := idx - gap; i >= 0 && i < len(settled) {
				want[settled[i]] = true
			}
		}
	}
	for c := 0; c < industryAsOfCandidates; c++ {
		idx := len(settled) - 1 - c
		if idx < 0 {
			break
		}
		want[settled[idx]] = true
		if idx > 0 {
			want[settled[idx-1]] = true
		}
		for _, p := range industryPeriods {
			add(idx - p.Offset)
		}
	}
	out := make([]string, 0, len(want))
	for d := range want {
		out = append(out, d)
	}
	sort.Strings(out)
	return out
}

// IndustryView is the page's data. State is "ready" or "unavailable"; an
// unavailable view carries the reason and no rows.
type IndustryView struct {
	Market string
	// AsOf is the confirmed session every value is read at.
	AsOf   string
	State  string
	Reason string
	// Basis states how the values are computed.
	Basis string
	// Coverage is the share of active symbols mapped to a sector.
	Coverage string
	// RankGate states, per strength window, the share of members with a
	// confirmed pair on one price basis, and whether every window clears the
	// bar the ranking needs. Until all four do, the rank is 판정 불가.
	RankGate string
	// RankReady is true when the view publishes strength ranks.
	RankReady bool
	Rows      []IndustryRow
	// TossBasis says what the Toss column ranks and when it was captured, or
	// why there is no Toss column data.
	TossBasis string
	// Sector is the selected sector's member list, when one was asked for.
	Sector *IndustrySector
}

// IndustryRow is one sector. Rank is zero when the strength is 판정 불가; the
// reason is then in Strength.Reason.
type IndustryRow struct {
	Key, Name        string
	Rank             int
	Strength         metric
	Rising           metric
	Leaders          []IndustryLeader
	LeadersReason    string
	Members, Covered int
	Toss             metric
	URL              string
}

// IndustryLeader is a representative stock: the sector's biggest day gainer.
type IndustryLeader struct {
	Symbol, Name, Change, URL string
}

// IndustrySector is the member list behind one sector row.
type IndustrySector struct {
	Key, Name, AsOf string
	Members         []IndustryMemberRow
	BackURL         string
}

// IndustryMemberRow links a member stock to the symbol detail.
type IndustryMemberRow struct {
	Symbol, Name, URL string
	Close, Change     metric
}

type industryObservation struct {
	means          map[string]float64
	coveredNow     int
	rising, paired int
	// incomparable counts members whose two bars exist on different bases.
	incomparable int
	// comparable counts, per period label, the members with a confirmed,
	// comparable pair; size is the sector's member count.
	comparable  map[string]int
	size        int
	leaders     []industryDayMove
	scoreReason string
}

type industryDayMove struct {
	member IndustryMember
	pct    float64
}

func industryUnavailable(market, asOf, reason string) IndustryView {
	return IndustryView{Market: market, AsOf: asOf, State: "unavailable", Reason: reason}
}

// BuildIndustry ranks the sectors at the newest confirmed session. It is pure:
// the same stored inputs and clock give the same view.
//
// tossFor returns Toss's ranking for the as-of session, or the reason there is
// none; it is asked only after the as-of session is chosen.
func BuildIndustry(in IndustryBars, tossFor func(date string) (*IndustryToss, string), now time.Time) IndustryView {
	const market = "kr"
	settled := industrySettledSessions(IndustryMergeSessions(in.Sessions, in.OfficialDays), now)
	if len(settled) == 0 {
		return industryUnavailable(market, "", "확정된 일봉 세션이 없습니다")
	}
	members := industryConfirmedMembers(in.Members)
	if in.Universe == 0 || len(members) == 0 {
		return industryUnavailable(market, settled[len(settled)-1], "섹터에 매핑된 종목이 없습니다")
	}
	mapped := float64(len(members)) / float64(in.Universe)
	if mapped < industryMinMapped {
		return industryUnavailable(market, settled[len(settled)-1], fmt.Sprintf("섹터 매핑 종목이 %.0f%%로 기준 %.0f%%보다 적습니다", mapped*100, industryMinMapped*100))
	}
	groups := map[string][]IndustryMember{}
	for _, m := range members {
		groups[m.SectorKey] = append(groups[m.SectorKey], m)
	}
	for _, g := range groups {
		sort.Slice(g, func(i, j int) bool { return g[i].Symbol < g[j].Symbol })
	}
	if len(groups) < industryMinSectors {
		return industryUnavailable(market, settled[len(settled)-1], "섹터 수가 부족합니다")
	}
	last, newestCovered := industryAsOf(in.Members, settled)
	if last < 0 {
		newest := settled[len(settled)-1]
		return industryUnavailable(market, newest, fmt.Sprintf("최근 %d세션의 확정 일봉이 기준 %.0f%%에 못 미칩니다(%s %d/%d종목)", min(industryAsOfCandidates, len(settled)), industryMinMapped*100, newest, newestCovered, len(members)))
	}
	asOf := settled[last]
	toss, tossReason := tossFor(asOf)

	obs := map[string]*industryObservation{}
	for key, group := range groups {
		obs[key] = industryObserve(group, settled, last)
	}
	coverage, windowsReady := industryRankCoverage(groups, obs)
	var scores map[string]float64
	var ranks map[string]int
	if windowsReady {
		scores, ranks = industryScoreAndRank(obs)
	}
	rankState := "순위를 계산했습니다"
	switch {
	case !windowsReady:
		rankState = "기간별 확보 기준 미달로 순위 판정 불가 · 공식 종가 백필 필요"
	case len(ranks) == 0:
		rankState = fmt.Sprintf("네 기간을 모두 충족한 섹터가 %d개 미만이라 순위 판정 불가", industryMinSectors)
	}
	tossByName := map[string]IndustryTossRow{}
	if toss != nil {
		for _, r := range toss.Rows {
			tossByName[industryNameKey(r.Name)] = r
		}
	}

	view := IndustryView{
		Market: market, AsOf: asOf, State: "ready",
		Basis:    fmt.Sprintf("확정 일봉 종가 · %s 기준 · 동일가중 1개월·3개월·6개월·1년 수익률의 섹터 간 백분위를 15·25·30·30%%로 합성", asOf),
		Coverage: fmt.Sprintf("섹터 매핑 %d/%d종목(%.0f%%)", len(members), in.Universe, mapped*100),
	}
	view.RankGate = coverage + " · " + rankState
	view.RankReady = len(ranks) > 0
	switch {
	case toss != nil:
		view.TossBasis = fmt.Sprintf("토스 당일 등락률 순위(%s 수신 스냅샷) · 우리 점수 순위와 기준이 달라 합치지 않습니다", toss.SnapshotAt.In(kst).Format("2006-01-02 15:04"))
	default:
		view.TossBasis = "토스 비교 판정 불가 · " + tossReason
	}
	for key, group := range groups {
		o := obs[key]
		row := IndustryRow{
			Key: key, Name: group[0].SectorName, Rank: ranks[key],
			Members: len(group), Covered: o.coveredNow,
			URL: industryURL(key),
		}
		if score, ok := scores[key]; ok {
			row.Strength = metric{Text: fmt.Sprintf("%.1f", score), Reason: asOf + " · 확정 일봉"}
		} else {
			if !windowsReady && len(o.means) == len(industryPeriods) {
				row.Strength = metric{Reason: rankState}
			} else {
				row.Strength = metric{Reason: "판정 불가 · " + o.scoreReason}
			}
		}
		switch {
		case o.paired == 0:
			row.Rising = metric{Reason: "판정 불가 · " + asOf + "과 직전 세션 확정 일봉을 함께 가진 종목이 없습니다"}
		case float64(o.paired)/float64(len(group)) < industryMinCovered:
			row.Rising = metric{Reason: fmt.Sprintf("판정 불가 · 확정 일봉 확보 %d/%d종목으로 기준 %.0f%% 미만", o.paired, len(group), industryMinCovered*100)}
		default:
			row.Rising = metric{
				Text:   fmt.Sprintf("%.0f%% (%d/%d)", float64(o.rising)/float64(o.paired)*100, o.rising, o.paired),
				Reason: asOf + " · 전일 확정 종가 대비 상승",
			}
		}
		sort.Slice(o.leaders, func(i, j int) bool {
			if o.leaders[i].pct != o.leaders[j].pct {
				return o.leaders[i].pct > o.leaders[j].pct
			}
			return o.leaders[i].member.Symbol < o.leaders[j].member.Symbol
		})
		leadersJudged := o.paired > 0 && float64(o.paired)/float64(len(group)) >= industryMinCovered
		for i, l := range o.leaders {
			if !leadersJudged || i == industryLeaders {
				break
			}
			row.Leaders = append(row.Leaders, IndustryLeader{
				Symbol: l.member.Symbol, Name: l.member.Name, Change: industrySigned(l.pct),
				URL: symbolURL(market, l.member.Symbol, l.member.Name),
			})
		}
		switch {
		case o.paired == 0:
			row.LeadersReason = "판정 불가 · " + asOf + "과 직전 세션 확정 일봉이 함께 있는 종목이 없습니다"
		case !leadersJudged:
			row.LeadersReason = fmt.Sprintf("판정 불가 · 확정 일봉 확보 %d/%d종목으로 기준 %.0f%% 미만이라 빠진 종목이 더 클 수 있습니다", o.paired, len(group), industryMinCovered*100)
		}
		row.Toss = industryTossMetric(toss, tossReason, tossByName, row.Name)
		view.Rows = append(view.Rows, row)
	}
	sort.Slice(view.Rows, func(i, j int) bool {
		a, b := view.Rows[i], view.Rows[j]
		if (a.Rank == 0) != (b.Rank == 0) {
			return a.Rank != 0
		}
		if a.Rank != b.Rank {
			return a.Rank < b.Rank
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Key < b.Key
	})
	return view
}

// industryRankCoverage reports, for each of the four strength windows, how many of
// the mapped members have a confirmed pair (an equal official close and equal
// listed shares on both the as-of and the base session, with the anchor
// fallbacks). The ranking needs every window at the member coverage bar for
// the sectors it compares; this line shows what a backfill still has to add.
func industryRankCoverage(groups map[string][]IndustryMember, obs map[string]*industryObservation) (string, bool) {
	total := 0
	for _, g := range groups {
		total += len(g)
	}
	ready := total > 0
	var parts []string
	for _, p := range industryPeriods {
		have := 0
		for _, o := range obs {
			have += o.comparable[p.Label]
		}
		share := 0.0
		if total > 0 {
			share = float64(have) / float64(total) * 100
		}
		if share < industryMinCovered*100 {
			ready = false
		}
		parts = append(parts, fmt.Sprintf("%s %.0f%%", p.Label, share))
	}
	return fmt.Sprintf("강도 순위 근거(공식 종가·상장주식수가 맞는 종목 비율, 기준 %.0f%%): %s", industryMinCovered*100, strings.Join(parts, " · ")), ready
}

func industryTossMetric(toss *IndustryToss, reason string, byName map[string]IndustryTossRow, name string) metric {
	if toss == nil {
		return metric{Reason: "판정 불가 · " + reason}
	}
	row, ok := byName[industryNameKey(name)]
	if !ok {
		return metric{Reason: "토스 순위에 같은 이름의 업종이 없습니다"}
	}
	text := fmt.Sprintf("%d위", row.Rank)
	if row.ChangeRate != nil {
		text += " · " + industrySigned(*row.ChangeRate*100)
	}
	return metric{Text: text, Reason: "토스 기준"}
}

func industryNameKey(name string) string {
	return strings.Join(strings.Fields(name), "")
}

func industrySigned(pct float64) string {
	return fmt.Sprintf("%+.2f%%", pct)
}

// industryAsOf selects the most recent sufficiently confirmed session in the
// same bounded window used to fetch bar dates. A partial date remains in the
// calendar for offsets even when it cannot serve as the as-of date.
func industryAsOf(members []IndustryMember, settled []string) (int, int) {
	if len(members) == 0 {
		return -1, 0
	}
	newestCovered := 0
	for i := len(settled) - 1; i >= max(0, len(settled)-industryAsOfCandidates); i-- {
		covered := 0
		for _, m := range members {
			if industryConfirmedBar(m.Bars[settled[i]]) {
				covered++
			}
		}
		if i == len(settled)-1 {
			newestCovered = covered
		}
		if float64(covered)/float64(len(members)) >= industryMinMapped {
			return i, newestCovered
		}
	}
	return -1, newestCovered
}

// industryConfirmedBar requires the official close for the exact candle.
func industryConfirmedBar(bar IndustryBar) bool {
	return bar.Close > 0 && !math.IsInf(bar.Close, 0) &&
		bar.Official != nil && math.Abs(*bar.Official-bar.Close) <= 1e-6
}

func industryConfirmedMembers(in []IndustryMember) []IndustryMember {
	out := make([]IndustryMember, 0, len(in))
	for _, m := range in {
		bars := make(map[string]IndustryBar, len(m.Bars))
		for date, bar := range m.Bars {
			if _, ok := industrySettledAt(date); ok && industryConfirmedBar(bar) {
				bars[date] = bar
			}
		}
		m.Bars = bars
		out = append(out, m)
	}
	return out
}

// industryPair says how two confirmed bars of one member relate.
type industryPair int

const (
	pairOK industryPair = iota
	// pairMissing: an endpoint has no confirmed bar.
	pairMissing
	// pairIncomparable: both exist but the listed share count differs or is
	// unknown, so the raw closes may be on different bases (a split).
	pairIncomparable
)

// industryCompare is the one pair rule behind breadth, leaders, strength and
// the member detail.
func industryCompare(now IndustryBar, base IndustryBar, haveBase bool) industryPair {
	switch {
	case !haveBase:
		return pairMissing
	case now.OfficialShares == nil || base.OfficialShares == nil || *now.OfficialShares != *base.OfficialShares:
		return pairIncomparable
	}
	return pairOK
}

// industryAnchor is the member's bar at session idx, or the newest one up to
// industryAnchorGap sessions before it.
func industryAnchor(m IndustryMember, sessions []string, idx int) (IndustryBar, bool) {
	for gap := 0; gap <= industryAnchorGap; gap++ {
		i := idx - gap
		if i < 0 {
			break
		}
		if bar, ok := m.Bars[sessions[i]]; ok {
			return bar, true
		}
	}
	return IndustryBar{}, false
}

func industryObserve(group []IndustryMember, sessions []string, last int) *industryObservation {
	o := &industryObservation{means: map[string]float64{}, comparable: map[string]int{}, size: len(group)}
	asOf := sessions[last]
	var current []IndustryMember
	for _, m := range group {
		if _, ok := m.Bars[asOf]; ok {
			current = append(current, m)
		}
	}
	o.coveredNow = len(current)
	var short []string
	for _, p := range industryPeriods {
		base := last - p.Offset
		if base < 0 {
			short = append(short, p.Label+" 수익률에 필요한 확정 일봉 이력이 부족합니다")
			continue
		}
		var returns []float64
		incomparable := 0
		for _, m := range current {
			now := m.Bars[asOf]
			b, ok := industryAnchor(m, sessions, base)
			switch industryCompare(now, b, ok) {
			case pairOK:
				returns = append(returns, (now.Close/b.Close-1)*100)
			case pairIncomparable:
				incomparable++
			}
		}
		o.comparable[p.Label] = len(returns)
		if float64(len(returns))/float64(len(group)) < industryMinCovered {
			why := fmt.Sprintf("%s 수익률 확정 일봉 확보 %d/%d종목으로 기준 %.0f%% 미만", p.Label, len(returns), len(group), industryMinCovered*100)
			if incomparable > 0 {
				why += fmt.Sprintf(" (가격 기준이 달라 제외 %d종목)", incomparable)
			}
			short = append(short, why)
			continue
		}
		// Sum in sorted order: float addition is not associative, and the
		// same returns must give the same mean whatever order members came in.
		sort.Float64s(returns)
		var sum float64
		for _, r := range returns {
			sum += r
		}
		o.means[p.Label] = sum / float64(len(returns))
	}
	o.scoreReason = strings.Join(short, " · ")
	if len(short) == 0 {
		o.scoreReason = "비교할 섹터가 부족합니다"
	}
	if last > 0 {
		prev := sessions[last-1]
		for _, m := range current {
			p, ok := m.Bars[prev]
			switch industryCompare(m.Bars[asOf], p, ok) {
			case pairMissing:
				continue
			case pairIncomparable:
				o.incomparable++
				continue
			}
			o.paired++
			change := (m.Bars[asOf].Close/p.Close - 1) * 100
			if m.Bars[asOf].Close > p.Close {
				o.rising++
			}
			o.leaders = append(o.leaders, industryDayMove{m, change})
		}
	}
	return o
}

// industryScoreAndRank turns each period's sector means into percentiles and
// the weighted composite into a rank. A sector missing any period, or fewer
// than three comparable sectors, gets neither.
func industryScoreAndRank(obs map[string]*industryObservation) (map[string]float64, map[string]int) {
	percentile := map[string]map[string]float64{}
	for _, p := range industryPeriods {
		values := map[string]float64{}
		for key, o := range obs {
			if v, ok := o.means[p.Label]; ok {
				values[key] = v
			}
		}
		percentile[p.Label] = map[string]float64{}
		if len(values) < industryMinSectors {
			continue
		}
		n := float64(len(values))
		for key, v := range values {
			var below, equal float64
			for _, w := range values {
				if w < v {
					below++
				} else if w == v {
					equal++
				}
			}
			percentile[p.Label][key] = 100 * (below + (equal-1)/2) / (n - 1)
		}
	}
	composite := map[string]float64{}
	for key := range obs {
		var sum float64
		complete := true
		for _, p := range industryPeriods {
			v, ok := percentile[p.Label][key]
			if !ok {
				complete = false
				break
			}
			sum += v * p.Weight
		}
		if complete {
			composite[key] = sum
		}
	}
	ranks := map[string]int{}
	if len(composite) < industryMinSectors {
		return map[string]float64{}, ranks
	}
	keys := make([]string, 0, len(composite))
	for key := range composite {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if composite[keys[i]] != composite[keys[j]] {
			return composite[keys[i]] > composite[keys[j]]
		}
		return keys[i] < keys[j]
	})
	for i, key := range keys {
		ranks[key] = i + 1
	}
	return composite, ranks
}

func industryURL(sectorKey string) string {
	q := url.Values{"market": {"kr"}}
	if sectorKey != "" {
		q.Set("sector", sectorKey)
	}
	return "/industry?" + q.Encode()
}

// industryMemberList builds the member rows of one sector at the view's as-of
// session, with the same pair rule as the ranking.
func industryMemberList(in IndustryBars, view IndustryView, key string, now time.Time) *IndustrySector {
	settled := industrySettledSessions(IndustryMergeSessions(in.Sessions, in.OfficialDays), now)
	last := -1
	for i, d := range settled {
		if d == view.AsOf {
			last = i
		}
	}
	if last < 0 {
		return nil
	}
	asOf := view.AsOf
	out := &IndustrySector{Key: key, AsOf: asOf, BackURL: industryURL("")}
	for _, m := range industryConfirmedMembers(in.Members) {
		if m.SectorKey != key {
			continue
		}
		out.Name = m.SectorName
		row := IndustryMemberRow{Symbol: m.Symbol, Name: m.Name, URL: symbolURL("kr", m.Symbol, m.Name)}
		bar, ok := m.Bars[asOf]
		if !ok {
			missing := metric{Reason: "판정 불가 · " + asOf + " 확정 일봉이 없습니다"}
			row.Close, row.Change = missing, missing
			out.Members = append(out.Members, row)
			continue
		}
		row.Close = metric{Text: grouped(fmt.Sprintf("%.0f", bar.Close)), Reason: asOf + " · 확정 종가"}
		row.Change = metric{Reason: "판정 불가 · 직전 세션 확정 일봉이 없습니다"}
		if last > 0 {
			prev, havePrev := m.Bars[settled[last-1]]
			switch industryCompare(bar, prev, havePrev) {
			case pairOK:
				row.Change = metric{Text: industrySigned((bar.Close/prev.Close - 1) * 100), Reason: "전일 " + settled[last-1] + " 확정 종가 대비"}
			case pairIncomparable:
				row.Change = metric{Reason: "판정 불가 · 두 확정 종가의 가격 기준이 달라 비교할 수 없습니다(상장주식수 변동, 분할 등)"}
			}
		}
		out.Members = append(out.Members, row)
	}
	if out.Name == "" {
		return nil
	}
	sort.SliceStable(out.Members, func(i, j int) bool {
		a, b := out.Members[i], out.Members[j]
		if (a.Change.Text == "") != (b.Change.Text == "") {
			return a.Change.Text != ""
		}
		if a.Change.Text != b.Change.Text {
			return mustFloat(strings.TrimSuffix(a.Change.Text, "%")) > mustFloat(strings.TrimSuffix(b.Change.Text, "%"))
		}
		return a.Symbol < b.Symbol
	})
	return out
}

// industryTossEntry is one session's Toss read. A failed read carries its own
// retry deadline, measured from the end of that attempt.
type industryTossEntry struct {
	readAt  time.Time
	toss    *IndustryToss
	gap     string
	failed  bool
	retryAt time.Time
}

// industrySnapshot is one immutable selection. The list, the member detail and
// the Toss lookup all render from the same snapshot, so they agree on the
// as-of session; changing anything makes a new value.
type industrySnapshot struct {
	bars IndustryBars
	err  error
	// selectedAt is the clock the sessions and bar dates were chosen with.
	selectedAt time.Time
	// boundary is the settlement boundary (20:00 KST) the selection is for.
	boundary string
	readyAt  time.Time
	ttl      time.Duration
	toss     map[string]industryTossEntry
}

func (sn *industrySnapshot) tossFor(date string) (*IndustryToss, string) {
	e, ok := sn.toss[date]
	switch {
	case !ok:
		return nil, date + " 세션의 토스 섹터 순위를 읽지 않았습니다"
	case e.toss != nil:
		return e.toss, ""
	}
	return nil, e.gap
}

type industryCache struct {
	mu   sync.Mutex
	snap *industrySnapshot
	// failTTL overrides industryFailTTL in tests.
	failTTL time.Duration
}

// industryBoundary is the newest 20:00 KST settlement boundary at or before
// now, as a date. The clock crossing it must trigger a read even when the
// previous read had no rows for the session that just became eligible.
func industryBoundary(now time.Time) string {
	day := now.In(kst)
	if day.Hour() < 20 {
		day = day.AddDate(0, 0, -1)
	}
	return day.Format(time.DateOnly)
}

func (c *industryCache) retryAfter() time.Duration {
	if c.failTTL > 0 {
		return c.failTTL
	}
	return industryFailTTL
}

// load returns the current snapshot, reading what is missing or due. One
// caller holds the lock, so concurrent page loads share a single read. Reads
// run on their own bounded context: a client that disconnects must not fail
// the entry every other client shares. The selection clock never moves
// backwards, so a request queued behind a refresh cannot reselect an older
// session. Bars and each session's Toss ranking are cached separately: a
// failed Toss read is retried alone, soon, and the bars stay.
func (c *industryCache) load(ctx context.Context, src IndustrySource, now time.Time) *industrySnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.snap != nil && now.Before(c.snap.selectedAt) {
		now = c.snap.selectedAt
	}
	sn := c.snap
	if sn == nil || now.Sub(sn.readyAt) >= sn.ttl || sn.boundary != industryBoundary(now) {
		sn = c.readBars(ctx, src, now)
	} else if sn.err == nil {
		observe.CacheUsed(ctx, sn.readyAt)
	}
	sn = c.readToss(ctx, src, sn, now)
	c.snap = sn
	return sn
}

func (c *industryCache) readBars(ctx context.Context, src IndustrySource, now time.Time) *industrySnapshot {
	started := time.Now()
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), industryReadTimeout)
	defer cancel()
	sn := &industrySnapshot{selectedAt: now, boundary: industryBoundary(now), ttl: industryTTL, toss: map[string]industryTossEntry{}}
	sn.bars, sn.err = src.ReadIndustryBars(readCtx, now)
	if sn.err != nil {
		sn.bars, sn.ttl = IndustryBars{}, c.retryAfter()
	}
	sn.readyAt = now.Add(time.Since(started))
	return sn
}

// readToss reads the selected session's snapshot, retrying errors while
// keeping the successful bar read cached.
func (c *industryCache) readToss(ctx context.Context, src IndustrySource, sn *industrySnapshot, now time.Time) *industrySnapshot {
	if sn.err != nil {
		return sn
	}
	settled := industrySettledSessions(IndustryMergeSessions(sn.bars.Sessions, sn.bars.OfficialDays), sn.selectedAt)
	idx, _ := industryAsOf(sn.bars.Members, settled)
	if idx < 0 {
		return sn
	}
	date := settled[idx]
	e, ok := sn.toss[date]
	if ok && (!e.failed || now.Before(e.retryAt)) {
		observe.CacheUsed(ctx, e.readAt)
		return sn
	}

	started := time.Now()
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), industryReadTimeout)
	defer cancel()
	toss, err := src.ReadIndustryToss(readCtx, date)
	entry := industryTossEntry{toss: toss, readAt: now.Add(time.Since(started))}
	switch {
	case err != nil:
		entry.failed = true
		entry.gap = "토스 섹터 순위를 읽지 못했습니다"
		entry.retryAt = now.Add(time.Since(started)).Add(c.retryAfter())
	case toss == nil:
		entry.gap = date + " 세션에 수신한 토스 섹터 순위 스냅샷이 없습니다"
	}
	next := *sn
	next.toss = map[string]industryTossEntry{date: entry}
	return &next
}

type industryPage struct {
	Market  string
	RunID   string
	Markets []link
	Screens []link
	View    *IndustryView
	// NoSource marks a board with no daily-bar reader wired.
	NoSource bool
	// Unsupported marks a market other than kr.
	Unsupported bool
}

func (s server) industryPage(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	market := query.Get("market")
	if market == "" {
		market = "kr"
	}
	if !autotrader.ValidMarket(market) {
		http.NotFound(w, r)
		return
	}
	page := industryPage{Market: market}
	page.Screens = screenLinks(market, "", "industry", query)
	for _, m := range markets {
		page.Markets = append(page.Markets, link{Name: label(m), URL: industryMarketURL(m), Current: m == market})
	}
	if market != "kr" {
		page.Unsupported = true
		s.render(w, r, "industry-page", page, http.StatusOK)
		return
	}
	if s.industry == nil {
		page.NoSource = true
		s.render(w, r, "industry-page", page, http.StatusOK)
		return
	}
	now := nowFunc()
	snap := s.industryCache.load(r.Context(), s.industry, now)
	// Everything below renders from this one snapshot and its selection clock.
	now = snap.selectedAt
	bars, err := snap.bars, snap.err
	var view IndustryView
	if err != nil {
		view = industryUnavailable("kr", "", "일봉 자료를 읽지 못했습니다")
	} else {
		view = BuildIndustry(bars, snap.tossFor, now)
	}
	if key := query.Get("sector"); key != "" {
		if view.State != "ready" {
			http.NotFound(w, r)
			return
		}
		sector := industryMemberList(bars, view, key, now)
		if sector == nil {
			http.NotFound(w, r)
			return
		}
		view.Sector = sector
	}
	page.View = &view
	s.render(w, r, "industry-page", page, http.StatusOK)
}

func industryMarketURL(market string) string {
	return "/industry?" + url.Values{"market": {market}}.Encode()
}
