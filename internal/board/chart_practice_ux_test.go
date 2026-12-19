package board

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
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
}

// practiceTFSignal serves bars on the requested timeframe grid.
type practiceTFSignal struct{ now time.Time }

func (s practiceTFSignal) ReadChart(_ context.Context, q chartseries.Request) (chartseries.Result, error) {
	step := chartStep(q.TF)
	end := s.now.UTC().Truncate(step)
	var bars []chartseries.Bar
	for i := 400; i >= 1; i-- {
		at := end.Add(-time.Duration(i) * step)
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
	h, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(&practiceMemory{}))
	if err != nil {
		t.Fatal(err)
	}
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
		if q.Get("tf") != tf || q.Get("cursor") != strconv.FormatInt(cursor.Unix(), 10) || q.Get("practice") != "1" {
			t.Errorf("%s link = %q", tf, link)
		}
	}
	fourHour := request(t, h, http.MethodGet, practicePageLink(t, page, "4h"), false, http.StatusOK)
	d := chartJSON(t, fourHour)
	// 10:00 UTC snaps to the 4h bar opened at 08:00 UTC, not the 12:00 one.
	want := time.Date(2026, 3, 20, 8, 0, 0, 0, time.UTC)
	if d.TF != "4h" || d.LastT != want.Unix() {
		t.Fatalf("4h cursor = tf %s last %d, want %d", d.TF, d.LastT, want.Unix())
	}
	requireText(t, fourHour, `class="active" aria-current="true">4h</a>`)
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
	if len(lines.rows) != 1 {
		t.Fatalf("stored %d lines", len(lines.rows))
	}
	row := lines.rows[0]
	if row.Kind != "box" || row.PracticeCursorAt == nil || !row.PracticeCursorAt.Equal(practiceBase.Add(4*time.Hour)) ||
		len(row.Anchors) != 2 || row.Label == nil || *row.Label != "지지 구간" {
		t.Fatalf("stored practice line = %+v", row)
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
	if lines.rows[0].RetiredAt == nil {
		t.Fatal("retire did not stamp retired_at")
	}
	gone := at(4)
	rejectText(t, gone, "data-practice-line-id", "연습에 그린 선")
	if d := chartJSON(t, gone); len(d.Drawn) != 0 {
		t.Fatalf("retired line still drawn: %+v", d.Drawn)
	}
}

func TestPracticeHorizontalLineAndRejectedDraws(t *testing.T) {
	h, lines := practiceLinesHandler(t)
	horizontal := url.Values{
		"draw": {"line"}, "kind": {"horizontal"}, "label": {"수평 지지"},
		"t1": {strconv.FormatInt(practiceSlot(2), 10)}, "p1": {"12.5"},
	}
	if rec := postPracticeDraw(t, h, 4, horizontal); rec.Code != http.StatusSeeOther || len(lines.rows) != 1 {
		t.Fatalf("save horizontal = %d, rows %d", rec.Code, len(lines.rows))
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
		if rec.Code != http.StatusUnprocessableEntity || len(lines.rows) != 1 {
			t.Errorf("%s: status %d, rows %d: %s", name, rec.Code, len(lines.rows), rec.Body.String())
		}
		requireText(t, rec.Body.String(), "chart-line-err")
	}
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
