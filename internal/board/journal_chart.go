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

// Search the exchange calendar for the requested number of actual slots.
// Starting one day on the other side of at covers local dates near UTC midnight.
func journalEquityBound(market, segment string, step time.Duration, at time.Time, count, direction int) time.Time {
	anchor := at.UTC().Truncate(24 * time.Hour).Add(12 * time.Hour)
	for i := -1; i < 180; i++ {
		slots := chartseries.EquityChartSlots(market, segment, step, anchor.AddDate(0, 0, direction*i))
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
	segment := ""
	equity := market == "kr" || market == "us"
	switch entry.Market {
	case "binance":
		market = "binance"
	case "upbit":
		if !strings.Contains(symbol, "-") {
			symbol = "KRW-" + symbol
		}
	case "kr", "us":
		segment = journalEquitySegment(market, entry.OpenedAt)
		from = journalEquityBound(market, segment, step, entry.OpenedAt, journalChartBefore, -1)
		if entry.Market == "us" {
			symbol = strings.NewReplacer("-", ".", "/", ".").Replace(symbol)
		}
	}
	until, tradeEnd := now, now
	if entry.ClosedAt != nil && entry.ClosedAt.Before(now) {
		tradeEnd = *entry.ClosedAt
		end := tradeEnd.Add((journalChartAfter + 1) * step)
		if equity {
			end = journalEquityBound(market, segment, step, tradeEnd, journalChartAfter, 1)
		}
		if end.Before(until) {
			until = end
		}
	}
	return chartseries.Request{Market: market, Symbol: symbol, TF: tf,
		From: from, Until: until, AsOf: until}, tradeEnd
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
				b.End.After(b.At) && !b.End.After(q.AsOf) {
				bars = append(bars, b)
			}
		}
		from = request.Until
	}
	return bars, nil
}

func journalPlotBars(q chartseries.Request, bars []chartseries.Bar, opened time.Time) ([]chartseries.Bar, string) {
	if q.Market != "kr" && q.Market != "us" || q.TF == "1d" {
		return chartPlotBars(q, bars, true), ""
	}
	segment := journalEquitySegment(q.Market, opened)
	slices.SortFunc(bars, func(a, b chartseries.Bar) int {
		if n := a.At.Compare(b.At); n != 0 {
			return n
		}
		return strings.Compare(a.Venue, b.Venue)
	})
	venue := ""
	for _, b := range bars {
		if b.Segment != segment || !b.HasPrices() {
			continue
		}
		if venue == "" {
			venue = b.Venue
		}
		if !opened.Before(b.At) && opened.Before(b.End) {
			venue = b.Venue
			break
		}
	}
	bars = slices.DeleteFunc(bars, func(b chartseries.Bar) bool {
		return b.Venue != venue || b.Segment != segment
	})
	return slices.CompactFunc(bars, func(a, b chartseries.Bar) bool { return a.At.Equal(b.At) }), segment
}

// journalSlots visits scheduled candles intersecting the interval that are
// closed by cutoff. Return false from visit to stop at the first missing slot.
func journalSlots(market, segment string, step time.Duration, from, until, cutoff time.Time, visit func(chartseries.Span) bool) {
	if market == "crypto" {
		for start := from.UTC().Truncate(step); start.Before(until); start = start.Add(step) {
			end := start.Add(step)
			if end.After(cutoff) || !visit(chartseries.Span{From: start, Until: end}) {
				return
			}
		}
		return
	}
	day := from.UTC().Truncate(24 * time.Hour).Add(-12 * time.Hour)
	for ; day.Before(until.Add(24 * time.Hour)); day = day.AddDate(0, 0, 1) {
		for _, slot := range chartseries.EquityChartSlots(market, segment, step, day) {
			if slot.From.Before(until) && slot.Until.After(from) && !slot.Until.After(cutoff) && !visit(slot) {
				return
			}
		}
	}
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
	bars, segment := journalPlotBars(q, bars, entry.OpenedAt)
	var before, during, after []chartseries.Bar
	for _, b := range bars {
		switch {
		case !b.End.After(entry.OpenedAt):
			before = append(before, b)
		case entry.ClosedAt != nil && !b.At.Before(tradeEnd):
			after = append(after, b)
		default:
			during = append(during, b)
		}
	}
	before = before[max(0, len(before)-journalChartBefore):]
	after = after[:min(len(after), journalChartAfter)]
	bars = slices.Concat(before, during, after)
	chartMarket := retroMarket(entry.Market)
	step := journalChartStep(tf)
	usable := func(b chartseries.Bar) bool {
		return b.HasPrices() && (b.Expected == 0 || b.Complete)
	}
	missingSlots := func(group []chartseries.Bar, from, until, cutoff time.Time, afterClose bool) bool {
		seen := make(map[int64]bool, len(group))
		for _, b := range group {
			seen[b.At.Unix()] = usable(b)
		}
		missing := false
		expected := 0
		journalSlots(chartMarket, segment, step, from, until, cutoff, func(slot chartseries.Span) bool {
			if afterClose && slot.From.Before(from) {
				return true
			}
			expected++
			missing = !seen[slot.From.Unix()]
			return !missing && (!afterClose || expected < journalChartAfter)
		})
		return missing
	}
	if len(before) < journalChartBefore || missingSlots(before, before[0].At, entry.OpenedAt, entry.OpenedAt, false) {
		view.Notes = append(view.Notes, "진입 전 봉 자료가 부족합니다.")
	}
	// The entry candle belongs to the trade, even when it starts before entry.
	duringMissing := missingSlots(during, entry.OpenedAt, tradeEnd, q.AsOf, false)
	if len(bars) == 0 || duringMissing {
		view.Notes = append(view.Notes, "진입부터 청산 또는 현재까지 봉 자료가 일부 또는 전부 없습니다.")
	}
	if entry.ClosedAt != nil && tradeEnd.Before(now) && missingSlots(after, tradeEnd, q.Until, q.AsOf, true) {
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
	view.Plot = buildJournalChart(bars, entry, tradeEnd, zone, q.AsOf)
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
