package board

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/zonerecord"
	"github.com/mgh3326/factortrail/internal/zonev1"
)

// ZoneRecordStore reads the forward record of the zone rule.
type ZoneRecordStore interface {
	// ZoneRecords returns every record, newest formation first and by symbol
	// within one hour.
	ZoneRecords(ctx context.Context, rule string) ([]zonerecord.Record, error)
	ZoneRecord(ctx context.Context, rule, symbol string, formed time.Time) (zonerecord.Record, bool, error)
	LastZoneScans(ctx context.Context, rule string) (map[string]time.Time, error)
}

// WithZoneRecord adds GET /zone-record and GET /zone-record/{symbol}/{formed}.
func WithZoneRecord(store ZoneRecordStore) Option {
	return func(s *server) { s.zoneRecord = store }
}

const (
	zoneRecordPageSize = 50
	// zoneRecordFormedLayout writes a formation open (UTC) in a path.
	zoneRecordFormedLayout = "20060102T150405Z"
	zoneRecordFailure      = "규칙 기록을 불러오지 못했습니다."
)

var (
	zoneRecordGroups      = []zonerecord.Group{zonerecord.GroupWaiting, zonerecord.GroupUnfilled, zonerecord.GroupGap, zonerecord.GroupIneligible, zonerecord.GroupJudged}
	zoneRecordGroupLabels = map[zonerecord.Group]string{
		zonerecord.GroupWaiting: "대기", zonerecord.GroupUnfilled: "미체결", zonerecord.GroupGap: "자료 빠짐",
		zonerecord.GroupIneligible: "자격 미달", zonerecord.GroupJudged: "판정 대상",
	}
	zoneRecordVerdictLabels = map[zonerecord.Verdict]string{
		zonerecord.VerdictProfit: "이익 쪽", zonerecord.VerdictLoss: "손실 쪽", zonerecord.VerdictUnknown: "아직 알 수 없음",
	}
	// The sentences of 돌아보기, by how a closed position ended.
	zoneRecordExitSentences = map[string]string{
		zonev1.ExitStopped:    "1차 목표 전에 손절에 닿았습니다",
		zonev1.ExitBreakeven:  "절반은 목표에서 팔고 나머지는 평균가에서 끝났습니다",
		zonev1.ExitTarget2:    "두 목표에 모두 닿았습니다",
		zonev1.ExitT1Expiry:   "절반을 판 뒤 48시간이 지나 정리했습니다",
		zonev1.ExitExpiryOpen: "목표도 손절도 닿지 않고 48시간이 지났습니다",
	}
	zoneRecordExecutionLabels = map[string]string{
		zonev1.ExecutionRung: "나눠 사기", zonev1.ExecutionTarget1: "1차 목표에서 절반 팔기", zonev1.ExecutionStop: "손절",
		zonev1.ExecutionBreakeven: "평균가에서 나머지 팔기", zonev1.ExecutionTarget2: "2차 목표에서 팔기",
		zonev1.ExecutionExpiry: "48시간이 지나 정리",
	}
	// The reasons of 자격 미달, in the order they are counted.
	zoneRecordReasons = []struct{ code, short, sentence string }{
		{zonev1.ReasonStopTooSmall, "손절 폭 부족", fmt.Sprintf("손절 폭이 %d%%보다 좁았습니다", zonev1.MinStopPercent)},
		{zonev1.ReasonTargetNotAboveZone, "목표가 구역 위에 없음", "1차 목표가 구역 위에 있지 않았습니다"},
		{zonev1.ReasonRewardTooSmall, "손익비 부족", fmt.Sprintf("손익비가 %d에 못 미쳤습니다", zonev1.MinReward)},
	}
)

type zoneRecordPage struct {
	FeePercent            string
	Sample                int
	SampleSize, Later     int
	Verdict               string // empty until the sample is settled
	MeanNet, MeanGross    string
	Interval, NoInterval  string
	Weeks, Wins, Losses   int
	Counts                []zoneRecordCount
	Reasons               []zoneRecordCount
	Start                 string
	Symbols               []zoneRecordSymbol
	Filters               []zoneRecordFilter
	Rows                  []zoneRecordRow
	FirstURL, NextPageURL string
}

type zoneRecordCount struct {
	Label string
	N     int
}

type zoneRecordSymbol struct {
	Symbol, Through string
	Stopped         bool
}

type zoneRecordFilter struct {
	Label, URL string
	Current    bool
}

type zoneRecordRow struct {
	Symbol, URL, Formed, Group, Reward, StopPercent, NetR, Ending string
}

type zoneRecordDetailView struct {
	FeePercent, Symbol, Formed, Group string
	Backfilled                        bool

	Top, Bottom, Stop, FormedHour, Confirmed string

	Rungs                      []zoneRecordRung
	Average, StopPercent       string
	T1, Reward                 string // empty without an outcome
	StopCondition, RewardCheck zoneRecordCondition
	Waiting, Untouched         bool
	Executions                 []zoneRecordExecution
	GrossR, NetR, Fees         string // empty without a result
	Ending, Excluded           string
	MinStopPercent, MinReward  int
}

type zoneRecordRung struct{ Price, Share string }

// zoneRecordCondition is one of the rule's two conditions. Met is empty without the
// value it needs.
type zoneRecordCondition struct{ Met, Value string }

type zoneRecordExecution struct{ At, Price, Share, Reason string }

// zoneRecordOperator answers 401 and reports false without an operator.
func zoneRecordOperator(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return false
	}
	return true
}

func (s server) zoneRecordList(w http.ResponseWriter, r *http.Request) {
	if !zoneRecordOperator(w, r) {
		return
	}
	q := r.URL.Query()
	group := zonerecord.Group(q.Get("group"))
	var after *zonerecord.Cursor
	if q.Get("after") != "" || q.Get("symbol") != "" {
		formed, ok := parseZoneRecordFormed(q.Get("after"))
		if !ok || !slices.Contains(zonerecord.Symbols(), q.Get("symbol")) {
			http.NotFound(w, r)
			return
		}
		after = &zonerecord.Cursor{FormedOpen: formed, Symbol: q.Get("symbol")}
	}
	if group != "" && !slices.Contains(zoneRecordGroups, group) {
		http.NotFound(w, r)
		return
	}
	// The scans are read first. A run commits its zones with its scan, so the
	// records read afterwards hold every zone that a scan shown here covers.
	scans, err := s.zoneRecord.LastZoneScans(r.Context(), zonerecord.Rule)
	if err != nil {
		s.render(w, r, "error", zoneRecordFailure, http.StatusServiceUnavailable)
		return
	}
	records, err := s.zoneRecord.ZoneRecords(r.Context(), zonerecord.Rule)
	if err != nil {
		s.render(w, r, "error", zoneRecordFailure, http.StatusServiceUnavailable)
		return
	}
	page, err := newZoneRecordPage(records, scans, group, after, nowFunc())
	if err != nil {
		s.render(w, r, "error", zoneRecordFailure, http.StatusServiceUnavailable)
		return
	}
	s.render(w, r, "zone-record", page, http.StatusOK)
}

func (s server) zoneRecordDetail(w http.ResponseWriter, r *http.Request) {
	if !zoneRecordOperator(w, r) {
		return
	}
	symbol := r.PathValue("symbol")
	formed, ok := parseZoneRecordFormed(r.PathValue("formed"))
	if !ok || !slices.Contains(zonerecord.Symbols(), symbol) {
		http.NotFound(w, r)
		return
	}
	record, found, err := s.zoneRecord.ZoneRecord(r.Context(), zonerecord.Rule, symbol, formed)
	switch {
	case err != nil:
		s.render(w, r, "error", zoneRecordFailure, http.StatusServiceUnavailable)
		return
	case !found:
		http.NotFound(w, r)
		return
	}
	page, err := newZoneRecordDetail(record)
	if err != nil {
		s.render(w, r, "error", zoneRecordFailure, http.StatusServiceUnavailable)
		return
	}
	s.render(w, r, "zone-record-zone", page, http.StatusOK)
}

// parseZoneRecordFormed reads the path form of a formation open and nothing else.
func parseZoneRecordFormed(text string) (time.Time, bool) {
	at, err := time.Parse(zoneRecordFormedLayout, text)
	return at, err == nil && at.Format(zoneRecordFormedLayout) == text
}

func zoneRecordURL(symbol string, formed time.Time) string {
	return "/zone-record/" + symbol + "/" + formed.UTC().Format(zoneRecordFormedLayout)
}

func zoneRecordListURL(group zonerecord.Group, after *zonerecord.Cursor) string {
	q := url.Values{}
	if group != "" {
		q.Set("group", string(group))
	}
	if after != nil {
		q.Set("after", after.FormedOpen.UTC().Format(zoneRecordFormedLayout))
		q.Set("symbol", after.Symbol)
	}
	if len(q) == 0 {
		return "/zone-record"
	}
	return "/zone-record?" + q.Encode()
}

func newZoneRecordPage(records []zonerecord.Record, scans map[string]time.Time, group zonerecord.Group, after *zonerecord.Cursor, now time.Time) (zoneRecordPage, error) {
	sum, err := zonerecord.Summarize(records)
	if err != nil {
		return zoneRecordPage{}, err
	}
	page := zoneRecordPage{
		FeePercent: zoneRecordFeePercent(), Sample: sum.Sample, SampleSize: zonerecord.SampleSize, Later: sum.Later,
		Verdict: zoneRecordVerdictLabels[sum.Verdict], Weeks: sum.Weeks, Wins: sum.Wins, Losses: sum.Losses,
		MeanNet: zoneRecordRat(sum.MeanNet), MeanGross: zoneRecordRat(sum.MeanGross), Start: practiceTime(zonerecord.Bound()),
	}
	if i := sum.Interval; i != nil {
		page.Interval = zoneRecordRat(i.Low) + " ~ " + zoneRecordRat(i.High)
	} else {
		page.NoInterval = fmt.Sprintf("구간은 확정 시각이 서로 다른 주 2개 이상에 걸쳐야 계산합니다(지금 %d주)", sum.Weeks)
	}
	for _, g := range zoneRecordGroups {
		if g != zonerecord.GroupJudged {
			page.Counts = append(page.Counts, zoneRecordCount{zoneRecordGroupLabels[g], sum.Counts[g]})
		}
	}
	for _, reason := range zoneRecordReasons {
		page.Reasons = append(page.Reasons, zoneRecordCount{reason.short, sum.Ineligible[reason.code]})
	}
	for _, symbol := range zonerecord.Symbols() {
		through := scans[symbol]
		out := zoneRecordSymbol{Symbol: symbol, Stopped: zonerecord.Stopped(through, now)}
		if !through.IsZero() {
			out.Through = practiceTime(through)
		}
		page.Symbols = append(page.Symbols, out)
	}
	page.Filters = []zoneRecordFilter{{"전체", zoneRecordListURL("", nil), group == ""}}
	for _, g := range zoneRecordGroups {
		page.Filters = append(page.Filters, zoneRecordFilter{zoneRecordGroupLabels[g], zoneRecordListURL(g, nil), group == g})
	}
	if after != nil {
		page.FirstURL = zoneRecordListURL(group, nil)
	}
	var last zonerecord.Record
	for _, record := range records {
		if group != "" && zonerecord.GroupOf(record) != group {
			continue
		}
		if after != nil && !record.FormedOpen.Before(after.FormedOpen) &&
			!(record.FormedOpen.Equal(after.FormedOpen) && record.Symbol > after.Symbol) {
			continue
		}
		if len(page.Rows) == zoneRecordPageSize {
			page.NextPageURL = zoneRecordListURL(group, &zonerecord.Cursor{FormedOpen: last.FormedOpen, Symbol: last.Symbol})
			break
		}
		row, err := newZoneRecordRow(record)
		if err != nil {
			return zoneRecordPage{}, err
		}
		page.Rows, last = append(page.Rows, row), record
	}
	return page, nil
}

func newZoneRecordRow(r zonerecord.Record) (zoneRecordRow, error) {
	row := zoneRecordRow{
		Symbol: r.Symbol, URL: zoneRecordURL(r.Symbol, r.FormedOpen), Formed: practiceTime(r.FormedOpen),
		Group: zoneRecordGroupLabels[zonerecord.GroupOf(r)], Reward: "—", NetR: "—", Ending: zoneRecordEnding(r),
	}
	d := zoneRecordDecimals{}
	row.StopPercent = d.read(r.StopPercent).FloatString(2) + "%"
	if o := r.Outcome; o != nil {
		row.Reward = d.read(o.Reward).FloatString(2)
		if o.NetR != "" {
			row.NetR = zoneRecordRat(d.read(o.NetR))
		}
	}
	return row, d.err
}

func newZoneRecordDetail(r zonerecord.Record) (zoneRecordDetailView, error) {
	group := zonerecord.GroupOf(r)
	d := zoneRecordDecimals{}
	average, risk := d.read(r.Average), d.read(r.Risk)
	page := zoneRecordDetailView{
		FeePercent: zoneRecordFeePercent(), Symbol: r.Symbol, Formed: practiceTime(r.FormedOpen), Group: zoneRecordGroupLabels[group],
		Backfilled: r.Backfilled, Top: zoneRecordPrice(r.Top), Bottom: zoneRecordPrice(r.Bottom), Stop: zoneRecordPrice(r.Stop),
		FormedHour: r.FormedOpen.In(kst).Format("2006-01-02 15:04") + " ~ " + r.ConfirmedAt.In(kst).Format("15:04") + " KST", Confirmed: practiceTime(r.ConfirmedAt),
		Average: zoneRecordPrice(r.Average), StopPercent: d.read(r.StopPercent).FloatString(2) + "%",
		Waiting: r.Outcome == nil, Ending: zoneRecordEnding(r),
		MinStopPercent: zonev1.MinStopPercent, MinReward: zonev1.MinReward,
	}
	shares := zonev1.RungShares()
	for i, price := range []string{r.Top, r.Mid, r.Bottom} {
		page.Rungs = append(page.Rungs, zoneRecordRung{zoneRecordPrice(price), zoneRecordShare(shares[i])})
	}
	// The conditions are checked on the exact stored decimals, not on the
	// rounded percent or ratio shown.
	page.StopCondition = zoneRecordConditionOf(
		new(big.Rat).Mul(risk, big.NewRat(100, 1)).Cmp(new(big.Rat).Mul(average, big.NewRat(zonev1.MinStopPercent, 1))) >= 0,
		page.StopPercent)
	if o := r.Outcome; o != nil {
		t1 := d.read(o.T1)
		page.T1, page.Reward = zoneRecordPrice(o.T1), d.read(o.Reward).FloatString(2)
		// A fill is a touch, also when the hour that shows it is missing.
		_, filled := zonerecord.FirstFill(*o)
		page.Untouched = o.TouchOpen == nil && !filled
		page.RewardCheck = zoneRecordConditionOf(
			new(big.Rat).Sub(t1, average).Cmp(new(big.Rat).Mul(risk, big.NewRat(zonev1.MinReward, 1))) >= 0,
			page.Reward)
		if o.GrossR != "" && o.NetR != "" {
			gross, net := d.read(o.GrossR), d.read(o.NetR)
			page.GrossR, page.NetR = zoneRecordRat(gross), zoneRecordRat(net)
			page.Fees = new(big.Rat).Sub(gross, net).FloatString(2) + "R"
		}
		executions := slices.Clone(o.Executions)
		slices.SortStableFunc(executions, func(a, b zonerecord.Execution) int { return a.At.Compare(b.At) })
		for _, e := range executions {
			reason, ok := zoneRecordExecutionLabels[e.Reason]
			if !ok {
				reason = e.Reason
			}
			page.Executions = append(page.Executions, zoneRecordExecution{practiceTime(e.At), zoneRecordPrice(e.Price), zoneRecordShare(d.read(e.Weight)), reason})
		}
		if group == zonerecord.GroupIneligible {
			page.Excluded = o.Reason
			for _, reason := range zoneRecordReasons {
				if reason.code == o.Reason {
					page.Excluded = reason.sentence
				}
			}
		}
	}
	return page, d.err
}

// zoneRecordEnding is the sentence of 돌아보기 for the end state of one record.
func zoneRecordEnding(r zonerecord.Record) string {
	switch zonerecord.GroupOf(r) {
	case zonerecord.GroupWaiting:
		return "아직 진행 중입니다"
	case zonerecord.GroupUnfilled:
		return "48시간 동안 가격이 오지 않았습니다"
	case zonerecord.GroupGap:
		return "분봉이 빠져 결과를 정하지 못했습니다"
	}
	if sentence, ok := zoneRecordExitSentences[r.Outcome.Exit]; ok {
		return sentence
	}
	return r.Outcome.Exit
}

// zoneRecordDecimals reads stored decimals and keeps the first one that is not one.
type zoneRecordDecimals struct{ err error }

func (d *zoneRecordDecimals) read(text string) *big.Rat {
	n, ok := new(big.Rat).SetString(text)
	if !ok {
		if d.err == nil {
			d.err = fmt.Errorf("stored value %q is not a decimal", text)
		}
		return new(big.Rat)
	}
	return n
}

func zoneRecordConditionOf(met bool, value string) zoneRecordCondition {
	if met {
		return zoneRecordCondition{"충족", value}
	}
	return zoneRecordCondition{"미달", value}
}

// zoneRecordPrice writes a stored price in full.
func zoneRecordPrice(text string) string { return grouped(trimDecimal(text)) }

func zoneRecordShare(share *big.Rat) string {
	return trimDecimal(new(big.Rat).Mul(share, big.NewRat(100, 1)).FloatString(4)) + "%"
}

func zoneRecordFeePercent() string {
	return trimDecimal(big.NewRat(100, zonev1.FeeDenominator).FloatString(4))
}

// zoneRecordR writes a number of R with two places and its sign.
func zoneRecordR(text string) string {
	switch {
	case strings.Trim(text, "-0.") == "":
		return "0.00R"
	case strings.HasPrefix(text, "-"):
		return text + "R"
	}
	return "+" + text + "R"
}

func zoneRecordRat(n *big.Rat) string {
	if n == nil {
		return "—"
	}
	return zoneRecordR(n.FloatString(2))
}
