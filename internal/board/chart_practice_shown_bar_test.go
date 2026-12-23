package board

import (
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// shownBarPage opens a 1h replay on chosen inside a window ending at cutoff,
// applies the higher-timeframe form and returns the applied page.
func shownBarPage(t *testing.T, h http.Handler, chosen, cutoff time.Time) string {
	t.Helper()
	link := practiceWindowURL("upbit", "KRW-BTC", "1h", "", 0, cutoff) +
		"&start=" + url.QueryEscape(chosen.In(kst).Format(practiceDateTime))
	opened := request(t, h, http.MethodGet, link, false, http.StatusOK)
	q := shownBarHTFForm(t, opened)
	applied := request(t, h, http.MethodGet, "/symbol/chart?"+q.Encode(), false, http.StatusOK)
	requireShownBar(t, applied, chosen)
	return applied
}

func shownBarHTFForm(t *testing.T, page string) url.Values {
	t.Helper()
	form := regexp.MustCompile(`(?s)<form[^>]+aria-label="상위봉 박스">(.*?)</form>`).FindStringSubmatch(page)
	if len(form) != 2 {
		t.Fatal("missing higher-timeframe form")
	}
	q := url.Values{"htf": {"4h"}, "htf_boxes": {"1"}}
	for _, field := range regexp.MustCompile(`type="hidden" name="([^"]+)" value="([^"]*)"`).FindAllStringSubmatch(form[1], -1) {
		q.Set(field[1], html.UnescapeString(field[2]))
	}
	return q
}

func requireShownBar(t *testing.T, page string, at time.Time) {
	t.Helper()
	if got := chartJSON(t, page).LastT; got != at.Unix() {
		t.Fatalf("shown bar = %d, want %d", got, at.Unix())
	}
}

// shownBarAction is the action of the page's POST form that contains marker.
func shownBarAction(t *testing.T, page, marker string) *url.URL {
	t.Helper()
	for _, form := range regexp.MustCompile(`(?s)<form[^>]*method="post" action="([^"]+)"[^>]*>(.*?)</form>`).FindAllStringSubmatch(page, -1) {
		if strings.Contains(form[2], marker) {
			action, err := url.Parse(html.UnescapeString(form[1]))
			if err != nil {
				t.Fatal(err)
			}
			return action
		}
	}
	t.Fatalf("no POST form with %q", marker)
	return nil
}

func shownBarPost(h http.Handler, action *url.URL, form url.Values) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodPost, action.String(), strings.NewReader(form.Encode()))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

type shownBarStores struct {
	mem   *practiceMemory
	lines *memLines
}

func (s shownBarStores) state() string {
	retired := 0
	for _, row := range s.lines.practiceRows {
		if row.RetiredAt != nil {
			retired++
		}
	}
	return strconv.Itoa(len(s.mem.rows)) + " records, " + strconv.Itoa(len(s.lines.practiceRows)) + " lines, " + strconv.Itoa(retired) + " retired"
}

// shownBarBase serves practiceHandler's candles one hour later, so that bars
// closing after a test's cutoff have already closed.
func shownBarBase(t *testing.T, lines *memLines) (http.Handler, *practiceMemory) {
	t.Helper()
	_, mem, source := practiceHandler(t)
	nowFunc = func() time.Time { return practiceBase.Add(9*time.Hour + 15*time.Minute) }
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem), WithChartLines(lines))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com"), mem
}

// Every POST action of the practice page works on the earlier bar the page
// shows, and refuses a bar that closes after the window cutoff.
func TestPracticeActionsUseTheShownBar(t *testing.T) {
	boxPlan := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"15"}, "bottom": {"11"},
		"stop": {"10"}, "target": {"20"}, "rr_entry": {"13"}, "rr_stop": {"10"}, "rr_target": {"20"}, "deadline": {"3"},
	}
	cup := url.Values{"kind": {"cup_handle"}, "deadline": {"1"}, "rr_entry": {"110"}, "rr_stop": {"90"}, "rr_target": {"130"}}
	for name, slot := range map[string]int{"left": 1, "bottom": 4, "right": 5, "handle": 6} {
		cup.Set("cup_"+name+"_t", strconv.FormatInt(practiceSlot(slot), 10))
	}
	double := url.Values{
		"kind": {"double_bottom"}, "deadline": {"3"}, "double_entry": {"retest_limit"},
		"double_first_shape": {"adam"}, "double_second_shape": {"eve"},
		"double_first_t":  {strconv.FormatInt(practiceSlot(0), 10)},
		"double_neck_t":   {strconv.FormatInt(practiceSlot(2), 10)},
		"double_second_t": {strconv.FormatInt(practiceSlot(4), 10)},
	}

	cases := []struct {
		name, marker string
		// setup returns the handler, its stores, the chosen bar's slot, the
		// cutoff slot and a slot whose bar closes after the cutoff.
		setup               func(t *testing.T) (http.Handler, shownBarStores, int, int, int)
		form                url.Values
		preview, confirm    string // a preview step posts first; confirm names its button
		wantRecords, wantAt int
	}{
		{name: "draw line", marker: `name="draw" value="line"`, form: url.Values{
			"draw": {"line"}, "kind": {"horizontal"}, "t1": {strconv.FormatInt(practiceSlot(3), 10)}, "p1": {"12"},
		}},
		{name: "retire line", marker: `name="draw" value="retire"`, form: url.Values{"draw": {"retire"}, "id": {"1"}}},
		{name: "box plan", marker: `<select name="kind">`, form: boxPlan, wantRecords: 1},
		{name: "cup preview and save", marker: `<select name="kind">`, form: cup, confirm: "cup_confirm", wantRecords: 1,
			setup: shownBarSetup(6, 8, 8)},
		{name: "double", marker: `<select name="kind">`, form: double, wantRecords: 1},
		{name: "diamond preview and save", marker: `<select name="kind">`, form: diamondPracticeForm(false),
			confirm: "diamond_confirm", wantRecords: 1,
			setup: func(t *testing.T) (http.Handler, shownBarStores, int, int, int) {
				h, mem, _ := diamondPracticeFixture(t, false, false)
				return h, shownBarStores{mem, &memLines{}}, 19, 21, 21
			}},
		{name: "fakeout preview and save", marker: `value="fakeout"`, preview: "fakeout_preview", wantRecords: 1,
			form: url.Values{"kind": {"fakeout"}, "boundary": {"line:1:line"}, "direction": {"bull"}, "tp1": {"15"}, "tp2": {"16"}},
			setup: func(t *testing.T) (http.Handler, shownBarStores, int, int, int) {
				lines := &memLines{rows: []predictions.LineRow{savedLine(1, fixtureOpen.Add(3*time.Hour+15*time.Minute),
					predictions.KindTrend, "", fixtureAnchor(0, "10"), fixtureAnchor(2, "11"))}}
				h, mem := shownBarBase(t, lines)
				return h, shownBarStores{mem, lines}, 4, 8, 8
			}},
		{name: "channel fourth touch", marker: `value="channel_fourth_touch"`, wantRecords: 1,
			form:  url.Values{"kind": {"channel_fourth_touch"}, "direction": {"bull"}, "deadline": {"8"}},
			setup: shownBarChannel([][4]string{{"88", "90", "82", "88"}, {"94", "103", "90", "101"}, {"99", "100", "88", "91"}})},
		{name: "channel break retest", marker: `value="channel_break_retest"`, wantRecords: 1,
			form:  url.Values{"kind": {"channel_break_retest"}, "direction": {"bear"}, "deadline": {"8"}},
			setup: shownBarChannel([][4]string{{"87", "88", "83", "84"}, {"83", "85", "81", "82"}, {"81", "83", "69", "74"}})},
		{name: "liquidity sweep", marker: `value="liquidity_sweep"`, wantRecords: 1,
			form:  url.Values{"kind": {"liquidity_sweep"}, "direction": {"bull"}, "deadline": {"3"}},
			setup: shownBarLiquidity},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setup := tc.setup
			if setup == nil {
				setup = shownBarSetup(4, 8, 8)
			}
			h, stores, chosenSlot, cutoffSlot, lateSlot := setup(t)
			chosen, cutoff := time.Unix(practiceSlot(chosenSlot), 0), time.Unix(practiceSlot(cutoffSlot), 0)
			if tc.name == "liquidity sweep" {
				chosen, cutoff = shownBarLiquidityAt(chosenSlot), shownBarLiquidityAt(cutoffSlot)
			}
			late := practiceSlot(lateSlot)
			if tc.name == "liquidity sweep" {
				late = shownBarLiquidityAt(lateSlot).Unix()
			}
			page := shownBarPage(t, h, chosen, cutoff)
			action := shownBarAction(t, page, tc.marker)
			form := url.Values{}
			for key, values := range tc.form {
				form[key] = values
			}
			if tc.name == "liquidity sweep" {
				form.Set("liquidity_fingerprint", liquidityFormFingerprint(t, page))
			}

			before := stores.state()
			// The second cutoff falls inside the late bar, so the read returns
			// that bar and only its close keeps it out.
			for _, end := range []int64{cutoff.Unix(), late + 1800} {
				after := *action
				q := after.Query()
				q.Set("cursor", strconv.FormatInt(late, 10))
				q.Set("cutoff", strconv.FormatInt(end, 10))
				after.RawQuery = q.Encode()
				if rec := shownBarPost(h, &after, form); rec.Code != http.StatusUnprocessableEntity || stores.state() != before {
					t.Fatalf("bar closing after cutoff %d: status %d, %s -> %s", end, rec.Code, before, stores.state())
				}
			}

			if tc.preview != "" || tc.confirm != "" {
				if tc.preview != "" {
					form.Set(tc.preview, "1")
				}
				rec := shownBarPost(h, action, form)
				if rec.Code != http.StatusOK || stores.state() != before {
					t.Fatalf("preview: status %d, %s", rec.Code, stores.state())
				}
				requireShownBar(t, rec.Body.String(), chosen)
				form.Del(tc.preview)
				action = shownBarAction(t, rec.Body.String(), tc.marker)
				if tc.confirm != "" {
					match := regexp.MustCompile(`name="` + tc.confirm + `" value="([a-f0-9]+)"`).FindStringSubmatch(rec.Body.String())
					if len(match) != 2 {
						t.Fatal("missing preview confirmation")
					}
					form.Set(tc.confirm, match[1])
				}
			}

			rec := shownBarPost(h, action, form)
			if rec.Code != http.StatusSeeOther {
				t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
			}
			if len(stores.mem.rows) != tc.wantRecords {
				t.Fatalf("records = %+v", stores.mem.rows)
			}
			if tc.wantRecords == 1 && stores.mem.rows[0].CursorAt.Unix() != chosen.Unix() {
				t.Fatalf("stored cursor = %d, want %d", stores.mem.rows[0].CursorAt.Unix(), chosen.Unix())
			}
			switch tc.name {
			case "draw line":
				if got := stores.lines.practiceRows; len(got) != 2 || got[1].CursorAt.Unix() != chosen.Unix() {
					t.Fatalf("drawn lines = %+v", got)
				}
			case "retire line":
				if stores.lines.practiceRows[0].RetiredAt == nil {
					t.Fatal("line was not retired")
				}
			}
			location, err := url.Parse(rec.Header().Get("Location"))
			if err != nil {
				t.Fatal(err)
			}
			for key, want := range map[string]string{
				"cursor": strconv.FormatInt(chosen.Unix(), 10), "cutoff": strconv.FormatInt(cutoff.Unix(), 10),
				"htf": "4h", "htf_boxes": "1",
			} {
				if got := location.Query().Get(key); got != want {
					t.Fatalf("redirect %s = %q, want %q (%s)", key, got, want, location)
				}
			}
			requireShownBar(t, request(t, h, http.MethodGet, location.String(), false, http.StatusOK), chosen)
		})
	}
}

// shownBarSetup is shownBarBase with one practice line the retire case can end.
func shownBarSetup(chosen, cutoff, late int) func(*testing.T) (http.Handler, shownBarStores, int, int, int) {
	return func(t *testing.T) (http.Handler, shownBarStores, int, int, int) {
		lines := &memLines{practiceRows: []predictions.PracticeLineRow{
			practiceLineRow(1, 2, predictions.KindHorizontal, "", practiceAnchor(1, "12")),
		}}
		h, mem := shownBarBase(t, lines)
		return h, shownBarStores{mem, lines}, chosen, cutoff, late
	}
}

// shownBarChannel is the channel fixture: the channel is valid at slot 12.
func shownBarChannel(future [][4]string) func(*testing.T) (http.Handler, shownBarStores, int, int, int) {
	return func(t *testing.T) (http.Handler, shownBarStores, int, int, int) {
		candles := [][4]string{
			{"100", "105", "96", "100"}, {"100", "106", "95", "100"}, {"100", "107", "70", "100"},
			{"100", "107", "97", "100"}, {"100", "108", "98", "100"}, {"100", "109", "92", "100"},
			{"100", "110", "95", "100"}, {"100", "108", "94", "100"}, {"100", "105", "90", "100"},
			{"99", "104", "93", "99"}, {"98", "106", "94", "98"}, {"98", "103", "93", "98"},
			{"98", "102", "91", "98"},
		}
		source := practiceChartSource{}
		for i, c := range append(candles, future...) {
			at := time.Unix(practiceSlot(i), 0)
			source = append(source, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit", Open: c[0], High: c[1], Low: c[2], Close: c[3]},
				End: at.Add(time.Hour), Complete: true})
		}
		nowFunc = func() time.Time { return source[len(source)-1].End }
		t.Cleanup(func() { nowFunc = time.Now })
		mem := &practiceMemory{}
		h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
		if err != nil {
			t.Fatal(err)
		}
		return withOperator(h, "op@example.com"), shownBarStores{mem, &memLines{}}, 12, 14, 14
	}
}

var shownBarLiquidityNow = time.Date(2026, 3, 20, 5, 0, 0, 0, time.UTC)

func shownBarLiquidityAt(slot int) time.Time {
	from, _ := chartDateWindow(shownBarLiquidityNow, 14)
	return from.Add(time.Duration(slot-2) * time.Hour)
}

// shownBarLiquidity sweeps on slot 7; slots 8 and 9 follow it.
func shownBarLiquidity(t *testing.T) (http.Handler, shownBarStores, int, int, int) {
	source := practiceChartSource{}
	for i, c := range [][2]string{
		{"108", "96"}, {"109", "95"}, {"107", "90"}, {"108", "94"}, {"110", "95"},
		{"108", "94"}, {"107", "95"}, {"105", "89"}, {"106", "95"}, {"106", "95"},
	} {
		at := shownBarLiquidityAt(i)
		source = append(source, chartseries.Bar{Row: chartseries.Row{At: at, Venue: "upbit",
			Open: "100", High: c[0], Low: c[1], Close: "100"}, End: at.Add(time.Hour), Complete: true})
	}
	nowFunc = func() time.Time { return shownBarLiquidityNow }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com"), shownBarStores{mem, &memLines{}}, 7, 9, 9
}

// The page's same-timeframe links stay on the shown bar; a timeframe switch
// still selects the last bar closed by the cutoff.
func TestPracticeLinksFromTheShownBar(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &structureMemory{}
	h0, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(h0, "op@example.com")
	cutoff := time.Date(2026, 3, 19, 0, 0, 0, 0, time.UTC)
	chosen := cutoff.Add(-30 * time.Hour)
	page := shownBarPage(t, h, chosen, cutoff)

	for tf, want := range map[string]time.Time{"15m": cutoff.Add(-15 * time.Minute), "4h": cutoff.Add(-4 * time.Hour)} {
		switched := request(t, h, http.MethodGet, practicePageLink(t, page, tf), false, http.StatusOK)
		requireShownBar(t, switched, want)
	}

	action := shownBarAction(t, page, `<select name="kind">`)
	q := action.Query()
	q.Set("cursor", strconv.FormatInt(cutoff.Unix(), 10))
	action.RawQuery = q.Encode()
	plan := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"102"}, "bottom": {"98"},
		"stop": {"95"}, "target": {"120"}, "rr_entry": {"101"}, "rr_stop": {"95"}, "rr_target": {"120"}, "deadline": {"180"},
	}
	if rec := shownBarPost(h, action, plan); rec.Code != http.StatusUnprocessableEntity || len(mem.rows) != 0 {
		t.Fatalf("bar after cutoff: status %d, rows %d", rec.Code, len(mem.rows))
	}

	saved := shownBarPost(h, shownBarAction(t, page, `<select name="kind">`), plan)
	if saved.Code != http.StatusSeeOther {
		t.Fatalf("save = %d", saved.Code)
	}
	after := request(t, h, http.MethodGet, saved.Header().Get("Location"), false, http.StatusOK)
	evaluated := request(t, h, http.MethodGet, practicePageLink(t, after, "현재까지 결과 확인"), false, http.StatusOK)
	requireShownBar(t, evaluated, chosen)
	structure := request(t, h, http.MethodGet, practicePageLink(t, page, "구조 연습"), false, http.StatusOK)
	requireShownBar(t, structure, chosen)
}

// A replay older than the current window opens structure practice on its own
// bar, and that session's steps, saves and way back stay on their bars.
func TestPracticeStructureLinkKeepsAnOldBar(t *testing.T) {
	now := time.Date(2026, 3, 20, 12, 0, 0, 0, time.UTC)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &structureMemory{}
	h0, err := New(&fixture{}, WithChart(practiceTFSignal{now: now}), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(h0, "op@example.com")
	cutoff := time.Date(2025, 6, 2, 0, 0, 0, 0, time.UTC)
	chosen := cutoff.Add(-30 * time.Hour)
	page := shownBarPage(t, h, chosen, cutoff)

	structure := request(t, h, http.MethodGet, practicePageLink(t, page, "구조 연습"), false, http.StatusOK)
	requireShownBar(t, structure, chosen)
	rec := shownBarPost(h, shownBarAction(t, structure, `name="state"`), url.Values{"state": {"kept"}})
	if rec.Code != http.StatusSeeOther || len(mem.structureRows) != 1 || !mem.structureRows[0].BarAt.Equal(chosen) {
		t.Fatalf("structure save = %d, rows %+v", rec.Code, mem.structureRows)
	}
	requireShownBar(t, request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK), chosen)
	next := request(t, h, http.MethodGet, practicePageLink(t, structure, "다음 봉"), false, http.StatusOK)
	requireShownBar(t, next, chosen.Add(time.Hour))
	restart := request(t, h, http.MethodGet, structureURL("upbit", "KRW-BTC", "1h", "", "")+
		"&start="+url.QueryEscape(chosen.Add(-time.Hour).In(kst).Format(practiceDateTime)), false, http.StatusOK)
	requireShownBar(t, restart, chosen.Add(-time.Hour))
	requireShownBar(t, request(t, h, http.MethodGet, practicePageLink(t, structure, "계획 기록"), false, http.StatusOK), chosen)
}
