package board

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memLines is an in-memory LineSource. It applies the store's own validation
// and stamps created_at from the fixed board clock, like the database does.
type memLines struct {
	rows           []predictions.LineRow
	practiceRows   []predictions.PracticeLineRow
	filters        []predictions.LineFilter
	practiceFilter []predictions.PracticeLineFilter
	failure        error
}

func (m *memLines) InsertLine(_ context.Context, l predictions.Line) (predictions.LineRow, error) {
	if m.failure != nil {
		return predictions.LineRow{}, m.failure
	}
	l = l.Normalized()
	if err := l.Validate(); err != nil {
		return predictions.LineRow{}, err
	}
	row := predictions.LineRow{ID: int64(len(m.rows) + 1), CreatedAt: nowFunc().UTC().Truncate(time.Second), Symbol: l.Symbol, TF: l.TF, Kind: l.Kind, Anchors: l.Anchors}
	if l.Label != "" {
		label := l.Label
		row.Label = &label
	}
	m.rows = append(m.rows, row)
	return row, nil
}

func (m *memLines) ListLines(_ context.Context, f predictions.LineFilter) ([]predictions.LineRow, error) {
	m.filters = append(m.filters, f)
	if m.failure != nil {
		return nil, m.failure
	}
	out := []predictions.LineRow{}
	mode := f.Mode
	if mode == "" {
		mode = predictions.LineModeLive
	}
	for i := len(m.rows) - 1; i >= 0; i-- {
		r := m.rows[i]
		if mode == predictions.LineModeLive && r.ReplayAsOf != nil {
			continue
		}
		if mode == predictions.LineModeReplay && r.ReplayAsOf == nil {
			continue
		}
		active := f.IncludeRetired || r.RetiredAt == nil
		if f.AsOf != nil {
			when := drawnAt(r)
			active = !when.IsZero() && when.Before(*f.AsOf) && (r.RetiredAt == nil || r.RetiredAt.After(*f.AsOf))
		}
		if f.AnchorsThrough != nil && slices.ContainsFunc(r.Anchors, func(a predictions.Anchor) bool {
			return a.At.After(*f.AnchorsThrough)
		}) {
			continue
		}
		if (f.Symbol == "" || r.Symbol == f.Symbol) && (f.TF == "" || r.TF == f.TF) && active {
			out = append(out, r)
		}
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *memLines) RetireLine(_ context.Context, id int64) (predictions.LineRow, error) {
	if m.failure != nil {
		return predictions.LineRow{}, m.failure
	}
	for i := range m.rows {
		if m.rows[i].ID == id {
			if m.rows[i].RetiredAt != nil {
				return predictions.LineRow{}, predictions.ErrLineRetired
			}
			at := nowFunc().UTC()
			m.rows[i].RetiredAt = &at
			return m.rows[i], nil
		}
	}
	return predictions.LineRow{}, predictions.ErrLineNotFound
}

func (m *memLines) InsertPracticeLine(_ context.Context, l predictions.PracticeLine) (predictions.PracticeLineRow, error) {
	if m.failure != nil {
		return predictions.PracticeLineRow{}, m.failure
	}
	l = l.Normalized()
	if err := l.Validate(); err != nil {
		return predictions.PracticeLineRow{}, err
	}
	row := predictions.PracticeLineRow{
		ID: int64(len(m.practiceRows) + 1), CreatedAt: nowFunc().UTC().Truncate(time.Second),
		CursorAt: l.CursorAt, Symbol: l.Symbol, TF: l.TF, Kind: l.Kind, Anchors: l.Anchors,
	}
	if l.Label != "" {
		label := l.Label
		row.Label = &label
	}
	m.practiceRows = append(m.practiceRows, row)
	return row, nil
}

func (m *memLines) ListPracticeLines(_ context.Context, f predictions.PracticeLineFilter) ([]predictions.PracticeLineRow, error) {
	m.practiceFilter = append(m.practiceFilter, f)
	if m.failure != nil {
		return nil, m.failure
	}
	out := []predictions.PracticeLineRow{}
	for i := len(m.practiceRows) - 1; i >= 0; i-- {
		r := m.practiceRows[i]
		if !f.IncludeRetired && r.RetiredAt != nil {
			continue
		}
		if f.AsOf != nil && !r.CursorAt.Before(*f.AsOf) {
			continue
		}
		if f.AnchorsThrough != nil && slices.ContainsFunc(r.Anchors, func(a predictions.Anchor) bool {
			return a.At.After(*f.AnchorsThrough)
		}) {
			continue
		}
		if (f.Symbol == "" || r.Symbol == f.Symbol) && (f.TF == "" || r.TF == f.TF) {
			out = append(out, r)
		}
	}
	if f.Limit > 0 && len(out) > f.Limit {
		out = out[:f.Limit]
	}
	return out, nil
}

func (m *memLines) GetPracticeLine(_ context.Context, id int64) (predictions.PracticeLineRow, error) {
	if m.failure != nil {
		return predictions.PracticeLineRow{}, m.failure
	}
	for _, row := range m.practiceRows {
		if row.ID == id {
			return row, nil
		}
	}
	return predictions.PracticeLineRow{}, predictions.ErrLineNotFound
}

func (m *memLines) RetirePracticeLine(_ context.Context, id int64) (predictions.PracticeLineRow, error) {
	if m.failure != nil {
		return predictions.PracticeLineRow{}, m.failure
	}
	for i := range m.practiceRows {
		if m.practiceRows[i].ID == id {
			if m.practiceRows[i].RetiredAt != nil {
				return predictions.PracticeLineRow{}, predictions.ErrLineRetired
			}
			at := nowFunc().UTC()
			m.practiceRows[i].RetiredAt = &at
			return m.practiceRows[i], nil
		}
	}
	return predictions.PracticeLineRow{}, predictions.ErrLineNotFound
}

// The chart fixture's hourly bars start 2026-01-02T00:00Z; slot n opens n hours later.
var fixtureOpen = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

func fixtureAnchor(slot int, price string) predictions.Anchor {
	return predictions.Anchor{At: fixtureOpen.Add(time.Duration(slot) * time.Hour), Price: price}
}

func savedLine(id int64, createdAt time.Time, kind string, label string, anchors ...predictions.Anchor) predictions.LineRow {
	row := predictions.LineRow{ID: id, CreatedAt: createdAt, Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: kind, Anchors: anchors}
	if label != "" {
		row.Label = &label
	}
	return row
}

func linesHandler(t *testing.T, lines *memLines) http.Handler {
	t.Helper()
	return chartHandler(t, newChartUpstream(t), WithChartLines(lines))
}

func postChart(h http.Handler, path string, form url.Values, hx bool, origin string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	if hx {
		r.Header.Set("HX-Request", "true")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

const sameOriginHeader = "http://example.com"

func lineForm(kind string, pts ...[2]string) url.Values {
	f := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "kind": {kind}}
	for i, p := range pts {
		f.Set("t"+strconv.Itoa(i+1), p[0])
		f.Set("p"+strconv.Itoa(i+1), p[1])
	}
	return f
}

func unix(slot int) string {
	return strconv.FormatInt(fixtureOpen.Add(time.Duration(slot)*time.Hour).Unix(), 10)
}

// --- pure placement and rule ------------------------------------------------

func TestPlaceDrawnLinesAreExactAndLinearInTheSlot(t *testing.T) {
	axis := slotAxis{First: fixtureOpen, Step: time.Hour}
	created := fixtureOpen.Add(3*time.Hour + 30*time.Minute)

	trend, ok := placeDrawn(savedLine(1, created, "trend", "", fixtureAnchor(1, "64400000"), fixtureAnchor(9, "64800000")), axis)
	if !ok || len(trend.Lines) != 1 || trend.Start != 3 {
		t.Fatalf("trend = %+v ok=%v", trend, ok)
	}
	// 400,000 over 8 slots: 50,000 per slot, also before the first anchor and past the second.
	for slot, want := range map[int]string{1: "64400000", 5: "64600000", 9: "64800000", 11: "64900000", 0: "64350000"} {
		wantPrice(t, "trend@"+strconv.Itoa(slot), trend.Lines[0].Line.At(slot), want)
	}

	horizontal, ok := placeDrawn(savedLine(2, created, "horizontal", "", fixtureAnchor(2, "64600000.5")), axis)
	if !ok || len(horizontal.Lines) != 1 {
		t.Fatalf("horizontal = %+v", horizontal)
	}
	for _, slot := range []int{0, 2, 40} {
		wantPrice(t, "horizontal", horizontal.Lines[0].Line.At(slot), "64600000.5")
	}

	// The third anchor above the base line makes the parallel the upper side...
	up, ok := placeDrawn(savedLine(3, created, "channel", "", fixtureAnchor(1, "64400000"), fixtureAnchor(9, "64800000"), fixtureAnchor(5, "65000000")), axis)
	if !ok || len(up.Lines) != 2 || up.Lines[0].Role != "upper" || up.Lines[1].Role != "lower" {
		t.Fatalf("channel = %+v", up)
	}
	wantPrice(t, "upper@5", up.Lines[0].Line.At(5), "65000000")
	wantPrice(t, "upper@11", up.Lines[0].Line.At(11), "65300000")
	wantPrice(t, "lower@5", up.Lines[1].Line.At(5), "64600000")
	if up.Lines[0].From != 1 || up.Lines[1].From != 1 {
		t.Errorf("channel lines start at %d/%d, want the earliest anchor 1", up.Lines[0].From, up.Lines[1].From)
	}
	// ...and below it, the lower side.
	down, ok := placeDrawn(savedLine(4, created, "channel", "", fixtureAnchor(1, "64400000"), fixtureAnchor(9, "64800000"), fixtureAnchor(5, "64000000")), axis)
	if !ok || down.Lines[0].Role != "upper" {
		t.Fatalf("channel = %+v", down)
	}
	wantPrice(t, "upper@5 (base)", down.Lines[0].Line.At(5), "64600000")
	wantPrice(t, "lower@5 (parallel)", down.Lines[1].Line.At(5), "64000000")
}

func TestPlaceDrawnRefusesWhatItCannotPlaceExactly(t *testing.T) {
	axis := slotAxis{First: fixtureOpen, Step: time.Hour}
	created := fixtureOpen.Add(time.Hour)
	off := predictions.Anchor{At: fixtureOpen.Add(90 * time.Minute), Price: "1"}
	for name, row := range map[string]predictions.LineRow{
		"anchor between bars": savedLine(1, created, "horizontal", "", off),
		"float price":         savedLine(2, created, "horizontal", "", fixtureAnchor(1, "1e5")),
		"wrong anchor count":  savedLine(3, created, "trend", "", fixtureAnchor(1, "5")),
		"same slot":           savedLine(4, created, "trend", "", fixtureAnchor(1, "5"), fixtureAnchor(1, "6")),
		"channel on the line": savedLine(5, created, "channel", "", fixtureAnchor(0, "100"), fixtureAnchor(4, "108"), fixtureAnchor(2, "104")),
		"unknown kind":        savedLine(6, created, "ray", "", fixtureAnchor(1, "5")),
	} {
		if _, ok := placeDrawn(row, axis); ok {
			t.Errorf("%s was placed", name)
		}
	}
}

func TestSlotOfFloorsAndSlotNeedsABarOpen(t *testing.T) {
	axis := slotAxis{First: fixtureOpen, Step: time.Hour}
	for _, tc := range []struct {
		at   time.Duration
		want int
	}{{0, 0}, {59 * time.Minute, 0}, {time.Hour, 1}, {3*time.Hour + 30*time.Minute, 3}, {-time.Minute, -1}, {-time.Hour, -1}, {-90 * time.Minute, -2}} {
		if got := axis.SlotOf(fixtureOpen.Add(tc.at)); got != tc.want {
			t.Errorf("SlotOf(%v) = %d, want %d", tc.at, got, tc.want)
		}
	}
	if _, ok := axis.Slot(fixtureOpen.Add(time.Minute)); ok {
		t.Error("Slot accepted a time between bars")
	}
	if s, ok := axis.Slot(fixtureOpen.Add(-2 * time.Hour)); !ok || s != -2 {
		t.Errorf("Slot(-2h) = %d, %v", s, ok)
	}
}

// --- the board page, with saved lines ---------------------------------------

func TestChartJudgesASavedTrendLineWithTheClosedBarRules(t *testing.T) {
	// Saved 03:30Z, so only bars that closed after it count: slots 4 onward.
	// Line 64,400,000 at 01:00Z rising 50,000 a slot. Closes: 04:00Z 64.35M is
	// below the line (64.55M), 05:00Z 64.80M above (64.60M), 07:00Z, 09:00Z
	// above, 11:00Z 64.70M below the line (64.90M). The 06:00Z bar is absent,
	// 08:00Z has no prices and 10:00Z is only partly covered: three unknowns.
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(7, fixtureOpen.Add(3*time.Hour+30*time.Minute), "trend", "상승 지지", fixtureAnchor(1, "64400000"), fixtureAnchor(9, "64800000")),
	}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		`<th scope="row">그린 선 #7 추세선 · 상승 지지 (drawn-v1)</th><td>64,900,000</td><td>마감 아래 · 종가 64,700,000</td>`,
		`<td>첫 돌파 01-02 14:00 KST 봉 (위로 마감) · 돌파 후 재진입 01-02 20:00 KST 봉 / 첫 돌파 01-02 13:00 KST 봉 (아래로 마감) · 돌파 후 재진입 01-02 14:00 KST 봉 · 불명 봉 3개는 판단에서 제외</td><td>형성 중: 불명</td>`,
		`data-line="drawn-trend"`,
	)
	d := chartJSON(t, body)
	if len(d.Drawn) != 1 || d.Drawn[0].ID != 7 || len(d.Drawn[0].Segs) != 1 {
		t.Fatalf("drawn = %+v", d.Drawn)
	}
	seg := d.Drawn[0].Segs[0]
	// Drawn from the first anchor (01:00Z) to the last slot (11:00Z), exact prices as floats for placing only.
	if seg.T1 != fixtureOpen.Add(time.Hour).Unix() || seg.T2 != d.LastT || seg.Y1 != 64400000 || seg.Y2 != 64900000 || len(d.Drawn[0].Pts) != 2 {
		t.Errorf("segment = %+v anchors=%+v", seg, d.Drawn[0].Pts)
	}
	if got := lines.filters[0]; got.Symbol != "UPBIT:BTCKRW" || got.TF != "1h" || got.IncludeRetired {
		t.Errorf("list filter = %+v, want the active lines of this chart", got)
	}
}

func TestChartJudgesASavedChannelOneDirectionPerSide(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(3, fixtureOpen.Add(3*time.Hour+30*time.Minute), "channel", "", fixtureAnchor(1, "64400000"), fixtureAnchor(9, "64800000"), fixtureAnchor(5, "65000000")),
	}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		// Upper line 65,000,000 at 05:00Z rising 50,000: never closed above it; last close below.
		`<th scope="row">그린 선 #3 채널 상단 (drawn-v1)</th><td>65,300,000</td><td>마감 아래 · 종가 64,700,000</td><td>돌파 없음 · 불명 봉 3개는 판단에서 제외</td>`,
		// Lower line is the base line: closed below it at 13:00 KST, back at 14:00 KST.
		`<th scope="row">그린 선 #3 채널 하단 (drawn-v1)</th><td>64,900,000</td><td>마감 아래 · 종가 64,700,000</td><td>첫 돌파 01-02 13:00 KST 봉 (아래로 마감) · 돌파 후 재진입 01-02 14:00 KST 봉 · 불명 봉 3개는 판단에서 제외</td>`,
		`data-line="drawn-upper"`, `data-line="drawn-lower"`,
	)
	d := chartJSON(t, body)
	if len(d.Drawn) != 1 || len(d.Drawn[0].Segs) != 2 || d.Drawn[0].Segs[0].Role != "upper" || d.Drawn[0].Segs[0].Y2 != 65300000 || d.Drawn[0].Segs[1].Y2 != 64900000 {
		t.Errorf("channel drawn = %+v", d.Drawn)
	}
}

func TestSavedHorizontalLineIgnoresBarsThatClosedBeforeItWasSaved(t *testing.T) {
	// Saved 05:30Z: the 05:00Z close (64.80M) is above 64.6M but the operator
	// had seen it, so the first close above is the 07:00Z bar.
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(2, fixtureOpen.Add(5*time.Hour+30*time.Minute), "horizontal", "", fixtureAnchor(2, "64600000")),
	}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		`<th scope="row">그린 선 #2 수평선 (drawn-v1)</th><td>64,600,000</td><td>마감 위 · 종가 64,700,000</td><td>첫 돌파 01-02 16:00 KST 봉 (위로 마감) · 불명 봉 3개는 판단에서 제외</td>`)
	d := chartJSON(t, body)
	// A horizontal line spans the whole chart.
	if seg := d.Drawn[0].Segs[0]; seg.T1 != d.FirstT || seg.T2 != d.LastT || seg.Y1 != 64600000 || seg.Y2 != 64600000 {
		t.Errorf("horizontal segment = %+v", seg)
	}
}

func TestSavedLineSavedAfterTheLastBarJudgesNothingYet(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(1, fixtureOpen.Add(12*time.Hour+10*time.Minute), "horizontal", "", fixtureAnchor(2, "64600000")),
	}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `<th scope="row">그린 선 #1 수평선 (drawn-v1)</th><td>64,600,000</td><td>마감 위 · 종가 64,700,000</td><td>돌파 없음</td>`)
	rejectText(t, body, "첫 돌파 01-02 16:00 KST 봉 (위로 마감) · 불명")
}

func TestSavedLineThatDoesNotMatchTheBarsIsNotJudged(t *testing.T) {
	odd := predictions.Anchor{At: fixtureOpen.Add(150 * time.Minute), Price: "64600000"}
	lines := &memLines{rows: []predictions.LineRow{savedLine(5, fixtureOpen, "horizontal", "", odd)}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "그린 선 1개는 앵커 시각이 이 차트의 봉 시작과 맞지 않아 표시하지도 판단하지도 않았습니다")
	// It is still listed, so the operator can retire it, but never drawn or judged.
	requireText(t, body, `data-line-id="5"`)
	rejectText(t, body, "그린 선 #5 수평선 (drawn-v1)")
	if d := chartJSON(t, body); len(d.Drawn) != 0 {
		t.Errorf("drawn = %+v", d.Drawn)
	}
}

func TestChartListsActiveLinesWithRetireFormsAndTheDrawingForm(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(1, fixtureOpen.Add(3*time.Hour), "trend", "", fixtureAnchor(1, "64400000"), fixtureAnchor(9, "64800000")),
		savedLine(2, fixtureOpen.Add(4*time.Hour), "horizontal", "지지", fixtureAnchor(2, "64000000")),
	}}
	retired := time.Now()
	lines.rows[0].RetiredAt = &retired
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		`aria-label="그린 선"`,
		`<tr data-line-id="2"><th scope="row">그린 선 #2 수평선 · 지지</th>`,
		`01-02 11:00 KST · 64,000,000`,
		`hx-post="/symbol/chart/lines/retire"`, `name="id" value="2"`,
		// The drawing form is hidden until chart.js shows it, posts plain without htmx, and carries the chart identity.
		`<form class="chart-draw" hidden method="post" action="/symbol/chart/lines" hx-post="/symbol/chart/lines"`,
		`name="market" value="upbit"`, `name="symbol" value="KRW-BTC"`, `name="tf" value="1h"`,
		`value="horizontal"`, `value="trend"`, `value="channel"`,
	)
	rejectText(t, body, `data-line-id="1"`, "그린 선 #1")
	// Without drawing configured nothing of this shows.
	plain := request(t, chartHandler(t, newChartUpstream(t)), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	rejectText(t, plain, "chart-draw", `aria-label="그린 선"`, "/symbol/chart/lines")
}

func TestChartLineListFailureIsNamedAndTheChartStillDraws(t *testing.T) {
	lines := &memLines{failure: errors.New("db down")}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "그린 선을 불러오지 못했습니다", `aria-label="선 상태"`)
	rejectText(t, body, "chart-draw", "db down")
}

func TestOnlyContinuousMarketsOfferDrawing(t *testing.T) {
	lines := &memLines{}
	h := linesHandler(t, lines)
	// The KR chart reads bars in order; a line anchored by time has no exact slot there.
	request(t, h, http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1h", true, http.StatusOK)
	if len(lines.filters) != 0 {
		t.Errorf("KR chart read saved lines: %+v", lines.filters)
	}
	f := lineForm("horizontal", [2]string{unix(2), "64600000"})
	f.Set("market", "kr")
	f.Set("symbol", "005930")
	if w := postChart(h, "/symbol/chart/lines", f, true, sameOriginHeader); w.Code != http.StatusNotFound || len(lines.rows) != 0 {
		t.Errorf("KR save = %d, rows %d", w.Code, len(lines.rows))
	}
}

// --- saving and retiring ----------------------------------------------------

func TestSaveStoresTheLineStampsItAndAnswersWithThePanel(t *testing.T) {
	lines := &memLines{}
	h := linesHandler(t, lines)
	// The channel's base anchors arrive in the wrong order and with a label to trim.
	f := lineForm("channel", [2]string{unix(9), "64800000"}, [2]string{unix(1), "64400000"}, [2]string{unix(5), "65000000"})
	f.Set("label", "  4시간 채널 ")
	w := postChart(h, "/symbol/chart/lines", f, true, sameOriginHeader)
	if w.Code != http.StatusOK || w.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("save = %d, referrer %q: %s", w.Code, w.Header().Get("Referrer-Policy"), w.Body.String())
	}
	if len(lines.rows) != 1 {
		t.Fatalf("stored %d lines", len(lines.rows))
	}
	row := lines.rows[0]
	if row.Symbol != "UPBIT:BTCKRW" || row.TF != "1h" || row.Kind != "channel" || row.Label == nil || *row.Label != "4시간 채널" ||
		row.Anchors[0].Price != "64400000" || row.Anchors[1].Price != "64800000" || row.Anchors[2].Price != "65000000" || !row.CreatedAt.Equal(nowFunc().UTC().Truncate(time.Second)) {
		t.Errorf("stored = %+v", row)
	}
	// The answer is the chart panel again, with the new line already judged.
	requireText(t, w.Body.String(), `id="symbol-chart"`, "선 #1을 저장했습니다", "그린 선 #1 채널 · 4시간 채널", `data-line-id="1"`)
	rejectText(t, w.Body.String(), "<!doctype")
}

func TestSaveWithoutHTMXRedirectsBackToTheChartPage(t *testing.T) {
	lines := &memLines{}
	h := linesHandler(t, lines)
	w := postChart(h, "/symbol/chart/lines", lineForm("horizontal", [2]string{unix(2), "64600000"}), false, sameOriginHeader)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/symbol/chart?market=upbit&symbol=KRW-BTC&tf=1h" || len(lines.rows) != 1 {
		t.Errorf("plain save = %d to %q, rows %d", w.Code, w.Header().Get("Location"), len(lines.rows))
	}
	// A plain refusal shows the whole page with the reason, not a redirect.
	w = postChart(h, "/symbol/chart/lines", lineForm("horizontal"), false, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "<!doctype") || len(lines.rows) != 1 {
		t.Errorf("plain refusal = %d rows %d", w.Code, len(lines.rows))
	}
}

func TestSaveRefusesForeignOriginsAndBadInputsAndStoresNothing(t *testing.T) {
	lines := &memLines{}
	h := linesHandler(t, lines)
	good := func() url.Values {
		return lineForm("trend", [2]string{unix(1), "64400000"}, [2]string{unix(9), "64800000"})
	}
	for name, tc := range map[string]struct {
		origin string
		form   func() url.Values
		want   int
		text   string
	}{
		"no origin":      {"", good, http.StatusNotFound, ""},
		"null origin":    {"null", good, http.StatusNotFound, ""},
		"foreign origin": {"http://evil.example", good, http.StatusNotFound, ""},
		"bad market":     {sameOriginHeader, func() url.Values { f := good(); f.Set("market", "nope"); return f }, http.StatusNotFound, ""},
		"bad tf":         {sameOriginHeader, func() url.Values { f := good(); f.Set("tf", "5m"); return f }, http.StatusNotFound, ""},
		"unknown kind":   {sameOriginHeader, func() url.Values { f := good(); f.Set("kind", "ray"); return f }, http.StatusUnprocessableEntity, "선 종류를 고르세요"},
		"extra point":    {sameOriginHeader, func() url.Values { f := good(); f.Set("kind", "horizontal"); return f }, http.StatusUnprocessableEntity, "이 종류에는 점 1개만 필요합니다"},
		"missing time":   {sameOriginHeader, func() url.Values { f := good(); f.Del("t2"); return f }, http.StatusUnprocessableEntity, "점 2의 시각을 읽을 수 없습니다"},
		"text time":      {sameOriginHeader, func() url.Values { f := good(); f.Set("t1", "noon"); return f }, http.StatusUnprocessableEntity, "점 1의 시각을 읽을 수 없습니다"},
		"off-grid time":  {sameOriginHeader, func() url.Values { f := good(); f.Set("t1", strconv.FormatInt(fixtureOpen.Unix()+60, 10)); return f }, http.StatusUnprocessableEntity, "규칙에 맞지 않습니다"},
		"float price":    {sameOriginHeader, func() url.Values { f := good(); f.Set("p2", "1e9"); return f }, http.StatusUnprocessableEntity, "규칙에 맞지 않습니다"},
		"zero price":     {sameOriginHeader, func() url.Values { f := good(); f.Set("p2", "0"); return f }, http.StatusUnprocessableEntity, "규칙에 맞지 않습니다"},
		"same bar twice": {sameOriginHeader, func() url.Values { f := good(); f.Set("t2", f.Get("t1")); return f }, http.StatusUnprocessableEntity, "규칙에 맞지 않습니다"},
		"channel flat": {sameOriginHeader, func() url.Values {
			return lineForm("channel", [2]string{unix(1), "100"}, [2]string{unix(5), "104"}, [2]string{unix(3), "102"})
		}, http.StatusUnprocessableEntity, "규칙에 맞지 않습니다"},
	} {
		w := postChart(h, "/symbol/chart/lines", tc.form(), true, tc.origin)
		if w.Code != tc.want || (tc.text != "" && !strings.Contains(w.Body.String(), tc.text)) {
			t.Errorf("%s: %d %.200s, want %d %q", name, w.Code, w.Body.String(), tc.want, tc.text)
		}
	}
	if len(lines.rows) != 0 {
		t.Errorf("%d lines stored by refused posts", len(lines.rows))
	}
	// A GET cannot save, and the routes are off without a line source.
	request(t, h, http.MethodGet, "/symbol/chart/lines", false, http.StatusMethodNotAllowed)
	off := chartHandler(t, newChartUpstream(t))
	if w := postChart(off, "/symbol/chart/lines", good(), true, sameOriginHeader); w.Code != http.StatusNotFound {
		t.Errorf("save without a line source = %d", w.Code)
	}
}

func TestSaveStoreFailureIsNamedAndNothingIsClaimed(t *testing.T) {
	lines := &memLines{failure: errors.New("secret dsn detail")}
	h := linesHandler(t, lines)
	w := postChart(h, "/symbol/chart/lines", lineForm("horizontal", [2]string{unix(2), "64600000"}), true, sameOriginHeader)
	body := w.Body.String()
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("code = %d", w.Code)
	}
	requireText(t, body, "선을 저장하지 못했습니다")
	rejectText(t, body, "저장했습니다", "secret dsn detail")

	var rejected = &predictions.Rejected{Constraint: "chart_lines_aligned"}
	lines.failure = rejected
	w = postChart(h, "/symbol/chart/lines", lineForm("horizontal", [2]string{unix(2), "64600000"}), true, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity || !strings.Contains(w.Body.String(), "DB가 거부했습니다(aligned)") {
		t.Errorf("rejected = %d %.200s", w.Code, w.Body.String())
	}
}

func TestRetireRemovesTheLineFromTheChartAndTheStatusPanel(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(4, fixtureOpen.Add(5*time.Hour+30*time.Minute), "horizontal", "", fixtureAnchor(2, "64600000")),
	}}
	h := linesHandler(t, lines)
	before := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, before, "그린 선 #4 수평선 (drawn-v1)")

	form := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "id": {"4"}}
	w := postChart(h, "/symbol/chart/lines/retire", form, true, sameOriginHeader)
	if w.Code != http.StatusOK || lines.rows[0].RetiredAt == nil {
		t.Fatalf("retire = %d, retired %v: %s", w.Code, lines.rows[0].RetiredAt, w.Body.String())
	}
	requireText(t, w.Body.String(), "선 #4을 해제했습니다")
	rejectText(t, w.Body.String(), "(drawn-v1)", `data-line-id="4"`)
	if d := chartJSON(t, w.Body.String()); len(d.Drawn) != 0 {
		t.Errorf("drawn after retire = %+v", d.Drawn)
	}

	// A second retire changes nothing and says so; an unknown id is not found.
	w = postChart(h, "/symbol/chart/lines/retire", form, true, sameOriginHeader)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "이미 해제되어 있습니다") {
		t.Errorf("second retire = %d %.200s", w.Code, w.Body.String())
	}
	form.Set("id", "99")
	if w = postChart(h, "/symbol/chart/lines/retire", form, true, sameOriginHeader); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "찾을 수 없습니다") {
		t.Errorf("unknown id = %d", w.Code)
	}
	for _, id := range []string{"", "0", "-1", "x", "1.5"} {
		form.Set("id", id)
		if w = postChart(h, "/symbol/chart/lines/retire", form, true, sameOriginHeader); w.Code != http.StatusNotFound {
			t.Errorf("id %q = %d, want 404", id, w.Code)
		}
	}
	form.Set("id", "4")
	if w = postChart(h, "/symbol/chart/lines/retire", form, true, "http://evil.example"); w.Code != http.StatusNotFound {
		t.Errorf("foreign origin retire = %d", w.Code)
	}
}

func TestRetireWithoutHTMXRedirectsBack(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{savedLine(1, fixtureOpen, "horizontal", "", fixtureAnchor(2, "64600000"))}}
	h := linesHandler(t, lines)
	form := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "id": {"1"}}
	w := postChart(h, "/symbol/chart/lines/retire", form, false, sameOriginHeader)
	if w.Code != http.StatusSeeOther || lines.rows[0].RetiredAt == nil {
		t.Errorf("plain retire = %d, retired %v", w.Code, lines.rows[0].RetiredAt)
	}
}

func TestChartPageSetsTheReferrerPolicyThePlainFormNeeds(t *testing.T) {
	h := linesHandler(t, &memLines{})
	r := httptestGet(h, chartPath+"1h")
	if r.Header().Get("Referrer-Policy") != "same-origin" {
		t.Errorf("Referrer-Policy = %q, want same-origin so a plain post keeps its Origin", r.Header().Get("Referrer-Policy"))
	}
}

func TestChartScriptKeepsTheDrawingFormOutOfNoScriptPages(t *testing.T) {
	// The form is hidden in markup and only chart.js shows it: without script
	// there is nothing to click.
	body := request(t, linesHandler(t, &memLines{}), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `<form class="chart-draw" hidden`)
}

// A saved line whose anchors lie after the last bar draws nothing: it must not
// reach the browser as a line with null segments (chart.js would throw).
func TestSavedLineBeyondTheLastBarIsNotPublishedAsADrawnLine(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(6, fixtureOpen, "trend", "", fixtureAnchor(40, "64600000"), fixtureAnchor(50, "64800000")),
	}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	if strings.Contains(body, `"segs":null`) {
		t.Errorf("a line with no drawable segment is published with null segs")
	}
	if d := chartJSON(t, body); len(d.Drawn) != 0 {
		t.Errorf("drawn = %+v", d.Drawn)
	}
	requireText(t, body, "그린 선 1개는 앵커가 이 차트 구간 뒤쪽이라 그리지 않았습니다")
	requireText(t, body, `data-line-id="6"`)
}

func TestRetireOnAnotherChartCannotRetireThisChartsLine(t *testing.T) {
	other := savedLine(7, fixtureOpen.Add(5*time.Hour+30*time.Minute), "horizontal", "", fixtureAnchor(2, "3000000"))
	other.Symbol = "UPBIT:ETHKRW"
	lines := &memLines{rows: []predictions.LineRow{other}}
	form := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "id": {"7"}}
	w := postChart(linesHandler(t, lines), "/symbol/chart/lines/retire", form, true, sameOriginHeader)
	if w.Code != http.StatusNotFound || lines.rows[0].RetiredAt != nil {
		t.Errorf("retire of another symbol's line = %d, retired %v", w.Code, lines.rows[0].RetiredAt)
	}
}

func TestLineSavedBeforeTheChartWindowIsLabelledWindowLimited(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(8, fixtureOpen.Add(-5*time.Hour), "horizontal", "", fixtureAnchor(2, "64600000")),
		savedLine(9, fixtureOpen.Add(5*time.Hour+30*time.Minute), "horizontal", "", fixtureAnchor(2, "64600000")),
	}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, "그린 선 1개는 저장 시각이 이 차트 구간보다 앞서, 구간 앞의 봉은 판단에서 빠졌습니다")
	requireText(t, body, "저장한 시각이 속한 봉 이후에 마감한 1h 봉의 종가로 판단합니다")
}

// More than MaxListLimit newer retired lines must not stop an old active line,
// still listed with its 해제 button, from being retired.
func TestRetireStillWorksWhenManyNewerRetiredLinesExist(t *testing.T) {
	lines := &memLines{rows: []predictions.LineRow{savedLine(1, fixtureOpen.Add(5*time.Hour+30*time.Minute), "horizontal", "", fixtureAnchor(2, "64600000"))}}
	at := fixtureOpen
	for i := 0; i < predictions.MaxListLimit+5; i++ {
		row := savedLine(int64(100+i), fixtureOpen.Add(6*time.Hour), "horizontal", "", fixtureAnchor(2, "64600000"))
		row.RetiredAt = &at
		lines.rows = append(lines.rows, row)
	}
	form := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "id": {"1"}}
	w := postChart(linesHandler(t, lines), "/symbol/chart/lines/retire", form, true, sameOriginHeader)
	if w.Code != http.StatusOK || lines.rows[0].RetiredAt == nil {
		t.Errorf("retire = %d, retired %v", w.Code, lines.rows[0].RetiredAt)
	}
}

// --- replay lines (hk 9263) -------------------------------------------------

func replaySavedLine(row predictions.LineRow, asOf time.Time) predictions.LineRow {
	row.ReplayAsOf = &asOf
	return row
}

func TestChartJudgesReplayLineFromAsOfNotSavedAt(t *testing.T) {
	// Saved 12:10Z (after the last bar) but replayed at 04:30Z: the 05:00Z bar
	// between as_of and now closes above 64.6M and is the first breakout. Held
	// to created_at instead, the line would judge no bar at all.
	asOf := fixtureOpen.Add(4*time.Hour + 30*time.Minute)
	row := replaySavedLine(savedLine(9, fixtureOpen.Add(12*time.Hour+10*time.Minute), "horizontal", "", fixtureAnchor(2, "64600000")), asOf)
	lines := &memLines{rows: []predictions.LineRow{row}}
	body := request(t, linesHandler(t, lines), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		`<th scope="row">그린 선 #9 수평선 (drawn-v1)</th><td>64,600,000</td><td>마감 위 · 종가 64,700,000</td><td>첫 돌파 01-02 14:00 KST 봉 (위로 마감) · 불명 봉 3개는 판단에서 제외</td>`,
		`data-replay-line-id="9"`,
		`aria-label="리플레이 선"`,
		`as_of 01-02 13:30 KST`,
		`name="id" value="9"`,
	)
	rejectText(t, body, `data-line-id="9"`, `그린 선 #9 수평선 (drawn-v1)</th><td>64,600,000</td><td>마감 위 · 종가 64,700,000</td><td>돌파 없음`)
	if len(lines.filters) == 0 || lines.filters[0].Mode != predictions.LineModeAll {
		t.Errorf("line list filter = %+v, want mode all", lines.filters)
	}
}

func TestBoardLineListSeparatesReplayLinesAndRetiresThem(t *testing.T) {
	asOf := fixtureOpen.Add(3 * time.Hour)
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(7, fixtureOpen.Add(4*time.Hour), "horizontal", "지지", fixtureAnchor(2, "64000000")),
		replaySavedLine(savedLine(8, fixtureOpen.Add(9*time.Hour), "horizontal", "리플레이 지지", fixtureAnchor(2, "64600000")), asOf),
	}}
	h := linesHandler(t, lines)
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body,
		`aria-label="그린 선"`,
		`<tr data-line-id="7"><th scope="row">그린 선 #7 수평선 · 지지</th>`,
		`<details class="chart-replay-lines" aria-label="리플레이 선">`,
		`리플레이 선 1개`,
		`<tr data-replay-line-id="8"><th scope="row">그린 선 #8 수평선 · 리플레이 지지</th>`,
		`as_of 01-02 12:00 KST`,
	)
	rejectText(t, body, `data-line-id="8"`, `<tr data-replay-line-id="7"`)
	form := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "id": {"8"}}
	w := postChart(h, "/symbol/chart/lines/retire", form, true, sameOriginHeader)
	if w.Code != http.StatusOK || lines.rows[1].RetiredAt == nil {
		t.Fatalf("retire replay line = %d, retired %v: %s", w.Code, lines.rows[1].RetiredAt, w.Body.String())
	}
	rejectText(t, w.Body.String(), `data-replay-line-id="8"`)
}
