package board

import (
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"testing"

	"github.com/mgh3326/factortrail/internal/chartseries"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
	"github.com/mgh3326/factortrail/internal/riskreward"
)

func TestRiskRewardChartRendersInputsAndLoginScopedPreference(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	key := regexp.MustCompile(`data-rr-key="([a-f0-9]{64})"`)
	page := func(email string) string {
		return request(t, withOperator(h, email), http.MethodGet, chartPath+"1h", true, http.StatusOK)
	}
	body := page("first@example.com")
	requireText(t, body, `aria-label="손익비"`, `name="rr_entry"`, `name="target2"`,
		`name="rr_percent"`, `value="1"`, "현재가로 진입가 채우기", "매수", "매도")
	first, second := key.FindString(body), key.FindString(page("second@example.com"))
	if first == "" || second == "" || first == second || first != key.FindString(page("FIRST@example.com")) {
		t.Fatalf("invalid preference scopes: %q, %q", first, second)
	}
	rejectText(t, body, "first@example.com")
	if key.MatchString(page("")) {
		t.Fatal("anonymous chart has a persisted login preference")
	}
}

func TestRiskRewardRendersPlanAndPositionPreview(t *testing.T) {
	plan := predictions.PlanRow{ID: 12, Author: "운영자", Side: "short", EntryRule: "touch", EntryLow: "100",
		EntryHigh: "101", Stop: "110", Targets: []string{"80", "70"}}
	incomplete := plan
	incomplete.ID = 13
	incomplete.Ladder = []predictions.LadderLevel{{Price: "102", Weight: "0.5"}, {Price: "", Weight: "0.5"}}
	mem := &memPositions{}
	h := positionsHandler(t, mem, seededMinutes(""), WithTradePlans(planStub{rows: []predictions.PlanRow{plan, incomplete}}, nil))
	body := request(t, h, http.MethodGet, chartPath+"1h", true, http.StatusOK)
	requireText(t, body, `data-rr-plan`, `data-side="short" data-entry="100" data-stop="110" data-target="80" data-target2="70"`,
		`<option value="12">#12 운영자`, `<option value="13" data-side="short" data-entry=""`, "손익비 미리보기", "2차 목표(미리보기용)")
	form := url.Values{
		"rr_position": {"1"}, "market": {"upbit"}, "side": {"short"}, "entry": {"limit"},
		"lp1": {"102"}, "lw1": {"25"}, "lp2": {"100"}, "lw2": {"75"}, "stop": {"110"}, "target": {"80"}, "target2": {"70"},
	}
	rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	if rec.Code != http.StatusOK || len(mem.rows) != 0 {
		t.Fatalf("preview wrote positions or failed: %d, %d rows", rec.Code, len(mem.rows))
	}
	requireText(t, rec.Body.String(), `data-entry="100" data-stop="110"`, "사다리 중 가장 불리한 가격", "<td>10</td><td>20</td><td>2</td>", `data-rr-target="70" data-rr-number="2"`)
	form.Set("stop", "101")
	rec = postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	requireText(t, rec.Body.String(), "손절가는 모든 지정가 진입 수준의 바깥에 있어야 합니다.")
	rejectText(t, rec.Body.String(), "data-rr-target")
}

func TestRiskRewardFragmentRendersBothTargetsOrClosedReason(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	form := url.Values{
		"market": {"kr"}, "side": {"long"}, "rr_entry": {"100"}, "stop": {"90"},
		"target": {"120"}, "target2": {"130"}, "rr_account": {"10000"}, "rr_percent": {"1"},
	}
	rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview: %d %s", rec.Code, rec.Body)
	}
	requireText(t, rec.Body.String(), `data-entry="100" data-stop="90"`,
		`data-rr-target="120" data-rr-number="1"`, `data-rr-target="130" data-rr-number="2"`,
		"<td>10</td><td>20</td><td>2</td><td>1.926829</td><td>33.333333%</td>",
		"<td>10</td><td>30</td><td>3</td><td>2.902439</td><td>25%</td>",
		"위험 예산 100 · 수량 9 · 비용 포함 손실액 92.25")
	form.Set("target2", "95")
	rec = postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
	requireText(t, rec.Body.String(), "목표가는 매수 진입가 위, 매도 진입가 아래에 있어야 합니다.")
	rejectText(t, rec.Body.String(), "data-rr-target", "손실액")
	rec = postChart(h, "/symbol/chart/risk-reward", form, false, "https://other.example.com")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("cross-origin preview: %d", rec.Code)
	}
}

func TestRiskRewardTakesConfirmedPracticePatternLevels(t *testing.T) {
	h, mem, _ := practiceHandler(t)
	cursor := strconv.FormatInt(practiceSlot(6), 10)
	action := "/symbol/chart/practice?market=upbit&symbol=KRW-BTC&tf=1h&cursor=" + cursor
	form := url.Values{"kind": {"cup_handle"}, "deadline": {"1"}, "rr_entry": {"110"}, "rr_stop": {"90"}, "rr_target": {"130"}}
	for name, slot := range map[string]int{"left": 1, "bottom": 4, "right": 5, "handle": 6} {
		form.Set("cup_"+name+"_t", strconv.FormatInt(practiceSlot(slot), 10))
	}
	rec := postChart(h, action, form, true, sameOriginHeader)
	if rec.Code != http.StatusOK || len(mem.rows) != 0 {
		t.Fatalf("pattern preview: %d %s", rec.Code, rec.Body)
	}
	left, _ := exactPrice("14")
	right, _ := exactPrice("16")
	bottom, _ := exactPrice("11.5")
	levels, ok := chartseries.CupHandleLevels(left, right, bottom)
	if !ok {
		t.Fatal("invalid test anchors")
	}
	requireText(t, rec.Body.String(), `data-rr-fill data-side="long" data-entry="`+exactDecimal(levels.Neckline)+
		`" data-stop="12" data-target="`+exactDecimal(levels.MinTarget)+`" data-target2="`+exactDecimal(levels.MaxTarget)+`"`)
}

func TestRiskRewardPositionPreviewValidatesSideThenStopThenRange(t *testing.T) {
	h := chartHandler(t, newChartUpstream(t))
	base := url.Values{
		"rr_position": {"1"}, "market": {"upbit"}, "side": {"long"},
		"rr_entry": {"100"}, "stop": {"90"}, "target": {"120"},
	}
	ladder := func() url.Values {
		form := base.Clone()
		form.Set("entry", "limit")
		form.Set("side", "long")
		form.Set("lp1", "100")
		form.Set("lw1", "50")
		form.Set("lp2", "102")
		form.Set("lw2", "50")
		return form
	}
	plan := func() url.Values {
		form := base.Clone()
		form.Set("entry", "plan")
		form.Set("side", "long")
		form.Set("rr_low", "100")
		form.Set("rr_high", "102")
		return form
	}
	for _, tc := range []struct {
		name string
		form func() url.Values
	}{
		{"ladder", ladder}, {"plan", plan},
	} {
		for _, stop := range []string{"0", "abc", "1e2"} {
			t.Run(tc.name+"/stop "+stop, func(t *testing.T) {
				form := tc.form()
				form.Set("stop", stop)
				rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
				requireText(t, rec.Body.String(), rrReasonText[riskreward.InvalidStop])
				rejectText(t, rec.Body.String(), "바깥에 있어야 합니다.")
			})
		}
		t.Run(tc.name+"/missing side", func(t *testing.T) {
			form := tc.form()
			form.Del("side")
			form.Set("stop", "99")
			rec := postChart(h, "/symbol/chart/risk-reward", form, false, sameOriginHeader)
			requireText(t, rec.Body.String(), rrReasonText[riskreward.InvalidSide])
			rejectText(t, rec.Body.String(), "바깥에 있어야 합니다.")
		})
	}
}
