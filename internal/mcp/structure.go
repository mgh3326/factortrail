package mcp

import (
	"context"
	"encoding/json"
	"math/big"
	"sort"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// chart_structure_until computes the practice-overlay structure definitions
// (swing levels, fakeouts, order blocks, fair-value gaps and 1d/1w trend)
// from closed bars only. The definitions are fixed by ft-structure-v1.
const (
	structureDefinitionVersion = "ft-structure-v1"
	defaultPivotLen            = 2
	minPivotLen                = 1
	maxPivotLen                = 10
	defaultMaxLevels           = 5
	minMaxLevels               = 1
	maxMaxLevels               = 5
	structureMainBars          = 300
	structureHTFBars           = 500
	structureFakeoutLimit      = 20
	structureZonesPerSide      = 5
	structureWeek              = 7 * 24 * time.Hour
)

// structureBar is one closed bar with its exact decimal prices parsed once.
type structureBar struct {
	openAt, closeAt        time.Time
	openText, highText     string
	lowText, closeText     string
	open, high, low, close *big.Rat
	partial                bool
}

func structureBarsFrom(bars []chartBarOut) ([]structureBar, error) {
	out := make([]structureBar, 0, len(bars))
	for _, b := range bars {
		prices := [4]string{b.Open, b.High, b.Low, b.Close}
		parsed := make([]*big.Rat, 4)
		for i, s := range prices {
			r, ok := new(big.Rat).SetString(s)
			if !ok {
				return nil, toolErr(codeUpstream, "bar prices are not exact decimals")
			}
			parsed[i] = r
		}
		if b.OpenAt.IsZero() || b.CloseAt.IsZero() {
			return nil, toolErr(codeUpstream, "bar times are missing")
		}
		out = append(out, structureBar{
			openAt: b.OpenAt.UTC(), closeAt: b.CloseAt.UTC(),
			openText: b.Open, highText: b.High, lowText: b.Low, closeText: b.Close,
			open: parsed[0], high: parsed[1], low: parsed[2], close: parsed[3],
			partial: b.Partial,
		})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].openAt.Before(out[j].openAt) })
	return out, nil
}

// closedStructureBars keeps only bars whose open plus step (and close time)
// is at or before cutoff.
func closedStructureBars(bars []structureBar, cutoff time.Time, step time.Duration) []structureBar {
	out := make([]structureBar, 0, len(bars))
	for _, b := range bars {
		if b.closeAt.After(cutoff) || b.openAt.Add(step).After(cutoff) {
			continue
		}
		out = append(out, b)
	}
	return out
}

func hasPartialBar(bars []structureBar) bool {
	for _, b := range bars {
		if b.partial {
			return true
		}
	}
	return false
}

type structureLevelOut struct {
	Price       string     `json:"price"`
	PivotTime   time.Time  `json:"pivot_time"`
	ConfirmedAt time.Time  `json:"confirmed_at"`
	Broken      bool       `json:"broken"`
	BrokenAt    *time.Time `json:"broken_at,omitempty"`
}

type structureLevelsOut struct {
	Resistance []structureLevelOut `json:"resistance"`
	Support    []structureLevelOut `json:"support"`
}

type structureFakeoutOut struct {
	BarTime time.Time `json:"bar_time"`
	Level   string    `json:"level"`
	Side    string    `json:"side"`
	Kind    string    `json:"kind"`
}

type structureZoneOut struct {
	FormedAt time.Time `json:"formed_at"`
	ZoneLo   string    `json:"zone_lo"`
	ZoneHi   string    `json:"zone_hi"`
}

type structureZonesOut struct {
	Bullish []structureZoneOut `json:"bullish"`
	Bearish []structureZoneOut `json:"bearish"`
}

type htfTrendOut struct {
	Trend   string     `json:"trend"`
	CloseAt *time.Time `json:"close_at"`
}

type structureHTFTrendsOut struct {
	Daily  htfTrendOut `json:"1d"`
	Weekly htfTrendOut `json:"1w"`
}

type structureMetaOut struct {
	BarsUsed          int        `json:"bars_used"`
	FirstBarTime      *time.Time `json:"first_bar_time,omitempty"`
	LastBarTime       *time.Time `json:"last_bar_time,omitempty"`
	DefinitionVersion string     `json:"definition_version"`
}

type structureUntilOut struct {
	Symbol      string                `json:"symbol"`
	TF          string                `json:"tf"`
	Cutoff      time.Time             `json:"cutoff"`
	Levels      structureLevelsOut    `json:"levels"`
	Fakeouts    []structureFakeoutOut `json:"fakeouts"`
	OrderBlocks structureZonesOut     `json:"order_blocks"`
	Gaps        structureZonesOut     `json:"gaps"`
	HTFTrend    structureHTFTrendsOut `json:"htf_trend"`
	Note        string                `json:"note,omitempty"`
	Meta        structureMetaOut      `json:"meta"`
}

type structureUntilIn struct {
	Symbol    string `json:"symbol"`
	TF        string `json:"tf"`
	Cutoff    string `json:"cutoff"`
	PivotLen  *int   `json:"pivot_len,omitempty"`
	MaxLevels *int   `json:"max_levels,omitempty"`
}

func registerChartStructureUntil(s *gmcp.Server, retro Retro, klines KlineReader, chart chartapi.Source, upbit *upbitCandles) {
	yes := true
	pivotLenProp := intProp("Pivot bars each side for swing confirmation, 1 to 10. Default 2.", minPivotLen, maxPivotLen)
	pivotLenProp.Default = json.RawMessage("2")
	maxLevelsProp := intProp("Resistance and support swing levels kept per side, 1 to 5. Default 5.", minMaxLevels, maxMaxLevels)
	maxLevelsProp.Default = json.RawMessage("5")
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_structure_until",
		Description: "Read-only chart structure at cutoff: swing resistance/support levels, fakeouts, unmitigated order blocks and fair-value gaps, and the 1d/1w trend, " +
			"computed only from closed bars whose open plus duration is at or before cutoff (ft-structure-v1, mirroring the practice overlay definitions). " +
			"Prices are exact decimal strings; never a bar that closes after cutoff. " +
			"Levels and zones are oldest first; fakeouts are chronological and at most the last 20. " +
			"cutoff is RFC3339 and must not be in the future.",
		InputSchema: closedObject([]string{"symbol", "tf", "cutoff"}, map[string]*jsonschema.Schema{
			"symbol":     strProp("UPBIT:BTCKRW or BINANCE:BTCUSDT."),
			"tf":         enumProp("Bar timeframe. 15m, 1h, 4h or 1d.", timeframes...),
			"cutoff":     rfc3339Prop("Only bars closed at or before this instant are used; must not be in the future."),
			"pivot_len":  pivotLenProp,
			"max_levels": maxLevelsProp,
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in structureUntilIn) (*gmcp.CallToolResult, any, error) {
		sym, err := parseChartSymbol(in.Symbol)
		if err != nil {
			return nil, nil, err
		}
		step, ok := predictions.Timeframes[in.TF]
		if !ok {
			return nil, nil, toolErr(codeInvalidArgument, "tf must be 15m, 1h, 4h or 1d")
		}
		cutoff, err := time.Parse(time.RFC3339, in.Cutoff)
		if err != nil {
			return nil, nil, toolErr(codeInvalidArgument, "cutoff must be RFC3339")
		}
		cutoff = cutoff.UTC()
		if cutoff.After(nowFunc().UTC()) {
			return nil, nil, toolErr(codeInvalidArgument, "cutoff must not be in the future")
		}
		pivotLen := defaultPivotLen
		if in.PivotLen != nil {
			pivotLen = *in.PivotLen
		}
		if pivotLen < minPivotLen || pivotLen > maxPivotLen {
			return nil, nil, toolErr(codeInvalidArgument, "pivot_len is 1 to 10")
		}
		maxLevels := defaultMaxLevels
		if in.MaxLevels != nil {
			maxLevels = *in.MaxLevels
		}
		if maxLevels < minMaxLevels || maxLevels > maxMaxLevels {
			return nil, nil, toolErr(codeInvalidArgument, "max_levels is 1 to 5")
		}

		// Enough history for the chart timeframe plus the 1d/1w higher-timeframe
		// series. Binance reads its native 1w klines; other readers aggregate
		// complete weeks from daily bars and must establish the last closed week.
		var mainSource, dailySource, weeklySource []chartBarOut
		var skippedMain, skippedDaily, skippedWeekly int
		var mainNote, dailyNote string
		if in.TF == "1d" {
			_, dailySource, skippedMain, mainNote, err = loadBarsUntil(ctx, retro, klines, chart, upbit, sym, "1d", predictions.Timeframes["1d"], cutoff, structureHTFBars)
			if err != nil {
				return nil, nil, err
			}
			mainSource = dailySource
		} else {
			_, mainSource, skippedMain, mainNote, err = loadBarsUntil(ctx, retro, klines, chart, upbit, sym, in.TF, step, cutoff, structureMainBars)
			if err != nil {
				return nil, nil, err
			}
		}
		if skippedMain > 0 {
			return nil, nil, toolErr(codeIncompleteHistory, "the closed bar history is incomplete")
		}
		allMain, err := structureBarsFrom(mainSource)
		if err != nil {
			return nil, nil, err
		}
		mainBars := closedStructureBars(allMain, cutoff, step)
		if hasPartialBar(mainBars) {
			return nil, nil, toolErr(codeIncompleteHistory, "a closed bar is partially covered")
		}
		if in.TF != "1d" {
			_, dailySource, skippedDaily, dailyNote, err = loadBarsUntil(ctx, retro, klines, chart, upbit, sym, "1d", predictions.Timeframes["1d"], cutoff, structureHTFBars)
			if err != nil {
				return nil, nil, err
			}
		}
		if skippedDaily > 0 {
			return nil, nil, toolErr(codeIncompleteHistory, "the closed bar history is incomplete")
		}
		allDaily, err := structureBarsFrom(dailySource)
		if err != nil {
			return nil, nil, err
		}
		dailyBars := closedStructureBars(allDaily, cutoff, predictions.Timeframes["1d"])
		if hasPartialBar(dailyBars) {
			return nil, nil, toolErr(codeIncompleteHistory, "a closed daily bar is partially covered")
		}
		weeklyBars := []structureBar{}
		if chart == nil && sym.Exchange == "BINANCE" && klines != nil {
			_, weeklySource, skippedWeekly, _, err = loadBarsUntil(ctx, retro, klines, chart, upbit, sym, "1w", structureWeek, cutoff, structureHTFBars)
			if err != nil {
				return nil, nil, err
			}
			if skippedWeekly > 0 {
				return nil, nil, toolErr(codeIncompleteHistory, "the weekly closed bar history is incomplete")
			}
			allWeekly, err := structureBarsFrom(weeklySource)
			if err != nil {
				return nil, nil, err
			}
			weeklyBars = closedStructureBars(allWeekly, cutoff, structureWeek)
			if hasPartialBar(weeklyBars) {
				return nil, nil, toolErr(codeIncompleteHistory, "a closed weekly bar is partially covered")
			}
		} else {
			var established bool
			weeklyBars, established = aggregateWeekly(dailyBars, cutoff)
			if !established {
				return nil, nil, toolErr(codeIncompleteHistory, "weekly coverage cannot establish the last closed week")
			}
		}

		levels, fakeouts := computeLevelsAndFakeouts(mainBars, pivotLen, maxLevels)
		meta := structureMetaOut{BarsUsed: len(mainBars), DefinitionVersion: structureDefinitionVersion}
		if len(mainBars) > 0 {
			meta.FirstBarTime = new(mainBars[0].openAt)
			meta.LastBarTime = new(mainBars[len(mainBars)-1].openAt)
		}
		out := structureUntilOut{
			Note:   mainNote,
			Symbol: in.Symbol, TF: in.TF, Cutoff: cutoff,
			Levels:      levels,
			Fakeouts:    fakeouts,
			OrderBlocks: computeOrderBlocks(mainBars, structureZonesPerSide),
			Gaps:        computeGaps(mainBars, structureZonesPerSide),
			HTFTrend: structureHTFTrendsOut{
				Daily:  htfTrendAtCutoff(dailyBars, cutoff, pivotLen),
				Weekly: htfTrendAtCutoff(weeklyBars, cutoff, pivotLen),
			},
			Meta: meta,
		}
		if out.Note == "" {
			out.Note = dailyNote
		}
		return nil, out, nil
	})
}

// --- swing pivots and levels ---

type pivotSignal struct {
	side      string // resistance | support
	priceText string
	price     *big.Rat
	center    int
	confirmed int
}

func isPivotHigh(bars []structureBar, center, pivotLen int) bool {
	if center-pivotLen < 0 || center+pivotLen >= len(bars) {
		return false
	}
	v := bars[center].high
	for j := center - pivotLen; j <= center+pivotLen; j++ {
		if j == center {
			continue
		}
		cmp := bars[j].high.Cmp(v)
		if j < center {
			if cmp > 0 {
				return false
			}
		} else if cmp >= 0 {
			return false
		}
	}
	return true
}

func isPivotLow(bars []structureBar, center, pivotLen int) bool {
	if center-pivotLen < 0 || center+pivotLen >= len(bars) {
		return false
	}
	v := bars[center].low
	for j := center - pivotLen; j <= center+pivotLen; j++ {
		if j == center {
			continue
		}
		cmp := bars[j].low.Cmp(v)
		if j < center {
			if cmp < 0 {
				return false
			}
		} else if cmp <= 0 {
			return false
		}
	}
	return true
}

func detectSwingPivots(bars []structureBar, pivotLen int) []pivotSignal {
	out := []pivotSignal{}
	for center := pivotLen; center+pivotLen < len(bars); center++ {
		confirmed := center + pivotLen
		if isPivotHigh(bars, center, pivotLen) {
			out = append(out, pivotSignal{side: "resistance", priceText: bars[center].highText, price: bars[center].high, center: center, confirmed: confirmed})
		}
		if isPivotLow(bars, center, pivotLen) {
			out = append(out, pivotSignal{side: "support", priceText: bars[center].lowText, price: bars[center].low, center: center, confirmed: confirmed})
		}
	}
	return out
}

type activeLevel struct {
	out   structureLevelOut
	price *big.Rat
}

type fakeoutKey struct {
	bar   int
	side  string
	kind  string
	level string
}

func fakeoutMatches(prevClose, high, low, close, level *big.Rat, side string) (oneBar, twoBar bool) {
	switch side {
	case "resistance":
		oneBar = prevClose.Cmp(level) <= 0 && high.Cmp(level) > 0 && close.Cmp(level) < 0
		twoBar = prevClose.Cmp(level) > 0 && close.Cmp(level) < 0
	case "support":
		oneBar = prevClose.Cmp(level) >= 0 && low.Cmp(level) < 0 && close.Cmp(level) > 0
		twoBar = prevClose.Cmp(level) < 0 && close.Cmp(level) > 0
	}
	return oneBar, twoBar
}

func computeLevelsAndFakeouts(bars []structureBar, pivotLen, maxLevels int) (structureLevelsOut, []structureFakeoutOut) {
	levels := structureLevelsOut{Resistance: []structureLevelOut{}, Support: []structureLevelOut{}}
	fakeouts := []structureFakeoutOut{}
	byConfirmed := map[int][]pivotSignal{}
	for _, p := range detectSwingPivots(bars, pivotLen) {
		byConfirmed[p.confirmed] = append(byConfirmed[p.confirmed], p)
	}
	var res, sup []*activeLevel
	seen := map[fakeoutKey]bool{}

	truncate := func(list []*activeLevel) []*activeLevel {
		for len(list) > maxLevels {
			list = list[1:]
		}
		return list
	}

	for i := range bars {
		cur := bars[i]
		// Fakeouts are checked against the levels known before this bar
		// confirms its own pivots, exactly as the overlay does.
		if i > 0 {
			prev := bars[i-1]
			check := func(side string, list []*activeLevel) {
				for _, lv := range list {
					oneBar, twoBar := fakeoutMatches(prev.close, cur.high, cur.low, cur.close, lv.price, side)
					level := lv.price.RatString()
					if oneBar {
						key := fakeoutKey{bar: i, side: side, kind: "one_bar", level: level}
						if !seen[key] {
							seen[key] = true
							fakeouts = append(fakeouts, structureFakeoutOut{BarTime: cur.openAt, Level: lv.out.Price, Side: side, Kind: "one_bar"})
						}
					}
					if twoBar {
						key := fakeoutKey{bar: i, side: side, kind: "two_bar", level: level}
						if !seen[key] {
							seen[key] = true
							fakeouts = append(fakeouts, structureFakeoutOut{BarTime: cur.openAt, Level: lv.out.Price, Side: side, Kind: "two_bar"})
						}
					}
				}
			}
			check("resistance", res)
			check("support", sup)
		}
		// Broken marks run before new pivots are appended; born-broken pivots
		// are scanned from their center bar through their confirming bar.
		for _, lv := range res {
			if !lv.out.Broken && cur.close.Cmp(lv.price) > 0 {
				lv.out.Broken = true
				lv.out.BrokenAt = new(cur.closeAt)
			}
		}
		for _, lv := range sup {
			if !lv.out.Broken && cur.close.Cmp(lv.price) < 0 {
				lv.out.Broken = true
				lv.out.BrokenAt = new(cur.closeAt)
			}
		}
		for _, p := range byConfirmed[i] {
			lv := &activeLevel{price: p.price, out: structureLevelOut{
				Price: p.priceText, PivotTime: bars[p.center].openAt, ConfirmedAt: cur.closeAt,
			}}
			for k := p.center + 1; k <= i; k++ {
				breach := false
				if p.side == "resistance" {
					breach = bars[k].close.Cmp(p.price) > 0
				} else {
					breach = bars[k].close.Cmp(p.price) < 0
				}
				if breach {
					lv.out.Broken = true
					lv.out.BrokenAt = new(bars[k].closeAt)
					break
				}
			}
			switch p.side {
			case "resistance":
				res = truncate(append(res, lv))
			case "support":
				sup = truncate(append(sup, lv))
			}
		}
	}
	for _, lv := range res {
		levels.Resistance = append(levels.Resistance, lv.out)
	}
	for _, lv := range sup {
		levels.Support = append(levels.Support, lv.out)
	}
	if len(fakeouts) > structureFakeoutLimit {
		fakeouts = fakeouts[len(fakeouts)-structureFakeoutLimit:]
	}
	return levels, fakeouts
}

// --- order blocks and fair-value gaps ---

type activeZone struct {
	out         structureZoneOut
	top, bottom *big.Rat
}

func mitigateZones(zones []activeZone, cur structureBar, bullish bool) []activeZone {
	if len(zones) == 0 {
		return zones
	}
	kept := make([]activeZone, 0, len(zones))
	for _, z := range zones {
		var mitigated bool
		if bullish {
			mitigated = cur.low.Cmp(z.top) <= 0
		} else {
			mitigated = cur.high.Cmp(z.bottom) >= 0
		}
		if !mitigated {
			kept = append(kept, z)
		}
	}
	return kept
}

func appendZone(list []activeZone, z activeZone, max int) []activeZone {
	list = append(list, z)
	if len(list) > max {
		list = list[len(list)-max:]
	}
	return list
}

func zonesOut(bull, bear []activeZone) structureZonesOut {
	out := structureZonesOut{
		Bullish: make([]structureZoneOut, 0, len(bull)),
		Bearish: make([]structureZoneOut, 0, len(bear)),
	}
	for _, z := range bull {
		out.Bullish = append(out.Bullish, z.out)
	}
	for _, z := range bear {
		out.Bearish = append(out.Bearish, z.out)
	}
	return out
}

func computeOrderBlocks(bars []structureBar, maxPerSide int) structureZonesOut {
	if maxPerSide <= 0 {
		maxPerSide = structureZonesPerSide
	}
	var bull, bear []activeZone
	for i := range bars {
		cur := bars[i]
		bull = mitigateZones(bull, cur, true)
		bear = mitigateZones(bear, cur, false)
		if i == 0 {
			continue
		}
		prev := bars[i-1]
		if prev.close.Cmp(prev.open) < 0 && cur.close.Cmp(prev.open) > 0 {
			bull = appendZone(bull, activeZone{
				out: structureZoneOut{FormedAt: cur.closeAt, ZoneLo: prev.closeText, ZoneHi: prev.openText},
				top: prev.open, bottom: prev.close,
			}, maxPerSide)
		}
		if prev.close.Cmp(prev.open) > 0 && cur.close.Cmp(prev.open) < 0 {
			bear = appendZone(bear, activeZone{
				out: structureZoneOut{FormedAt: cur.closeAt, ZoneLo: prev.openText, ZoneHi: prev.closeText},
				top: prev.close, bottom: prev.open,
			}, maxPerSide)
		}
	}
	return zonesOut(bull, bear)
}

func computeGaps(bars []structureBar, maxPerSide int) structureZonesOut {
	if maxPerSide <= 0 {
		maxPerSide = structureZonesPerSide
	}
	var bull, bear []activeZone
	for i := range bars {
		cur := bars[i]
		bull = mitigateZones(bull, cur, true)
		bear = mitigateZones(bear, cur, false)
		if i < 2 {
			continue
		}
		old := bars[i-2]
		if cur.low.Cmp(old.high) > 0 {
			bull = appendZone(bull, activeZone{
				out: structureZoneOut{FormedAt: cur.closeAt, ZoneLo: old.highText, ZoneHi: cur.lowText},
				top: cur.low, bottom: old.high,
			}, maxPerSide)
		}
		if cur.high.Cmp(old.low) < 0 {
			bear = appendZone(bear, activeZone{
				out: structureZoneOut{FormedAt: cur.closeAt, ZoneLo: cur.highText, ZoneHi: old.lowText},
				top: old.low, bottom: cur.high,
			}, maxPerSide)
		}
	}
	return zonesOut(bull, bear)
}

// --- higher-timeframe trend ---

func mondayUTC(t time.Time) time.Time {
	t = t.UTC()
	days := (int(t.Weekday()) + 6) % 7 // Sunday -> 6, Monday -> 0
	y, m, d := t.Date()
	return time.Date(y, m, d-days, 0, 0, 0, 0, time.UTC)
}

// aggregateWeekly builds complete Monday-to-Monday UTC weekly bars from daily
// bars. A week is emitted only when all seven daily bars exist and the week
// closes at or before cutoff, so a partial first or last week is never a bar.
func aggregateWeekly(daily []structureBar, cutoff time.Time) ([]structureBar, bool) {
	groups := map[time.Time][]structureBar{}
	var starts []time.Time
	for _, b := range daily {
		if b.closeAt.After(cutoff) {
			continue
		}
		if b.openAt.Add(24 * time.Hour).After(cutoff) {
			continue
		}
		ws := mondayUTC(b.openAt)
		if _, ok := groups[ws]; !ok {
			starts = append(starts, ws)
		}
		groups[ws] = append(groups[ws], b)
	}
	sort.Slice(starts, func(i, j int) bool { return starts[i].Before(starts[j]) })
	out := make([]structureBar, 0, len(starts))
	for _, ws := range starts {
		if ws.Add(structureWeek).After(cutoff) {
			continue
		}
		g := groups[ws]
		if len(g) != 7 {
			continue
		}
		sort.SliceStable(g, func(i, j int) bool { return g[i].openAt.Before(g[j].openAt) })
		complete := true
		for k := range 7 {
			if !g[k].openAt.Equal(ws.Add(time.Duration(k) * 24 * time.Hour)) {
				complete = false
				break
			}
		}
		if !complete {
			continue
		}
		hi, lo := g[0].high, g[0].low
		hiText, loText := g[0].highText, g[0].lowText
		for _, b := range g[1:] {
			if b.high.Cmp(hi) > 0 {
				hi, hiText = b.high, b.highText
			}
			if b.low.Cmp(lo) < 0 {
				lo, loText = b.low, b.lowText
			}
		}
		out = append(out, structureBar{
			openAt: ws, closeAt: ws.Add(structureWeek),
			openText: g[0].openText, highText: hiText, lowText: loText, closeText: g[6].closeText,
			open: g[0].open, high: hi, low: lo, close: g[6].close,
		})
	}
	lastClosedStart := mondayUTC(cutoff).Add(-structureWeek)
	established := false
	for _, w := range out {
		if w.openAt.Equal(lastClosedStart) {
			established = true
			break
		}
	}
	return out, established
}

func htfTrendLabel(bars []structureBar, pivotLen int) string {
	var prevHigh, lastHigh, prevLow, lastLow *big.Rat
	for center := pivotLen; center+pivotLen < len(bars); center++ {
		if isPivotHigh(bars, center, pivotLen) {
			prevHigh, lastHigh = lastHigh, bars[center].high
		}
		if isPivotLow(bars, center, pivotLen) {
			prevLow, lastLow = lastLow, bars[center].low
		}
	}
	if prevHigh == nil || lastHigh == nil || prevLow == nil || lastLow == nil {
		return "range"
	}
	higherHighs := lastHigh.Cmp(prevHigh) > 0
	higherLows := lastLow.Cmp(prevLow) > 0
	lowerHighs := lastHigh.Cmp(prevHigh) < 0
	lowerLows := lastLow.Cmp(prevLow) < 0
	if higherHighs && higherLows {
		return "up"
	}
	if lowerHighs && lowerLows {
		return "down"
	}
	return "range"
}

// htfTrendAtCutoff picks the last HTF bar that closed at or before cutoff and
// returns its trend label and close time.
func htfTrendAtCutoff(bars []structureBar, cutoff time.Time, pivotLen int) htfTrendOut {
	end := -1
	for i := len(bars) - 1; i >= 0; i-- {
		if !bars[i].closeAt.After(cutoff) {
			end = i
			break
		}
	}
	if end < 0 {
		return htfTrendOut{Trend: "range"}
	}
	return htfTrendOut{Trend: htfTrendLabel(bars[:end+1], pivotLen), CloseAt: new(bars[end].closeAt)}
}
