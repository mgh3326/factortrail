package board

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/positionsim"
	"github.com/mgh3326/factortrail/internal/providers/chartapi"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memPositions is an in-memory PositionSource that applies the store's own
// validation and the database's stamp and sequencing rules.
type memPositions struct {
	rows      []predictions.PositionEventRow
	failure   error
	now       func() time.Time
	listCalls int
}

func (m *memPositions) AppendPositionEvents(_ context.Context, events []predictions.PositionEvent) ([]predictions.PositionEventRow, error) {
	if m.failure != nil {
		return nil, m.failure
	}
	var out []predictions.PositionEventRow
	var opened int64
	staged := append([]predictions.PositionEventRow(nil), m.rows...)
	for i, ev := range events {
		if ev.Type != predictions.EventOpen && ev.PositionID == 0 && i > 0 && opened > 0 {
			ev.PositionID = opened
		}
		if err := ev.Validate(); err != nil {
			return nil, err
		}
		row := predictions.PositionEventRow{
			ID: int64(len(staged) + 1), CreatedAt: m.now().UTC(), Type: ev.Type, Actor: ev.Actor, ChartMarket: ev.ChartMarket, Symbol: ev.Symbol, TF: ev.TF,
			Side: ev.Side, Quantity: ev.Quantity, Notional: ev.Notional, EntryKind: ev.EntryKind, Ladder: ev.Ladder, PlanID: ev.PlanID,
			Price: ev.Price, Fraction: ev.Fraction, Note: ev.Note,
		}
		if ev.Type == predictions.EventOpen {
			row.PositionID, opened = row.ID, row.ID
		} else {
			row.PositionID = ev.PositionID
			found := false
			for _, r := range staged {
				if r.ID == ev.PositionID && r.Type == predictions.EventOpen && r.Symbol == ev.Symbol {
					found = true
				}
				if r.PositionID == ev.PositionID && r.Type == predictions.EventClose {
					return nil, &predictions.Rejected{Constraint: "position_events_after_close"}
				}
			}
			if !found {
				return nil, &predictions.Rejected{Constraint: "position_events_open_ref"}
			}
		}
		staged = append(staged, row)
		out = append(out, row)
	}
	m.rows = staged
	return out, nil
}

func (m *memPositions) ListPositions(_ context.Context, f predictions.PositionFilter) ([]predictions.PositionEventRow, error) {
	m.listCalls++
	if m.failure != nil {
		return nil, m.failure
	}
	var ids []int64
	for i := len(m.rows) - 1; i >= 0; i-- {
		r := m.rows[i]
		if r.Type == predictions.EventOpen && (f.Symbol == "" || r.Symbol == f.Symbol) && (f.PositionID == 0 || r.ID == f.PositionID) {
			ids = append(ids, r.ID)
		}
	}
	if f.Limit > 0 && len(ids) > f.Limit {
		ids = ids[:f.Limit]
	}
	var out []predictions.PositionEventRow
	for _, id := range ids {
		for _, r := range m.rows {
			if r.PositionID == id {
				out = append(out, r)
			}
		}
	}
	return out, nil
}

// minuteFixture serves 1m bars: a minute that is not listed had no trade.
type minuteFixture struct {
	bars  map[time.Time]chartapi.Bar
	calls int
	last  chartapi.Query
}

func (f *minuteFixture) Bars(ctx context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.calls++
	f.last = q
	if q.Interval.Direct() {
		return directOfMinutes(ctx, q, minuteSource(f.minutes))
	}
	return f.minutes(ctx, q)
}

// minutes is Bars for a minute query, without counting it.
func (f *minuteFixture) minutes(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	var out chartapi.Response
	for t := q.From; t.Before(q.To); t = t.Add(time.Minute) {
		if b, ok := f.bars[t]; ok {
			b := b
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: t, Status: chartapi.StatusConfirmed, Bar: &b})
		} else {
			out.Bars = append(out.Bars, chartapi.BarStatus{Time: t, Status: chartapi.StatusNoTrade})
		}
	}
	return out, nil
}

func z(hm string) time.Time {
	t, err := time.Parse("15:04:05", hm+":00")
	if err != nil {
		panic(err)
	}
	return time.Date(2026, 1, 2, t.Hour(), t.Minute(), 0, 0, time.UTC)
}

func mb(o, h, l, c string) chartapi.Bar { return chartapi.Bar{Open: o, High: h, Low: l, Close: c} }

// seeded events of one long BTC-KRW position written before the chart's "now"
// (2026-01-02 12:30Z), and the 1m bars that decide its fills.
func seededRows() []predictions.PositionEventRow {
	at := func(hms string) time.Time {
		t, _ := time.Parse("15:04:05", hms)
		return time.Date(2026, 1, 2, t.Hour(), t.Minute(), t.Second(), 0, time.UTC)
	}
	row := func(id int64, hms, typ string, f func(*predictions.PositionEventRow)) predictions.PositionEventRow {
		r := predictions.PositionEventRow{ID: id, PositionID: 1, CreatedAt: at(hms), Type: typ, Actor: "op@example.com", ChartMarket: "upbit", Symbol: "UPBIT:BTCKRW", TF: "1h"}
		if f != nil {
			f(&r)
		}
		return r
	}
	return []predictions.PositionEventRow{
		row(1, "11:00:30", predictions.EventOpen, func(r *predictions.PositionEventRow) {
			r.Side, r.Quantity, r.EntryKind = "long", "0.1", "limit"
			r.Ladder = []predictions.LadderLevel{{Price: "64500000", Weight: "0.25"}, {Price: "64300000", Weight: "0.25"}, {Price: "64000000", Weight: "0.5"}}
		}),
		row(2, "11:00:40", predictions.EventStopSet, func(r *predictions.PositionEventRow) { r.Price = "63500000" }),
		row(3, "11:00:50", predictions.EventTargetSet, func(r *predictions.PositionEventRow) { r.Price = "65500000" }),
		row(4, "11:30:30", predictions.EventTakePartial, func(r *predictions.PositionEventRow) { r.Fraction, r.Price = "0.5", "65000000" }),
		row(5, "11:50:30", predictions.EventStopToBreakeven, nil),
	}
}

func seededMinutes(through string) *minuteFixture {
	f := &minuteFixture{bars: map[time.Time]chartapi.Bar{
		z("11:01"): mb("64700000", "64720000", "64490000", "64500000"), // trades through 64,500,000
		z("11:10"): mb("64500000", "64550000", "64250000", "64300000"), // trades through 64,300,000
		z("11:20"): mb("64300000", "64400000", "64260000", "64380000"),
		z("11:40"): mb("64380000", "65100000", "64350000", "65050000"), // reaches 65,000,000: half out
		z("11:51"): mb("65050000", "65100000", "64800000", "64900000"),
		z("12:00"): mb("64900000", "64950000", "64390000", "64400000"), // reaches the average 64,400,000
		z("12:10"): mb("64400000", "64600000", "64350000", "64500000"),
	}}
	if through != "" {
		for t := range f.bars {
			if !t.Before(z(through)) {
				delete(f.bars, t)
			}
		}
	}
	return f
}

func withOperator(h http.Handler, email string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if email != "" || r.Header.Get("X-Service") != "" {
			r = r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: email, Service: r.Header.Get("X-Service")}))
		}
		h.ServeHTTP(w, r)
	})
}

func positionsHandler(t *testing.T, mem *memPositions, minutes chartapi.Source, extra ...Option) http.Handler {
	t.Helper()
	mem.now = func() time.Time { return nowFunc() }
	return withOperator(chartHandler(t, newChartUpstream(t), append([]Option{WithPositions(mem, minutes)}, extra...)...), "op@example.com")
}

func TestPositionPanelShowsFillsPnLAndHistory(t *testing.T) {
	mem := &memPositions{rows: seededRows()}
	body := request(t, positionsHandler(t, mem, seededMinutes("")), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		`aria-label="가상 포지션"`, `실제 주문이 아닙니다`,
		`#1 롱 · 지정가 3단`, `data-status="stopped"`, `손절로 종료`,
		// 25% at 64,500,000 and 25% at 64,300,000 filled; the 50% level at 64,000,000 never traded through and was cancelled by the stop.
		`<dt>체결 수량</dt><dd>0.05</dd>`, `<dt>보유 수량</dt><dd>0</dd>`, `<dt>평균 진입가</dt><dd>64,400,000</dd>`,
		`<dt>손절가</dt><dd>64,400,000</dd>`, `<dt>처음 손절가(R 기준)</dt><dd>63,500,000</dd>`, `<dt>1차 목표</dt><dd>65,500,000</dd>`,
		`64,500,000 25% 체결 01-02 20:01`, `64,300,000 25% 체결 01-02 20:10`, `64,000,000 50% 취소`,
		// fills, in order, with the fee apart from the profit
		`<td>01-02 20:01</td><td>진입 1단</td><td>64,500,000</td><td>0.025</td><td>1,612.5</td>`,
		`<td>01-02 20:40</td><td>일부 청산</td><td>65,000,000</td><td>0.025</td><td>1,625</td>`,
		`<td>01-02 21:00</td><td>손절</td><td>64,400,000</td><td>0.025</td><td>1,610</td>`,
		// realised: 0.025 x 600,000 = 15,000 on a 3,220,000 cost, R = 15,000 / (0.05 x 900,000)
		`<th scope="row">실현</th><td>&#43;15,000</td><td>&#43;300,000</td><td>&#43;0.47%</td><td>&#43;0.33R</td>`,
		`수수료(별도, 0.1%/체결)</th><td>6,455</td>`, `수수료 차감 후 순손익 &#43;8,545`,
		`<summary>이벤트 기록 5건</summary>`, `op@example.com`)
	// An ended position offers no actions.
	rejectText(t, body, `name="action" value="close"`, `name="action" value="stop"`)
	// The chart carries the four fills as markers and no live lines.
	d := chartJSON(t, body)
	if d.Pos == nil || len(d.Pos.Marks) != 4 || len(d.Pos.Lines) != 0 {
		t.Fatalf("overlay = %+v", d.Pos)
	}
	if m := d.Pos.Marks[0]; m.Text != "진입 1단" || !m.Buy || m.T != time.Date(2026, 1, 2, 11, 0, 0, 0, time.UTC).Unix() {
		t.Errorf("first mark = %+v", m)
	}
	if m := d.Pos.Marks[3]; m.Text != "손절 (마지막 봉 이후)" || m.Buy || m.Kind != "stop" {
		t.Errorf("last mark = %+v", m)
	}
}

func TestLivePositionDrawsItsLevelsStopAndTarget(t *testing.T) {
	// Read at 11:15Z: two levels filled, the 50% level waits, no half taken yet.
	mem := &memPositions{rows: seededRows()[:3]}
	h := positionsHandler(t, mem, seededMinutes("11:15"))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `data-status="open"`, `보유 중`, `64,000,000 50% 대기`,
		`name="action" value="stop"`, `name="action" value="partial"`, `name="action" value="close"`, `name="action" value="cancel"`, `name="action" value="breakeven"`,
		`손절가 이동`)
	rejectText(t, body, `순서 불명 분봉 포함`)
	d := chartJSON(t, body)
	kinds := map[string]string{}
	for _, l := range d.Pos.Lines {
		kinds[l.Kind] = l.Label
	}
	if len(d.Pos.Lines) != 4 || kinds["level"] != "#1 대기 3단 50%" || kinds["stop"] != "#1 손절" || kinds["target"] != "#1 1차 목표" || kinds["avg"] != "#1 평균 진입" {
		t.Errorf("lines = %+v", d.Pos.Lines)
	}
}

func TestPollRefreshesOnlyTheLivePartOfEachPosition(t *testing.T) {
	mem := &memPositions{rows: seededRows()[:3]}
	h := positionsHandler(t, mem, seededMinutes("11:15"))
	body := request(t, h, http.MethodGet, "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h", false, http.StatusOK)
	requireText(t, body, `"positions":{"1":"`, `chart-pos-title`)
	// The forms are not in the polled part: a poll never wipes what is typed.
	rejectText(t, body, `name=\"action\"`, `<form`)
}

func TestAmbiguousFillIsShownAsSuch(t *testing.T) {
	mem := &memPositions{rows: seededRows()[:2]}
	// One bar reaches both a take-profit at 65,000,000 and the stop: the stop is taken.
	mem.rows = append(mem.rows, predictions.PositionEventRow{ID: 3, PositionID: 1, CreatedAt: time.Date(2026, 1, 2, 11, 5, 0, 0, time.UTC), Type: predictions.EventTakePartial,
		Actor: "op@example.com", ChartMarket: "upbit", Symbol: "UPBIT:BTCKRW", TF: "1h", Fraction: "0.5", Price: "65000000"})
	minutes := seededMinutes("11:11")
	minutes.bars[z("11:20")] = mb("64400000", "65100000", "63400000", "64400000")
	h := positionsHandler(t, mem, minutes)
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `순서 불명 분봉 포함`, `data-ambiguous="true"`, `순서 불명`, `불리한 쪽(손절 먼저, 목표 미인정)`)
}

func TestPositionPanelIsHiddenWithAReasonOutsideCrypto(t *testing.T) {
	mem := &memPositions{rows: seededRows()}
	h := positionsHandler(t, mem, seededMinutes(""))
	body := request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK)
	requireText(t, body, `aria-label="가상 포지션"`, `1분봉 소스가 연결되어 있지 않아 버튼을 숨겼습니다`)
	rejectText(t, body, `name="action" value="open"`, `data-position=`)
	// Without positions configured nothing shows.
	plain := request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	rejectText(t, plain, `가상 포지션`, "/symbol/chart/positions")
}

func posFormValues(market string, kv ...string) url.Values {
	f := url.Values{"market": {market}, "symbol": {"KRW-BTC"}, "tf": {"1h"}}
	for i := 0; i+1 < len(kv); i += 2 {
		f.Set(kv[i], kv[i+1])
	}
	return f
}

func openForm(kv ...string) url.Values {
	base := []string{"action", "open", "side", "long", "size_mode", "quantity", "size", "0.1", "entry", "limit",
		"lp1", "64500000", "lw1", "25", "lp2", "64300000", "lw2", "25", "lp3", "64000000", "lw3", "50", "stop", "63500000", "target", "65500000"}
	return posFormValues("upbit", append(base, kv...)...)
}

func TestOpenFormRecordsTheOpenStopAndTargetWithTheActor(t *testing.T) {
	mem := &memPositions{}
	h := positionsHandler(t, mem, seededMinutes(""))
	w := postChart(h, "/symbol/chart/positions", openForm(), true, sameOriginHeader)
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if len(mem.rows) != 3 || mem.rows[0].Type != "open" || mem.rows[1].Type != "stop_set" || mem.rows[2].Type != "target_set" {
		t.Fatalf("rows = %+v", mem.rows)
	}
	o := mem.rows[0]
	if o.Actor != "op@example.com" || o.ChartMarket != "upbit" || o.Symbol != "UPBIT:BTCKRW" || o.TF != "1h" || o.Side != "long" || o.Quantity != "0.1" || o.EntryKind != "limit" {
		t.Errorf("open row = %+v", o)
	}
	// Percent weights are stored as exact fractions.
	if len(o.Ladder) != 3 || o.Ladder[0].Weight != "0.25" || o.Ladder[2].Weight != "0.5" || o.Ladder[2].Price != "64000000" {
		t.Errorf("ladder = %+v", o.Ladder)
	}
	if mem.rows[1].Price != "63500000" || mem.rows[2].Price != "65500000" || mem.rows[1].PositionID != o.ID {
		t.Errorf("follow-ups = %+v", mem.rows[1:])
	}
	requireText(t, w.Body.String(), `포지션을 기록했습니다 · 포지션 #1`, `이 시각 이후에 열리는 1분봉부터 체결을 판단합니다`)
}

func TestOpenFormSingleLimitMarketAndNotional(t *testing.T) {
	mem := &memPositions{}
	h := positionsHandler(t, mem, seededMinutes(""))
	one := posFormValues("upbit", "action", "open", "side", "short", "size_mode", "notional", "size", "1000000", "entry", "limit", "lp1", "65000000")
	if w := postChart(h, "/symbol/chart/positions", one, true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("single limit: %d %s", w.Code, w.Body)
	}
	if o := mem.rows[0]; o.Notional != "1000000" || o.Quantity != "" || len(o.Ladder) != 1 || o.Ladder[0].Weight != "1" {
		t.Errorf("open row = %+v", o)
	}
	market := posFormValues("upbit", "action", "open", "side", "long", "size_mode", "quantity", "size", "0.2", "entry", "market")
	if w := postChart(h, "/symbol/chart/positions", market, true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("market: %d %s", w.Code, w.Body)
	}
	if len(mem.rows) != 2 || mem.rows[1].EntryKind != "market" || len(mem.rows[1].Ladder) != 0 {
		t.Errorf("rows = %+v", mem.rows)
	}
}

func TestOpenFormRefusalsWriteNothing(t *testing.T) {
	cases := []struct {
		name string
		form url.Values
		want string
	}{
		{"no side", openForm("side", ""), "롱과 숏 중 하나를 고르세요"},
		{"no size", openForm("size", ""), "0보다 큰 숫자"},
		{"no entry", openForm("entry", ""), "시장가와 지정가 중 하나를 고르세요"},
		{"weights", openForm("lw3", "40"), "비중의 합이 100%가 아닙니다"},
		{"stop inside", openForm("stop", "64600000"), "손절가는 진입가 바깥쪽"},
		{"short stop below", posFormValues("upbit", "action", "open", "side", "short", "size_mode", "quantity", "size", "1", "entry", "limit", "lp1", "65000000", "stop", "64000000"), "손절가는 진입가 바깥쪽"},
		{"target inside", openForm("target", "64400000"), "1차 목표는"},
		{"bad price", openForm("lp2", "abc"), "2단의 가격"},
		{"no ladder", posFormValues("upbit", "action", "open", "side", "long", "size_mode", "quantity", "size", "1", "entry", "limit"), "가격을 한 줄 이상"},
	}
	for _, c := range cases {
		mem := &memPositions{}
		h := positionsHandler(t, mem, seededMinutes(""))
		w := postChart(h, "/symbol/chart/positions", c.form, true, sameOriginHeader)
		if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), c.want) || len(mem.rows) != 0 {
			t.Errorf("%s: status %d, rows %d, body missing %q", c.name, w.Code, len(mem.rows), c.want)
		}
	}
}

func TestPositionPostsNeedTheOperatorAndTheSameOrigin(t *testing.T) {
	mem := &memPositions{}
	base := chartHandler(t, newChartUpstream(t), WithPositions(mem, seededMinutes("")))
	mem.now = nowFunc
	cases := []struct {
		name   string
		h      http.Handler
		origin string
		form   url.Values
		status int
	}{
		{"no identity", base, sameOriginHeader, openForm(), http.StatusUnauthorized},
		{"service token", withOperator(base, ""), sameOriginHeader, openForm(), http.StatusUnauthorized},
		{"no origin", withOperator(base, "op@example.com"), "", openForm(), http.StatusNotFound},
		{"foreign origin", withOperator(base, "op@example.com"), "http://evil.example", openForm(), http.StatusNotFound},
		{"kr market", withOperator(base, "op@example.com"), sameOriginHeader, posFormValues("kr", "action", "open"), http.StatusNotFound},
	}
	for _, c := range cases {
		w := postChart(c.h, "/symbol/chart/positions", c.form, true, c.origin)
		if w.Code != c.status || len(mem.rows) != 0 {
			t.Errorf("%s: status %d (want %d), rows %d", c.name, w.Code, c.status, len(mem.rows))
		}
	}
	// A service identity carries no email: refused, not recorded under a blank actor.
	r := httptest.NewRequest(http.MethodPost, "/symbol/chart/positions", strings.NewReader(openForm().Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", sameOriginHeader)
	r.Header.Set("X-Service", "svc")
	w := httptest.NewRecorder()
	withOperator(base, "").ServeHTTP(w, r)
	if w.Code != http.StatusForbidden || len(mem.rows) != 0 {
		t.Errorf("service identity: status %d rows %d", w.Code, len(mem.rows))
	}
}

func TestActionsOnALivePosition(t *testing.T) {
	mem := &memPositions{rows: seededRows()[:3]}
	h := positionsHandler(t, mem, seededMinutes("11:15"))
	nowFunc = func() time.Time { return z("12:05") }
	act := func(kv ...string) *httptest.ResponseRecorder {
		return postChart(h, "/symbol/chart/positions", posFormValues("upbit", append([]string{"position", "1"}, kv...)...), true, sameOriginHeader)
	}
	last := func() predictions.PositionEventRow { return mem.rows[len(mem.rows)-1] }

	// A second stop is a move; it must stay on the loss side of the last close (64,300,000).
	if w := act("action", "stop", "price", "64200000"); w.Code != http.StatusOK || last().Type != "stop_moved" || last().Price != "64200000" || last().Actor != "op@example.com" {
		t.Fatalf("stop: %d %+v", w.Code, last())
	}
	if w := act("action", "stop", "price", "64600000"); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("stop above the last close: %d", w.Code)
	}
	if w := act("action", "partial", "percent", "50", "price", "65000000"); w.Code != http.StatusOK || last().Type != "take_partial" || last().Fraction != "0.5" || last().Price != "65000000" {
		t.Fatalf("partial: %d %+v", w.Code, last())
	}
	if w := act("action", "partial", "percent", "50", "price", "64000000"); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("partial below the last close: %d", w.Code)
	}
	if w := act("action", "partial", "percent", "100"); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("partial of everything: %d", w.Code)
	}
	if w := act("action", "partial", "percent", "25"); w.Code != http.StatusOK || last().Fraction != "0.25" || last().Price != "" {
		t.Errorf("market partial: %d %+v", w.Code, last())
	}
	if w := act("action", "target", "price", "65800000"); w.Code != http.StatusOK || last().Type != "target_set" {
		t.Errorf("target: %d", w.Code)
	}
	if w := act("action", "target", "price", "64000000"); w.Code != http.StatusUnprocessableEntity {
		t.Errorf("target below: %d", w.Code)
	}
	if w := act("action", "breakeven"); w.Code != http.StatusOK || last().Type != "stop_to_breakeven" {
		t.Errorf("breakeven: %d", w.Code)
	}
	if w := act("action", "cancel"); w.Code != http.StatusOK || last().Type != "cancel_unfilled" {
		t.Errorf("cancel: %d", w.Code)
	}
	if w := act("action", "close"); w.Code != http.StatusOK || last().Type != "close" {
		t.Fatalf("close: %d", w.Code)
	}
	n := len(mem.rows)
	// Nothing follows a close.
	if w := act("action", "stop", "price", "64000000"); w.Code != http.StatusConflict || len(mem.rows) != n {
		t.Errorf("after close: %d, rows %d -> %d", w.Code, n, len(mem.rows))
	}
	// An unknown position and an unknown action.
	if w := postChart(h, "/symbol/chart/positions", posFormValues("upbit", "action", "close", "position", "99"), true, sameOriginHeader); w.Code != http.StatusNotFound {
		t.Errorf("unknown position: %d", w.Code)
	}
	if w := act("action", "flip"); w.Code != http.StatusNotFound && w.Code != http.StatusConflict {
		t.Errorf("unknown action: %d", w.Code)
	}
}

func TestBreakevenAndMarketPartialNeedAFilledQuantity(t *testing.T) {
	mem := &memPositions{rows: seededRows()[:3]}
	h := positionsHandler(t, mem, seededMinutes("11:00")) // no bar after the open: nothing filled yet
	act := func(kv ...string) int {
		return postChart(h, "/symbol/chart/positions", posFormValues("upbit", append([]string{"position", "1"}, kv...)...), true, sameOriginHeader).Code
	}
	n := len(mem.rows)
	if code := act("action", "breakeven"); code != http.StatusUnprocessableEntity {
		t.Errorf("breakeven without a fill: %d", code)
	}
	if code := act("action", "partial", "percent", "50"); code != http.StatusUnprocessableEntity {
		t.Errorf("market partial without a fill: %d", code)
	}
	if len(mem.rows) != n {
		t.Errorf("rows = %d, want %d", len(mem.rows), n)
	}
}

func TestPositionStoreFailureIsNamedAndChartStillDraws(t *testing.T) {
	mem := &memPositions{failure: errors.New("db down")}
	body := request(t, positionsHandler(t, mem, seededMinutes("")), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "가상 포지션을 불러오지 못했습니다", `aria-label="선 상태"`)
	rejectText(t, body, "db down", `name="action" value="open"`)
}

type planStub struct {
	rows  []predictions.PlanRow
	calls *int
}

func (p planStub) ListPlans(context.Context, predictions.PlanFilter) ([]predictions.PlanRow, error) {
	if p.calls != nil {
		(*p.calls)++
	}
	return p.rows, nil
}

func TestOpenFromATradePlanTakesItsLadderStopAndFirstTarget(t *testing.T) {
	plan := predictions.PlanRow{ID: 7, Author: "쉽알남", Symbol: "UPBIT:BTCKRW", TF: "1h", Side: "short", EntryLow: "48582.58", EntryHigh: "50433.05", EntryRule: "touch",
		Stop: "51100.24", Targets: []string{"46191"}, Ladder: []predictions.LadderLevel{{Price: "50433.05", Weight: "0.25"}, {Price: "49507.815", Weight: "0.25"}, {Price: "48582.58", Weight: "0.5"}}}
	close := plan
	close.ID, close.EntryRule, close.Ladder = 8, "close_back", nil
	zone := plan
	zone.ID, zone.Ladder = 9, nil
	mem := &memPositions{}
	h := positionsHandler(t, mem, seededMinutes(""), WithTradePlans(planStub{rows: []predictions.PlanRow{plan, close, zone}}, nil))
	page := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, page, `<option value="7">#7 쉽알남 · 숏`, `<option value="9">`)
	rejectText(t, page, `<option value="8">`)

	f := posFormValues("upbit", "action", "open", "plan", "7", "size_mode", "quantity", "size", "2")
	if w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("plan open: %d %s", w.Code, w.Body)
	}
	o := mem.rows[0]
	if o.Side != "short" || o.PlanID != 7 || len(o.Ladder) != 3 || o.Ladder[1].Price != "49507.815" || mem.rows[1].Price != "51100.24" || mem.rows[2].Price != "46191" {
		t.Errorf("rows = %+v", mem.rows)
	}
	// A plan without a ladder enters at the zone edge of its side: a short at the bottom.
	mem.rows = nil
	if w := postChart(h, "/symbol/chart/positions", posFormValues("upbit", "action", "open", "plan", "9", "size_mode", "quantity", "size", "2"), true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("zone plan: %d %s", w.Code, w.Body)
	}
	if l := mem.rows[0].Ladder; len(l) != 1 || l[0].Price != "48582.58" || l[0].Weight != "1" {
		t.Errorf("zone ladder = %+v", l)
	}
	// close_back plans and unknown plans are refused.
	for _, id := range []string{"8", "99"} {
		n := len(mem.rows)
		if w := postChart(h, "/symbol/chart/positions", posFormValues("upbit", "action", "open", "plan", id, "size_mode", "quantity", "size", "2"), true, sameOriginHeader); w.Code != http.StatusUnprocessableEntity || len(mem.rows) != n {
			t.Errorf("plan %s: %d", id, w.Code)
		}
	}
}

// A position that is still waiting is polled every 30 s per open tab; it must
// not read every day of 1m bars again each time (hk 8872 review).
func TestUnfinishedPositionReadsOnlyTheNewMinutesOnLaterPolls(t *testing.T) {
	mem := &memPositions{rows: seededRows()[:3]}
	minutes := seededMinutes("11:15")
	// The fixture clock is 12:30Z; a minute the fixture does not hold is a
	// minute with no trade, so the read runs through to the clock minute.
	h := positionsHandler(t, mem, minutes)
	url := "/symbol/chart/data?market=upbit&symbol=KRW-BTC&tf=1h"
	request(t, h, http.MethodGet, url, false, http.StatusOK)
	first := minutes.calls
	if first == 0 {
		t.Fatal("the first poll read no bars")
	}
	request(t, h, http.MethodGet, url, false, http.StatusOK)
	request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	// Same clock minute: the later reads ask for nothing new.
	if minutes.calls != first {
		t.Errorf("bar reads after repeat polls = %d, want the first poll's %d", minutes.calls, first)
	}
	// Two minutes later, with a new bar: one more request, from where the last read ended.
	minutes.bars[z("12:30")] = mb("64300000", "64310000", "64290000", "64300000")
	later := nowFunc
	nowFunc = func() time.Time { return later().Add(2 * time.Minute) }
	t.Cleanup(func() { nowFunc = later })
	request(t, h, http.MethodGet, url, false, http.StatusOK)
	if minutes.calls != first+1 {
		t.Errorf("bar reads after the clock moved = %d, want %d", minutes.calls, first+1)
	}
	if minutes.last.From.Before(z("12:30")) {
		t.Errorf("the resumed read started at %v, before what was already read", minutes.last.From)
	}
}

func TestFinishedPositionIsReplayedOnce(t *testing.T) {
	mem := &memPositions{rows: seededRows()}
	minutes := seededMinutes("")
	h := positionsHandler(t, mem, minutes)
	request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	first := minutes.calls
	request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	if first == 0 || minutes.calls != first {
		t.Errorf("bar reads: %d then %d, want the finished position kept", first, minutes.calls)
	}
}

// The Binance spot chart (hk 8882) takes positions like the Upbit one: the
// symbol is the BINANCE:<pair> the fills are read for.
func TestPositionsOnABinanceChart(t *testing.T) {
	mem := &memPositions{}
	base, _, _ := binanceChartHandler(t, WithPositions(mem, seededMinutes("")))
	mem.now = func() time.Time { return nowFunc() }
	h := withOperator(base, "op@example.com")
	body := request(t, h, http.MethodGet, "/symbol/chart?market=binance&symbol=BTCUSDT&tf=1h", true, http.StatusOK)
	requireText(t, body, `aria-label="가상 포지션"`, `name="market" value="binance"`, `<legend>BINANCE:BTCUSDT</legend>`)
	f := url.Values{"market": {"binance"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}, "action": {"open"}, "side": {"short"},
		"size_mode": {"quantity"}, "size": {"0.5"}, "entry": {"limit"}, "lp1": {"50433.05"}, "lp2": {"49507.815"}, "lp3": {"48582.58"},
		"lw1": {"25"}, "lw2": {"25"}, "lw3": {"50"}, "stop": {"51100.24"}, "target": {"46191"}}
	if w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if len(mem.rows) != 3 || mem.rows[0].ChartMarket != "binance" || mem.rows[0].Symbol != "BINANCE:BTCUSDT" || mem.rows[0].Actor != "op@example.com" || mem.rows[1].Price != "51100.24" || mem.rows[2].Price != "46191" {
		t.Fatalf("rows = %+v", mem.rows)
	}
}

// Without the Binance chart configured a post for it is refused, not rendered
// (the chart handler has no Binance reader to draw from).
func TestPositionPostForAnUnconfiguredBinanceChartIsRefused(t *testing.T) {
	mem := &memPositions{}
	h := positionsHandler(t, mem, seededMinutes(""))
	f := url.Values{"market": {"binance"}, "symbol": {"BTCUSDT"}, "tf": {"1h"}, "action": {"open"}, "side": {"long"},
		"size_mode": {"quantity"}, "size": {"1"}, "entry": {"market"}}
	if w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader); w.Code != http.StatusNotFound || len(mem.rows) != 0 {
		t.Errorf("status %d, rows %d", w.Code, len(mem.rows))
	}
}

type positionReferenceFixture struct {
	bars    []chartapi.BarStatus
	err     error
	calls   int
	queries []chartapi.Query
}

func (f *positionReferenceFixture) Bars(_ context.Context, q chartapi.Query) (chartapi.Response, error) {
	f.calls++
	f.queries = append(f.queries, q)
	return chartapi.Response{Bars: f.bars}, f.err
}

func TestPositionMarketPriceDirection(t *testing.T) {
	for _, field := range []string{"stop", "target"} {
		for _, side := range []string{"long", "short"} {
			for _, operation := range []string{"open", "update"} {
				for _, scenario := range []string{"valid", "wrong", "equal", "missing", "stale", "unclosed", "error"} {
					t.Run(field+"/"+side+"/"+operation+"/"+scenario, func(t *testing.T) {
						mem := &memPositions{}
						minutes := &positionReferenceFixture{}
						h := positionsHandler(t, mem, minutes)
						end := nowFunc().UTC().Truncate(time.Minute)
						nowFunc = func() time.Time { return end.Add(30 * time.Second) }
						bar := mb("150", "150", "50", "100")
						minutes.bars = []chartapi.BarStatus{{Time: end.Add(-time.Minute), Status: chartapi.StatusConfirmed, Bar: &bar}}
						wantError := ""
						switch scenario {
						case "valid", "wrong", "equal":
							older := mb("150", "150", "150", "150")
							minutes.bars = append(minutes.bars, chartapi.BarStatus{Time: end.Add(-2 * time.Minute), Status: chartapi.StatusConfirmed, Bar: &older})
						case "missing":
							minutes.bars = nil
						case "stale":
							minutes.bars[0].Time = end.Add(-61 * time.Minute)
						case "unclosed":
							minutes.bars[0].Time = end
						case "error":
							minutes.err = errors.New("unavailable")
						}
						price := "90"
						if (side == "long") == (field == "target") {
							price = "110"
						}
						if scenario == "wrong" {
							price = map[string]string{"90": "110", "110": "90"}[price]
						}
						if scenario == "equal" {
							price = "100"
						}
						event := predictions.EventStopSet
						if field == "target" {
							event = predictions.EventTargetSet
						}
						f := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "action": {"open"}, "side": {side}, "size_mode": {"quantity"}, "size": {"1"}, "entry": {"market"}}
						if operation == "open" {
							f.Set(field, price)
						} else {
							mem.rows = []predictions.PositionEventRow{{ID: 1, PositionID: 1, Type: predictions.EventOpen, ChartMarket: "upbit", Symbol: "UPBIT:BTCKRW", TF: "1h", Actor: "op@example.com", Side: side, EntryKind: predictions.EntryMarket, Quantity: "1", CreatedAt: nowFunc()}}
							f.Set("action", field)
							f.Set("position", "1")
							f.Set("price", price)
						}
						switch scenario {
						case "wrong", "equal":
							if operation == "open" {
								wantError = map[string]string{"stop": "손절가는 현재가 바깥쪽이어야 합니다", "target": "1차 목표는 현재가 쪽의 반대편이어야 합니다"}[field]
							} else {
								wantError = map[string]string{"stop": "손절가는 바깥쪽이어야 합니다", "target": "1차 목표는 진입가·현재가의 반대편이어야 합니다"}[field]
							}
						case "missing", "stale", "unclosed", "error":
							wantError = "현재가를 확인하지 못해 손절가·목표의 방향을 검사할 수 없습니다. 잠시 후 "
							if operation == "open" {
								wantError += "다시 시도하거나 손절가·목표 없이 여세요."
							} else {
								wantError += "다시 시도하세요."
							}
						}
						before := len(mem.rows)
						w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader)
						if wantError != "" {
							if w.Code != http.StatusUnprocessableEntity || len(mem.rows) != before || !strings.Contains(w.Body.String(), wantError) {
								t.Fatalf("status=%d, rows=%+v, want 422 with %q and no append", w.Code, mem.rows, wantError)
							}
						} else if w.Code != http.StatusOK || len(mem.rows) != 2 || mem.rows[0].Type != predictions.EventOpen || mem.rows[1].Type != event || mem.rows[1].Price != price || mem.rows[1].PositionID != 1 {
							t.Fatalf("status=%d, rows=%+v, want open and %s at %s", w.Code, mem.rows, event, price)
						}
						if minutes.calls != 1 {
							t.Fatalf("bar reads=%d, want 1", minutes.calls)
						}
					})
				}
			}
		}
	}
}

func TestPositionMarketOpenWithoutLevelsDoesNotReadBars(t *testing.T) {
	mem := &memPositions{}
	minutes := &positionReferenceFixture{err: errors.New("unavailable")}
	h := positionsHandler(t, mem, minutes)
	f := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "action": {"open"}, "side": {"long"}, "size_mode": {"quantity"}, "size": {"1"}, "entry": {"market"}}
	w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader)
	if w.Code != http.StatusOK || len(mem.rows) != 1 || mem.rows[0].Type != predictions.EventOpen || minutes.calls != 0 {
		t.Fatalf("status=%d, rows=%+v, reads=%d", w.Code, mem.rows, minutes.calls)
	}
}

func TestPositionNonUSDTBinance(t *testing.T) {
	const why = "가상 포지션은 바이낸스 USDT 마켓에서만 쓸 수 있습니다."
	mem := &memPositions{}
	minutes := &positionReferenceFixture{}
	base, _, _ := binanceChartHandler(t, WithPositions(mem, minutes))
	mem.now = func() time.Time { return nowFunc() }
	h := withOperator(base, "op@example.com")
	t.Run("panel", func(t *testing.T) {
		body := request(t, h, http.MethodGet, "/symbol/chart?market=binance&symbol=ETHBTC&tf=1h", true, http.StatusOK)
		requireText(t, body, why)
		rejectText(t, body, "class=\"chart-pos-new\"")
	})
	t.Run("open", func(t *testing.T) {
		f := url.Values{"market": {"binance"}, "symbol": {"ETHBTC"}, "tf": {"1h"}, "action": {"open"}, "side": {"long"}, "size_mode": {"quantity"}, "size": {"1"}, "entry": {"market"}}
		w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader)
		if w.Code != http.StatusUnprocessableEntity || len(mem.rows) != 0 {
			t.Fatalf("status=%d, rows=%+v", w.Code, mem.rows)
		}
		requireText(t, w.Body.String(), why)
	})
	t.Run("existing position", func(t *testing.T) {
		mem.rows = []predictions.PositionEventRow{{ID: 1, PositionID: 1, Type: predictions.EventOpen, ChartMarket: "binance", Symbol: "BINANCE:ETHBTC", TF: "1h", Actor: "op@example.com", Side: "long", EntryKind: predictions.EntryMarket, Quantity: "1", CreatedAt: nowFunc()}}
		f := url.Values{"market": {"binance"}, "symbol": {"ETHBTC"}, "tf": {"1h"}, "action": {"close"}, "position": {"1"}}
		w := postChart(h, "/symbol/chart/positions", f, true, sameOriginHeader)
		if w.Code != http.StatusOK || len(mem.rows) != 2 || mem.rows[1].Type != predictions.EventClose || mem.rows[1].PositionID != 1 || minutes.calls != 0 {
			t.Fatalf("status=%d, rows=%+v, reads=%d", w.Code, mem.rows, minutes.calls)
		}
	})
}

func TestPositionOverlayAfterLastCandle(t *testing.T) {
	last := z("12:00")
	d := chartData{FirstT: last.Add(-time.Hour).Unix(), LastT: last.Unix(), StepSec: 3600}
	addPositionOverlay(&d, []positionsim.Result{{Fills: []positionsim.Fill{
		{At: last.Add(59 * time.Minute), Kind: positionsim.FillEntry, Price: "100"},
		{At: last.Add(time.Hour), Kind: positionsim.FillEntry, Price: "100"},
	}}})
	if d.Pos == nil || len(d.Pos.Marks) != 2 {
		t.Fatalf("overlay=%+v", d.Pos)
	}
	for i, want := range []string{"진입(시장가)", "진입(시장가) (마지막 봉 이후)"} {
		if got := d.Pos.Marks[i]; got.T != d.LastT || got.Text != want {
			t.Errorf("marker=%+v, want t=%d and text=%q", got, d.LastT, want)
		}
	}
}

func TestPositionActionReference(t *testing.T) {
	const missing = "현재가를 확인하지 못해 손절가·목표의 방향을 검사할 수 없습니다. 잠시 후 다시 시도하세요."
	for _, side := range []string{"long", "short"} {
		for _, tc := range []struct {
			name, action, event string
			ageMinutes          int
			old, recent, price  int // long prices; reflected around 100 for a short
			wantError           string
			reads               int
		}{
			{"move/newer", "stop", predictions.EventStopMoved, 61, 80, 90, 85, "", 1},
			{"move/missing", "stop", predictions.EventStopMoved, 61, 80, 0, 75, missing, 1},
			{"first-stop/newer", "stop", predictions.EventStopSet, 61, 80, 90, 85, "", 1},
			{"first-stop/wrong-side", "stop", predictions.EventStopSet, 61, 90, 80, 85, "손절가는 바깥쪽이어야 합니다", 1},
			{"first-stop/missing", "stop", predictions.EventStopSet, 61, 80, 0, 85, "", 1},
			{"target/newer", "target", predictions.EventTargetSet, 61, 120, 110, 115, "", 1},
			{"target/wrong-side", "target", predictions.EventTargetSet, 61, 110, 120, 115, "1차 목표는 진입가·현재가의 반대편이어야 합니다", 1},
			{"target/missing", "target", predictions.EventTargetSet, 61, 120, 0, 115, "", 1},
			{"limit-partial/newer", "partial", predictions.EventTakePartial, 61, 120, 110, 115, "", 1},
			{"limit-partial/missing", "partial", predictions.EventTakePartial, 61, 120, 0, 115, "", 1},
			{"boundary/fresh", "partial", predictions.EventTakePartial, 60, 120, 130, 125, "", 0},
			{"boundary/stale", "partial", predictions.EventTakePartial, 61, 120, 130, 125, "일부 청산 지정가는 현재가보다 유리한 쪽이어야 합니다", 1},
			{"unfilled/missing", "stop", predictions.EventStopMoved, 0, 0, 0, 85, missing, 1},
			{"unfilled/valid", "stop", predictions.EventStopMoved, 0, 0, 90, 85, "", 1},
			{"unfilled/wrong-side", "stop", predictions.EventStopMoved, 0, 0, 80, 85, "손절가는 바깥쪽이어야 합니다", 1},
		} {
			t.Run(side+"/"+tc.name, func(t *testing.T) {
				priceForSide := func(price int) string {
					if side == "short" {
						price = 200 - price
					}
					return strconv.Itoa(price)
				}
				end := z("12:30")
				mem := &memPositions{rows: seededRows()[:1]}
				open := &mem.rows[0]
				open.Side, open.Quantity = side, "1"
				open.CreatedAt = end.Add(10 * time.Second)
				open.Ladder = []predictions.LadderLevel{{Price: "100", Weight: "1"}}
				minutes := &positionReferenceFixture{}
				if tc.old != 0 {
					at := end.Add(-time.Duration(tc.ageMinutes) * time.Minute)
					open.CreatedAt = at.Add(-90 * time.Second)
					mark := priceForSide(tc.old)
					bar := mb("100", priceForSide(max(100, tc.old)), priceForSide(min(100, tc.old)), mark)
					if side == "short" {
						bar.High, bar.Low = bar.Low, bar.High
					}
					// Confirm the old bar and the next no-trade minute, then
					// leave a gap so replay stops before the recent close.
					minutes.bars = []chartapi.BarStatus{
						{Time: at.Add(-time.Minute), Status: chartapi.StatusNoTrade},
						{Time: at, Status: chartapi.StatusConfirmed, Bar: &bar},
						{Time: at.Add(time.Minute), Status: chartapi.StatusNoTrade},
					}
				}
				if tc.recent != 0 {
					close := priceForSide(tc.recent)
					bar := mb(close, close, close, close)
					minutes.bars = append(minutes.bars, chartapi.BarStatus{Time: end.Add(-time.Minute), Status: chartapi.StatusConfirmed, Bar: &bar})
				}
				if tc.event == predictions.EventStopMoved {
					stop := seededRows()[1]
					stop.CreatedAt, stop.Price = open.CreatedAt, priceForSide(50)
					mem.rows = append(mem.rows, stop)
				}
				h := positionsHandler(t, mem, minutes)
				nowFunc = func() time.Time { return end.Add(30 * time.Second) }
				before := len(mem.rows)
				price := priceForSide(tc.price)
				w := postChart(h, "/symbol/chart/positions", posFormValues("upbit", "position", "1", "action", tc.action, "price", price, "percent", "50"), false, sameOriginHeader)
				if tc.wantError != "" {
					if w.Code != http.StatusUnprocessableEntity || len(mem.rows) != before || !strings.Contains(w.Body.String(), tc.wantError) {
						t.Fatalf("status=%d, rows=%+v, want 422 with %q and no append", w.Code, mem.rows, tc.wantError)
					}
				} else {
					last := mem.rows[len(mem.rows)-1]
					if w.Code != http.StatusSeeOther || len(mem.rows) != before+1 || last.PositionID != 1 || last.Type != tc.event || last.Price != price || (tc.action == "partial" && last.Fraction != "0.5") {
						t.Fatalf("status=%d, rows=%+v, want one appended %s at %s", w.Code, mem.rows, tc.event, price)
					}
				}
				reads := 0
				for _, q := range minutes.queries {
					if q.From.Equal(end.Add(-time.Hour)) && q.To.Equal(end) {
						reads++
					}
				}
				if reads != tc.reads {
					t.Fatalf("reference reads=%d, want %d; queries=%+v", reads, tc.reads, minutes.queries)
				}
			})
		}
	}
}
