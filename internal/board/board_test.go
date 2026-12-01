package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const runID = "11111111-1111-4111-8111-111111111111"

type fixture struct {
	run       at.ScoringRun
	runs      []at.ScoringRunSummary
	err       error
	listCalls int
}

func (f *fixture) LatestRun(context.Context, string) ([]at.ScoringRunSummary, error) {
	if len(f.runs) == 0 {
		return []at.ScoringRunSummary{}, f.err
	}
	return f.runs[:1], f.err
}

func (f *fixture) Runs(context.Context, string) ([]at.ScoringRunSummary, error) {
	f.listCalls++
	return f.runs, f.err
}

func (f *fixture) Run(context.Context, string, string) (at.ScoringRun, error) {
	return f.run, f.err
}

func (f *fixture) Symbol(context.Context, string, string, string) (at.ScoringRun, error) {
	return f.run, f.err
}

func testRun(market string) at.ScoringRun {
	cutoff := time.Date(2026, 11, 30, 5, 10, 0, 0, time.UTC)
	basis := cutoff.Add(-time.Minute)
	return at.ScoringRun{
		ScoringRunSummary: at.ScoringRunSummary{
			ID: runID, Market: market, Session: "regular", CutoffAt: cutoff, StoredAt: cutoff,
			PriceBasisAt: &basis,
		},
		Boards: map[string][]at.ScoringRow{"buy": {}, "sell": {}},
	}
}

func request(t *testing.T, handler http.Handler, method, url string, fragment bool, status int) string {
	t.Helper()
	r := httptest.NewRequest(method, url, nil)
	if fragment {
		r.Header.Set("HX-Request", "true")
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != status {
		t.Fatalf("%s %s = %d, want %d. Body: %s", method, url, w.Code, status, w.Body.String())
	}
	return w.Body.String()
}

func requireText(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(body, text) {
			t.Errorf("response missing %q", text)
		}
	}
}

func rejectText(t *testing.T, body string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if strings.Contains(body, text) {
			t.Errorf("response contains %q", text)
		}
	}
}

func handlerFor(t *testing.T, source *fixture) http.Handler {
	t.Helper()
	h, err := New(source)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestBoardPageAndFragments(t *testing.T) {
	run := testRun("kr")
	for rank := 25; rank > 0; rank-- {
		run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{
			Name: fmt.Sprintf("가상기업 %02d", rank), Symbol: fmt.Sprintf("SYN%02d", rank), Rank: &rank,
			BuyStrength: "377/500", Readiness: "7e-1",
		})
	}
	run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{
		Symbol: "SYNX", Name: "<script>synthetic</script>", ExclusionReason: "market_risk",
	})
	f := &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}
	h := handlerFor(t, f)
	body := request(t, h, "GET", "/", false, 200)
	requireText(t, body, "저장된 최신 회차", "후보 컷오프", "국내 · 정규장", "가격 기준 2026-11-30 14:09 KST",
		"2026-11-30 14:10 KST", "회차 11111111", "저장 점수(회차 기준)", "실시간 시세는 표시하지 않습니다", " 전", "75.4점", "70%", "SYN20", "더 보기", "미국", "업비트", "바이낸스",
		`hx-target="#board-rows"`, `src="/assets/htmx.min.js"`)
	rejectText(t, body, "SYN21", "선물 숏 후보")
	if strings.Index(body, `aria-label="시장"`) > strings.Index(body, "run-picker") {
		t.Error("market switch should appear before run selection")
	}
	requireText(t, body, "점수 시각", "시장 흐름", "준비 중", "감축 · 현금 확보", "매도 검토")
	rejectText(t, body, `href="/?board=buy&amp;market=us&amp;run=`)
	if strings.Count(body, `class="candidate"`) != 20 {
		t.Error("initial page should render 20 candidates")
	}
	base := "/?market=kr&run=" + runID
	body = request(t, h, "GET", base+"&limit=40", true, 200)
	requireText(t, body, `id="board-rows"`, "SYN25", "순위 제외", "시장 위험", "&lt;script&gt;synthetic&lt;/script&gt;")
	rejectText(t, body, "<html", "더 보기", "<script>synthetic")
	if f.listCalls != 1 {
		t.Fatal("fragment fetched the run list")
	}
	for _, q := range []string{"syn25", "가상기업 25"} {
		body = request(t, h, "GET", base+"&q="+url.QueryEscape(q), true, 200)
		requireText(t, body, "SYN25")
		rejectText(t, body, "SYN24", "더 보기")
	}
	body = request(t, h, "GET", base+"&q=absent", true, 200)
	requireText(t, body, "검색 결과 없음")
	body = request(t, h, "GET", base+"&q=SYN&limit=20", true, 200)
	requireText(t, body, `name="q" value="SYN"`, `name="limit" value="40"`)
	body = request(t, h, "GET", base+"&limit=40", false, 200)
	requireText(t, body, "<html", "SYN25", " selected")
	rejectText(t, body, `id="run-notice"`, "/assets/run-notice.js", "새 회차")
}

func TestHeldAndCashSummaryStateText(t *testing.T) {
	run := testRun("kr")
	run.States = map[string]at.ScoringBoardState{
		"sell":         {State: "held", Reason: "holdings_snapshot_stale"},
		"cash_raising": {State: "empty", Reason: "no_cash_raising_candidates"},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr", false, 200)
	requireText(t, body, "보류", "오래된 보유 스냅숏", "회차 관찰 시각 2026-11-30 14:10 KST", "후보 없음")
	body = request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=kr&run="+runID, false, 200)
	requireText(t, body, `href="/?board=sell&amp;market=kr&amp;run=`+runID+`"`)
	rejectText(t, body, `href="/?board=buy&amp;market=us&amp;run=`)
}

func TestBinanceShowsFuturesBoardsAndSummary(t *testing.T) {
	run := testRun("binance")
	run.Boards["futures_close"] = []at.ScoringRow{}
	run.Boards["futures_short"] = []at.ScoringRow{}
	run.States = map[string]at.ScoringBoardState{
		"futures_close": {State: "empty", Reason: "no_futures_close_candidates"},
		"futures_short": {State: "ranked"},
	}
	body := request(t, handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}}), "GET", "/?market=binance", false, 200)
	requireText(t, body, "선물 포지션 청산", "선물 숏 후보", "후보 없음", "후보 있음")
}

func TestFilterLengthMatchesBrowserUTF16Units(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		valid bool
	}{
		{"256 Korean characters", strings.Repeat("한", 256), true},
		{"257 Korean characters", strings.Repeat("한", 257), false},
		{"128 emoji", strings.Repeat("😀", 128), true},
		{"129 emoji", strings.Repeat("😀", 129), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, valid := parseSelection(url.Values{"q": {tc.value}})
			if valid != tc.valid {
				t.Fatalf("filter validity = %v, want %v (UTF-16 length %d)", valid, tc.valid, filterLength(tc.value))
			}
		})
	}
}

func TestBoardStates(t *testing.T) {
	for _, tc := range []struct {
		name, board, state, reason, text string
	}{
		{"sell empty", "sell", "empty", "no_positions", "보유 없음"},
		{"close empty", "futures_close", "empty", "no_positions", "보유 없음"},
		{"close unavailable", "futures_close", "unavailable", "position_snapshot_unavailable", "포지션 스냅숏 미수신"},
		{"funding empty", "cash_raising", "empty", "no_ranked_buy_candidates", "no ranked buy candidates"},
		{"short unavailable", "futures_short", "unavailable", "snapshot_unavailable", "스냅숏을 불러올 수 없음"},
		{"hidden despite rows", "futures_close", "not_applicable", "", "매수 후보"},
		{"historical", "buy", "", "", "후보 데이터 없음"},
		{"all excluded", "buy", "empty", "no_ranked_candidates", "순위가 매겨진 후보 없음"},
		{"held", "sell", "held", "holdings_snapshot_stale", "오래된 보유 스냅숏"},
		{"unavailable reason", "sell", "unavailable", "holdings_snapshot_unavailable", "보유 스냅숏 미수신"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := testRun("binance")
			run.PriceBasisAt = nil
			run.PriceBasisReason = "not_recorded"
			if tc.state != "" {
				run.Boards[tc.board] = []at.ScoringRow{}
				run.States = map[string]at.ScoringBoardState{tc.board: {State: tc.state, Reason: tc.reason}}
			}
			if tc.name == "all excluded" || tc.state == "held" {
				run.Boards[tc.board] = []at.ScoringRow{{Symbol: "SYN-EXCLUDED", ExclusionReason: "market_risk"}}
			}
			if tc.state == "not_applicable" {
				run.Boards[tc.board] = []at.ScoringRow{{Symbol: "SYN-HIDDEN"}}
			}
			h := handlerFor(t, &fixture{run: run, runs: []at.ScoringRunSummary{run.ScoringRunSummary}})
			body := request(t, h, "GET", "/?market=binance&board="+tc.board, false, 200)
			requireText(t, body, tc.text, "가격 기준 미제공 (기록 없음)")
			if tc.state == "not_applicable" {
				rejectText(t, body, "선물 포지션 청산", "SYN-HIDDEN")
			}
			if tc.name == "all excluded" || tc.state == "held" {
				requireText(t, body, "순위 제외", "SYN-EXCLUDED")
			}
			if tc.state == "unavailable" {
				requireText(t, body, "데이터를 사용할 수 없습니다")
				rejectText(t, body, "보유 없음")
			}
		})
	}
}

func TestSymbolPage(t *testing.T) {
	run := testRun("us")
	run.Name = "<b>가상기업</b>"
	run.Symbol = "SYN.X"
	run.LevelPlanReason = "no_plan_proven_at_cutoff"
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: run.Symbol, BuyStrength: "0.754", ExclusionReason: "market_risk",
		Factors: map[string]at.ScoringFactor{
			"momentum": {Usage: "used", Percentile: "1/3", Observation: &at.ScoringObservation{
				Value: "0.1", Source: "<synthetic>", EventAt: run.CutoffAt, FirstObservedAt: run.StoredAt,
			}},
			"flow":     {Usage: "present_but_stale", Reason: "stale"},
			"news":     {Usage: "missing", Reason: "missing_data"},
			"rsi":      {UsageReason: "not_recorded"},
			"turnover": {Usage: "used", Percentile: "-1/4"},
		},
	}}
	f := &fixture{run: run}
	h := handlerFor(t, f)
	target := "/symbol?market=us&run=" + runID + "&symbol=SYN.X"
	body := request(t, h, "GET", target, false, 200)
	requireText(t, body, "&lt;b&gt;가상기업&lt;/b&gt;", "SYN.X", "75.4점", "미확인", "시장 위험", "사용됨", "오래된 값 있음",
		"오래된 데이터", "데이터 누락", "기록 없음", "백분위", "1/3", "입력 충족도 2/5", "긍정 기여 · 사용 요인",
		"부정 기여 · 사용 요인", "오래된 값 있음", "데이터 누락", "사용 상태 미확인", "오래된 데이터", "데이터 누락", "기록 없음", "저장 백분위", "1/3", "-1/4", "기여 방향 긍정", "기여 방향 부정", "&lt;synthetic&gt;", "최초 수신", "‹ 점수표", "레벨 계획", "기준 시점에 확인된 계획 없음", "차트 열기")
	positive := strings.Index(body, "긍정 기여 · 사용 요인")
	negative := strings.Index(body, "부정 기여 · 사용 요인")
	stale := strings.Index(body, "오래된 값 있음")
	missing := strings.Index(body, "데이터 누락")
	if !(positive >= 0 && positive < negative && negative < stale && stale < missing) {
		t.Fatalf("factor groups are not ordered used positive, used negative, stale, missing: %d %d %d %d", positive, negative, stale, missing)
	}
	rejectText(t, body, "<b>가상기업</b>", "<synthetic>", `id="run-notice"`, "/assets/run-notice.js")
	request(t, h, "GET", target+"&board=sell", false, 404)
	f.run.LevelPlan = &at.ScoringLevelPlan{State: "active", QuoteCurrency: "USD", BuyLimitPrice: stringPtr("100"), BuyMaxPrice: stringPtr("105"), SellTargetPrice: stringPtr("120"), StopPrice: stringPtr("95"), ValidUntil: stringPtr("2026-12-01T00:00:00Z")}
	body = request(t, h, "GET", target, false, 200)
	requireText(t, body, "매수 구간", "100 – 105", "목표가", "120", "손절가", "95", "만료", "2026-12-01T00:00:00Z")
	run.Boards["buy"][0].Factors = nil
	body = request(t, h, "GET", target, false, 200)
	requireText(t, body, "저장된 요인이 없습니다")
}

func stringPtr(value string) *string { return &value }

func TestScoreSignsAndFactorUsageLabels(t *testing.T) {
	if got := score(at.ScoringRow{BuyStrength: "3/4"}, "buy"); got != "+75.0점" {
		t.Fatalf("positive score = %q, want explicit plus", got)
	}
	if got := scoreTone(at.ScoringRow{BuyStrength: "-0.25"}, "buy"); got != "down" {
		t.Fatalf("negative score tone = %q, want down", got)
	}
	for key, want := range map[string]string{"used": "사용됨", "present_but_stale": "오래된 값 있음", "missing": "데이터 누락"} {
		if got := label(key); got != want {
			t.Errorf("label(%q) = %q, want %q", key, got, want)
		}
	}
}

func TestThemeStylesAreAvailable(t *testing.T) {
	body := request(t, handlerFor(t, &fixture{}), "GET", "/assets/app.css", false, 200)
	requireText(t, body, "color-scheme: dark", "@media (prefers-color-scheme: light)", "--up:", "--down:", "grid-template-columns: minmax(0, 1.6fr")
}

func TestEmptyAndUnavailablePages(t *testing.T) {
	h := handlerFor(t, &fixture{})
	body := request(t, h, "GET", "/?market=upbit", false, 200)
	requireText(t, body, "저장된 최신 회차 없음", "저장된 점수 회차가 없습니다")
	request(t, h, "GET", "/?market=invalid", false, 404)
	request(t, h, "GET", "/?run=../", false, 404)
	request(t, h, "GET", "/?limit=-20", false, 404)
	request(t, h, "GET", "/symbol", false, 404)
	request(t, h, "GET", "/assets/HTMX-LICENSE", false, 404)
	request(t, h, "POST", "/", false, 405)

	f := &fixture{err: &at.CallError{Code: at.ErrorCodeTimeout}}
	h = handlerFor(t, f)
	body = request(t, h, "GET", "/", false, 504)
	requireText(t, body, "응답 시간이 초과되었습니다")
	f.err = &at.CallError{Code: at.ErrorCodeUpstreamUnavailable}
	body = request(t, h, "GET", "/symbol?market=kr&run="+runID+"&symbol=SYN", false, 502)
	requireText(t, body, "종목 상세를 불러올 수 없습니다")

	for _, tc := range []struct {
		name   string
		err    error
		status int
		text   string
	}{
		{"not found", &at.CallError{Status: http.StatusNotFound}, http.StatusNotFound, "저장된 데이터를 찾을 수 없습니다"},
		{"unavailable", &at.CallError{Code: at.ErrorCodeUpstreamUnavailable}, http.StatusBadGateway, "점수 회차를 불러올 수 없습니다"},
		{"timeout", &at.CallError{Code: at.ErrorCodeTimeout}, http.StatusGatewayTimeout, "응답 시간이 초과되었습니다"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fixture{run: testRun("kr"), err: tc.err}
			h := handlerFor(t, f)
			body := request(t, h, "GET", "/?market=kr&run="+runID+"&q=SYN", true, tc.status)
			requireText(t, body, `id="board-rows"`, tc.text)
			rejectText(t, body, "<html", "<head>")
		})
	}
}
