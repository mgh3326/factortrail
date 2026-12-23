package board

import (
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestFakeoutReplaySavesTrendBoundaryAndDisplaysR(t *testing.T) {
	_, mem, source := practiceHandler(t)
	created := fixtureOpen.Add(3*time.Hour + 15*time.Minute)
	lines := &memLines{rows: []predictions.LineRow{
		savedLine(1, created, predictions.KindTrend, "", fixtureAnchor(0, "10"), fixtureAnchor(2, "11")),
		savedLine(2, fixtureOpen.Add(5*time.Hour+time.Second), predictions.KindHorizontal, "", fixtureAnchor(0, "12")),
		savedLine(3, created, predictions.KindChannel, "", fixtureAnchor(0, "10"), fixtureAnchor(2, "11"), fixtureAnchor(0, "13")),
		savedLine(4, created, predictions.KindHorizontal, "", fixtureAnchor(0, "12")),
	}}
	for i := 0; i < predictions.MaxListLimit; i++ {
		lines.rows = append(lines.rows, savedLine(int64(100+i), fixtureOpen.Add(6*time.Hour), predictions.KindHorizontal, "", fixtureAnchor(0, "12")))
	}

	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem), WithChartLines(lines))
	if err != nil {
		t.Fatal(err)
	}
	handler := withOperator(h, "op@example.com")
	urlFor := func(slot int) string {
		return practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(slot), 10), 0)
	}
	body := request(t, handler, http.MethodGet, urlFor(4), false, http.StatusOK)
	requireText(t, body, "line:1:line", "line:3:lower", "line:3:upper", "line:4:line", "order_block:"+strconv.FormatInt(practiceSlot(0), 10)+":upper",
		"fvg:"+strconv.FormatInt(practiceSlot(0), 10)+":lower")
	rejectText(t, body, "line:2:line", "그린 선 #2")
	form := url.Values{"kind": {"fakeout"}, "boundary": {"line:2:line"}, "direction": {"bull"}, "tp1": {"15"}, "tp2": {"16"}}
	save := func(slot, status int) *httptest.ResponseRecorder {
		t.Helper()
		postURL := strings.Replace(urlFor(slot), "/symbol/chart?", "/symbol/chart/practice?", 1)
		req := httptest.NewRequest("POST", postURL, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("slot %d returned %d, want %d", slot, rec.Code, status)
		}
		return rec
	}
	save(4, http.StatusUnprocessableEntity)
	form.Set("boundary", "line:1:line")
	save(8, http.StatusUnprocessableEntity) // the fixture clock is inside bar 8
	if len(mem.rows) != 0 {
		t.Fatalf("saved rejected signal: %+v", mem.rows)
	}
	form.Set("fakeout_preview", "1")
	preview := save(4, http.StatusOK)
	requireText(t, preview.Body.String(), "손절 11.4", `name="tp1" inputmode="decimal" maxlength="64" value="15"`)
	if len(mem.rows) != 0 {
		t.Fatal("preview inserted a record")
	}
	form.Del("fakeout_preview")
	rec := save(4, http.StatusSeeOther)
	if len(mem.rows) != 1 {
		t.Fatalf("got %d records", len(mem.rows))
	}
	row := mem.rows[0]
	// The trend starts at 10 but is 12 on bar 4. Only the latter was crossed.
	if row.Kind != predictions.PracticeFakeout || row.Direction != "bull" || row.Stop != "11.4" ||
		row.Fakeout.Boundary.Price != "12" || !row.Fakeout.Boundary.CreatedAt.Equal(created) || row.Fakeout.Boundary.Kind != predictions.KindTrend {
		t.Fatalf("unexpected saved plan: %+v, %+v", row, row.Fakeout)
	}
	atSignal := request(t, handler, http.MethodGet, rec.Header().Get("Location"), false, http.StatusOK)
	requireText(t, atSignal, `data-outcome="pending"`, "추세선", "0.00R")
	atExit := request(t, handler, http.MethodGet, urlFor(5), false, http.StatusOK)
	// The next candle hits both the original stop and the first target.
	requireText(t, atExit, `data-outcome="stopped"`, "진입 13", "-1.00R", "같은 봉에서 손절과 목표 도달", "판정 0건")
}

func TestPracticeLineBoundaryUsesReplayAsOfNotSavedAt(t *testing.T) {
	_, mem, source := practiceHandler(t)
	// Saved at 09:00Z, after the practice cursor's cutoff, but replayed at
	// 03:15Z: the line exists at the cursor and is a boundary option.
	asOf := fixtureOpen.Add(3*time.Hour + 15*time.Minute)
	row := replaySavedLine(savedLine(1, fixtureOpen.Add(9*time.Hour), predictions.KindHorizontal, "", fixtureAnchor(0, "12")), asOf)
	lines := &memLines{rows: []predictions.LineRow{row}}
	h, err := New(&fixture{}, WithChart(source), WithChartPractice(mem), WithChartLines(lines))
	if err != nil {
		t.Fatal(err)
	}
	handler := withOperator(h, "op@example.com")
	urlFor := practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(4), 10), 0)
	body := request(t, handler, http.MethodGet, urlFor, false, http.StatusOK)
	requireText(t, body, "line:1:line", "그린 선 #1")
}

func TestFakeoutBoundaryFromPatternNeckline(t *testing.T) {
	cursor := practiceTestBar(4, "15", "10", "12")
	pattern := chartseries.Pattern{Kind: chartseries.PatternCup, Neckline: testFakeoutPrice(t, "11"),
		FirstAt: practiceBase, MiddleAt: practiceBase.Add(time.Hour), SecondAt: practiceBase.Add(2 * time.Hour),
		FormedAt: practiceBase.Add(3 * time.Hour)}
	future := pattern
	future.FormedAt = cursor.End
	view := &chartView{Practice: &practiceView{Fakeout: fakeoutView{cutoff: cursor.End}}}
	slotTime := func(i int) time.Time { return practiceBase.Add(time.Duration(i) * time.Hour) }
	data := &chartData{}
	addPatterns(view, data, []chartseries.Pattern{pattern, future}, nil, slotTime, func(time.Time) int { return 3 }, 5, "KRW", "1h")
	options := view.Practice.Fakeout.Boundaries
	if len(options) != 1 || options[0].Kind != "neckline" || options[0].Price != "11" || !options[0].CreatedAt.Equal(pattern.FormedAt) {
		t.Fatalf("neckline options: %+v", options)
	}
}

func TestFakeoutPlanTargetsAndDefaultLimit(t *testing.T) {
	bar := practiceTestBar(4, "15", "9", "11")
	v := fakeoutView{Boundaries: []predictions.PracticeBoundary{{Key: "test", Price: "10", CreatedAt: bar.At}}}
	data := &chartData{Decimals: 2, OB: []jOB{{Bull: false}}, obEdges: []zoneEdges{{testFakeoutPrice(t, "13"), testFakeoutPrice(t, "12")}}}
	pivots := []chartseries.Pivot{
		{Kind: "high", Price: "11", ConfirmedAt: bar.End.Add(time.Hour)},
		{Kind: "low", Price: "11", ConfirmedAt: bar.At},
		{Kind: "high", Price: "14", ConfirmedAt: bar.At},
	}
	values := url.Values{"boundary": {"test"}, "direction": {"bull"}, "fakeout_entry": {"retest_limit"}, "break_even": {"1"}}
	parse := func() (predictions.PracticeRow, bool) {
		req := httptest.NewRequest("POST", "/", strings.NewReader(values.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		return v.form(req, "upbit", "KRW-BTC", "1h", bar, data, pivots)
	}
	row, ok := parse()
	if !ok || row.Stop != "8.99" || row.Target != "12" || v.Target != "12" || row.Fakeout.RetestBars != 3 || !row.Fakeout.BreakEven || row.Fakeout.Target2 != "" {
		t.Fatalf("default plan: %+v, %+v", row, row.Fakeout)
	}
	values.Set("tp1", "14")
	values.Set("tp2", "18")
	values.Set("retest_bars", "5")
	row, ok = parse()
	if !ok || row.Target != "14" || row.Fakeout.Target2 != "18" || row.Fakeout.RetestBars != 5 {
		t.Fatalf("edited plan: %+v, %+v", row, row.Fakeout)
	}
	values.Set("tp2", "13")
	if _, ok := parse(); ok {
		t.Fatal("accepted TP2 inside TP1")
	}
	values.Set("direction", "bear")
	values.Set("tp1", "9")
	values.Del("tp2")
	bar.CloseS = "9.5"
	row, ok = parse()
	if !ok || row.Direction != "bear" || row.Stop != "15.01" {
		t.Fatalf("bull trap: %+v", row)
	}
	bar.CloseS = "10"
	if _, ok := parse(); ok {
		t.Fatal("accepted a close exactly at the boundary")
	}
	bar.CloseS = "9.5"
	values.Set("tp1", "0")
	if _, ok := parse(); ok {
		t.Error("accepted zero TP1")
	}
	values.Set("tp1", "9")
	values.Set("tp2", "0")
	if _, ok := parse(); ok {
		t.Error("accepted zero TP2")
	}
}

func TestFakeoutOutcomes(t *testing.T) {
	bar := func(slot int, open, high, low, closePrice string) chartBar {
		b := practiceTestBar(slot, high, low, closePrice)
		b.OpenS = open
		return b
	}
	signal := bar(0, "101", "106", "99", "104")
	long := predictions.PracticeRow{Market: "upbit", TF: "1h", Direction: "bull", CursorAt: signal.At, Deadline: predictions.PracticeMaxDeadline, Stop: "98", Target: "108",
		Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}, Target2: "114"}}
	for _, tc := range []struct {
		name, direction, stop, target, tp2, key, r string
		retest                                     int
		be, ambiguous                              bool
		bars                                       []chartBar
	}{
		{"bear trap long win", "bull", "98", "108", "114", "tp1_then_tp2", "2.25", 0, false, false,
			[]chartBar{bar(1, "102", "108", "100", "107"), bar(2, "108", "114", "105", "113")}},
		{"bull trap short loss", "bear", "108", "96", "", "stopped", "-1.00", 0, false, false,
			[]chartBar{bar(1, "102", "108", "100", "107")}},
		{"ambiguous stop and target", "bull", "98", "108", "114", "stopped", "-1.00", 0, false, true,
			[]chartBar{bar(1, "102", "114", "98", "110")}},
		{"long both targets at open", "bull", "98", "108", "114", "tp1_then_tp2", "3.25", 0, false, false,
			[]chartBar{bar(1, "102", "105", "100", "104"), bar(2, "115", "116", "97", "101")}},
		{"short both targets at open", "bear", "106", "96", "90", "tp1_then_tp2", "3.25", 0, false, false,
			[]chartBar{bar(1, "102", "104", "98", "101"), bar(2, "89", "107", "88", "103")}},
		{"long remaining target at open", "bull", "98", "108", "114", "tp1_then_tp2", "2.38", 0, true, false,
			[]chartBar{bar(1, "102", "108", "100", "107"), bar(2, "115", "116", "97", "101")}},
		{"short remaining target at open", "bear", "106", "96", "90", "tp1_then_tp2", "2.38", 0, true, false,
			[]chartBar{bar(1, "102", "104", "96", "97"), bar(2, "89", "107", "88", "103")}},
		{"opening TP1 before later stop", "bull", "98", "108", "114", "tp1_then_stop", "0.50", 0, true, false,
			[]chartBar{bar(1, "102", "105", "100", "104"), bar(2, "110", "112", "97", "101")}},
		{"hold half then break even", "bull", "98", "108", "", "tp1_then_stop", "0.75", 0, true, false,
			[]chartBar{bar(1, "102", "108", "100", "107"), bar(2, "105", "106", "102", "104")}},
		{"original stop on half", "bull", "98", "108", "", "tp1_then_stop", "0.25", 0, false, false,
			[]chartBar{bar(1, "102", "108", "100", "107"), bar(2, "105", "106", "98", "99")}},
		{"hold stays open", "bull", "98", "108", "", "pending", "0.75", 0, true, false,
			[]chartBar{bar(1, "102", "108", "100", "107")}},
		{"limit not reached by expiry", "bull", "98", "108", "", "not_entered", "0.00", 2, false, false,
			[]chartBar{bar(1, "102", "108", "101", "107"), bar(2, "107", "110", "101", "108"), bar(3, "108", "109", "99", "100")}},
		{"limit still working", "bull", "98", "108", "", "pending", "0.00", 2, false, false,
			[]chartBar{bar(1, "102", "108", "101", "107")}},
		{"last eligible retest fills at fixed price", "bull", "98", "108", "114", "tp1_then_tp2", "5.50", 2, false, false,
			[]chartBar{bar(1, "102", "108", "101", "102"), bar(2, "102", "114", "100", "114")}},
		{"target wick may precede limit fill", "bull", "98", "108", "114", "pending", "0.00", 1, false, false,
			[]chartBar{bar(1, "102", "114", "100", "102")}},
		{"closed observations only", "bull", "98", "108", "114", "pending", "0.00", 0, false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := long
			row.Direction, row.Stop, row.Target = tc.direction, tc.stop, tc.target
			row.Fakeout = &predictions.PracticeFakeoutPlan{Boundary: long.Fakeout.Boundary, RetestBars: tc.retest, Target2: tc.tp2, BreakEven: tc.be}
			bars := append([]chartBar{signal}, tc.bars...)
			cutoff := bars[len(bars)-1].End
			bars = append(bars, bar(len(bars), "105", "120", "90", "105"))
			out := observeFakeout(row, bars, cutoff)
			if out.Event.Key != tc.key || out.R != tc.r || out.Ambiguous != tc.ambiguous {
				t.Fatalf("result %+v, want %s at %s R (ambiguous %t)", out, tc.key, tc.r, tc.ambiguous)
			}
		})
	}
}

func testFakeoutPrice(t *testing.T, text string) *big.Rat {
	t.Helper()
	price, ok := exactPrice(text)
	if !ok {
		t.Fatalf("invalid fixture price %q", text)
	}
	return price
}

func TestFakeoutReplayAndHistoryUseSameDeadline(t *testing.T) {
	bars := make([]chartBar, predictions.PracticeMaxDeadline+2)
	for i := range bars {
		bars[i] = practiceTestBar(i, "105", "100", "102")
	}
	row := predictions.PracticeRow{Market: "binance", TF: "1h", CursorAt: bars[0].At,
		Direction: "bull", Stop: "98", Target: "105", Deadline: predictions.PracticeMaxDeadline,
		Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}, Target2: "110"}}
	last := len(bars) - 1
	bars[last].HighS = "110"
	cutoff := bars[last].End
	want := observeFakeout(row, bars[:last], cutoff)
	got := observeFakeout(row, bars, cutoff)
	if want.Event.Key != "deadline_exit" || want.R != "0.38" || !want.Event.At.Equal(bars[last-1].At) || *got != *want {
		t.Fatalf("replay %+v differs from archived observation %+v", got, want)
	}
	bars[last-1].HighS = "110"
	for _, input := range [][]chartBar{bars, bars[:last]} {
		if out := observeFakeout(row, input, cutoff); out.Event.Key != "tp1_then_tp2" || out.R != "1.38" {
			t.Fatalf("last eligible bar: %+v", out)
		}
	}
}

func TestFakeoutOutcomeEndsAtDeadline(t *testing.T) {
	bar := func(slot int, open, high, low, closePrice string) chartBar {
		b := practiceTestBar(slot, high, low, closePrice)
		b.OpenS = open
		return b
	}
	signal := bar(0, "101", "106", "99", "104")
	base := predictions.PracticeRow{Market: "upbit", TF: "1h", Direction: "bull", CursorAt: signal.At,
		Deadline: 2, Stop: "98", Target: "104",
		Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}}}
	for _, tc := range []struct {
		name, key, r string
		deadline     int
		plan         predictions.PracticeFakeoutPlan
		future       []chartBar
	}{
		{"held in full", "deadline_exit", "0.50", 2, predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}},
			[]chartBar{bar(1, "100", "102", "99", "101"), bar(2, "100", "103", "99", "101"), bar(3, "100", "103", "99", "101")}},
		{"half held after first target", "deadline_exit", "1.25", 2, predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}, Target2: "108", BreakEven: true},
			[]chartBar{bar(1, "100", "105", "99", "101"), bar(2, "100", "103", "101", "101"), bar(3, "100", "103", "101", "101")}},
		{"no second target", "deadline_exit", "1.25", 2, predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}},
			[]chartBar{bar(1, "100", "105", "99", "101"), bar(2, "100", "103", "101", "101"), bar(3, "100", "103", "101", "101")}},
		{"never entered", "not_entered", "", 2, predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "99"}, RetestBars: 5},
			[]chartBar{bar(1, "101", "103", "100.5", "101"), bar(2, "101", "103", "100.5", "101"), bar(3, "101", "103", "100.5", "101")}},
		{"stop in deadline bar", "stopped", "-1.00", 2, predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}},
			[]chartBar{bar(1, "100", "102", "99", "101"), bar(2, "100", "102", "97", "99"), bar(3, "100", "103", "99", "101")}},
		{"target in deadline bar", "tp1_then_tp2", "3.00", 2, predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "100"}, Target2: "108"},
			[]chartBar{bar(1, "100", "102", "99", "101"), bar(2, "100", "109", "99", "101"), bar(3, "100", "103", "99", "101")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := base
			row.Deadline, row.Fakeout = tc.deadline, &tc.plan
			// For a limit entry the stop sits below the boundary.
			if tc.plan.RetestBars > 0 {
				row.Stop = "97"
			}
			bars := append([]chartBar{signal}, tc.future...)
			deadlineBar := bars[tc.deadline]
			cutoff := deadlineBar.End
			want := &fakeoutOutcome{Event: practiceEvent{Key: tc.key, At: deadlineBar.At}, R: tc.r}
			for _, input := range [][]chartBar{bars, bars[:tc.deadline+1]} {
				got := observeFakeout(row, input, cutoff)
				if got.Event.Key != want.Event.Key || got.R != want.R || !got.Event.At.Equal(want.Event.At) {
					t.Fatalf("got %+v, want %+v", got, want)
				}
			}
			// Before the deadline bar closes the row is still pending.
			if tc.key == "deadline_exit" {
				open := observeFakeout(row, bars, deadlineBar.At.Add(30*time.Minute))
				if open.Event.Key != "pending" {
					t.Fatalf("before deadline close: %+v", open)
				}
			}
		})
	}
}

func TestFakeoutDeadlineShowsResultOnlyWhenNotPending(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	mem.rows = append(mem.rows, predictions.PracticeRow{
		ID: 1, OwnerEmail: "op@example.com", Market: "upbit", Symbol: "KRW-BTC", TF: "1h",
		Kind: predictions.PracticeFakeout, Direction: "bull",
		CursorAt: time.Unix(practiceSlot(0), 0), SavedAt: practiceBase, Deadline: 2,
		Stop: "9", Target: "20",
		Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "10"}},
	})
	urlFor := func(slot int) string {
		return practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(slot), 10), 0)
	}
	before := request(t, h, http.MethodGet, urlFor(1), false, http.StatusOK)
	requireText(t, before, `data-outcome="pending"`, "현재까지 결과 확인")
	after := request(t, h, http.MethodGet, urlFor(8), false, http.StatusOK)
	requireText(t, after, `data-outcome="deadline_exit"`, "관찰 기한 종료")
	rejectText(t, after, "현재까지 결과 확인")
}

func TestPracticeEvaluationLinkForUnavailableAndProvisionalRows(t *testing.T) {
	t.Run("unavailable aged out fakeout", func(t *testing.T) {
		h, mem, _ := practiceHandler(t)
		old := practiceBase.Add(-3 * time.Hour)
		mem.rows = append(mem.rows, predictions.PracticeRow{
			ID: 1, OwnerEmail: "op@example.com", Market: "upbit", Symbol: "KRW-BTC", TF: "1h",
			Kind: predictions.PracticeFakeout, Direction: "bull",
			CursorAt: old, SavedAt: practiceBase, Deadline: 5,
			Stop: "9", Target: "20",
			Fakeout: &predictions.PracticeFakeoutPlan{Boundary: predictions.PracticeBoundary{Price: "10"}},
		})
		urlFor := practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(8), 10), 0)
		page := request(t, h, http.MethodGet, urlFor, false, http.StatusOK)
		requireText(t, page, `data-outcome="unavailable"`, "현재까지 결과 확인")
	})
	t.Run("provisional outcome", func(t *testing.T) {
		h, mem, _ := practiceHandler(t)
		mem.rows = append(mem.rows, predictions.PracticeRow{
			ID: 1, OwnerEmail: "op@example.com", Market: "upbit", Symbol: "KRW-BTC", TF: "1h",
			Kind: "other", Direction: "bull", Top: "5", Bottom: "3", Stop: "2", Target: "20",
			CursorAt: practiceBase, SavedAt: practiceBase, Deadline: 5,
		})
		urlFor := practiceURL("upbit", "KRW-BTC", "1h", strconv.FormatInt(practiceSlot(2), 10), 1)
		page := request(t, h, http.MethodGet, urlFor, false, http.StatusOK)
		requireText(t, page, `data-outcome="not_reached"`, "기한 전", "현재까지 결과 확인")
	})
}
