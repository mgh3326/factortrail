package board

import (
	"context"
	"fmt"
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
	// serve as the as-of session: when the newest one has no confirmed bars
	// yet (its official close lands the next morning), the one before it does.
	industryAsOfCandidates = 2
	// IndustryMinOfficialRows is how many official rows make a date's official
	// feed complete: both KOSPI and KOSDAQ, not a one-market import.
	IndustryMinOfficialRows = 2000
	// industryDayLimit is the KRX daily price limit in percent, with a little
	// room for tick rounding. A day-over-day move beyond it is not a trade; it
	// is a price-basis break such as a split.
	industryDayLimit = 30.5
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
	// OfficialDays are the session dates whose official close is stored for
	// the whole market (at least IndustryMinOfficialRows rows). A single old
	// import or a one-market backfill has too few rows to count.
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
	Rows     []IndustryRow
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
	leaders        []industryDayMove
	scoreReason    string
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
	settled := industrySettledSessions(in.Sessions, now)
	if len(settled) == 0 {
		return industryUnavailable(market, "", "확정된 일봉 세션이 없습니다")
	}
	officialFrom := industryOfficialFrom(in.Sessions, in.OfficialDays)
	if officialFrom == "" {
		return industryUnavailable(market, settled[len(settled)-1], "KRX 공식 종가(krx_official_daily) 자료가 없어 일봉 확정 여부를 판정할 수 없습니다")
	}
	members := industryConfirmedMembers(in.Members, officialFrom)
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
	last := -1
	newest := settled[len(settled)-1]
	newestCovered := 0
	for c := 0; c < industryAsOfCandidates && len(settled)-1-c >= 0; c++ {
		idx := len(settled) - 1 - c
		covered := 0
		for _, m := range members {
			if _, ok := m.Bars[settled[idx]]; ok {
				covered++
			}
		}
		if c == 0 {
			newestCovered = covered
		}
		if float64(covered)/float64(len(members)) >= industryMinMapped {
			last = idx
			break
		}
	}
	if last < 0 {
		return industryUnavailable(market, newest, fmt.Sprintf("%s 확정 일봉이 %d/%d종목뿐이라 판정할 수 없습니다", newest, newestCovered, len(members)))
	}
	asOf := settled[last]
	toss, tossReason := tossFor(asOf)

	obs := map[string]*industryObservation{}
	for key, group := range groups {
		obs[key] = industryObserve(group, settled, last)
	}
	scores, ranks := industryScoreAndRank(obs)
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
			row.Strength = metric{Reason: "판정 불가 · " + o.scoreReason}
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

// industryOfficialFrom is where the ongoing official feed starts: the oldest
// session of the unbroken run of complete official days that ends at the
// newest one. Isolated historical imports do not move it. Empty when no
// session has a complete official day.
func industryOfficialFrom(sessions, officialDays []string) string {
	have := map[string]bool{}
	for _, d := range officialDays {
		have[d] = true
	}
	sorted := append([]string(nil), sessions...)
	sort.Strings(sorted)
	end := -1
	for i, d := range sorted {
		if have[d] {
			end = i
		}
	}
	if end < 0 {
		return ""
	}
	from := end
	for from > 0 && have[sorted[from-1]] {
		from--
	}
	return sorted[from]
}

// industryConfirmedMembers drops every bar without settlement evidence. A bar
// with an official close (KRX's, same symbol and session) counts only when it
// equals the candle's close, whatever the date: the official table is
// insert-only, so a provisional close stored after 20:00 cannot pass. A bar
// without one counts only before officialFrom (the ongoing feed's start, see
// industryOfficialFrom) and only when it was stored after the session day
// ended, which a same-evening provisional write is not.
func industryConfirmedMembers(in []IndustryMember, officialFrom string) []IndustryMember {
	out := make([]IndustryMember, 0, len(in))
	for _, m := range in {
		bars := make(map[string]IndustryBar, len(m.Bars))
		for date, bar := range m.Bars {
			at, ok := industrySettledAt(date)
			if !ok || !(bar.Close > 0) || math.IsInf(bar.Close, 0) {
				continue
			}
			switch {
			case bar.Official != nil:
				if math.Abs(*bar.Official-bar.Close) > 1e-6 {
					continue
				}
			case date >= officialFrom || bar.StoredAt.Before(at.Add(4*time.Hour)):
				continue
			}
			bars[date] = bar
		}
		m.Bars = bars
		out = append(out, m)
	}
	return out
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
	o := &industryObservation{means: map[string]float64{}}
	asOf := sessions[last]
	var current []IndustryMember
	for _, m := range group {
		if _, ok := m.Bars[asOf]; ok {
			current = append(current, m)
		}
	}
	o.coveredNow = len(current)
	missing := ""
	for _, p := range industryPeriods {
		base := last - p.Offset
		if base < 0 {
			if missing == "" {
				missing = p.Label + " 수익률에 필요한 확정 일봉 이력이 부족합니다"
			}
			continue
		}
		var returns []float64
		for _, m := range current {
			now := m.Bars[asOf]
			if b, ok := industryAnchor(m, sessions, base); ok {
				returns = append(returns, (now.Close/b.Close-1)*100)
			}
		}
		if float64(len(returns))/float64(len(group)) < industryMinCovered {
			if missing == "" {
				missing = fmt.Sprintf("%s 수익률 확정 일봉 확보 %d/%d종목으로 기준 %.0f%% 미만", p.Label, len(returns), len(group), industryMinCovered*100)
			}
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
	o.scoreReason = missing
	if missing == "" {
		o.scoreReason = "비교할 섹터가 부족합니다"
	}
	if last > 0 {
		prev := sessions[last-1]
		for _, m := range current {
			p, ok := m.Bars[prev]
			if !ok {
				continue
			}
			change := (m.Bars[asOf].Close/p.Close - 1) * 100
			if math.Abs(change) > industryDayLimit {
				// Beyond the daily limit the two closes are on different
				// price bases (a split in raw prices); the pair is no move.
				continue
			}
			o.paired++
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

// industryMemberList builds the member rows of one sector at the as-of session.
func industryMemberList(in IndustryBars, view IndustryView, key string, now time.Time) *IndustrySector {
	settled := industrySettledSessions(in.Sessions, now)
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
	for _, m := range industryConfirmedMembers(in.Members, industryOfficialFrom(in.Sessions, in.OfficialDays)) {
		if m.SectorKey != key {
			continue
		}
		out.Name = m.SectorName
		row := IndustryMemberRow{Symbol: m.Symbol, Name: m.Name, URL: symbolURL("kr", m.Symbol, m.Name)}
		bar, ok := m.Bars[asOf]
		if !ok {
			row.Close = metric{Reason: "판정 불가 · " + asOf + " 확정 일봉이 없습니다"}
			row.Change = metric{Reason: "판정 불가 · " + asOf + " 확정 일봉이 없습니다"}
		} else {
			row.Close = metric{Text: grouped(fmt.Sprintf("%.0f", bar.Close)), Reason: asOf + " · 확정 종가"}
			if last > 0 {
				if prev, ok := m.Bars[settled[last-1]]; ok {
					if change := (bar.Close/prev.Close - 1) * 100; math.Abs(change) > industryDayLimit {
						row.Change = metric{Reason: "판정 불가 · 두 종가의 가격 기준이 달라 보입니다(분할 등)"}
					} else {
						row.Change = metric{Text: industrySigned(change), Reason: "전일 " + settled[last-1] + " 확정 종가 대비"}
					}
				}
			}
			if row.Change.Text == "" {
				row.Change = metric{Reason: "판정 불가 · 직전 세션 확정 일봉이 없습니다"}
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

type industryCache struct {
	mu        sync.Mutex
	bars      IndustryBars
	toss      map[string]*IndustryToss
	tossGap   map[string]string
	err       error
	fetchedAt time.Time
	// newest is the newest settled session when the entry was read. The bar
	// dates and Toss snapshot were chosen for it, so an entry is not reused
	// once the clock settles a newer session (20:00 KST).
	newest string
	ttl    time.Duration
	// readyAt is when the refresh finished. The TTL counts from it, not from
	// the request that started the refresh, which may have waited seconds.
	readyAt time.Time
	// failTTL overrides industryFailTTL in tests.
	failTTL time.Duration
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

func industryNewest(bars IndustryBars, now time.Time) string {
	settled := industrySettledSessions(bars.Sessions, now)
	if len(settled) == 0 {
		return ""
	}
	return settled[len(settled)-1]
}

// load reads the stored inputs, reusing the last read for its TTL. One reader
// holds the lock, so concurrent page loads share a single database read. The
// read runs on its own bounded context: a client that disconnects must not
// fail the entry every other client shares. Toss is read for each session
// that may become the as-of session.
func (c *industryCache) load(ctx context.Context, src IndustrySource, now time.Time) (IndustryBars, func(string) (*IndustryToss, string), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.fetchedAt.IsZero() || now.Before(c.fetchedAt) || now.Sub(c.readyAt) >= c.ttl ||
		industryNewest(c.bars, now) != c.newest {
		c.refresh(ctx, src, now)
	}
	toss, gap, bars := c.toss, c.tossGap, c.bars
	return bars, func(date string) (*IndustryToss, string) {
		if t := toss[date]; t != nil {
			return t, ""
		}
		if g := gap[date]; g != "" {
			return nil, g
		}
		return nil, date + " 세션의 토스 섹터 순위를 읽지 않았습니다"
	}, c.err
}

func (c *industryCache) refresh(ctx context.Context, src IndustrySource, now time.Time) {
	started := time.Now()
	readCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), industryReadTimeout)
	defer cancel()
	failTTL := industryFailTTL
	if c.failTTL > 0 {
		failTTL = c.failTTL
	}
	c.toss, c.tossGap = map[string]*IndustryToss{}, map[string]string{}
	c.ttl = industryTTL
	c.bars, c.err = src.ReadIndustryBars(readCtx, now)
	if c.err != nil {
		c.bars = IndustryBars{}
		c.ttl = failTTL
	} else {
		settled := industrySettledSessions(c.bars.Sessions, now)
		for i := 0; i < industryAsOfCandidates && len(settled)-1-i >= 0; i++ {
			date := settled[len(settled)-1-i]
			toss, err := src.ReadIndustryToss(readCtx, date)
			switch {
			case err != nil:
				// Toss is only the comparison column: keep the healthy bar
				// read for its full TTL instead of re-reading it every few
				// seconds while Toss is down.
				c.tossGap[date] = "토스 섹터 순위를 읽지 못했습니다"
			case toss == nil:
				c.tossGap[date] = date + " 세션에 수신한 토스 섹터 순위 스냅샷이 없습니다"
			default:
				c.toss[date] = toss
			}
		}
	}
	c.newest = industryNewest(c.bars, now)
	c.fetchedAt = now
	c.readyAt = now.Add(time.Since(started))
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
	page.Screens = screenLinks(market, "", "industry")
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
	bars, tossFor, err := s.industryCache.load(r.Context(), s.industry, now)
	var view IndustryView
	if err != nil {
		view = industryUnavailable("kr", "", "일봉 자료를 읽지 못했습니다")
	} else {
		view = BuildIndustry(bars, tossFor, now)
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
