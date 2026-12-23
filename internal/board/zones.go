package board

import (
	"context"
	"github.com/mgh3326/factortrail/internal/observe"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

// The zone list (hk 8935): the open order blocks and FVGs of a bounded symbol
// universe, computed on request. Every zone is read out of the payload the
// symbol chart builds for the same symbol and timeframe, so the detector rules
// live in one place. Nothing is stored; one scan of a market and timeframe is
// shared for zoneCacheTTL.
const (
	zoneCacheTTL = time.Minute

	zoneDefaultDistance = 3.0
	zoneDefaultWidth    = 0.1
)

// zoneScanBudget bounds one group scan and zoneSymbolBudget one symbol, so a
// slow source turns into a reason row rather than a hung page.
var zoneScanBudget, zoneSymbolBudget = 60 * time.Second, 20 * time.Second

// zoneBinanceReads bounds the concurrent public kline requests.
const zoneBinanceReads = 4

var zoneBinanceSymbols = []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT", "BNBUSDT", "DOGEUSDT"}

type zoneGroup = scanGroup

// zoneGroups is the coverage of the list. KR and US daily bars and Upbit wait
// for hk 8939.
var zoneGroups = []zoneGroup{{"binance", "1h"}}

var zoneMarketNames = map[string]string{"binance": "바이낸스 현물"}

// zoneState is what the board keeps between zone list requests.
type zoneState struct {
	scans memo.Cache[zoneGroup, zoneScan]
	reads chan struct{}
}

func newZoneState() *zoneState {
	return &zoneState{
		scans: memo.Cache[zoneGroup, zoneScan]{TTL: zoneCacheTTL, Max: len(zoneGroups), Now: readClock},
		reads: make(chan struct{}, zoneBinanceReads),
	}
}

// zone is one open zone. OB or FVG is the chart payload's own box.
type zoneEdges struct{ top, bottom *big.Rat }

type zone struct {
	Market, Symbol, TF string
	OB                 *jOB
	FVG                *jFVG
	Bull               bool
	Formed             time.Time
	// State is the chart's state key and StateText its label.
	State, StateText string
	Top, Bottom      string
	Stop, T1         string
	zoneEdges
	RR rrListRow
	// WidthPct is (top − bottom) / middle and DistancePct the way from the last
	// closed close to the nearest box edge over that close, both in percent.
	// DistancePct is negative for a box below the close and zero inside it.
	// They are rounded for display; width and distance (unsigned) are exact.
	WidthPct, DistancePct float64
	width, distance       *big.Rat
	// Close is the newest readable close.
	Close   string
	CloseAt time.Time
}

type zoneFailure = scanFailure

// zoneScan is one group's unfiltered result.
type zoneScan struct {
	Zones    []zone
	Failures []zoneFailure
	// Symbols is how many were scanned; Note says why the group is empty.
	Symbols int
	Note    string
	ReadAt  time.Time
}

type zoneFilter struct {
	rrListFilter
	Market, Direction, Kind string
	// Distance and Width are the limits as the form shows them, maxDistance and
	// minWidth the same as the submitted decimals.
	Distance, Width       float64
	maxDistance, minWidth *big.Rat
}

// shortest is a float as the shortest decimal that names it, so a box edge comes
// back as the price the detector read (up to 15 significant digits).
func shortest(v float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(v, 'f', -1, 64))
	return r
}

func parseZoneFilter(q url.Values) (zoneFilter, bool) {
	rr, rrOK := listRRFilter(q)
	f := zoneFilter{rrListFilter: rr, Market: q.Get("market"), Direction: q.Get("direction"), Kind: q.Get("kind"),
		Distance: zoneDefaultDistance, Width: zoneDefaultWidth,
		maxDistance: shortest(zoneDefaultDistance), minWidth: shortest(zoneDefaultWidth)}
	for _, p := range []struct {
		name  string
		into  *float64
		exact *big.Rat
	}{{"distance", &f.Distance, f.maxDistance}, {"width", &f.Width, f.minWidth}} {
		raw := q.Get(p.name)
		if raw == "" {
			continue
		}
		n, err := strconv.ParseFloat(raw, 64)
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || len(raw) > 32 {
			return f, false
		}
		*p.into = n
		// A limit too small for a float is zero, without building its exponent.
		if n == 0 {
			p.exact.SetInt64(0)
		} else if _, ok := p.exact.SetString(raw); !ok {
			return f, false
		}
	}
	ok := rrOK && (f.Market == "" || zoneMarketNames[f.Market] != "") &&
		(f.Direction == "" || f.Direction == "bull" || f.Direction == "bear") &&
		(f.Kind == "" || f.Kind == "ob" || f.Kind == "fvg")
	return f, ok
}

// match keeps a zone exactly at a limit.
func (f zoneFilter) match(z zone) bool {
	switch {
	case f.Direction == "bull" && !z.Bull, f.Direction == "bear" && z.Bull:
		return false
	case f.Kind == "ob" && z.OB == nil, f.Kind == "fvg" && z.FVG == nil:
		return false
	}
	return z.distance.Cmp(f.maxDistance) <= 0 && z.width.Cmp(f.minWidth) >= 0
}

// scanZones reads one group, shared for zoneCacheTTL. The load does not follow
// the request's context: its waiters share the outcome.
func (s server) scanZones(ctx context.Context, group zoneGroup) (zoneScan, error) {
	defer observe.ATWait(ctx)()
	return s.zones.scans.Get(ctx, group, func(context.Context) (zoneScan, error) {
		ctx, cancel := context.WithTimeout(context.Background(), zoneScanBudget)
		defer cancel()
		return s.readZones(ctx, group), nil
	})
}

func (s server) readZones(ctx context.Context, group zoneGroup) zoneScan {
	now := nowFunc()
	scan := zoneScan{ReadAt: now}
	var symbols []string
	if s.binance == nil {
		scan.Note = "바이낸스 봉 읽기가 설정되지 않았습니다"
	} else {
		symbols = zoneBinanceSymbols
	}
	scan.Symbols = len(symbols)
	input := make([]scanSymbol, len(symbols))
	for i, symbol := range symbols {
		input[i] = scanSymbol{Symbol: symbol}
	}
	out := scanUniverse(ctx, group, input, s.zones.reads, func(ctx context.Context, symbol scanSymbol) ([]zone, string) {
		return s.symbolZones(ctx, group, symbol.Symbol, now)
	})
	scan.Zones, scan.Failures = out.Items, out.Failures
	return scan
}

// symbolZones builds the chart of one symbol and returns its open zones, and why
// its bars could not be read or some zones were left out.
func (s server) symbolZones(ctx context.Context, group zoneGroup, symbol string, now time.Time) ([]zone, string) {
	ctx, cancel := context.WithTimeout(ctx, zoneSymbolBudget)
	defer cancel()
	// Zones use the chart panels without overlays or indicator warm-up.
	view := s.chartForMode(ctx, group.Market, symbol, group.TF, now, true)
	if view.Data == nil {
		switch {
		case ctx.Err() != nil:
			return nil, "시간 초과로 읽지 못했습니다"
		case view.Err != "":
			return nil, view.Err
		case len(view.Notes) > 0:
			// buildChartData's own reason is first; the reader's follow.
			return nil, view.Notes[0]
		}
		return nil, "봉을 읽지 못했습니다"
	}
	last := newestClose(view.Data)
	if last == nil {
		return nil, "마감된 봉의 종가가 없습니다"
	}
	// A box is listed as open only when every hour that ended after it formed
	// has a readable bar. The others are counted in the symbol's reason row.
	var open []zone
	dropped := 0
	for _, z := range openZones(view.Data, zone{Market: group.Market, Symbol: symbol, TF: group.TF}, last) {
		from := int64(0)
		if z.OB != nil {
			from = z.OB.EngulfT + 1
		} else {
			from = z.FVG.ConfirmedT
		}
		if unproven(view.Data, from, now) {
			dropped++
			continue
		}
		open = append(open, z)
	}
	for i := range open {
		open[i].RR = zoneRiskReward(open[i], open, view.Data)
	}
	if dropped > 0 {
		return open, "형성 뒤 봉이 없는 시간이 있어 상태를 알 수 없는 구간 " + strconv.Itoa(dropped) + "개를 뺐습니다"
	}
	return open, ""
}

// unproven reports whether an hour from from on has ended without a bar the
// detectors can read. They pass over such an hour, so a stop or a close through
// inside it would not show. Crypto trades around the clock, so hours after the
// newest bar count too.
func unproven(d *chartData, from int64, now time.Time) bool {
	ended := func(t int64) bool { return t+d.StepSec <= now.Unix() }
	for i, bar := range d.Bars {
		if bar.T < from || !ended(bar.T) {
			continue
		}
		// A slot the chart could not place leaves a jump in the bar times.
		if !readable(bar) || i > 0 && bar.T != d.Bars[i-1].T+d.StepSec {
			return true
		}
	}
	return len(d.Bars) > 0 && ended(d.Bars[len(d.Bars)-1].T+d.StepSec)
}

// readable is whether the detectors take the bar: every price parses as theirs
// does.
func readable(bar jBar) bool {
	if bar.S != "ok" {
		return false
	}
	for _, text := range [...]string{bar.O, bar.H, bar.L, bar.C} {
		if _, ok := exactPrice(text); !ok {
			return false
		}
	}
	return true
}

// reference is the close a row is measured from.
type reference struct {
	close *big.Rat
	text  string
	at    time.Time
}

// newestClose is the close of the newest readable bar. The Binance chart holds
// closed bars only.
func newestClose(d *chartData) *reference {
	for i := len(d.Bars) - 1; i >= 0; i-- {
		bar := d.Bars[i]
		if bar.S != "ok" {
			continue
		}
		price, ok := exactPrice(bar.C)
		if !ok || price.Sign() <= 0 {
			continue
		}
		return &reference{price, bar.C, time.Unix(bar.T, 0)}
	}
	return nil
}

// openZones picks the live boxes of a chart payload: an order block that has
// not ended (stopped, invalidated or expired) and a gap no candle has closed
// through.
func openZones(d *chartData, base zone, from *reference) []zone {
	var out []zone
	place := func(z zone, edges zoneEdges, topY, bottomY float64) {
		top, bottom, hundred := shortest(topY), shortest(bottomY), big.NewRat(100, 1)
		z.zoneEdges = edges
		if edges.top == nil || edges.bottom == nil {
			z.zoneEdges = zoneEdges{top, bottom}
		}
		z.width = new(big.Rat)
		if sum := new(big.Rat).Add(top, bottom); sum.Sign() > 0 {
			z.width.Sub(top, bottom).Quo(z.width.Mul(z.width, big.NewRat(200, 1)), sum)
		}
		gap := new(big.Rat)
		switch {
		case from.close.Cmp(top) > 0:
			gap.Sub(top, from.close)
		case from.close.Cmp(bottom) < 0:
			gap.Sub(bottom, from.close)
		}
		gap.Quo(gap.Mul(gap, hundred), from.close)
		z.WidthPct, _ = z.width.Float64()
		z.DistancePct, _ = gap.Float64()
		z.distance = gap.Abs(gap)
		z.Close, z.CloseAt = displayNumber(from.text, d.Currency, displayPrice), from.at
		out = append(out, z)
	}
	for i, box := range d.OB {
		if box.EndT != 0 {
			continue
		}
		z := base
		z.OB, z.Bull, z.Formed = &box, box.Bull, time.Unix(box.FormedT, 0)
		z.State, z.StateText = box.State, obStateText[box.State]
		z.Top, z.Bottom, z.Stop, z.T1 = box.Top, box.Bottom, box.Stop, box.T1
		var edges zoneEdges
		if i < len(d.obEdges) {
			edges = d.obEdges[i]
		}
		place(z, edges, box.TopY, box.BottomY)
	}
	for i, gap := range d.FVG {
		text, open := fvgOpenText(gap.State, gap.Bull)
		if !open {
			continue
		}
		z := base
		z.FVG, z.Bull, z.Formed = &gap, gap.Bull, time.Unix(gap.ConfirmedT, 0)
		z.State, z.StateText = gap.State, text
		z.Top, z.Bottom, z.Stop, z.T1 = gap.Top, gap.Bottom, gap.Stop, gap.T1
		var edges zoneEdges
		if i < len(d.fvgEdges) {
			edges = d.fvgEdges[i]
		}
		place(z, edges, gap.TopY, gap.BottomY)
	}
	return out
}

// zoneRiskReward uses the approach edge of the setup and the first price
// obstacle in the trade direction, among open opposite boxes and confirmed swings.
func zoneRiskReward(z zone, open []zone, d *chartData) rrListRow {
	side, swingKind, direction := "short", "low", -1
	entry, far := z.bottom, z.top
	if z.Bull {
		side, swingKind, direction = "long", "high", 1
		entry, far = z.top, z.bottom
	}
	levels := rrLevels{Side: side, Entry: exactDecimal(entry)}
	if entry == nil || far == nil || z.top.Cmp(z.bottom) < 0 {
		return newRRListRow(z.Market, "", levels)
	}
	tick := obTick(d.Decimals)
	stop := new(big.Rat).Sub(far, tick)
	if !z.Bull {
		stop.Add(far, tick)
	}
	levels.Stop = exactDecimal(stop)
	var target *big.Rat
	consider := func(price *big.Rat) {
		if price != nil && price.Sign() > 0 && price.Cmp(entry) == direction &&
			(target == nil || target.Cmp(price) == direction) {
			target = price
		}
	}
	for _, other := range open {
		if z.Bull != other.Bull {
			if z.Bull {
				consider(other.bottom)
			} else {
				consider(other.top)
			}
		}
	}
	for _, pivot := range d.Pivots {
		if pivot.Kind == swingKind && !pivot.Provisional && !pivot.Dim && pivot.InWindow && pivot.T <= z.CloseAt.Unix() {
			if price, ok := exactPrice(pivot.P); ok {
				consider(price)
			}
		}
	}
	levels.Target = exactDecimal(target)
	basis := "진입 " + levels.Entry + " · 손절 " + levels.Stop
	if levels.Target != "" {
		basis += " · 목표 " + levels.Target
	}
	prices := riskreward.Prices{Entry: entry, Stop: stop}
	if target != nil {
		prices.Targets = []*big.Rat{target}
	}
	return newRRListRowPrices(z.Market, basis, levels, prices)
}

// fvgOpenText is the chart's label of an open gap state. The keys name the near
// and far edge of a bullish gap, so a bearish one swaps top and bottom.
func fvgOpenText(state string, bull bool) (string, bool) {
	top, bottom := "상단 접촉", "하단 접촉"
	if !bull {
		top, bottom = bottom, top
	}
	switch state {
	case fvgStateKeys[fvgUntouched]:
		return "미접촉", true
	case fvgStateKeys[fvgTouchedTop]:
		return top, true
	case fvgStateKeys[fvgTouchedMid]:
		return "중간 접촉", true
	case fvgStateKeys[fvgTouchedBottom]:
		return bottom, true
	}
	return "", false
}

type zoneRow struct {
	RR                                                                                        rrListRow
	RRURL                                                                                     string
	Symbol, Market, TF, Kind, Side, Box, Width, Stop, T1, Formed, State, Distance, Close, URL string
}

type zoneSourceRow struct {
	Name, TF, Window, ReadAt, Note string
	Symbols                        int
}

type zoneFailureRow struct{ Symbol, Market, TF, Reason, URL string }

type zonesPage struct {
	zoneFilter
	Budget   rrListBudget
	Sources  []zoneSourceRow
	Rows     []zoneRow
	Failures []zoneFailureRow
}

// Markets is the market choices of the filter form.
func (zonesPage) Markets() []link {
	var out []link
	for _, market := range []string{"binance"} {
		out = append(out, link{Name: zoneMarketNames[market], URL: market})
	}
	return out
}

func (s server) zonesPage(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	filter, ok := parseZoneFilter(query)
	if err != nil || !ok {
		http.NotFound(w, r)
		return
	}
	budget, ok := readListBudget(w, r)
	if !ok {
		return
	}
	var groups []zoneGroup
	for _, g := range zoneGroups {
		if filter.Market == "" || filter.Market == g.Market {
			groups = append(groups, g)
		}
	}
	scans := make([]zoneScan, len(groups))
	errs := make([]error, len(groups))
	var wg sync.WaitGroup
	for i, group := range groups {
		wg.Go(func() { scans[i], errs[i] = s.scanZones(r.Context(), group) })
	}
	wg.Wait()
	if r.Context().Err() != nil {
		return
	}
	page := newZonesPage(filter, groups, scans, errs)
	page.Budget = budget
	for i := range page.Rows {
		page.Rows[i].RR.size(budget)
	}
	s.render(w, r, "zones-page", page, http.StatusOK)
}

func newZonesPage(filter zoneFilter, groups []zoneGroup, scans []zoneScan, errs []error) zonesPage {
	page := zonesPage{zoneFilter: filter}
	var zones []zone
	for i, group := range groups {
		scan := scans[i]
		source := zoneSourceRow{Name: zoneMarketNames[group.Market], TF: group.TF, Symbols: scan.Symbols, Note: scan.Note}
		for _, t := range chartTimeframes {
			if t.TF == group.TF {
				source.Window = "최근 " + strconv.Itoa(t.Days) + "일"
			}
		}
		if errs[i] != nil {
			source.Note = "읽기 실패"
		} else {
			source.ReadAt = scan.ReadAt.In(kst).Format("01-02 15:04:05") + " KST"
		}
		page.Sources = append(page.Sources, source)
		for _, z := range scan.Zones {
			if filter.match(z) {
				zones = append(zones, z)
			}
		}
		for _, f := range scan.Failures {
			page.Failures = append(page.Failures, zoneFailureRow{f.Symbol, zoneMarketNames[f.Market], f.TF, f.Reason,
				chartLink(f.Market, f.Symbol, f.TF)})
		}
	}
	sort.SliceStable(zones, func(i, j int) bool {
		a, b := zones[i], zones[j]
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
	for _, z := range zones {
		page.Rows = append(page.Rows, newZoneRow(z))
	}
	page.Rows = selectRRRows(page.Rows, filter.rrListFilter, func(row *zoneRow) *rrListRow { return &row.RR })
	return page
}

func newZoneRow(z zone) zoneRow {
	row := zoneRow{
		RR:     z.RR,
		Symbol: z.Symbol, Market: zoneMarketNames[z.Market], TF: z.TF, Kind: "오더블록", Side: "하락(저항)",
		Box: z.Bottom + " – " + z.Top, Width: strconv.FormatFloat(z.WidthPct, 'f', 2, 64) + "%",
		Stop: z.Stop, T1: z.T1, Formed: z.Formed.In(kst).Format("2006-01-02 15:04") + " KST", State: z.StateText,
		Close: z.Close + " (" + chartTime(z.CloseAt, z.TF) + " 봉)", URL: chartLink(z.Market, z.Symbol, z.TF),
	}
	if z.RR.Market != "" {
		row.RRURL = rrChartLink(z.Market, z.Symbol, z.TF, z.RR.Levels, z.RR.prices)
	}
	if z.FVG != nil {
		row.Kind = "FVG"
	}
	if z.Bull {
		row.Side = "상승(지지)"
	}
	if row.T1 == "" {
		row.T1 = "—"
	}
	switch {
	case z.DistancePct == 0:
		row.Distance = "0.00% (박스 안)"
	case z.DistancePct > 0:
		row.Distance = "+" + strconv.FormatFloat(z.DistancePct, 'f', 2, 64) + "%"
	default:
		row.Distance = strconv.FormatFloat(z.DistancePct, 'f', 2, 64) + "%"
	}
	return row
}
