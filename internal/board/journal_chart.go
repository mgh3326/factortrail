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

func journalChartWindow(entry predictions.TradeJournalEntry, tf string, now time.Time) (chartseries.Request, time.Time) {
	step := journalChartStep(tf)
	market := retroMarket(entry.Market)
	symbol := strings.ToUpper(strings.TrimSpace(entry.Symbol))
	before, after := (journalChartBefore+1)*step, (journalChartAfter+1)*step
	switch entry.Market {
	case "binance":
		market = "binance"
	case "upbit":
		if !strings.Contains(symbol, "-") {
			symbol = "KRW-" + symbol
		}
	case "kr", "us":
		// Search across market closures, then trim to the requested bar counts.
		before, after = before*8, after*8
		if entry.Market == "us" {
			symbol = strings.NewReplacer("-", ".", "/", ".").Replace(symbol)
		}
	}
	until, tradeEnd := now, now
	if entry.ClosedAt != nil && entry.ClosedAt.Before(now) {
		tradeEnd = *entry.ClosedAt
		if end := tradeEnd.Add(after); end.Before(until) {
			until = end
		}
	}
	return chartseries.Request{Market: market, Symbol: symbol, TF: tf,
		From: entry.OpenedAt.UTC().Truncate(step).Add(-before), Until: until, AsOf: until}, tradeEnd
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
			return chartPlotBars(q, bars, true), err
		}
		for _, b := range result.Bars {
			if !b.At.Before(request.From) && b.At.Before(request.Until) &&
				b.End.After(b.At) && !b.End.After(q.AsOf) {
				bars = append(bars, b)
			}
		}
		from = request.Until
	}
	return chartPlotBars(q, bars, true), nil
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
	missing := func(group []chartseries.Bar, from, until time.Time, minCount int) bool {
		if len(group) < minCount {
			return true
		}
		step := journalChartStep(tf)
		gap := func(a, b time.Time) bool {
			if a.IsZero() || b.IsZero() {
				return false
			}
			if chartMarket == "crypto" {
				return !a.Add(step).After(b)
			}
			return chartseries.RegularBarsBetween(chartMarket, a, b, step) > 0
		}
		for i, b := range group {
			if !b.HasPrices() || (b.Expected > 0 && !b.Complete) ||
				i > 0 && gap(group[i-1].End, b.At) && (tf != "1d" || !chartseries.Consecutive(chartseries.Request{Market: chartMarket, TF: tf}, group[i-1], b)) {
				return true
			}
		}
		return len(group) > 0 && (gap(from, group[0].At) || gap(group[len(group)-1].End, until))
	}
	if missing(before, time.Time{}, entry.OpenedAt, journalChartBefore) {
		view.Notes = append(view.Notes, "진입 전 봉 자료가 부족합니다.")
	}
	if missing(during, entry.OpenedAt, tradeEnd, 1) {
		view.Notes = append(view.Notes, "진입부터 청산 또는 현재까지 봉 자료가 일부 또는 전부 없습니다.")
	}
	if entry.ClosedAt != nil && tradeEnd.Before(now) {
		step := journalChartStep(tf)
		first := tradeEnd.Truncate(step)
		if first.Before(tradeEnd) {
			first = first.Add(step)
		}
		expected := max(0, int(q.Until.Sub(first)/step))
		if chartMarket != "crypto" {
			expected = chartseries.RegularBarsBetween(chartMarket, tradeEnd, q.Until, step)
		}
		if missing(after, tradeEnd, time.Time{}, min(expected, journalChartAfter)) {
			view.Notes = append(view.Notes, "청산 후 봉 자료가 부족합니다.")
		}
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
