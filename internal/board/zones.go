package board

import (
	"context"
	"log/slog"
	"math"
	"math/big"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/memo"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

// The zone list (hk 8935): the open order blocks and FVGs of a bounded symbol
// universe, computed on request. Every zone is read out of the payload the
// symbol chart builds for the same symbol and timeframe, so the detector rules
// live in one place. Nothing is stored; one scan of a market and timeframe is
// shared for zoneCacheTTL.
const (
	zoneCacheTTL = time.Minute
	// zoneUpbitSince is how recent a stored Upbit minute must be for its market
	// to be listed, and zoneUpbitMax caps those markets.
	zoneUpbitSince = 24 * time.Hour
	zoneUpbitMax   = 100

	zoneDefaultDistance = 3.0
	zoneDefaultWidth    = 0.1
)

// zoneScanBudget bounds one group scan and zoneSymbolBudget one symbol, so a
// slow source turns into a reason row rather than a hung page.
var zoneScanBudget, zoneSymbolBudget = 60 * time.Second, 20 * time.Second

// zoneStoredReads bounds the concurrent bar reads of the fillwire and stored
// markets: it stays under the board's PostgreSQL pool, which live pages share.
// zoneBinanceReads bounds the public kline requests.
const zoneStoredReads, zoneBinanceReads = 3, 4

var zoneBinanceSymbols = []string{"BTCUSDT", "ETHUSDT", "SOLUSDT", "XRPUSDT", "BNBUSDT", "DOGEUSDT"}

type zoneGroup struct{ Market, TF string }

// zoneGroups is the coverage of the list, in display order.
var zoneGroups = []zoneGroup{
	{"binance", "1h"}, {"binance", "1d"}, {"upbit", "1h"}, {"kr", "1d"}, {"us", "1d"},
}

var zoneMarketNames = map[string]string{
	"binance": "바이낸스 현물", "upbit": "업비트 KRW", "kr": "국내", "us": "미국",
}

// ZoneStore is the board's stored bars. Outside Binance the zone list reads
// nothing else: the chart's reader asks the chart API first, which fills missing
// bars from the exchange, and a scan of many symbols must not start that.
type ZoneStore interface {
	chartseries.Source
	// UpbitMinuteMarkets is the Upbit KRW markets with a stored minute bar at or
	// after since, sorted, at most limit of them.
	UpbitMinuteMarkets(ctx context.Context, since time.Time, limit int) ([]string, error)
}

// WithZoneStore gives the zone list its Upbit, KR and US bars.
func WithZoneStore(store ZoneStore) Option {
	return func(s *server) { s.zoneStore = store }
}

// zoneState is what the board keeps between zone list requests.
type zoneState struct {
	scans           memo.Cache[zoneGroup, zoneScan]
	stored, binance chan struct{}
}

func newZoneState() *zoneState {
	return &zoneState{
		scans:  memo.Cache[zoneGroup, zoneScan]{TTL: zoneCacheTTL, Max: len(zoneGroups), Now: readClock},
		stored: make(chan struct{}, zoneStoredReads), binance: make(chan struct{}, zoneBinanceReads),
	}
}

type zoneSymbol struct{ Symbol, Name string }

// zone is one open zone. OB or FVG is the chart payload's own box.
type zone struct {
	Market, Symbol, Name, TF string
	OB                       *jOB
	FVG                      *jFVG
	Bull                     bool
	Formed                   time.Time
	// State is the chart's state key and StateText its label.
	State, StateText string
	Top, Bottom      string
	Stop, T1         string
	// WidthPct is (top − bottom) / middle and DistancePct the way from the last
	// closed close to the nearest box edge over that close, both in percent.
	// DistancePct is negative for a box below the close and zero inside it.
	// They are rounded for display; width and distance (unsigned) are exact.
	WidthPct, DistancePct float64
	width, distance       *big.Rat
	// Close is the last close the box's own rule has seen, and Warn says when
	// that read lacked coverage evidence.
	Close   string
	CloseAt time.Time
	Warn    string
}

type zoneFailure struct{ Market, Symbol, Name, TF, Reason string }

// zoneScan is one group's unfiltered result.
type zoneScan struct {
	Zones    []zone
	Failures []zoneFailure
	// Symbols is how many were scanned; Note says why the group is empty or cut.
	Symbols int
	Note    string
	ReadAt  time.Time
}

type zoneFilter struct {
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
	f := zoneFilter{Market: q.Get("market"), Direction: q.Get("direction"), Kind: q.Get("kind"),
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
	ok := (f.Market == "" || zoneMarketNames[f.Market] != "") &&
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
	return s.zones.scans.Get(ctx, group, func(context.Context) (zoneScan, error) {
		ctx, cancel := context.WithTimeout(context.Background(), zoneScanBudget)
		defer cancel()
		return s.readZones(ctx, group), nil
	})
}

func (s server) readZones(ctx context.Context, group zoneGroup) zoneScan {
	now := nowFunc()
	scan := zoneScan{ReadAt: now}
	symbols, note := s.zoneUniverse(ctx, group.Market, now)
	scan.Symbols, scan.Note = len(symbols), note

	slots := s.zones.stored
	if group.Market == "binance" {
		slots = s.zones.binance
	}
	zones := make([][]zone, len(symbols))
	reasons := make([]string, len(symbols))
	var wg sync.WaitGroup
	for i, symbol := range symbols {
		wg.Go(func() {
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				reasons[i] = "시간 초과로 읽지 못했습니다"
				return
			}
			// Outside net/http's recovery: one symbol's bad data must not end
			// the board process.
			defer func() {
				if v := recover(); v != nil {
					slog.Error("zone scan failed", "market", group.Market, "symbol", symbol.Symbol, "tf", group.TF, "panic", v)
					zones[i], reasons[i] = nil, "계산하지 못했습니다"
				}
			}()
			zones[i], reasons[i] = s.symbolZones(ctx, group, symbol, now)
		})
	}
	wg.Wait()
	for i, symbol := range symbols {
		scan.Zones = append(scan.Zones, zones[i]...)
		if reasons[i] != "" {
			scan.Failures = append(scan.Failures, zoneFailure{group.Market, symbol.Symbol, symbol.Name, group.TF, reasons[i]})
		}
	}
	return scan
}

// zoneUniverse is the symbols of a market, with why there are none or not all.
func (s server) zoneUniverse(ctx context.Context, market string, now time.Time) ([]zoneSymbol, string) {
	switch {
	case market == "binance" && s.binance == nil:
		return nil, "바이낸스 봉 읽기가 설정되지 않았습니다"
	case market != "binance" && s.zoneStore == nil:
		return nil, "저장 봉 읽기가 설정되지 않았습니다"
	}
	var symbols []zoneSymbol
	switch market {
	case "binance":
		for _, symbol := range zoneBinanceSymbols {
			symbols = append(symbols, zoneSymbol{Symbol: symbol})
		}
	case "upbit":
		markets, err := s.zoneStore.UpbitMinuteMarkets(ctx, now.Add(-zoneUpbitSince), zoneUpbitMax+1)
		if err != nil {
			return nil, "업비트 저장 분봉 시장 목록을 불러오지 못했습니다"
		}
		note := ""
		switch {
		case len(markets) == 0:
			note = "최근 24시간에 저장 분봉이 있는 시장이 없습니다"
		case len(markets) > zoneUpbitMax:
			markets = markets[:zoneUpbitMax]
			note = "시장이 " + strconv.Itoa(zoneUpbitMax) + "개를 넘어 앞의 " + strconv.Itoa(zoneUpbitMax) + "개만 읽었습니다"
		}
		for _, m := range markets {
			symbols = append(symbols, zoneSymbol{Symbol: m})
		}
		return symbols, note
	default:
		return s.boardSymbols(ctx, market)
	}
	return symbols, ""
}

// boardSymbols is every symbol on the newest stored run's buy and sell boards.
func (s server) boardSymbols(ctx context.Context, market string) ([]zoneSymbol, string) {
	s.latest.refreshIfDue(ctx, market)
	s.latest.verifyLatest(ctx, market)
	cached := s.latest.snapshot(market)
	if cached.run.ID == "" {
		if cached.lastErr != nil {
			return nil, "최신 점수 회차를 불러오지 못했습니다"
		}
		return nil, "저장된 점수 회차가 없습니다"
	}
	var symbols []zoneSymbol
	seen := make(map[string]bool)
	for _, board := range []string{"buy", "sell"} {
		if !applies(cached.run, board) {
			continue
		}
		for _, row := range cached.run.Boards[board] {
			if !seen[row.Symbol] && autotrader.ValidSymbol(row.Symbol) {
				seen[row.Symbol] = true
				symbols = append(symbols, zoneSymbol{row.Symbol, row.Name})
			}
		}
	}
	note := "점수 회차 " + shortID(cached.run.ID) + " · 컷오프 " + date(cached.run.CutoffAt)
	if cached.lastErr != nil {
		note += " · 최신 회차 확인 실패, 이전 회차"
	}
	if len(symbols) == 0 {
		note += " · 매수·감축 보드에 종목이 없습니다"
	}
	return symbols, note
}

// symbolZones builds the chart of one symbol and returns its open zones, and why
// its bars could not be read, or not in full.
func (s server) symbolZones(ctx context.Context, group zoneGroup, symbol zoneSymbol, now time.Time) ([]zone, string) {
	ctx, cancel := context.WithTimeout(ctx, zoneSymbolBudget)
	defer cancel()
	// The chart path without its overlays: predictions, drawn lines and
	// positions do not move a zone. The chart's 30 s bar cache is left to the
	// charts themselves. Outside Binance it reads stored bars only.
	chart := s
	chart.predictions, chart.lines, chart.positions, chart.reads = nil, nil, nil, nil
	chart.chart = s.zoneStore
	view := chart.chartFor(ctx, group.Market, symbol.Symbol, group.TF, now)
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
	warn := ""
	if slices.Contains(view.readReasons, "coverage_unavailable") {
		// The read could not tell which hours are complete.
		warn = chartReason("coverage_unavailable")
	}
	// Each detector has its own rule for when a candle has closed. A row is
	// measured from the last close its state has seen.
	ob := lastClosedClose(view.Data, func(b jBar) bool { return b.obClosed })
	fvg := lastClosedClose(view.Data, func(b jBar) bool { return b.fvgClosed })
	if ob == nil && fvg == nil {
		reason := "마감된 봉의 종가가 없습니다"
		if warn != "" {
			reason += " · " + warn
		}
		return nil, reason
	}
	base := zone{Market: group.Market, Symbol: symbol.Symbol, Name: symbol.Name, TF: group.TF, Warn: warn}
	// A box is listed as open only when every slot that ended after it formed is
	// known. The others are counted in the symbol's reason row.
	var open []zone
	dropped := 0
	for _, z := range openZones(view.Data, base, ob, fvg) {
		from := int64(0)
		if z.OB != nil {
			from = z.OB.EngulfT + 1
		} else {
			from = z.FVG.ConfirmedT
		}
		if unproven(view.Data, from, z.FVG != nil, cryptoMarket(group.Market), now) {
			dropped++
			continue
		}
		open = append(open, z)
	}
	// The warning is also the symbol's own reason row, so a filter that drops
	// its boxes does not drop it.
	var reasons []string
	if dropped > 0 {
		reasons = append(reasons, "형성 뒤 확인되지 않은 봉이 있어 구간 "+strconv.Itoa(dropped)+"개를 뺐습니다")
	}
	if warn != "" {
		reasons = append(reasons, warn)
	}
	return open, strings.Join(reasons, " · ")
}

// unproven reports whether a slot at or after from has ended without a fully
// covered bar. Both detectors skip such a slot, so a stop or a close through
// inside it would not show. The gap rule also ends a KR or US daily bar at its
// session close. Crypto trades around the clock, so hours after the newest bar
// count too.
func unproven(d *chartData, from int64, gap, crypto bool, now time.Time) bool {
	ended := func(t int64) bool { return t+d.StepSec <= now.Unix() }
	for _, bar := range d.Bars {
		if bar.T >= from && bar.S != "ok" && (ended(bar.T) || gap && bar.fvgClosed) {
			return true
		}
	}
	return crypto && len(d.Bars) > 0 && ended(d.Bars[len(d.Bars)-1].T+d.StepSec)
}

// reference is the close a row is measured from.
type reference struct {
	close *big.Rat
	text  string
	at    time.Time
}

// lastClosedClose is the newest fully covered bar that closed says has ended.
func lastClosedClose(d *chartData, closed func(jBar) bool) *reference {
	for i := len(d.Bars) - 1; i >= 0; i-- {
		bar := d.Bars[i]
		if bar.S != "ok" || !closed(bar) {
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
func openZones(d *chartData, base zone, ob, fvg *reference) []zone {
	var out []zone
	// A box is made of closed candles, so its rule has a close to measure from.
	place := func(z zone, topY, bottomY float64, from *reference) {
		if from == nil {
			return
		}
		top, bottom, hundred := shortest(topY), shortest(bottomY), big.NewRat(100, 1)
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
	for _, box := range d.OB {
		if box.EndT != 0 {
			continue
		}
		z := base
		z.OB, z.Bull, z.Formed = &box, box.Bull, time.Unix(box.FormedT, 0)
		z.State, z.StateText = box.State, obStateText[box.State]
		z.Top, z.Bottom, z.Stop, z.T1 = box.Top, box.Bottom, box.Stop, box.T1
		place(z, box.TopY, box.BottomY, ob)
	}
	for _, gap := range d.FVG {
		text, open := fvgOpenText(gap.State, gap.Bull)
		if !open {
			continue
		}
		z := base
		z.FVG, z.Bull, z.Formed = &gap, gap.Bull, time.Unix(gap.ConfirmedT, 0)
		z.State, z.StateText = gap.State, text
		z.Top, z.Bottom, z.Stop = gap.Top, gap.Bottom, gap.Stop
		place(z, gap.TopY, gap.BottomY, fvg)
	}
	return out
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
	Symbol, Name, Market, TF, Kind, Side, Box, Width, Stop, T1, Formed, State, Distance, Close, Warn, URL string
}

type zoneSourceRow struct {
	Name, TF, Window, ReadAt, Note string
	Symbols                        int
}

type zoneFailureRow struct{ Symbol, Name, Market, TF, Reason, URL string }

type zonesPage struct {
	zoneFilter
	Sources  []zoneSourceRow
	Rows     []zoneRow
	Failures []zoneFailureRow
}

// Markets is the market choices of the filter form.
func (zonesPage) Markets() []link {
	var out []link
	for _, market := range []string{"binance", "upbit", "kr", "us"} {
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
	s.render(w, r, "zones-page", newZonesPage(filter, groups, scans, errs), http.StatusOK)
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
			page.Failures = append(page.Failures, zoneFailureRow{f.Symbol, f.Name, zoneMarketNames[f.Market], f.TF, f.Reason,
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
	return page
}

func newZoneRow(z zone) zoneRow {
	row := zoneRow{
		Symbol: z.Symbol, Name: z.Name, Market: zoneMarketNames[z.Market], TF: z.TF, Kind: "오더블록", Side: "하락(저항)",
		Box: z.Bottom + " – " + z.Top, Width: strconv.FormatFloat(z.WidthPct, 'f', 2, 64) + "%",
		Stop: z.Stop, T1: z.T1, Formed: z.Formed.In(kst).Format("2006-01-02 15:04") + " KST", State: z.StateText,
		Close: z.Close + " (" + chartTime(z.CloseAt, z.TF) + " 봉)", Warn: z.Warn, URL: chartLink(z.Market, z.Symbol, z.TF),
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
