package board

import (
	"context"
	"html"
	"math/big"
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

var practiceBase = time.Date(2026, 1, 2, 0, 0, 0, 0, time.UTC)

func practiceTestBar(slot int, high, low, closePrice string) chartBar {
	at := practiceBase.Add(time.Duration(slot) * time.Hour)
	return chartBar{
		At: at, End: at.Add(time.Hour), Known: true, Follows: slot > 0,
		OpenS: closePrice, HighS: high, LowS: low, CloseS: closePrice,
	}
}

func TestPracticeOutcome(t *testing.T) {
	cases := []struct {
		name, direction, key string
		candles              [][3]string
	}{
		{"not reached", "bull", "not_reached", [][3]string{{"19", "13", "14"}}},
		{"top", "bull", "touched_top", [][3]string{{"19", "12", "14"}}},
		{"mid", "bull", "touched_mid", [][3]string{{"19", "11", "14"}}},
		{"bottom", "bull", "touched_bottom", [][3]string{{"19", "10", "10"}}},
		{"stop", "bull", "stopped", [][3]string{{"19", "9", "12"}}},
		{"through", "bull", "closed_through", [][3]string{{"19", "9.5", "9.5"}}},
		{"target first", "bull", "target_first", [][3]string{{"20", "13", "14"}, {"19", "9", "12"}}},
		{"target after touch", "bull", "touched_top", [][3]string{{"19", "12", "14"}, {"20", "13", "14"}}},
		{"same bar stop and target", "bull", "unresolved", [][3]string{{"20", "9", "12"}}},
		{"same bar first touch and target", "bull", "unresolved", [][3]string{{"20", "12", "14"}}},
		{"bear near edge", "bear", "touched_bottom", [][3]string{{"10", "3", "6"}}},
		{"bear far edge", "bear", "touched_top", [][3]string{{"12", "3", "10"}}},
		{"bear target", "bear", "target_first", [][3]string{{"9", "2", "6"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := predictions.PracticeRow{
				Market: "upbit", Top: "12", Bottom: "10", Stop: "9", Target: "20",
				Direction: tc.direction, Deadline: len(tc.candles), CursorAt: practiceBase,
			}
			if tc.direction == "bear" {
				row.Stop, row.Target = "13", "2"
			}
			// The cursor candle and a subsequent bar past the deadline would
			// both be ambiguous if they entered the observation.
			bars := []chartBar{practiceTestBar(0, "22", "1", "10")}
			for i, c := range tc.candles {
				bars = append(bars, practiceTestBar(i+1, c[0], c[1], c[2]))
			}
			bars = append(bars, practiceTestBar(len(bars), "22", "1", "10"))
			got := observePractice(row, bars, bars[len(bars)-1].End, false)
			if got.Result.Key != tc.key || !got.Result.At.Equal(bars[1].At) {
				t.Fatalf("got %+v, want %s on first observation", got, tc.key)
			}
		})
	}
}

func TestPracticeOutcomeWaitsForDeadlineAndRefusesIncompleteEvidence(t *testing.T) {
	row := predictions.PracticeRow{
		Market: "upbit", Top: "12", Bottom: "10", Stop: "9", Target: "20",
		Direction: "bull", Deadline: 2, CursorAt: practiceBase,
	}
	bars := []chartBar{practiceTestBar(0, "19", "13", "14"), practiceTestBar(1, "20", "13", "14"),
		practiceTestBar(2, "19", "11", "12")}
	if got := observePractice(row, bars, bars[1].End, false); got.Result.Key != "pending" {
		t.Fatalf("premature automatic outcome: %+v", got)
	}
	if got := observePractice(row, bars, bars[1].End, true); got.Result.Key != "target_first" {
		t.Fatalf("on-demand terminal outcome: %+v", got)
	}
	touchBars := append([]chartBar(nil), bars...)
	touchBars[1].HighS, touchBars[1].LowS = "19", "12"
	if got := observePractice(row, touchBars, bars[1].End, true); got.Result.Key != "touched_top" || !got.Provisional {
		t.Fatalf("on-demand provisional result: %+v", got)
	}
	bars[1].Partial = true
	if got := observePractice(row, bars, bars[2].End, false); got.Result.Key != "unavailable" || !got.Result.At.Equal(bars[1].At) {
		t.Fatalf("incomplete observation: %+v", got)
	}
	if got := observePractice(row, []chartBar{bars[0], bars[2]}, bars[2].End, true); got.Result.Key != "unavailable" {
		t.Fatalf("missing continuous slot: %+v", got)
	}
}

type practiceChartSource []chartseries.Bar

func (p practiceChartSource) ReadChart(context.Context, chartseries.Request) (chartseries.Result, error) {
	return chartseries.Result{Bars: p}, nil
}

type practiceMemory struct {
	rows        []predictions.PracticeRow
	legacy      int
	preferences map[string]predictions.RRRecordPreference
}

func (m *practiceMemory) InsertPractice(_ context.Context, row predictions.PracticeRow) error {
	row.ID, row.SavedAt = int64(len(m.rows)+1), nowFunc()
	m.rows = append(m.rows, row)
	return nil
}

func (m *practiceMemory) ListPractice(_ context.Context, owner, market, symbol string) ([]predictions.PracticeRow, error) {
	var out []predictions.PracticeRow
	for _, row := range m.rows {
		if row.OwnerEmail == owner && row.Market == market && row.Symbol == symbol {
			out = append(out, row)
		}
	}
	return out, nil
}

func (m *practiceMemory) ListOwnedPractice(_ context.Context, owner string) ([]predictions.PracticeRow, int, error) {
	var out []predictions.PracticeRow
	for _, row := range m.rows {
		if row.OwnerEmail == owner {
			out = append(out, row)
		}
	}
	return out, m.legacy, nil
}

func (m *practiceMemory) GetRRRecordPreference(_ context.Context, owner string) (predictions.RRRecordPreference, error) {
	if p, ok := m.preferences[owner]; ok {
		return p, nil
	}
	return predictions.RRRecordPreference{RiskPercent: "1"}, nil
}

func (m *practiceMemory) SaveRRRecordPreference(_ context.Context, owner string, p predictions.RRRecordPreference) error {
	if m.preferences == nil {
		m.preferences = map[string]predictions.RRRecordPreference{}
	}
	m.preferences[owner] = p
	return nil
}

func practiceHandler(t *testing.T) (http.Handler, *practiceMemory, practiceChartSource) {
	t.Helper()
	candles := [][4]string{
		{"12", "12", "10", "11"}, {"11", "14", "11", "14"}, {"15", "16", "15", "16"},
		{"16", "16", "14", "15"}, {"15", "16", "11.5", "12.5"}, {"13", "16", "10.8", "13"},
		{"13", "16", "12", "14"}, {"14", "16", "12", "14"}, {"14", "99", "1", "30"},
	}
	var source practiceChartSource
	for i, c := range candles {
		at := practiceBase.Add(time.Duration(i) * time.Hour)
		source = append(source, chartseries.Bar{
			Row: chartseries.Row{At: at, Venue: "upbit", Open: c[0], High: c[1], Low: c[2], Close: c[3]},
			End: at.Add(time.Hour), Complete: true,
		})
	}
	nowFunc = func() time.Time { return practiceBase.Add(8*time.Hour + 15*time.Minute) }
	t.Cleanup(func() { nowFunc = time.Now })
	mem := &practiceMemory{}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem))
	if err != nil {
		t.Fatal(err)
	}
	return withOperator(h, "op@example.com"), mem, source
}

func practiceSlot(slot int) int64 {
	return practiceBase.Add(time.Duration(slot) * time.Hour).Unix()
}

func practicePageLink(t *testing.T, body, label string) string {
	t.Helper()
	pattern := regexp.MustCompile("<a[^<>]*href=\"([^\"]+)\"[^<>]*>" + regexp.QuoteMeta(label) + "</a>")
	match := pattern.FindStringSubmatch(body)
	if len(match) != 2 {
		t.Fatalf("missing link %q", label)
	}
	return html.UnescapeString(match[1])
}

func TestPracticeChartSteppingAndNoLookAhead(t *testing.T) {
	h, _, _ := practiceHandler(t)
	live := request(t, h, http.MethodGet, chartPath+"1h", false, http.StatusOK)
	entry := practicePageLink(t, live, "연습 모드")
	page := request(t, h, http.MethodGet, entry, false, http.StatusOK)
	rejectText(t, page, "data-data-url")
	assertLast := func(body string, slot int) chartData {
		t.Helper()
		d := chartJSON(t, body)
		if d.LastT != practiceSlot(slot) || len(d.Bars) != slot+1 {
			t.Fatalf("slot %d: last %d, bars %d", slot, d.LastT, len(d.Bars))
		}
		return d
	}
	if d := assertLast(page, 0); len(d.OB) != 0 || len(d.FVG) != 0 {
		t.Fatalf("future box at first bar: %+v %+v", d.OB, d.FVG)
	}
	next := request(t, h, http.MethodGet, practicePageLink(t, page, "다음 봉"), false, http.StatusOK)
	ob := obAt(t, assertLast(next, 1), practiceSlot(0))
	if ob.State != "untouched" || ob.Ladder[0].TouchedT != 0 || ob.Practice == nil || ob.Practice.Top != "12" {
		t.Fatalf("OB at formation: %+v", ob)
	}
	if d := assertLast(next, 1); len(d.FVG) != 0 {
		t.Fatalf("gap shown before confirmation: %+v", d.FVG)
	}
	atFVG := request(t, h, http.MethodGet, entry+"&start=2026-01-02T11%3A00", false, http.StatusOK)
	d := assertLast(atFVG, 2)
	if len(d.FVG) != 1 || d.FVG[0].State != "untouched" || len(d.FVG[0].First) != 1 {
		t.Fatalf("FVG at confirmation: %+v", d.FVG)
	}
	atTouch := request(t, h, http.MethodGet, practicePageLink(t, atFVG, "다음 봉"), false, http.StatusOK)
	d = assertLast(atTouch, 3)
	if d.FVG[0].State != "touched_top" || d.FVG[0].First["touched_top"] != practiceSlot(3) ||
		d.FVG[0].First["touched_mid"] != 0 || obAt(t, d, practiceSlot(0)).Ladder[0].TouchedT != 0 {
		t.Fatalf("state after one contact: %+v %+v", d.OB, d.FVG)
	}
	five := request(t, h, http.MethodGet, practicePageLink(t, page, "다음 5봉"), false, http.StatusOK)
	d = assertLast(five, 5)
	if ob := obAt(t, d, practiceSlot(0)); ob.State != "touched_bottom" || ob.Ladder[0].TouchedT != practiceSlot(4) {
		t.Fatalf("OB after stepping: %+v", ob)
	}
	for _, label := range []string{"다음 5봉", "끝으로"} {
		body := request(t, h, http.MethodGet, practicePageLink(t, five, label), false, http.StatusOK)
		assertLast(body, 7)
		rejectText(t, body, "chart-practice-next")
	}
}

func TestPracticeChartSavesAtCursorAndGradesOnReplayOrDemand(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	entry := practiceURL("upbit", "KRW-BTC", "1h", "", 0)
	start := request(t, h, http.MethodGet, entry+"&start=2026-01-02T10%3A00", false, http.StatusOK)
	action := regexp.MustCompile("method=\"post\" action=\"([^\"]+)\"").FindStringSubmatch(start)
	if len(action) != 2 {
		t.Fatal("missing practice form")
	}
	form := url.Values{
		"kind": {"order_block"}, "direction": {"bull"}, "top": {"12"}, "bottom": {"11"},
		"stop": {"10"}, "target": {"20"}, "rr_entry": {"11"}, "rr_stop": {"10"}, "rr_target": {"20"},
		"deadline": {"5"}, "note": {"<연습>"},
	}
	save := func(origin string, values url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", html.UnescapeString(action[1]), strings.NewReader(values.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", origin)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	if rec := save("https://foreign.example", form); rec.Code != http.StatusNotFound || len(mem.rows) != 0 {
		t.Fatalf("foreign POST: %d, rows %+v", rec.Code, mem.rows)
	}
	form.Set("target", "9")
	if rec := save("http://example.com", form); rec.Code != http.StatusUnprocessableEntity || len(mem.rows) != 0 {
		t.Fatalf("invalid POST: %d, rows %+v", rec.Code, mem.rows)
	}
	form.Set("target", "20")
	rec := save("http://example.com", form)
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 {
		t.Fatalf("save: %d %s", rec.Code, rec.Body)
	}
	if row := mem.rows[0]; row.CursorAt.Unix() != practiceSlot(1) || row.SavedAt != nowFunc() || row.Deadline != 5 {
		t.Fatalf("saved row: %+v", row)
	}
	page := request(t, h, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, page, "data-outcome=\"pending\"", "&lt;연습&gt;")
	demand := request(t, h, http.MethodGet, practicePageLink(t, page, "현재까지 결과 확인"), false, http.StatusOK)
	requireText(t, demand, `data-outcome="pending"`, "판정 0건")
	if got := chartJSON(t, demand).LastT; got != practiceSlot(1) {
		t.Fatalf("on-demand result advanced chart to %d", got)
	}
	stepped := request(t, h, http.MethodGet, practicePageLink(t, page, "다음 5봉"), false, http.StatusOK)
	requireText(t, stepped, "data-outcome=\"touched_bottom\"", "접촉률 100.0%")
}

func TestPracticeUSVenueDoesNotDependOnFutureBars(t *testing.T) {
	at := time.Date(2026, 1, 5, 14, 30, 0, 0, time.UTC)
	makeBar := func(venue, price string, start time.Time) chartseries.Bar {
		return chartseries.Bar{Row: chartseries.Row{
			At: start, Venue: venue, Segment: "US_REGULAR", Open: price, High: price, Low: price, Close: price,
		}, End: start.Add(time.Hour), Complete: true}
	}
	nowFunc = func() time.Time { return at.Add(3 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	for _, future := range []bool{false, true} {
		source := practiceChartSource{makeBar("NASD", "11", at), makeBar("NYSE", "22", at)}
		if future {
			source = append(source, makeBar("NYSE", "33", at.Add(time.Hour)))
		}
		h, err := New(&fixture{}, WithChart(source))
		if err != nil {
			t.Fatal(err)
		}
		body := request(t, h, http.MethodGet, practiceURL("us", "XYZ", "1h", "", 0), false, http.StatusOK)
		data := chartJSON(t, body)
		if len(data.Bars) != 1 || data.Bars[0].O != "11" {
			t.Fatalf("future=%v: candles at replay cursor = %+v, want NASD open 11", future, data.Bars)
		}
	}
}

func TestPracticeEquityOutcomesRequireSessionContinuity(t *testing.T) {
	for _, tc := range []struct {
		name, market, tf  string
		anchor, end, next time.Time
		follows           bool
		want              string
	}{
		{"missing daily session", "kr", "1d", practiceBase.Add(72 * time.Hour), practiceBase.Add(84 * time.Hour), practiceBase.Add(120 * time.Hour), false, "unavailable"},
		{"adjacent daily sessions", "kr", "1d", practiceBase.Add(72 * time.Hour), practiceBase.Add(84 * time.Hour), practiceBase.Add(96 * time.Hour), true, "target_first"},
		{"missing US open", "us", "1h", time.Date(2026, 1, 2, 20, 30, 0, 0, time.UTC), time.Date(2026, 1, 2, 21, 0, 0, 0, time.UTC), time.Date(2026, 1, 5, 15, 30, 0, 0, time.UTC), false, "unavailable"},
		{"normal US weekend", "us", "1h", time.Date(2026, 1, 2, 20, 30, 0, 0, time.UTC), time.Date(2026, 1, 2, 21, 0, 0, 0, time.UTC), time.Date(2026, 1, 5, 14, 30, 0, 0, time.UTC), false, "target_first"},
		{"missing KR intraday bar", "kr", "1h", practiceBase, practiceBase.Add(time.Hour), practiceBase.Add(2 * time.Hour), false, "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := predictions.PracticeRow{
				Market: tc.market, TF: tc.tf, Direction: "bull", Top: "12", Bottom: "10",
				Stop: "9", Target: "20", Deadline: 1, CursorAt: tc.anchor,
			}
			anchor := practiceTestBar(0, "19", "13", "14")
			anchor.At, anchor.End = tc.anchor, tc.end
			observation := practiceTestBar(1, "20", "13", "14")
			observation.At, observation.End, observation.Follows = tc.next, tc.next.Add(time.Hour), tc.follows
			outcome := observePractice(row, []chartBar{anchor, observation}, observation.End, false)
			if outcome.Result.Key != tc.want || !outcome.Result.At.Equal(observation.At) {
				t.Fatalf("got %+v, want %s at %s", outcome, tc.want, observation.At)
			}
		})
	}
}

func TestPracticeCupOutcome(t *testing.T) {
	cases := []struct {
		name, result              string
		candles                   [][3]string
		breakFill, breakExit      int
		retestFill, retestExit    int
		breakReason, retestReason string
		breakPrice, retestPrice   string
		breakR, retestR           string
	}{
		{
			name: "break then retest then both targets", result: "max_target",
			candles:   [][3]string{{"104", "99", "103"}, {"108", "100", "106"}, {"110", "103", "109"}, {"121", "106", "120"}},
			breakFill: 1, breakExit: 3, retestFill: 2, retestExit: 4,
			breakReason: "min_target", retestReason: "max_target",
			breakPrice: "110", retestPrice: "120", breakR: "1", retestR: "2",
		},
		{
			name: "target before retest", result: "min_target",
			candles:   [][3]string{{"110", "99", "109"}, {"108", "99", "104"}},
			breakFill: 1, breakExit: 1, breakReason: "min_target", breakPrice: "110", breakR: "1",
		},
		{
			name: "stop before strict break", result: "stopped",
			candles: [][3]string{{"100", "90", "95"}, {"104", "99", "103"}},
		},
		{
			name: "stop after break also fills retest", result: "stopped",
			candles:   [][3]string{{"104", "99", "103"}, {"108", "89", "103"}},
			breakFill: 1, breakExit: 2, retestFill: 2, retestExit: 2,
			breakReason: "stopped", retestReason: "stopped",
			breakPrice: "90", retestPrice: "90", breakR: "-1", retestR: "-1",
		},
		{
			name: "deadline exits both at close", result: "deadline_exit",
			candles:   [][3]string{{"104", "100", "103"}, {"108", "100", "105"}},
			breakFill: 1, breakExit: 2, retestFill: 2, retestExit: 2,
			breakReason: "deadline_exit", retestReason: "deadline_exit",
			breakPrice: "105", retestPrice: "105", breakR: "0.5", retestR: "0.5",
		},
		{
			name: "deadline without retest", result: "deadline_exit",
			candles:   [][3]string{{"104", "100", "103"}, {"108", "101", "106"}},
			breakFill: 1, breakExit: 2, breakReason: "deadline_exit", breakPrice: "106", breakR: "0.6",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := predictions.PracticeRow{
				Market: "upbit", Kind: chartseries.PatternCup, Deadline: len(tc.candles), CursorAt: practiceBase,
				Cup: &predictions.PracticeCupAnchors{Left: "100", Bottom: "80", Right: "100", Handle: "90"},
			}
			// A break, stop and target on the cursor or past the deadline must be ignored.
			bars := []chartBar{practiceTestBar(0, "130", "80", "105")}
			for i, c := range tc.candles {
				bars = append(bars, practiceTestBar(i+1, c[0], c[1], c[2]))
			}
			bars[1].OpenS = bars[1].LowS
			bars = append(bars, practiceTestBar(len(bars), "130", "80", "105"))
			got := observePractice(row, bars, bars[len(bars)-1].End, false)
			if got.Result.Key != tc.result || got.Cup == nil || got.Provisional {
				t.Fatalf("outcome = %+v, want %s", got, tc.result)
			}
			check := func(half practiceCupHalf, unfilled string, fill, exit int, reason, price, r string) {
				t.Helper()
				if fill == 0 {
					if half.Fill.Key != unfilled || half.Exit.Key != "" || half.R != "" {
						t.Fatalf("unfilled half = %+v, want %s", half, unfilled)
					}
					return
				}
				if half.Fill.Key != "filled" || !half.Fill.At.Equal(bars[fill].At) || half.EntryPrice != "100" ||
					half.Exit.Key != reason || !half.Exit.At.Equal(bars[exit].At) || half.ExitPrice != price || half.R != r {
					t.Fatalf("half = %+v, want fill %d, exit %d (%s at %s), %sR", half, fill, exit, reason, price, r)
				}
			}
			check(got.Cup.Break, "break_unfilled", tc.breakFill, tc.breakExit, tc.breakReason, tc.breakPrice, tc.breakR)
			check(got.Cup.Retest, "retest_unfilled", tc.retestFill, tc.retestExit, tc.retestReason, tc.retestPrice, tc.retestR)
		})
	}
}

func TestPracticeCupPreviewsSharedLevelsBeforeSave(t *testing.T) {
	h, mem, source := practiceHandler(t)
	page := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(6), 10), 0), false, http.StatusOK)
	action := regexp.MustCompile("method=\"post\" action=\"([^\"]+)\"").FindStringSubmatch(page)
	if len(action) != 2 {
		t.Fatal("missing practice form")
	}
	form := url.Values{"kind": {"cup_handle"}, "deadline": {"1"}, "rr_entry": {"110"}, "rr_stop": {"90"}, "rr_target": {"130"}}
	for name, slot := range map[string]int{"left": 1, "bottom": 4, "right": 5, "handle": 6} {
		form.Set("cup_"+name+"_t", strconv.FormatInt(practiceSlot(slot), 10))
	}
	post := func() *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodPost, html.UnescapeString(action[1]), strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	form.Set("cup_handle_t", strconv.FormatInt(practiceSlot(7), 10))
	if rec := post(); rec.Code != http.StatusUnprocessableEntity || len(mem.rows) != 0 {
		t.Fatalf("future anchor: status %d, rows %d", rec.Code, len(mem.rows))
	}
	form.Set("cup_handle_t", strconv.FormatInt(practiceSlot(6), 10))
	rec := post()
	if rec.Code != http.StatusOK || len(mem.rows) != 0 {
		t.Fatalf("preview: status %d, rows %d", rec.Code, len(mem.rows))
	}
	left, _ := exactPrice("14")
	right, _ := exactPrice("16")
	bottom, _ := exactPrice("11.5")
	levels, ok := chartseries.CupHandleLevels(left, right, bottom)
	if !ok {
		t.Fatal("invalid test anchors")
	}
	requireText(t, rec.Body.String(), "넥라인 "+exactDecimal(levels.Neckline), "깊이 "+exactDecimal(levels.Depth),
		"손절 12", "최소 목표 "+exactDecimal(levels.MinTarget), "최대 목표 "+exactDecimal(levels.MaxTarget))

	confirmation := func(html string) string {
		t.Helper()
		match := regexp.MustCompile(`name="cup_confirm" value="([^"]+)"`).FindStringSubmatch(html)
		if len(match) != 2 {
			t.Fatal("missing preview confirmation")
		}
		return match[1]
	}
	original := confirmation(rec.Body.String())
	form.Set("cup_confirm", original)
	// A provider correction changes the right rim while the preview is open.
	source[5].High = "17"
	rec = post()
	if rec.Code != http.StatusOK || len(mem.rows) != 0 {
		t.Fatalf("stale confirmation: status %d, rows %d", rec.Code, len(mem.rows))
	}
	requireText(t, rec.Body.String(), "넥라인 17", "최소 목표 18.25", "최대 목표 19.5")
	corrected := confirmation(rec.Body.String())
	if corrected == original {
		t.Fatal("different anchors returned the same confirmation")
	}
	form.Set("cup_confirm", corrected)
	rec = post()
	if rec.Code != http.StatusSeeOther || len(mem.rows) != 1 {
		t.Fatalf("save: status %d, rows %d", rec.Code, len(mem.rows))
	}
	row := mem.rows[0]
	if row.Kind != chartseries.PatternCup || row.Cup == nil || row.Cup.RightAt.Unix() != practiceSlot(5) ||
		row.Stop != "12" || row.Target != "19.5" {
		t.Fatalf("saved cup row: %+v", row)
	}
	stepped := request(t, h, http.MethodGet, practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(7), 10), 0), false, http.StatusOK)
	requireText(t, stepped, "돌파 절반", "리테스트 절반", "리테스트 미체결")
}

func TestPracticeCupRetestAndTargetOnSameBar(t *testing.T) {
	row := predictions.PracticeRow{
		Market: "upbit", Kind: chartseries.PatternCup, Deadline: 2, CursorAt: practiceBase,
		Cup: &predictions.PracticeCupAnchors{Left: "100", Bottom: "80", Right: "100", Handle: "90"},
	}
	for _, tc := range []struct {
		open, high, result, retest, retestExit string
	}{
		{"110", "121", "min_target", "retest_unfilled", ""},
		{"1.1e2", "121", "min_target", "retest_unfilled", ""},
		{"105", "111", "unresolved", "unresolved", ""},
		{"100", "121", "max_target", "filled", "max_target"},
	} {
		t.Run(tc.open, func(t *testing.T) {
			bars := []chartBar{
				practiceTestBar(0, "100", "95", "98"),
				practiceTestBar(1, "104", "100", "103"),
				practiceTestBar(2, tc.high, "99", "105"),
			}
			bars[1].OpenS = "100"
			bars[2].OpenS = tc.open
			got := observePractice(row, bars, bars[2].End, false)
			if got.Cup == nil || got.Result.Key != tc.result ||
				got.Cup.Break.Exit.Key != "min_target" || got.Cup.Break.R != "1" ||
				got.Cup.Retest.Fill.Key != tc.retest || got.Cup.Retest.Exit.Key != tc.retestExit {
				t.Fatalf("outcome %+v, halves %+v", got, got.Cup)
			}
		})
	}
}

func TestPracticeCupOpenAndIntrabarOrder(t *testing.T) {
	cases := []struct {
		name, open, high, low, last                   string
		heldRetest                                    bool
		result, breakExit, breakPrice, breakR         string
		retestEntry, retestExit, retestPrice, retestR string
	}{
		{"held targets at open", "121", "121", "89", "95", true,
			"max_target", "min_target", "121", "2.1", "100", "max_target", "121", "2.1"},
		{"gap through pending retest and stop", "90", "121", "89", "105", false,
			"stopped", "stopped", "90", "-1", "90", "stopped", "90", "0"},
		{"held halves stop first at open", "90", "121", "89", "105", true,
			"stopped", "stopped", "90", "-1", "100", "stopped", "90", "-1"},
		{"downward retest then stop", "105", "106", "89", "95", false,
			"stopped", "stopped", "90", "-1", "100", "stopped", "90", "-1"},
		{"retest at open then minimum target", "95", "112", "94", "111", false,
			"deadline_exit", "min_target", "110", "1", "95", "deadline_exit", "111", "1.6"},
		{"independent first target with two held halves", "105", "111", "99", "106", true,
			"deadline_exit", "min_target", "110", "1", "100", "deadline_exit", "106", "0.6"},
		{"keep open target despite ambiguous second exit", "111", "121", "89", "105", true,
			"unresolved", "min_target", "111", "1.1", "100", "unresolved", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bars := []chartBar{
				practiceTestBar(0, "100", "95", "98"),
				practiceTestBar(1, "104", "100", "103"),
			}
			bars[1].OpenS = "100"
			if tc.heldRetest {
				bar := practiceTestBar(len(bars), "106", "100", "105")
				bar.OpenS = "103"
				bars = append(bars, bar)
			}
			bar := practiceTestBar(len(bars), tc.high, tc.low, tc.last)
			bar.OpenS = tc.open
			bars = append(bars, bar)
			row := predictions.PracticeRow{
				Market: "upbit", Kind: chartseries.PatternCup, Deadline: len(bars) - 1, CursorAt: practiceBase,
				Cup: &predictions.PracticeCupAnchors{Left: "100", Bottom: "80", Right: "100", Handle: "90"},
			}
			got := observePractice(row, bars, bar.End, false)
			if got.Cup == nil || got.Result.Key != tc.result ||
				got.Cup.Break.Exit.Key != tc.breakExit || got.Cup.Break.ExitPrice != tc.breakPrice || got.Cup.Break.R != tc.breakR ||
				got.Cup.Retest.EntryPrice != tc.retestEntry || got.Cup.Retest.Exit.Key != tc.retestExit ||
				got.Cup.Retest.ExitPrice != tc.retestPrice || got.Cup.Retest.R != tc.retestR {
				t.Fatalf("outcome %+v, halves %+v", got, got.Cup)
			}
		})
	}
}

func TestPracticeCupCompletesWithExponentOpen(t *testing.T) {
	row := predictions.PracticeRow{
		Market: "upbit", Kind: chartseries.PatternCup, Deadline: 1, CursorAt: practiceBase,
		Cup: &predictions.PracticeCupAnchors{Left: "100", Bottom: "80", Right: "100", Handle: "90"},
	}
	bars := []chartBar{practiceTestBar(0, "100", "95", "98"), practiceTestBar(1, "104", "99", "103")}
	bars[1].OpenS = "1e2"
	got := observePractice(row, bars, bars[1].End, false)
	if got.Cup == nil || got.Cup.Break.Fill.Key != "filled" || got.Cup.Break.Exit.Key != "deadline_exit" {
		t.Fatalf("outcome %+v, halves %+v", got, got.Cup)
	}
}

func TestPracticeExitAndMissingCandleOrder(t *testing.T) {
	row := predictions.PracticeRow{Market: "upbit", TF: "1h", Direction: "bull", Top: "12", Bottom: "10", Stop: "9", Target: "20", Deadline: 3, CursorAt: practiceBase}
	boxBars := []chartBar{practiceTestBar(0, "19", "13", "14"), practiceTestBar(1, "20", "13", "14")}
	cup := row
	cup.Kind = chartseries.PatternCup
	cup.Cup = &predictions.PracticeCupAnchors{Left: "100", Bottom: "80", Right: "100", Handle: "90"}
	cupBars := []chartBar{practiceTestBar(0, "100", "95", "99"), practiceTestBar(1, "110", "99", "109")}
	cupBars[1].OpenS = "99"
	point := func(i int, price string) predictions.PracticeDiamondPoint {
		return predictions.PracticeDiamondPoint{At: practiceTestBar(i, "130", "90", "110").At, Price: price}
	}
	diamond := row
	diamond.Kind = predictions.PracticeDiamond
	diamond.Diamond = &predictions.PracticeDiamondAnchors{
		Start: point(-4, "110"), High: point(-3, "130"), Low: point(-2, "90"),
		LowerHigh: point(-1, "124"), HigherLow: point(0, "100"),
	}
	diamondBars := []chartBar{practiceTestBar(0, "119", "100", "110"), practiceTestBar(1, "131", "120", "130"), practiceTestBar(2, "220", "180", "200")}
	doubleBars := []chartBar{practiceTestBar(0, "104", "99", "102"), practiceTestBar(1, "112", "89", "89")}
	doubleBars[1].OpenS = "100"
	channel := row
	channel.Kind, channel.Direction = predictions.PracticeChannelTouch, "bear"
	channel.Channel = &predictions.PracticeChannelPlan{Upper: "100", Lower: "80", Slope: "1"}
	channelBars := []chartBar{practiceTestBar(0, "98", "90", "97"), practiceTestBar(1, "105", "99", "100"), practiceTestBar(2, "107", "95", "100")}
	td := tdTestRow()
	tdBars := []chartBar{tdTestBar(0, "102", "104", "100", "103"), tdTestBar(1, "98", "100", "97", "99")}
	cases := []struct {
		name, want string
		bars       []chartBar
		grade      func([]chartBar, time.Time) string
	}{
		{"box", "target_first", boxBars, func(b []chartBar, end time.Time) string {
			return observePracticeContacts(row, b, end, false).Result.Key
		}},
		{"ladder", "target_first", boxBars, func(b []chartBar, end time.Time) string { return observePracticeLadderProgress(row, b, end).Result.Key }},
		{"diamond", "evaluation_complete", diamondBars, func(b []chartBar, end time.Time) string {
			return observePracticeDiamond(diamond, b, end, false).Result.Key
		}},
		{"cup", "min_target", cupBars, func(b []chartBar, end time.Time) string { return observePracticeCup(cup, b, end, false).Result.Key }},
		{"double", "evaluated", doubleBars, func(b []chartBar, end time.Time) string {
			levels := chartseries.DoublePriceLevels{Stop: big.NewRat(90, 1), MinTarget: big.NewRat(105, 1), MaxTarget: big.NewRat(110, 1)}
			_, event := observePracticeDouble(row, b, end, false, big.NewRat(100, 1), levels)
			return event.Key
		}},
		{"channel", "stopped", channelBars, func(b []chartBar, end time.Time) string { return observePracticeChannel(channel, b, end).Event.Key }},
		{"top-down", "stopped", tdBars, func(b []chartBar, end time.Time) string { return observeTopDown(td, b, end, true).Event.Key }},
	}
	for _, tc := range cases {
		end := tc.bars[0].End.Add(4 * time.Hour)
		t.Run(tc.name+"/exit_before_missing", func(t *testing.T) {
			if got := tc.grade(tc.bars, end); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
		t.Run(tc.name+"/missing_before_exit", func(t *testing.T) {
			bars := append([]chartBar(nil), tc.bars...)
			for i := 1; i < len(bars); i++ {
				bars[i].At = bars[i].At.Add(time.Hour)
				bars[i].End = bars[i].End.Add(time.Hour)
			}
			if got := tc.grade(bars, end); got != "unavailable" {
				t.Fatalf("got %q, want unavailable", got)
			}
		})
		t.Run(tc.name+"/no_exit_before_trailing_gap", func(t *testing.T) {
			if got := tc.grade(tc.bars[:1], end.Add(24*time.Hour)); got != "unavailable" {
				t.Fatalf("got %q, want unavailable", got)
			}
		})
		t.Run(tc.name+"/incomplete_before_exit", func(t *testing.T) {
			bars := append([]chartBar(nil), tc.bars...)
			bars[1].Partial = true
			if got := tc.grade(bars, end); got != "unavailable" {
				t.Fatalf("got %q, want unavailable", got)
			}
		})
	}
}

func TestUSFourHourPracticeTargetBeforeMissingTuesdayClose(t *testing.T) {
	friday := time.Date(2026, 1, 2, 18, 30, 0, 0, time.UTC)
	monday := friday.AddDate(0, 0, 3).Add(-4 * time.Hour)
	tuesday := monday.AddDate(0, 0, 1)
	row := predictions.PracticeRow{Market: "us", TF: "4h", Direction: "bull", Top: "12", Bottom: "10", Stop: "9", Target: "20", Deadline: 4, CursorAt: friday}
	bars := []chartBar{
		practiceTestBar(0, "19", "13", "14"), practiceTestBar(1, "20", "13", "14"),
		practiceTestBar(2, "19", "13", "14"), practiceTestBar(3, "19", "13", "14"),
	}
	bars[0].At, bars[0].End = friday, friday.Add(150*time.Minute)
	bars[1].At, bars[1].End, bars[1].Follows = monday, monday.Add(4*time.Hour), false
	bars[2].At, bars[2].End = bars[1].End, bars[1].End.Add(150*time.Minute)
	bars[3].At, bars[3].End, bars[3].Follows = tuesday, tuesday.Add(4*time.Hour), false
	got := observePracticeContacts(row, bars, tuesday.Add(7*time.Hour), false)
	if got.Result.Key != "target_first" || !got.Result.At.Equal(monday) || got.Provisional {
		t.Fatalf("got %+v, want a final Monday target", got)
	}
}
