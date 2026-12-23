package board

import (
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

// The stored pattern screener (hk 9090) reads barlab's append-only pattern
// events and per-kind statistics through the board's PostgreSQL reader. The
// event table keeps every transition; the reader returns the latest stored
// state of each episode, and the page only applies fixed preset filters.

// PatternRunInfo is the latest stored pattern run of one market and timeframe.
type PatternRunInfo struct {
	ID                            int64
	Market, TF, DefinitionVersion string
	ComputedAt                    time.Time
	InputBasisAt                  *time.Time
}

// PatternEvent is one stored pattern state. Exact numeric columns and anchors
// stay as text/JSON so the board parses them without float conversion.
type PatternEvent struct {
	ID                              int64
	Market, TF, Symbol, Name, Venue string
	Kind, Direction, State          string
	StartAt                         time.Time
	BreakoutAt                      *time.Time
	BreakoutLevel, Target           *string
	StopTight, StopWide, Height     *string
	Anchors                         json.RawMessage
	DiamondVolumeLabel              string
	FirstCapturedAt                 time.Time
}

// PatternStat is one per-kind/direction row of the latest stored run.
type PatternStat struct {
	Kind, Direction           string
	SampleCount               int64
	TargetBeforeTightStopRate *string
	TargetBeforeWideStopRate  *string
	ExpectancyRTight          *string
	ExpectancyRWide           *string
	MedianPlannedRRTight      *string
	MedianPlannedRRWide       *string
	// CostBps is the round-trip cost of the statistic in basis points of entry.
	CostBps *string
}

// PatternStoreSnapshot is the latest run, its stored events and statistics.
type PatternStoreSnapshot struct {
	Run              PatternRunInfo
	Events           []PatternEvent
	Stats            []PatternStat
	DiamondPullbacks PatternDiamondPullbacks
}

// PatternDiamondPullbacks counts stored, resolved boundary-before-target
// outcomes in the selected market, timeframe and definition version.
type PatternDiamondPullbacks struct {
	Count, Sample int64
}

func (p PatternDiamondPullbacks) share() string {
	if p.Sample < 20 || p.Count < 0 || p.Count > p.Sample {
		return ""
	}
	return rrPercent(big.NewRat(p.Count, p.Sample))
}

// PatternChartEvidence is the stored evidence behind a chart's planned-trade
// expected value (hk 9123): the newest stored episode's stop widths and the
// latest run's statistic of the same kind and direction. Either part is nil
// or absent when the store has none.
type PatternChartEvidence struct {
	StopTight, StopWide *string
	Stat                *PatternStat
}

// PatternStoreReader reads the stored pattern screener inputs. ReadPatternRuns
// returns the latest run of every market/timeframe that has one.
// ReadPatternChartEvidence returns the evidence of one symbol's pattern kind.
type PatternStoreReader interface {
	ReadPatternRuns(context.Context) ([]PatternRunInfo, error)
	ReadPatternStore(context.Context, string, string) (PatternStoreSnapshot, error)
	ReadPatternChartEvidence(ctx context.Context, market, tf, symbol, kind, direction string) (PatternChartEvidence, error)
}

// WithPatternStore enables the stored preset screener on /patterns. Without it
// the page keeps the live pattern-v1 scan.
func WithPatternStore(reader PatternStoreReader) Option {
	return func(s *server) { s.patternStore = reader }
}

var storedPatternMarkets = map[string]string{
	"kr": "국내 주식", "us": "미국 주식", "upbit": "업비트", "binance": "바이낸스 현물",
}

var storedMarketOrder = []string{"kr", "us", "upbit", "binance"}
var storedTFOrder = []string{"1d", "1h", "4h"}

var storedPatKindText = map[string]string{
	"diamond_top":            "다이아몬드 천장",
	"diamond_bottom":         "다이아몬드 바닥",
	"cup_handle":             "컵앤핸들",
	"inverse_cup_handle":     "역컵앤핸들",
	"head_shoulders":         "머리어깨",
	"inverse_head_shoulders": "역머리어깨",
	"ascending_triangle":     "상승 삼각형",
	"descending_triangle":    "하락 삼각형",
	"symmetric_triangle":     "대칭 삼각형",
	"rising_wedge":           "상승 쐐기",
	"falling_wedge":          "하락 쐐기",
	"rectangle":              "박스",
	"bull_flag":              "상승 깃발",
	"bear_flag":              "하락 깃발",
	"bull_pennant":           "상승 페넌트",
	"bear_pennant":           "하락 페넌트",
	"double_top":             "이중 천장",
	"double_bottom":          "이중 바닥",
}

var storedPatStateText = map[string]string{
	"forming":        "형성 중",
	"squeeze":        "돌파 임박",
	"broke_up":       "상승 돌파",
	"broke_down":     "하락 돌파",
	"retest":         "되돌림",
	"failed":         "실패 돌파",
	"target_reached": "목표 도달",
	"stopped":        "손절",
}

// jsonDecimal accepts either a JSON number or a JSON string so numeric
// anchors keep their stored decimal text.
type jsonDecimal string

func (d *jsonDecimal) UnmarshalJSON(raw []byte) error {
	text := strings.TrimSpace(string(raw))
	if text == "" || text == "null" {
		*d = ""
		return nil
	}
	if strings.HasPrefix(text, `"`) {
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return err
		}
		*d = jsonDecimal(value)
		return nil
	}
	*d = jsonDecimal(text)
	return nil
}

type patternAnchors struct {
	SignalAt     jsonDecimal `json:"signal_at"`
	EntryClose   jsonDecimal `json:"entry_close"`
	VolumeRatio  jsonDecimal `json:"volume_ratio"`
	VolumeLabel  string      `json:"volume_label"`
	DecisionDate jsonDecimal `json:"decision_date"`
	BreakoutDate jsonDecimal `json:"breakout_date"`
	Confluence   struct {
		VolumeRatioGte18 bool `json:"volume_ratio_gte_1_8"`
	} `json:"confluence"`
}

type patternStatValues struct {
	sample     int64
	target     *big.Rat
	expectancy *big.Rat
	tight      patternStopStat
	wide       patternStopStat
}

type patternScreenerCandidate struct {
	event               PatternEvent
	anchors             patternAnchors
	entry, boundary     *big.Rat
	target              *big.Rat
	stopTight, stopWide *big.Rat
	age                 int
	hasAge              bool
	rr                  rrListRow
	stat                *patternStatValues
	volumeBreakout      bool
}

type storedPatternFilter struct {
	rrListFilter
	Market, TF, Preset string
}

func parseStoredPatternFilter(q url.Values) (storedPatternFilter, bool) {
	rr, rrOK := listRRFilter(q)
	f := storedPatternFilter{rrListFilter: rr}
	for key := range q {
		switch key {
		case "market", "tf", "preset", "rr_min", "rr_sort":
		default:
			return f, false
		}
	}
	f.Market, f.TF, f.Preset = q.Get("market"), q.Get("tf"), q.Get("preset")
	if f.Market == "" {
		f.Market = "kr"
	}
	if f.TF == "" {
		f.TF = "1d"
	}
	if f.Preset == "" {
		f.Preset = patternPresets[0].ID
	}
	ok := rrOK && storedPatternMarkets[f.Market] != "" &&
		storedPatternTFSupported(f.Market, f.TF)
	if !ok {
		return f, false
	}
	if _, ok := patternPresetByID(f.Preset); !ok {
		return f, false
	}
	return f, true
}

type patternPreset struct {
	ID, Name string
	Match    func(patternScreenerCandidate) bool
}

func patternIsBreakout(state string) bool {
	return state == "broke_up" || state == "broke_down"
}

var patternPresets = []patternPreset{
	{"squeeze", "돌파 임박", func(c patternScreenerCandidate) bool {
		return c.event.State == "squeeze"
	}},
	{"retest", "돌파 후 되돌림", func(c patternScreenerCandidate) bool {
		return c.event.State == "retest" && c.event.Direction == "up" &&
			c.stopWide != nil && c.rr.ratio != nil && c.rr.ratio.Cmp(big.NewRat(2, 1)) >= 0
	}},
	{"verified", "검증된 패턴 돌파", func(c patternScreenerCandidate) bool {
		if !patternIsBreakout(c.event.State) || !c.hasAge || c.age > 3 {
			return false
		}
		return c.stat != nil && c.stat.sample >= 100 &&
			c.stat.expectancy != nil && c.stat.expectancy.Sign() > 0
	}},
	{"volume_breakout", "거래량 동반 돌파", func(c patternScreenerCandidate) bool {
		return patternIsBreakout(c.event.State) && c.volumeBreakout
	}},
	{"failed", "실패 돌파 반전", func(c patternScreenerCandidate) bool {
		return c.event.State == "failed" && c.hasAge && c.age <= 3
	}},
	{"down", "하락 패턴 (매도·숏 후보)", func(c patternScreenerCandidate) bool {
		return c.event.Direction == "down" &&
			(c.event.State == "squeeze" || patternIsBreakout(c.event.State))
	}},
}

func patternPresetByID(id string) (patternPreset, bool) {
	for _, preset := range patternPresets {
		if preset.ID == id {
			return preset, true
		}
	}
	return patternPreset{}, false
}

type patternScreenerRow struct {
	Symbol, Name, Market, TF, Kind, State, Age string
	Boundary, Distance, Target, Stops, URL     string
	TargetRate, Expectancy, Sample             string
	VolumeLabel                                string
	// EV and Kelly are the per-stop expected value and 1/4 Kelly size; StatNote
	// is their tooltip (hk 9123).
	EV, Kelly, StatNote string
	RR                  rrListRow
}

type patternScreenerPage struct {
	storedPatternFilter
	Budget               rrListBudget
	Markets, Timeframes  []link
	Presets              []link
	RunTime, InputBasis  string
	Stale, NoRun         bool
	Error                string
	DiamondPullbacks     PatternDiamondPullbacks
	DiamondPullbackShare string
	Rows                 []patternScreenerRow
}

func patternStoredURL(query url.Values, market, tf, preset string) string {
	q := url.Values{}
	if market != "" {
		q.Set("market", market)
	}
	if tf != "" {
		q.Set("tf", tf)
	}
	if preset != "" {
		q.Set("preset", preset)
	}
	for _, key := range []string{"rr_min", "rr_sort"} {
		if value := query.Get(key); value != "" {
			q.Set(key, value)
		}
	}
	encoded := q.Encode()
	if encoded == "" {
		return "/patterns"
	}
	return "/patterns?" + encoded
}

func (s server) patternScreenerPage(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	filter, ok := parseStoredPatternFilter(query)
	if err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	budget, ok := readListBudget(w, r)
	if !ok {
		return
	}
	runs, err := s.patternStore.ReadPatternRuns(r.Context())
	if err != nil {
		if r.Context().Err() != nil {
			return
		}
		page := s.newPatternScreenerPage(filter, query, nil, nil)
		page.Error = "저장된 패턴 실행을 읽지 못했습니다."
		if patternReadTimedOut(err) {
			page.Error = "저장된 패턴 실행 목록 조회 시간이 초과되었습니다. 잠시 뒤 다시 시도해 주세요."
		}
		s.render(w, r, "patterns-screener-page", page, http.StatusOK)
		return
	}
	available := map[string]map[string]PatternRunInfo{}
	for _, run := range runs {
		if storedPatternMarkets[run.Market] == "" || !storedPatternTFSupported(run.Market, run.TF) {
			continue
		}
		if available[run.Market] == nil {
			available[run.Market] = map[string]PatternRunInfo{}
		}
		if current, ok := available[run.Market][run.TF]; !ok || run.ComputedAt.After(current.ComputedAt) ||
			(run.ComputedAt.Equal(current.ComputedAt) && run.ID > current.ID) {
			available[run.Market][run.TF] = run
		}
	}
	if filter.TF != "1d" && available[filter.Market][filter.TF].Market == "" {
		http.NotFound(w, r)
		return
	}
	run, hasRun := available[filter.Market][filter.TF]
	var snapshot PatternStoreSnapshot
	if hasRun {
		snapshot, err = s.patternStore.ReadPatternStore(r.Context(), filter.Market, filter.TF)
		if err != nil {
			if r.Context().Err() != nil {
				return
			}
			page := s.newPatternScreenerPage(filter, query, available, &run)
			page.Error = "저장된 패턴을 읽지 못했습니다."
			if patternReadTimedOut(err) {
				page.Error = "저장된 패턴 조회 시간이 초과되었습니다. 선택한 시장과 시간봉의 패턴을 불러오지 못했습니다. 잠시 뒤 다시 시도해 주세요."
			}
			s.render(w, r, "patterns-screener-page", page, http.StatusOK)
			return
		}
		if snapshot.Run.ComputedAt.IsZero() {
			snapshot.Run = run
		}
		if snapshot.Run.Market == "" {
			snapshot.Run.Market = filter.Market
		}
		if snapshot.Run.TF == "" {
			snapshot.Run.TF = filter.TF
		}
	} else {
		snapshot.Run = run
	}
	page := s.buildPatternScreenerPage(filter, query, available, &snapshot, hasRun)
	page.Budget = budget
	for i := range page.Rows {
		page.Rows[i].RR.size(budget)
	}
	s.render(w, r, "patterns-screener-page", page, http.StatusOK)
}

func patternReadTimedOut(err error) bool {
	var pgErr *pgconn.PgError
	return errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &pgErr) && pgErr.Code == "57014" && pgErr.Message == "canceling statement due to statement timeout")
}

func storedPatternTFSupported(market, tf string) bool {
	switch tf {
	case "1d", "1h":
		return true
	case "4h":
		return market == "binance"
	}
	return false
}

func storedFallbackTF(available map[string]map[string]PatternRunInfo, market string) string {
	for _, tf := range storedTFOrder {
		if storedPatternTFSupported(market, tf) && available[market][tf].Market != "" {
			return tf
		}
	}
	return "1d"
}

func (s server) newPatternScreenerPage(filter storedPatternFilter, query url.Values, available map[string]map[string]PatternRunInfo, run *PatternRunInfo) patternScreenerPage {
	page := patternScreenerPage{storedPatternFilter: filter}
	for _, market := range storedMarketOrder {
		tf := filter.TF
		if !storedPatternTFSupported(market, tf) || available[market][tf].Market == "" {
			tf = storedFallbackTF(available, market)
		}
		page.Markets = append(page.Markets, link{
			Name:    storedPatternMarkets[market],
			URL:     patternStoredURL(query, market, tf, filter.Preset),
			Current: market == filter.Market,
		})
	}
	for _, tf := range storedTFOrder {
		if !storedPatternTFSupported(filter.Market, tf) || (tf != "1d" && available[filter.Market][tf].Market == "") {
			continue
		}
		page.Timeframes = append(page.Timeframes, link{
			Name:    tf,
			URL:     patternStoredURL(query, filter.Market, tf, filter.Preset),
			Current: tf == filter.TF,
		})
	}
	for _, preset := range patternPresets {
		page.Presets = append(page.Presets, link{
			Name:    preset.Name,
			URL:     patternStoredURL(query, filter.Market, filter.TF, preset.ID),
			Current: preset.ID == filter.Preset,
		})
	}
	if run != nil && !run.ComputedAt.IsZero() {
		page.RunTime = run.ComputedAt.In(kst).Format("2006-01-02 15:04:05") + " KST"
		if run.InputBasisAt != nil && !run.InputBasisAt.IsZero() {
			page.InputBasis = run.InputBasisAt.In(kst).Format("2006-01-02 15:04") + " KST"
		}
		page.Stale = patternRunStale(filter.Market, filter.TF, run.ComputedAt, nowFunc())
	}
	return page
}

func (s server) buildPatternScreenerPage(filter storedPatternFilter, query url.Values, available map[string]map[string]PatternRunInfo, snapshot *PatternStoreSnapshot, hasRun bool) patternScreenerPage {
	page := s.newPatternScreenerPage(filter, query, available, &snapshot.Run)
	if !hasRun {
		page.NoRun = true
		return page
	}
	page.DiamondPullbacks = snapshot.DiamondPullbacks
	page.DiamondPullbackShare = snapshot.DiamondPullbacks.share()
	preset, _ := patternPresetByID(filter.Preset)
	stats := patternStatMap(snapshot.Stats)
	basis := snapshot.Run.ComputedAt
	if snapshot.Run.InputBasisAt != nil && !snapshot.Run.InputBasisAt.IsZero() {
		basis = *snapshot.Run.InputBasisAt
	}
	var candidates []patternScreenerCandidate
	for _, event := range snapshot.Events {
		candidate := newPatternScreenerCandidate(filter.Market, filter.TF, event, stats, basis)
		if preset.Match(candidate) {
			candidates = append(candidates, candidate)
		}
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		a, b := candidates[i], candidates[j]
		if a.hasAge != b.hasAge {
			return a.hasAge
		}
		if a.hasAge && a.age != b.age {
			return a.age < b.age
		}
		if a.event.Symbol != b.event.Symbol {
			return a.event.Symbol < b.event.Symbol
		}
		if a.event.Kind != b.event.Kind {
			return a.event.Kind < b.event.Kind
		}
		return a.event.StartAt.Before(b.event.StartAt)
	})
	for _, candidate := range candidates {
		page.Rows = append(page.Rows, newPatternScreenerRow(filter.Market, filter.TF, candidate))
	}
	rows := selectRRRows(page.Rows, filter.rrListFilter, func(row *patternScreenerRow) *rrListRow { return &row.RR })
	page.Rows = rows
	return page
}

func patternStatMap(stats []PatternStat) map[string]*patternStatValues {
	out := make(map[string]*patternStatValues, len(stats))
	for _, stat := range stats {
		values := &patternStatValues{sample: stat.SampleCount}
		values.target = firstStatRat(stat.TargetBeforeWideStopRate, stat.TargetBeforeTightStopRate)
		values.expectancy = firstStatRat(stat.ExpectancyRWide, stat.ExpectancyRTight)
		values.tight = patternStopStat{expectancy: patternStatNumber(stat.ExpectancyRTight), rr: patternStatNumber(stat.MedianPlannedRRTight)}
		values.wide = patternStopStat{expectancy: patternStatNumber(stat.ExpectancyRWide), rr: patternStatNumber(stat.MedianPlannedRRWide)}
		out[stat.Kind+"\x00"+stat.Direction] = values
	}
	return out
}

func firstStatRat(values ...*string) *big.Rat {
	for _, value := range values {
		if value == nil {
			continue
		}
		if parsed, ok := parsePatternRat(*value); ok {
			return parsed
		}
	}
	return nil
}

func newPatternScreenerCandidate(market, tf string, event PatternEvent, stats map[string]*patternStatValues, basis time.Time) patternScreenerCandidate {
	candidate := patternScreenerCandidate{event: event}
	if len(event.Anchors) > 0 {
		_ = json.Unmarshal(event.Anchors, &candidate.anchors)
	}
	parse := func(value *string) *big.Rat {
		if value == nil {
			return nil
		}
		parsed, _ := parsePatternRat(*value)
		return parsed
	}
	candidate.boundary = parse(event.BreakoutLevel)
	candidate.target = parse(event.Target)
	candidate.stopTight = parse(event.StopTight)
	candidate.stopWide = parse(event.StopWide)
	if parsed, ok := parsePatternRat(string(candidate.anchors.EntryClose)); ok && parsed.Sign() > 0 {
		candidate.entry = parsed
	}
	candidate.stat = stats[event.Kind+"\x00"+event.Direction]
	if stateTime, ok := patternStateTime(event, candidate.anchors); ok {
		if age, ok := patternCandidateAge(market, tf, stateTime, basis); ok {
			candidate.age, candidate.hasAge = age, true
		}
	}
	if ratio, ok := parsePatternRat(string(candidate.anchors.VolumeRatio)); ok {
		candidate.volumeBreakout = ratio.Cmp(big.NewRat(18, 10)) >= 0
	} else {
		candidate.volumeBreakout = candidate.anchors.Confluence.VolumeRatioGte18
	}
	candidate.rr = patternEventRiskReward(market, event, candidate)
	return candidate
}

func patternEventRiskReward(market string, event PatternEvent, candidate patternScreenerCandidate) rrListRow {
	side := "short"
	if event.Direction == "up" {
		side = "long"
	}
	stop := candidate.stopWide
	if stop == nil {
		stop = candidate.stopTight
	}
	levels := rrLevels{Side: side}
	basis := "저장 이벤트 진입 종가 기준"
	if candidate.entry != nil {
		levels.Entry = exactDecimal(candidate.entry)
	}
	if stop != nil {
		levels.Stop = exactDecimal(stop)
		if candidate.stopWide != nil {
			basis += " · 넓은 손절"
		} else {
			basis += " · 좁은 손절"
		}
	}
	if candidate.target != nil {
		levels.Target = exactDecimal(candidate.target)
	}
	var row rrListRow
	if candidate.entry == nil || stop == nil || candidate.target == nil {
		row = rrListRow{Levels: levels, Basis: basis}
	} else {
		row = newRRListRowPrices(market, basis, levels, riskreward.Prices{
			Entry: candidate.entry, Stop: stop, Targets: []*big.Rat{candidate.target},
		})
	}
	row.Currency = storedPatternCurrency(market, event.Symbol)
	return row
}

func parsePatternRat(text string) (*big.Rat, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(text)
	return r, ok
}

func parsePatternTime(text string) (time.Time, bool) {
	text = strings.TrimSpace(text)
	if text == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{
		time.RFC3339Nano,
		"2006-01-02T15:04:05.999999999",
		"2006-01-02 15:04:05.999999999",
		time.DateOnly,
	} {
		if at, err := time.Parse(layout, text); err == nil {
			return at, true
		}
	}
	return time.Time{}, false
}

func patternStateTime(event PatternEvent, anchors patternAnchors) (time.Time, bool) {
	candidates := []string{string(anchors.SignalAt)}
	if event.State == "squeeze" || event.State == "forming" {
		candidates = append(candidates, string(anchors.DecisionDate))
	}
	if event.BreakoutAt != nil && !event.BreakoutAt.IsZero() {
		candidates = append(candidates, event.BreakoutAt.Format(time.RFC3339Nano))
	}
	candidates = append(candidates, string(anchors.BreakoutDate))
	for _, text := range candidates {
		if at, ok := parsePatternTime(text); ok {
			return at, true
		}
	}
	if !event.StartAt.IsZero() {
		return event.StartAt, true
	}
	return time.Time{}, false
}

func patternTFStep(tf string) time.Duration {
	switch tf {
	case "1d":
		return 24 * time.Hour
	case "4h":
		return 4 * time.Hour
	case "1h":
		return time.Hour
	}
	return 0
}

func patternCandidateAge(market, tf string, stateTime, basis time.Time) (int, bool) {
	if stateTime.IsZero() || basis.IsZero() {
		return 0, false
	}
	step := patternTFStep(tf)
	if step <= 0 {
		return 0, false
	}
	if market == "kr" || market == "us" {
		return chartseries.RegularBarsBetween(market, stateTime, basis, step), true
	}
	delta := basis.Sub(stateTime)
	if delta < 0 {
		delta = 0
	}
	return int(delta / step), true
}

func patternRunStale(market, tf string, computedAt, now time.Time) bool {
	if computedAt.IsZero() {
		return false
	}
	if tf == "1d" {
		if market == "kr" || market == "us" {
			next := chartseries.DailyEndAfter(market, computedAt)
			return !next.IsZero() && !next.After(now)
		}
		return !computedAt.Add(24 * time.Hour).After(now)
	}
	step := patternTFStep(tf)
	return step > 0 && !computedAt.Add(step).After(now)
}

func storedPatternCurrency(market, symbol string) string {
	switch market {
	case "kr":
		return "KRW"
	case "us":
		return "USD"
	case "upbit":
		if quote, _, ok := strings.Cut(symbol, "-"); ok && quote != "" {
			return quote
		}
		return "KRW"
	case "binance":
		if quote := binanceSymbolQuote(symbol); quote != "" {
			return quote
		}
		return "USDT"
	}
	return "USDT"
}

func newPatternScreenerRow(market, tf string, candidate patternScreenerCandidate) patternScreenerRow {
	event := candidate.event
	currency := storedPatternCurrency(market, event.Symbol)
	chartTF := tf
	if chartMarketStep(market, chartTF) == 0 || !storedPatternTFSupported(market, chartTF) {
		chartTF = "1h"
	}
	showPrice := func(price *big.Rat, raw *string) string {
		if price != nil {
			return displayNumber(exactDecimal(price), currency, displayPrice)
		}
		if raw != nil && *raw != "" {
			return displayNumber(*raw, currency, displayPrice)
		}
		return "—"
	}
	row := patternScreenerRow{
		Symbol: event.Symbol, Name: event.Name, Market: storedPatternMarkets[market], TF: tf,
		Kind: storedPatKindText[event.Kind], State: storedPatStateText[event.State],
		Age: "—", Boundary: showPrice(candidate.boundary, event.BreakoutLevel),
		Target: showPrice(candidate.target, event.Target), URL: chartLink(market, event.Symbol, chartTF),
		TargetRate: "—", Expectancy: "—", Sample: "—",
		EV: "—", Kelly: "—",
		RR: candidate.rr,
	}
	if row.Kind == "" {
		row.Kind = event.Kind
	}
	if event.Kind == chartseries.PatternDiamondTop || event.Kind == chartseries.PatternDiamondBottom {
		row.VolumeLabel = diamondVolumeText[candidate.anchors.VolumeLabel]
		if row.VolumeLabel == "" {
			row.VolumeLabel = diamondVolumeText[event.DiamondVolumeLabel]
		}
		if row.VolumeLabel == "" {
			row.VolumeLabel = diamondVolumeText[chartseries.DiamondVolumeUnknown]
		}
	}
	if row.State == "" {
		row.State = event.State
	}
	if candidate.hasAge {
		row.Age = strconv.Itoa(candidate.age) + "봉"
	}
	if candidate.entry != nil && candidate.boundary != nil && candidate.entry.Sign() > 0 {
		gap := new(big.Rat).Sub(candidate.boundary, candidate.entry)
		gap.Mul(gap, big.NewRat(100, 1))
		gap.Quo(gap, candidate.entry)
		value, _ := gap.Float64()
		row.Distance = strconv.FormatFloat(value, 'f', 2, 64) + "%"
		if value > 0 {
			row.Distance = "+" + row.Distance
		}
	} else {
		row.Distance = "—"
	}
	var stops []string
	if candidate.stopTight != nil {
		stops = append(stops, "좁음 "+showPrice(candidate.stopTight, event.StopTight))
	}
	if candidate.stopWide != nil {
		stops = append(stops, "넓음 "+showPrice(candidate.stopWide, event.StopWide))
	}
	row.Stops = "—"
	if len(stops) > 0 {
		row.Stops = strings.Join(stops, " · ")
	}
	if candidate.stat != nil {
		if candidate.stat.target != nil {
			row.TargetRate = rrPercent(candidate.stat.target)
		}
		if candidate.stat.expectancy != nil {
			row.Expectancy = rrText(candidate.stat.expectancy) + "R"
		}
		row.Sample = strconv.FormatInt(candidate.stat.sample, 10)
		row.EV, row.Kelly, row.StatNote = patternStatCells(candidate.stat)
	}
	return row
}
