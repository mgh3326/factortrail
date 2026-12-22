package board

import (
	"context"
	"errors"
	"math/big"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const maxPositionForm = 8 << 10

const positionPriceUnavailable = "현재가를 확인하지 못해 손절가·목표의 방향을 검사할 수 없습니다. 잠시 후 "

// positionForm is a validated post to the position endpoint.
type positionForm struct {
	market, product, symbol, tf, session, sym, actor, action string
}

// chartPositionAnswer re-renders the chart after an action, like the line
// forms do: an htmx post swaps the panel, a plain post goes back to the chart.
func (s server) chartPositionAnswer(w http.ResponseWriter, r *http.Request, f positionForm, msg, errMsg string, status int) {
	if r.Header.Get("HX-Request") != "true" && errMsg == "" {
		http.Redirect(w, r, chartProductLink(f.market, f.product, f.symbol, f.tf, f.session), http.StatusSeeOther)
		return
	}
	view := s.chartForProductSession(r.Context(), f.market, f.symbol, f.tf, f.session, f.product, nowFunc())
	view.PosMsg, view.PosErr = msg, errMsg
	s.renderChart(w, r, view, status)
}

// chartPositionAct records one action on a virtual position. The form carries
// prices, sizes and a position id only: the actor is the verified board login,
// the clock is the database's, and every fill is decided later from the bars.
func (s server) chartPositionAct(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Referrer-Policy", "same-origin")
	if s.positions == nil || s.chart == nil || !sameOrigin(r) {
		http.NotFound(w, r)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxPositionForm)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	f := positionForm{market: r.PostFormValue("market"), product: r.PostFormValue("product"), symbol: r.PostFormValue("symbol"), tf: r.PostFormValue("tf"), action: r.PostFormValue("action")}
	f.product = normalizeChartProduct(f.market, f.product)
	if f.product == "futures" {
		http.Error(w, "USD-M 선물 차트에서는 가상 포지션을 지원하지 않습니다.", http.StatusBadRequest)
		return
	}
	if f.tf == "" {
		f.tf = "1h"
	}
	f.session = chartSessionSegment(f.market, f.tf, r.PostFormValue("session"))
	f.sym = positionSymbol(f.market, f.symbol)
	if f.sym == "" || chartMarketStep(f.market, f.tf) == 0 || !s.chartAvailable(f.market) {
		http.NotFound(w, r)
		return
	}
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok {
		http.Error(w, "Unauthorized", http.StatusUnauthorized)
		return
	}
	if identity.Email == "" {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	f.actor = auth.PrincipalKey(identity.Email)
	fail := func(msg string, status int) { s.chartPositionAnswer(w, r, f, "", msg, status) }

	var events []predictions.PositionEvent
	var done string
	if f.action == "open" {
		if positionBinanceUnsupported(f.sym) {
			fail(positionBinanceUSDTOnly, http.StatusUnprocessableEntity)
			return
		}
		var errText string
		events, errText = s.openEvents(r, f)
		if errText != "" {
			fail(errText, http.StatusUnprocessableEntity)
			return
		}
		done = "포지션을 기록했습니다"
	} else {
		id, err := strconv.ParseInt(r.PostFormValue("position"), 10, 64)
		if err != nil || id <= 0 {
			http.NotFound(w, r)
			return
		}
		rows, err := s.positions.src.ListPositions(r.Context(), predictions.PositionFilter{Symbol: f.sym, PositionID: id, Actor: f.actor, Limit: 1})
		if err != nil {
			fail("포지션을 불러오지 못했습니다. 잠시 후 다시 시도해 주세요.", http.StatusServiceUnavailable)
			return
		}
		if len(rows) == 0 {
			fail("포지션 #"+strconv.FormatInt(id, 10)+"을 이 차트의 심볼에서 찾을 수 없습니다.", http.StatusNotFound)
			return
		}
		now := nowFunc()
		res := s.positions.replay(r.Context(), rows, now)
		var errText string
		var status int
		events, done, errText, status = s.actionEvents(r, f, rows, res, now)
		if errText != "" {
			fail(errText, status)
			return
		}
	}
	rows, err := s.positions.src.AppendPositionEvents(r.Context(), events)
	if err != nil {
		var rejected *predictions.Rejected
		switch {
		case errors.As(err, &rejected) && (rejected.Constraint == "position_events_after_close"):
			fail("이미 청산한 포지션이라 더 기록할 수 없습니다.", http.StatusConflict)
		case errors.As(err, &rejected):
			fail("기록하지 않았습니다 · DB가 거부했습니다("+strings.TrimPrefix(rejected.Constraint, "position_events_")+")", http.StatusUnprocessableEntity)
		case errors.Is(err, predictions.ErrInvalid):
			fail("기록하지 않았습니다 · 값이 규칙에 맞지 않습니다("+invalidLineText(err)+")", http.StatusUnprocessableEntity)
		default:
			fail("기록하지 못했습니다. 잠시 후 다시 시도해 주세요.", http.StatusServiceUnavailable)
		}
		return
	}
	at := rows[0].CreatedAt.In(kst).Format("15:04:05")
	s.chartPositionAnswer(w, r, f, done+" · 포지션 #"+strconv.FormatInt(rows[0].PositionID, 10)+" · 서버 시각 "+at+" KST · 이 시각 이후에 열리는 1분봉부터 체결을 판단합니다", "", http.StatusOK)
}

func form(r *http.Request, name string) string { return strings.TrimSpace(r.PostFormValue(name)) }

// decimalOf parses a positive decimal form value.
func decimalOf(s string) (*big.Rat, bool) {
	if s == "" || strings.ContainsAny(s, "/eE+-") {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok && r.Sign() > 0
}

// fractionOf turns a percent such as "25" into the exact decimal "0.25"; ok
// is false for a value that is not positive, above 100 or needs more than
// eight decimals.
func fractionOf(percent string) (string, bool) {
	p, ok := decimalOf(percent)
	if !ok || p.Cmp(big.NewRat(100, 1)) > 0 {
		return "", false
	}
	f := new(big.Rat).Quo(p, big.NewRat(100, 1))
	text := f.FloatString(8)
	text = strings.TrimRight(strings.TrimRight(text, "0"), ".")
	if back, ok := new(big.Rat).SetString(text); !ok || back.Cmp(f) != 0 {
		return "", false
	}
	return text, true
}

// openEvents builds the open event and the stop and target events that ride
// with it, from the open form or a trade plan.
func (s server) openEvents(r *http.Request, f positionForm) ([]predictions.PositionEvent, string) {
	open := predictions.PositionEvent{Type: predictions.EventOpen, Actor: f.actor, ChartMarket: f.market, Symbol: f.sym, TF: f.tf, Note: form(r, "note")}
	stop, target := form(r, "stop"), form(r, "target")
	size := form(r, "size")
	switch form(r, "size_mode") {
	case "quantity":
		open.Quantity = size
	case "notional":
		open.Notional = size
	default:
		return nil, "수량 또는 금액 중 하나를 고르세요."
	}
	if _, ok := decimalOf(size); !ok {
		return nil, "수량·금액은 0보다 큰 숫자여야 합니다."
	}
	if planText := form(r, "plan"); planText != "" {
		id, err := strconv.ParseInt(planText, 10, 64)
		if err != nil || id <= 0 || s.plans == nil {
			return nil, "매매 계획을 찾을 수 없습니다."
		}
		plans, err := s.plans.ListPlans(r.Context(), predictions.PlanFilter{Symbol: f.sym, Limit: predictions.MaxListLimit})
		if err != nil {
			return nil, "매매 계획을 불러오지 못했습니다. 잠시 후 다시 시도해 주세요."
		}
		var plan *predictions.PlanRow
		for i := range plans {
			if plans[i].ID == id {
				plan = &plans[i]
			}
		}
		if plan == nil {
			return nil, "이 심볼의 최근 매매 계획에서 #" + planText + "을 찾을 수 없습니다."
		}
		if plan.EntryRule != predictions.RuleTouch {
			return nil, "close_back 규칙의 계획은 지정가로 옮길 수 없습니다. 값을 직접 입력하세요."
		}
		open.PlanID, open.Side, open.EntryKind = plan.ID, plan.Side, predictions.EntryLimit
		open.Ladder = planPositionLadder(*plan)
		if stop == "" {
			stop = plan.Stop
		}
		if target == "" && len(plan.Targets) > 0 {
			target = plan.Targets[0]
		}
	} else {
		open.Side = form(r, "side")
		open.EntryKind = form(r, "entry")
		switch open.EntryKind {
		case predictions.EntryMarket:
		case predictions.EntryLimit:
			ladder, errText := ladderOf(r)
			if errText != "" {
				return nil, errText
			}
			open.Ladder = ladder
		default:
			return nil, "시장가와 지정가 중 하나를 고르세요."
		}
	}
	if open.Side != predictions.SideLong && open.Side != predictions.SideShort {
		return nil, "롱과 숏 중 하나를 고르세요."
	}
	if err := open.Validate(); err != nil {
		return nil, openInvalidText(err)
	}
	events := []predictions.PositionEvent{open}
	long := open.Side == predictions.SideLong
	if len(open.Ladder) > 0 {
		lo, hi := ladderRange(open.Ladder)
		if stop != "" && !beyond(stop, lo, hi, long, true) {
			return nil, "손절가는 진입가 바깥쪽이어야 합니다(롱은 가장 낮은 진입가 아래, 숏은 가장 높은 진입가 위)."
		}
		if target != "" && !beyond(target, lo, hi, long, false) {
			return nil, "1차 목표는 진입가 쪽의 반대편이어야 합니다(롱은 가장 높은 진입가 위, 숏은 가장 낮은 진입가 아래)."
		}
	} else if stop != "" || target != "" {
		close := s.positions.recentClose(r.Context(), f.sym, nowFunc())
		if close == nil {
			return nil, positionPriceUnavailable + "다시 시도하거나 손절가·목표 없이 여세요."
		}
		if stop != "" && !beyond(stop, close, close, long, true) {
			return nil, "손절가는 현재가 바깥쪽이어야 합니다(롱은 가장 낮은 현재가 아래, 숏은 가장 높은 현재가 위)."
		}
		if target != "" && !beyond(target, close, close, long, false) {
			return nil, "1차 목표는 현재가 쪽의 반대편이어야 합니다(롱은 가장 높은 현재가 위, 숏은 가장 낮은 현재가 아래)."
		}
	}
	for _, p := range []struct{ typ, price string }{{predictions.EventStopSet, stop}, {predictions.EventTargetSet, target}} {
		if p.price == "" {
			continue
		}
		if _, ok := decimalOf(p.price); !ok {
			return nil, "가격은 0보다 큰 숫자여야 합니다."
		}
		events = append(events, predictions.PositionEvent{Type: p.typ, Actor: f.actor, ChartMarket: f.market, Symbol: f.sym, TF: f.tf, Price: p.price})
	}
	return events, ""
}

// planPositionLadder maps the plan to the entry levels used by a position.
func planPositionLadder(plan predictions.PlanRow) []predictions.LadderLevel {
	if len(plan.Ladder) > 0 {
		return plan.Ladder
	}
	edge := plan.EntryHigh
	if plan.Side == predictions.SideShort {
		edge = plan.EntryLow
	}
	return []predictions.LadderLevel{{Price: edge, Weight: "1"}}
}

func openInvalidText(err error) string {
	text := invalidLineText(err)
	if strings.Contains(text, "ladder weights must sum") {
		return "지정가 비중의 합이 100%가 아닙니다."
	}
	return "값이 규칙에 맞지 않습니다(" + text + ")"
}

// ladderOf reads up to five price and percent-weight rows. A single row may
// leave its weight empty, which means 100%.
func ladderOf(r *http.Request) ([]predictions.LadderLevel, string) {
	var rows []predictions.LadderLevel
	for i := 1; i <= predictions.MaxLadderLevels; i++ {
		price, weight := form(r, "lp"+strconv.Itoa(i)), form(r, "lw"+strconv.Itoa(i))
		if price == "" && weight == "" {
			continue
		}
		if _, ok := decimalOf(price); !ok {
			return nil, "지정가 " + strconv.Itoa(i) + "단의 가격이 0보다 큰 숫자가 아닙니다."
		}
		rows = append(rows, predictions.LadderLevel{Price: price, Weight: weight})
	}
	if len(rows) == 0 {
		return nil, "지정가 가격을 한 줄 이상 입력하세요."
	}
	if len(rows) == 1 && rows[0].Weight == "" {
		rows[0].Weight = "100"
	}
	for i := range rows {
		frac, ok := fractionOf(rows[i].Weight)
		if !ok {
			return nil, "지정가 비중(%)은 0보다 크고 100 이하인 숫자(소수 6자리까지)여야 합니다."
		}
		rows[i].Weight = frac
	}
	return rows, ""
}

func ladderRange(levels []predictions.LadderLevel) (lo, hi *big.Rat) {
	for _, l := range levels {
		p, _ := new(big.Rat).SetString(l.Price)
		if lo == nil || p.Cmp(lo) < 0 {
			lo = p
		}
		if hi == nil || p.Cmp(hi) > 0 {
			hi = p
		}
	}
	return lo, hi
}

// beyond reports whether price lies on the outer side of the levels: for a
// stop, below every level of a long or above every level of a short; for a
// target, the other way round.
func beyond(price string, lo, hi *big.Rat, long, stop bool) bool {
	p, ok := decimalOf(price)
	if !ok {
		return false
	}
	below := long == stop // a long's stop and a short's target lie below
	if below {
		return p.Cmp(lo) < 0
	}
	return p.Cmp(hi) > 0
}

// ratOf parses an engine price; ok is false for an empty one.
func ratOf(s string) (*big.Rat, bool) {
	if s == "" {
		return nil, false
	}
	r, ok := new(big.Rat).SetString(s)
	return r, ok
}

// actionEvents builds the event of an action on an existing position from its
// replayed state, and refuses an action the state cannot take.
func (s server) actionEvents(r *http.Request, f positionForm, rows []predictions.PositionEventRow, res positionsim.Result, now time.Time) (events []predictions.PositionEvent, done, errText string, status int) {
	ev := predictions.PositionEvent{PositionID: rows[0].PositionID, Actor: f.actor, ChartMarket: f.market, Symbol: f.sym, TF: f.tf, Note: form(r, "note")}
	if res.Status != positionsim.StatusPending && res.Status != positionsim.StatusOpen {
		return nil, "", "이미 끝난 포지션입니다(" + statusText[res.Status] + ").", http.StatusConflict
	}
	long := res.Side == predictions.SideLong
	invalid := func(text string) ([]predictions.PositionEvent, string, string, int) {
		return nil, "", text, http.StatusUnprocessableEntity
	}
	switch f.action {
	case "stop":
		price := form(r, "price")
		if _, ok := decimalOf(price); !ok {
			return invalid("손절가는 0보다 큰 숫자여야 합니다.")
		}
		ev.Type, ev.Price = predictions.EventStopSet, price
		for _, row := range rows {
			if row.Type == predictions.EventStopSet || row.Type == predictions.EventStopMoved {
				ev.Type = predictions.EventStopMoved
			}
		}
		ref := s.positions.actionReference(r.Context(), f.sym, res, now)
		// A trailing stop may cross the entry but must stay on the loss side
		// of the reference price. A first stop also checks every entry.
		lo, hi := ref, ref
		if ev.Type == predictions.EventStopSet {
			lo, hi = entryAndReferenceRange(res, ref)
		}
		if lo == nil {
			return invalid(positionPriceUnavailable + "다시 시도하세요.")
		}
		if !beyond(price, lo, hi, long, true) {
			return invalid("손절가는 바깥쪽이어야 합니다(롱은 현재가·진입가 아래, 숏은 위).")
		}
		done = "손절가를 기록했습니다"
	case "target":
		price := form(r, "price")
		if _, ok := decimalOf(price); !ok {
			return invalid("1차 목표는 0보다 큰 숫자여야 합니다.")
		}
		ref := s.positions.actionReference(r.Context(), f.sym, res, now)
		lo, hi := entryAndReferenceRange(res, ref)
		if lo == nil {
			return invalid(positionPriceUnavailable + "다시 시도하세요.")
		}
		if !beyond(price, lo, hi, long, false) {
			return invalid("1차 목표는 진입가·현재가의 반대편이어야 합니다(롱은 위, 숏은 아래).")
		}
		ev.Type, ev.Price = predictions.EventTargetSet, price
		done = "1차 목표를 기록했습니다"
	case "partial":
		fraction, ok := fractionOf(form(r, "percent"))
		if p, _ := new(big.Rat).SetString(fraction); !ok || p.Cmp(big.NewRat(1, 1)) >= 0 {
			return invalid("일부 청산 비율(%)은 0보다 크고 100 미만이어야 합니다(전량은 청산).")
		}
		ev.Type, ev.Fraction = predictions.EventTakePartial, fraction
		if price := form(r, "price"); price != "" {
			if _, ok := decimalOf(price); !ok {
				return invalid("지정가는 0보다 큰 숫자여야 합니다.")
			}
			ref := s.positions.actionReference(r.Context(), f.sym, res, now)
			if ref != nil && !beyond(price, ref, ref, long, false) {
				return invalid("일부 청산 지정가는 현재가보다 유리한 쪽이어야 합니다(롱은 위, 숏은 아래).")
			}
			ev.Price = price
		} else if res.FilledQty == "0" {
			return invalid("체결된 수량이 없어 시장가로 일부 청산할 수 없습니다.")
		}
		done = "일부 청산을 기록했습니다"
	case "breakeven":
		if res.FilledQty == "0" || res.InitialStop == "" {
			return invalid("체결된 수량과 처음 손절가가 있어야 손절가를 평균가로 옮길 수 있습니다.")
		}
		ev.Type = predictions.EventStopToBreakeven
		done = "손절가를 체결 평균가로 옮기도록 기록했습니다"
	case "cancel":
		waiting := false
		for _, l := range res.Levels {
			waiting = waiting || l.State == "waiting"
		}
		if !waiting {
			return invalid("취소할 미체결 단계가 없습니다.")
		}
		ev.Type = predictions.EventCancelUnfilled
		done = "미체결 취소를 기록했습니다"
	case "close":
		ev.Type = predictions.EventClose
		done = "청산(시장가)을 기록했습니다"
	default:
		return nil, "", "알 수 없는 동작입니다.", http.StatusNotFound
	}
	return []predictions.PositionEvent{ev}, done, "", 0
}

func (p *positionState) actionReference(ctx context.Context, symbol string, res positionsim.Result, now time.Time) *big.Rat {
	from, to := recentCloseWindow(now)
	if !res.MarkAt.Before(from) && res.MarkAt.Before(to) {
		if mark, ok := ratOf(res.Mark); ok {
			return mark
		}
	}
	return p.recentClose(ctx, symbol, now)
}

func entryAndReferenceRange(res positionsim.Result, ref *big.Rat) (*big.Rat, *big.Rat) {
	var values []*big.Rat
	for _, l := range res.Levels {
		if price, ok := ratOf(l.Price); ok {
			values = append(values, price)
		}
	}
	if avg, ok := ratOf(res.AvgEntry); ok {
		values = append(values, avg)
	}
	if ref != nil {
		values = append(values, ref)
	}
	return minMax(values)
}

func minMax(values []*big.Rat) (lo, hi *big.Rat) {
	for _, v := range values {
		if lo == nil || v.Cmp(lo) < 0 {
			lo = v
		}
		if hi == nil || v.Cmp(hi) > 0 {
			hi = v
		}
	}
	return lo, hi
}
