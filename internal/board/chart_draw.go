package board

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/observe"
	"github.com/mgh3326/factortrail/internal/predictionscore"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// LineSource is the saved chart lines of hk 8843: the operator draws a line,
// it is saved, listed and retired, never edited.
type LineSource interface {
	ListLines(context.Context, predictions.LineFilter) ([]predictions.LineRow, error)
	InsertLine(context.Context, predictions.Line) (predictions.LineRow, error)
	RetireLine(context.Context, int64) (predictions.LineRow, error)
	ListPracticeLines(context.Context, predictions.PracticeLineFilter) ([]predictions.PracticeLineRow, error)
	InsertPracticeLine(context.Context, predictions.PracticeLine) (predictions.PracticeLineRow, error)
	GetPracticeLine(context.Context, int64) (predictions.PracticeLineRow, error)
	RetirePracticeLine(context.Context, int64) (predictions.PracticeLineRow, error)
}

// WithChartLines lets the operator draw, save and retire lines on the symbol
// chart of the continuous (upbit and binance) markets, and judges them in the
// chart's status panel. Without it the chart has no drawing form.
func WithChartLines(src LineSource) Option {
	return func(s *server) { s.lines = src }
}

// chartLineItem is one active saved line of the list under the chart.
type chartLineItem struct {
	ID      int64
	Title   string
	Anchors []string
	Saved   string
	AsOf    string
}

// chartLineSymbol is the saved-line symbol of a board market and symbol; empty
// when lines are not offered for it. Only crypto charts are continuous, so
// only they place a line by exact time arithmetic.
func chartLineSymbol(market, symbol string) string {
	return predictionscore.BoardSymbol(market, symbol)
}

// lineCurrency is the display currency of a line symbol's prices.
func lineCurrency(sym string) string {
	if strings.HasSuffix(sym, "KRW") {
		return "KRW"
	}
	return "CRYPTO"
}

// activeLines reads the active saved lines of one chart, fills the list and
// the drawing form on the view and returns the rows. It returns nil, with a
// note when needed, if the chart has no lines.
func (s server) activeLines(ctx context.Context, v *chartView, market, symbol, tf string) []predictions.LineRow {
	sym := chartLineSymbol(market, symbol)
	if s.lines == nil || sym == "" {
		return nil
	}
	ctx, stage := observe.Start(ctx, observe.StageChartLines)
	defer stage.End()
	rows, err := s.lines.ListLines(ctx, predictions.LineFilter{Symbol: sym, TF: tf, Mode: predictions.LineModeAll, Limit: predictions.MaxListLimit})
	if err != nil {
		v.Notes = append(v.Notes, "그린 선을 불러오지 못했습니다")
		return nil
	}
	v.LineSym, v.CanDraw = sym, true
	if len(rows) == predictions.MaxListLimit {
		v.Notes = append(v.Notes, "그린 선은 최근 "+strconv.Itoa(predictions.MaxListLimit)+"개까지만 읽었습니다")
	}
	currency := lineCurrency(sym)
	for _, row := range rows {
		item := chartLineItem{ID: row.ID, Title: drawnTitle(row), Saved: chartTime(row.CreatedAt, "1h") + " KST 저장"}
		for _, a := range row.Anchors {
			item.Anchors = append(item.Anchors, chartTime(a.At, tf)+" KST · "+displayNumber(a.Price, currency, displayPrice))
		}
		if row.ReplayAsOf != nil {
			item.AsOf = "as_of " + chartTime(*row.ReplayAsOf, "1h") + " KST"
			v.ReplayLines = append(v.ReplayLines, item)
			continue
		}
		v.Lines = append(v.Lines, item)
	}
	return rows
}

const maxLineForm = 4 << 10

// chartLineRequest validates the chart identity of a line post.
func (s server) chartLineRequest(w http.ResponseWriter, r *http.Request) (market, symbol, tf string, ok bool) {
	w.Header().Set("Referrer-Policy", "same-origin")
	if s.lines == nil || !sameOrigin(r) {
		http.NotFound(w, r)
		return "", "", "", false
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxLineForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return "", "", "", false
	}
	market, symbol, tf = r.PostFormValue("market"), r.PostFormValue("symbol"), r.PostFormValue("tf")
	if tf == "" {
		tf = "1h"
	}
	if !autotrader.ValidMarket(market) || !s.chartAvailable(market) || !autotrader.ValidSymbol(symbol) || chartStep(tf) == 0 || chartLineSymbol(market, symbol) == "" {
		http.NotFound(w, r)
		return "", "", "", false
	}
	return market, symbol, tf, true
}

// chartLineAnswer re-renders the chart after a save or retire. An htmx post
// swaps the panel; a plain post goes back to the chart page.
func (s server) chartLineAnswer(w http.ResponseWriter, r *http.Request, market, symbol, tf, msg, errMsg string, status int) {
	product := normalizeChartProduct(market, r.PostFormValue("product"))
	if r.Header.Get("HX-Request") != "true" && errMsg == "" {
		http.Redirect(w, r, chartProductLink(market, product, symbol, tf), http.StatusSeeOther)
		return
	}
	view := s.chartForProduct(r.Context(), market, symbol, tf, product, nowFunc())
	view.LineMsg, view.LineErr = msg, errMsg
	s.renderChart(w, r, view, status)
}

// chartLineSave saves one drawn line. The anchors come as bar open times in
// Unix seconds and exact decimal prices; the server clock stamps the line.
func (s server) chartLineSave(w http.ResponseWriter, r *http.Request) {
	market, symbol, tf, ok := s.chartLineRequest(w, r)
	if !ok {
		return
	}
	line := predictions.Line{Symbol: chartLineSymbol(market, symbol), TF: tf, Kind: r.PostFormValue("kind"), Label: strings.TrimSpace(r.PostFormValue("label"))}
	count := predictions.AnchorCount(line.Kind)
	if count == 0 {
		s.chartLineAnswer(w, r, market, symbol, tf, "", "선 종류를 고르세요(수평선·추세선·채널).", http.StatusUnprocessableEntity)
		return
	}
	for i := 1; i <= 3; i++ {
		ts, ps := strings.TrimSpace(r.PostFormValue("t"+strconv.Itoa(i))), strings.TrimSpace(r.PostFormValue("p"+strconv.Itoa(i)))
		if i > count {
			if ts != "" || ps != "" {
				s.chartLineAnswer(w, r, market, symbol, tf, "", "이 종류에는 점 "+strconv.Itoa(count)+"개만 필요합니다.", http.StatusUnprocessableEntity)
				return
			}
			continue
		}
		sec, err := strconv.ParseInt(ts, 10, 64)
		if err != nil || ts == "" || sec <= 0 {
			s.chartLineAnswer(w, r, market, symbol, tf, "", "점 "+strconv.Itoa(i)+"의 시각을 읽을 수 없습니다. 차트를 다시 클릭해 주세요.", http.StatusUnprocessableEntity)
			return
		}
		line.Anchors = append(line.Anchors, predictions.Anchor{At: time.Unix(sec, 0).UTC(), Price: ps})
	}
	row, err := s.lines.InsertLine(r.Context(), line)
	if err != nil {
		var rejected *predictions.Rejected
		switch {
		case errors.Is(err, predictions.ErrInvalid):
			s.chartLineAnswer(w, r, market, symbol, tf, "", "선을 저장하지 않았습니다 · 점의 시각·가격이나 이름이 규칙에 맞지 않습니다("+invalidLineText(err)+")", http.StatusUnprocessableEntity)
		case errors.As(err, &rejected):
			s.chartLineAnswer(w, r, market, symbol, tf, "", "선을 저장하지 않았습니다 · DB가 거부했습니다("+strings.TrimPrefix(rejected.Constraint, "chart_lines_")+")", http.StatusUnprocessableEntity)
		default:
			s.chartLineAnswer(w, r, market, symbol, tf, "", "선을 저장하지 못했습니다. 잠시 후 다시 시도해 주세요.", http.StatusServiceUnavailable)
		}
		return
	}
	s.chartLineAnswer(w, r, market, symbol, tf, "선 #"+strconv.FormatInt(row.ID, 10)+"을 저장했습니다 · "+chartTime(row.CreatedAt, "1h")+" KST 이후 마감 봉부터 판단합니다", "", http.StatusOK)
}

// invalidLineText is the validation message of a refused line.
func invalidLineText(err error) string {
	return strings.TrimPrefix(err.Error(), predictions.ErrInvalid.Error()+": ")
}

// chartLineRetire retires one active saved line.
func (s server) chartLineRetire(w http.ResponseWriter, r *http.Request) {
	market, symbol, tf, ok := s.chartLineRequest(w, r)
	if !ok {
		return
	}
	id, err := strconv.ParseInt(r.PostFormValue("id"), 10, 64)
	if err != nil || id <= 0 {
		http.NotFound(w, r)
		return
	}
	// The id is global; only a line of this chart may be retired from it. The
	// ownership check reads the same active-only list the page shows (so every
	// line with a 해제 button passes); the list that includes retired lines is
	// only for telling "already retired" from "not here".
	sym := chartLineSymbol(market, symbol)
	owns := func(includeRetired bool) (bool, error) {
		rows, err := s.lines.ListLines(r.Context(), predictions.LineFilter{Symbol: sym, TF: tf, Mode: predictions.LineModeAll, IncludeRetired: includeRetired, Limit: predictions.MaxListLimit})
		for _, row := range rows {
			if row.ID == id {
				return true, err
			}
		}
		return false, err
	}
	found, lerr := owns(false)
	if lerr == nil && !found {
		found, lerr = owns(true)
	}
	if lerr != nil {
		s.chartLineAnswer(w, r, market, symbol, tf, "", "선을 해제하지 못했습니다. 잠시 후 다시 시도해 주세요.", http.StatusServiceUnavailable)
		return
	}
	if !found {
		s.chartLineAnswer(w, r, market, symbol, tf, "", "선 #"+strconv.FormatInt(id, 10)+"을 이 차트에서 찾을 수 없습니다.", http.StatusNotFound)
		return
	}
	_, err = s.lines.RetireLine(r.Context(), id)
	switch {
	case err == nil:
		s.chartLineAnswer(w, r, market, symbol, tf, "선 #"+strconv.FormatInt(id, 10)+"을 해제했습니다. 해제한 선은 더 이상 판단하지 않습니다.", "", http.StatusOK)
	case errors.Is(err, predictions.ErrLineRetired):
		s.chartLineAnswer(w, r, market, symbol, tf, "", "선 #"+strconv.FormatInt(id, 10)+"은 이미 해제되어 있습니다.", http.StatusConflict)
	case errors.Is(err, predictions.ErrLineNotFound):
		s.chartLineAnswer(w, r, market, symbol, tf, "", "선 #"+strconv.FormatInt(id, 10)+"을 찾을 수 없습니다.", http.StatusNotFound)
	default:
		s.chartLineAnswer(w, r, market, symbol, tf, "", "선을 해제하지 못했습니다. 잠시 후 다시 시도해 주세요.", http.StatusServiceUnavailable)
	}
}
