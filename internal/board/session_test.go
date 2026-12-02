package board

import (
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func fixedNow(year int, month time.Month, day, hour, min int) time.Time {
	return time.Date(year, month, day, hour, min, 0, 0, kst)
}

func withFixedNow(t *testing.T, now time.Time) {
	t.Helper()
	old := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = old })
}

// Repro: at 16:46 KST open the KR run cut at 14:34 (KRX regular).
// Current must be NXT 애프터 while the stored run stays KRX 정규장 14:34,
// with the price basis from the run.
func TestReproCurrentVsStoredSession(t *testing.T) {
	withFixedNow(t, fixedNow(2026, time.November, 30, 16, 46))
	cutoff := time.Date(2026, 11, 30, 5, 34, 0, 0, time.UTC) // 14:34 KST
	basis := time.Date(2026, 11, 29, 11, 0, 0, 0, time.UTC)  // 전일 20:00 KST
	run := at.ScoringRun{
		ScoringRunSummary: at.ScoringRunSummary{
			ID: runID, Market: "kr", Session: "regular",
			CutoffAt: cutoff, StoredAt: cutoff, PriceBasisAt: &basis,
		},
		Boards: map[string][]at.ScoringRow{"buy": {}, "sell": {}},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body,
		"현재 장: NXT 애프터",
		"저장 점수: KRX 정규장 14:34",
		"점수에 쓴 가격 기준: 2026-11-29 20:00 KST",
		"2026-11-30 14:34 KST",
	)
	// Past runs never change: the same stored run under a morning clock
	// still reads KRX 정규장.
	withFixedNow(t, fixedNow(2026, time.November, 30, 10, 0))
	if got := storedSession(&run); got != "KRX 정규장" {
		t.Fatalf("storedSession = %q, want KRX 정규장", got)
	}
	if got := storedLabel("kr", "regular"); got != "KRX 정규장" {
		t.Fatalf("storedLabel = %q, want KRX 정규장", got)
	}
}

func TestCurrentSessionWindows(t *testing.T) {
	monday := func(h, m int) time.Time { return fixedNow(2026, time.November, 30, h, m) }
	for _, tc := range []struct {
		name, market string
		at           time.Time
		want         string
	}{
		{"kr nxt pre", "kr", monday(8, 10), "NXT 프리"},
		{"kr regular", "kr", monday(10, 0), "KRX 정규장"},
		{"kr nxt after", "kr", monday(16, 46), "NXT 애프터"},
		{"kr gap", "kr", monday(15, 35), "미확인"},
		{"kr night", "kr", monday(3, 0), "미확인"},
		{"kr weekend", "kr", time.Date(2026, time.November, 29, 7, 46, 0, 0, time.UTC), "미확인"},
		{"crypto always", "upbit", monday(3, 0), "상시 거래"},
		{"binance always", "binance", monday(3, 0), "상시 거래"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := currentSessionAt(tc.market, tc.at); got != tc.want {
				t.Fatalf("currentSessionAt(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
	// US windows in ET: pre 04:00-09:30, regular 09:30-16:00, post 16:00-20:00.
	// 2026-11-30 is Monday; pick ET times via fixed offset from KST.
	// ET (EST, UTC-5) = KST - 14h.
	et := func(h, m int) time.Time {
		return time.Date(2026, time.November, 30, h, m, 0, 0, time.FixedZone("EST", -5*60*60))
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		want string
	}{
		{"us pre", et(6, 0), "미국 프리"},
		{"us regular", et(10, 0), "미국 정규장"},
		{"us post", et(17, 0), "미국 애프터"},
		{"us night", et(22, 0), "미확인"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := currentSessionAt("us", tc.at); got != tc.want {
				t.Fatalf("currentSessionAt(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestUnknownCalendarDay(t *testing.T) {
	// Weekends and out-of-window times have no known trading status.
	sunday := time.Date(2026, time.November, 29, 7, 46, 0, 0, time.UTC) // 16:46 KST Sunday
	if got := currentSessionAt("kr", sunday); got != "미확인" {
		t.Fatalf("weekend kr = %q, want 미확인", got)
	}
	if got := currentSessionAt("us", sunday); got != "미확인" {
		t.Fatalf("weekend us = %q, want 미확인", got)
	}
	if got := currentSessionAt("kr", fixedNow(2026, time.December, 1, 3, 0)); got != "미확인" {
		t.Fatalf("night kr = %q, want 미확인", got)
	}
	if got := currentSessionAt("xx", fixedNow(2026, time.November, 30, 10, 0)); got != "미확인" {
		t.Fatalf("unknown market = %q, want 미확인", got)
	}
}

func TestStoredSessionLabels(t *testing.T) {
	for _, tc := range []struct{ market, session, want string }{
		{"kr", "regular", "KRX 정규장"},
		{"kr", "KRX_REGULAR", "KRX 정규장"},
		{"kr", "pre_regular", "NXT 프리"},
		{"kr", "post_regular", "NXT 애프터"},
		{"kr", "NXT_POST", "NXT 애프터"},
		{"kr", "KRX_AFTER", "KRX 애프터"},
		{"us", "regular", "미국 정규장"},
		{"us", "US_PRE", "미국 프리"},
		{"us", "US_DAY", "미국 데이"},
		{"upbit", "continuous", "상시 거래"},
		{"binance", "continuous", "상시 거래"},
	} {
		if got := storedLabel(tc.market, tc.session); got != tc.want {
			t.Errorf("storedLabel(%q,%q) = %q, want %q", tc.market, tc.session, got, tc.want)
		}
	}
}

func TestDistinctDataStates(t *testing.T) {
	withFixedNow(t, fixedNow(2026, time.November, 30, 16, 46))

	t.Run("price basis not recorded", func(t *testing.T) {
		run := testRun("kr")
		run.PriceBasisAt = nil
		run.PriceBasisReason = "not_recorded"
		body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
		requireText(t, body, "점수에 쓴 가격 기준: 미기록")
		rejectText(t, body, "기록 없음")
	})

	t.Run("no level plan at cutoff", func(t *testing.T) {
		run := testRun("us")
		run.Symbol = "SYN.X"
		run.LevelPlanReason = "no_plan_proven_at_cutoff"
		run.Boards["buy"] = []at.ScoringRow{{Symbol: run.Symbol, Factors: map[string]at.ScoringFactor{}}}
		body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=us&run="+runID+"&symbol=SYN.X", false, 200)
		requireText(t, body, "기준 시점에 확인된 계획 없음")
	})

	t.Run("stale holdings with observed age", func(t *testing.T) {
		run := testRun("kr")
		observed := run.CutoffAt.Add(-7 * 24 * time.Hour)
		run.Boards["sell"] = []at.ScoringRow{{Symbol: "SYN", HoldingsOldestObservedAt: &observed}}
		run.States = map[string]at.ScoringBoardState{"sell": {State: "held", Reason: "holdings_snapshot_stale"}}
		body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
		requireText(t, body, "오래된 보유 스냅숏", "보유 관찰 시각", "컷오프 기준 7일 전")
	})

	t.Run("holdings read failed", func(t *testing.T) {
		run := testRun("kr")
		run.Boards["sell"] = []at.ScoringRow{}
		run.States = map[string]at.ScoringBoardState{"sell": {State: "unavailable", Reason: "holdings_snapshot_unavailable"}}
		body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr&board=sell", false, 200)
		requireText(t, body, "보유 스냅숏 미수신", "데이터를 사용할 수 없습니다")
		rejectText(t, body, "보유 없음")
	})

	t.Run("confirmed empty holdings", func(t *testing.T) {
		run := testRun("kr")
		run.Boards["sell"] = []at.ScoringRow{}
		run.States = map[string]at.ScoringBoardState{"sell": {State: "empty", Reason: "no_positions"}}
		body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr&board=sell", false, 200)
		requireText(t, body, "보유 없음")
	})

	t.Run("binance snapshot not received never shows empty", func(t *testing.T) {
		run := testRun("binance")
		run.Boards["futures_close"] = []at.ScoringRow{}
		run.States = map[string]at.ScoringBoardState{"futures_close": {State: "unavailable", Reason: "position_snapshot_unavailable"}}
		body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=binance&board=futures_close", false, 200)
		requireText(t, body, "포지션 스냅숏 미수신", "데이터를 사용할 수 없습니다")
		rejectText(t, body, "보유 없음")
	})
}

func TestFiveMinuteRSIIsScoreExcluded(t *testing.T) {
	if !scoreExcluded("rsi_5m") {
		t.Fatal("rsi_5m should be score-excluded")
	}
	if scoreExcluded("rsi") {
		t.Fatal("plain rsi contributes to the score and must not be excluded")
	}
	groups := factorGroups(map[string]at.ScoringFactor{
		"rsi_5m": {Usage: "used", Percentile: "1/3", Observation: &at.ScoringObservation{Value: "63.45"}},
		"rsi":    {Usage: "used", Percentile: "1/3"},
	}, []string{"rsi"})
	var excluded, used []string
	for _, g := range groups {
		for _, f := range g.Factors {
			if g.Title == "점수 미반영" {
				excluded = append(excluded, f.Name)
			} else {
				used = append(used, f.Name)
			}
		}
	}
	if len(excluded) != 1 || excluded[0] != "rsi_5m" {
		t.Fatalf("excluded = %v, want [rsi_5m]", excluded)
	}
	for _, name := range used {
		if name == "rsi_5m" {
			t.Fatalf("rsi_5m leaked into scored group: %v", used)
		}
	}
	if got := observationText("rsi_5m", &at.ScoringObservation{Value: "63.45"}, "kr"); got != "63.5" {
		t.Fatalf("rsi_5m observation = %q, want 63.5", got)
	}
	if got := label("rsi_5m"); got != "RSI (5분)" {
		t.Fatalf("label(rsi_5m) = %q, want RSI (5분)", got)
	}

	run := testRun("kr")
	run.Symbol = "005930"
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: run.Symbol,
		Factors: map[string]at.ScoringFactor{
			"rsi_5m": {Usage: "used", Percentile: "1/3", Observation: &at.ScoringObservation{
				Value: "63.45", Source: "synthetic", EventAt: run.CutoffAt, FirstObservedAt: run.StoredAt,
			}},
		},
	}}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=kr&run="+runID+"&symbol=005930", false, 200)
	requireText(t, body, "점수 미반영", "RSI (5분) · 점수 미반영")
	if strings.Count(body, "점수 미반영") < 2 {
		t.Fatalf("symbol page should label 5-minute RSI wherever shown, got %q", body)
	}
}

func TestFactorLabelsKeepMomentumFlowNews(t *testing.T) {
	for key, want := range map[string]string{
		"momentum": "모멘텀", "flow": "수급", "investor_flow": "투자자 수급", "news": "뉴스",
	} {
		if got := label(key); got != want {
			t.Fatalf("label(%q) = %q, want %q", key, got, want)
		}
	}
	run := testRun("kr")
	run.Symbol = "005930"
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: run.Symbol,
		Factors: map[string]at.ScoringFactor{
			"momentum": {Usage: "used", Percentile: "1/3"},
			"flow":     {Usage: "missing", Reason: "missing_data"},
			"news":     {Usage: "missing", Reason: "missing_data"},
		},
	}}
	body := request(t, handlerFor(t, &fixture{run: run}), "GET", "/symbol?market=kr&run="+runID+"&symbol=005930", false, 200)
	requireText(t, body, "모멘텀", "수급", "뉴스")
	rejectText(t, body, "필수 요인 누락 · momentum")
}
