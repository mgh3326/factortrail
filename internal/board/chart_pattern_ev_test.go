package board

import (
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
)

// plannedEVEvidence is a synthetic stored episode with a 96 tight and 90 wide
// stop, and a statistic of 150 samples at 50% and 40% target-before-stop rates.
func plannedEVEvidence() PatternChartEvidence {
	return PatternChartEvidence{
		StopTight: new("96"), StopWide: new("90"),
		Stat: &PatternStat{Kind: "cup_handle", Direction: "up", SampleCount: 150,
			TargetBeforeTightStopRate: new("0.5"), TargetBeforeWideStopRate: new("0.4"),
			CostBps: new("20")},
	}
}

func plannedRat(t *testing.T, text string) *big.Rat {
	t.Helper()
	value, ok := parsePatternRat(text)
	if !ok {
		t.Fatalf("bad rat %q", text)
	}
	return value
}

func TestPatternPlannedEVUsesNearestStopAndGates(t *testing.T) {
	entry := plannedRat(t, "100")
	for _, tc := range []struct {
		name     string
		evidence func() PatternChartEvidence
		stop     string
		ratio    string
		want     string
	}{
		// EV = p·RR − (1−p) − cost_r: tight p=0.5, RR 2, cost 20bp over risk 5 = 0.04.
		{"tight stop nearest", plannedEVEvidence, "95", "2", "0.46R"},
		// Wide p=0.4, RR 2, cost 20bp over risk 9 ≈ 0.022: 0.8 − 0.6 − 0.022 ≈ 0.178 → 0.18
		{"wide stop nearest", plannedEVEvidence, "91", "2", "0.18R"},
		// Equal distance to both widths takes the tight one: 1 − 0.5 − 0.2/7 ≈ 0.47.
		{"tie takes tight", plannedEVEvidence, "93", "2", "0.47R"},
		{"no edge is not a value", func() PatternChartEvidence {
			ev := plannedEVEvidence()
			ev.Stat.TargetBeforeTightStopRate = new("0.3")
			return ev
		}, "95", "1", "우위 없음"},
		{"thin sample replaces the value", func() PatternChartEvidence {
			ev := plannedEVEvidence()
			ev.Stat.SampleCount = 99
			return ev
		}, "95", "2", "표본 부족 (99)"},
		{"null cost", func() PatternChartEvidence {
			ev := plannedEVEvidence()
			ev.Stat.CostBps = nil
			return ev
		}, "95", "2", "—"},
		{"null rate of nearest width", func() PatternChartEvidence {
			ev := plannedEVEvidence()
			ev.Stat.TargetBeforeTightStopRate = nil
			return ev
		}, "95", "2", "—"},
		{"no stored stops", func() PatternChartEvidence {
			ev := plannedEVEvidence()
			ev.StopTight, ev.StopWide = nil, nil
			return ev
		}, "95", "2", "—"},
		{"no stored statistic", func() PatternChartEvidence { return PatternChartEvidence{} }, "95", "2", "—"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := patternPlannedEV(tc.evidence(), entry, plannedRat(t, tc.stop), plannedRat(t, tc.ratio))
			if got != tc.want {
				t.Fatalf("patternPlannedEV = %q, want %q", got, tc.want)
			}
		})
	}
	if got := patternPlannedEV(plannedEVEvidence(), nil, plannedRat(t, "95"), plannedRat(t, "2")); got != "—" {
		t.Fatalf("missing entry = %q, want —", got)
	}
	if got := patternPlannedEV(plannedEVEvidence(), entry, plannedRat(t, "100"), plannedRat(t, "2")); got != "—" {
		t.Fatalf("zero risk = %q, want —", got)
	}
}

func TestStoredPatternKeyMapsShownPatternToStoredStatistic(t *testing.T) {
	for _, tc := range []struct{ kind, side, stored, direction string }{
		{"double_top", "short", "double_top", "down"},
		{"cup_handle", "long", "cup_handle", "up"},
		{"flag", "long", "bull_flag", "up"},
		{"flag", "short", "bear_flag", "down"},
		{"pennant", "long", "bull_pennant", "up"},
		{"rectangle", "", "", ""},
		{"zigzag", "long", "", ""},
	} {
		stored, direction := storedPatternKey(tc.kind, tc.side)
		if stored != tc.stored || direction != tc.direction {
			t.Errorf("storedPatternKey(%s,%s) = %q,%q want %q,%q", tc.kind, tc.side, stored, direction, tc.stored, tc.direction)
		}
	}
}

func TestChartPatternStatFollowsShownPatternOnlyWithStore(t *testing.T) {
	r := httptest.NewRequest(http.MethodGet, "/symbol/chart?market=kr&symbol=005930&tf=1d", nil)
	newView := func() chartView {
		return chartView{Market: "kr", Symbol: "005930", TF: "1d", Data: &chartData{Patterns: []jPattern{
			{Kind: "double_top", rr: rrLevels{Side: "short", Entry: "100", Stop: "105", Target: "90"}},
		}}}
	}
	view := newView()
	server{patternStore: &fakePatternStore{}}.prepareRiskReward(r, &view)
	want := chartPatternStat{Symbol: "005930", TF: "1d", Kind: "double_top", Direction: "down"}
	if view.RiskReward == nil || view.RiskReward.Stat == nil || *view.RiskReward.Stat != want {
		t.Fatalf("stat = %+v, want %+v", view.RiskReward, want)
	}
	view = newView()
	server{}.prepareRiskReward(r, &view)
	if view.RiskReward == nil || view.RiskReward.Stat != nil {
		t.Fatalf("stat without a store = %+v, want none", view.RiskReward)
	}
}

func chartPreviewStore() *fakePatternStore {
	return &fakePatternStore{evidence: map[string]PatternChartEvidence{
		"kr|1d|005930|cup_handle|up": plannedEVEvidence(),
	}}
}

func plannedPreviewForm(kind string) url.Values {
	return url.Values{
		"market": {"kr"}, "side": {"long"}, "rr_entry": {"100"}, "stop": {"95"},
		"target": {"110"}, "rr_account": {"10000"}, "rr_percent": {"1"},
		"symbol": {"005930"}, "tf": {"1d"}, "stat_kind": {kind}, "stat_direction": {"up"},
	}
}

func TestChartRiskRewardPreviewShowsStoredExpectedValue(t *testing.T) {
	store := chartPreviewStore()
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	rec := postChart(h, "/symbol/chart/risk-reward", plannedPreviewForm("cup_handle"), false, sameOriginHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	requireText(t, rec.Body.String(), "기대값(과거 통계) 0.46R · 표본 n=150", `title="과거 패턴 통계이며 예측이 아닙니다"`,
		"<td>5</td><td>10</td><td>2</td>")
	if store.evidenceCalls != 1 {
		t.Fatalf("evidence reads = %d, want 1", store.evidenceCalls)
	}
}

func TestChartRiskRewardPreviewScoresMatchingShortSide(t *testing.T) {
	store := &fakePatternStore{evidence: map[string]PatternChartEvidence{
		"kr|1d|005930|double_top|down": plannedEVEvidence(),
	}}
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	// A short trade (stop above entry, target below) on a down statistic is scored.
	form := plannedPreviewForm("double_top")
	form.Set("side", "short")
	form.Set("stat_direction", "down")
	form.Set("stop", "105")
	form.Set("target", "90")
	rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	requireText(t, rec.Body.String(), "기대값(과거 통계)")
	if store.evidenceCalls != 1 {
		t.Fatalf("matching short side reads = %d, want 1", store.evidenceCalls)
	}
}

func TestChartRiskRewardPreviewSkipsStoredLookupWithoutValidStat(t *testing.T) {
	store := chartPreviewStore()
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	withoutStat := plannedPreviewForm("cup_handle")
	for _, key := range []string{"stat_kind", "stat_direction", "symbol"} {
		withoutStat.Del(key)
	}
	bad := plannedPreviewForm("zigzag")
	// The stored statistic is an up (long) statistic: a short side, whether
	// from the 방향 select or a short plan, must not be scored with it.
	// A valid short trade: the stop is above the entry and the target below it.
	shortSide := plannedPreviewForm("cup_handle")
	shortSide.Set("side", "short")
	shortSide.Set("stop", "105")
	shortSide.Set("target", "90")
	for name, form := range map[string]url.Values{
		"no stat fields": withoutStat, "unknown kind": bad, "short side on up statistic": shortSide,
	} {
		rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: %d", name, rec.Code)
		}
		rejectText(t, rec.Body.String(), "기대값(과거 통계)")
	}
	if store.evidenceCalls != 0 {
		t.Fatalf("invalid stat read the store %d times", store.evidenceCalls)
	}
}

func TestChartRiskRewardPreviewReportsStoreErrorWithoutDetail(t *testing.T) {
	store := chartPreviewStore()
	store.evidenceErr = errors.New("secret dsn detail")
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	rec := postChart(h, "/symbol/chart/risk-reward", plannedPreviewForm("cup_handle"), false, sameOriginHeader)
	requireText(t, rec.Body.String(), "저장된 기대값 통계를 읽지 못했습니다.", "<td>5</td><td>10</td><td>2</td>")
	rejectText(t, rec.Body.String(), "secret dsn detail", "기대값(과거 통계)")
}

func TestChartRiskRewardPreviewIgnoresSecondTargetAsPlannedFirst(t *testing.T) {
	store := chartPreviewStore()
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	// Only the second target is set: the first-target ratio is undefined, so
	// the stored expectancy must not be computed from the second target.
	form := plannedPreviewForm("cup_handle")
	form.Del("target")
	form.Set("target2", "110")
	rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d", rec.Code)
	}
	rejectText(t, rec.Body.String(), "기대값(과거 통계)")
	if store.evidenceCalls != 0 {
		t.Fatalf("blank first target read the store %d times", store.evidenceCalls)
	}
}

func TestChartRiskRewardPreviewGatesThinSample(t *testing.T) {
	store := chartPreviewStore()
	thin := plannedEVEvidence()
	thin.Stat.SampleCount = 99
	store.evidence["kr|1d|005930|cup_handle|up"] = thin
	h, err := New(&fixture{}, WithPatternStore(store))
	if err != nil {
		t.Fatal(err)
	}
	rec := postChart(h, "/symbol/chart/risk-reward", plannedPreviewForm("cup_handle"), false, sameOriginHeader)
	requireText(t, rec.Body.String(), "기대값(과거 통계) 표본 부족 (99) · 표본 n=99")
	rejectText(t, rec.Body.String(), "0.46R")
}
