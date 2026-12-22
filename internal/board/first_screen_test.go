package board

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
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

// defaultLatestContextBody is the latest-context response firstTestHandler serves.
func defaultLatestContextBody(symbol string) string {
	return fmt.Sprintf(`{"market":"kr","symbol":%q,"read_at":"2026-12-08T01:59:00Z",
		"news":{"status":"ok","source":"stored_news","items":[
			{"title":"지난 뉴스","source":"연합","published_at":"2026-12-07T01:00:00Z"},
			{"title":"새 수주 뉴스","source":"Naver","published_at":"2026-12-08T01:00:00Z"}]},
		"disclosures":{"status":"ok","source":"DART","items":[{"report_nm":"분기보고서","date":"2026-12-07"}]},
		"calendar_events":{"status":"confirmed_none"},"investor_flows":{"status":"confirmed_none"}}`, symbol)
}

// firstTestHandler wires fixed price, research and decision fixtures.
func firstTestHandler(t *testing.T, source Source, symbol string, decisions *orderHistoryFixture, opts ...Option) http.Handler {
	t.Helper()
	return firstTestHandlerWithContext(t, source, symbol, decisions, defaultLatestContextBody, opts...)
}

// firstTestHandlerWithContext is firstTestHandler with a caller-supplied
// latest-context response body.
func firstTestHandlerWithContext(t *testing.T, source Source, symbol string, decisions *orderHistoryFixture, contextBody func(string) string, opts ...Option) http.Handler {
	t.Helper()
	now := time.Date(2026, 12, 8, 11, 0, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = time.Now })
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "latest-context") {
			fmt.Fprint(w, contextBody(symbol))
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
	requireText(t, first, "회고 보기 없음 · 최근 1개 회차에 이 종목의 저장 회차 없음")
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

// symbolHistorySource builds total stored runs newest first, missing of them
// without symbol and the rest holding it.
func symbolHistorySource(symbol string, total, missing int) historySource {
	base := time.Date(2026, 12, 8, 10, 30, 0, 0, kst)
	runs := make([]at.ScoringRunSummary, 0, total)
	byID := map[string]at.ScoringRun{}
	for i := range total {
		id := fmt.Sprintf("%08x-1111-4111-8111-111111111111", 0xcccc0000+i)
		cutoff := base.Add(-time.Duration(i) * 30 * time.Minute)
		rowSymbol := symbol
		if i < missing {
			rowSymbol = "NOPE"
		}
		run := firstTestRun(id, rowSymbol, cutoff, 3, "377/500", "71000")
		runs = append(runs, run.ScoringRunSummary)
		byID[id] = run
	}
	return historySource{&fixture{runs: runs, byID: byID}}
}

// TestFirstScreenSearchedRunsInNoneFoundText: every "none found" reason names
// the runs that were actually read, not the bound, and says when there were
// none to read (hk 8894).
func TestFirstScreenSearchedRunsInNoneFoundText(t *testing.T) {
	const symbol = "005930"
	for _, tc := range []struct {
		name    string
		total   int
		missing int
		phrase  string
	}{
		{"early stop after 8 of 12", 12, 8, "최근 8개 회차에 "},
		{"three runs", 3, 3, "최근 3개 회차에 "},
		{"no runs", 0, 0, "조회할 저장 회차가 없어 "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := firstTestHandler(t, symbolHistorySource(symbol, tc.total, tc.missing), symbol, nil)
			page := request(t, h, http.MethodGet, "/symbol?market=kr&detail=retro&symbol="+symbol, false, http.StatusOK)
			first, _ := aboveTheFold(t, page)
			rejectText(t, first, "최근 12개")
			requireText(t, first,
				"비교 기준 없음 · "+tc.phrase+"이 종목의 저장 회차 없음",
				"회고 보기 없음 · "+tc.phrase+"이 종목의 저장 회차 없음",
			)
			got := lines(first)
			requireLine(t, got, "first-score-change", "missing", tc.phrase+"이 종목의 저장 점수 없음")
			requireLine(t, got, "first-plan-change", "missing", tc.phrase+"이 종목의 저장 계획 없음")
			requireLine(t, got, "first-plan", "missing", tc.phrase+"이 종목의 저장 계획 없음")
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

// failingHistorySource answers 404 for a run not holding the symbol, like
// historySource, and the listed status for a run in fail.
type failingHistorySource struct {
	historySource
	fail map[string]int
}

func (s failingHistorySource) Symbol(ctx context.Context, market, id, symbol string) (at.ScoringRun, error) {
	if status, ok := s.fail[id]; ok {
		return at.ScoringRun{}, &at.CallError{Status: status}
	}
	return s.historySource.Symbol(ctx, market, id, symbol)
}

func historySourceWith(symbol string, current at.ScoringRun, fail map[string]int, runs ...at.ScoringRun) failingHistorySource {
	byID := map[string]at.ScoringRun{}
	summaries := make([]at.ScoringRunSummary, 0, len(runs))
	for _, run := range runs {
		summaries = append(summaries, run.ScoringRunSummary)
		byID[run.ID] = run
	}
	return failingHistorySource{historySource: historySource{&fixture{run: current, runs: summaries, byID: byID}}, fail: fail}
}

func TestFirstScreenNotesFailedRunReadsAheadOfChosenRuns(t *testing.T) {
	const symbol = "005930"
	newerID := "33333333-3333-4333-8333-333333333333"
	middleID := "44444444-4444-4444-8444-444444444444"
	newerNote := "더 새로운 회차 1개 조회 실패, 최신인지 미확인"
	betweenNote := "비교 회차보다 새로운 회차 1개 조회 실패"
	prev := firstTestRun(prevRunID, symbol, time.Date(2026, 12, 8, 9, 30, 0, 0, kst), 5, "300/500", "70000")
	current := firstTestRun(runID, symbol, time.Date(2026, 12, 8, 10, 30, 0, 0, kst), 3, "377/500", "71000")
	newer := firstTestRun(newerID, symbol, time.Date(2026, 12, 8, 11, 30, 0, 0, kst), 1, "400/500", "72000")
	middle := firstTestRun(middleID, symbol, time.Date(2026, 12, 8, 10, 0, 0, 0, kst), 2, "390/500", "71500")
	path := "/symbol?board=buy&market=kr&symbol=" + symbol

	checkNotes := func(t *testing.T, source Source, wantNewer, wantBetween int) {
		t.Helper()
		h := firstTestHandler(t, source, symbol, someDecisions(symbol))
		first, _ := aboveTheFold(t, request(t, h, http.MethodGet, path, false, http.StatusOK))
		got := lines(first)
		if gotCount := strings.Count(first, newerNote); gotCount != wantNewer {
			t.Errorf("newer note appears %d times, want %d: %s", gotCount, wantNewer, first)
		}
		if gotCount := strings.Count(first, betweenNote); gotCount != wantBetween {
			t.Errorf("between note appears %d times, want %d: %s", gotCount, wantBetween, first)
		}
		for _, id := range []string{"first-score-change", "first-plan-change"} {
			if wantNewer > 0 {
				requireLine(t, got, id, newerNote)
			}
			if wantBetween > 0 {
				requireLine(t, got, id, betweenNote)
			}
		}
		stored := got["first-plan"]
		if wantNewer > 0 {
			if !strings.Contains(stored, newerNote) {
				t.Errorf("first-plan = %q, missing newer note", stored)
			}
		} else if strings.Contains(stored, newerNote) {
			t.Errorf("first-plan = %q, unexpected newer note", stored)
		}
		if strings.Contains(stored, betweenNote) {
			t.Errorf("first-plan = %q, unexpected between note", stored)
		}
		if wantNewer == 0 && wantBetween == 0 {
			rejectText(t, first, newerNote, betweenNote)
		}
	}

	t.Run("newest run 500 gives the newer note on four texts", func(t *testing.T) {
		source := historySourceWith(symbol, current, map[string]int{newerID: http.StatusInternalServerError}, newer, current, prev)
		checkNotes(t, source, 4, 0)
	})
	t.Run("newest run 404 gives no note", func(t *testing.T) {
		source := historySourceWith(symbol, current, map[string]int{newerID: http.StatusNotFound}, newer, current, prev)
		checkNotes(t, source, 0, 0)
	})
	t.Run("failed run between current and previous gives the between note on three texts", func(t *testing.T) {
		source := historySourceWith(symbol, current, map[string]int{middleID: http.StatusInternalServerError}, current, middle, prev)
		checkNotes(t, source, 0, 3)
	})
	t.Run("no failed run gives no note", func(t *testing.T) {
		source := firstTestSource(symbol)
		checkNotes(t, source, 0, 0)
	})
}

// latestContextJSON builds the latest-context response with the given news and
// disclosure item JSON fragments.
func latestContextJSON(symbol, newsItems, disclosureItems string) string {
	return fmt.Sprintf(`{"market":"kr","symbol":%q,"read_at":"2026-12-08T02:00:00Z",
		"news":{"status":"ok","source":"stored_news","items":[%s]},
		"disclosures":{"status":"ok","source":"DART","items":[%s]},
		"calendar_events":{"status":"confirmed_none"},"investor_flows":{"status":"confirmed_none"}}`, symbol, newsItems, disclosureItems)
}

// forEachRetroPath runs check once on the full page and once on the deferred
// first-screen fragment for the same pinned run query.
func forEachRetroPath(t *testing.T, build func(*testing.T, ...Option) http.Handler, symbol, query string, prime bool, check func(*testing.T, map[string]string, string, string)) {
	t.Helper()
	for _, tc := range []struct {
		name     string
		deferred bool
	}{{"full page", false}, {"deferred fragments", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var opts []Option
			if tc.deferred {
				opts = append(opts, WithDeferredScoring())
			}
			h := build(t, opts...)
			if prime {
				contextRequest(t, h, "/symbol/context?market=kr&symbol="+symbol)
			}
			var raw, first string
			if tc.deferred {
				raw = request(t, h, http.MethodGet, "/symbol/first-screen?"+query, false, http.StatusOK)
				first = raw
			} else {
				raw = request(t, h, http.MethodGet, "/symbol?"+query, false, http.StatusOK)
				first, _ = aboveTheFold(t, raw)
			}
			check(t, lines(first), first, raw)
		})
	}
}

const (
	retroNewsBefore   = `{"title":"컷오프 전 뉴스","source":"Naver","published_at":"2026-12-08T00:45:00Z","first_received_at":"2026-12-08T01:00:00Z"}`
	retroNewsAfter    = `{"title":"컷오프 후 뉴스","source":"Naver","published_at":"2026-12-08T01:45:00Z","first_received_at":"2026-12-08T02:00:00Z"}`
	retroNewsOwnAfter = `{"title":"수신 전 시각 후 뉴스","source":"Naver","published_at":"2026-12-08T01:40:00Z","first_received_at":"2026-12-08T01:20:00Z"}`
	retroDiscBefore   = `{"report_nm":"컷오프 당일 공시","date":"2026-12-08","first_received_at":"2026-12-08T01:00:00Z"}`
	retroDiscAfter    = `{"report_nm":"컷오프 후 공시","date":"2026-12-09","first_received_at":"2026-12-08T02:00:00Z"}`
	retroDiscOwnAfter = `{"report_nm":"수신 전 시각 후 공시","date":"2026-12-09","first_received_at":"2026-12-08T01:20:00Z"}`
)

func TestRetroFirstScreenFiltersNewsAndDisclosuresByCutoff(t *testing.T) {
	const symbol = "005930"
	query := "board=buy&market=kr&run=" + runID + "&symbol=" + symbol + "&detail=retro&price_mode=retro"
	build := func(t *testing.T, news, disclosures string) func(*testing.T, ...Option) http.Handler {
		body := func(s string) string { return latestContextJSON(s, news, disclosures) }
		return func(t *testing.T, opts ...Option) http.Handler {
			return firstTestHandlerWithContext(t, firstTestSource(symbol), symbol, someDecisions(symbol), body, opts...)
		}
	}

	t.Run("keeps only items received by the cutoff and marks the rest", func(t *testing.T) {
		forEachRetroPath(t, build(t, retroNewsBefore+","+retroNewsAfter, retroDiscBefore+","+retroDiscAfter), symbol, query, true,
			func(t *testing.T, got map[string]string, first, raw string) {
				requireLine(t, got, "first-news", "value", "컷오프 전 뉴스", "1건 제외")
				requireLine(t, got, "first-news-change", "changed", "새 뉴스 1건", "컷오프 전 뉴스", "1건 제외")
				requireLine(t, got, "first-disclosure", "value", "컷오프 당일 공시", "1건 제외")
				requireLine(t, got, "first-disclosure-change", "value", "기준일 당일 공시 1건", "컷오프 당일 공시", "1건 제외")
				// The research section's own list still shows every item with
				// its restored mark.
				requireText(t, raw, "컷오프 후 뉴스", "컷오프 후 공시", "사후 복원")
				for _, id := range []string{"first-news", "first-news-change"} {
					if strings.Contains(got[id], "컷오프 후 뉴스") {
						t.Errorf("%s = %q, kept the after-cutoff item", id, got[id])
					}
				}
				for _, id := range []string{"first-disclosure", "first-disclosure-change"} {
					if strings.Contains(got[id], "컷오프 후 공시") {
						t.Errorf("%s = %q, kept the after-cutoff item", id, got[id])
					}
				}
			})
	})

	t.Run("only after-cutoff items leave no pre-cutoff item", func(t *testing.T) {
		forEachRetroPath(t, build(t, retroNewsAfter, retroDiscAfter), symbol, query, true,
			func(t *testing.T, got map[string]string, _, _ string) {
				for _, id := range []string{"first-news", "first-news-change", "first-disclosure", "first-disclosure-change"} {
					requireLine(t, got, id, "missing", "컷오프 전 자료 없음", "컷오프 전 수신을 확인할 수 없는 자료 1건 제외")
				}
			})
	})

	t.Run("item received before the cutoff whose own time is after it is left out", func(t *testing.T) {
		forEachRetroPath(t, build(t, retroNewsOwnAfter, retroDiscOwnAfter), symbol, query, true,
			func(t *testing.T, got map[string]string, _, _ string) {
				for _, id := range []string{"first-news", "first-news-change", "first-disclosure", "first-disclosure-change"} {
					requireLine(t, got, id, "missing", "컷오프 전 자료 없음", "컷오프 전 수신을 확인할 수 없는 자료 1건 제외")
				}
			})
	})
}

func historySourceWithCutoff(symbol string, cutoff, previous time.Time) historySource {
	current := firstTestRun(runID, symbol, cutoff, 3, "377/500", "71000")
	prev := firstTestRun(prevRunID, symbol, previous, 5, "300/500", "70000")
	return historySource{&fixture{
		run:  current,
		runs: []at.ScoringRunSummary{current.ScoringRunSummary, prev.ScoringRunSummary},
		byID: map[string]at.ScoringRun{runID: current, prevRunID: prev},
	}}
}

func decisionsWithTimes(symbol, before, after string) *orderHistoryFixture {
	row := func(ref, at, side string) map[string]any {
		return map[string]any{
			"decision_ref": ref, "decision_kind": "proposal", "decided_at": at, "symbol": symbol, "side": side, "strategy": "swing",
		}
	}
	return &orderHistoryFixture{decisions: at.Result{"data": []any{
		row("decision-before", before, "sell"),
		row("decision-after", after, "buy"),
	}}}
}

func TestRetroDecisionLineUsesCutoffAndWindowEnd(t *testing.T) {
	const symbol = "005930"
	cutoff := time.Date(2026, 12, 5, 10, 30, 0, 0, kst)
	previous := time.Date(2026, 12, 4, 10, 30, 0, 0, kst)
	base := "board=buy&market=kr&run=" + runID + "&symbol=" + symbol + "&detail=retro"
	var decisions *orderHistoryFixture
	build := func(t *testing.T, opts ...Option) http.Handler {
		decisions = decisionsWithTimes(symbol, "2026-12-05T00:30:00Z", "2026-12-05T01:45:00Z")
		return firstTestHandler(t, historySourceWithCutoff(symbol, cutoff, previous), symbol, decisions, opts...)
	}

	t.Run("retro shows the decision at or before the cutoff", func(t *testing.T) {
		forEachRetroPath(t, build, symbol, base+"&price_mode=retro", false,
			func(t *testing.T, got map[string]string, _, _ string) {
				requireLine(t, got, "first-decision", "value", "매도", "2026-12-05 09:30 KST")
				if decisions.decisionTo != "2026-12-05" || decisions.decisionFrom != "2025-12-05" {
					t.Errorf("decision read window = %s..%s, want 2025-12-05..2026-12-05", decisions.decisionFrom, decisions.decisionTo)
				}
			})
	})

	t.Run("normal view still shows the later decision", func(t *testing.T) {
		forEachRetroPath(t, build, symbol, base, false,
			func(t *testing.T, got map[string]string, _, _ string) {
				requireLine(t, got, "first-decision", "value", "매수", "2026-12-05 10:45 KST")
				if decisions.decisionTo != "2026-12-08" {
					t.Errorf("normal decision read to = %s, want today 2026-12-08", decisions.decisionTo)
				}
			})
	})
}

// countingStrategies counts the reads rowPlan makes for plan evidence.
type countingStrategies struct {
	fakeStrategies
	listCalls, activityCalls atomic.Int32
}

func (c *countingStrategies) List(ctx context.Context) ([]at.Strategy, error) {
	c.listCalls.Add(1)
	return c.fakeStrategies.List(ctx)
}

func (c *countingStrategies) Activity(ctx context.Context, id string) (at.StrategyActivity, error) {
	c.activityCalls.Add(1)
	return c.fakeStrategies.Activity(ctx, id)
}

func historySourceWithExpiringPlan(symbol string, cutoff, expiry time.Time) historySource {
	current := firstTestRun(runID, symbol, cutoff, 3, "377/500", "71000")
	plan := current.Boards["buy"][0].DerivedLevelPlan
	planID := int64(42)
	plan.PlanID = &planID
	plan.ValidUntil = ptrString(expiry.UTC().Format(time.RFC3339))
	prev := firstTestRun(prevRunID, symbol, time.Date(2026, 12, 8, 9, 30, 0, 0, kst), 5, "300/500", "70000")
	return historySource{&fixture{
		run:  current,
		runs: []at.ScoringRunSummary{current.ScoringRunSummary, prev.ScoringRunSummary},
		byID: map[string]at.ScoringRun{runID: current, prevRunID: prev},
	}}
}

func TestRetroRowPlanUsesCutoffAndSkipsEvidenceReads(t *testing.T) {
	const symbol = "005930"
	cutoff := time.Date(2026, 12, 8, 10, 30, 0, 0, kst)
	expiry := time.Date(2026, 12, 8, 10, 45, 0, 0, kst)
	base := "board=buy&market=kr&run=" + runID + "&symbol=" + symbol + "&detail=retro"
	runPath := func(deferred bool, query string) string {
		if deferred {
			return "/symbol/first-screen?" + query
		}
		return "/symbol?" + query
	}

	for _, tc := range []struct {
		name     string
		deferred bool
	}{{"full page", false}, {"deferred fragments", true}} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []Option{}
			if tc.deferred {
				opts = append(opts, WithDeferredScoring())
			}
			strategies := &countingStrategies{}
			h := firstTestHandler(t, historySourceWithExpiringPlan(symbol, cutoff, expiry), symbol, someDecisions(symbol), append(opts, WithStrategies(strategies))...)

			// Retro: not expired at the cutoff and no evidence read.
			raw := request(t, h, http.MethodGet, runPath(tc.deferred, base+"&price_mode=retro"), false, http.StatusOK)
			first := raw
			if !tc.deferred {
				first, _ = aboveTheFold(t, raw)
			}
			got := lines(first)
			requireLine(t, got, "first-plan", "value", "계획 유효", "회고 보기에서는 현재 상태를 쓰지 않음")
			rejectText(t, got["first-plan"], "계획 만료")
			evidence := raw
			if tc.deferred {
				evidence = request(t, h, http.MethodGet, "/symbol/evidence?"+base+"&price_mode=retro", false, http.StatusOK)
			}
			section := planSection(evidence)
			requireText(t, section, "계획 유효", "회고 보기에서는 현재 상태를 쓰지 않음")
			rejectText(t, section, "계획 만료")
			if strategies.listCalls.Load() != 0 || strategies.activityCalls.Load() != 0 {
				t.Errorf("retro read strategy evidence: list=%d activity=%d", strategies.listCalls.Load(), strategies.activityCalls.Load())
			}

			// Normal view: expired now and evidence is read.
			raw = request(t, h, http.MethodGet, runPath(tc.deferred, base), false, http.StatusOK)
			first = raw
			if !tc.deferred {
				first, _ = aboveTheFold(t, raw)
			}
			got = lines(first)
			requireLine(t, got, "first-plan", "value", "계획 만료")
			evidence = raw
			if tc.deferred {
				evidence = request(t, h, http.MethodGet, "/symbol/evidence?"+base, false, http.StatusOK)
			}
			section = planSection(evidence)
			requireText(t, section, "계획 만료")
			rejectText(t, section, "회고 보기에서는 현재 상태를 쓰지 않음")
			if strategies.listCalls.Load() == 0 {
				t.Error("normal detail view read no strategy evidence")
			}
		})
	}
}

func ageContextCache(h http.Handler, age time.Duration) {
	cache := h.(boardHandler).board.contextCache
	cache.mu.Lock()
	defer cache.mu.Unlock()
	for key, snapshot := range cache.values {
		snapshot.attemptedAt = snapshot.attemptedAt.Add(-age)
		cache.values[key] = snapshot
	}
}

func TestRetroContextURLAndFragmentFollowCutoff(t *testing.T) {
	const symbol = "005930"
	base := "board=buy&market=kr&run=" + runID + "&symbol=" + symbol + "&detail=retro&price_mode=retro"
	body := func(s string) string {
		return latestContextJSON(s, retroNewsBefore+","+retroNewsAfter, retroDiscBefore+","+retroDiscAfter)
	}
	contextPost := regexp.MustCompile(`hx-post="(/symbol/context\?[^"]*)"`)
	for _, tc := range []struct {
		name     string
		deferred bool
	}{{"full page", false}, {"deferred fragments", true}} {
		t.Run(tc.name, func(t *testing.T) {
			opts := []Option{}
			if tc.deferred {
				opts = append(opts, WithDeferredScoring())
			}
			h := firstTestHandlerWithContext(t, firstTestSource(symbol), symbol, someDecisions(symbol), body, opts...)
			contextRequest(t, h, "/symbol/context?market=kr&symbol="+symbol)
			ageContextCache(h, 10*time.Minute)
			var page string
			if tc.deferred {
				page = request(t, h, http.MethodGet, "/symbol/first-screen?"+base, false, http.StatusOK)
			} else {
				page = request(t, h, http.MethodGet, "/symbol?"+base, false, http.StatusOK)
			}
			urls := map[bool]string{}
			for _, match := range contextPost.FindAllStringSubmatch(page, -1) {
				u := html.UnescapeString(match[1])
				if !strings.Contains(u, "price_mode=retro") || !strings.Contains(u, "cutoff=") {
					t.Errorf("context URL lacks retro params: %s", u)
				}
				parsed, err := url.Parse(u)
				if err != nil {
					t.Fatal(err)
				}
				urls[parsed.Query().Get("refresh") == "true"] = u
			}
			if urls[false] == "" || urls[true] == "" {
				t.Fatalf("page context URLs: read=%q refresh=%q", urls[false], urls[true])
			}

			for name, u := range map[string]string{"read": urls[false], "refresh": urls[true]} {
				fragment := contextRequest(t, h, u)
				got := lines(fragment)
				requireLine(t, got, "first-news", "value", "컷오프 전 뉴스", "1건 제외")
				requireLine(t, got, "first-news-change", "changed", "새 뉴스 1건", "1건 제외")
				requireLine(t, got, "first-disclosure", "value", "컷오프 당일 공시", "1건 제외")
				requireLine(t, got, "first-disclosure-change", "value", "기준일 당일 공시 1건", "1건 제외")
				if strings.Contains(got["first-news"], "컷오프 후 뉴스") {
					t.Errorf("%s context line kept the after-cutoff item: %q", name, got["first-news"])
				}
			}

			parsed, err := url.Parse(urls[false])
			if err != nil {
				t.Fatal(err)
			}
			query := parsed.Query()
			query.Del("price_mode")
			parsed.RawQuery = query.Encode()
			fragment := contextRequest(t, h, parsed.String())
			got := lines(fragment)
			requireLine(t, got, "first-news", "value", "컷오프 후 뉴스")
			requireLine(t, got, "first-disclosure", "value", "컷오프 후 공시")
			rejectText(t, fragment, "제외")

			for _, missing := range []string{
				"/symbol/context?market=kr&symbol=" + symbol + "&price_mode=retro",
				"/symbol/context?market=kr&symbol=" + symbol + "&price_mode=retro&cutoff=not-a-time",
			} {
				fragment = contextRequest(t, h, missing)
				got = lines(fragment)
				requireLine(t, got, "first-news", "value", "컷오프 후 뉴스")
				requireLine(t, got, "first-disclosure", "value", "컷오프 후 공시")
				rejectText(t, fragment, "제외")
			}
		})
	}
}
