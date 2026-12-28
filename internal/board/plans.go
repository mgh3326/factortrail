package board

import (
	"context"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
	"github.com/mgh3326/factortrail/internal/tradeplanscore"
)

// PlanSource lists the stored virtual trade plans (hk 8845).
type PlanSource interface {
	ListPlans(context.Context, predictions.PlanFilter) ([]predictions.PlanRow, error)
}

// WithTradePlans enables the /plans page: the authors' aggregates and each
// plan drawn on its chart. bars reads the bars the plans are replayed over.
// Without it the page does not exist.
func WithTradePlans(src PlanSource, bars predictionscore.BarReader) Option {
	return func(s *server) { s.plans, s.planBars = src, bars }
}

// px prints a coordinate with one decimal.
type px float64

func (p px) String() string { return strconv.FormatFloat(float64(p), 'f', 1, 64) }

type planCandle struct {
	X, W, WickX, WickTop, WickBottom, BodyY, BodyH px
	Down                                           bool
	Tip                                            string
}

type planTick struct {
	Pos  px
	Text string
}

const (
	planChartW     = 760.0
	planChartH     = 250.0
	planPadL       = 78.0
	planPadR       = 64.0
	planPadT       = 26.0
	planPadB       = 22.0
	planMaxBars    = 160
	planEmptySlots = 14
)

// planLine is a horizontal level: the stop, a target or the entry edge.
type planLine struct {
	Y, X1, X2, LabelY px
	Kind              string // stop | target | entry
	Label             string
}

// planMark is the fill or the exit, a dot on the chart.
type planMark struct {
	X, Y  px
	Label string
	Kind  string // entry | exit
}

type planChart struct {
	Width, Height  px
	Left, Right    px
	Top, Bottom    px
	Candles        []planCandle
	ZoneX, ZoneY   px
	ZoneW, ZoneH   px
	Lines          []planLine
	Marks          []planMark
	YTicks, XTicks []planTick
	Badge          string
	HasBars        bool
}

// planCard is one plan with its result and chart.
type planCard struct {
	RR                  rrListRow
	RRURL               string
	ID                  int64
	Mode, ModeKey       string
	KindLabel, Author   string
	Symbol, Side, Rule  string
	Zone, Stop, Targets string
	Partial             string
	Published, Expires  string
	State, StateLabel   string
	Reason              string
	R                   string
	TargetsHit          int
	Rationale, Source   string
	Buckets             string
	// Ladder lists the entry levels of a plan with a ladder (hk 8863); empty
	// for the single zone. FilledWeight is the share that filled, for example 50%.
	Ladder       []planLevel
	FilledWeight string
	Chart        planChart
}

// planLevel is one entry level of a ladder and whether price traded through it.
type planLevel struct {
	Price, Weight, Status string
	Filled                bool
}

type planAggRow struct {
	Mode, ModeKey, Kind, Author, Symbol                    string
	Plans, Entered, NotTriggered, Pending, Open, Ambiguous int
	Unknown, Decided, Wins                                 int
	TriggeredRate, WinRate, AvgR, Dimension, Bucket        string
}

type plansPage struct {
	rrListFilter
	Budget                 rrListBudget
	RecordMode, AuthorKind string
	RRFilteredEmpty        bool
	Filters                []link
	Kinds                  []link
	Rows                   []planAggRow
	Context                []planAggRow
	Cards                  []planCard
	Notes                  []string
	ReadAt                 string
	Empty                  bool
	Problem                string
}

func planModeLabel(mode string) string {
	if mode == predictions.RecordRetro {
		return "사후 기록"
	}
	return "라이브"
}

func authorKindLabel(kind string) string {
	switch kind {
	case predictions.AuthorOperator:
		return "운영자"
	case predictions.AuthorClaude:
		return "Claude"
	case predictions.AuthorAnalyst:
		return "분석가"
	}
	return "규칙"
}

func planStateLabel(state string) string {
	switch state {
	case tradeplanscore.StatePending:
		return "대기"
	case tradeplanscore.StateNotTriggered:
		return "미진입"
	case tradeplanscore.StateOpen:
		return "보유 중"
	case tradeplanscore.StateStopped:
		return "손절"
	case tradeplanscore.StateTargetHit:
		return "목표 도달"
	case tradeplanscore.StateExpiredOpen:
		return "만기 평가"
	case tradeplanscore.StateAmbiguous:
		return "판정 불가"
	}
	return "불명"
}

func planReasonLabel(reason string) string {
	switch reason {
	case tradeplanscore.ReasonWaitingForEntry:
		return "아직 진입 구간에 닿지 않았고 만기 전입니다"
	case tradeplanscore.ReasonPositionOpen:
		return "진입했고 손절·최종 목표에 닿지 않았습니다"
	case tradeplanscore.ReasonExpiredNoEntry:
		return "만기까지 진입하지 않았습니다"
	case tradeplanscore.ReasonStopBeforeEntry:
		return "진입 확정 전에 손절가에 닿아 계획이 무효입니다"
	case tradeplanscore.ReasonStopHit:
		return "손절가에 닿았습니다"
	case tradeplanscore.ReasonStopToEntry:
		return "절반 익절 뒤 손절이 진입가로 옮겨져 남은 절반이 정리되었습니다"
	case tradeplanscore.ReasonLastTargetHit:
		return "마지막 목표에 닿았습니다"
	case tradeplanscore.ReasonMarkToClose:
		return "만기에 보유 중이라 마지막 종가로 평가했습니다"
	case tradeplanscore.ReasonEntryBeyondTarget:
		return "확정 종가가 이미 첫 목표 이상(숏은 이하)이라 잡을 거래가 없습니다"
	case tradeplanscore.ReasonNoBarInWindow:
		return "공개와 만기 사이에 닫힌 봉이 한 개도 없어 아무 봉도 보지 못했습니다"
	case tradeplanscore.ReasonSameBarStopTarget:
		return "한 봉이 손절가와 목표에 모두 닿아 순서를 알 수 없습니다(R 없음)"
	case tradeplanscore.ReasonTargetBarNotStored:
		return "일봉 저장을 기다리고 있습니다"
	case tradeplanscore.ReasonBarMissing:
		return "판정에 필요한 봉이 없습니다(손실로 세지 않음)"
	case tradeplanscore.ReasonCoverageUnknown:
		return "판정에 필요한 봉의 가격이나 분봉 범위를 확인하지 못했습니다"
	case tradeplanscore.ReasonSourceError:
		return "봉을 읽지 못했습니다"
	case tradeplanscore.ReasonNotConfigured:
		return "봉을 읽는 소스가 설정되지 않았습니다"
	}
	return ""
}

func planBucketLabel(dim, bucket string) string {
	suffix := ""
	if b, ok := strings.CutSuffix(bucket, "_backfilled"); ok {
		bucket, suffix = b, " (사후 수신)"
	}
	var label string
	switch dim + "/" + bucket {
	case "funding/lt0":
		label = "펀딩 < 0"
	case "funding/ge0":
		label = "펀딩 ≥ 0"
	case "volume/below_avg":
		label = "확인 봉 거래량 평균 미만"
	case "volume/above_avg":
		label = "확인 봉 거래량 평균 이상"
	default:
		label = planDimensionLabel(dim) + " 자료 없음"
	}
	return label + suffix
}

func planDimensionLabel(dim string) string {
	if dim == "funding" {
		return "펀딩"
	}
	return "거래량"
}

func ratePct(f *float64) string {
	if f == nil {
		return "—"
	}
	return strconv.FormatFloat(*f*100, 'f', 1, 64) + "%"
}

func orDash(s *string) string {
	if s == nil {
		return "—"
	}
	return *s
}

func aggRow(a tradeplanscore.Aggregate) planAggRow {
	row := planAggRow{
		Mode: planModeLabel(a.RecordMode), ModeKey: a.RecordMode, Kind: authorKindLabel(a.AuthorKind), Author: a.Author, Symbol: a.Symbol,
		Plans: a.Plans, Entered: a.Entered, NotTriggered: a.NotTriggered, Pending: a.Pending, Open: a.Open, Ambiguous: a.Ambiguous,
		Unknown: a.Unknown, Decided: a.Decided, Wins: a.Wins,
		TriggeredRate: ratePct(a.TriggeredRate), WinRate: ratePct(a.WinRate), AvgR: orDash(a.AvgR),
	}
	if a.Dimension != "" {
		row.Dimension, row.Bucket = planDimensionLabel(a.Dimension), planBucketLabel(a.Dimension, a.Bucket)
	}
	return row
}

func (s server) plansPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	f := predictions.PlanFilter{RecordMode: q.Get("record_mode"), AuthorKind: q.Get("author_kind"), Limit: predictions.MaxListLimit}
	rr, ok := listRRFilter(q)
	if !ok || f.Validate() != nil || s.plans == nil {
		http.NotFound(w, r)
		return
	}
	budget, ok := readListBudget(w, r)
	if !ok {
		return
	}
	now := nowFunc().UTC()
	page := plansPage{rrListFilter: rr, Budget: budget, RecordMode: f.RecordMode, AuthorKind: f.AuthorKind, ReadAt: now.In(kst).Format("01-02 15:04") + " KST"}
	for _, m := range []struct{ key, label string }{{"", "전체"}, {predictions.RecordLive, "라이브"}, {predictions.RecordRetro, "사후 기록"}} {
		page.Filters = append(page.Filters, link{Name: m.label, URL: plansRRURL(m.key, f.AuthorKind, rr), Current: m.key == f.RecordMode})
	}
	for _, k := range []struct{ key, label string }{{"", "전체"}, {predictions.AuthorOperator, "운영자"}, {predictions.AuthorClaude, "Claude"}, {predictions.AuthorAnalyst, "분석가"}, {predictions.AuthorRule, "규칙"}} {
		page.Kinds = append(page.Kinds, link{Name: k.label, URL: plansRRURL(f.RecordMode, k.key, rr), Current: k.key == f.AuthorKind})
	}
	rows, err := s.plans.ListPlans(r.Context(), f)
	switch {
	case err != nil:
		page.Problem = "매매 계획을 불러오지 못했습니다."
	case len(rows) == 0:
		page.Empty = true
	default:
		if len(rows) == predictions.MaxListLimit {
			page.Notes = append(page.Notes, "계획은 최근 "+strconv.Itoa(predictions.MaxListLimit)+"건까지만 읽었습니다")
		}
		report := tradeplanscore.Score(r.Context(), s.planBars, rows, now)
		for _, a := range report.Aggregates {
			page.Rows = append(page.Rows, aggRow(a))
		}
		for _, a := range report.BucketAggregates {
			page.Context = append(page.Context, aggRow(a))
		}
		for _, sc := range report.Rows {
			card := planCardOf(sc)
			card.RR, card.RRURL = planRiskReward(sc.PlanRow)
			page.Cards = append(page.Cards, card)
		}
		page.Cards = selectRRRows(page.Cards, rr, func(card *planCard) *rrListRow { return &card.RR })
		page.RRFilteredEmpty = rr.RRMin != "" && len(page.Cards) == 0
		for i := range page.Cards {
			page.Cards[i].RR.size(budget)
		}
	}
	s.render(w, r, "plans-page", page, http.StatusOK)
}

func plansRRURL(mode, kind string, filter rrListFilter) string {
	path, query, _ := strings.Cut(plansURL(mode, kind), "?")
	if filter.RRMin == "" && filter.RRSort == "" {
		return plansURL(mode, kind)
	}
	q, _ := url.ParseQuery(query)
	if filter.RRMin != "" {
		q.Set("rr_min", filter.RRMin)
	}
	if filter.RRSort != "" {
		q.Set("rr_sort", filter.RRSort)
	}
	return path + "?" + q.Encode()
}

func planRiskReward(p predictions.PlanRow) (rrListRow, string) {
	sym, err := predictionscore.ParsePredictionSymbol(p.Symbol)
	market, _ := chartseries.StockRoute(sym.Exchange)
	if market == "" {
		market = strings.ToLower(sym.Exchange)
	}
	levels := rrLevels{Side: p.Side, Stop: p.Stop}
	var lo, hi *big.Rat
	for _, level := range planPositionLadder(p) {
		price, ok := riskreward.PositiveDecimal(level.Price)
		if !ok {
			lo, hi = nil, nil
			break
		}
		if lo == nil || price.Cmp(lo) < 0 {
			lo = price
		}
		if hi == nil || price.Cmp(hi) > 0 {
			hi = price
		}
	}
	prices := riskreward.Prices{}
	if lo != nil {
		prices.Entry = adverseEntry(lo, hi, p.Side)
	}
	if stop, ok := riskreward.PositiveDecimal(p.Stop); ok {
		prices.Stop = stop
	}
	if len(p.Targets) > 0 {
		levels.Target = p.Targets[0]
		if target, ok := riskreward.PositiveDecimal(p.Targets[0]); ok {
			prices.Targets = []*big.Rat{target}
		}
	}
	if len(p.Targets) > 1 {
		levels.Target2 = p.Targets[1]
	}
	levels.Entry = exactDecimal(adverseEntry(lo, hi, p.Side))
	row := newRRListRowPrices(market, "", levels, prices)
	if err != nil {
		return row, ""
	}
	symbol := sym.Ticker
	if sym.ATSymbol != "" {
		symbol = sym.ATSymbol
		row.Currency, _, _ = strings.Cut(symbol, "-")
	} else if sym.Exchange == "BINANCE" {
		row.Currency = binanceSymbolQuote(symbol)
	}
	tf := p.TF
	if chartMarketStep(market, tf) == 0 {
		tf = "1h"
	}
	return row, rrChartLink(market, symbol, tf, levels, prices)
}

func plansURL(mode, kind string) string {
	q := url.Values{}
	if mode != "" {
		q.Set("record_mode", mode)
	}
	if kind != "" {
		q.Set("author_kind", kind)
	}
	if len(q) == 0 {
		return "/plans"
	}
	return "/plans?" + q.Encode()
}

func planCardOf(sc tradeplanscore.Scored) planCard {
	side := "롱"
	if sc.Side == predictions.SideShort {
		side = "숏"
	}
	rule := "터치 진입"
	if sc.EntryRule == predictions.RuleCloseBack {
		rule = "종가 복귀 진입"
	}
	partial := "전량 정리"
	if sc.Partial == predictions.PartialHalf {
		partial = "1목표 절반 익절 후 손절을 진입가로"
	}
	targets := make([]string, len(sc.Targets))
	for i, t := range sc.Targets {
		targets[i] = trimDecimal(t)
	}
	card := planCard{
		ID: sc.ID, Mode: planModeLabel(sc.RecordMode), ModeKey: sc.RecordMode, KindLabel: authorKindLabel(sc.AuthorKind), Author: sc.Author,
		Symbol: sc.Symbol, Side: side, Rule: rule, Partial: partial,
		Zone: trimDecimal(sc.EntryLow) + " – " + trimDecimal(sc.EntryHigh), Stop: trimDecimal(sc.Stop), Targets: strings.Join(targets, " · "),
		Published: sc.PublishedAt.In(kst).Format("01-02 15:04"), Expires: sc.ExpiresAt.In(kst).Format("01-02 15:04"),
		State: sc.State, StateLabel: planStateLabel(sc.State), Reason: planReasonLabel(sc.Reason), R: "—", TargetsHit: sc.TargetsHit,
	}
	if sc.R != nil {
		card.R = *sc.R + "R"
	}
	if sc.Rationale != nil {
		card.Rationale = *sc.Rationale
	}
	if sc.SourceRef != nil {
		card.Source = *sc.SourceRef
	}
	for _, l := range sc.LadderFills {
		lv := planLevel{Price: trimDecimal(l.Price), Weight: percentOf(l.Weight), Filled: l.Filled, Status: "미체결"}
		if l.FillBarAt != nil {
			lv.Status = "체결 " + l.FillBarAt.In(kst).Format("01-02 15:04")
		}
		card.Ladder = append(card.Ladder, lv)
	}
	if sc.FilledWeight != nil {
		card.FilledWeight = percentOf(*sc.FilledWeight)
	}
	card.Buckets = planBucketLabel("funding", sc.ContextBuckets["funding"]) + " · " + planBucketLabel("volume", sc.ContextBuckets["volume"])
	card.Chart = planChartOf(sc, card)
	return card
}

// percentOf writes a weight such as 0.25 as 25%.
func percentOf(weight string) string {
	r, ok := new(big.Rat).SetString(weight)
	if !ok {
		return weight
	}
	return trimDecimal(r.Mul(r, big.NewRat(100, 1)).FloatString(2)) + "%"
}

func parseF(s string) float64 {
	f, _ := strconv.ParseFloat(s, 64)
	return f
}

// planWindowStart is where the planMaxBars drawn bars begin when there are more.
// A decided plan ends a few bars after its exit and, when the entry still fits,
// starts a few bars before it; a plan with no exit (pending, open, not
// triggered, unknown) shows its latest bars, which are the ones that decide
// whether it is still waiting.
func planWindowStart(bars []predictionscore.Bar, entry, exit *time.Time) int {
	at := func(t *time.Time) int {
		if t != nil {
			for i, b := range bars {
				if b.OpenAt.Equal(*t) {
					return i
				}
			}
		}
		return -1
	}
	end := len(bars)
	if i := at(exit); i >= 0 {
		end = min(end, i+6)
	}
	first := max(0, end-planMaxBars)
	if i := at(entry); i >= 0 && i-10 < first && end-max(0, i-10) <= planMaxBars {
		first = max(0, i-10)
	}
	return min(first, len(bars)-planMaxBars)
}

// planChartOf draws the bars the plan was replayed over with its zone box, its
// stop and target lines, the fill and exit marks and the outcome badge.
func planChartOf(sc tradeplanscore.Scored, card planCard) planChart {
	c := planChart{Width: planChartW, Height: planChartH, Left: planPadL, Right: planChartW - planPadR, Top: planPadT, Bottom: planChartH - planPadB}
	bars := sc.Bars
	if len(bars) > planMaxBars {
		first := planWindowStart(bars, sc.EntryBarOpen, sc.ExitBarOpen)
		bars = bars[first : first+planMaxBars]
	}
	zoneLow, zoneHigh, stop := parseF(sc.EntryLow), parseF(sc.EntryHigh), parseF(sc.Stop)
	levels := []float64{zoneLow, zoneHigh, stop}
	for _, t := range sc.Targets {
		levels = append(levels, parseF(t))
	}
	lo, hi := levels[0], levels[0]
	for _, v := range levels {
		lo, hi = math.Min(lo, v), math.Max(hi, v)
	}
	for _, b := range bars {
		lo, hi = math.Min(lo, parseF(b.Low)), math.Max(hi, parseF(b.High))
	}
	margin := (hi - lo) * 0.05
	if margin == 0 {
		margin = 1
	}
	lo, hi = lo-margin, hi+margin
	plotH := float64(c.Bottom - c.Top)
	plotW := float64(c.Right - c.Left)
	y := func(v float64) px { return c.Top + px((hi-v)/(hi-lo)*plotH) }
	slots := max(len(bars), planEmptySlots)
	slot := plotW / float64(slots)
	xc := func(i int) px { return c.Left + px((float64(i)+0.5)*slot) }
	c.HasBars = len(bars) > 0
	index := map[time.Time]int{}
	for i, b := range bars {
		index[b.OpenAt] = i
		o, cl, h, l := parseF(b.Open), parseF(b.Close), parseF(b.High), parseF(b.Low)
		if b.Open == "" {
			o = cl
		}
		top, bottom := y(math.Max(o, cl)), y(math.Min(o, cl))
		if bottom-top < 1 {
			bottom = top + 1
		}
		c.Candles = append(c.Candles, planCandle{
			X: xc(i) - px(slot*0.34), W: px(slot * 0.68), WickX: xc(i), WickTop: y(h), WickBottom: y(l), BodyY: top, BodyH: bottom - top,
			Down: cl < o, Tip: b.OpenAt.In(kst).Format("01-02 15:04") + " KST · 고 " + trimDecimal(b.High) + " 저 " + trimDecimal(b.Low) + " 종 " + trimDecimal(b.Close),
		})
	}
	c.ZoneX, c.ZoneW = c.Left, c.Right-c.Left
	c.ZoneY = y(zoneHigh)
	c.ZoneH = max(y(zoneLow)-c.ZoneY, 3)
	line := func(v float64, kind, label string) {
		yy := y(v)
		c.Lines = append(c.Lines, planLine{Y: yy, LabelY: yy - 3, X1: c.Left, X2: c.Right, Kind: kind, Label: label})
	}
	for i, l := range sc.LadderFills {
		kind := "ladder"
		if l.Filled {
			kind = "ladder filled"
		}
		line(parseF(l.Price), kind, card.Ladder[i].Weight+" "+card.Ladder[i].Price)
	}
	line(stop, "stop", "손절 "+card.Stop)
	for i, t := range sc.Targets {
		kind := "target"
		if i < sc.TargetsHit {
			kind = "target reached"
		}
		line(parseF(t), kind, "T"+strconv.Itoa(i+1)+" "+trimDecimal(t))
	}
	if sc.EntryBarOpen != nil && sc.EntryPrice != nil {
		if i, ok := index[*sc.EntryBarOpen]; ok {
			c.Marks = append(c.Marks, planMark{X: xc(i), Y: y(parseF(*sc.EntryPrice)), Kind: "entry", Label: "진입 " + trimDecimal(*sc.EntryPrice)})
		}
	}
	if sc.ExitBarOpen != nil && sc.ExitPrice != nil {
		if i, ok := index[*sc.ExitBarOpen]; ok {
			c.Marks = append(c.Marks, planMark{X: xc(i), Y: y(parseF(*sc.ExitPrice)), Kind: "exit", Label: "정리 " + trimDecimal(*sc.ExitPrice)})
		}
	}
	for i := 0; i <= 4; i++ {
		v := lo + (hi-lo)*float64(i)/4
		c.YTicks = append(c.YTicks, planTick{Pos: y(v), Text: trimDecimal(strconv.FormatFloat(v, 'f', 2, 64))})
	}
	if len(bars) > 0 {
		step := max(1, len(bars)/5)
		for i := 0; i < len(bars); i += step {
			c.XTicks = append(c.XTicks, planTick{Pos: xc(i), Text: bars[i].OpenAt.In(kst).Format("01-02 15h")})
		}
	}
	c.Badge = card.StateLabel
	if sc.R != nil {
		c.Badge += " " + *sc.R + "R"
	}
	return c
}
