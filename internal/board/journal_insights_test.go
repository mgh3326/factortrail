package board

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestJournalDashboardMetrics(t *testing.T) {
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, kst)
	for _, tc := range []struct {
		name                         string
		pnls, exits                  []string
		pnl, drawdown, pf, rate, avg string
		unknown                      int
	}{
		{"mixed", []string{"-40", "90", "-70", "10"}, []string{"90", "120", "", "100"}, "-10", "70", "0.909091", "25%", "0.333333R", 1},
		{"only gains", []string{"15"}, []string{""}, "15", "0", "∞", "100%", "—", 1},
		{"flat", []string{"0"}, []string{"100"}, "0", "0", "—", "0%", "0R", 0},
		{"loss from zero", []string{"-4"}, []string{"90"}, "-4", "4", "0", "0%", "-1R", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries []predictions.TradeJournalEntry
			for i, pnl := range tc.pnls {
				entry := handlerJournalEntry(int64(i+1), "SYNTH")
				entry.OpenedAt = now.Add(-time.Duration(len(tc.pnls)-i) * time.Hour)
				entry.PnL, entry.ExitPrice, entry.Style, entry.Emotion = pnl, tc.exits[i], "swing", "calm"
				entries = append(entries, entry)
			}
			slices.Reverse(entries)
			rows := journalDashboard(entries, now.AddDate(0, 0, -1), now)
			if len(rows) != 1 {
				t.Fatalf("dashboard groups = %+v", rows)
			}
			row := rows[0]
			if row.PnL != tc.pnl || row.Drawdown != tc.drawdown || row.ProfitFactor != tc.pf || row.WinRate != tc.rate || row.AvgR != tc.avg || row.UnknownR != tc.unknown || row.Count != len(entries) || row.Points == "" {
				t.Fatalf("unexpected metrics: %+v", row)
			}
			for _, group := range []struct {
				rows  []journalPnLRow
				label string
			}{{row.Symbols, "SYNTH"}, {row.Styles, "중기"}, {row.Emotions, "차분"}} {
				if len(group.rows) != 1 || group.rows[0].Label != group.label || group.rows[0].PnL != tc.pnl {
					t.Errorf("breakdown = %+v", group.rows)
				}
			}
			day := row.Months[0].Days[now.Day()-1]
			if day.PnL != tc.pnl || day.Tone == "none" {
				t.Errorf("daily P&L cell = %+v", day)
			}
		})
	}
}

func TestJournalSetupCombinations(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	for i := range 20 {
		entry := handlerJournalEntry(int64(i+1), "SYNTH")
		entry.SetupTags = []string{"A"}
		entry.PnL = "100"
		switch {
		case i < 4:
			entry.SetupTags = []string{"C", "B", "A", "D", "A"}
		case i == 4:
			entry.SetupTags = []string{"B", "C", "A"}
			entry.InitialStop, entry.PnL = "", "-100"
		case i < 9:
			entry.SetupTags = []string{"B", "A"}
			entry.ExitPrice = "90"
		case i == 9:
			entry.SetupTags = []string{"A", "B"}
			entry.InitialStop, entry.ExitPrice, entry.Quantity, entry.PnL = "", "", "", ""
		}
		entries = append(entries, entry)
	}
	rows := journalSetups(entries)
	if len(rows) != 7 {
		t.Fatalf("expected seven subsets of A/B/C, got %+v", rows)
	}
	want := map[string]struct {
		count                 int
		reliability, win, avg string
	}{
		"A":         {20, "높음", "73.684211%", "1.333333R"},
		"B":         {10, "보통", "44.444444%", "0.5R"},
		"A · B":     {10, "보통", "44.444444%", "0.5R"},
		"C":         {5, "참고", "80%", "2R"},
		"A · C":     {5, "참고", "80%", "2R"},
		"B · C":     {5, "참고", "80%", "2R"},
		"A · B · C": {5, "참고", "80%", "2R"},
	}
	for i, row := range rows {
		w, ok := want[row.Tags]
		if !ok || row.Count != w.count || row.Reliability != w.reliability || row.WinRate != w.win || row.AvgR != w.avg {
			t.Errorf("unexpected setup: %+v", row)
		}
		if i > 0 && rows[i-1].r.Cmp(row.r) < 0 {
			t.Errorf("setups out of average R order: %+v", rows)
		}
		if row.Count == 5 && row.AvgReturn != "6%" {
			t.Errorf("five-entry return = %s", row.AvgReturn)
		}
		delete(want, row.Tags)
	}
}

func TestJournalSizing(t *testing.T) {
	for _, tc := range []struct {
		name, risk, stop string
		targets          [3]journalSizingTarget
		want             journalSizingResult
		invalid          bool
	}{
		{name: "default risk", stop: "90", want: journalSizingResult{Loss: "100", Quantity: "10", Position: "1000"}},
		{name: "long, three exact weights", risk: "2", stop: "90", targets: [3]journalSizingTarget{{"110", "20"}, {"120", "30"}, {"130", "50"}}, want: journalSizingResult{Loss: "200", Quantity: "20", Position: "2000", Blended: "2.3", TargetR: []string{"1", "2", "3"}}},
		{name: "short warning", stop: "110", targets: [3]journalSizingTarget{{"90", "75"}, {"80", "25"}}, want: journalSizingResult{Loss: "100", Quantity: "10", Position: "1000", Blended: "1.25", TargetR: []string{"1", "2"}, Warn: true}},
		{name: "threshold equality", stop: "90", targets: [3]journalSizingTarget{{"115", "100"}}, want: journalSizingResult{Loss: "100", Quantity: "10", Position: "1000", Blended: "1.5", TargetR: []string{"1.5"}}},
		{name: "zero risk distance", stop: "100", invalid: true},
		{name: "invalid percent", stop: "90", risk: "101", invalid: true},
		{name: "wrong target side", stop: "110", targets: [3]journalSizingTarget{{"120", "100"}}, invalid: true},
		{name: "underallocated", stop: "90", targets: [3]journalSizingTarget{{"120", "99.99"}}, invalid: true},
		{name: "incomplete target", stop: "90", targets: [3]journalSizingTarget{{"120", ""}}, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := calculateJournalSizing(journalSizingInput{Account: "10000", Risk: tc.risk, Entry: "100", Stop: tc.stop, Targets: tc.targets})
			if tc.invalid {
				if err == nil {
					t.Fatalf("accepted invalid sizing: %+v", got)
				}
				return
			}
			w := tc.want
			if err != nil || got.Loss != w.Loss || got.Quantity != w.Quantity || got.Position != w.Position || got.Blended != w.Blended || got.Warn != w.Warn || !slices.Equal(got.TargetR, w.TargetR) {
				t.Fatalf("sizing = %+v, %v, want %+v", got, err, w)
			}
		})
	}
}

type insightsTestJournal struct {
	*memJournal
	cycle       predictions.TradeJournalCycle
	action      predictions.TradeJournalCycleAction
	actionOwner string
}

func (m *insightsTestJournal) ReadTradeJournalCycle(context.Context, string) (predictions.TradeJournalCycle, error) {
	return m.cycle, nil
}
func (m *insightsTestJournal) AppendTradeJournalCycle(_ context.Context, owner string, action predictions.TradeJournalCycleAction) error {
	m.actionOwner, m.action = owner, action
	if action.Revision != m.cycle.Revision {
		return predictions.ErrTradeJournalConflict
	}
	return nil
}

func TestJournalInsightsHandlers(t *testing.T) {
	now := time.Now().In(kst)
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, kst)
	mem := &insightsTestJournal{memJournal: newMemJournal()}
	for i := 1; i <= 11; i++ {
		entry := handlerJournalEntry(int64(i), "CURRENT")
		entry.OpenedAt, entry.Lesson, entry.SetupTags = now, "복기", []string{"Test setup"}
		switch i {
		case 8:
			entry.OpenedAt, entry.Symbol = month.AddDate(0, -1, 0), "LASTMONTH"
		case 9:
			entry.OpenedAt, entry.Symbol = month.AddDate(0, -3, 0), "OLDTRADE"
		case 10:
			entry.Currency, entry.Symbol, entry.Source, entry.Quantity = "USD", "PRACTICE", "practice", ""
		case 11:
			entry.OwnerEmail, entry.Symbol = "other@example.com", "OTHEROWNER"
		}
		mem.entries[entry.EntryID] = entry
	}
	mem.cycle = predictions.TradeJournalCycle{Revision: 7, Rules: []string{"진입 전 손절 확인"}, Past: []predictions.TradeJournalCycleClose{
		{EntryIDs: []int64{21, 22, 23, 24, 25, 26, 27, 28, 29, 30}, Rules: []string{"기록 확인"}, Met: []bool{true}, Summary: "지난 복기", ClosedAt: now},
	}}
	raw, err := New(&fixture{}, WithTradeJournal(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(raw, "owner@example.com")
	get := func(handler http.Handler, path string, status int) string {
		t.Helper()
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != status {
			t.Fatalf("%s: status %d, want %d: %s", path, rec.Code, status, rec.Body)
		}
		return rec.Body.String()
	}
	for _, path := range []string{"/journal/dashboard", "/journal/analysis", "/journal/calculator"} {
		get(raw, path, http.StatusUnauthorized)
	}
	check := func(body string, present bool, fragments ...string) {
		t.Helper()
		for _, fragment := range fragments {
			if strings.Contains(body, fragment) != present {
				t.Errorf("presence of %q should be %t", fragment, present)
			}
		}
	}
	body := get(h, "/journal/dashboard", 200)
	check(body, true, "<h2>KRW</h2>", "<h2>USD</h2>", "수익 팩터", "<polyline points=", "일별 손익", "CURRENT", "매매 유형별 손익", "감정별 손익", "<dd>7</dd>")
	check(body, false, "OLDTRADE", "LASTMONTH", "OTHEROWNER", "PRACTICE")
	body = get(h, "/journal/dashboard?period=quarter", 200)
	check(body, true, "LASTMONTH")
	check(body, false, "OLDTRADE", "OTHEROWNER")
	body = get(h, "/journal/dashboard?period=all", 200)
	check(body, true, "OLDTRADE")
	get(h, "/journal/dashboard?period=wrong", 404)
	body = get(h, "/journal/analysis", 200)
	check(body, true, "Test setup", "보통", "10 / 10건", "지난 복기", "✓ 기록 확인", "진입 전 손절 확인", "주기 마감")
	body = get(h, "/journal/calculator", 200)
	check(body, true, "journal-calculator.js", `name="risk" value="1"`)
	form := url.Values{"action": {"close"}, "revision": {"7"}, "met_1": {"yes"}, "summary": {"복기 마감"}}
	for i := 1; i <= 10; i++ {
		form.Add("entry_id", fmt.Sprint(i))
	}
	if rec := journalPost(t, h, "/journal/analysis/cycle", form, "https://elsewhere.invalid"); rec.Code != 404 || mem.actionOwner != "" {
		t.Fatalf("cross-origin cycle write: status %d, owner %q", rec.Code, mem.actionOwner)
	}
	if rec := journalPost(t, h, "/journal/analysis/cycle", form, "http://example.com"); rec.Code != 303 || mem.actionOwner != "owner@example.com" || !mem.action.Close || !slices.Equal(mem.action.Met, []bool{true}) || len(mem.action.EntryIDs) != 10 {
		t.Fatalf("close: status %d, action %+v", rec.Code, mem.action)
	}
	form.Set("revision", "6")
	if rec := journalPost(t, h, "/journal/analysis/cycle", form, "http://example.com"); rec.Code != 409 {
		t.Fatalf("stale close status = %d", rec.Code)
	}
	form = url.Values{"account": {"10000"}, "entry": {"100"}, "stop": {"90"}, "target_0": {"110"}, "weight_0": {"100"}}
	request := httptest.NewRequest(http.MethodPost, "/journal/calculator", strings.NewReader(form.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, request)
	var page journalCalculatorView
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 200 || page.Result == nil || page.Result.Quantity != "10" || !page.Result.Warn {
		t.Fatalf("calculator JSON = %d %s (%v)", rec.Code, rec.Body, err)
	}
	form.Set("stop", "100")
	if rec := journalPost(t, h, "/journal/calculator", form, "http://example.com"); rec.Code != 422 {
		t.Fatalf("calculator accepted invalid stop: %d", rec.Code)
	}
}

func TestJournalSizingQuantityRespectsLossCap(t *testing.T) {
	for _, tc := range []struct {
		account, entry, stop, cap, quantity, position string
	}{
		{"10000", "200000000", "50000000", "100", "0", "0"},
		{"100", "2000000", "200000", "1", "0", "0"},
		{"100", "3", "1.5", "1", "0.666666", "1.999998"},
	} {
		out, err := calculateJournalSizing(journalSizingInput{Account: tc.account, Entry: tc.entry, Stop: tc.stop})
		if err != nil || out.Loss != tc.cap || out.Quantity != tc.quantity || out.Position != tc.position {
			t.Errorf("sizing %s at %s / %s = %+v, %v", tc.account, tc.entry, tc.stop, out, err)
		}
	}
}

func TestJournalDashboardPlotsLargeRealizedPnL(t *testing.T) {
	entry := handlerJournalEntry(1, "SYNTH")
	entry.PnL = "1" + strings.Repeat("0", 309)
	loss := entry
	loss.EntryID, loss.PnL = 2, "-"+entry.PnL
	rows := journalDashboard([]predictions.TradeJournalEntry{loss, entry}, entry.OpenedAt, entry.OpenedAt)
	if len(rows) != 1 || rows[0].Points != "5.00,115.00 250.00,5.00 495.00,115.00" {
		var points string
		if len(rows) == 1 {
			points = rows[0].Points
		}
		t.Fatalf("SVG points = %q", points)
	}
}

func TestJournalSetupOutcomesAndCandidates(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	for i, pnl := range []string{"10", "-10", "9", "-9", "0", "500"} {
		e := handlerJournalEntry(int64(i+1), "SYNTH")
		e.SetupTags, e.Regime, e.PnL = []string{"B", "A", "A"}, "trend", pnl
		if i == 5 {
			e.Quantity = ""
		}
		entries = append(entries, e)
	}
	open := entries[0]
	open.ExitPrice, open.PnL = "", ""
	deleted := entries[1]
	deleted.Deleted = true
	entries = append(entries, open, deleted)
	for i := range 5 {
		e := handlerJournalEntry(int64(i+20), "SYNTH")
		e.SetupTags, e.Regime, e.PnL, e.ExitPrice = []string{"C"}, "range", "100", "90"
		entries = append(entries, e)
	}
	nonEntries := []predictions.TradeJournalNonEntry{
		{SetupTags: []string{"B", "A", "extra"}, Regime: "trend", Reason: "rule_kept_skip"},
		{SetupTags: []string{"A", "B"}, Regime: "trend", Reason: "missed"},
		{SetupTags: []string{"A", "B"}, Regime: "range", Reason: "other"},
		{SetupTags: []string{"A"}, Reason: "missed"},
	}
	all := journalSetupAnalysis(entries, nonEntries, "")
	if len(all) == 0 || all[0].Tags != "C" || all[0].AvgNetR != "1R" || all[0].AvgR != "-1R" {
		t.Fatalf("expected net R ranking ahead of price R ranking: %+v", all)
	}
	want := map[string][4]int{"전체": {9, 6, 1, 1}, "추세": {8, 6, 1, 1}, "횡보": {1, 0, 0, 0}}
	for _, row := range all {
		if row.Tags != "A · B" {
			continue
		}
		if got := [4]int{row.Candidates, row.Taken, row.Skips, row.Missed}; got != want[row.RegimeLabel] {
			t.Errorf("candidate totals in %q = %v", row.RegimeLabel, got)
		}
		// Every A·B trade exits at 120 from 100 with a stop at 90, so each is
		// 2R on price and a win; the win, draw and loss columns follow that,
		// while the net R average stays 0R.
		if row.Taken > 0 && (row.Wins != 6 || row.Losses != 0 || row.Breakeven != 0 || row.Undecided != 0 || row.AvgNetR != "0R") {
			t.Errorf("outcomes: %+v", row)
		}
		delete(want, row.RegimeLabel)
	}
	if len(want) != 0 {
		t.Fatalf("missing regime rows: %v", want)
	}
	rows := journalSetupAnalysis(entries, nonEntries, "unknown")
	if len(rows) != 1 || rows[0].Tags != "A" || rows[0].Candidates != 1 || rows[0].Missed != 1 || rows[0].AvgNetR != "—" {
		t.Fatalf("unknown regime filter: %+v", rows)
	}
}

func TestJournalSetupPeriodDecline(t *testing.T) {
	for _, tc := range []struct {
		name, recentPnL, recentR string
		earlier                  int
		declining                bool
	}{
		{"more than half R", "49", "0.49R", 5, true},
		{"exactly half R", "50", "0.5R", 5, false},
		{"earlier sample too small", "0", "0R", 4, false},
		{"net R unavailable", "", "—", 5, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var entries []predictions.TradeJournalEntry
			for i := range 10 + tc.earlier {
				e := handlerJournalEntry(int64(30-i), "SYNTH")
				at := e.OpenedAt.Add(time.Duration(i) * time.Hour)
				e.ClosedAt, e.PnL = &at, "100"
				e.Regime = "range"
				if i >= tc.earlier {
					e.PnL = tc.recentPnL
					if e.PnL == "" {
						e.Quantity = ""
					}
				}
				entries = append(entries, e)
			}
			rows := journalSetupAnalysis(entries, nil, "range")
			if len(rows) != 1 {
				t.Fatalf("rows: %+v", rows)
			}
			row := rows[0]
			if row.RecentR != tc.recentR || row.EarlierR != "1R" || row.RecentCount != 10 ||
				row.EarlierCount != tc.earlier || row.Declining != tc.declining {
				t.Errorf("period split: %+v", row)
			}
		})
	}
}

func TestJournalSetupDeclineRequiresMeasuredSamples(t *testing.T) {
	for _, tc := range []struct{ recent, earlier int }{{4, 5}, {5, 4}, {5, 5}} {
		var entries []predictions.TradeJournalEntry
		for i := range 15 {
			e := handlerJournalEntry(int64(i+1), "SYNTH")
			if i < 5 {
				e.PnL = "100"
				if i >= tc.earlier {
					e.Quantity = ""
				}
			} else {
				e.PnL = "0"
				if i >= 5+tc.recent {
					e.Quantity = ""
				}
			}
			entries = append(entries, e)
		}
		rows := journalSetupAnalysis(entries, nil, "unknown")
		if len(rows) != 1 || rows[0].RecentKnown != tc.recent || rows[0].EarlierKnown != tc.earlier ||
			rows[0].Declining != (tc.recent >= 5 && tc.earlier >= 5) {
			t.Fatalf("decline for measured counts %+v: %+v", tc, rows)
		}
	}
}

func TestJournalSetupRetainsOpenEntriesForEligibility(t *testing.T) {
	var entries []predictions.TradeJournalEntry
	for i := range 5 {
		e := handlerJournalEntry(int64(i+1), "SYNTH")
		e.SetupTags = []string{"setup"}
		if i == 4 {
			e.ExitPrice = ""
		}
		entries = append(entries, e)
	}
	rows := journalSetupAnalysis(entries, []predictions.TradeJournalNonEntry{
		{SetupTags: []string{"setup"}, Reason: "rule_kept_skip"},
	}, "unknown")
	if len(rows) != 1 || rows[0].Count != 5 || rows[0].Taken != 4 || rows[0].Candidates != 5 ||
		rows[0].RecentCount != 4 || rows[0].Skips != 1 {
		t.Fatalf("open entry eligibility with closed-only candidate arithmetic: %+v", rows)
	}
}
