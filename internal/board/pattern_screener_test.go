package board

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type fakePatternStore struct {
	runs       []PatternRunInfo
	snapshots  map[string]PatternStoreSnapshot
	runsErr    error
	storeErr   error
	runsCalls  int
	storeCalls int
	// evidence is keyed by market|tf|symbol|kind|direction (hk 9123).
	evidence      map[string]PatternChartEvidence
	evidenceErr   error
	evidenceCalls int
}

func (f *fakePatternStore) ReadPatternChartEvidence(_ context.Context, market, tf, symbol, kind, direction string) (PatternChartEvidence, error) {
	f.evidenceCalls++
	if f.evidenceErr != nil {
		return PatternChartEvidence{}, f.evidenceErr
	}
	return f.evidence[strings.Join([]string{market, tf, symbol, kind, direction}, "|")], nil
}

func (f *fakePatternStore) ReadPatternRuns(context.Context) ([]PatternRunInfo, error) {
	f.runsCalls++
	return f.runs, f.runsErr
}

func (f *fakePatternStore) ReadPatternStore(_ context.Context, market, tf string) (PatternStoreSnapshot, error) {
	f.storeCalls++
	if f.storeErr != nil {
		return PatternStoreSnapshot{}, f.storeErr
	}
	return f.snapshots[market+"|"+tf], nil
}

func storedAnchors(t *testing.T, signalAt, entry, boundary string, volume any) json.RawMessage {
	t.Helper()
	values := map[string]any{"signal_at": signalAt, "entry_close": entry}
	if boundary != "" {
		values["breakout_level"] = boundary
	}
	if volume != nil {
		values["volume_ratio"] = volume
		if ratio, ok := volume.(float64); ok && ratio >= 1.8 {
			values["confluence"] = map[string]any{"volume_ratio_gte_1_8": true}
		}
	}
	raw, err := json.Marshal(values)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func storedTestClock(t *testing.T, now time.Time) {
	t.Helper()
	zoneClock(t, now)
}

func storedTestStore(t *testing.T) *fakePatternStore {
	t.Helper()
	basis := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	runTime := time.Date(2026, 12, 14, 23, 0, 0, 0, time.UTC) // 08:00 KST
	run := PatternRunInfo{ID: 7, Market: "kr", TF: "1d", ComputedAt: runTime, InputBasisAt: &basis, DefinitionVersion: "barlab-patterns-v2"}
	ev := func(symbol, name, kind, direction, state string, ageDays int, entry, target, stopTight, stopWide string, volume any) PatternEvent {
		at := basis.Add(-time.Duration(ageDays) * 24 * time.Hour).Format(time.RFC3339)
		event := PatternEvent{
			Market: "kr", TF: "1d", Symbol: symbol, Name: name, Venue: "KRX",
			Kind: kind, Direction: direction, State: state,
			StartAt: basis.Add(-30 * 24 * time.Hour),
			Anchors: storedAnchors(t, at, entry, "", volume),
		}
		if target != "" {
			event.Target = &target
		}
		if stopTight != "" {
			event.StopTight = &stopTight
		}
		if stopWide != "" {
			event.StopWide = &stopWide
		}
		boundary := "101"
		if direction == "down" {
			boundary = "98"
		}
		event.BreakoutLevel = &boundary
		if state == "broke_up" || state == "broke_down" || state == "retest" || state == "failed" {
			breakAt := basis.Add(-time.Duration(ageDays) * 24 * time.Hour)
			event.BreakoutAt = &breakAt
		}
		return event
	}
	events := []PatternEvent{
		ev("SQZUP", "Squeeze Up", "cup_handle", "up", "squeeze", 0, "100", "110", "95", "90", nil),
		ev("SQZDN", "Squeeze Down", "descending_triangle", "down", "squeeze", 1, "100", "90", "102", "105", nil),
		ev("RETOK", "Retest Ok", "ascending_triangle", "up", "retest", 0, "100", "130", "95", "90", nil),
		ev("RETLOW", "Retest Low", "ascending_triangle", "up", "retest", 0, "100", "115", "95", "92", nil),
		ev("RETDOWN", "Retest Down", "descending_triangle", "down", "retest", 0, "100", "70", "105", "110", nil),
		ev("VEROK", "Verified Ok", "rectangle", "up", "broke_up", 2, "105", "120", "98", "95", 1.2),
		ev("VEROLD", "Verified Old", "rectangle", "up", "broke_up", 9, "105", "120", "98", "95", 1.2),
		ev("VERSTAT", "Verified Stat", "head_shoulders", "up", "broke_up", 1, "105", "120", "98", "95", 1.2),
		ev("VERNEG", "Verified Neg", "double_bottom", "up", "broke_up", 1, "105", "120", "98", "95", 1.2),
		ev("VOLOK", "Volume Ok", "symmetric_triangle", "up", "broke_up", 1, "105", "120", "98", "95", 1.8),
		ev("VOLLOW", "Volume Low", "symmetric_triangle", "up", "broke_up", 1, "105", "120", "98", "95", 1.79),
		ev("DNBRK", "Down Break", "double_top", "down", "broke_down", 1, "98", "85", "102", "105", nil),
		ev("FAILOK", "Fail Ok", "double_top", "down", "failed", 3, "99", "80", "100", "105", nil),
		ev("FAILOLD", "Fail Old", "double_top", "down", "failed", 9, "99", "80", "100", "105", nil),
	}
	// breakout_level on down events is the lower boundary; every synthetic
	// boundary stays 100 except the down breakout above, which is 100 too.
	stats := []PatternStat{
		{Kind: "cup_handle", Direction: "up", SampleCount: 120,
			TargetBeforeWideStopRate: new("0.55"), ExpectancyRWide: new("0.4")},
		{Kind: "rectangle", Direction: "up", SampleCount: 100,
			TargetBeforeWideStopRate: new("0.6"), ExpectancyRWide: new("0.1")},
		{Kind: "head_shoulders", Direction: "up", SampleCount: 99,
			TargetBeforeWideStopRate: new("0.6"), ExpectancyRWide: new("0.5")},
		{Kind: "double_bottom", Direction: "up", SampleCount: 150,
			TargetBeforeWideStopRate: new("0.5"), ExpectancyRWide: new("-0.2")},
	}
	return &fakePatternStore{
		runs: []PatternRunInfo{
			run,
			{ID: 8, Market: "kr", TF: "1h", ComputedAt: runTime, InputBasisAt: &basis},
			{ID: 9, Market: "us", TF: "1d", ComputedAt: runTime, InputBasisAt: &basis},
			{ID: 10, Market: "upbit", TF: "1d", ComputedAt: runTime, InputBasisAt: &basis},
			{ID: 11, Market: "binance", TF: "1d", ComputedAt: runTime, InputBasisAt: &basis},
			{ID: 12, Market: "binance", TF: "4h", ComputedAt: runTime, InputBasisAt: &basis},
		},
		snapshots: map[string]PatternStoreSnapshot{
			"kr|1d": {Run: run, Events: events, Stats: stats},
		},
	}
}

func storedRowSymbols(t *testing.T, body string, symbols []string) []string {
	t.Helper()
	candidates := section(t, body, "패턴 후보")
	var got []string
	for _, row := range strings.Split(candidates, "</tr>") {
		for _, symbol := range symbols {
			if strings.Contains(row, `<th scope="row">`+symbol+"<") {
				got = append(got, symbol)
			}
		}
	}
	return got
}

func TestStoredPatternsTabsAndPresetFilters(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC) // 10:00 KST
	storedTestClock(t, now)
	store := storedTestStore(t)
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns", false, 200)
	for _, want := range []string{
		`aria-label="시장"`, "국내 주식", "미국 주식", "업비트", "바이낸스 현물",
		`aria-label="시간 단위"`, ">1d</a>", ">1h</a>",
		`aria-label="프리셋"`, "돌파 임박", "돌파 후 되돌림", "검증된 패턴 돌파",
		"거래량 동반 돌파", "실패 돌파 반전", "하락 패턴 (매도·숏 후보)",
		"실행 시각 2026-12-15 08:00:00 KST", "입력 기준 2026-12-15 09:00 KST",
	} {
		if !strings.Contains(html.UnescapeString(body), want) {
			t.Errorf("missing %q in stored patterns page", want)
		}
	}
	rejectText(t, body, "한 세션보다 오래되었습니다")
	// kr has no 4h run; binance does.
	request(t, h, "GET", "/patterns?market=kr&tf=4h", false, 404)
	binance4h := request(t, h, "GET", "/patterns?market=binance&tf=4h", false, 200)
	if !strings.Contains(binance4h, `aria-current="page">4h</a>`) {
		t.Error("binance 4h run did not show the 4h tab")
	}
	for _, tc := range []struct {
		preset string
		want   []string
	}{
		{"squeeze", []string{"SQZUP", "SQZDN"}},
		{"retest", []string{"RETOK"}},
		{"verified", []string{"VEROK"}},
		{"volume_breakout", []string{"VOLOK"}},
		{"failed", []string{"FAILOK"}},
		{"down", []string{"DNBRK", "SQZDN"}},
	} {
		t.Run(tc.preset, func(t *testing.T) {
			body := request(t, h, "GET", "/patterns?market=kr&tf=1d&preset="+tc.preset, false, 200)
			symbols := []string{"SQZUP", "SQZDN", "RETOK", "RETLOW", "RETDOWN", "VEROK", "VEROLD",
				"VERSTAT", "VERNEG", "VOLOK", "VOLLOW", "DNBRK", "FAILOK", "FAILOLD"}
			got := storedRowSymbols(t, body, symbols)
			if !slices.Equal(got, tc.want) {
				t.Errorf("preset %s rows = %v, want %v", tc.preset, got, tc.want)
			}
		})
	}
	for _, bad := range []string{
		"/patterns?market=bad", "/patterns?tf=bad", "/patterns?preset=bad", "/patterns?extra=1",
	} {
		request(t, h, "GET", bad, false, 404)
	}
}

func TestStoredPatternsRowFieldsAndStaleness(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	store := storedTestStore(t)
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?market=kr&tf=1d&preset=squeeze", false, 200)
	row := strings.Join(strings.Split(section(t, body, "패턴 후보"), "</tr>")[:2], "</tr>")
	for _, want := range []string{
		"SQZUP", "Squeeze Up", "컵앤핸들", "돌파 임박", "0봉",
		"101", "+1.00%", "110", "좁음 95 · 넓음 90",
		"55%", "0.4R", "120",
		`href="/symbol/chart?market=kr&symbol=SQZUP&tf=1d"`,
	} {
		if !strings.Contains(html.UnescapeString(row), want) {
			t.Errorf("missing %q in stored row: %s", want, row)
		}
	}
	// A run computed before the previous session is called out plainly.
	staleRun := store.snapshots["kr|1d"].Run
	staleRun.ComputedAt = time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC) // Friday 09:00 KST
	store.runs[0] = staleRun
	snapshot := store.snapshots["kr|1d"]
	snapshot.Run = staleRun
	store.snapshots["kr|1d"] = snapshot
	stale := request(t, h, "GET", "/patterns?market=kr&tf=1d&preset=squeeze", false, 200)
	requireText(t, stale, "저장된 실행이 한 세션보다 오래되었습니다")
}

func TestStoredPatternsNoRunAndErrors(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	empty := &fakePatternStore{}
	h, err := New(&fixture{}, WithPatternStore(empty))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?market=kr&tf=1d", false, 200)
	requireText(t, body, "저장된 패턴 실행이 없습니다.")
	empty.runsErr = errors.New("secret dsn detail")
	body = request(t, h, "GET", "/patterns", false, 200)
	requireText(t, body, "저장된 패턴 실행을 읽지 못했습니다.")
	rejectText(t, body, "secret dsn detail")
	store := storedTestStore(t)
	store.storeErr = errors.New("secret dsn detail")
	h, err = New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body = request(t, h, "GET", "/patterns?market=kr&tf=1d", false, 200)
	requireText(t, body, "저장된 패턴을 읽지 못했습니다.")
	rejectText(t, body, "secret dsn detail")
}

func TestStoredPatternAgeCountsTradingBars(t *testing.T) {
	parse := func(t *testing.T, text string) time.Time {
		t.Helper()
		at, err := time.Parse(time.RFC3339, text)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	for _, tc := range []struct {
		name, market, tf, signal, basis string
		want                            int
	}{
		{"kr daily weekend", "kr", "1d", "2026-12-11T00:00:00Z", "2026-12-15T00:00:00Z", 2},
		{"kr daily holiday", "kr", "1d", "2026-12-24T00:00:00Z", "2026-12-28T00:00:00Z", 1},
		{"us daily weekend", "us", "1d", "2026-12-11T00:00:00Z", "2026-12-15T00:00:00Z", 2},
		{"kr 1h overnight", "kr", "1h", "2026-12-11T06:30:00Z", "2026-12-14T03:00:00Z", 3},
		{"us 1h overnight", "us", "1h", "2026-12-11T21:00:00Z", "2026-12-14T17:00:00Z", 2},
		{"upbit 1d continuous", "upbit", "1d", "2026-12-11T00:00:00Z", "2026-12-15T00:00:00Z", 4},
		{"binance 4h continuous", "binance", "4h", "2026-12-11T00:00:00Z", "2026-12-11T10:00:00Z", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			event := PatternEvent{Market: tc.market, TF: tc.tf, Symbol: "TEST", State: "squeeze",
				Anchors: storedAnchors(t, tc.signal, "100", "", nil)}
			candidate := newPatternScreenerCandidate(tc.market, tc.tf, event, nil, parse(t, tc.basis))
			if !candidate.hasAge || candidate.age != tc.want {
				t.Fatalf("age = %d (hasAge=%v), want %d", candidate.age, candidate.hasAge, tc.want)
			}
		})
	}
}

func TestStoredPatternRiskRewardUsesStoredQuoteCurrency(t *testing.T) {
	basis := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct{ market, symbol, currency string }{
		{"upbit", "KRW-BTC", "KRW"},
		{"upbit", "USDT-BTC", "USDT"},
		{"binance", "ETHBTC", "BTC"},
		{"binance", "BTCFDUSD", "FDUSD"},
	} {
		t.Run(tc.market+" "+tc.symbol, func(t *testing.T) {
			target, stop, boundary := "120", "90", "101"
			event := PatternEvent{
				Market: tc.market, TF: "1d", Symbol: tc.symbol, Kind: "rectangle",
				Direction: "up", State: "broke_up",
				Anchors:       storedAnchors(t, basis.Format(time.RFC3339), "100", "", nil),
				BreakoutLevel: &boundary, Target: &target, StopWide: &stop,
			}
			candidate := newPatternScreenerCandidate(tc.market, "1d", event, nil, basis)
			if candidate.rr.Currency != tc.currency || candidate.rr.ratio == nil {
				t.Fatalf("rr currency=%q ratio=%v, want currency %q and ratio", candidate.rr.Currency, candidate.rr.ratio, tc.currency)
			}
			candidate.rr.size(rrListBudget{Account: "1000", Currency: tc.currency, Percent: "1"})
			if candidate.rr.Quantity == "" {
				t.Fatalf("quantity was not sized for %s", tc.currency)
			}
		})
	}
}

func TestStoredPatternsHideUnsupportedTimeframesAndGuardChartLinks(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	store := storedTestStore(t)
	runTime := time.Date(2026, 12, 14, 23, 0, 0, 0, time.UTC)
	store.runs = append(store.runs,
		PatternRunInfo{ID: 20, Market: "kr", TF: "4h", ComputedAt: runTime},
		PatternRunInfo{ID: 21, Market: "upbit", TF: "4h", ComputedAt: runTime},
	)
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		"/patterns?market=kr&tf=4h",
		"/patterns?market=us&tf=4h",
		"/patterns?market=upbit&tf=4h",
	} {
		request(t, h, "GET", path, false, 404)
	}
	body := request(t, h, "GET", "/patterns?market=kr&tf=1d", false, 200)
	rejectText(t, body, ">4h</a>", "tf=4h")
	binance4h := request(t, h, "GET", "/patterns?market=binance&tf=4h", false, 200)
	requireText(t, binance4h, `aria-current="page">4h</a>`)

	boundary := "101"
	event := PatternEvent{Market: "kr", TF: "1h", Symbol: "005930", State: "squeeze",
		BreakoutLevel: &boundary, Anchors: storedAnchors(t, now.Format(time.RFC3339), "100", "", nil)}
	candidate := newPatternScreenerCandidate("kr", "1h", event, nil, now)
	if got := newPatternScreenerRow("kr", "4h", candidate).URL; got != chartLink("kr", "005930", "1h") {
		t.Errorf("non-binance 4h chart link = %q, want 1h fallback", got)
	}
	if got := newPatternScreenerRow("binance", "4h", candidate).URL; got != chartLink("binance", "005930", "4h") {
		t.Errorf("binance 4h chart link = %q, want 4h", got)
	}
}

func TestStoredPatternsCheckBudgetBeforeStoreReads(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	store := storedTestStore(t)
	store.runsErr = errors.New("should not be read")
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"rr_account": {"1000"}, "rr_currency": {"KRW"}, "rr_percent": {"1"}}
	rec := postChart(h, "/patterns", form, false, "https://outside.example")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-origin POST = %d, want 404", rec.Code)
	}
	if store.runsCalls != 0 || store.storeCalls != 0 {
		t.Fatalf("cross-origin POST read store: runs=%d store=%d", store.runsCalls, store.storeCalls)
	}
	rec = postChart(h, "/patterns", form, false, sameOriginHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin POST = %d, want 200", rec.Code)
	}
	if rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Referrer-Policy") != "same-origin" {
		t.Fatalf("budget headers = Cache-Control %q / Referrer-Policy %q", rec.Header().Get("Cache-Control"), rec.Header().Get("Referrer-Policy"))
	}
	if store.runsCalls != 1 {
		t.Fatalf("same-origin POST read runs %d times, want 1", store.runsCalls)
	}
}

func TestStoredDiamondPullbacksUseKnownSampleAndMinimum(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	for _, tc := range []struct {
		name          string
		count, sample int64
		want          string
	}{
		{"missing", 0, 0, ""},
		{"below minimum", 7, 19, ""},
		{"minimum", 7, 20, "35% (7건 / 표본 20건)"},
		{"known zero", 0, 20, "0% (0건 / 표본 20건)"},
		{"invalid", 21, 20, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := storedTestStore(t)
			snapshot := store.snapshots["kr|1d"]
			snapshot.DiamondPullbacks = PatternDiamondPullbacks{Count: tc.count, Sample: tc.sample}
			store.snapshots["kr|1d"] = snapshot
			h, err := New(&fixture{}, WithPatternStore(store))
			if err != nil {
				t.Fatal(err)
			}
			body := request(t, h, "GET", "/patterns?market=kr&tf=1d&preset=verified", false, 200)
			const label = "다이아몬드 목표 전 경계 복귀"
			if tc.want == "" {
				if strings.Contains(body, label) {
					t.Fatalf("unexpected rate with sample %d and count %d", tc.sample, tc.count)
				}
			} else {
				requireText(t, body, label+" "+tc.want)
			}
		})
	}
}

func TestStoredDiamondVolumeLabelsReachCandidateRows(t *testing.T) {
	now := time.Date(2026, 12, 15, 1, 0, 0, 0, time.UTC)
	storedTestClock(t, now)
	store := storedTestStore(t)
	snapshot := store.snapshots["kr|1d"]
	snapshot.Events = []PatternEvent{
		{Symbol: "KNOWN", Kind: "diamond_bottom", Direction: "up", State: "squeeze",
			DiamondVolumeLabel: "expansion_heavy_contraction_dry_breakout_spike"},
		{Symbol: "MISSING", Kind: "diamond_top", Direction: "down", State: "squeeze"},
		{Symbol: "OTHER", Kind: "cup_handle", Direction: "up", State: "squeeze",
			DiamondVolumeLabel: "expansion_heavy_contraction_dry_breakout_spike"},
	}
	store.snapshots["kr|1d"] = snapshot
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns?market=kr&tf=1d&preset=squeeze", false, 200)
	rows := section(t, body, "패턴 후보")
	requireText(t, rows, "거래량 확산기 많음 · 수렴기 감소 · 돌파 급증", "거래량 미확인")
	if strings.Count(rows, "거래량 확산기 많음") != 1 || strings.Count(rows, "거래량 미확인") != 1 {
		t.Fatalf("volume label leaked to another pattern: %s", rows)
	}
}

func TestStoredPatternsExplainReadTimeout(t *testing.T) {
	store := storedTestStore(t)
	store.storeErr = &pgconn.PgError{Code: "57014", Message: "canceling statement due to statement timeout"}
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, "GET", "/patterns", false, 200)
	requireText(t, body, "저장된 패턴 조회 시간이 초과되었습니다.")
	rejectText(t, body, "canceling statement due to statement timeout")

	store.runsErr = context.DeadlineExceeded
	body = request(t, h, "GET", "/patterns", false, 200)
	requireText(t, body, "저장된 패턴 실행 목록 조회 시간이 초과되었습니다.")
}
