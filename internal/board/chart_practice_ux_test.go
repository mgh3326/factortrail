package board

import (
	"bytes"
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func practiceSeriesHandler(t *testing.T, count int) http.Handler {
	t.Helper()
	source := practiceChartSource{}
	for i := 0; i < count; i++ {
		at := practiceBase.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "102", Low: "98", Close: "101"},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	nowFunc = func() time.Time { return practiceBase.Add(time.Duration(count)*time.Hour + 15*time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com")
}

func TestPracticeDefaultCursorStartsSixtyBarsBeforeTheEnd(t *testing.T) {
	for _, tc := range []struct{ count, wantIndex int }{
		{61, 0}, {121, 60}, {130, 69},
	} {
		t.Run(strconv.Itoa(tc.count)+" bars", func(t *testing.T) {
			h := practiceSeriesHandler(t, tc.count)
			page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", "", 0), false, http.StatusOK)
			d := chartJSON(t, page)
			wantAt := practiceBase.Add(time.Duration(tc.wantIndex) * time.Hour)
			if d.LastT != wantAt.Unix() || len(d.Bars) != tc.wantIndex+1 {
				t.Fatalf("default cursor last=%d bars=%d, want slot %d (%d bars)", d.LastT, len(d.Bars), tc.wantIndex, tc.wantIndex+1)
			}
			if tc.wantIndex >= practiceDefaultLookback && len(d.Bars)-1 < practiceDefaultLookback {
				t.Fatalf("only %d bars before the cursor, want at least %d", len(d.Bars)-1, practiceDefaultLookback)
			}
			// An explicit start still picks that bar instead of the default.
			startAt := practiceBase.Add(10 * time.Hour).In(kst).Format(practiceDateTime)
			explicit := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", "", 0)+"&start="+url.QueryEscape(startAt), false, http.StatusOK)
			if got := chartJSON(t, explicit).LastT; got != practiceBase.Add(10*time.Hour).Unix() {
				t.Fatalf("explicit start last=%d, want slot 10", got)
			}
		})
	}
}

func TestPracticeSnapUsesNearestClosedBarAtOrBefore(t *testing.T) {
	bars := []chartBar{
		{At: practiceBase, End: practiceBase.Add(4 * time.Hour)},
		{At: practiceBase.Add(4 * time.Hour), End: practiceBase.Add(8 * time.Hour)},
		{At: practiceBase.Add(8 * time.Hour), End: practiceBase.Add(12 * time.Hour)},
	}
	for _, tc := range []struct {
		at   time.Time
		want int
	}{
		{practiceBase, 0},
		{practiceBase.Add(3*time.Hour + 30*time.Minute), 0},
		{practiceBase.Add(4 * time.Hour), 1},
		{practiceBase.Add(10 * time.Hour), 2},
		{practiceBase.Add(20 * time.Hour), 2},
		{practiceBase.Add(-time.Hour), 0},
	} {
		if got := practiceSnapIndex(bars, tc.at); got != tc.want {
			t.Errorf("snap(%s) = %d, want %d", tc.at, got, tc.want)
		}
	}
	for _, tc := range []struct {
		cutoff time.Time
		want   int
	}{
		{practiceBase.Add(4 * time.Hour), 0},
		{practiceBase.Add(8 * time.Hour), 1},
		{practiceBase.Add(20 * time.Hour), 2},
		{practiceBase.Add(3 * time.Hour), -1},
	} {
		if got := practiceCutoffIndex(bars, tc.cutoff); got != tc.want {
			t.Errorf("cutoff(%s) = %d, want %d", tc.cutoff, got, tc.want)
		}
	}
}

// practiceTFSignal serves bars on the requested timeframe grid.
type practiceTFSignal struct{ now time.Time }

func (s practiceTFSignal) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	step := chartStep(q.TF)
	end := q.Until.UTC()
	if end.IsZero() {
		end = s.now.UTC()
	}
	end = end.Truncate(step)
	start := q.From.UTC().Truncate(step)
	if start.IsZero() {
		start = end.Add(-400 * step)
	}
	var bars []chartseries.Bar
	for at := start; at.Before(end); at = at.Add(step) {
		bars = append(bars, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "102", Low: "98", Close: "101"},
			End: at.Add(step), Complete: true,
		})
	}
	return chartseries.Result{Bars: bars}, nil
}

func TestPracticeTimeframeLinksKeepCursorAndSnap(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{rows: []predictions.PracticeRow{{
		ID: 1, OwnerEmail: "op@example.com", Market: "upbit", Symbol: "KRW-BTC", TF: "1h",
		CursorAt: now.Add(-5 * time.Hour), Kind: "order_block", Direction: "bull",
		Top: "102", Bottom: "98", Stop: "95", Target: "120", Deadline: 8,
	}}}
	h, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, "op@example.com")
	cursor := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(cursor.Unix(), 10), 0), false, http.StatusOK)
	requireText(t, page, `class="active" aria-current="true">1h</a>`)
	for _, tf := range []string{"1h", "4h", "12h", "1d"} {
		link := practicePageLink(t, page, tf)
		parsed, err := url.Parse(link)
		if err != nil {
			t.Fatal(err)
		}
		q := parsed.Query()
		if q.Get("tf") != tf || q.Get("cursor") != strconv.FormatInt(cursor.Unix(), 10) || q.Get("practice") != "1" ||
			q.Get("cutoff") != strconv.FormatInt(cursor.Add(time.Hour).Unix(), 10) {
			t.Errorf("%s link = %q", tf, link)
		}
	}
	fourHour := request(t, h, http.MethodGet, practicePageLink(t, page, "4h"), false, http.StatusOK)
	d := chartJSON(t, fourHour)
	// The 10:00-11:00 hourly candle closes at 11:00; the newest 4h candle
	// closed by then is the 04:00-08:00 one, not the 08:00-12:00 one.
	want := time.Date(2026, 3, 20, 4, 0, 0, 0, time.UTC)
	if d.TF != "4h" || d.LastT != want.Unix() {
		t.Fatalf("4h cursor = tf %s last %d, want %d", d.TF, d.LastT, want.Unix())
	}
	requireText(t, fourHour, `class="active" aria-current="true">4h</a>`)
	// Switching back keeps the incoming cutoff, so the hourly cursor returns
	// to 10:00 instead of rewinding to 07:00.
	eval := practicePageLink(t, fourHour, "현재까지 결과 확인")
	evalURL, err := url.Parse(eval)
	if err != nil {
		t.Fatal(err)
	}
	evaluated := request(t, h, http.MethodGet, eval, false, http.StatusOK)
	if got := chartJSON(t, evaluated).LastT; got != want.Unix() {
		t.Fatalf("evaluate last = %d, want %d", got, want.Unix())
	}
	// The record was saved on the 07:00 hourly candle. Its first fill
	// would be on the 08:00 hourly candle, which closes after 08:00.
	requireText(t, evaluated, `data-outcome="pending"`, "체결 비중 0%")
	hourEvaluation := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
	requireText(t, hourEvaluation, `data-outcome="touched_bottom"`, "체결 비중 100%")
	if got := evalURL.Query().Get("cutoff"); got != strconv.FormatInt(cursor.Add(time.Hour).Unix(), 10) {
		t.Errorf("evaluate cutoff = %q, want %d", got, cursor.Add(time.Hour).Unix())
	}
	backLink := practicePageLink(t, evaluated, "1h")
	parsedBack, err := url.Parse(backLink)
	if err != nil {
		t.Fatal(err)
	}
	if parsedBack.Query().Get("cutoff") != strconv.FormatInt(cursor.Add(time.Hour).Unix(), 10) {
		t.Fatalf("1h back link = %q, want the incoming cutoff", backLink)
	}
	back := chartJSON(t, request(t, h, http.MethodGet, backLink, false, http.StatusOK))
	if back.TF != "1h" || back.LastT != cursor.Unix() {
		t.Fatalf("round trip last=%d tf=%s, want %d 1h", back.LastT, back.TF, cursor.Unix())
	}
	// A candle closing exactly at the target bar's close selects that bar.
	edge := time.Date(2026, 3, 20, 7, 0, 0, 0, time.UTC)
	edgePage := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(edge.Unix(), 10), 0), false, http.StatusOK)
	edgeFourHour := request(t, h, http.MethodGet, practicePageLink(t, edgePage, "4h"), false, http.StatusOK)
	if got := chartJSON(t, edgeFourHour).LastT; got != want.Unix() {
		t.Fatalf("edge 4h last=%d, want %d", got, want.Unix())
	}
}

// practiceLate4h serves 1h bars up to now and one 4h bar that opens after the
// source cutoff.
type practiceLate4h struct{ now time.Time }

func (s practiceLate4h) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	if q.TF == "1h" {
		end := s.now.UTC().Truncate(time.Hour)
		var bars []chartseries.Bar
		for i := 10; i >= 1; i-- {
			at := end.Add(-time.Duration(i) * time.Hour)
			bars = append(bars, chartseries.Bar{
				Row: chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "102", Low: "98", Close: "101"},
				End: at.Add(time.Hour), Complete: true,
			})
		}
		return chartseries.Result{Bars: bars}, nil
	}
	at := s.now.UTC().Truncate(4 * time.Hour).Add(-4 * time.Hour)
	return chartseries.Result{Bars: []chartseries.Bar{{
		Row: chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "102", Low: "98", Close: "101"},
		End: at.Add(4 * time.Hour), Complete: true,
	}}}, nil
}

func TestPracticeDailyDefaultCursorSwitchesToOneHourWindow(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	daily := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1d", "", 0), false, http.StatusOK)
	d := chartJSON(t, daily)
	cutoff := time.Unix(d.LastT, 0).UTC().Add(24 * time.Hour)
	link := practicePageLink(t, daily, "1h")
	parsed, err := url.Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("cutoff") != strconv.FormatInt(cutoff.Unix(), 10) {
		t.Fatalf("1h link = %q, want cutoff %d", link, cutoff.Unix())
	}
	hourPage := request(t, h, http.MethodGet, link, false, http.StatusOK)
	hd := chartJSON(t, hourPage)
	if hd.TF != "1h" || hd.LastT != cutoff.Add(-time.Hour).Unix() {
		t.Fatalf("1h switch last=%d, want %d (cutoff %d)", hd.LastT, cutoff.Add(-time.Hour).Unix(), cutoff.Unix())
	}
	if hd.LastT >= now.Add(-24*time.Hour).Unix() {
		t.Fatalf("1h switch jumped forward to %s", time.Unix(hd.LastT, 0).UTC())
	}
}

func TestPracticeTimeframeLinkWithoutEarlierTargetBarIsUnavailable(t *testing.T) {
	now := time.Date(2026, 3, 20, 20, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(practiceLate4h{now: now}), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	cursor := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(cursor.Unix(), 10), 0), false, http.StatusOK)
	unavailable := request(t, h, http.MethodGet, practicePageLink(t, page, "4h"), false, http.StatusOK)
	requireText(t, unavailable, "선택한 시점 이전에 마감한 봉이 없습니다")
	rejectText(t, unavailable, "chart-data", "chart-canvas")
}

func practiceLinesHandler(t *testing.T) (http.Handler, *memLines) {
	t.Helper()
	_, mem, source := practiceHandler(t)
	lines := &memLines{}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem), WithChartLines(lines))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com"), lines
}

func postPracticeDraw(t *testing.T, h http.Handler, slot int, values url.Values) *httptest.ResponseRecorder {
	t.Helper()
	target := strings.Replace(practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(slot), 10), 0),
		"/symbol/chart?", "/symbol/chart/practice?", 1)
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestPracticeLineVisibilityFollowsTheCursor(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	box := url.Values{
		"draw": {"line"}, "kind": {"box"}, "label": {"지지 구간"},
		"t1": {strconv.FormatInt(practiceSlot(1), 10)}, "p1": {"14"},
		"t2": {strconv.FormatInt(practiceSlot(3), 10)}, "p2": {"11"},
	}
	if rec := postPracticeDraw(t, h, 4, box); rec.Code != http.StatusSeeOther {
		t.Fatalf("save box = %d: %s", rec.Code, rec.Body.String())
	}
	if len(lines.practiceRows) != 1 {
		t.Fatalf("stored %d practice lines", len(lines.practiceRows))
	}
	row := lines.practiceRows[0]
	if row.Kind != "box" || !row.CursorAt.Equal(practiceBase.Add(4*time.Hour)) ||
		len(row.Anchors) != 2 || row.Label == nil || *row.Label != "지지 구간" {
		t.Fatalf("stored practice line = %+v", row)
	}
	if len(lines.rows) != 0 {
		t.Fatalf("practice line entered the live chart_lines table: %+v", lines.rows)
	}
	at := func(slot int) string {
		return request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(slot), 10), 0), false, http.StatusOK)
	}
	before := at(3)
	if d := chartJSON(t, before); len(d.Drawn) != 0 {
		t.Fatalf("line drawn before its cursor: %+v", d.Drawn)
	}
	rejectText(t, before, "data-practice-line-id", "연습에 그린 선", "그린 선 #1 박스")
	here := at(4)
	d := chartJSON(t, here)
	if len(d.Drawn) != 1 || d.Drawn[0].Box == nil || d.Drawn[0].Box.Top != 14 || d.Drawn[0].Box.Bottom != 11 ||
		d.Drawn[0].Box.T1 != practiceSlot(1) || d.Drawn[0].Box.T2 != practiceSlot(3) || len(d.Drawn[0].Pts) != 2 {
		t.Fatalf("box at cursor = %+v", d.Drawn)
	}
	requireText(t, here, `data-practice-line-id="1"`, "연습에 그린 선", "그린 선 #1 박스 · 지지 구간", `name="draw" value="retire"`)
	if after := chartJSON(t, at(5)); len(after.Drawn) != 1 {
		t.Fatalf("line disappeared after its cursor: %+v", after.Drawn)
	}
	// The live chart never draws a practice line.
	live := request(t, h, http.MethodGet, chartLink("upbit", "KRW-BTC", "1h"), true, http.StatusOK)
	if d := chartJSON(t, live); len(d.Drawn) != 0 {
		t.Fatalf("live chart drew practice line: %+v", d.Drawn)
	}
	rejectText(t, live, "그린 선 #1 박스")
	// Retiring it from the practice page removes it from the chart and list.
	if rec := postPracticeDraw(t, h, 4, url.Values{"draw": {"retire"}, "id": {"1"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("retire = %d: %s", rec.Code, rec.Body.String())
	}
	if lines.practiceRows[0].RetiredAt == nil {
		t.Fatal("retire did not stamp retired_at")
	}
	gone := at(4)
	rejectText(t, gone, "data-practice-line-id", "연습에 그린 선")
	if d := chartJSON(t, gone); len(d.Drawn) != 0 {
		t.Fatalf("retired line still drawn: %+v", d.Drawn)
	}
}

func practiceAnchor(slot int, price string) predictions.Anchor {
	return predictions.Anchor{At: practiceBase.Add(time.Duration(slot) * time.Hour), Price: price}
}

func practiceLineRow(id int64, cursorSlot int, kind, label string, anchors ...predictions.Anchor) predictions.PracticeLineRow {
	cursor := practiceBase.Add(time.Duration(cursorSlot) * time.Hour)
	row := predictions.PracticeLineRow{
		ID: id, CreatedAt: cursor.Add(15 * time.Minute), CursorAt: cursor,
		Symbol: "UPBIT:BTCKRW", TF: "1h", Kind: kind, Anchors: anchors,
	}
	if label != "" {
		row.Label = &label
	}
	return row
}

func TestPracticeLinesExcludeRetiredBeforeLimitAndRetireAtCursor(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	active := practiceLineRow(1, 2, predictions.KindHorizontal, "활성", practiceAnchor(1, "12"))
	lines.practiceRows = append(lines.practiceRows, active)
	for i := 0; i < predictions.MaxListLimit; i++ {
		row := practiceLineRow(int64(100+i), 3, predictions.KindHorizontal, "은퇴", practiceAnchor(1, "13"))
		retired := practiceBase.Add(4 * time.Hour)
		row.RetiredAt = &retired
		lines.practiceRows = append(lines.practiceRows, row)
	}
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(4), 10), 0), false, http.StatusOK)
	if d := chartJSON(t, page); len(d.Drawn) != 1 || d.Drawn[0].ID != 1 {
		t.Fatalf("active line hidden by retired rows: %+v", d.Drawn)
	}
	requireText(t, page, `data-practice-line-id="1"`)
	if f := lines.practiceFilter[len(lines.practiceFilter)-1]; f.Limit != predictions.MaxListLimit || f.AsOf == nil || !f.AsOf.Equal(practiceBase.Add(5*time.Hour)) {
		t.Fatalf("practice line filter = %+v", f)
	}
	// Many newer drawings at later cursors do not hide the visible line's
	// retire lookup, and a later cursor's line cannot be retired from here.
	lines.practiceRows = append(lines.practiceRows, practiceLineRow(2, 4, predictions.KindHorizontal, "지금", practiceAnchor(3, "12")))
	for i := 0; i < predictions.MaxListLimit; i++ {
		lines.practiceRows = append(lines.practiceRows, practiceLineRow(int64(300+i), 5, predictions.KindHorizontal, "나중", practiceAnchor(4, "12")))
	}
	early := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(4), 10), 0), false, http.StatusOK)
	requireText(t, early, `data-practice-line-id="2"`)
	rejectText(t, early, `data-practice-line-id="300"`)
	if rec := postPracticeDraw(t, h, 4, url.Values{"draw": {"retire"}, "id": {"2"}}); rec.Code != http.StatusSeeOther {
		t.Fatalf("retire visible line = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := postPracticeDraw(t, h, 4, url.Values{"draw": {"retire"}, "id": {"300"}}); rec.Code != http.StatusNotFound {
		t.Fatalf("retire future line = %d: %s", rec.Code, rec.Body.String())
	}
	for _, row := range lines.practiceRows {
		if row.ID == 300 && row.RetiredAt != nil {
			t.Fatal("retired a line drawn after the cursor")
		}
	}
}

func TestPracticeHorizontalLineAndRejectedDraws(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	horizontal := url.Values{
		"draw": {"line"}, "kind": {"horizontal"}, "label": {"수평 지지"},
		"t1": {strconv.FormatInt(practiceSlot(2), 10)}, "p1": {"12.5"},
	}
	if rec := postPracticeDraw(t, h, 4, horizontal); rec.Code != http.StatusSeeOther || len(lines.practiceRows) != 1 {
		t.Fatalf("save horizontal = %d, rows %d", rec.Code, len(lines.practiceRows))
	}
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(4), 10), 0), false, http.StatusOK)
	d := chartJSON(t, page)
	if len(d.Drawn) != 1 || len(d.Drawn[0].Segs) != 1 || d.Drawn[0].Segs[0].Y1 != 12.5 || d.Drawn[0].Segs[0].Y2 != 12.5 ||
		d.Drawn[0].Segs[0].T1 != practiceSlot(0) || d.Drawn[0].Segs[0].T2 != practiceSlot(4) {
		t.Fatalf("horizontal line = %+v", d.Drawn)
	}
	// Practice drawing accepts only horizontal and box, and anchors at or before the cursor.
	for name, values := range map[string]url.Values{
		"trend": {
			"draw": {"line"}, "kind": {"trend"},
			"t1": {strconv.FormatInt(practiceSlot(1), 10)}, "p1": {"12"},
			"t2": {strconv.FormatInt(practiceSlot(3), 10)}, "p2": {"14"},
		},
		"anchor after cursor": {
			"draw": {"line"}, "kind": {"horizontal"},
			"t1": {strconv.FormatInt(practiceSlot(5), 10)}, "p1": {"12"},
		},
		"flat box": {
			"draw": {"line"}, "kind": {"box"},
			"t1": {strconv.FormatInt(practiceSlot(1), 10)}, "p1": {"12"},
			"t2": {strconv.FormatInt(practiceSlot(3), 10)}, "p2": {"12"},
		},
	} {
		rec := postPracticeDraw(t, h, 4, values)
		if rec.Code != http.StatusUnprocessableEntity || len(lines.practiceRows) != 1 {
			t.Errorf("%s: status %d, rows %d: %s", name, rec.Code, len(lines.practiceRows), rec.Body.String())
		}
		requireText(t, rec.Body.String(), "chart-line-err")
	}
}

func TestPracticeHorizontalLineOnFirstCandle(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	first := url.Values{
		"draw": {"line"}, "kind": {"horizontal"}, "label": {"첫 봉 지지"},
		"t1": {strconv.FormatInt(practiceSlot(0), 10)}, "p1": {"12"},
	}
	if rec := postPracticeDraw(t, h, 0, first); rec.Code != http.StatusSeeOther || len(lines.practiceRows) != 1 {
		t.Fatalf("save first-candle horizontal = %d, rows %d", rec.Code, len(lines.practiceRows))
	}
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(0), 10), 0), false, http.StatusOK)
	d := chartJSON(t, page)
	if len(d.Drawn) != 1 || len(d.Drawn[0].Segs) != 1 || d.Drawn[0].Segs[0].T1 != practiceSlot(0) ||
		d.Drawn[0].Segs[0].T2 != practiceSlot(0) || d.Drawn[0].Segs[0].Y1 != 12 {
		t.Fatalf("first-candle horizontal = %+v", d.Drawn)
	}
	requireText(t, page, `data-practice-line-id="1"`, "그린 선 #1 수평선 · 첫 봉 지지")
}

func TestPracticeLineIsFakeoutBoundaryOnlyAfterItsCursorCandle(t *testing.T) {
	h, _ := practiceLinesHandler(t)
	line := url.Values{
		"draw": {"line"}, "kind": {"horizontal"}, "label": {"수평 지지"},
		"t1": {strconv.FormatInt(practiceSlot(4), 10)}, "p1": {"12"},
	}
	if rec := postPracticeDraw(t, h, 4, line); rec.Code != http.StatusSeeOther {
		t.Fatalf("save line = %d: %s", rec.Code, rec.Body.String())
	}
	at := func(slot int) string {
		return request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(slot), 10), 0), false, http.StatusOK)
	}
	rejectText(t, at(4), "line:1:line")
	requireText(t, at(5), "line:1:line", "그린 선 #1 수평선")
}

func TestLiveRetireCannotRetirePracticeLine(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	lines.rows = append(lines.rows, savedLine(1, practiceBase.Add(2*time.Hour), predictions.KindHorizontal, "라이브", fixtureAnchor(1, "12")))
	lines.practiceRows = append(lines.practiceRows, practiceLineRow(1, 4, predictions.KindHorizontal, "연습", practiceAnchor(3, "12")))
	form := url.Values{"market": {"upbit"}, "symbol": {"KRW-BTC"}, "tf": {"1h"}, "id": {"1"}}
	if w := postChart(h, "/symbol/chart/lines/retire", form, true, sameOriginHeader); w.Code != http.StatusOK {
		t.Fatalf("live retire = %d: %.300s", w.Code, w.Body.String())
	}
	if lines.rows[0].RetiredAt == nil || lines.practiceRows[0].RetiredAt != nil {
		t.Fatalf("live retire touched the wrong table: live=%+v practice=%+v", lines.rows[0].RetiredAt, lines.practiceRows[0].RetiredAt)
	}
}

func TestPracticeLineBoundaryKeyIsNamespacedFromLiveLine(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	lines.rows = append(lines.rows, savedLine(1, practiceBase.Add(2*time.Hour), predictions.KindHorizontal, "라이브", fixtureAnchor(1, "14")))
	line := url.Values{
		"draw": {"line"}, "kind": {"horizontal"}, "label": {"연습"},
		"t1": {strconv.FormatInt(practiceSlot(4), 10)}, "p1": {"12"},
	}
	if rec := postPracticeDraw(t, h, 4, line); rec.Code != http.StatusSeeOther {
		t.Fatalf("save practice line = %d: %s", rec.Code, rec.Body.String())
	}
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(5), 10), 0), false, http.StatusOK)
	requireText(t, page, "line:1:line", "practice-line:1:line")
	// Selecting the practice boundary resolves the practice price 12 (valid
	// against the slot 5 close 13), not the live price 14.
	form := url.Values{
		"kind": {"fakeout"}, "boundary": {"practice-line:1:line"}, "direction": {"bull"},
		"tp1": {"15"}, "tp2": {"16"}, "fakeout_preview": {"1"},
	}
	rec := postPracticeDraw(t, h, 5, form)
	if rec.Code != http.StatusOK {
		t.Fatalf("fakeout preview = %d: %s", rec.Code, rec.Body.String())
	}
	requireText(t, rec.Body.String(), "손절 10.7 · 기준가 13")
}

func TestPracticePageOverlayTogglesDefaultOffAndDrawForm(t *testing.T) {
	h, _ := practiceLinesHandler(t)
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(4), 10), 0), false, http.StatusOK)
	requireText(t, page, `data-practice-overlays`,
		`<input type="checkbox" class="chart-pivots-toggle"> 피벗`,
		`<input type="checkbox" class="chart-channel-toggle"> 채널`,
		`<input type="checkbox" class="chart-fib-toggle"> 피보나치 수준 표시`,
		`<input type="checkbox" class="chart-ob-toggle"> 오더블록 표시`,
		`<input type="checkbox" class="chart-fvg-toggle"> FVG`,
		`<input type="checkbox" class="chart-pat-toggle"> 차트 패턴`,
		`<input type="checkbox" class="chart-fakeout-toggle"> 거짓 돌파`,
		`<input type="checkbox" class="chart-liquidity-toggle"> 유동성`,
		`<form class="chart-draw" hidden method="post"`,
		`name="kind" value="horizontal"`, `name="kind" value="box"`,
	)
	rejectText(t, page, `class="chart-fib-toggle" checked`, `class="chart-ob-toggle" checked`, `class="chart-fvg-toggle" checked`,
		`class="chart-pat-toggle" checked`, `class="chart-fakeout-toggle" checked`, `class="chart-liquidity-toggle" checked`,
		`class="chart-pivots-toggle" checked`, `class="chart-channel-toggle" checked`)
	// Without a line store the drawing form is absent.
	plain, _, _ := practiceHandler(t)
	noLines := request(t, plain, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", "", 0), false, http.StatusOK)
	rejectText(t, noLines, "chart-draw")
}

func TestPracticeFakeoutMarkersUseOnlyBarsUpToCursor(t *testing.T) {
	// A pivot low at slot 2 (confirmed at slot 5's open); slot 5 wicks below
	// 100 and closes above it: a historical bear-trap candidate at slot 5.
	prices := [][4]string{
		{"105", "106", "104", "105"}, {"105", "106", "104", "105"}, {"105", "106", "100", "105"},
		{"105", "106", "104", "105"}, {"105", "106", "104", "105"}, {"105", "106", "98", "105"},
	}
	var source practiceChartSource
	for i, p := range prices {
		at := practiceBase.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: p[0], High: p[1], Low: p[2], Close: p[3]},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	nowFunc = func() time.Time { return practiceBase.Add(6*time.Hour + 15*time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	at := func(slot int) chartData {
		body := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(slot), 10), 0), false, http.StatusOK)
		return chartJSON(t, body)
	}
	here := at(5)
	if len(here.Fakeouts) == 0 || here.Fakeouts[0].T != practiceSlot(5) || !here.Fakeouts[0].Bull {
		t.Fatalf("fakeout markers at cursor = %+v, want the slot 5 bear trap", here.Fakeouts)
	}
	if before := at(4); len(before.Fakeouts) != 0 {
		t.Fatalf("fakeout marker before its bar closed: %+v", before.Fakeouts)
	}
}

func TestBinancePracticeShowsPivotsFibAndOrderBlocks(t *testing.T) {
	h, _ := binanceGapFixture(t, WithChartPractice(&practiceMemory{}))
	cursor := time.Date(2026, 12, 13, 19, 0, 0, 0, time.UTC)
	page := request(t, h, http.MethodGet, practiceURL("binance", "BTCUSDT", "1h", strconv.FormatInt(cursor.Unix(), 10), 0), false, http.StatusOK)
	d := chartJSON(t, page)
	if len(d.Pivots) == 0 || len(d.Fib) == 0 || len(d.OB) == 0 {
		t.Fatalf("binance practice overlays: pivots=%d fib=%d ob=%d", len(d.Pivots), len(d.Fib), len(d.OB))
	}
}

func TestLiveChartLineSaveStillRejectsBox(t *testing.T) {
	lines := &memLines{}
	h := linesHandler(t, lines)
	form := lineForm("box", [2]string{unix(1), "100"}, [2]string{unix(2), "90"})
	w := postChart(h, "/symbol/chart/lines", form, true, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity || len(lines.rows) != 0 || !strings.Contains(w.Body.String(), "선 종류를 고르세요") {
		t.Fatalf("live box save = %d, rows %d: %.300s", w.Code, len(lines.rows), w.Body.String())
	}
}

func TestPracticeFormAcceptsMaxMultibyteNote(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(1), 10), 0), false, http.StatusOK)
	match := regexp.MustCompile(`method="post" action="([^"]+)"`).FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("missing practice form")
	}
	note := strings.Repeat("가", 500)
	values := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"12"}, "bottom": {"11"},
		"stop": {"10"}, "target": {"20"}, "rr_entry": {"11"}, "rr_stop": {"10"}, "rr_target": {"20"},
		"deadline": {"5"}, "note": {note},
	}
	if len(values.Encode()) <= maxLineForm {
		t.Fatalf("encoded form is %d bytes, want it to exceed the old line cap %d", len(values.Encode()), maxLineForm)
	}
	r := httptest.NewRequest(http.MethodPost, html.UnescapeString(match[1]), strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].Note != note {
		t.Fatalf("save max note = %d, rows %d, note preserved %v: %.300s", rec.Code, len(mem.rows),
			len(mem.rows) == 1 && mem.rows[0].Note == note, rec.Body.String())
	}
}

func TestPracticeCutoffReadsDoNotPoisonTheChartCache(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	at := func(cutoff time.Time) int64 {
		page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", "", 0)+"&cutoff="+strconv.FormatInt(cutoff.Unix(), 10), false, http.StatusOK)
		return chartJSON(t, page).LastT
	}
	// Same KST date, same source From, two different cutoff ends. The first
	// read fills the cache for that From; the second and the ordinary page
	// must not reuse its shorter series.
	morning := time.Date(2026, 3, 20, 0, 0, 0, 0, time.UTC)
	evening := now
	if got, want := at(morning), morning.Add(-time.Hour).Unix(); got != want {
		t.Fatalf("morning cutoff last=%d, want %d", got, want)
	}
	if got, want := at(evening), evening.Add(-time.Hour).Unix(); got != want {
		t.Fatalf("evening cutoff last=%d, want %d", got, want)
	}
	ordinary := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(evening.Add(-time.Hour).Unix(), 10), 0), false, http.StatusOK)
	if got, want := chartJSON(t, ordinary).LastT, evening.Add(-time.Hour).Unix(); got != want {
		t.Fatalf("ordinary page last=%d, want %d", got, want)
	}
}

func practicePostAction(t *testing.T, page string) *url.URL {
	t.Helper()
	match := regexp.MustCompile(`method="post" action="([^"]+)"`).FindStringSubmatch(page)
	if len(match) != 2 {
		t.Fatal("missing practice form action")
	}
	action, err := url.Parse(html.UnescapeString(match[1]))
	if err != nil {
		t.Fatal(err)
	}
	return action
}

func TestPracticeHistoricalWindowCarriesThroughNavigationAndForms(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem, lines := &practiceMemory{}, &memLines{}
	h, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(mem), WithChartLines(lines))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, "op@example.com")
	daily := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1d", "", 0), false, http.StatusOK)
	dailyData := chartJSON(t, daily)
	dailyCutoff := time.Unix(dailyData.LastT, 0).UTC().Add(24 * time.Hour)
	hourly := request(t, h, http.MethodGet, practicePageLink(t, daily, "1h"), false, http.StatusOK)
	hourData := chartJSON(t, hourly)
	cursor := dailyCutoff.Add(-time.Hour)
	if hourData.TF != "1h" || hourData.LastT != cursor.Unix() {
		t.Fatalf("hourly switch=%s last=%d, want %d", hourData.TF, hourData.LastT, cursor.Unix())
	}
	// Navigation continues past the historical cutoff instead of stopping at
	// the last bar loaded by the cutoff read.
	next := request(t, h, http.MethodGet, practicePageLink(t, hourly, "다음 봉"), false, http.StatusOK)
	if got, want := chartJSON(t, next).LastT, cursor.Add(time.Hour).Unix(); got != want {
		t.Fatalf("next last=%d, want %d", got, want)
	}
	practicePageLink(t, hourly, "다음 5봉")
	end := request(t, h, http.MethodGet, practicePageLink(t, hourly, "끝으로"), false, http.StatusOK)
	if got, want := chartJSON(t, end).LastT, now.Add(-time.Hour).Unix(); got != want {
		t.Fatalf("end last=%d, want %d", got, want)
	}
	action := practicePostAction(t, hourly)
	q := action.Query()
	if q.Get("cutoff") != strconv.FormatInt(dailyCutoff.Unix(), 10) || q.Get("cursor") != strconv.FormatInt(cursor.Unix(), 10) {
		t.Fatalf("save action = %q, want historical cutoff and cursor", action.String())
	}
	post := func(values url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, action.String(), strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	line := url.Values{"draw": {"line"}, "kind": {"horizontal"}, "t1": {strconv.FormatInt(cursor.Unix(), 10)}, "p1": {"100"}}
	rec := post(line)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save historical line = %d: %s", rec.Code, rec.Body.String())
	}
	location, err := url.Parse(rec.Header().Get("Location"))
	if err != nil || location.Query().Get("cutoff") != strconv.FormatInt(dailyCutoff.Unix(), 10) {
		t.Fatalf("line redirect = %q, err %v", rec.Header().Get("Location"), err)
	}
	savedLine := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, savedLine, `data-practice-line-id="1"`)
	if rec := post(url.Values{"draw": {"retire"}, "id": {"1"}}); rec.Code != http.StatusSeeOther ||
		func() bool {
			u, _ := url.Parse(rec.Header().Get("Location"))
			return u.Query().Get("cutoff") == strconv.FormatInt(dailyCutoff.Unix(), 10)
		}() == false {
		t.Fatalf("retire historical line = %d, location %q", rec.Code, rec.Header().Get("Location"))
	}
	plan := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"102"}, "bottom": {"98"},
		"stop": {"95"}, "target": {"120"}, "rr_entry": {"101"}, "rr_stop": {"95"}, "rr_target": {"120"}, "deadline": {"3"},
	}
	rec = post(plan)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].CursorAt.Unix() != cursor.Unix() {
		t.Fatalf("save historical plan = %d, rows %+v: %s", rec.Code, mem.rows, rec.Body.String())
	}
	location, err = url.Parse(rec.Header().Get("Location"))
	if err != nil || location.Query().Get("cutoff") != strconv.FormatInt(dailyCutoff.Unix(), 10) ||
		location.Query().Get("cursor") != strconv.FormatInt(cursor.Unix(), 10) {
		t.Fatalf("plan redirect = %q, err %v", rec.Header().Get("Location"), err)
	}
	saved := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, saved, `data-outcome="pending"`)
	if got := chartJSON(t, saved).LastT; got != cursor.Unix() {
		t.Fatalf("reloaded plan page last=%d, want %d", got, cursor.Unix())
	}
}

func TestPracticeHistoricalFormActionCarriesCutoff(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	h, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	h = withOperator(h, "op@example.com")
	daily := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1d", "", 0), false, http.StatusOK)
	cutoff := time.Unix(chartJSON(t, daily).LastT, 0).UTC().Add(24 * time.Hour)
	hourly := request(t, h, http.MethodGet, practicePageLink(t, daily, "1h"), false, http.StatusOK)
	cursor := cutoff.Add(-time.Hour)
	action := practicePostAction(t, hourly)
	if action.Query().Get("cutoff") != strconv.FormatInt(cutoff.Unix(), 10) ||
		action.Query().Get("cursor") != strconv.FormatInt(cursor.Unix(), 10) {
		t.Fatalf("save action = %q, want cutoff %d and cursor %d", action.String(), cutoff.Unix(), cursor.Unix())
	}
	values := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"102"}, "bottom": {"98"},
		"stop": {"95"}, "target": {"120"}, "rr_entry": {"101"}, "rr_stop": {"95"}, "rr_target": {"120"}, "deadline": {"3"},
	}
	r := httptest.NewRequest(http.MethodPost, action.String(), strings.NewReader(values.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 || mem.rows[0].CursorAt.Unix() != cursor.Unix() {
		t.Fatalf("historical save = %d, rows %+v: %.300s", rec.Code, mem.rows, rec.Body.String())
	}
	saved := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, saved, `data-outcome="pending"`)
	if got := chartJSON(t, saved).LastT; got != cursor.Unix() {
		t.Fatalf("reloaded historical page last=%d, want %d", got, cursor.Unix())
	}
}

func TestBinanceTimeframeSwitchKeepsReplayNavigationPastCutoff(t *testing.T) {
	now := time.Date(2026, 3, 20, 16, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	reader := binancepublic.NewWithTransport(roundTrip(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		step := binancepublic.Intervals[q.Get("interval")]
		endMs, _ := strconv.ParseInt(q.Get("endTime"), 10, 64)
		limit, _ := strconv.Atoi(q.Get("limit"))
		last := time.UnixMilli(endMs).UTC().Truncate(step)
		rows := make([][]any, 0, limit)
		for i := limit - 1; i >= 0; i-- {
			open := last.Add(-time.Duration(i) * step)
			rows = append(rows, []any{open.UnixMilli(), "100", "102", "98", "101", "1", open.Add(step).UnixMilli() - 1})
		}
		body, err := json.Marshal(rows)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body)), Request: r}, nil
	}))
	h, err := New(&fixture{}, WithBinance(&fakeBinance{klines: reader}), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
	cursor := time.Date(2026, 3, 20, 10, 0, 0, 0, time.UTC)
	page := request(t, h, http.MethodGet, practiceURL("binance", "BTCUSDT", "1h", strconv.FormatInt(cursor.Unix(), 10), 0), false, http.StatusOK)
	four := request(t, h, http.MethodGet, practicePageLink(t, page, "4h"), false, http.StatusOK)
	want := time.Date(2026, 3, 20, 4, 0, 0, 0, time.UTC)
	if d := chartJSON(t, four); d.TF != "4h" || d.LastT != want.Unix() {
		t.Fatalf("binance switch tf=%s last=%d, want %d", d.TF, d.LastT, want.Unix())
	}
	nextLink := practicePageLink(t, four, "다음 봉")
	practicePageLink(t, four, "다음 5봉")
	practicePageLink(t, four, "끝으로")
	next := request(t, h, http.MethodGet, nextLink, false, http.StatusOK)
	if got, wantNext := chartJSON(t, next).LastT, want.Add(4*time.Hour).Unix(); got != wantNext {
		t.Fatalf("binance next last=%d, want %d", got, wantNext)
	}
}

func TestPracticeJumpAndSingleStepAcrossGap(t *testing.T) {
	for _, tf := range []string{"15m", "1h", "4h"} {
		t.Run(tf, func(t *testing.T) {
			step := chartStep(tf)
			base := practiceBase.Truncate(step)
			source := practiceChartSource{}
			for _, slot := range []int{0, 1, 3, 4} {
				at := base.Add(time.Duration(slot) * step)
				source = append(source, chartseries.Bar{
					Row: chartseries.Row{At: at, Venue: "upbit", Open: "100", High: "102", Low: "98", Close: "101"},
					End: at.Add(step), Complete: true,
				})
			}
			nowFunc = func() time.Time { return base.Add(5 * step) }
			t.Cleanup(func() { nowFunc = time.Now })
			h, err := New(&fixture{}, WithChart(source), WithChartPractice(&practiceMemory{}))
			if err != nil {
				t.Fatal(err)
			}
			entry := practiceURL("upbit", "KRW-BTC", tf, "", 0)
			check := func(page string, slot int) {
				t.Helper()
				data := chartJSON(t, page)
				at := base.Add(time.Duration(slot) * step).Unix()
				if data.LastT != at {
					t.Fatalf("cursor = %d, want %d", data.LastT, at)
				}
				for _, b := range data.Bars {
					if b.T > at {
						t.Fatalf("visible future bar %d after %d", b.T, at)
					}
				}
			}
			for _, offset := range []time.Duration{2 * step, 3*step + min(15*time.Minute, step/2)} {
				chosen := base.Add(offset).In(kst).Format(practiceDateTime)
				rec := httptest.NewRecorder()
				h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, entry+"&jump="+url.QueryEscape(chosen), nil))
				if rec.Code != http.StatusSeeOther {
					t.Fatalf("jump at %s returned %d", chosen, rec.Code)
				}
				location := rec.Header().Get("Location")
				want := practiceWindowURL("upbit", "KRW-BTC", tf, strconv.FormatInt(base.Add(step).Unix(), 10), 0, base.Add(2*step))
				if location != want {
					t.Fatalf("jump location = %q, want %q", location, want)
				}
				page := request(t, h, http.MethodGet, location, false, http.StatusOK)
				requireText(t, page, `type="datetime-local" name="jump"`)
				check(page, 1)
				next := request(t, h, http.MethodGet, practicePageLink(t, page, "다음 봉"), false, http.StatusOK)
				check(next, 3)
				prev := request(t, h, http.MethodGet, practicePageLink(t, next, "이전 봉"), false, http.StatusOK)
				check(prev, 1)
				for _, label := range []string{"다음 5봉", "끝으로"} {
					last := request(t, h, http.MethodGet, practicePageLink(t, page, label), false, http.StatusOK)
					check(last, 4)
				}
			}
		})
	}
}

func TestPracticeFreeBoxKeepsItsEdgesAfterSaving(t *testing.T) {
	h, _ := practiceLinesHandler(t)
	left, right := practiceSlot(1)+600, practiceSlot(1)+1200
	rec := postPracticeDraw(t, h, 4, url.Values{
		"draw": {"line"}, "kind": {"box"},
		"t1": {strconv.FormatInt(left, 10)}, "p1": {"14.125"},
		"t2": {strconv.FormatInt(right, 10)}, "p2": {"11.875"},
	})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("save free box = %d: %s", rec.Code, rec.Body.String())
	}
	page := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	drawn := chartJSON(t, page).Drawn
	if len(drawn) != 1 || drawn[0].Box == nil {
		t.Fatalf("saved box missing: %+v", drawn)
	}
	want := jDrawnBox{T1: left, T2: right, Top: 14.125, Bottom: 11.875}
	if *drawn[0].Box != want {
		t.Fatalf("box = %+v, want %+v", *drawn[0].Box, want)
	}
	if len(drawn[0].Pts) != 2 || drawn[0].Pts[0].T != left || drawn[0].Pts[1].T != right {
		t.Fatalf("box anchors = %+v", drawn[0].Pts)
	}
}

func TestPracticeHTFFormPreservesStartAndCutoff(t *testing.T) {
	h, _, _ := practiceHandler(t)
	const startSlot = 3
	cutoff := strconv.FormatInt(practiceSlot(8), 10)
	start := practiceBase.Add(startSlot * time.Hour).In(kst).Format(practiceDateTime)
	link := practiceURL("upbit", "KRW-BTC", "1h", "", 0) + "&cutoff=" + cutoff + "&start=" + url.QueryEscape(start)
	page := request(t, h, http.MethodGet, link, false, http.StatusOK)
	form := regexp.MustCompile(`(?s)<form[^>]+aria-label="상위봉 박스">(.*?)</form>`).FindStringSubmatch(page)
	if len(form) != 2 {
		t.Fatal("missing higher-timeframe form")
	}
	q := url.Values{"htf": {"4h"}, "htf_boxes": {"1"}}
	for _, field := range regexp.MustCompile(`type="hidden" name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(form[1], -1) {
		q.Set(field[1], html.UnescapeString(field[2]))
	}
	if q.Get("cutoff") != cutoff || q.Get("cursor") != strconv.FormatInt(practiceSlot(startSlot), 10) {
		t.Fatalf("form values = %v", q)
	}
	applied := request(t, h, http.MethodGet, "/symbol/chart?"+q.Encode(), false, http.StatusOK)
	requireText(t, applied, `name="cursor" value="`+q.Get("cursor")+`"`, `name="cutoff" value="`+cutoff+`"`)
	if before, after := chartJSON(t, page).LastT, chartJSON(t, applied).LastT; before != practiceSlot(startSlot) || after != before {
		t.Fatalf("last bar before = %d, after = %d, want %d", before, after, practiceSlot(startSlot))
	}
}
