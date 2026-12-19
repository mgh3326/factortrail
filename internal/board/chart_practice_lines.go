package board

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// practiceLineAsLineRow converts a stored practice line into the chart line
// shape the drawer already understands, marking its cursor time.
func practiceLineAsLineRow(row predictions.PracticeLineRow) predictions.LineRow {
	cursor := row.CursorAt
	return predictions.LineRow{
		ID: row.ID, CreatedAt: row.CreatedAt, PracticeCursorAt: &cursor,
		Symbol: row.Symbol, TF: row.TF, Kind: row.Kind, Anchors: row.Anchors, Label: row.Label, RetiredAt: row.RetiredAt,
	}
}

// practiceLineItems lists the practice lines visible at the cursor for the
// practice page. Live and replay lines stay chart boundaries only.
func practiceLineItems(rows []predictions.LineRow, tf string) []chartLineItem {
	var items []chartLineItem
	for _, row := range rows {
		if row.PracticeCursorAt == nil {
			continue
		}
		item := chartLineItem{
			ID: row.ID, Title: drawnTitle(row),
			Saved: practiceTime(*row.PracticeCursorAt) + " 커서에서 그림",
		}
		currency := lineCurrency(row.Symbol)
		for _, a := range row.Anchors {
			item.Anchors = append(item.Anchors, chartTime(a.At, tf)+" KST · "+displayNumber(a.Price, currency, displayPrice))
		}
		items = append(items, item)
	}
	return items
}

// practiceDraw saves or retires a practice line for the chartPractice post.
func (s server) practiceDraw(w http.ResponseWriter, r *http.Request, v *chartView, cursor chartBar) int {
	p := v.Practice
	if !p.CanDraw || p.Cursor == "" || p.Cursor != r.URL.Query().Get("cursor") {
		p.LineErr = "마감 봉과 연습 커서를 확인하세요."
		return http.StatusUnprocessableEntity
	}
	if form(r, "draw") == "retire" {
		return s.retirePracticeLine(w, r, v, cursor)
	}
	line := predictions.PracticeLine{
		Symbol: chartLineSymbol(v.Market, v.Symbol), TF: v.TF,
		Kind: form(r, "kind"), Label: strings.TrimSpace(form(r, "label")),
	}
	if line.Kind != predictions.KindHorizontal && line.Kind != predictions.KindBox {
		p.LineErr = "연습에서는 수평선이나 박스만 그릴 수 있습니다."
		return http.StatusUnprocessableEntity
	}
	count := predictions.PracticeLineAnchorCount(line.Kind)
	for i := 1; i <= 3; i++ {
		ts, ps := strings.TrimSpace(r.PostFormValue("t"+strconv.Itoa(i))), strings.TrimSpace(r.PostFormValue("p"+strconv.Itoa(i)))
		if i > count {
			if ts != "" || ps != "" {
				p.LineErr = "이 종류에는 점 " + strconv.Itoa(count) + "개만 필요합니다."
				return http.StatusUnprocessableEntity
			}
			continue
		}
		sec, err := strconv.ParseInt(ts, 10, 64)
		if err != nil || ts == "" || sec <= 0 {
			p.LineErr = "점 " + strconv.Itoa(i) + "의 시각을 읽을 수 없습니다. 차트를 다시 클릭해 주세요."
			return http.StatusUnprocessableEntity
		}
		line.Anchors = append(line.Anchors, predictions.Anchor{At: time.Unix(sec, 0).UTC(), Price: ps})
	}
	at := cursor.At.UTC()
	if !at.Before(nowFunc()) {
		p.LineErr = "연습 커서 시각은 지금보다 이전이어야 합니다."
		return http.StatusUnprocessableEntity
	}
	line.CursorAt = at
	_, err := s.lines.InsertPracticeLine(r.Context(), line)
	if err != nil {
		var rejected *predictions.Rejected
		switch {
		case errors.Is(err, predictions.ErrInvalid):
			p.LineErr = "선을 저장하지 않았습니다 · 점의 시각·가격이나 이름이 규칙에 맞지 않습니다(" + invalidLineText(err) + ")"
			return http.StatusUnprocessableEntity
		case errors.As(err, &rejected):
			p.LineErr = "선을 저장하지 않았습니다 · DB가 거부했습니다(" + strings.TrimPrefix(rejected.Constraint, "chart_lines_") + ")"
			return http.StatusUnprocessableEntity
		default:
			p.LineErr = "선을 저장하지 못했습니다. 잠시 후 다시 시도해 주세요."
			return http.StatusServiceUnavailable
		}
	}
	http.Redirect(w, r, practiceURL(v.Market, v.Symbol, v.TF, p.Cursor, 0), http.StatusSeeOther)
	return http.StatusSeeOther
}

func (s server) retirePracticeLine(w http.ResponseWriter, r *http.Request, v *chartView, cursor chartBar) int {
	p := v.Practice
	id, err := strconv.ParseInt(form(r, "id"), 10, 64)
	if err != nil || id <= 0 {
		p.LineErr = "선 번호를 읽을 수 없습니다."
		return http.StatusNotFound
	}
	row, err := s.lines.GetPracticeLine(r.Context(), id)
	if err != nil {
		if errors.Is(err, predictions.ErrLineNotFound) {
			p.LineErr = "선 #" + strconv.FormatInt(id, 10) + "을 이 연습에서 찾을 수 없습니다."
			return http.StatusNotFound
		}
		p.LineErr = "선을 해제하지 못했습니다. 잠시 후 다시 시도해 주세요."
		return http.StatusServiceUnavailable
	}
	visible := row.Symbol == chartLineSymbol(v.Market, v.Symbol) && row.TF == v.TF &&
		row.CursorAt.Before(cursor.End) && anchorsThrough(row.Anchors, cursor.At)
	if !visible {
		p.LineErr = "선 #" + strconv.FormatInt(id, 10) + "을 이 연습에서 찾을 수 없습니다."
		return http.StatusNotFound
	}
	if row.RetiredAt != nil {
		p.LineErr = "선 #" + strconv.FormatInt(id, 10) + "은 이미 해제되어 있습니다."
		return http.StatusConflict
	}
	switch _, err := s.lines.RetirePracticeLine(r.Context(), id); {
	case err == nil:
		http.Redirect(w, r, practiceURL(v.Market, v.Symbol, v.TF, p.Cursor, 0), http.StatusSeeOther)
		return http.StatusSeeOther
	case errors.Is(err, predictions.ErrLineRetired):
		p.LineErr = "선 #" + strconv.FormatInt(id, 10) + "은 이미 해제되어 있습니다."
		return http.StatusConflict
	case errors.Is(err, predictions.ErrLineNotFound):
		p.LineErr = "선 #" + strconv.FormatInt(id, 10) + "을 찾을 수 없습니다."
		return http.StatusNotFound
	default:
		p.LineErr = "선을 해제하지 못했습니다. 잠시 후 다시 시도해 주세요."
		return http.StatusServiceUnavailable
	}
}

func anchorsThrough(anchors []predictions.Anchor, at time.Time) bool {
	for _, anchor := range anchors {
		if anchor.At.After(at) {
			return false
		}
	}
	return true
}
