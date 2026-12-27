package board

import (
	"context"
	"github.com/mgh3326/factortrail/internal/observe"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

// The pattern list (hk 8986) is the open pattern-v1 candidates of a bounded
// universe, read out of the same chart payload a symbol chart draws. Nothing is
// stored; one scan of a market and timeframe is shared for patternCacheTTL.
const (
	patternCacheTTL = time.Minute
	patternReads    = 4
)

var patternScanBudget, patternSymbolBudget = 60 * time.Second, 20 * time.Second

type patternGroup = scanGroup

var patternGroups = []patternGroup{{"kr", "1d"}, {"us", "1d"}, {"binance", "1h"}, {"binance", "1d"}}

var patternMarketNames = map[string]string{"kr": "국내 주식", "us": "미국 주식", "binance": "바이낸스 현물"}

type patternState struct {
	scans memo.Cache[patternGroup, patternScan]
	reads chan struct{}
}

func newPatternState() *patternState {
	return &patternState{
		scans: memo.Cache[patternGroup, patternScan]{TTL: patternCacheTTL, Max: len(patternGroups), Now: readClock},
		reads: make(chan struct{}, patternReads),
	}
}

type patternCandidate struct {
	Market, Symbol, Name, TF string
	Pattern                  jPattern
	Formed                   time.Time
	Close                    string
	CloseAt                  time.Time
	DistancePct              float64
	distance                 *big.Rat
	RR                       rrListRow
}

type patternScan struct {
	Patterns []patternCandidate
	Failures []scanFailure
	Symbols  int
	Note     string
	ReadAt   time.Time
}

type patternFilter struct {
	rrListFilter
	Market, TF, Kind, State string
}

func parsePatternFilter(q url.Values) (patternFilter, bool) {
	rr, rrOK := listRRFilter(q)
	f := patternFilter{rrListFilter: rr}
	for key := range q {
		if key != "market" && key != "tf" && key != "kind" && key != "state" && key != "state_group" && key != "rr_min" && key != "rr_sort" {
			return f, false
		}
	}
	f.Market, f.TF, f.Kind, f.State = q.Get("market"), q.Get("tf"), q.Get("kind"), q.Get("state")
	if f.State == "" {
		f.State = q.Get("state_group")
	}
	ok := rrOK && (f.Market == "" || patternMarketNames[f.Market] != "") &&
		(f.TF == "" || f.TF == "1h" || f.TF == "1d") &&
		(f.Kind == "" || patKindText[f.Kind] != "") &&
		(f.State == "" || f.State == "active" || f.State == "ended" || f.State == "rejected")
	return f, ok
}

func (f patternFilter) match(p patternCandidate) bool {
	group := patternStateGroup(p)
	if f.State != "" {
		return group == f.State && (f.Kind == "" || p.Pattern.Kind == f.Kind)
	}
	return group != "rejected" && (f.Kind == "" || p.Pattern.Kind == f.Kind)
}

// patternStateGroup is the list filter's grouping, not a detector state:
// active candidates still wait for a breakout or retest evidence, ended
// candidates have a terminal answer, and rejected shapes stay hidden unless
// the operator asks for them.
func patternStateGroup(p patternCandidate) string {
	if p.Pattern.Rejected != "" || p.Pattern.State == chartseries.PatRejectedV || p.Pattern.State == chartseries.PatRejectedHandle {
		return "rejected"
	}
	switch p.Pattern.State {
	case chartseries.PatBrokenUp, chartseries.PatBrokenDown,
		chartseries.PatForming, chartseries.PatTouched, chartseries.PatWaitingBreakout, chartseries.PatBreakTouch, chartseries.PatBreakClose:
		return "active"
	}
	if p.Pattern.Retest == "pending" {
		return "active"
	}
	return "ended"
}

// scanPatterns reads one group, shared for patternCacheTTL. As with the zone
// scan, waiters share the load rather than tying it to one request context.
func (s server) scanPatterns(ctx context.Context, group patternGroup) (patternScan, error) {
	defer observe.ATWait(ctx)()
	return s.patterns.scans.Get(ctx, group, func(context.Context) (patternScan, error) {
		ctx, cancel := context.WithTimeout(context.Background(), patternScanBudget)
		defer cancel()
		return s.readPatterns(ctx, group)
	})
}

// groupUniverse selects the symbols one scan of group reads and, for kr and
// us, hands chart their stored daily bars from one read. note says why there is
// no universe; failures names every symbol when the daily read failed.
func (s server) groupUniverse(ctx context.Context, group patternGroup, chart *server, now time.Time) (symbols []scanSymbol, note string, failures []scanFailure, err error) {
	switch group.Market {
	case "binance":
		if s.binance == nil {
			note = "바이낸스 봉 읽기가 설정되지 않았습니다"
		} else {
			symbols = make([]scanSymbol, len(zoneBinanceSymbols))
			for i, symbol := range zoneBinanceSymbols {
				symbols[i] = scanSymbol{Symbol: symbol}
			}
		}
	case "kr", "us":
		if s.patternUniverse == nil {
			note = "저장 봉 종목 읽기가 설정되지 않았습니다"
			break
		}
		rows, err := s.patternUniverse.ReadPatternUniverse(ctx, group.Market)
		if err != nil {
			return nil, "종목 목록을 읽지 못했습니다", nil, err
		}
		symbols = selectPatternUniverse(rows, group.Market)
		chart.chart, chart.reads = patternDailyBars(nil), nil
		if len(symbols) == 0 {
			break
		}
		if reader, ok := s.patternUniverse.(PatternDailyReader); ok {
			var keys []string
			for _, symbol := range symbols {
				keys = append(keys, symbol.Symbol)
			}
			from, until := chartMarketWindow(now, group.Market, group.TF)
			q := chartseries.Request{Market: group.Market, TF: group.TF, From: from, Until: until, AsOf: now}
			q.From, q.Until = chartDetectionWindow(q)
			bars, err := reader.ReadPatternDaily(ctx, q, keys)
			if err != nil {
				note = "저장 일봉을 읽지 못했습니다"
				for _, symbol := range symbols {
					failures = append(failures, scanFailure{group.Market, symbol.Symbol, group.TF, note})
				}
				return symbols, note, failures, err
			}
			chart.chart = patternDailyBars(bars)
		}
	}
	return symbols, note, nil, nil
}

func (s server) readPatterns(ctx context.Context, group patternGroup) (patternScan, error) {
	now := nowFunc()
	scan := patternScan{ReadAt: now}
	chart := s
	chart.predictions, chart.lines, chart.positions, chart.collectionUsage, chart.fakeouts = nil, nil, nil, nil, nil
	symbols, note, failures, err := s.groupUniverse(ctx, group, &chart, now)
	scan.Note = note
	if err != nil {
		scan.Symbols, scan.Failures = len(failures), failures
		return scan, err
	}
	scan.Symbols = len(symbols)
	out := scanUniverse(ctx, group, symbols, s.patterns.reads, func(ctx context.Context, symbol scanSymbol) ([]patternCandidate, string) {
		return chart.symbolPatterns(ctx, group, symbol, now)
	})
	scan.Patterns, scan.Failures = out.Items, out.Failures
	return scan, ctx.Err()
}

// symbolPatterns builds the chart of one symbol and returns its open patterns,
// and why its bars could not be read or some candidates were left out.
func (s server) symbolPatterns(ctx context.Context, group patternGroup, symbol scanSymbol, now time.Time) ([]patternCandidate, string) {
	ctx, cancel := context.WithTimeout(ctx, patternSymbolBudget)
	defer cancel()
	view := s.chartFor(ctx, group.Market, symbol.Symbol, group.TF, now)
	if view.Data == nil {
		return nil, unreadChartReason(ctx, view)
	}
	last := newestPatternClose(view.Data, now)
	if last == nil {
		return nil, "마감된 봉의 종가가 없습니다"
	}
	base := patternCandidate{Market: group.Market, Symbol: symbol.Symbol, Name: symbol.Name, TF: group.TF}
	open, dropped := openPatterns(view.Data, base, last, now)
	if dropped > 0 {
		return open, "판정에 필요한 봉이 없어 상태를 알 수 없는 패턴 " + strconv.Itoa(dropped) + "개를 뺐습니다"
	}
	return open, ""
}

// unreadChartReason says why a scanned symbol has no chart data.
func unreadChartReason(ctx context.Context, view chartView) string {
	switch {
	case ctx.Err() != nil:
		return "시간 초과로 읽지 못했습니다"
	case view.Err != "":
		return view.Err
	case len(view.Notes) > 0:
		return view.Notes[0]
	}
	return "봉을 읽지 못했습니다"
}

// newestPatternClose uses only closed, readable slots in the chart payload.
func newestPatternClose(d *chartData, now time.Time) *reference {
	for i := len(d.Bars) - 1; i >= 0; i-- {
		bar := d.Bars[i]
		if bar.end.IsZero() || bar.end.After(now) || !readable(bar) {
			continue
		}
		price, _ := exactPrice(bar.C)
		if price.Sign() > 0 {
			return &reference{price, bar.C, time.Unix(bar.T, 0)}
		}
	}
	return nil
}

// patternUnproven checks the slots used to judge the candidate. Doubles can be
// invalidated by a close after the first extreme. Cups use post-formation bars.
// The trading calendar determines whether a daily close is overdue.
func patternUnproven(d *chartData, p jPattern, now time.Time) bool {
	step := time.Duration(d.StepSec) * time.Second
	formedAt := time.Unix(p.FormedT, 0)
	firstExtreme := int64(0)
	if p.Kind == chartseries.PatternDoubleTop || p.Kind == chartseries.PatternDoubleBottom ||
		p.diamond != nil || p.headAndShoulders != nil || p.lines != nil || p.continuation != nil {
		firstExtreme = p.FirstT
	}
	var latestEnd time.Time
	for i := range d.Bars {
		bar := &d.Bars[i]
		end := bar.end
		if end.IsZero() {
			end = time.Unix(bar.T, 0).Add(step)
		}
		if end.After(now) {
			continue
		}
		if end.After(latestEnd) {
			latestEnd = end
		}
		if !end.After(formedAt) && (firstExtreme == 0 || bar.T <= firstExtreme) {
			continue
		}
		if !readable(*bar) || !bar.follows {
			return true
		}
	}
	if latestEnd.IsZero() {
		return false
	}
	if d.Market == "binance" {
		return !latestEnd.Add(step).After(now)
	}
	if d.TF == "1d" && (d.Market == "kr" || d.Market == "us") {
		next := chartseries.DailyEndAfter(d.Market, latestEnd)
		return !next.IsZero() && !next.After(now)
	}
	return false
}

// openPatterns picks every payload pattern, except those whose post-formation
// evidence is incomplete. Distance is exact: neckline or boundary minus close, over close,
// in percent, with the sign dropped only for sorting.
func openPatterns(d *chartData, base patternCandidate, last *reference, now time.Time) ([]patternCandidate, int) {
	var out []patternCandidate
	dropped := 0
	for _, p := range d.Patterns {
		level := p.neckline
		if p.diamond != nil && level == nil {
			level = nearestDiamondBoundary(p, last)
			p.Neck = displayNumber(ratString(level), d.Currency, displayPrice)
		}
		if p.headAndShoulders != nil && p.BreakT == 0 {
			level = p.headAndShoulders.Neckline.PriceAt(last.at)
			p.Neck = displayNumber(ratString(level), d.Currency, displayPrice)
		}
		if p.lines != nil && level == nil {
			level = nearestLineBoundary(p, last)
			p.Neck = displayNumber(ratString(level), d.Currency, displayPrice)
		}
		if level == nil || (p.diamond == nil && p.headAndShoulders == nil && p.lines == nil && level.Sign() <= 0) {
			continue
		}
		if patternUnproven(d, p, now) {
			dropped++
			continue
		}
		row := base
		row.Pattern, row.Formed = p, time.Unix(p.FormedT, 0)
		gap := new(big.Rat).Sub(level, last.close)
		gap.Quo(gap.Mul(gap, big.NewRat(100, 1)), last.close)
		row.distance = new(big.Rat).Abs(gap)
		row.DistancePct, _ = gap.Float64()
		row.Close, row.CloseAt = displayNumber(last.text, d.Currency, displayPrice), last.at
		row.RR = patternRiskReward(row.Market, p, last, level)
		out = append(out, row)
	}
	return out, dropped
}

func patternRiskReward(market string, p jPattern, last *reference, breakout *big.Rat) rrListRow {
	levels := p.listLevels
	var prices riskreward.Prices
	var target *big.Rat
	basis := "마지막 마감 종가 기준"
	levels.Entry = last.text
	if !p.listBroken {
		basis = "돌파 수준 기준"
		prices.Entry = breakout
		levels.Entry = exactDecimal(breakout)
	}
	if d := p.diamond; d != nil {
		if !p.listBroken {
			upper := d.UpperRight.PriceAt(last.at)
			if breakout.Cmp(upper) == 0 {
				levels.Side = "long"
			} else {
				levels.Side = "short"
			}
		}
		if levels.Side == "long" {
			prices.Stop, target = d.LongApexStop, d.LongTarget
		} else {
			prices.Stop, target = d.ShortApexStop, d.ShortTarget
		}
		if !p.listBroken {
			target = projectedPatternTarget(breakout, d.Height, levels.Side)
		}
	}
	if h := p.headAndShoulders; h != nil {
		prices.Stop, target = h.ShoulderStop, h.Target
		if !p.listBroken {
			target = projectedPatternTarget(breakout, h.Height, levels.Side)
		}
	}
	if l := p.lines; l != nil {
		stop := l.LineStop
		target = l.Target
		if !p.listBroken {
			upper, lower := l.Upper.PriceAt(last.at), l.Lower.PriceAt(last.at)
			levels.Side, stop = "short", upper
			if breakout.Cmp(upper) == 0 {
				levels.Side, stop = "long", lower
			}
			target = projectedPatternTarget(breakout, l.Height, levels.Side)
		} else if l.PivotStop != nil && stop != nil {
			// Use the first stop reached in the adverse direction, as the pattern detector does.
			if levels.Side == "long" && l.PivotStop.Cmp(stop) > 0 ||
				levels.Side == "short" && l.PivotStop.Cmp(stop) < 0 {
				stop = l.PivotStop
			}
		}
		prices.Stop = stop
	}
	if c := p.continuation; c != nil {
		levels.Side = "long"
		opposite := c.Lower
		if !c.Up {
			levels.Side, opposite = "short", c.Upper
		}
		prices.Stop, target = c.BoundaryStop, c.Target
		if !p.listBroken {
			prices.Stop = nil
			if !p.secondAt.IsZero() {
				prices.Stop = opposite.PriceAt(p.secondAt)
			}
			target = projectedPatternTarget(breakout, c.PoleLength, levels.Side)
		}
	}
	if prices.Stop != nil {
		levels.Stop = exactDecimal(prices.Stop)
	}
	if target != nil {
		levels.Target = exactDecimal(target)
		prices.Targets = []*big.Rat{target}
	}
	return newRRListRowPrices(market, basis+" · "+levels.Entry, levels, prices)
}

func projectedPatternTarget(entry, height *big.Rat, side string) *big.Rat {
	if side == "short" {
		return new(big.Rat).Sub(entry, height)
	}
	return new(big.Rat).Add(entry, height)
}

// Pending diamonds are sorted by the nearer boundary at the last close.
func nearestDiamondBoundary(p jPattern, last *reference) *big.Rat {
	upper := p.diamond.UpperRight.PriceAt(last.at)
	lower := p.diamond.LowerRight.PriceAt(last.at)
	return nearerBoundary(upper, lower, last.close)
}

// Pending triangles, wedges and rectangles use the nearer boundary too.
func nearestLineBoundary(p jPattern, last *reference) *big.Rat {
	upper := p.lines.Upper.PriceAt(last.at)
	lower := p.lines.Lower.PriceAt(last.at)
	return nearerBoundary(upper, lower, last.close)
}

func nearerBoundary(upper, lower, close *big.Rat) *big.Rat {
	upperGap := new(big.Rat).Sub(upper, close)
	lowerGap := new(big.Rat).Sub(lower, close)
	if upperGap.Abs(upperGap).Cmp(lowerGap.Abs(lowerGap)) < 0 {
		return upper
	}
	return lower
}

type patternListRow struct {
	RR                                                                                       rrListRow
	RRURL                                                                                    string
	Symbol, Name, Market, TF, Kind, Formed, State, Neck, Distance, Levels, Flags, Close, URL string
}

type patternSourceRow struct {
	Name, TF, Window, ReadAt, Note string
	Symbols                        int
}

type patternFailureRow struct{ Symbol, Market, TF, Reason, URL string }

type patternsPage struct {
	patternFilter
	Budget   rrListBudget
	Sources  []patternSourceRow
	Rows     []patternListRow
	Failures []patternFailureRow
}

func (patternsPage) Markets() []link {
	var out []link
	for _, market := range []string{"kr", "us", "binance"} {
		out = append(out, link{Name: patternMarketNames[market], URL: market})
	}
	return out
}

func (patternsPage) Kinds() []link {
	return []link{
		{Name: patKindText[chartseries.PatternDoubleTop], URL: chartseries.PatternDoubleTop},
		{Name: patKindText[chartseries.PatternDoubleBottom], URL: chartseries.PatternDoubleBottom},
		{Name: patKindText[chartseries.PatternCup], URL: chartseries.PatternCup},
		{Name: patKindText[chartseries.PatternDiamondTop], URL: chartseries.PatternDiamondTop},
		{Name: patKindText[chartseries.PatternDiamondBottom], URL: chartseries.PatternDiamondBottom},
		{Name: patKindText[chartseries.PatternHeadAndShoulders], URL: chartseries.PatternHeadAndShoulders},
		{Name: patKindText[chartseries.PatternInverseHeadAndShoulders], URL: chartseries.PatternInverseHeadAndShoulders},
		{Name: patKindText[chartseries.PatternAscendingTriangle], URL: chartseries.PatternAscendingTriangle},
		{Name: patKindText[chartseries.PatternDescendingTriangle], URL: chartseries.PatternDescendingTriangle},
		{Name: patKindText[chartseries.PatternSymmetricalTriangle], URL: chartseries.PatternSymmetricalTriangle},
		{Name: patKindText[chartseries.PatternRisingWedge], URL: chartseries.PatternRisingWedge},
		{Name: patKindText[chartseries.PatternFallingWedge], URL: chartseries.PatternFallingWedge},
		{Name: patKindText[chartseries.PatternRectangle], URL: chartseries.PatternRectangle},
		{Name: patKindText[chartseries.PatternFlag], URL: chartseries.PatternFlag},
		{Name: patKindText[chartseries.PatternPennant], URL: chartseries.PatternPennant},
	}
}

func (s server) patternsPage(w http.ResponseWriter, r *http.Request) {
	if s.patternStore != nil {
		s.patternScreenerPage(w, r)
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	filter, ok := parsePatternFilter(query)
	if err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	budget, ok := readListBudget(w, r)
	if !ok {
		return
	}
	var groups []patternGroup
	for _, g := range patternGroups {
		if (filter.Market == "" || filter.Market == g.Market) && (filter.TF == "" || filter.TF == g.TF) {
			groups = append(groups, g)
		}
	}
	scans := make([]patternScan, len(groups))
	errs := make([]error, len(groups))
	var wg sync.WaitGroup
	for i, group := range groups {
		wg.Go(func() { scans[i], errs[i] = s.scanPatterns(r.Context(), group) })
	}
	wg.Wait()
	if r.Context().Err() != nil {
		return
	}
	page := newPatternsPage(filter, groups, scans, errs)
	page.Budget = budget
	for i := range page.Rows {
		page.Rows[i].RR.size(budget)
	}
	s.render(w, r, "patterns-page", page, http.StatusOK)
}

func newPatternsPage(filter patternFilter, groups []patternGroup, scans []patternScan, errs []error) patternsPage {
	page := patternsPage{patternFilter: filter}
	var patterns []patternCandidate
	for i, group := range groups {
		scan := scans[i]
		source := patternSourceRow{Name: patternMarketNames[group.Market], TF: group.TF, Symbols: scan.Symbols, Note: scan.Note}
		for _, t := range chartTimeframes {
			if t.TF == group.TF {
				source.Window = "최근 " + strconv.Itoa(t.Days) + "일"
			}
		}
		if errs[i] != nil {
			if source.Note == "" {
				source.Note = "읽기 실패"
			}
		} else {
			source.ReadAt = scan.ReadAt.In(kst).Format("01-02 15:04:05") + " KST"
		}
		page.Sources = append(page.Sources, source)
		for _, p := range scan.Patterns {
			if filter.match(p) {
				patterns = append(patterns, p)
			}
		}
		for _, f := range scan.Failures {
			page.Failures = append(page.Failures, patternFailureRow{f.Symbol, patternMarketNames[f.Market], f.TF, f.Reason,
				chartLink(f.Market, f.Symbol, f.TF)})
		}
	}
	sort.SliceStable(patterns, func(i, j int) bool {
		a, b := patterns[i], patterns[j]
		activeA, activeB := patternStateGroup(a) == "active", patternStateGroup(b) == "active"
		if activeA != activeB {
			return activeA
		}
		if order := a.distance.Cmp(b.distance); order != 0 {
			return order < 0
		}
		if a.Market != b.Market {
			return a.Market < b.Market
		}
		if a.Symbol != b.Symbol {
			return a.Symbol < b.Symbol
		}
		if a.TF != b.TF {
			return a.TF < b.TF
		}
		return a.Formed.After(b.Formed)
	})
	for _, p := range patterns {
		page.Rows = append(page.Rows, newPatternRow(p))
	}
	page.Rows = selectRRRows(page.Rows, filter.rrListFilter, func(row *patternListRow) *rrListRow { return &row.RR })
	return page
}

func newPatternRow(p patternCandidate) patternListRow {
	row := patternListRow{
		RR:     p.RR,
		Symbol: p.Symbol, Name: p.Name, Market: patternMarketNames[p.Market], TF: p.TF,
		Kind: patKindText[p.Pattern.Kind], Formed: chartTime(p.Formed, p.TF) + " KST", State: patternStateText(p.Pattern.Kind, p.Pattern.State),
		Neck: p.Pattern.Neck, Distance: strconv.FormatFloat(p.DistancePct, 'f', 2, 64) + "%",
		Close: p.Close + " (" + chartTime(p.CloseAt, p.TF) + " 봉)", URL: chartLink(p.Market, p.Symbol, p.TF),
	}
	if p.RR.Market != "" {
		row.RRURL = rrChartLink(p.Market, p.Symbol, p.TF, p.RR.Levels, p.RR.prices)
	}
	if p.DistancePct > 0 {
		row.Distance = "+" + row.Distance
	}
	if p.Pattern.diamond != nil || p.Pattern.headAndShoulders != nil || p.Pattern.lines != nil || p.Pattern.continuation != nil {
		row.Levels, row.Flags = p.Pattern.reversalLevels, p.Pattern.reversalFlags
		if row.Flags == "" {
			row.Flags = "—"
		}
		return row
	}
	var levels []string
	if p.Pattern.Stop != "" {
		levels = append(levels, "손절 "+p.Pattern.Stop)
	}
	if p.Pattern.Min != "" {
		levels = append(levels, "1차 "+p.Pattern.Min)
	}
	if p.Pattern.Max != "" {
		levels = append(levels, "2차 "+p.Pattern.Max)
	}
	row.Levels = "—"
	if len(levels) > 0 {
		row.Levels = joinComma(levels)
	}
	var flags []string
	if p.Pattern.Retest != "" {
		flags = append(flags, "리테스트 "+patRetestText[p.Pattern.Retest])
	}
	if p.Pattern.VolSeq {
		flags = append(flags, "거래량 순서 충족")
	}
	if p.Pattern.VolUnknown {
		flags = append(flags, "거래량 미확인")
	}
	row.Flags = "—"
	if len(flags) > 0 {
		row.Flags = joinComma(flags)
	}
	return row
}

func joinComma(parts []string) string {
	out := parts[0]
	for _, part := range parts[1:] {
		out += ", " + part
	}
	return out
}
