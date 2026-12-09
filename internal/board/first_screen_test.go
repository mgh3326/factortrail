package board

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const prevRunID = "22222222-2222-4222-8222-222222222222"

// historySource holds several stored runs; a run without the symbol answers
// 404, as AT does.
type historySource struct{ *fixture }

func (s historySource) Symbol(_ context.Context, _ string, id, symbol string) (at.ScoringRun, error) {
	run, ok := s.byID[id]
	if ok && symbolRowIn(run, symbol, "", "") != nil {
		return run, nil
	}
	return at.ScoringRun{}, &at.CallError{Status: http.StatusNotFound}
}

func firstTestRun(id, symbol string, cutoff time.Time, rank int, strength, limit string) at.ScoringRun {
	run := testRun("kr")
	run.ID, run.CutoffAt, run.StoredAt = id, cutoff, cutoff
	side := "buy"
	run.Boards["buy"] = []at.ScoringRow{{
		Symbol: symbol, Name: "합성종목", Rank: &rank, BuyStrength: strength,
		DerivedLevelPlan: &at.DerivedLevelPlan{
			Symbol: symbol, ScoringRunID: id, PlanVersion: 2, State: "active", Side: &side,
			QuoteCurrency: "KRW", BuyLimitPrice: &limit,
		},
	}}
	return run
}

func firstTestSource(symbol string) historySource {
	previous := firstTestRun(prevRunID, symbol, time.Date(2026, 12, 8, 9, 30, 0, 0, kst), 5, "300/500", "70000")
	current := firstTestRun(runID, symbol, time.Date(2026, 12, 8, 10, 30, 0, 0, kst), 3, "377/500", "71000")
	return historySource{&fixture{
		run: current, runs: []at.ScoringRunSummary{current.ScoringRunSummary, previous.ScoringRunSummary},
		byID: map[string]at.ScoringRun{runID: current, prevRunID: previous},
	}}
}

// firstTestHandler wires fixed price, research and decision fixtures.
func firstTestHandler(t *testing.T, source Source, symbol string, decisions *orderHistoryFixture, opts ...Option) http.Handler {
	t.Helper()
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "latest-context") {
			fmt.Fprintf(w, `{"market":"kr","symbol":%q,"read_at":"2026-12-08T01:59:00Z",
				"news":{"status":"ok","source":"stored_news","items":[
					{"title":"지난 뉴스","source":"연합","published_at":"2026-12-07T01:00:00Z"},
					{"title":"새 수주 뉴스","source":"Naver","published_at":"2026-12-08T01:00:00Z"}]},
				"disclosures":{"status":"ok","source":"DART","items":[{"report_nm":"분기보고서","date":"2026-12-07"}]},
				"calendar_events":{"status":"confirmed_none"},"investor_flows":{"status":"confirmed_none"}}`, symbol)
			return
		}
		fmt.Fprintf(w, `{"key":{"market":"kr","symbol":%q,"venue":"KRX","session":"KRX_REGULAR"},"read_at":"2026-12-08T02:00:00Z",
			"quote":{"status":"ok","price":"72100","source":"KIS","market_time":"2026-12-08T01:59:00Z"},
			"minute_read":{"status":"confirmed_no_data","bars":[]}}`, symbol)
	}))
	t.Cleanup(upstream.Close)
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	bar := func(hour, minute int, price string) map[string]any {
		start := time.Date(2026, 12, 8, hour, minute, 0, 0, kst)
		return map[string]any{
			"time": start.Format(time.RFC3339), "first_received_at": start.Add(time.Minute).Format(time.RFC3339),
			"close_price": price, "currency": "KRW", "venue": "KRX", "session_segment": "KRX_REGULAR", "source": "kr_candles_1m",
		}
	}
	stored := storedBarsFunc(func(context.Context, *at.GetBarsParams) (at.Result, error) {
		return at.Result{"data": []any{bar(9, 29, "70000"), bar(10, 29, "71500")}}, nil
	})
	sessions := fixedMinuteSessions{{Venue: "KRX", Session: "KRX_REGULAR", Start: now.Add(-2 * time.Hour), End: now.Add(4 * time.Hour)}}
	all := append([]Option{WithPriceMinutes(client, sessions, stored)}, opts...)
	if decisions != nil {
		all = append(all, WithOrderHistory(decisions))
	}
	h, err := New(source, all...)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func someDecisions(symbol string) *orderHistoryFixture {
	row := func(ref, at, side string) map[string]any {
		return map[string]any{
			"decision_ref": ref, "decision_kind": "proposal", "decided_at": at, "symbol": symbol, "side": side,
			"strategy": "swing", "reference_price": "69000", "reference_kind": "limit", "stop_price": "66000",
		}
	}
	return &orderHistoryFixture{decisions: at.Result{"data": []any{
		row("decision-old", "2026-11-02T00:30:00Z", "sell"),
		row("decision-new", "2026-12-05T00:30:00Z", "buy"),
	}}}
}

// aboveTheFold is the page before the tab that holds the detail tables.
func aboveTheFold(t *testing.T, page string) (string, string) {
	t.Helper()
	_, main, ok := strings.Cut(page, "<main>")
	first, rest, found := strings.Cut(main, `<details class="symbol-more"`)
	if !ok || !found {
		t.Fatalf("page has no detail tab: %s", page)
	}
	return first, rest
}

var firstLineSource = regexp.MustCompile(`(?s)<div id="(first-[a-z-]+)" class="first-line" data-state="([a-z]+)"[^>]*>\s*<p><strong>[^<]+</strong> ([^<]*)</p>\s*<small>([^<]*)</small>`)

// lines maps each first-screen line to "state | text | source · time".
func lines(body string) map[string]string {
	out := map[string]string{}
	for _, m := range firstLineSource.FindAllStringSubmatch(body, -1) {
		out[m[1]] = html.UnescapeString(m[2] + " | " + m[3] + " | " + m[4])
	}
	return out
}

func requireLine(t *testing.T, got map[string]string, id string, parts ...string) {
	t.Helper()
	line, ok := got[id]
	if !ok {
		t.Errorf("line %s missing", id)
		return
	}
	for _, part := range parts {
		if !strings.Contains(line, part) {
			t.Errorf("line %s = %q, missing %q", id, line, part)
		}
	}
}

func requireThreeBlocks(t *testing.T, first string) {
	t.Helper()
	var names []string
	for _, m := range regexp.MustCompile(`data-first-block="([a-z]+)"`).FindAllStringSubmatch(first, -1) {
		names = append(names, m[1])
	}
	if strings.Join(names, ",") != "changed,now,judgement" || strings.Count(first, "<section") != 3 {
		t.Errorf("first screen blocks = %v in %d sections", names, strings.Count(first, "<section"))
	}
	rejectText(t, first, "<table", "<ul", "<ol", "run-headline", "hx-swap-oob")
	requireText(t, first, "새로 바뀐 근거", "가격 · 뉴스 · 공시", "이전 판단")
	got := lines(first)
	if len(got) != 10 || len(got) != strings.Count(first, `class="first-line"`) {
		t.Errorf("first screen has %d readable lines: %v", len(got), got)
	}
	for id, line := range got {
		parts := strings.Split(line, " | ")
		source, when, ok := strings.Cut(parts[len(parts)-1], " · ")
		if !ok || source == "" || when == "" || parts[1] == "" {
			t.Errorf("line %s lacks text, source or time: %q", id, line)
		}
	}
}

var hxPost = regexp.MustCompile(`hx-post="(/symbol/(prices|context)\?[^"]*)"`)

// loadFragments posts the reads the page starts on load and returns their body.
func loadFragments(t *testing.T, h http.Handler, page string) string {
	t.Helper()
	paths := map[string]string{}
	for _, m := range hxPost.FindAllStringSubmatch(page, -1) {
		if paths[m[2]] == "" && !strings.Contains(m[1], "refresh=true") {
			paths[m[2]] = html.UnescapeString(m[1])
		}
	}
	if len(paths) != 2 {
		t.Fatalf("page starts %d reads, want price and research: %v", len(paths), paths)
	}
	return contextRequest(t, h, paths["prices"]) + contextRequest(t, h, paths["context"])
}

func TestSymbolFirstScreenShowsThreeBlocksWithSourceAndTime(t *testing.T) {
	const symbol = "005930"
	for name, path := range map[string]string{
		"run page":    "/symbol?board=buy&market=kr&run=" + runID + "&symbol=" + symbol,
		"latest page": "/symbol?board=buy&market=kr&symbol=" + symbol,
	} {
		t.Run(name, func(t *testing.T) {
			decisions := someDecisions(symbol)
			h := firstTestHandler(t, firstTestSource(symbol), symbol, decisions)
			page := request(t, h, http.MethodGet, path, false, http.StatusOK)
			first, _ := aboveTheFold(t, page)
			requireThreeBlocks(t, first)

			got := lines(first)
			requireText(t, first, "비교 기준 · 회차 22222222 · 컷오프 2026-12-08 09:30 KST")
			requireLine(t, got, "first-score-change", "changed", "+60.0점 → +75.4점", "순위 5 → 3", "AT 점수 회차 11111111 · 컷오프 2026-12-08 10:30 KST")
			requireLine(t, got, "first-plan-change", "changed", "주문가 지정가 70,000", "→ 지정가 71,000")
			requireLine(t, got, "first-price", "missing", "시세를 열어 조회")
			requireLine(t, got, "first-decision", "missing", "회고 상세에서 판단 기록")
			if decisions.decisionCalls != 0 {
				t.Fatalf("first screen read decisions %d times", decisions.decisionCalls)
			}
			detail, _ := aboveTheFold(t, request(t, h, http.MethodGet, path+"&detail=retro", false, http.StatusOK))
			requireLine(t, lines(detail), "first-decision", "value", "주문 제안 · 매수 · 전략 swing · 지정가 69,000 · 손절 66,000", "AT 판단 기록 · 2026-12-05 09:30 KST")
			requireLine(t, got, "first-plan", "value", "지정가 71,000", "AT 점수 회차 11111111", "컷오프 2026-12-08 10:30 KST")

			rejectText(t, page, `hx-trigger="load"`)
			fragments := loadFragments(t, h, request(t, h, http.MethodGet, path+"&detail=retro", false, http.StatusOK))
			requireText(t, fragments, `id="first-price" class="first-line" data-state="value" hx-swap-oob="true"`, `id="symbol-prices"`, `id="research-context"`)
			got = lines(fragments)
			// hk 8569 basis: trading day, session and source beside the price.
			requireLine(t, got, "first-price", "value", "72,100 · 거래일 2026-12-08 · 장중(KRX 정규장) · KRX", "출처 KIS · 시장 2026-12-08 10:59:00 KST")
			requireLine(t, got, "first-price-move", "changed", "+3.00%", "70,000", "72,100", "출처 kr_candles_1m → 출처 KIS", "2026-12-08 09:29:00 KST")
			requireLine(t, got, "first-news", "value", "새 수주 뉴스", "Naver · 2026-12-08 10:00:00 KST")
			requireLine(t, got, "first-news-change", "changed", "새 뉴스 1건 · 최신: 새 수주 뉴스", "Naver · 2026-12-08 10:00:00 KST")
			requireLine(t, got, "first-disclosure", "value", "분기보고서", "DART · 2026-12-07 (시각 미확인)")
			requireLine(t, got, "first-disclosure-change", "same", "기준 이후 새 공시 없음", "DART")

			// The cached research is on the first screen of the next open.
			first, _ = aboveTheFold(t, request(t, h, http.MethodGet, path, false, http.StatusOK))
			requireThreeBlocks(t, first)
			requireLine(t, lines(first), "first-news", "새 수주 뉴스", "Naver")
		})
	}
}

func TestSymbolDetailKeepsExistingTablesBehindTheTab(t *testing.T) {
	const symbol = "005930"
	h := firstTestHandler(t, firstTestSource(symbol), symbol, nil)
	page := request(t, h, http.MethodGet, "/symbol?market=kr&run="+runID+"&symbol="+symbol, false, http.StatusOK)
	_, more := aboveTheFold(t, page)
	requireText(t, more, "<summary>상세 자료", `class="run-headline"`, "저장 점수(회차 기준)", `id="symbol-prices"`, `id="research-context"`,
		`<table class="data-use">`, "<h2>레벨 계획</h2>", "기준 시점 계획", "<h2>왜 이 점수인가</h2>", "</details>")
}

func TestSymbolWithoutPriorDecisionShowsReason(t *testing.T) {
	const symbol = "005930"
	empty := &orderHistoryFixture{decisions: at.Result{"data": []any{}}}
	noRuns := historySource{&fixture{runs: []at.ScoringRunSummary{testRun("kr").ScoringRunSummary}, byID: map[string]at.ScoringRun{}}}
	h := firstTestHandler(t, noRuns, symbol, empty)
	first, _ := aboveTheFold(t, request(t, h, http.MethodGet, "/symbol?market=kr&detail=retro&symbol="+symbol, false, http.StatusOK))
	requireThreeBlocks(t, first)
	got := lines(first)
	requireLine(t, got, "first-decision", "missing", "최근 365일 저장된 판단 없음")
	requireLine(t, got, "first-plan", "missing", "이 종목의 저장 계획 없음")
	requireLine(t, got, "first-score-change", "missing", "이 종목의 저장 점수 없음")
	requireLine(t, got, "first-news-change", "missing", noBaseline)
	requireText(t, first, "회고 보기 없음 · 최근 12개 회차에 이 종목의 저장 회차 없음")
	rejectText(t, first, "price_mode=retro", "0점")
	if empty.decisionFrom != "2025-12-08" || empty.decisionTo != "2026-12-08" || empty.decisionSymbols[0] != symbol {
		t.Errorf("decision read = %s..%s %v", empty.decisionFrom, empty.decisionTo, empty.decisionSymbols)
	}

	for name, tc := range map[string]struct {
		history *orderHistoryFixture
		reason  string
	}{
		"read failed": {&orderHistoryFixture{err: errors.New("down"), decisionPages: map[string]at.Result{}}, "AT 판단 기록 조회 실패"},
		"not wired":   {nil, "AT 판단 기록 연결 없음"},
	} {
		t.Run(name, func(t *testing.T) {
			history := tc.history
			var decisions Option = func(*server) {}
			if history != nil {
				decisions = WithOrderHistory(failingDecisions{history})
			}
			h := firstTestHandler(t, noRuns, symbol, nil, decisions)
			first, _ := aboveTheFold(t, request(t, h, http.MethodGet, "/symbol?market=kr&detail=retro&symbol="+symbol, false, http.StatusOK))
			requireLine(t, lines(first), "first-decision", "missing", tc.reason)
		})
	}
}

type failingDecisions struct{ *orderHistoryFixture }

func (failingDecisions) RetroDecisions(context.Context, *at.RetroDecisionsParams) (at.Result, error) {
	return nil, errors.New("down")
}

func TestMoverRowLinksToDetailAndDetailToRetrospective(t *testing.T) {
	const symbol = "267260"
	data, _ := moversFixture()
	source := firstTestSource(symbol)
	h := firstTestHandler(t, source, symbol, someDecisions(symbol), WithMovers(moverFake{data: data}))
	movers := request(t, h, http.MethodGet, "/movers?market=kr", false, http.StatusOK)
	link := regexp.MustCompile(`href="(/symbol\?[^"]*symbol=` + symbol + `)"`).FindStringSubmatch(movers)
	if link == nil {
		t.Fatal("mover row does not link to the symbol detail")
	}
	first, _ := aboveTheFold(t, request(t, h, http.MethodGet, html.UnescapeString(link[1]), false, http.StatusOK))
	requireThreeBlocks(t, first)
	retro := regexp.MustCompile(`<a href="([^"]*price_mode=retro[^"]*)">회고 보기`).FindStringSubmatch(first)
	if retro == nil {
		t.Fatalf("detail has no retrospective link: %s", first)
	}
	target, _, _ := strings.Cut(html.UnescapeString(retro[1]), "#")
	requireText(t, target, "run="+runID, "symbol="+symbol)

	page := request(t, h, http.MethodGet, target, false, http.StatusOK)
	requireText(t, page, `<details class="symbol-more" open>`, "회차 컷오프 기준 분봉", "회고 보기 중")
	first, _ = aboveTheFold(t, page)
	got := lines(first)
	requireLine(t, got, "first-price", "value", "71,500", "장중(KRX 정규장)", "회차 컷오프 시점", "출처 kr_candles_1m")
	requireLine(t, got, "first-price-move", "changed", "+2.14%", "70,000", "71,500")
}

// A reduce plan on the sell board is not the buy row's plan: the buy row's
// stored plan line says there is none and never shows 보유분 감축 (hk 8589).
func TestFirstScreenNeverBorrowsThePlanOfAnotherBoard(t *testing.T) {
	const symbol = "005930"
	source := firstTestSource(symbol)
	current := source.byID[runID]
	current.Boards["buy"][0].DerivedLevelPlan = nil
	side := "reduce"
	current.Boards["sell"] = []at.ScoringRow{{Symbol: symbol, DerivedLevelPlan: &at.DerivedLevelPlan{
		Symbol: symbol, ScoringRunID: runID, State: "active", Side: &side,
	}}}
	h := firstTestHandler(t, source, symbol, nil)
	first, _ := aboveTheFold(t, request(t, h, http.MethodGet, "/symbol?board=buy&market=kr&symbol="+symbol, false, http.StatusOK))
	got := lines(first)
	requireLine(t, got, "first-plan", "missing", "계획 없음")
	if strings.Contains(got["first-plan"], "보유분 감축") {
		t.Fatalf("first-plan borrowed the sell plan: %q", got["first-plan"])
	}
	requireLine(t, got, "first-plan-change", "changed", "이전 계획 없어짐")
}

func TestFirstScreenDoesNotCallAnOlderPriceAMove(t *testing.T) {
	since := time.Date(2026, 12, 8, 18, 0, 0, 0, kst)
	view := &priceMinutes{Market: "kr", Results: []latestPriceResult{{Result: &at.LatestMinutesResult{Quote: &at.LatestPricePoint{
		Session: "KRX_REGULAR", Source: "KIS", MarketTime: since.Add(-3 * time.Hour), Price: []byte(`"72100"`),
	}}}}}
	_, move := server{}.priceLines(context.Background(), "kr", "005930", view, time.Time{}, since)
	if move.State != lineSame || move.Text != "기준 2026-12-08 18:00 KST 이후 새 가격 없음" || strings.Contains(move.Text, "%") {
		t.Errorf("move = %+v", move)
	}
}
