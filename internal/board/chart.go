package board

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// ChartSource is the stored-bar and pivot read of the AT retro/v1 API.
type ChartSource interface {
	GetBars(context.Context, *autotrader.GetBarsParams) (autotrader.Result, error)
	PivotLevels(context.Context, *autotrader.PivotLevelsParams) (autotrader.Result, error)
}

// WithChart enables the symbol chart: stored 1h or 1d bars with the
// confirmed pivot lines (hk 8831).
func WithChart(src ChartSource) Option {
	return func(s *server) { s.chart = src }
}

const (
	chartWidth   = 960.0
	chartHeight  = 380.0
	chartPadL    = 78.0
	chartPadR    = 10.0
	chartPadT    = 14.0
	chartPadB    = 24.0
	chartMaxPage = 4
	chartMaxSlot = 1500
	labelGap     = 12.0
)

var chartTimeframes = []struct {
	TF, Label string
	Days      int
	Step      time.Duration
}{
	{"1h", "1h", 14, time.Hour},
	{"1d", "1d", 180, 24 * time.Hour},
}

// px prints a coordinate with one decimal.
type px float64

func (p px) String() string { return strconv.FormatFloat(float64(p), 'f', 1, 64) }

type chartCandle struct {
	X, W, WickX, WickTop, WickBottom, BodyY, BodyH px
	Down, Partial                                  bool
	Tip                                            string
}

type chartGap struct {
	X, W px
	Tip  string
}

type chartLine struct {
	Y, X1, X2, LabelY px
	Kind              string // high | low
	Provisional, Dim  bool
	Label             string
}

type chartTick struct {
	Pos  px
	Text string
}

type chartSwitch struct {
	Label, URL string
	Active     bool
}

type chartView struct {
	Market, Symbol, TF, Title string
	Switch                    []chartSwitch
	Err                       string
	Marks                     []chartMark
	Scores                    []chartScoreRow
	Candles                   []chartCandle
	Gaps                      []chartGap
	Lines                     []chartLine
	Channel                   struct {
		Rule, Title string
		Lines       []chartChannel
	}
	ChannelNote    string
	StatusHead     string
	StatusRows     []chartStatusRow
	YTicks, XTicks []chartTick
	Notes          []string
	ReadAt         string
	Plot           struct{ Left, Right, Top, Bottom, Height, Width px }
	Width, Height  px
}

func (v chartView) HasPlot() bool { return len(v.Candles) > 0 }

// pivotChartURL is the lazy chart fragment of a symbol page; empty when the
// chart is off or the symbol cannot be read.
func (s server) pivotChartURL(market, symbol string) string {
	if s.chart == nil || !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) {
		return ""
	}
	return chartLink(market, symbol, "1h")
}

func chartLink(market, symbol, tf string) string {
	q := url.Values{"market": {market}, "symbol": {symbol}, "tf": {tf}}
	return "/symbol/chart?" + q.Encode()
}

// retroMarket is the retro/v1 market of a board market.
func retroMarket(market string) string {
	switch market {
	case "upbit", "binance":
		return "crypto"
	}
	return market
}

func (s server) symbolChart(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	market, symbol, tf := query.Get("market"), query.Get("symbol"), query.Get("tf")
	if tf == "" {
		tf = "1h"
	}
	if s.chart == nil || !autotrader.ValidMarket(market) || !autotrader.ValidSymbol(symbol) || chartStep(tf) == 0 {
		http.NotFound(w, r)
		return
	}
	view := s.chartFor(r.Context(), market, symbol, tf, nowFunc())
	if r.Header.Get("HX-Request") == "true" {
		s.render(w, r, "chart-panel", view, http.StatusOK)
		return
	}
	s.render(w, r, "symbol-chart", view, http.StatusOK)
}

func chartStep(tf string) time.Duration {
	for _, t := range chartTimeframes {
		if t.TF == tf {
			return t.Step
		}
	}
	return 0
}

type chartBar struct {
	At              time.Time
	Open, High      float64
	Low, Close      float64
	OpenS, HighS    string
	LowS, CloseS    string
	Known, Partial  bool
	UnknownReason   string
	CoverageMissing bool
}

type chartUnknown struct{ Field, Reason string }

func (s server) chartFor(ctx context.Context, market, symbol, tf string, now time.Time) chartView {
	view := chartView{Market: market, Symbol: symbol, TF: tf, Title: symbol + " 차트"}
	for _, t := range chartTimeframes {
		view.Switch = append(view.Switch, chartSwitch{Label: t.Label, URL: chartLink(market, symbol, t.TF), Active: t.TF == tf})
	}
	days := 14
	for _, t := range chartTimeframes {
		if t.TF == tf {
			days = t.Days
		}
	}
	today := now.In(kst)
	to := time.Date(today.Year(), today.Month(), today.Day(), 0, 0, 0, 0, kst)
	from := to.AddDate(0, 0, -(days - 1))
	mk := retroMarket(market)

	bars, barUnknowns, err := readChartPages[autotrader.BarRow](func(cursor *string) (autotrader.Result, error) {
		m, limit := autotrader.GetBarsParamsMarket(mk), 500
		return s.chart.GetBars(ctx, &autotrader.GetBarsParams{
			Symbol: symbol, Market: &m, Tf: autotrader.GetBarsParamsTf(tf), Limit: &limit, Cursor: cursor,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
	})
	if err != nil {
		view.Err = "AT 저장 봉을 불러오지 못했습니다 · " + chartErrorText(err)
		return view
	}
	s.markCollectionRead("board", "research."+mk+"_candles_"+tf)
	pivots, pivotUnknowns, pivotErr := readChartPages[autotrader.PivotRow](func(cursor *string) (autotrader.Result, error) {
		m, limit, prov := autotrader.PivotLevelsParamsMarket(mk), 500, autotrader.PivotLevelsParamsIncludeProvisional("true")
		return s.chart.PivotLevels(ctx, &autotrader.PivotLevelsParams{
			Symbol: symbol, Market: &m, Tf: autotrader.PivotLevelsParamsTf(tf), Limit: &limit, Cursor: cursor, IncludeProvisional: &prov,
			From: openapi_types.Date{Time: from}, To: openapi_types.Date{Time: to},
		})
	})
	if pivotErr != nil {
		view.Notes = append(view.Notes, "피벗 선을 불러오지 못했습니다 · "+chartErrorText(pivotErr))
		pivots = nil
	}
	scored := s.scoredPredictions(ctx, &view, market, symbol, from, now)
	layoutChart(&view, toChartBars(bars), pivots, mk == "crypto", chartStep(tf), tf, scored, now)
	for _, u := range append(barUnknowns, pivotUnknowns...) {
		view.Notes = append(view.Notes, "미수집/불명 · "+u.Field+" · "+chartReason(u.Reason))
	}
	view.ReadAt = now.In(kst).Format("01-02 15:04") + " KST 조회"
	return view
}

func chartErrorText(err error) string {
	var call *autotrader.CallError
	if errors.As(err, &call) {
		return string(call.Code)
	}
	return "읽기 실패"
}

func chartReason(reason string) string {
	switch reason {
	case "missing_data":
		return "봉 누락"
	case "incomplete_evidence":
		return "미완성 봉이 있어 피벗 판단 불가"
	case "unavailable":
		return "조회 불가"
	case "not_read":
		return "읽지 않음"
	case "stale":
		return "오래됨"
	case "count_unavailable":
		return "개수 미확인"
	}
	return label(reason)
}

// readChartPages follows next_cursor for a few pages.
func readChartPages[T any](fetch func(cursor *string) (autotrader.Result, error)) ([]T, []chartUnknown, error) {
	var rows []T
	var unknowns []chartUnknown
	var cursor *string
	for page := 0; page < chartMaxPage; page++ {
		result, err := fetch(cursor)
		if err != nil {
			return nil, nil, err
		}
		body, err := json.Marshal(result)
		if err != nil {
			return nil, nil, err
		}
		var decoded struct {
			Data       []T            `json:"data"`
			NextCursor *string        `json:"next_cursor"`
			Unknowns   []chartUnknown `json:"unknowns"`
		}
		if err := json.Unmarshal(body, &decoded); err != nil {
			return nil, nil, err
		}
		rows = append(rows, decoded.Data...)
		for _, u := range decoded.Unknowns {
			if u.Field != "total" {
				unknowns = append(unknowns, u)
			}
		}
		if decoded.NextCursor == nil || *decoded.NextCursor == "" {
			return rows, unknowns, nil
		}
		cursor = decoded.NextCursor
	}
	return rows, append(unknowns, chartUnknown{Field: "data", Reason: "stale"}), nil
}

func parsePrice(p *string) (float64, bool) {
	if p == nil {
		return 0, false
	}
	n, err := strconv.ParseFloat(*p, 64)
	return n, err == nil
}

func toChartBars(rows []autotrader.BarRow) []chartBar {
	bars := make([]chartBar, 0, len(rows))
	for _, row := range rows {
		bar := chartBar{At: row.Time}
		var okO, okH, okL, okC bool
		bar.Open, okO = parsePrice(row.OpenPrice)
		bar.High, okH = parsePrice(row.HighPrice)
		bar.Low, okL = parsePrice(row.LowPrice)
		bar.Close, okC = parsePrice(row.ClosePrice)
		bar.Known = okO && okH && okL && okC && row.MissingReason == nil
		if row.MissingReason != nil {
			bar.UnknownReason = string(*row.MissingReason)
		}
		if bar.Known {
			bar.OpenS, bar.HighS, bar.LowS, bar.CloseS = *row.OpenPrice, *row.HighPrice, *row.LowPrice, *row.ClosePrice
		}
		// Fewer stored minutes than the bucket holds, with no proof that the
		// exchange simply had no trades: part of the bar is unknown.
		if row.CoverageReason != nil && *row.CoverageReason == autotrader.CollectionUnproven {
			bar.Partial = true
		}
		bars = append(bars, bar)
	}
	sort.SliceStable(bars, func(i, j int) bool { return bars[i].At.Before(bars[j].At) })
	return bars
}

// layoutChart places bars, gaps and pivot lines. Crypto trades around the
// clock, so a slot with no bar is a gap the data did not cover; for kr and us
// the bars sit in order and only an unknown bar is a gap.
func layoutChart(v *chartView, bars []chartBar, pivots []autotrader.PivotRow, continuous bool, step time.Duration, tf string, scored []predictionscore.Scored, now time.Time) {
	v.Width, v.Height = chartWidth, chartHeight
	v.Plot.Left, v.Plot.Right, v.Plot.Top, v.Plot.Bottom = chartPadL, chartWidth-chartPadR, chartPadT, chartHeight-chartPadB
	v.Plot.Height = chartHeight - chartPadT - chartPadB
	v.Plot.Width = chartWidth - chartPadL - chartPadR
	if len(bars) == 0 {
		v.Notes = append(v.Notes, "미수집/불명 · 이 구간의 저장 봉이 없습니다")
		return
	}
	slotOf := make(map[int64]int, len(bars))
	slots := make([]int, len(bars))
	n := len(bars)
	if continuous {
		first := bars[0].At
		n = int(bars[len(bars)-1].At.Sub(first)/step) + 1
		if n > chartMaxSlot || n < len(bars) {
			continuous, n = false, len(bars)
		}
	}
	for i, bar := range bars {
		slots[i] = i
		if continuous {
			slots[i] = int(bar.At.Sub(bars[0].At) / step)
		}
		slotOf[bar.At.Unix()] = slots[i]
	}
	lo, hi, haveRange := 0.0, 0.0, false
	for _, bar := range bars {
		if !bar.Known {
			continue
		}
		if !haveRange || bar.Low < lo {
			lo = bar.Low
		}
		if !haveRange || bar.High > hi {
			hi = bar.High
		}
		haveRange = true
	}
	if !haveRange {
		v.Notes = append(v.Notes, "미수집/불명 · 가격이 확인된 봉이 없습니다")
		return
	}
	if hi == lo {
		hi, lo = hi+1, lo-1
	}
	pad := (hi - lo) * 0.04
	hi, lo = hi+pad, lo-pad
	plotW, plotH := chartWidth-chartPadL-chartPadR, chartHeight-chartPadT-chartPadB
	slotW := plotW / float64(n)
	xOf := func(slot int) float64 { return chartPadL + float64(slot)*slotW }
	yOf := func(price float64) float64 { return chartPadT + (hi-price)/(hi-lo)*plotH }
	candleW := slotW * 0.7
	if candleW < 1 {
		candleW = 1
	}

	occupied := make(map[int]bool, len(bars))
	unknownBars, partialBars := 0, 0
	for i, bar := range bars {
		occupied[slots[i]] = true
		x := xOf(slots[i])
		if !bar.Known {
			unknownBars++
			v.Gaps = append(v.Gaps, chartGap{X: px(x), W: px(slotW), Tip: chartTime(bar.At, tf) + " · 미수집/불명" + reasonSuffix(bar.UnknownReason)})
			continue
		}
		top, bottom := yOf(max(bar.Open, bar.Close)), yOf(min(bar.Open, bar.Close))
		if bottom-top < 1 {
			bottom = top + 1
		}
		if bar.Partial {
			partialBars++
		}
		v.Candles = append(v.Candles, chartCandle{
			X: px(x + (slotW-candleW)/2), W: px(candleW), WickX: px(x + slotW/2),
			WickTop: px(yOf(bar.High)), WickBottom: px(yOf(bar.Low)), BodyY: px(top), BodyH: px(bottom - top),
			Down: bar.Close < bar.Open, Partial: bar.Partial,
			Tip: chartTime(bar.At, tf) + " · 시 " + bar.OpenS + " 고 " + bar.HighS + " 저 " + bar.LowS + " 종 " + bar.CloseS + partialSuffix(bar.Partial),
		})
	}
	missingSlots := 0
	if continuous {
		for slot := 0; slot < n; slot++ {
			if !occupied[slot] {
				missingSlots++
				at := bars[0].At.Add(time.Duration(slot) * step)
				v.Gaps = append(v.Gaps, chartGap{X: px(xOf(slot)), W: px(slotW), Tip: chartTime(at, tf) + " · 미수집/불명"})
			}
		}
	}
	if gaps := unknownBars + missingSlots; gaps > 0 {
		v.Notes = append(v.Notes, "미수집/불명 · "+strconv.Itoa(gaps)+"개 구간은 봉으로 그리지 않고 빗금으로 표시했습니다")
	}
	if partialBars > 0 {
		v.Notes = append(v.Notes, "미수집/불명 · "+strconv.Itoa(partialBars)+"개 봉은 분봉 수집 범위를 확인하지 못해 점선으로 표시했습니다")
	}

	currency := "KRW"
	if len(pivots) > 0 {
		currency = pivots[0].Currency
	}
	for _, p := range pivots {
		price, ok := parsePrice(p.Price)
		if !ok {
			continue
		}
		slot, found := slotOf[p.BarTime.Unix()]
		if !found {
			slot = 0 // the pivot bar lies before the window: the line starts at its left edge.
		}
		line := chartLine{
			Y: px(yOf(price)), X1: px(xOf(slot) + slotW/2), X2: px(chartWidth - chartPadR),
			Kind: string(p.Kind), Provisional: p.Provisional,
		}
		line.Dim = !p.Provisional && exceeded(bars, p.BarTime, string(p.Kind), price)
		line.Label = pivotLabel(p, displayNumber(*p.Price, currency, displayPrice), line.Dim)
		v.Lines = append(v.Lines, line)
	}
	spreadLabels(v.Lines)
	addLineStatus(v, lineInput{
		bars: bars, slots: slots, slotOf: slotOf, n: n, continuous: continuous, step: step, now: now, tf: tf,
		currency: currency, pivots: pivots, yOf: yOf, slotW: slotW,
	}, xOf)
	markPredictions(v, scored, slotOf, bars[0].At, n, continuous, step, currency, xOf, yOf, slotW)
	for i := 0; i <= 3; i++ {
		price := hi - (hi-lo)*float64(i)/3
		v.YTicks = append(v.YTicks, chartTick{Pos: px(yOf(price)), Text: displayNumber(strconv.FormatFloat(price, 'f', 8, 64), currency, displayPrice)})
	}
	for i := 0; i < 5; i++ {
		slot := (n - 1) * i / 4
		at := bars[0].At.Add(time.Duration(slot) * step)
		if !continuous {
			at = bars[min(slot, len(bars)-1)].At
		}
		v.XTicks = append(v.XTicks, chartTick{Pos: px(xOf(slot) + slotW/2), Text: chartTime(at, tf)})
	}
}

func chartTime(t time.Time, tf string) string {
	if tf == "1d" {
		return t.In(kst).Format("2006-01-02")
	}
	return t.In(kst).Format("01-02 15:04")
}

func reasonSuffix(reason string) string {
	if reason == "" {
		return ""
	}
	return " (" + chartReason(reason) + ")"
}

func partialSuffix(partial bool) string {
	if partial {
		return " · 분봉 수집 범위 미확인"
	}
	return ""
}

// exceeded reports whether a later bar closed beyond the pivot price.
func exceeded(bars []chartBar, pivotAt time.Time, kind string, price float64) bool {
	for _, bar := range bars {
		if !bar.Known || !bar.At.After(pivotAt) {
			continue
		}
		if (kind == "high" && bar.Close > price) || (kind == "low" && bar.Close < price) {
			return true
		}
	}
	return false
}

func pivotLabel(p autotrader.PivotRow, price string, dim bool) string {
	name := "고점"
	if p.Kind == autotrader.PivotRowKind("low") {
		name = "저점"
	}
	text := name + " " + price
	switch {
	case p.Provisional:
		return text + " · 미확정"
	case p.ConfirmedAt == nil:
		return text + " · 확정 시각 미확인"
	}
	text += " · 확정 " + p.ConfirmedAt.In(kst).Format("01-02 15:04") + " KST"
	if dim {
		text += " · 종가 이탈"
	}
	return text
}

// spreadLabels keeps the labels of lines at nearly the same price apart.
func spreadLabels(lines []chartLine) {
	order := make([]int, len(lines))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(a, b int) bool { return lines[order[a]].Y < lines[order[b]].Y })
	last := -1e9
	for _, i := range order {
		y := float64(lines[i].Y) - 3
		if y < last+labelGap {
			y = last + labelGap
		}
		lines[i].LabelY = px(y)
		last = y
	}
}

// markPredictions places each scored prediction at its target bar's slot. One
// whose target bar lies outside the plotted slots (a bar not yet open, or
// before the window) is left off the chart and counted in a note; it is still
// in the panel.
func markPredictions(v *chartView, scored []predictionscore.Scored, slotOf map[int64]int, first time.Time, n int, continuous bool, step time.Duration, currency string, xOf func(int) float64, yOf func(float64) float64, slotW float64) {
	outside := 0
	for _, p := range scored {
		target := p.TargetBarOpenAt
		slot, ok := slotOf[target.Unix()]
		if !ok && continuous {
			if d := target.Sub(first); d >= 0 && d%step == 0 && int(d/step) < n {
				slot, ok = int(d/step), true
			}
		}
		level, parsed := parsePrice(&p.Level)
		if !ok || !parsed {
			outside++
			continue
		}
		y, off := yOf(level), false
		if lo, hi := float64(v.Plot.Top)+12, float64(v.Plot.Bottom)-12; y < lo || y > hi {
			y, off = min(max(y, lo), hi), true
		}
		above := p.Kind == predictions.KindCloseAbove || p.Kind == predictions.KindTouchAbove
		glyphY := y + 12
		if above {
			glyphY = y - 2
		}
		x1, x2 := xOf(slot), xOf(slot)+slotW
		if x2-x1 < 12 { // a segment shorter than the triangle is hard to see
			mid := (x1 + x2) / 2
			x1, x2 = mid-6, mid+6
		}
		v.Marks = append(v.Marks, chartMark{
			X1: px(x1), X2: px(x2), Y: px(y),
			Points: markTriangle(xOf(slot)+slotW/2, y, above),
			Glyph:  resultGlyph(p.Result), GlyphX: px(xOf(slot) + slotW/2 + 8), GlyphY: px(glyphY),
			Result: p.Result, Blind: p.Mode == predictions.ModeBlind,
			Tip: chartTime(target, "1h") + " 대상 봉 · " + predictionTip(p, displayNumber(p.Level, currency, displayPrice), off),
		})
	}
	if outside > 0 {
		v.Notes = append(v.Notes, "예측 "+strconv.Itoa(outside)+"건은 대상 봉이 이 차트 구간 밖이라 표시하지 않았습니다(집계에는 포함)")
	}
}
