package mcp

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"math/big"
	"sort"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// chart_structure_until answers swing levels, fakeouts, order blocks,
// fair-value gaps and the 1d/1w trend from closed bars only. ft-structure-v2
// decides each of them by the board's rule: chartseries.ConfirmedPivots for the
// swings, board.UntouchedZones for the zones and board.FalseBreakoutTest for the
// fakeouts. This file keeps what the board has no list of: the levels tracked
// per side, whether one is broken, and the trend.
const (
	structureDefinitionVersion = "ft-structure-v2"
	defaultPivotLen            = chartseries.PivotWidth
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
	partial, endsSeries    bool
}

// structureSeries names the series of a bar list: the chartseries market
// (crypto, kr or us) and the timeframe, which say what bars follow each other.
type structureSeries struct{ market, tf string }

func (s structureSeries) bars(bars []structureBar) []chartseries.Bar {
	out := make([]chartseries.Bar, len(bars))
	for i, b := range bars {
		out[i] = chartseries.Bar{
			Row: chartseries.Row{At: b.openAt, Open: b.openText, High: b.highText, Low: b.lowText, Close: b.closeText},
			End: b.closeAt, Complete: !b.partial, EndsSeries: b.endsSeries,
		}
	}
	return out
}

// pivots are the confirmed pivots of bars, oldest first, a high before a low
// of the same bar.
func (s structureSeries) pivots(bars []structureBar, pivotLen int) []chartseries.Pivot {
	if len(bars) == 0 {
		return nil
	}
	first, last := bars[0], bars[len(bars)-1]
	return chartseries.ConfirmedPivots(chartseries.Request{
		Market: s.market, TF: s.tf, AsOf: last.closeAt,
		// Every bar given is in the window. Daily bars are compared by date.
		From: first.openAt.Add(-48 * time.Hour), Until: last.closeAt.Add(48 * time.Hour),
	}, s.bars(bars), pivotLen)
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
			partial: b.Partial, endsSeries: b.endsSeries,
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
	PivotCloseAt    time.Time  `json:"pivot_close_at"`
	PivotCloseAtKST string     `json:"pivot_close_at_kst"`
	Price           string     `json:"price"`
	PivotTime       time.Time  `json:"pivot_time"`
	PivotTimeKST    string     `json:"pivot_time_kst"`
	ConfirmedAt     time.Time  `json:"confirmed_at"`
	ConfirmedAtKST  string     `json:"confirmed_at_kst"`
	Broken          bool       `json:"broken"`
	BrokenAt        *time.Time `json:"broken_at,omitempty"`
	BrokenAtKST     string     `json:"broken_at_kst,omitempty"`
}

type structureLevelsOut struct {
	Resistance []structureLevelOut `json:"resistance"`
	Support    []structureLevelOut `json:"support"`
}

type structureFakeoutOut struct {
	BarCloseAt    time.Time `json:"bar_close_at"`
	BarCloseAtKST string    `json:"bar_close_at_kst"`
	BarTime       time.Time `json:"bar_time"`
	BarTimeKST    string    `json:"bar_time_kst"`
	Level         string    `json:"level"`
	Side          string    `json:"side"`
	Kind          string    `json:"kind"`
}

type structureZoneOut struct {
	FormedBarOpenAt    time.Time `json:"formed_bar_open_at"`
	FormedBarOpenAtKST string    `json:"formed_bar_open_at_kst"`
	FormedAt           time.Time `json:"formed_at"`
	FormedAtKST        string    `json:"formed_at_kst"`
	ZoneLo             string    `json:"zone_lo"`
	ZoneHi             string    `json:"zone_hi"`
}

type structureZonesOut struct {
	Bullish []structureZoneOut `json:"bullish"`
	Bearish []structureZoneOut `json:"bearish"`
}

type htfTrendOut struct {
	OpenAt     *time.Time `json:"open_at,omitempty"`
	OpenAtKST  string     `json:"open_at_kst,omitempty"`
	Trend      string     `json:"trend"`
	CloseAt    *time.Time `json:"close_at"`
	CloseAtKST string     `json:"close_at_kst,omitempty"`
}

type structureHTFTrendsOut struct {
	Daily  htfTrendOut `json:"1d"`
	Weekly htfTrendOut `json:"1w"`
}

type structureMetaOut struct {
	BarsUsed          int        `json:"bars_used"`
	FirstBarTime      *time.Time `json:"first_bar_time,omitempty"`
	FirstBarTimeKST   string     `json:"first_bar_time_kst,omitempty"`
	LastBarTime       *time.Time `json:"last_bar_time,omitempty"`
	LastBarTimeKST    string     `json:"last_bar_time_kst,omitempty"`
	DefinitionVersion string     `json:"definition_version"`
}

type structureUntilOut struct {
	SealedWindow     bool                  `json:"sealed_window"`
	SealedWindowNote string                `json:"sealed_window_note,omitempty"`
	Symbol           string                `json:"symbol"`
	TF               string                `json:"tf"`
	Cutoff           time.Time             `json:"cutoff"`
	Levels           structureLevelsOut    `json:"levels"`
	Fakeouts         []structureFakeoutOut `json:"fakeouts"`
	OrderBlocks      structureZonesOut     `json:"order_blocks"`
	Gaps             structureZonesOut     `json:"gaps"`
	HTFTrend         structureHTFTrendsOut `json:"htf_trend"`
	Note             string                `json:"note,omitempty"`
	Meta             structureMetaOut      `json:"meta"`
}

type structureUntilIn struct {
	Symbol    string `json:"symbol"`
	TF        string `json:"tf"`
	Cutoff    string `json:"cutoff"`
	PivotLen  *int   `json:"pivot_len,omitempty"`
	MaxLevels *int   `json:"max_levels,omitempty"`
}

func registerChartStructureUntil(s *gmcp.Server, retro GetBarsReader, klines KlineReader, chart chartapi.Source, stored chartseries.Source, upbit *upbitCandles) {
	yes := true
	pivotLenProp := intProp("Pivot bars each side for swing confirmation, 1 to 10. Default 2.", minPivotLen, maxPivotLen)
	pivotLenProp.Default = json.RawMessage("2")
	maxLevelsProp := intProp("Resistance and support swing levels kept per side, 1 to 5. Default 5.", minMaxLevels, maxMaxLevels)
	maxLevelsProp.Default = json.RawMessage("5")
	gmcp.AddTool(s, &gmcp.Tool{
		Name: "chart_structure_until",
		Description: "Read-only chart structure at cutoff: swing resistance/support levels, fakeouts, unmitigated order blocks and fair-value gaps, and the 1d/1w trend, " +
			"computed only from closed bars at or before cutoff by the board's own rules (ft-structure-v2; the pivots with pivot_len bars each side). " +
			"Prices are exact decimal strings; never a bar that closes after cutoff. " +
			"A pivot never spans a missing bar or two stock sessions, so stock 4h has no levels. " +
			"Levels and zones are oldest first; fakeouts are chronological and at most the last 20. " +
			"For everything the board chart draws, with states, targets and patterns, use chart_annotations. " +
			"cutoff is RFC3339 and must not be in the future. " + chartUntilSymbols,
		InputSchema: closedObject([]string{"symbol", "tf", "cutoff"}, map[string]*jsonschema.Schema{
			"symbol":     strProp(chartUntilSymbols),
			"tf":         enumProp("Bar timeframe. 15m, 1h, 4h or 1d.", timeframes...),
			"cutoff":     rfc3339Prop("Only bars closed at or before this instant are used; must not be in the future."),
			"pivot_len":  pivotLenProp,
			"max_levels": maxLevelsProp,
		}),
		Annotations: &gmcp.ToolAnnotations{ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &yes},
	}, func(ctx context.Context, _ *gmcp.CallToolRequest, in structureUntilIn) (*gmcp.CallToolResult, any, error) {
		sym, err := parseChartUntilSymbol(in.Symbol)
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
		// series. The Binance reader can supply native weekly bars. Other
		// readers build weeks from daily bars using the market's calendar.
		market, _ := stockRoute(sym.Exchange)
		var mainSource, dailySource, weeklySource []chartBarOut
		var skippedMain, skippedDaily, skippedWeekly int
		var mainNote, dailyNote string
		if in.TF == "1d" {
			_, dailySource, skippedMain, mainNote, err = loadBarsUntil(ctx, retro, klines, chart, stored, upbit, sym, "1d", predictions.Timeframes["1d"], cutoff, structureHTFBars, false)
			if err != nil {
				return nil, nil, err
			}
			mainSource = dailySource
		} else {
			_, mainSource, skippedMain, mainNote, err = loadBarsUntil(ctx, retro, klines, chart, stored, upbit, sym, in.TF, step, cutoff, structureMainBars, false)
			if err != nil {
				return nil, nil, err
			}
			_, dailySource, skippedDaily, dailyNote, err = loadBarsUntil(ctx, retro, klines, chart, stored, upbit, sym, "1d", predictions.Timeframes["1d"], cutoff, structureHTFBars, false)
			if err != nil && !errors.Is(err, errNoUpbitBars) && !(market != "" && errors.Is(err, errNoStoredBars)) {
				return nil, nil, err
			}
		}
		if skippedMain > 0 || skippedDaily > 0 {
			return nil, nil, toolErr(codeIncompleteHistory, "the closed bar history is incomplete")
		}
		allMain, err := structureBarsFrom(mainSource)
		if err != nil {
			return nil, nil, err
		}
		// Board session bars may end before open plus the nominal duration.
		if market != "" {
			step = 0
		}
		mainBars := closedStructureBars(allMain, cutoff, step)
		if hasPartialBar(mainBars) {
			return nil, nil, toolErr(codeIncompleteHistory, "a closed bar is partially covered")
		}
		allDaily, err := structureBarsFrom(dailySource)
		if err != nil {
			return nil, nil, err
		}
		dailyStep := predictions.Timeframes["1d"]
		if market != "" {
			dailyStep = 0
		}
		dailyBars := closedStructureBars(allDaily, cutoff, dailyStep)
		if hasPartialBar(dailyBars) {
			return nil, nil, toolErr(codeIncompleteHistory, "a closed daily bar is partially covered")
		}
		weeklyBars := []structureBar{}
		if market != "" {
			if !stockBarsConsecutive(market, in.TF, mainBars) || !stockBarsConsecutive(market, "1d", dailyBars) {
				return nil, nil, toolErr(codeIncompleteHistory, "a stock session bar is missing from the closed history")
			}
			weeklyBars = aggregateStockWeeks(market, dailyBars, cutoff)
		} else if chart == nil && sym.Exchange == "BINANCE" && klines != nil {
			_, weeklySource, skippedWeekly, _, err = loadBarsUntil(ctx, retro, klines, chart, stored, upbit, sym, "1w", structureWeek, cutoff, structureHTFBars, false)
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

		main := structureSeries{market: cmp.Or(market, "crypto"), tf: in.TF}
		levels, fakeouts := computeLevelsAndFakeouts(main, mainBars, pivotLen, maxLevels)
		blocks, gaps := board.UntouchedZones(cmp.Or(market, strings.ToLower(sym.Exchange)), in.TF, cutoff, main.bars(mainBars))
		meta := structureMetaOut{BarsUsed: len(mainBars), DefinitionVersion: structureDefinitionVersion}
		if len(mainBars) > 0 {
			meta.FirstBarTime = new(mainBars[0].openAt)
			meta.LastBarTime = new(mainBars[len(mainBars)-1].openAt)
			meta.FirstBarTimeKST = kstTime(*meta.FirstBarTime)
			meta.LastBarTimeKST = kstTime(*meta.LastBarTime)
		}
		out := structureUntilOut{
			Note:   mainNote,
			Symbol: in.Symbol, TF: in.TF, Cutoff: cutoff,
			Levels:      levels,
			Fakeouts:    fakeouts,
			OrderBlocks: zonesOut(blocks, structureZonesPerSide),
			Gaps:        zonesOut(gaps, structureZonesPerSide),
			HTFTrend: structureHTFTrendsOut{
				Daily:  htfTrendAtCutoff(structureSeries{main.market, "1d"}, dailyBars, cutoff, pivotLen),
				Weekly: htfTrendAtCutoff(structureSeries{main.market, "1w"}, weeklyBars, cutoff, pivotLen),
			},
			Meta: meta,
		}
		if out.Note == "" {
			out.Note = dailyNote
		}
		if sealedBars(sym, cutoff, mainSource, dailySource, weeklySource) {
			out.SealedWindow, out.SealedWindowNote = true, sealedDateNote
		}
		return nil, out, nil
	})
}

// --- swing pivots and levels ---

type activeLevel struct {
	out   structureLevelOut
	price *big.Rat
}

type fakeoutKey struct {
	side  string
	level string
}

// computeLevelsAndFakeouts walks bars oldest first. Each side tracks its newest
// maxLevels confirmed pivots, and each bar is tested against the levels that
// were confirmed before it. A fakeout is "two_bar" when the bar before it had
// closed beyond the level, else "one_bar".
func computeLevelsAndFakeouts(series structureSeries, bars []structureBar, pivotLen, maxLevels int) (structureLevelsOut, []structureFakeoutOut) {
	levels := structureLevelsOut{Resistance: []structureLevelOut{}, Support: []structureLevelOut{}}
	fakeouts := []structureFakeoutOut{}
	byConfirmed := map[int64][]chartseries.Pivot{}
	for _, p := range series.pivots(bars, pivotLen) {
		at := p.ConfirmedAt.Unix()
		byConfirmed[at] = append(byConfirmed[at], p)
	}
	center := make(map[int64]int, len(bars))
	for i, b := range bars {
		center[b.openAt.Unix()] = i
	}
	falseBreakout := board.FalseBreakoutTest(series.bars(bars))
	var res, sup []*activeLevel

	truncate := func(list []*activeLevel) []*activeLevel {
		for len(list) > maxLevels {
			list = list[1:]
		}
		return list
	}

	for i := range bars {
		cur := bars[i]
		if i > 0 {
			seen := map[fakeoutKey]bool{}
			check := func(side string, list []*activeLevel) {
				for _, lv := range list {
					resistance := side == "resistance"
					key := fakeoutKey{side: side, level: lv.price.RatString()}
					if seen[key] || !falseBreakout(i, resistance, lv.price) {
						continue
					}
					seen[key] = true
					kind, beyond := "one_bar", bars[i-1].close.Cmp(lv.price)
					if resistance && beyond > 0 || !resistance && beyond < 0 {
						kind = "two_bar"
					}
					fakeouts = append(fakeouts, structureFakeoutOut{
						BarTime: cur.openAt, BarTimeKST: kstTime(cur.openAt),
						BarCloseAt: cur.closeAt, BarCloseAtKST: kstTime(cur.closeAt),
						Level: lv.out.Price, Side: side, Kind: kind,
					})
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
				lv.out.BrokenAtKST = kstTime(cur.closeAt)
			}
		}
		for _, lv := range sup {
			if !lv.out.Broken && cur.close.Cmp(lv.price) < 0 {
				lv.out.Broken = true
				lv.out.BrokenAt = new(cur.closeAt)
				lv.out.BrokenAtKST = kstTime(cur.closeAt)
			}
		}
		for _, p := range byConfirmed[cur.closeAt.Unix()] {
			pivot, high := center[p.At.Unix()], p.Kind == "high"
			bar := bars[pivot]
			price := bar.low
			if high {
				price = bar.high
			}
			lv := &activeLevel{price: price, out: structureLevelOut{
				Price:     p.Price,
				PivotTime: bar.openAt, PivotTimeKST: kstTime(bar.openAt),
				PivotCloseAt: bar.closeAt, PivotCloseAtKST: kstTime(bar.closeAt),
				ConfirmedAt: cur.closeAt, ConfirmedAtKST: kstTime(cur.closeAt),
			}}
			for k := pivot + 1; k <= i; k++ {
				beyond := bars[k].close.Cmp(price)
				if high && beyond > 0 || !high && beyond < 0 {
					lv.out.Broken = true
					lv.out.BrokenAt = new(bars[k].closeAt)
					lv.out.BrokenAtKST = kstTime(bars[k].closeAt)
					break
				}
			}
			if high {
				res = truncate(append(res, lv))
			} else {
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

// zonesOut keeps the newest maxPerSide zones of each side, oldest first.
func zonesOut(zones []board.StructureZone, maxPerSide int) structureZonesOut {
	out := structureZonesOut{Bullish: []structureZoneOut{}, Bearish: []structureZoneOut{}}
	for _, z := range zones {
		side := &out.Bearish
		if z.Bull {
			side = &out.Bullish
		}
		*side = append(*side, structureZoneOut{
			FormedBarOpenAt: z.FormedBarAt, FormedBarOpenAtKST: kstTime(z.FormedBarAt),
			FormedAt: z.FormedAt, FormedAtKST: kstTime(z.FormedAt),
			ZoneLo: z.Bottom, ZoneHi: z.Top,
		})
		if len(*side) > maxPerSide {
			*side = (*side)[1:]
		}
	}
	return out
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

func htfTrendLabel(series structureSeries, bars []structureBar, pivotLen int) string {
	var prevHigh, lastHigh, prevLow, lastLow *big.Rat
	for _, p := range series.pivots(bars, pivotLen) {
		price, _ := new(big.Rat).SetString(p.Price)
		if p.Kind == "high" {
			prevHigh, lastHigh = lastHigh, price
		} else {
			prevLow, lastLow = lastLow, price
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
func htfTrendAtCutoff(series structureSeries, bars []structureBar, cutoff time.Time, pivotLen int) htfTrendOut {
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
	bar := bars[end]
	return htfTrendOut{
		Trend:  htfTrendLabel(series, bars[:end+1], pivotLen),
		OpenAt: new(bar.openAt), OpenAtKST: kstTime(bar.openAt),
		CloseAt: new(bar.closeAt), CloseAtKST: kstTime(bar.closeAt),
	}
}

// stockBarsConsecutive admits scheduled session closures between consecutive
// bars and rejects holes inside or between trading days.
func stockBarsConsecutive(market, tf string, bars []structureBar) bool {
	q := chartseries.Request{Market: market, TF: tf}
	for i := 1; i < len(bars); i++ {
		prev, next := bars[i-1], bars[i]
		a := chartseries.Bar{Row: chartseries.Row{At: prev.openAt}, End: prev.closeAt}
		b := chartseries.Bar{Row: chartseries.Row{At: next.openAt}, End: next.closeAt}
		if chartseries.Consecutive(q, a, b) {
			continue
		}
		if tf != "1d" && chartseries.RegularSessionRollover(market, prev.openAt, prev.closeAt, next.openAt) {
			continue
		}
		return false
	}
	return true
}

// aggregateStockWeeks uses the board calendar to require each trading session
// in a week. Weekends and holidays do not count as missing bars.
func aggregateStockWeeks(market string, daily []structureBar, cutoff time.Time) []structureBar {
	if len(daily) == 0 {
		return nil
	}
	byClose := make(map[time.Time]structureBar, len(daily))
	for _, b := range daily {
		byClose[b.closeAt] = b
	}
	var weeks []structureBar
	for week := mondayUTC(daily[0].closeAt); !week.After(cutoff); week = week.Add(structureWeek) {
		nextWeek := week.Add(structureWeek)
		var bar structureBar
		complete := true
		for end := chartseries.DailyEndAfter(market, week); !end.IsZero() && end.Before(nextWeek); end = chartseries.DailyEndAfter(market, end) {
			day, ok := byClose[end]
			if !ok || end.After(cutoff) {
				complete = false
				break
			}
			if bar.openAt.IsZero() {
				bar = day
			}
			if day.high.Cmp(bar.high) > 0 {
				bar.high, bar.highText = day.high, day.highText
			}
			if day.low.Cmp(bar.low) < 0 {
				bar.low, bar.lowText = day.low, day.lowText
			}
			bar.closeAt, bar.close, bar.closeText = end, day.close, day.closeText
		}
		if complete && !bar.openAt.IsZero() {
			weeks = append(weeks, bar)
		}
	}
	return weeks
}
