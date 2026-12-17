package board

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const journalChartBefore, journalChartAfter = 60, 20

var journalChartFrames = []string{"15m", "1h", "4h", "1d"}

type journalChartView struct {
	TF     string
	Frames []string
	Notes  []string
	Plot   *journalChartPlot
}

type journalChartPlot struct {
	Candles         []journalCandle
	Levels, Markers []journalChartMark
	Bands           []journalChartBand
	Ticks, Prices   []journalChartMark
}

type journalCandle struct {
	X, Left, Width, High, Low, Body, Height float64
	Class, Label                            string
}

type journalChartMark struct {
	X, Y         float64
	Class, Label string
}

type journalChartBand struct {
	X, Y, Width, Height float64
	Class, Label        string
}

func journalChartStep(tf string) time.Duration {
	if tf == "1d" {
		return 24 * time.Hour
	}
	step, _ := time.ParseDuration(tf)
	return step
}

func journalEquitySegment(market string, at time.Time) string {
	segments := []string{"US_REGULAR", "US_PRE", "US_POST", "US_DAY"}
	if market == "kr" {
		segments = []string{"KRX_REGULAR", "KRX_AFTER", "NXT_PRE", "NXT_OVERLAP", "NXT_POST"}
	}
	for _, segment := range segments {
		start, _, _ := chartseries.Align(market, segment, at, time.Minute)
		if !start.IsZero() {
			return segment
		}
	}
	return segments[0]
}

type journalSlot struct {
	chartseries.Span
	segment string
}

func journalEquitySegments(market string, opened, end time.Time) []string {
	regular := "KRX_REGULAR"
	if market == "us" {
		regular = "US_REGULAR"
	}
	entry, exit := journalEquitySegment(market, opened), journalEquitySegment(market, end.Add(-time.Nanosecond))
	var segments []string
	priority := []string{regular, "KRX_AFTER", "US_PRE", "US_POST", "US_DAY", "NXT_PRE", "NXT_OVERLAP", "NXT_POST"}
	for _, segment := range priority {
		if segment == regular || segment == entry || segment == exit {
			segments = append(segments, segment)
		}
	}
	return segments
}

func journalEquityEndpoint(market string, step time.Duration, opened time.Time) journalSlot {
	if step != 24*time.Hour {
		segment := journalEquitySegment(market, opened)
		for _, span := range chartseries.EquityChartSlots(market, segment, step, opened) {
			if !opened.Before(span.From) && opened.Before(span.Until) {
				return journalSlot{span, segment}
			}
		}
	}
	return journalSlot{}
}

func journalEquityDay(market string, segments []string, step time.Duration, at time.Time, endpoints []journalSlot) []journalSlot {
	if step == 24*time.Hour {
		segments = []string{""}
	}
	var slots, ordinary []journalSlot
	for _, segment := range segments {
		for _, span := range chartseries.EquityChartSlots(market, segment, step, at) {
			candidate := journalSlot{span, segment}
			if slices.ContainsFunc(endpoints, func(slot journalSlot) bool {
				return segment == slot.segment && span.From.Equal(slot.From)
			}) {
				// Entry and exit candles may overlap across venues.
				slots = append(slots, candidate)
			} else {
				ordinary = append(ordinary, candidate)
			}
		}
	}
	for _, candidate := range ordinary {
		if !slices.ContainsFunc(slots, func(slot journalSlot) bool {
			return candidate.From.Before(slot.Until) && slot.From.Before(candidate.Until)
		}) {
			slots = append(slots, candidate)
		}
	}
	slices.SortFunc(slots, func(a, b journalSlot) int { return a.From.Compare(b.From) })
	return slots
}

// Search the exchange calendar for the requested number of actual slots.
// Starting one day on the other side of at covers local dates near UTC midnight.
func journalEquityBound(market string, segments []string, step time.Duration, at time.Time, count, direction int, entry journalSlot) time.Time {
	anchor := at.UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	for i := -1; i < 180; i++ {
		slots := journalEquityDay(market, segments, step, anchor.AddDate(0, 0, direction*i), []journalSlot{entry})
		if direction < 0 {
			slices.Reverse(slots)
		}
		for _, slot := range slots {
			if direction < 0 && slot.Until.After(at) || direction > 0 && slot.From.Before(at) {
				continue
			}
			count--
			if count == 0 {
				if direction < 0 {
					return slot.From
				}
				return slot.Until
			}
		}
	}
	return at.AddDate(0, 0, direction*180)
}

func journalChartWindow(entry predictions.TradeJournalEntry, tf string, now time.Time) (chartseries.Request, time.Time) {
	step := journalChartStep(tf)
	market := retroMarket(entry.Market)
	symbol := strings.ToUpper(strings.TrimSpace(entry.Symbol))
	from := entry.OpenedAt.UTC().Truncate(step).Add(-(journalChartBefore + 1) * step)
	until, tradeEnd := now, now
	if entry.ClosedAt != nil && entry.ClosedAt.Before(now) {
		tradeEnd = *entry.ClosedAt
	}
	var segments []string
	var entrySlot journalSlot
	equity := market == "kr" || market == "us"
	switch entry.Market {
	case "binance":
		market = "binance"
	case "upbit":
		if !strings.Contains(symbol, "-") {
			symbol = "KRW-" + symbol
		}
	case "kr", "us":
		segments = journalEquitySegments(market, entry.OpenedAt, tradeEnd)
		entrySlot = journalEquityEndpoint(market, step, entry.OpenedAt)
		from = journalEquityBound(market, segments, step, entry.OpenedAt, journalChartBefore, -1, entrySlot)
		if entry.Market == "us" {
			symbol = strings.NewReplacer("-", ".", "/", ".").Replace(symbol)
		}
	}
	if tradeEnd.Before(now) {
		end := tradeEnd.Add((journalChartAfter + 1) * step)
		if equity {
			end = journalEquityBound(market, segments, step, tradeEnd, journalChartAfter, 1, entrySlot)
		}
		if end.Before(until) {
			until = end
		}
	}
	return chartseries.Request{Market: market, Symbol: symbol, TF: tf,
		From: from, Until: until, AsOf: now}, tradeEnd
}

func (s server) journalStoredBars(ctx context.Context, q chartseries.Request) ([]chartseries.Bar, error) {
	if s.chart == nil {
		return nil, fmt.Errorf("stored chart source unavailable")
	}
	read := s.chart.ReadChart
	if stored, ok := s.chart.(interface {
		ReadStoredChart(context.Context, chartseries.Request) (chartseries.Result, error)
	}); ok {
		read = stored.ReadStoredChart
	}
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var bars []chartseries.Bar
	for from := q.From; from.Before(q.Until); {
		request := q
		request.From = from
		if q.TF != "1d" {
			// Stay below the stored minute reader's row limit, including when
			// a symbol has multiple venue rows for the same minute.
			request.Until = from.Add(7 * 24 * time.Hour)
			if request.Until.After(q.Until) {
				request.Until = q.Until
			}
		}
		result, err := read(ctx, request)
		if err != nil {
			return bars, err
		}
		for _, b := range result.Bars {
			if !b.At.Before(request.From) && b.At.Before(request.Until) &&
				b.End.After(b.At) && !b.End.After(q.Until) {
				bars = append(bars, b)
			}
		}
		from = request.Until
	}
	return bars, nil
}

func journalPlotBars(q chartseries.Request, bars []chartseries.Bar, segments []string, opened, end time.Time, endpoints []journalSlot) []chartseries.Bar {
	if q.Market != "kr" && q.Market != "us" || q.TF == "1d" {
		plot := chartPlotBars(q, bars, true)
		if q.Market == "kr" && q.TF == "1d" {
			plot = slices.CompactFunc(plot, func(a, b chartseries.Bar) bool {
				return chartseries.EquityChartDate(q.Market, a.At) == chartseries.EquityChartDate(q.Market, b.At)
			})
		}
		return plot
	}
	slices.SortFunc(bars, func(a, b chartseries.Bar) int {
		if n := a.At.Compare(b.At); n != 0 {
			return n
		}
		return strings.Compare(a.Venue, b.Venue)
	})
	if len(bars) == 0 {
		return nil
	}
	type key struct {
		start   int64
		segment string
	}
	starts := map[key]bool{}
	journalSlots(q.Market, segments, journalChartStep(q.TF), bars[0].At, bars[len(bars)-1].End, q.Until, endpoints, func(slot journalSlot) bool {
		starts[key{slot.From.Unix(), slot.segment}] = true
		return true
	})
	bars = slices.DeleteFunc(bars, func(b chartseries.Bar) bool {
		return !starts[key{b.At.Unix(), b.Segment}]
	})
	type venueChoice struct {
		venue string
		rank  int
	}
	venues := map[string]venueChoice{}
	for _, b := range bars {
		if !b.HasPrices() {
			continue
		}
		rank := 1
		switch {
		case !opened.Before(b.At) && opened.Before(b.End):
			rank = 3
		case end.After(b.At) && !end.After(b.End):
			rank = 2
		}
		if rank > venues[b.Segment].rank {
			venues[b.Segment] = venueChoice{b.Venue, rank}
		}
	}
	bars = slices.DeleteFunc(bars, func(b chartseries.Bar) bool { return b.Venue != venues[b.Segment].venue })
	return slices.CompactFunc(bars, func(a, b chartseries.Bar) bool { return a.At.Equal(b.At) })
}

// journalSlots visits scheduled candles intersecting the interval that are
// closed by cutoff. Return false from visit to stop at the first missing slot.
func journalSlots(market string, segments []string, step time.Duration, from, until, cutoff time.Time, endpoints []journalSlot, visit func(journalSlot) bool) {
	if market == "crypto" {
		for start := from.UTC().Truncate(step); start.Before(until); start = start.Add(step) {
			end := start.Add(step)
			if end.After(cutoff) || !visit(journalSlot{Span: chartseries.Span{From: start, Until: end}}) {
				return
			}
		}
		return
	}
	day := from.UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	for ; day.Before(until.Add(24 * time.Hour)); day = day.AddDate(0, 0, 1) {
		for _, slot := range journalEquityDay(market, segments, step, day, endpoints) {
			if slot.From.Before(until) && slot.Until.After(from) && !slot.Until.After(cutoff) && !visit(slot) {
				return
			}
		}
	}
}

func journalStoredEndpoints(bars []chartseries.Bar, segments []string, entry, exit journalSlot, opened, closed time.Time) ([]journalSlot, journalSlot) {
	matches := func(b chartseries.Bar, slot journalSlot) bool {
		return b.Segment == slot.segment && b.At.Equal(slot.From) && b.HasPrices()
	}
	var endpoints []journalSlot
	for _, b := range bars {
		if !matches(b, entry) || !b.End.After(opened) {
			continue
		}
		if len(endpoints) == 0 {
			endpoints = append(endpoints, entry)
		}
		if !exit.From.IsZero() && b.At.Before(closed) && !closed.After(b.End) && (b.Expected == 0 || b.Complete) {
			return endpoints, entry
		}
	}
	if exit.From.IsZero() {
		return endpoints, exit
	}
	if slices.ContainsFunc(bars, func(b chartseries.Bar) bool { return matches(b, exit) && !closed.After(b.End) }) {
		return append(endpoints, exit), exit
	}
	// The expected venue may have a gap where another selected session
	// provides a stored candle covering the exit.
	for _, segment := range segments {
		for _, b := range bars {
			if b.Segment == segment && b.At.Before(closed) && !closed.After(b.End) && b.HasPrices() {
				exit = journalSlot{chartseries.Span{From: b.At, Until: b.End}, segment}
				return append(endpoints, exit), exit
			}
		}
	}
	return endpoints, exit
}

func journalBandPrice(raw string) (float64, bool) {
	price, err := strconv.ParseFloat(raw, 64)
	return price, err == nil && price > 0 && !math.IsInf(price, 0)
}

func (s server) journalChart(ctx context.Context, owner string, entry predictions.TradeJournalEntry, tf string, now time.Time) journalChartView {
	if !slices.Contains(journalChartFrames, tf) {
		tf = "1h"
	}
	view := journalChartView{TF: tf, Frames: journalChartFrames}
	if _, ok := journalBandPrice(entry.EntryPrice); !ok || entry.OpenedAt.IsZero() ||
		entry.Symbol == "" || !slices.Contains(predictions.TradeJournalMarkets, entry.Market) {
		view.Notes = []string{"시장·종목·진입 시각·진입가를 입력하면 차트가 표시됩니다."}
		return view
	}
	if entry.OpenedAt.After(now) || entry.ClosedAt != nil && entry.ClosedAt.Before(entry.OpenedAt) {
		view.Notes = []string{"진입·청산 시각을 확인하세요."}
		return view
	}
	q, tradeEnd := journalChartWindow(entry, tf, now)
	bars, err := s.journalStoredBars(ctx, q)
	if err != nil {
		view.Notes = append(view.Notes, "선택한 봉 단위의 저장 자료를 모두 불러오지 못했습니다.")
	}
	chartMarket := retroMarket(entry.Market)
	var segments []string
	var entrySlot journalSlot
	step := journalChartStep(tf)
	equity := chartMarket == "kr" || chartMarket == "us"
	if equity {
		segments = journalEquitySegments(chartMarket, entry.OpenedAt, tradeEnd)
		entrySlot = journalEquityEndpoint(chartMarket, step, entry.OpenedAt)
	}
	var exitSlot journalSlot
	if equity && entry.ClosedAt != nil && !entry.ClosedAt.After(now) {
		exitSlot = journalEquityEndpoint(chartMarket, step, tradeEnd.Add(-time.Nanosecond))
	}
	plottedEndpoints, exitSlot := journalStoredEndpoints(bars, segments, entrySlot, exitSlot, entry.OpenedAt, tradeEnd)
	// Check the exit against stored evidence before chart overlap filtering.
	exitMissing := !exitSlot.Until.IsZero() && !exitSlot.Until.After(q.Until) &&
		!slices.ContainsFunc(bars, func(b chartseries.Bar) bool {
			return b.Segment == exitSlot.segment && b.At.Equal(exitSlot.From) && b.At.Before(tradeEnd) &&
				!b.End.Before(tradeEnd) && b.HasPrices() && (b.Expected == 0 || b.Complete)
		})
	bars = journalPlotBars(q, bars, segments, entry.OpenedAt, tradeEnd, plottedEndpoints)
	var before, during, after []chartseries.Bar
	for _, b := range bars {
		start := b.At
		if equity && tf == "1d" {
			slot := chartseries.EquityChartSlots(chartMarket, "", 24*time.Hour, b.At)
			if len(slot) != 0 {
				start = slot[0].From
			}
		}
		switch {
		case !b.End.After(entry.OpenedAt):
			before = append(before, b)
		case entry.ClosedAt != nil && !start.Before(tradeEnd):
			after = append(after, b)
		default:
			during = append(during, b)
		}
	}
	before = before[max(0, len(before)-journalChartBefore):]
	after = after[:min(len(after), journalChartAfter)]
	bars = slices.Concat(before, during, after)
	usable := func(b chartseries.Bar) bool {
		return b.HasPrices() && (b.Expected == 0 || b.Complete)
	}
	type slotIdentity struct {
		at      int64
		segment string
	}
	slotKey := func(at time.Time, segment string) slotIdentity {
		if equity && tf == "1d" {
			return slotIdentity{at: chartseries.EquityChartDate(chartMarket, at)}
		}
		if !equity {
			segment = ""
		}
		return slotIdentity{at.Unix(), segment}
	}
	expectedEndpoints := []journalSlot{entrySlot, exitSlot}
	missingSlots := func(group []chartseries.Bar, from, until, cutoff time.Time, afterClose bool) bool {
		seen := make(map[slotIdentity]bool, len(group))
		for _, b := range group {
			seen[slotKey(b.At, b.Segment)] = usable(b)
		}
		missing := false
		expected := 0
		journalSlots(chartMarket, segments, step, from, until, cutoff, expectedEndpoints, func(slot journalSlot) bool {
			if afterClose && slot.From.Before(from) {
				return true
			}
			expected++
			missing = !seen[slotKey(slot.From, slot.segment)]
			return !missing && (!afterClose || expected < journalChartAfter)
		})
		return missing
	}
	if len(before) < journalChartBefore || missingSlots(before, before[0].At, entry.OpenedAt, entry.OpenedAt, false) {
		view.Notes = append(view.Notes, "진입 전 봉 자료가 부족합니다.")
	}
	// The entry candle belongs to the trade, even when it starts before entry.
	duringMissing := missingSlots(during, entry.OpenedAt, tradeEnd, q.Until, false)
	if len(bars) == 0 || duringMissing || exitMissing {
		view.Notes = append(view.Notes, "진입부터 청산 또는 현재까지 봉 자료가 일부 또는 전부 없습니다.")
	}
	if entry.ClosedAt != nil && tradeEnd.Before(now) && missingSlots(after, tradeEnd, q.Until, q.Until, true) {
		view.Notes = append(view.Notes, "청산 후 봉 자료가 부족합니다.")
	}
	bars = slices.DeleteFunc(bars, func(b chartseries.Bar) bool {
		for _, raw := range []string{b.Open, b.High, b.Low, b.Close} {
			if _, ok := journalBandPrice(raw); !ok {
				return true
			}
		}
		return false
	})
	if len(bars) == 0 {
		return view
	}
	var zone *predictions.TopDownPracticeRow
	if entry.Source == "practice" {
		zone = s.journalChartZone(ctx, owner, entry)
		if zone == nil {
			view.Notes = append(view.Notes, "원본 연습 기록의 구간을 불러오지 못했습니다.")
		}
	}
	view.Plot = buildJournalChart(bars, entry, tradeEnd, zone, q.Until)
	return view
}

func (s server) journalChartZone(ctx context.Context, owner string, entry predictions.TradeJournalEntry) *predictions.TopDownPracticeRow {
	reader, ok := s.practice.(ownedTopDownReader)
	if !ok {
		return nil
	}
	rows, err := reader.ListOwnedTopDownPractice(ctx, owner)
	if err != nil {
		return nil
	}
	for _, row := range rows {
		if strconv.FormatInt(row.ID, 10) == entry.SourceRef && row.Market == entry.Market &&
			strings.EqualFold(row.Symbol, entry.Symbol) {
			return &row
		}
	}
	return nil
}

func buildJournalChart(bars []chartseries.Bar, entry predictions.TradeJournalEntry, tradeEnd time.Time, zone *predictions.TopDownPracticeRow, cutoff time.Time) *journalChartPlot {
	type level struct{ class, label, raw string }
	levels := []level{{"stop", "최초 손절가", entry.InitialStop}}
	for i, target := range entry.Targets {
		levels = append(levels, level{"target", fmt.Sprintf("목표 %d", i+1), target})
	}
	for i, tp := range entry.TPLevels {
		levels = append(levels, level{"tp", fmt.Sprintf("분할 청산 %d (%s)", i+1, tp.Weight), tp.Price})
	}
	low, high := math.Inf(1), math.Inf(-1)
	include := func(raw string) {
		if price, ok := journalBandPrice(raw); ok {
			low, high = min(low, price), max(high, price)
		}
	}
	for _, b := range bars {
		include(b.Low)
		include(b.High)
	}
	for _, l := range levels {
		include(l.raw)
	}
	include(entry.EntryPrice)
	closed := entry.ClosedAt != nil && !entry.ClosedAt.After(cutoff)
	if closed {
		include(entry.ExitPrice)
	}
	if zone != nil {
		include(zone.ZoneBottom)
		include(zone.ZoneTop)
	}
	padding := max((high-low)*0.05, high*0.0001)
	low, high = low-padding, high+padding
	from := bars[0].At
	if entry.OpenedAt.Before(from) {
		from = entry.OpenedAt
	}
	until := bars[len(bars)-1].End
	if until.Before(tradeEnd) {
		until = tradeEnd
	}
	x := func(at time.Time) float64 { return 20 + 712*float64(at.Sub(from))/float64(until.Sub(from)) }
	y := func(price float64) float64 { return 20 + 255*(high-price)/(high-low) }
	plot := &journalChartPlot{}
	band := func(class, label, a, b string, start, end time.Time) {
		p, pOK := journalBandPrice(a)
		q, qOK := journalBandPrice(b)
		if pOK && qOK && end.After(start) {
			plot.Bands = append(plot.Bands, journalChartBand{x(start), y(max(p, q)), x(end) - x(start), math.Abs(y(p) - y(q)), class, label})
		}
	}
	if zone != nil {
		// Extend the original price zone through the trade from the first
		// visible time after it was identified.
		start := zone.ZoneStartAt
		if start.Before(from) {
			start = from
		}
		band("zone", "연습 구간", zone.ZoneTop, zone.ZoneBottom, start, tradeEnd)
	}
	band("risk", "위험 구간", entry.EntryPrice, entry.InitialStop, entry.OpenedAt, tradeEnd)
	if len(entry.Targets) > 0 {
		band("reward", "첫 목표 구간", entry.EntryPrice, entry.Targets[0], entry.OpenedAt, tradeEnd)
	}
	for _, b := range bars {
		o, _ := journalBandPrice(b.Open)
		h, _ := journalBandPrice(b.High)
		l, _ := journalBandPrice(b.Low)
		c, _ := journalBandPrice(b.Close)
		class := "down"
		if c >= o {
			class = "up"
		}
		w := min(12, (x(b.End)-x(b.At))*0.7)
		center := (x(b.At) + x(b.End)) / 2
		plot.Candles = append(plot.Candles, journalCandle{center, -w / 2, w, y(h), y(l), y(max(o, c)), max(0.7, math.Abs(y(o)-y(c))), class,
			fmt.Sprintf("%s · 시 %s 고 %s 저 %s 종 %s", practiceTime(b.At), b.Open, b.High, b.Low, b.Close)})
	}
	for _, l := range levels {
		if price, ok := journalBandPrice(l.raw); ok {
			plot.Levels = append(plot.Levels, journalChartMark{Y: y(price), Class: l.class, Label: l.label + " " + l.raw})
		}
	}
	mark := func(class, label, raw string, at time.Time) {
		if price, ok := journalBandPrice(raw); ok {
			plot.Markers = append(plot.Markers, journalChartMark{x(at), y(price), class, label + " " + raw + " · " + practiceTime(at)})
		}
	}
	mark("entry", "진입", entry.EntryPrice, entry.OpenedAt)
	if closed {
		mark("exit", "청산", entry.ExitPrice, *entry.ClosedAt)
	}
	for i := range 5 {
		price := high - (high-low)*float64(i)/4
		plot.Prices = append(plot.Prices, journalChartMark{Y: y(price), Label: strconv.FormatFloat(price, 'g', 5, 64)})
		at := from.Add(until.Sub(from) / 4 * time.Duration(i))
		plot.Ticks = append(plot.Ticks, journalChartMark{X: x(at), Label: at.In(kst).Format("01-02 15:04")})
	}
	return plot
}

func (s server) journalChartPreview(w http.ResponseWriter, r *http.Request) {
	owner, ok := s.journalOwner(w, r)
	if !ok {
		return
	}
	if !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "same-origin")
	r.Body = http.MaxBytesReader(w, r.Body, maxJournalForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	ref, ok := parsePendingKey(r.PostForm.Get("pending"))
	if !ok {
		http.NotFound(w, r)
		return
	}
	entry, _, err := journalEntryFromValues(r.PostForm)
	if err != nil {
		entry.OpenedAt = time.Time{}
	}
	entry.Source, entry.SourceRef = ref.Source, ref.Ref
	view := s.journalChart(r.Context(), owner, entry, r.PostForm.Get("tf"), nowFunc())
	s.render(w, r, "journal-chart", view, http.StatusOK)
}
