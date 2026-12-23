package board

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

func TestJournalSplitSizing(t *testing.T) {
	in := journalSizingInput{
		Account: "8000", Risk: "3", Stop: "80", halfSize: true,
		Levels:  [3]journalSizingLevel{{Price: "90", Filled: true}, {Price: "120"}, {Price: "110", Filled: true}},
		Targets: [3]journalSizingTarget{{"130", "40"}, {"160", "60"}},
	}
	// The weighted distance is 27.5. Each level's quantity comes from the
	// same 240 budget, including when only a subset of the plan is filled.
	got, err := calculateJournalSizing(in)
	if err != nil || got.Loss != "240" || got.PlannedLoss != "239.99998" || got.Quantity != "8.727272" ||
		got.Position != "938.18174" || got.Average != "107.5" || got.ExposurePercent != "11.727272%" || got.LossPercent != "3%" ||
		!slices.Equal(got.TargetR, []string{"0.818182", "1.909091"}) || got.Blended != "1.472727" || !got.Warn ||
		got.RiskWarning != "근거가 여러 개 겹칠 때만" {
		t.Fatalf("full sizing = %+v, %v", got, err)
	}
	wantLevels := [3]journalSizingLevelAmounts{
		{"1", "2.181818", "196.36362"}, {"2", "2.181818", "261.81816"}, {"3", "4.363636", "479.99996"},
	}
	if got.Levels != wantLevels || got.Half == nil || got.Half.PlannedLoss != "119.99999" ||
		got.Half.Quantity != "4.363636" || got.Half.Position != "469.09087" ||
		got.Half.LossPercent != "1.5%" || got.Half.ExposurePercent != "5.863636%" {
		t.Fatalf("levels = %+v, half = %+v", got.Levels, got.Half)
	}

	in.FilledOnly = true
	filled, err := calculateJournalSizing(in)
	if err != nil || filled.Loss != "240" || filled.PlannedLoss != "152.72726" || filled.Quantity != "6.545454" ||
		filled.Position != "676.36358" || filled.Average != "103.333333" ||
		filled.ExposurePercent != "8.454545%" || filled.LossPercent != "1.909091%" ||
		!slices.Equal(filled.TargetR, []string{"1.142857", "2.428571"}) || filled.Blended != "1.914286" || filled.Warn ||
		filled.Levels[0] != got.Levels[0] || filled.Levels[1].Quantity != "" || filled.Levels[2] != got.Levels[2] ||
		filled.Half == nil || filled.Half.PlannedLoss != "76.36363" || filled.Half.Position != "338.18179" {
		t.Fatalf("filled sizing = %+v, %v", filled, err)
	}
	in.Account, in.FilledOnly = "11000", false
	exact, err := calculateJournalSizing(in)
	if err != nil || exact.Loss != "330" || exact.PlannedLoss != exact.Loss {
		t.Fatalf("exact lot plan = %+v, %v", exact, err)
	}
	in.FilledOnly = true
	in.Levels[0].Filled, in.Levels[2].Filled = false, false
	if _, err := calculateJournalSizing(in); err == nil {
		t.Fatal("accepted filled-only sizing without any fill")
	}
}

func TestJournalSplitSizingShortDecimals(t *testing.T) {
	in := journalSizingInput{
		Account: "100", Risk: "1", Stop: "0.4",
		Levels:  [3]journalSizingLevel{{Price: "0.2", Weight: "30"}, {}, {Price: "0.3", Weight: "70"}},
		Targets: [3]journalSizingTarget{{"0.01", "100"}},
	}
	got, err := calculateJournalSizing(in)
	if err != nil || got.Average != "0.27" || got.Quantity != "7.692307" || got.Position != "2.0769229" ||
		got.PlannedLoss != "0.9999999" || !slices.Equal(got.TargetR, []string{"2"}) {
		t.Fatalf("short sizing = %+v, %v", got, err)
	}
	in.Levels[0].Price = "0.41"
	if _, err := calculateJournalSizing(in); err == nil {
		t.Fatal("accepted levels straddling the stop")
	}
}

func TestJournalSizingRiskLimits(t *testing.T) {
	for _, tc := range []struct {
		risk, budget string
		warn         bool
	}{
		{"1", "100", false}, {"2.000", "200", false}, {"2.0000000000000000001", "200.00000000000000001", true},
		{"3", "300", true}, {"5", "500", true}, {"5.0000000000000000001", "", false},
	} {
		got, err := calculateJournalSizing(journalSizingInput{Account: "10000", Risk: tc.risk, Entry: "100", Stop: "90"})
		if tc.budget == "" {
			if err == nil || err.Error() != "위험 비율은 5%를 초과할 수 없습니다." || got.Quantity != "" {
				t.Errorf("risk %s = %+v, %v", tc.risk, got, err)
			}
		} else if err != nil || got.Loss != tc.budget || (got.RiskWarning == "근거가 여러 개 겹칠 때만") != tc.warn {
			t.Errorf("risk %s = %+v, %v", tc.risk, got, err)
		}
	}
}

func sizingJournalTrade(id int64, closeHour int, exit string) predictions.TradeJournalEntry {
	closed := time.Date(2026, 1, 1, closeHour, 0, 0, 0, time.UTC)
	return predictions.TradeJournalEntry{
		EntryID: id, OwnerEmail: "owner@example.com", ClosedAt: &closed, Side: "long",
		EntryPrice: "100", ExitPrice: exit, InitialStop: "90",
	}
}

func TestJournalLosingStreak(t *testing.T) {
	open := sizingJournalTrade(7, 6, "90")
	open.ClosedAt = nil
	deleted := sizingJournalTrade(8, 7, "120")
	deleted.Deleted = true
	draw := sizingJournalTrade(30, 2, "100")
	recent := []predictions.TradeJournalEntry{
		sizingJournalTrade(2, 5, ""), // Unknown closed outcome.
		sizingJournalTrade(4, 3, "95"), open,
		sizingJournalTrade(3, 4, "90"), deleted,
	}
	entries := append(slices.Clone(recent), draw, sizingJournalTrade(50, 1, "90"))
	if got := journalLosingStreak(entries); got != 2 {
		t.Fatalf("streak before draw = %d, want 2", got)
	}
	if got := journalLosingStreak(append(recent, sizingJournalTrade(9, 8, "110"))); got != 0 {
		t.Fatalf("latest win should end the streak, got %d", got)
	}
}

func TestJournalCalculatorSplitPage(t *testing.T) {
	other := sizingJournalTrade(3, 3, "120")
	other.OwnerEmail = "other@example.com"
	mem := newMemJournal(sizingJournalTrade(1, 1, "90"), sizingJournalTrade(2, 2, "95"), other)
	raw, err := New(&fixture{}, WithTradeJournal(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(raw, "owner@example.com")
	get := httptest.NewRecorder()
	h.ServeHTTP(get, httptest.NewRequest(http.MethodGet, "/journal/calculator", nil))
	requireText(t, get.Body.String(), `<datalist id="board-risk-presets"><option value="1"><option value="2"><option value="3"></datalist>`,
		`name="entry_weight_0" value="25"`, `name="entry_weight_1" value="25"`, `name="entry_weight_2" value="50"`,
		"연패 2회: 기본 비중의 절반 권장")
	form := url.Values{
		"account": {"8000"}, "risk": {"3"}, "stop": {"80"},
		"entry": {"90"}, "entry_1": {"120"}, "entry_2": {"110"},
		"filled_only": {"on"}, "filled_0": {"on"}, "filled_2": {"on"},
		"target_0": {"150"}, "weight_0": {"100"},
	}
	post := func(accept string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/journal/calculator", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("Accept", accept)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec
	}
	html := post("text/html")
	if html.Code != http.StatusOK {
		t.Fatalf("calculator HTML = %d %s", html.Code, html.Body)
	}
	requireText(t, html.Body.String(), "계좌 노출률 (포지션 금액 ÷ 계좌 규모)", "계좌 손실률 (예상 손실 ÷ 계좌 규모)",
		"8.454545%", "1.909091%", "103.333333", "76.36363", "<h2>절반 비중</h2>",
		`data-level="1" hidden`, "근거가 여러 개 겹칠 때만")
	form.Set("risk", "5.1")
	rec := post("application/json")
	var page journalCalculatorView
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != 422 || page.Result != nil ||
		page.Error != "위험 비율은 5%를 초과할 수 없습니다." {
		t.Fatalf("calculator refused result = %d %s (%v)", rec.Code, rec.Body, err)
	}
}

func TestJournalSplitDisplayedQuantitiesRespectLossCap(t *testing.T) {
	in := journalSizingInput{
		Account: "100", Risk: "5", Stop: "1",
		Levels: [3]journalSizingLevel{{Price: "4500001", Filled: true}, {Price: "4500002"}},
	}
	for _, filledOnly := range []bool{false, true} {
		in.FilledOnly = filledOnly
		got, err := calculateJournalSizing(in)
		if err == nil || err.Error() != "손실 한도 안에서 계산할 수 있는 분할 진입 수량이 없습니다." ||
			got.Loss != "" || got.Quantity != "" || got.Levels[0].Quantity != "" || got.Levels[1].Quantity != "" {
			t.Errorf("filled only = %t: sizing = %+v, %v", filledOnly, got, err)
		}
	}
}

func TestJournalSplitTotalsUseDisplayedQuantities(t *testing.T) {
	in := journalSizingInput{
		Account: "100", Risk: "4", Stop: "1",
		Levels:  [3]journalSizingLevel{{Price: "1000001", Weight: "1"}, {Price: "2000001", Weight: "2", Filled: true}},
		Targets: [3]journalSizingTarget{{"6000001", "100"}},
	}
	for _, filledOnly := range []bool{false, true} {
		in.FilledOnly = filledOnly
		got, err := calculateJournalSizing(in)
		if err != nil || got.Loss != "4" || got.PlannedLoss != "2" || got.Quantity != "0.000001" ||
			got.Position != "2.000001" || got.Average != "2000001" || got.LossPercent != "2%" ||
			!slices.Equal(got.TargetR, []string{"2"}) {
			t.Errorf("filled only = %t: sizing = %+v, %v", filledOnly, got, err)
		}
	}
}

func TestJournalSplitZeroQuantityValidatesTargetsAndRefuses(t *testing.T) {
	for _, tc := range []struct {
		name, price, weight, reason string
	}{
		{"missing weight", "5000000", "", "목표가와 비중을 함께 양수로 입력하세요."},
		{"missing price", "", "100", "목표가와 비중을 함께 양수로 입력하세요."},
		{"invalid total", "5000000", "99", "목표 비중의 합계를 100%로 입력하세요."},
		{"valid target", "5000000", "100", "손실 한도 안에서 계산할 수 있는 분할 진입 수량이 없습니다."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := journalSizingInput{
				Account: "100", Risk: "5", Stop: "1",
				Levels:  [3]journalSizingLevel{{Price: "4500001", Filled: true}, {Price: "4500002"}},
				Targets: [3]journalSizingTarget{{tc.price, tc.weight}},
			}
			for _, filledOnly := range []bool{false, true} {
				in.FilledOnly = filledOnly
				got, err := calculateJournalSizing(in)
				if err == nil || err.Error() != tc.reason || got.Quantity != "" || len(got.TargetR) != 0 {
					t.Errorf("filled only = %t: got %+v, %v; want no result and %q", filledOnly, got, err, tc.reason)
				}
			}
		})
	}
}

func TestJournalSplitZeroQuantityTargetSide(t *testing.T) {
	const (
		directionErr = "목표가는 진입가 기준 손절가 반대편에 있어야 합니다."
		quantityErr  = "손실 한도 안에서 계산할 수 있는 분할 진입 수량이 없습니다."
	)
	longLevels := [3]journalSizingLevel{{Price: "4500001", Filled: true}, {Price: "4500002"}}
	shortLevels := [3]journalSizingLevel{{Price: "4500001", Filled: true}, {Price: "4500002"}}
	lowUnfilled := [3]journalSizingLevel{{Price: "4500001"}, {Price: "4500002", Filled: true}}
	highUnfilled := [3]journalSizingLevel{{Price: "4500001", Filled: true}, {Price: "4500002"}}
	for _, tc := range []struct {
		name       string
		stop       string
		levels     [3]journalSizingLevel
		filledOnly bool
		target     string
		wantErr    string
	}{
		{"reported long target below lowest entry", "1", longLevels, false, "0.5", directionErr},
		{"long target at lowest entry", "1", longLevels, true, "4500001", directionErr},
		{"long target above lowest entry", "1", longLevels, false, "4500002", quantityErr},
		{"short target below highest entry", "50000000", shortLevels, false, "4500001", quantityErr},
		{"short target at highest entry", "50000000", shortLevels, true, "4500002", directionErr},
		{"short filled-only target at highest filled entry", "50000000", shortLevels, true, "4500001", directionErr},
		{"short target above highest entry", "50000000", shortLevels, false, "4500003", directionErr},
		{"long filled-only bound excludes lower unfilled entry", "1", lowUnfilled, true, "4500001.5", directionErr},
		{"long all entries bound includes lower unfilled entry", "1", lowUnfilled, false, "4500001.5", quantityErr},
		{"short filled-only bound excludes higher unfilled entry", "50000000", highUnfilled, true, "4500001.5", directionErr},
		{"short all entries bound includes higher unfilled entry", "50000000", highUnfilled, false, "4500001.5", quantityErr},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := journalSizingInput{
				Account: "100", Risk: "5", Stop: tc.stop,
				Levels: tc.levels, FilledOnly: tc.filledOnly,
				Targets: [3]journalSizingTarget{{tc.target, "100"}},
			}
			got, err := calculateJournalSizing(in)
			if err == nil || err.Error() != tc.wantErr || got.Quantity != "" || len(got.TargetR) != 0 {
				t.Errorf("got %+v, %v; want no result and %q", got, err, tc.wantErr)
			}
		})
	}
}

func TestJournalSplitZeroQuantityErrorOrder(t *testing.T) {
	for _, tc := range []struct {
		name, price, weight, wantErr string
	}{
		{"wrong-side target whose weights do not sum to 100", "0.5", "99", "목표가는 진입가 기준 손절가 반대편에 있어야 합니다."},
		{"malformed wrong-side target whose weights do not sum to 100", "bad", "99", "목표가와 비중을 함께 양수로 입력하세요."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := journalSizingInput{
				Account: "100", Risk: "5", Stop: "1",
				Levels:  [3]journalSizingLevel{{Price: "4500001", Filled: true}, {Price: "4500002"}},
				Targets: [3]journalSizingTarget{{tc.price, tc.weight}},
			}
			_, err := calculateJournalSizing(in)
			if err == nil || err.Error() != tc.wantErr {
				t.Errorf("got %v; want %q", err, tc.wantErr)
			}
		})
	}
}

func TestJournalCalculatorJSONReturnsCurrentPause(t *testing.T) {
	entry := func(id int64, closeHour int, price string) predictions.TradeJournalEntry {
		e := sizingJournalTrade(id, closeHour, "120")
		opened := e.ClosedAt.Add(-2 * time.Hour)
		e.OpenedAt = opened
		e.Plan = &predictions.TradeJournalPlan{
			Side: "long", RecordedAt: opened.Add(-time.Minute), EntryPrice: "100", InitialStop: "90", Quantity: "10",
		}
		e.EntryPrice = price
		return e
	}
	mem := newMemJournal(entry(7, 1, "100.2"), entry(8, 2, "100.2"))
	raw, err := New(&fixture{}, WithTradeJournal(mem))
	if err != nil {
		t.Fatal(err)
	}
	h := withOperator(raw, "owner@example.com")
	form := url.Values{"account": {"10000"}, "entry": {"100"}, "stop": {"90"}, "target_0": {"110"}, "weight_0": {"100"}}
	calculate := func() journalCalculatorView {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/journal/calculator", strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		r.Header.Set("Origin", "http://example.com")
		r.Header.Set("Accept", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		var page journalCalculatorView
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil || rec.Code != http.StatusOK {
			t.Fatalf("calculator JSON = %d %s (%v)", rec.Code, rec.Body, err)
		}
		return page
	}
	page := calculate()
	if len(page.Pause) != 1 || page.Pause[0] != "추격 진입" {
		t.Fatalf("calculator JSON Pause = %v, want the current chase pause", page.Pause)
	}
	clear := entry(9, 3, "100")
	mem.entries[clear.EntryID] = clear
	if page = calculate(); len(page.Pause) != 0 {
		t.Fatalf("calculator JSON Pause after a clear = %v, want none", page.Pause)
	}
}
