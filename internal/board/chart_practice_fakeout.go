package board

import (
	"context"
	"fmt"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const fakeoutDefaultRetestBars = 3

type fakeoutView struct {
	cutoff                                                        time.Time
	Boundaries                                                    []predictions.PracticeBoundary
	Boundary, Direction, Entry, RetestBars, Target, Target2, Note string
	BreakEven, Submitted                                          bool
	Stop, Reference                                               string
}

func (v fakeoutView) ObservationBars() int { return predictions.PracticeMaxDeadline }

func (v *fakeoutView) addBoundary(key, kind, edge, label string, created, cutoff time.Time, price *big.Rat) {
	// An overlay first formed by the signal close cannot be used to explain it.
	if created.IsZero() || !created.Before(cutoff) || price == nil || price.Sign() <= 0 {
		return
	}
	v.Boundaries = append(v.Boundaries, predictions.PracticeBoundary{
		Key: key, Kind: kind, Edge: edge, Label: label, Price: price.RatString(), CreatedAt: created,
	})
}

func (v *fakeoutView) addBox(kind, label string, at, formed int64, prices zoneEdges, cursor chartBar) {
	created := time.Unix(formed, 0)
	for _, edge := range []struct {
		key, label string
		price      *big.Rat
	}{{"upper", "상단", prices.top}, {"lower", "하단", prices.bottom}} {
		v.addBoundary(fmt.Sprintf("%s:%d:%s", kind, at, edge.key), kind, edge.key,
			label+" "+chartTime(time.Unix(at, 0), "1h")+" "+edge.label+" · "+exactDecimal(edge.price),
			created, cursor.End, edge.price)
	}
}

func (v *fakeoutView) addLine(row predictions.LineRow, line drawnLine, signalSlot int, cutoff, created time.Time) {
	price := line.Line.At(signalSlot)
	label := drawnTitle(row)
	switch line.Role {
	case "upper":
		label += " 상단"
	case "lower":
		label += " 하단"
	}
	prefix := "line"
	if row.PracticeCursorAt != nil {
		prefix = "practice-line"
	}
	v.addBoundary(fmt.Sprintf("%s:%d:%s", prefix, row.ID, line.Role), row.Kind, line.Role,
		label+" · "+exactDecimal(price), created, cutoff, price)
}

func fakeoutCompare(direction string, price, ref *big.Rat) int {
	if direction == "bear" {
		return ref.Cmp(price)
	}
	return price.Cmp(ref)
}

func fakeoutFormPrice(value string) (*big.Rat, bool) {
	if len(value) > 64 || strings.Trim(value, "0123456789.") != "" {
		return nil, false
	}
	price, ok := exactPrice(value)
	return price, ok && price.Sign() > 0
}

func (v *fakeoutView) form(r *http.Request, market, symbol, tf string, cursor chartBar, data *chartData, pivots []chartseries.Pivot) (predictions.PracticeRow, bool) {
	v.Submitted = true
	v.Boundary, v.Direction, v.Entry = form(r, "boundary"), form(r, "direction"), form(r, "fakeout_entry")
	v.RetestBars, v.Target, v.Target2 = form(r, "retest_bars"), form(r, "tp1"), form(r, "tp2")
	v.Note, v.BreakEven = form(r, "note"), form(r, "break_even") == "1"
	row := predictions.PracticeRow{Kind: predictions.PracticeFakeout, Market: market, Symbol: symbol, TF: tf,
		CursorAt: cursor.At, Direction: v.Direction, Note: v.Note, Deadline: predictions.PracticeMaxDeadline}
	if data == nil || !cursor.Known || cursor.Partial || cursor.End.IsZero() ||
		(v.Direction != "bull" && v.Direction != "bear") ||
		!utf8.ValidString(v.Note) || utf8.RuneCountInString(v.Note) > 500 {
		return row, false
	}
	var selected predictions.PracticeBoundary
	for _, boundary := range v.Boundaries {
		if boundary.Key == v.Boundary {
			selected = boundary
			break
		}
	}
	boundary, ok := new(big.Rat).SetString(selected.Price)
	if !ok || !selected.CreatedAt.Before(cursor.End) {
		return row, false
	}
	closePrice, stop, ok := fakeoutSignal(cursor, v.Direction, boundary, obTick(data.Decimals))
	if !ok {
		return row, false
	}
	plan := &predictions.PracticeFakeoutPlan{Boundary: selected, BreakEven: v.BreakEven}
	ref := closePrice
	switch v.Entry {
	case "", "next_open":
	case "retest_limit":
		if v.RetestBars == "" {
			v.RetestBars = strconv.Itoa(fakeoutDefaultRetestBars)
		}
		bars, err := strconv.Atoi(v.RetestBars)
		if err != nil || bars < 1 || bars > predictions.PracticeMaxDeadline {
			return row, false
		}
		plan.RetestBars = bars
		ref = boundary
	default:
		return row, false
	}
	v.Stop, v.Reference = exactDecimal(stop), exactDecimal(ref)
	if v.Target == "" {
		v.Target = exactDecimal(fakeoutSuggestedTarget(v.Direction, ref, cursor, data, pivots))
	}
	tp1, ok := fakeoutFormPrice(v.Target)
	if !ok || fakeoutCompare(v.Direction, tp1, ref) <= 0 {
		return row, false
	}
	if v.Target2 != "" {
		tp2, ok := fakeoutFormPrice(v.Target2)
		if !ok || fakeoutCompare(v.Direction, tp2, tp1) <= 0 {
			return row, false
		}
		plan.Target2 = exactDecimal(tp2)
	}
	row.Stop, row.Target, row.Fakeout = exactDecimal(stop), exactDecimal(tp1), plan
	return row, true
}

func fakeoutSignal(cursor chartBar, direction string, boundary, tick *big.Rat) (closePrice, stop *big.Rat, ok bool) {
	wickText := cursor.LowS
	if direction == "bear" {
		wickText = cursor.HighS
	}
	wick, wickOK := exactPrice(wickText)
	closePrice, closeOK := exactPrice(cursor.CloseS)
	if !wickOK || !closeOK || fakeoutCompare(direction, wick, boundary) >= 0 || fakeoutCompare(direction, closePrice, boundary) <= 0 {
		return nil, nil, false
	}
	stop = new(big.Rat).Sub(wick, tick)
	if direction == "bear" {
		stop.Add(wick, tick)
	}
	return closePrice, stop, stop.Sign() > 0
}

func fakeoutSuggestedTarget(direction string, ref *big.Rat, cursor chartBar, data *chartData, pivots []chartseries.Pivot) *big.Rat {
	var nearest *big.Rat
	consider := func(price *big.Rat) {
		if price != nil && fakeoutCompare(direction, price, ref) > 0 &&
			(nearest == nil || fakeoutCompare(direction, price, nearest) < 0) {
			nearest = price
		}
	}
	for _, pivot := range pivots {
		if !pivot.ConfirmedAt.IsZero() && !pivot.ConfirmedAt.After(cursor.End) && ((pivot.Kind == "high") == (direction == "bull")) {
			price, _ := exactPrice(pivot.Price)
			consider(price)
		}
	}
	bull := direction == "bull"
	for i, ob := range data.OB {
		if ob.Bull != bull && ob.EndT == 0 {
			edge := data.obEdges[i]
			if bull {
				consider(edge.bottom)
			} else {
				consider(edge.top)
			}
		}
	}
	for i, fvg := range data.FVG {
		if fvg.Bull != bull && fvg.FlipT == nil {
			edge := data.fvgEdges[i]
			if bull {
				consider(edge.bottom)
			} else {
				consider(edge.top)
			}
		}
	}
	return nearest
}

func (s server) practiceLines(ctx context.Context, v *chartView, cursor chartBar) []predictions.LineRow {
	symbol := chartLineSymbol(v.Market, v.Symbol)
	if s.lines == nil || symbol == "" {
		return nil
	}
	rows, err := s.lines.ListLines(ctx, predictions.LineFilter{Symbol: symbol, TF: v.TF, Mode: predictions.LineModeAll, AsOf: &cursor.End, AnchorsThrough: &cursor.At, Limit: predictions.MaxListLimit})
	if err != nil {
		v.Notes = append(v.Notes, "그린 선을 불러오지 못했습니다.")
		return nil
	}
	practice, err := s.lines.ListPracticeLines(ctx, predictions.PracticeLineFilter{Symbol: symbol, TF: v.TF, AsOf: &cursor.End, AnchorsThrough: &cursor.At, Limit: predictions.MaxListLimit})
	if err != nil {
		v.Notes = append(v.Notes, "연습에 그린 선을 불러오지 못했습니다.")
		return rows
	}
	for _, row := range practice {
		rows = append(rows, practiceLineAsLineRow(row))
	}
	return rows
}

func (s server) saveFakeout(w http.ResponseWriter, r *http.Request, v *chartView, cursor chartBar, pivots []chartseries.Pivot) int {
	p := v.Practice
	row, valid := p.Fakeout.form(r, v.Market, v.Symbol, v.TF, cursor, v.Data, pivots)
	if !p.CanSave || p.Cursor != r.URL.Query().Get("cursor") || !valid {
		p.Message = "신호 봉 마감, 경계가 만들어진 시각, 꼬리와 종가의 위치, 목표가를 확인하세요."
		return http.StatusUnprocessableEntity
	}
	// Show the suggested target before storing a plan that uses it.
	if form(r, "fakeout_preview") != "" || form(r, "tp1") == "" {
		return http.StatusOK
	}
	if !practiceOwner(r, &row) {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return http.StatusUnauthorized
	}
	if err := s.practice.InsertPractice(r.Context(), row); err != nil {
		p.Message = "연습 기록을 저장하지 못했습니다."
		return http.StatusServiceUnavailable
	}
	http.Redirect(w, r, p.replayURL(v.Market, v.Symbol, v.TF, p.Cursor, 0), http.StatusSeeOther)
	return http.StatusSeeOther
}
