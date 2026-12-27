package board

import (
	"encoding/json"
	"hash/fnv"
	"math/big"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/topdown"
)

// chartData is everything the browser draws, all computed here (hk 8842):
// bars, pivot lines with their scale, the channel-v1 lines, Fibonacci levels
// and prediction marks. Times are Unix seconds; prices are exact decimal
// strings for display, with float values only for placing a line.
type chartData struct {
	Market  string `json:"market"`
	Symbol  string `json:"symbol"`
	TF      string `json:"tf"`
	StepSec int64  `json:"step_s"`
	// Source names the bar reader shown under the chart.
	Source   string `json:"source,omitempty"`
	Currency string `json:"currency"`
	Decimals int    `json:"decimals"`
	// FirstT/LastT are the first and last slot times; lines run to LastT.
	FirstT     int64       `json:"first_t"`
	LastT      int64       `json:"last_t"`
	Bars       []jBar      `json:"bars"`
	Panes      []chartPane `json:"panes,omitempty"`
	PanelKey   string      `json:"panel_key,omitempty"`
	panelSlots []panelSlot
	slots      *chartSlots // read by the fake-out detector
	Pivots     []jPivot    `json:"pivots"`
	Chan       *jChannel   `json:"channel,omitempty"`
	Fib        []jFib      `json:"fib,omitempty"`
	Marks      []jMark     `json:"marks,omitempty"`
	// OB are the order block candidates, rule ob-v1 (hk 8861), at most the
	// last 20, oldest first.
	OB                []jOB             `json:"ob,omitempty"`
	HTF               *practiceHTFBoxes `json:"htf_boxes,omitempty"`
	FVG               []jFVG            `json:"fvg,omitempty"`
	obEdges, fvgEdges []zoneEdges
	// obBlocks and fvgGaps are the exact values behind OB and FVG, one each.
	obBlocks []orderBlock
	fvgGaps  []fairValueGap
	// Patterns are the pattern-v1 candidates (hk 8985) on the chart's
	// confirmed pivots, anchors and levels all decided server side.
	Patterns []jPattern `json:"patterns,omitempty"`
	// Drawn are the operator's saved lines (hk 8843).
	Drawn []jDrawn `json:"drawn,omitempty"`
	// Fakeouts mark the confirmation bars of false breakouts (hk 9145).
	Fakeouts  []jFakeout        `json:"fakeouts,omitempty"`
	Liquidity []jLiquidityLevel `json:"liquidity,omitempty"`
	Sweeps    []jLiquidityMark  `json:"sweeps,omitempty"`
	// Pos is the virtual position overlay: fills and live levels (hk 8872).
	Pos            *jPos                  `json:"pos,omitempty"`
	PracticeLadder []jPracticeLadderLevel `json:"practice_ladder,omitempty"`
	// RSI is the RSI pane (hk 9349), one Wilder series per selectable period.
	RSI *jRSI `json:"rsi,omitempty"`
	// MA are the precomputed moving-average overlays (hk 9349).
	MA []jMA `json:"ma,omitempty"`
}

// SeedJSON is embedded as escaped HTML text so it survives an HTMX swap
// with script tags disabled.
func (d chartData) SeedJSON() (string, error) {
	body, err := json.Marshal(d)
	return string(body), err
}

// jBar is one slot. S is ok, partial (stored minutes do not cover the bar)
// or unknown (no bar, or no prices): an unknown slot is drawn as a gap.
type jBar struct {
	T   int64  `json:"t"`
	S   string `json:"s"`
	O   string `json:"o,omitempty"`
	H   string `json:"h,omitempty"`
	L   string `json:"l,omitempty"`
	C   string `json:"c,omitempty"`
	Why string `json:"why,omitempty"`

	end       time.Time
	follows   bool
	gapBefore bool // a scheduled bar is missing before this slot on a compact equity chart
}

type jPivot struct {
	Kind        string  `json:"kind"`  // high | low
	Scale       string  `json:"scale"` // major | minor ("" for a provisional candidate)
	T           int64   `json:"t"`     // pivot bar; the first slot when it lies before the window
	InWindow    bool    `json:"in_window"`
	P           string  `json:"p"`
	Y           float64 `json:"y"`
	ConfirmT    *int64  `json:"confirm_t,omitempty"`
	Provisional bool    `json:"provisional"`
	Dim         bool    `json:"dim"`
	Title       string  `json:"title"`
	Label       string  `json:"label"`

	confirmedAt time.Time // zero while provisional or unknown
}

type jChannel struct {
	geometry *channel
	Validity string      `json:"validity"`
	Rule     string      `json:"rule"`
	Title    string      `json:"title"`
	Lines    []jChanLine `json:"lines"`
}

type jChanLine struct {
	Kind  string  `json:"kind"` // upper | lower
	T1    int64   `json:"t1"`
	Y1    float64 `json:"y1"`
	T2    int64   `json:"t2"`
	Y2    float64 `json:"y2"`
	Label string  `json:"label"`

	from, to *big.Rat // the exact prices at T1 and T2
}

type jFib struct {
	Scale   string      `json:"scale"` // major | minor
	Label   string      `json:"label"`
	Summary string      `json:"summary"`
	FromT   int64       `json:"from_t"` // levels exist only from the leg's confirmation slot
	Levels  []jFibLevel `json:"levels"`
}

type jFibLevel struct {
	Ratio string  `json:"ratio"`
	Ext   bool    `json:"ext"`
	P     string  `json:"p"`
	Y     float64 `json:"y"`
	Title string  `json:"title"`
}

type jMark struct {
	T      int64   `json:"t"`
	T1     int64   `json:"t1"`
	T2     int64   `json:"t2"`
	Level  float64 `json:"level"`
	Up     bool    `json:"up"`
	Result string  `json:"result"`
	Glyph  string  `json:"glyph"`
	Blind  bool    `json:"blind"`
	Tip    string  `json:"tip"`
}

type chartInput struct {
	// warmup holds confirmed bars before the window for indicator calculation;
	// it is not drawn as candles.
	warmup   []chartBar
	bars     []chartBar
	pivots   []autotrader.PivotRow
	patterns []chartseries.Pattern
	// series and swings are what patterns was detected from: the plotted bars
	// and the neighbours before the window that confirm pivots at its left edge.
	series     []chartseries.Bar
	swings     []chartseries.Pivot
	continuous bool
	step       time.Duration
	tf         string
	scored     []predictionscore.Scored
	lines      []predictions.LineRow
	now        time.Time
	// currency is the quote currency of the prices; empty reads as KRW unless
	// the pivots name one.
	currency string
	venue    string // selected US replay venue outside US_DAY
	// pivotNote, when set, says why there are no pivots, channel or order
	// blocks: the chart's source does not provide them.
	pivotNote string
}

// buildChartData fills v.Data and the status panel. Crypto trades around the
// clock, so a slot with no bar is a gap the data did not cover; for kr and us
// the bars sit in order and only an unknown bar is a gap.
func buildChartData(v *chartView, in chartInput) {
	bars, step, tf, now := in.bars, in.step, in.tf, in.now
	if len(bars) == 0 {
		v.Notes = append(v.Notes, "미수집/불명 · 이 구간의 저장 봉이 없습니다")
		return
	}
	known := false
	for _, b := range bars {
		known = known || b.Known
	}
	if !known {
		v.Notes = append(v.Notes, "미수집/불명 · 가격이 확인된 봉이 없습니다")
		return
	}
	continuous := in.continuous
	n := len(bars)
	if continuous {
		n = int(bars[len(bars)-1].At.Sub(bars[0].At)/step) + 1
		if n > chartMaxSlot || n < len(bars) {
			continuous, n = false, len(bars)
		}
	}
	slotOf := make(map[int64]int, len(bars))
	slots := make([]int, len(bars))
	for i, bar := range bars {
		slots[i] = i
		if continuous {
			slots[i] = int(bar.At.Sub(bars[0].At) / step)
		}
		slotOf[bar.At.Unix()] = slots[i]
	}
	slotTime := func(slot int) time.Time {
		if continuous {
			return bars[0].At.Add(time.Duration(slot) * step)
		}
		return bars[min(max(slot, 0), len(bars)-1)].At
	}
	// confirmSlot is the first slot at or after t: where something confirmed
	// at t may first be used. It is past the last slot when t is beyond it.
	confirmSlot := func(t time.Time) int {
		if continuous {
			d := t.Sub(bars[0].At)
			if d <= 0 {
				return 0
			}
			return int((d + step - 1) / step)
		}
		return sort.Search(len(bars), func(i int) bool { return !bars[i].At.Before(t) })
	}

	currency := "KRW"
	if in.currency != "" {
		currency = in.currency
	}
	if len(in.pivots) > 0 {
		currency = in.pivots[0].Currency
	}
	d := &chartData{
		Market: v.Market, Symbol: v.Symbol, TF: tf, Source: v.Source, StepSec: int64(step / time.Second), Currency: currency,
		FirstT: slotTime(0).Unix(), LastT: slotTime(n - 1).Unix(), Pivots: []jPivot{},
	}

	// Bars and the slots the 5/5 scale window reads.
	panelKey := fnv.New64a()
	volume := chartPane{ID: "volume", Name: "거래량", Source: v.Source}
	var volumeWindow [20]*big.Rat
	volumeCount := 0
	confirmBars := make(map[time.Time]int64)
	byslot := make(map[int]chartBar, len(bars))
	for i, b := range bars {
		byslot[slots[i]] = b
	}
	slotBars := make([]slotBar, n)
	obBars := make([]obBar, n)
	actualPivotClose := make(map[time.Time]time.Time)
	for _, b := range byslot {
		if !b.End.IsZero() && !b.End.Equal(b.At.Add(step)) {
			actualPivotClose[b.At.Add(step).UTC()] = b.End
		}
	}
	unknownBars, partialBars := 0, 0
	for slot := 0; slot < n; slot++ {
		at := slotTime(slot)
		b, ok := byslot[slot]
		point := panePoint{Time: at.Unix()}
		average := panePoint{Time: point.Time}
		closeAt := panelBarClose(at, b.End, step)
		if b.Known {
			point.Value = b.Volume
			point.Forming = point.Value != nil && closeAt.After(now)
			if !b.Partial && !closeAt.After(now) {
				confirmBars[closeAt.UTC()] = point.Time
				if point.Value != nil {
					vol, ok := volumeDecimal(b)
					slot := volumeCount % len(volumeWindow)
					volumeWindow[slot] = nil
					if ok {
						volumeWindow[slot] = vol
					}
					volumeCount++
					if volumeCount >= len(volumeWindow) {
						sum := new(big.Rat)
						exact := true
						for _, value := range volumeWindow {
							if value == nil {
								exact = false
								break
							}
							sum.Add(sum, value)
						}
						if exact {
							meanValue, _ := sum.Float64()
							mean := meanValue / float64(len(volumeWindow))
							average.Value = &mean
							if sum.Sign() > 0 {
								// Compare volume*20 >= 2*sum in exact decimals so a
								// fractional volume at the inclusive twice boundary counts.
								scaled := new(big.Rat).Mul(vol, big.NewRat(int64(len(volumeWindow)), 1))
								threshold := new(big.Rat).Mul(sum, big.NewRat(2, 1))
								if scaled.Cmp(threshold) >= 0 {
									ratio := new(big.Rat).Quo(vol, new(big.Rat).Quo(sum, big.NewRat(int64(len(volumeWindow)), 1)))
									point.Badge = "평균 대비 " + ratio.FloatString(2) + "배"
								}
							}
						}
					}
				}
			}
		}
		volume.add("거래량", point, b.Received)
		volume.add("20봉 평균", average, time.Time{})
		var end time.Time
		if ok {
			end = panelBarClose(at, b.End, step)
			calendar := v.Market == "kr" && tf == "1d"
			if calendar {
				day := at.In(kst)
				end = time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, kst)
			}
			if !end.After(now) {
				d.panelSlots = append(d.panelSlots, panelSlot{at: at.Unix(), close: end, calendar: calendar})
				panelKey.Write(strconv.AppendInt(nil, at.Unix(), 10))
				panelKey.Write([]byte{'/'})
				panelKey.Write(strconv.AppendInt(nil, end.Unix(), 10))
				panelKey.Write([]byte{','})
			}
		}
		obBars[slot].End = b.End
		if !b.End.IsZero() {
			obBars[slot].Closed = !b.End.After(now)
		} else {
			obBars[slot].Closed = !at.Add(step).After(now)
		}
		if v.Practice != nil {
			obBars[slot].Closed = !b.End.IsZero() && !b.End.After(now)
		}
		switch {
		case !ok:
			unknownBars++
			d.Bars = append(d.Bars, jBar{T: at.Unix(), S: "unknown", Why: "미수집/불명", end: b.End, follows: b.Follows})
		case !b.Known:
			unknownBars++
			d.Bars = append(d.Bars, jBar{T: at.Unix(), S: "unknown", Why: "미수집/불명" + reasonSuffix(b.UnknownReason), end: b.End, follows: b.Follows})
		default:
			jb := jBar{T: at.Unix(), S: "ok", O: b.OpenS, H: b.HighS, L: b.LowS, C: b.CloseS, end: b.End, follows: b.Follows}
			jb.gapBefore = slot > 0 && (v.Market == "kr" || v.Market == "us") &&
				!topdown.Consecutive(v.Market, tf, byslot[slot-1], b)
			if b.Partial {
				partialBars++
				jb.S, jb.Why = "partial", "분봉 수집 범위 미확인"
			} else if hi, ok1 := exactPrice(b.HighS); ok1 {
				if lo, ok2 := exactPrice(b.LowS); ok2 {
					slotBars[slot] = slotBar{High: hi, Low: lo, Known: true, Closed: !b.At.Add(step).After(now), GapBefore: jb.gapBefore}
				}
				if o, okO := exactPrice(b.OpenS); okO && slotBars[slot].Known {
					if c, okC := exactPrice(b.CloseS); okC {
						obBars[slot].Open, obBars[slot].Close = o, c
						obBars[slot].High, obBars[slot].Low, obBars[slot].OK = slotBars[slot].High, slotBars[slot].Low, true
					}
				}
			}
			d.Bars = append(d.Bars, jb)
			if dec := fracDigits(b.OpenS, b.HighS, b.LowS, b.CloseS); dec > d.Decimals {
				d.Decimals = min(dec, 8)
			}
		}
	}
	if unknownBars > 0 {
		v.Notes = append(v.Notes, "미수집/불명 · "+strconv.Itoa(unknownBars)+"개 구간은 봉으로 그리지 않고 회색 띠로 표시했습니다")
	}
	if partialBars > 0 {
		v.Notes = append(v.Notes, "미수집/불명 · "+strconv.Itoa(partialBars)+"개 봉은 분봉 수집 범위를 확인하지 못해 흐리게 표시했습니다")
	}

	in2 := lineInput{bars: bars, slots: slots, continuous: continuous, step: step, now: now, tf: tf, currency: currency}
	panel := newStatusPanel(in2)

	// Pivots: scale, lines, status rows, channel points and leg ends.
	var statusRows []statusPivot
	var points []pivotPoint
	var obPivots []obPivot
	var minorEnds, majorEnds []legPivot
	for _, p := range in.pivots {
		if p.Price == nil {
			continue
		}
		price, ok := exactPrice(*p.Price)
		if !ok {
			continue
		}
		high := p.Kind == autotrader.PivotRowKind("high")
		slot, inWindow := slotOf[p.BarTime.Unix()]
		jp := jPivot{
			Kind: string(p.Kind), T: slotTime(max(slot, 0)).Unix(), InWindow: inWindow, P: *p.Price, Y: ratFloat(price), Provisional: p.Provisional,
		}
		name := "고점"
		if !high {
			name = "저점"
		}
		priceText := displayNumber(*p.Price, currency, displayPrice)
		if p.Provisional {
			jp.Title, jp.Label = name+" 미확정", name+" "+priceText+" · 미확정"
			d.Pivots = append(d.Pivots, jp)
			continue
		}
		scale, scaleText := "minor", "소"
		op := obPivot{High: high, Price: price, BarTime: p.BarTime, Idx: -1}
		if p.ConfirmedAt != nil {
			op.Confirmed = *p.ConfirmedAt
			if actualEnd, ok := actualPivotClose[p.ConfirmedAt.UTC()]; ok {
				op.Confirmed = actualEnd
			}
			jp.confirmedAt = *p.ConfirmedAt
		}
		if inWindow {
			op.Idx = slot
		}
		obPivots = append(obPivots, op)
		if inWindow && isMajor(slotBars, slot, high, price) {
			scale, scaleText = "major", "대"
		}
		jp.Scale = scale
		jp.Dim = exceededExact(bars, p.BarTime, high, price, step, now)
		jp.Title = name + " " + scaleText
		jp.Label = name + " " + priceText + " · " + scaleText
		switch {
		case p.ConfirmedAt == nil:
			jp.Label += " · 확정 시각 미확인"
		default:
			jp.Label += " · 확정 " + p.ConfirmedAt.In(kst).Format("01-02 15:04") + " KST"
			// The confirming bar closes at ConfirmedAt. The next bar can
			// open at that same instant, but it did not confirm the pivot.
			if t, ok := confirmBars[p.ConfirmedAt.UTC()]; ok && t > p.BarTime.Unix() {
				jp.ConfirmT = &t
			}
		}
		if jp.Dim {
			jp.Title += " · 종가 이탈"
			jp.Label += " · 종가 이탈"
		}
		d.Pivots = append(d.Pivots, jp)

		start := -1
		if inWindow {
			start = slot
			points = append(points, pivotPoint{Idx: slot, High: high, Price: price})
			if p.ConfirmedAt != nil {
				conf := confirmSlot(*p.ConfirmedAt)
				minorEnds = append(minorEnds, legPivot{Idx: slot, High: high, Price: price, ConfirmIdx: conf})
				if scale == "major" {
					majorEnds = append(majorEnds, legPivot{Idx: slot, High: high, Price: price, ConfirmIdx: max(conf, slot+majorHalfWindow)})
				}
			}
		}
		rowName := "확정 " + name + "(" + scaleText + ") " + priceText + " · " + chartTime(p.BarTime, tf) + " KST 봉"
		statusRows = append(statusRows, statusPivot{price, panel.row(rowName, string(p.Kind), func(int) *big.Rat { return price }, high, start)})
	}
	sort.SliceStable(statusRows, func(i, j int) bool { return statusRows[i].price.Cmp(statusRows[j].price) > 0 })
	near, far := nearestLevels(statusRows, lastClose(panel.closed), levelsEachSide)
	for _, r := range near {
		v.StatusRows = append(v.StatusRows, r.row)
	}
	for _, r := range far {
		v.StatusMore = append(v.StatusMore, r.row)
	}

	// Channel channel-v1 and its status rows.
	if ch, ok := channelV1(points); ok {
		dir := "하락"
		if ch.Rising {
			dir = "상승"
		}
		jc := &jChannel{Rule: channelRule, Title: dir + " 채널 · " + channelRule + " · " + ch.Basis, Validity: ch.validity(slotBars)}
		switch jc.Validity {
		case channelValid:
			if v.Practice != nil {
				jc.geometry = &ch
			}
		case channelInvalid:
			v.ChannelNote = "무효 채널 · 세 접점 사이에 경계를 벗어난 봉이 있습니다."
		case channelUnverified:
			v.ChannelNote = "채널 유효성 미확인 · 세 접점 사이에 확인할 수 없는 봉이 있습니다."
		}
		for _, l := range []struct {
			kind, name string
			line       priceLine
			high       bool
		}{{"upper", "채널 상단", ch.Upper, true}, {"lower", "채널 하단", ch.Lower, false}} {
			end := l.line.At(n - 1)
			jc.Lines = append(jc.Lines, jChanLine{
				Kind: l.kind, T1: slotTime(ch.First).Unix(), Y1: ratFloat(l.line.At(ch.First)), T2: slotTime(n - 1).Unix(), Y2: ratFloat(end),
				Label: l.name + " " + displayNumber(ratString(end), currency, displayPrice),
				from:  l.line.At(ch.First), to: end,
			})
			v.StatusRows = append(v.StatusRows, panel.row(l.name+" ("+dir+", "+channelRule+")", l.kind, l.line.At, l.high, ch.Last))
		}
		d.Chan = jc
	} else if in.pivotNote != "" {
		v.ChannelNote = in.pivotNote
	} else {
		v.ChannelNote = noChannelNote
	}
	switch {
	case len(in.lines) == 0:
	case !continuous:
		v.Notes = append(v.Notes, "그린 선 "+strconv.Itoa(len(in.lines))+"개는 봉이 끊기지 않는 차트에서만 판단할 수 있어 표시하지 않았습니다")
	default:
		addDrawnLines(v, d, panel, in.lines, slotAxis{First: slotTime(0), Step: step}, n, slotTime, currency)
	}
	v.StatusHead = panel.Head

	// Fibonacci levels of the latest confirmed major and minor legs.
	lastSlot := n - 1
	type legSpec struct {
		scale, label string
		a, b         legPivot
	}
	var legs []legSpec
	if a, b, ok := latestLeg(majorEnds, lastSlot); ok {
		legs = append(legs, legSpec{"major", "대", a, b})
	}
	if a, b, ok := latestLeg(minorEnds, lastSlot); ok {
		if len(legs) == 1 && legs[0].a.Idx == a.Idx && legs[0].b.Idx == b.Idx {
			legs[0].label = "대=소"
		} else {
			legs = append(legs, legSpec{"minor", "소", a, b})
		}
	}
	for _, leg := range legs {
		from := legStart(leg.a, leg.b)
		end := func(p legPivot) string {
			kind := "저점"
			if p.High {
				kind = "고점"
			}
			return kind + " " + displayNumber(ratString(p.Price), currency, displayPrice) + " (" + chartTime(slotTime(p.Idx), tf) + ")"
		}
		f := jFib{
			Scale: leg.scale, Label: leg.label, FromT: slotTime(from).Unix(),
			Summary: "피보나치 " + leg.label + " 구간 · 시작 " + end(leg.a) + " → 끝 " + end(leg.b) + " · " + chartTime(slotTime(from), tf) + " KST 봉부터 표시",
		}
		for _, l := range fibLevels(leg.a.Price, leg.b.Price) {
			title := leg.label + " " + l.Ratio
			switch l.Ratio {
			case "0":
				title += " 끝 " + map[bool]string{true: "고점", false: "저점"}[leg.b.High]
			case "1":
				title += " 시작 " + map[bool]string{true: "고점", false: "저점"}[leg.a.High]
			}
			f.Levels = append(f.Levels, jFibLevel{
				Ratio: l.Ratio, Ext: l.Ext, P: displayNumber(ratString(l.Price), currency, displayPrice), Y: ratFloat(l.Price), Title: title,
			})
		}
		d.Fib = append(d.Fib, f)
	}

	addOrderBlocks(v, d, obChartInput{bars: obBars, pivots: obPivots, slotTime: slotTime, step: step, decimals: d.Decimals, currency: currency, tf: tf})

	fvgBars := make([]fvgBar, n)
	for slot, b := range obBars {
		at := slotTime(slot)
		source := byslot[slot]
		end := source.End
		b.Closed = !end.IsZero() && !end.After(now)
		fvgBars[slot] = fvgBar{obBar: b, OpenAt: at, CloseAt: end, Follows: source.Follows}
	}
	addFairValueGaps(v, d, fvgBars, obPivots)
	d.slots = &chartSlots{continuous: continuous, slots: slots, slotTime: slotTime,
		ob: obBars, obPivots: obPivots, fvg: fvgBars, fvgPivots: obPivots}

	addPatterns(v, d, in.patterns, slotOf, slotTime, confirmSlot, n, currency, tf, obPivots...)

	markPredictions(v, d, in, slotOf, n, continuous, slotTime, currency)
	d.RSI, d.MA = buildChartIndicators(bars, in.warmup, slots, slotTime, n, continuous, v.Market, tf, step, now)
	addRSIDivergences(d, in.swings, now)
	d.PanelKey = strconv.FormatUint(panelKey.Sum64(), 16)
	d.Panes = append([]chartPane{volume}, contextPanes(v.Market)...)
	v.Data = d
}

func fracDigits(values ...string) int {
	most := 0
	for _, s := range values {
		if i := strings.IndexByte(s, '.'); i >= 0 {
			most = max(most, len(strings.TrimRight(s[i+1:], "0")))
		}
	}
	return most
}

// exceededExact reports whether a later closed-known bar closed beyond the
// pivot price (above a high, below a low).
func exceededExact(bars []chartBar, pivotAt time.Time, high bool, price *big.Rat, step time.Duration, now time.Time) bool {
	for _, bar := range bars {
		if !bar.At.After(pivotAt) || panelBarClose(bar.At, bar.End, step).After(now) {
			continue
		}
		c := closeOf(bar)
		if c == nil {
			continue
		}
		if cmp := c.Cmp(price); (high && cmp > 0) || (!high && cmp < 0) {
			return true
		}
	}
	return false
}

// markPredictions places each scored prediction at its target bar's slot. One
// whose target bar lies outside the plotted slots (a bar not yet open, or
// before the window) is left off the chart and counted in a note; it is still
// in the panel.
func markPredictions(v *chartView, d *chartData, in chartInput, slotOf map[int64]int, n int, continuous bool, slotTime func(int) time.Time, currency string) {
	outside := 0
	for _, p := range in.scored {
		target := p.TargetBarOpenAt
		slot, ok := slotOf[target.Unix()]
		if !ok && continuous {
			if dd := target.Sub(slotTime(0)); dd >= 0 && dd%in.step == 0 && int(dd/in.step) < n {
				slot, ok = int(dd/in.step), true
			}
		}
		level, parsed := exactPrice(p.Level)
		if !ok || !parsed || n < 2 {
			outside++
			continue
		}
		t1, t2 := slot, slot+1
		if t2 > n-1 {
			t1, t2 = slot-1, slot
		}
		d.Marks = append(d.Marks, jMark{
			T: slotTime(slot).Unix(), T1: slotTime(t1).Unix(), T2: slotTime(t2).Unix(), Level: ratFloat(level),
			Up:     p.Kind == predictions.KindCloseAbove || p.Kind == predictions.KindTouchAbove,
			Result: p.Result, Glyph: resultGlyph(p.Result), Blind: p.Mode == predictions.ModeBlind,
			Tip: chartTime(target, "1h") + " 대상 봉 · " + predictionTip(p, displayNumber(p.Level, currency, displayPrice), false),
		})
	}
	sort.SliceStable(d.Marks, func(i, j int) bool { return d.Marks[i].T < d.Marks[j].T })
	if outside > 0 {
		v.Notes = append(v.Notes, "예측 "+strconv.Itoa(outside)+"건은 대상 봉이 이 차트 구간 밖이라 표시하지 않았습니다(집계에는 포함)")
	}
}
