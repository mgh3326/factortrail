package board

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type krResearchFixture struct {
	snapshot      autotrader.KRMarketSnapshot
	catalog       autotrader.KRScreenerCatalog
	runs          autotrader.KRScreenerRuns
	grades        autotrader.KRGrades
	temps         autotrader.KRMarketTemperatures
	ratings       autotrader.KRTechnicalRatings
	receipt       autotrader.KRRunReceipt
	requested     string
	requestCalls  int
	requestErr    error
	requestRuns   []autotrader.KRRunReceipt
	statusErr     error
	benchmark     autotrader.KRBenchmarkComparison
	compareErr    error
	capture       autotrader.KRBenchmarkRun
	captured      string
	snapshotCalls int
}

func (f *krResearchFixture) MarketSnapshot(context.Context, int) (autotrader.KRMarketSnapshot, error) {
	f.snapshotCalls++
	return f.snapshot, nil
}

type krCalendarFixture struct {
	session bool
	err     error
	checked []string
}

func (f *krCalendarFixture) IsKRXSession(_ context.Context, date string) (bool, error) {
	f.checked = append(f.checked, date)
	return f.session, f.err
}
func (f *krResearchFixture) ScreenerPresets(context.Context) (autotrader.KRScreenerCatalog, error) {
	return f.catalog, nil
}
func (f *krResearchFixture) ScreenerRuns(context.Context, string, string) (autotrader.KRScreenerRuns, error) {
	return f.runs, nil
}
func (f *krResearchFixture) Grades(context.Context, string) (autotrader.KRGrades, error) {
	return f.grades, nil
}
func (f *krResearchFixture) MarketTemperatures(context.Context, string, string) (autotrader.KRMarketTemperatures, error) {
	return f.temps, nil
}
func (f *krResearchFixture) TechnicalRatings(context.Context, string) (autotrader.KRTechnicalRatings, error) {
	return f.ratings, nil
}
func (f *krResearchFixture) RequestRun(_ context.Context, path string, _ map[string]any) (autotrader.KRRunReceiptList, error) {
	f.requested = path
	f.requestCalls++
	if f.requestErr != nil {
		return autotrader.KRRunReceiptList{}, f.requestErr
	}
	runs := f.requestRuns
	if runs == nil {
		runs = []autotrader.KRRunReceipt{f.receipt}
	}
	return autotrader.KRRunReceiptList{Runs: runs}, nil
}
func (f *krResearchFixture) RunStatus(context.Context, string) (autotrader.KRRunReceipt, error) {
	return f.receipt, f.statusErr
}

type blockingKRRunStatusFixture struct {
	*krResearchFixture
	ended chan struct{}
}

func (f *blockingKRRunStatusFixture) RunStatus(ctx context.Context, _ string) (autotrader.KRRunReceipt, error) {
	<-ctx.Done()
	close(f.ended)
	return autotrader.KRRunReceipt{}, ctx.Err()
}

type statusBeforeSlowStoredReadFixture struct {
	*krResearchFixture
	statusReturned chan struct{}
}

func (f *statusBeforeSlowStoredReadFixture) RunStatus(context.Context, string) (autotrader.KRRunReceipt, error) {
	defer close(f.statusReturned)
	return f.receipt, nil
}

func (f *statusBeforeSlowStoredReadFixture) ScreenerPresets(context.Context) (autotrader.KRScreenerCatalog, error) {
	<-f.statusReturned
	time.Sleep(2 * krRunStatusBudget)
	return f.catalog, nil
}
func (f *krResearchFixture) CaptureBenchmark(_ context.Context, provider, preset, day string) (autotrader.KRBenchmarkRun, error) {
	f.captured = provider + ":" + preset + ":" + day
	return f.capture, nil
}
func (f *krResearchFixture) CompareBenchmark(context.Context, string, string, string) (autotrader.KRBenchmarkComparison, error) {
	return f.benchmark, f.compareErr
}

func TestMoversPageRequestsAndSortsSnapshotRanking(t *testing.T) {
	api := &krResearchFixture{snapshot: autotrader.KRMarketSnapshot{
		SnapshotID: "snapshot-1", PublishedAt: kstAt(16, 12, 0), Source: "naver_market_value", RowCount: 4200,
		MarketStatus:    map[string]json.RawMessage{"KOSPI": json.RawMessage(`{"status":"complete","row_count":3000}`), "KOSDAQ": json.RawMessage(`{"status":"partial","row_count":1200,"reason":"timeout"}`)},
		TopGainers:      []autotrader.KRMarketRankingRow{{Market: "KOSPI", Symbol: "005930", Name: "삼성전자", ChangeRatePct: "3.25", AccumulatedTradingValueKRW: "2000000000", MarketCapKRW: "1000000000000"}},
		TopLosers:       []autotrader.KRMarketRankingRow{{Market: "KOSDAQ", Symbol: "000001", Name: "예시", ChangeRatePct: "-2.50", AccumulatedTradingValueKRW: "3000000000", MarketCapKRW: "500000000000"}},
		TopTradingValue: []autotrader.KRMarketRankingRow{{Market: "KOSDAQ", Symbol: "000001", Name: "예시", ChangeRatePct: "-2.50", AccumulatedTradingValueKRW: "3000000000", MarketCapKRW: "500000000000"}},
	}}
	h, err := New(&fixture{}, WithKRResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/movers?market=kr", false, http.StatusOK)
	requireText(t, body, "전 종목 순위 가져오기", "상위 100개")
	post := httptest.NewRequest(http.MethodPost, "/movers/market-snapshot", nil)
	post.Host = "example.com"
	post.Header.Set("Origin", "http://example.com")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, post)
	if response.Code != http.StatusOK {
		t.Fatalf("snapshot status = %d: %s", response.Code, response.Body.String())
	}
	panel := response.Body.String()
	requireText(t, panel, "네이버 금융 시가총액", "삼성전자", "3.25%", "3,000,000,000원", `data-rank-sort="cap"`, "4200종목", "일부 시장 자료만 수집", "코스닥 수집 상태 partial", "화면에 전달된 순위 2종목")
	assetReq := httptest.NewRequest(http.MethodGet, "/assets/kr-research.js", nil)
	assetResp := httptest.NewRecorder()
	h.ServeHTTP(assetResp, assetReq)
	if assetResp.Code != http.StatusOK || assetResp.Header().Get("Content-Type") != "text/javascript; charset=utf-8" || !strings.Contains(assetResp.Body.String(), "data-rank-sort") {
		t.Fatalf("asset response status=%d type=%q", assetResp.Code, assetResp.Header().Get("Content-Type"))
	}
	api.snapshot = autotrader.KRMarketSnapshot{SnapshotID: "failed", Source: "naver_market_value", RowCount: 0, MarketStatus: map[string]json.RawMessage{"KOSPI": json.RawMessage(`{"status":"failed","row_count":0,"reason":"timeout"}`), "KOSDAQ": json.RawMessage(`{"status":"failed","row_count":0,"reason":"timeout"}`)}, TopGainers: []autotrader.KRMarketRankingRow{}, TopLosers: []autotrader.KRMarketRankingRow{}, TopTradingValue: []autotrader.KRMarketRankingRow{}}
	failedPost := httptest.NewRequest(http.MethodPost, "/movers/market-snapshot", nil)
	failedPost.Host = "example.com"
	failedPost.Header.Set("Origin", "http://example.com")
	failedResponse := httptest.NewRecorder()
	h.ServeHTTP(failedResponse, failedPost)
	if failedResponse.Code != http.StatusOK || !strings.Contains(failedResponse.Body.String(), "어느 시장에서도 종목을 받지 못했습니다") || strings.Contains(failedResponse.Body.String(), "data-market-ranking") {
		t.Fatalf("empty market response status=%d body=%s", failedResponse.Code, failedResponse.Body.String())
	}
}

func TestKRAnalysisRendersFixtureRunsAndRequestsRecompute(t *testing.T) {
	api := &krResearchFixture{
		catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{
			{"id": json.RawMessage(`"quantus_v2"`), "family": json.RawMessage(`"quantus"`)},
			{"id": json.RawMessage(`"toss_10"`), "family": json.RawMessage(`"toss_v1"`)},
		}},
		runs:    autotrader.KRScreenerRuns{Runs: []json.RawMessage{json.RawMessage(`{"status":"computed","checked":4200,"passed":2,"undeterminable_symbols":3,"cutoff":"2026-12-11T15:30:00+09:00","rows":[{"rank":1,"symbol":"005930","metric_values":{"market_cap":"1000000","per":12.2,"roe":15.0}},{"rank":2,"symbol":"000001","metric_values":{"market_cap":"500000"}}]}`)}},
		grades:  autotrader.KRGrades{Run: json.RawMessage(`{"id":"grade-run-1","cutoff":"2026-12-11T15:30:00+09:00","rows":[{"symbol":"005930","sector":"반도체","letters":{"value_grade":"A"},"points":{}},{"symbol":"000001","sector":"기타","letters":{"profit_grade":"B","composite_grade":"A"},"points":{"composite_grade":"88"}}]}`)},
		temps:   autotrader.KRMarketTemperatures{Sessions: []json.RawMessage{json.RawMessage(`{"session_date":"2026-12-11","composite":62.5,"long_trend":71.2,"short_trend":54.3,"rising_share":51.2,"near_high":40.1,"overheat_minus_oversold":4,"composite_basis":"inferred_equal_weight"}`)}},
		ratings: autotrader.KRTechnicalRatings{SchemaVersion: "technical-rating/v1", Ratings: []autotrader.KRTechnicalRatingRow{{Symbol: "005930", RatingAll: "0.75"}}},
		receipt: autotrader.KRRunReceipt{RunID: runID, Status: "pending"},
	}
	calendar := &krCalendarFixture{session: true}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(calendar))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2&run_id="+runID+"&kind=screener", false, http.StatusOK)
	requireText(t, body, "국내 종목 스크리너", "퀀터스 v2 · quantus_v2", "확인 4200종목", "판정 불가 3종목", "2026-12-11T15:30:00&#43;09:00", "기술 평가", "0.75", "주가수익비율", "자기자본이익률", "수익성 등급", "종합 등급", "실행 중", `data-pending="true"`, "run_id=")
	if !strings.Contains(body, "<td>005930</td><td>0.75</td>") {
		t.Fatalf("separate technical rating not joined into screener row")
	}
	post := httptestRequest(t, http.MethodPost, "/kr-analysis/run", "kind=grades&run=true&date=2026-12-10")
	post.Host = "example.com"
	post.Header.Set("Origin", "http://example.com")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, post)
	if response.Code != http.StatusSeeOther || api.requested != "/trading/api/kr-screener/grades" {
		t.Fatalf("response=%d, requested=%q, body=%s", response.Code, api.requested, response.Body.String())
	}
	if location := response.Header().Get("Location"); !strings.Contains(location, "run_id="+runID) || !strings.Contains(location, "kind=grades") {
		t.Fatalf("redirect location = %q", location)
	}
	api.grades = autotrader.KRGrades{Run: json.RawMessage(`{"id":"empty-grade-run","rows":[]}`)}
	emptyResponse := httptest.NewRecorder()
	h.ServeHTTP(emptyResponse, httptest.NewRequest(http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2", nil))
	if emptyResponse.Code != http.StatusOK || !strings.Contains(emptyResponse.Body.String(), "empty-grade-run") {
		t.Fatalf("empty grade rows status=%d body=%s", emptyResponse.Code, emptyResponse.Body.String())
	}
}

func TestKRAnalysisBenchmarkCompareRenderingAndNotComputablePrimaryList(t *testing.T) {
	total := 2
	api := &krResearchFixture{
		catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`), "family": json.RawMessage(`"quantus"`)}}},
		benchmark: autotrader.KRBenchmarkComparison{
			Provider: "quantus_screener", Preset: "quantus_v2", SessionDate: "2026-12-10", BenchmarkRunID: "bench-1",
			BenchmarkStatus: "complete", BenchmarkTotal: &total, BenchmarkObserved: 2, Status: "not_computable",
			OursMissingMetrics: []string{"roe"}, TheirsOnly: []struct {
				Symbol string  `json:"symbol"`
				Reason *string `json:"reason"`
			}{{Symbol: "005930"}, {Symbol: "000001", Reason: krPtrString("not_computable")}},
		},
	}
	h, err := New(&fixture{}, WithKRResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-10&preset=quantus_v2&benchmark_provider=quantus_screener&benchmark_preset=quantus_v2", false, http.StatusOK)
	requireText(t, body, "벤치마크 결과", "우리 결과를 계산할 수 없어 벤치마크 목록을 우선 표시합니다.", "자기자본이익률", "퀀터스 메타 종가 날짜 기준", "기준 세션 2026-12-10", "005930", "우리 쪽 계산 불가")
	if strings.Contains(body, "전체 중복") || strings.Contains(body, "우리 쪽에만 있는 종목") {
		t.Fatalf("not-computable benchmark should be the primary list, body=%s", body)
	}
}

func TestKRAnalysisBenchmarkCaptureAndSessionMismatchRendering(t *testing.T) {
	api := &krResearchFixture{
		catalog:    autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`)}}},
		capture:    autotrader.KRBenchmarkRun{Status: "complete", Session: "2026-12-10"},
		compareErr: &autotrader.CallError{Status: http.StatusConflict, Reason: "session_mismatch"},
	}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	post := httptestRequest(t, http.MethodPost, "/kr-analysis/benchmark", "run=true&provider=quantus_signals&preset=rs&date=2026-12-10&current_preset=quantus_v2")
	post.Host = "example.com"
	post.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, post)
	if w.Code != http.StatusSeeOther || api.captured != "quantus_signals:rs:2026-12-10" || !strings.Contains(w.Header().Get("Location"), "benchmark_provider=quantus_signals") {
		t.Fatalf("capture status=%d captured=%q redirect=%q", w.Code, api.captured, w.Header().Get("Location"))
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-10&preset=quantus_v2&benchmark_provider=quantus_signals&benchmark_preset=rs", false, http.StatusOK)
	requireText(t, body, "비교 불가", "세션 불일치로 비교할 수 없습니다.", "퀀터스 메타 종가 날짜 기준")
	api.compareErr = &autotrader.CallError{Status: http.StatusConflict, Reason: "benchmark_session_unavailable"}
	body = request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-10&preset=quantus_v2&benchmark_provider=tradingview_screener&benchmark_preset=quantus_v2", false, http.StatusOK)
	requireText(t, body, "장중 수집 또는 세션 확인 불가로 비교할 수 없습니다.", "장 마감 후 수신 기준")
	api.captured = ""
	toss := httptestRequest(t, http.MethodPost, "/kr-analysis/benchmark", "run=true&provider=toss&preset=toss_10&date=2026-12-10&current_preset=toss_10")
	toss.Host = "example.com"
	toss.Header.Set("Origin", "http://example.com")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, toss)
	if w.Code != http.StatusSeeOther || api.captured != "" || !strings.Contains(w.Header().Get("Location"), "benchmark_error=toss") {
		t.Fatalf("Toss request status=%d captured=%q redirect=%q", w.Code, api.captured, w.Header().Get("Location"))
	}
}

func TestKRAnalysisBenchmarkConflictShowsOnlyNotice(t *testing.T) {
	api := &krResearchFixture{
		catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`)}}},
	}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, query, conflict, metadata string
		compareErr                      error
	}{
		{
			name:       "session mismatch",
			query:      "date=2026-12-10&preset=quantus_v2&benchmark_provider=quantus_signals&benchmark_preset=rs",
			conflict:   "세션 불일치로 비교할 수 없습니다. 벤치마크 기준 세션과 선택한 세션이 다릅니다.",
			metadata:   "퀀터스 신호 · 퀀터스 메타 종가 날짜 기준 · 선택 세션 2026-12-10",
			compareErr: &autotrader.CallError{Status: http.StatusConflict, Reason: "session_mismatch"},
		},
		{
			name:       "other conflict",
			query:      "date=2026-12-10&preset=quantus_v2&benchmark_provider=tradingview_screener&benchmark_preset=quantus_v2",
			conflict:   "장중 수집 또는 세션 확인 불가로 비교할 수 없습니다. 장 마감 후 다시 가져와 주세요.",
			metadata:   "TradingView 스크리너 · 장 마감 후 수신 기준 · 선택 세션 2026-12-10",
			compareErr: &autotrader.CallError{Status: http.StatusConflict},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api.compareErr = tc.compareErr
			body := request(t, h, http.MethodGet, "/kr-analysis?"+tc.query, false, http.StatusOK)
			requireText(t, body, tc.conflict, tc.metadata)
			for _, absent := range []string{"benchmark-result-title", "상위 10개 중복", "우리 쪽에만 있는 종목", "벤치마크에만 있는 종목"} {
				if strings.Contains(body, absent) {
					t.Fatalf("conflict page contains %q: %s", absent, body)
				}
			}
		})
	}
}

func krPtrString(value string) *string { return &value }

func TestKRAnalysisMapsUpstreamFailuresToKoreanAndRejectsBadRequests(t *testing.T) {
	failing := &krResearchErrorFixture{krResearchFixture{catalog: autotrader.KRScreenerCatalog{Presets: []map[string]json.RawMessage{}}}}
	h, err := New(&fixture{}, WithKRResearch(failing), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis", false, http.StatusOK)
	requireText(t, body, "분석 자료를 불러오지 못했습니다")
	post := httptestRequest(t, http.MethodPost, "/kr-analysis/run", "kind=unknown&run=true&date=2026-12-11")
	post.Host = "example.com"
	post.Header.Set("Origin", "http://example.com")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, post)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid run status = %d", response.Code)
	}
}

func TestKRPrivilegedPostsRejectForeignOriginBeforeCallingUpstream(t *testing.T) {
	api := &krResearchFixture{receipt: autotrader.KRRunReceipt{RunID: runID, Status: "pending"}}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	for _, targetBody := range [][2]string{{"/kr-analysis/run", "kind=grades&run=true&date=2026-12-10"}, {"/movers/market-snapshot", ""}} {
		r := httptestRequest(t, http.MethodPost, targetBody[0], targetBody[1])
		r.Host = "example.com"
		r.Header.Set("Origin", "https://attacker.example")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("%s status=%d, want 403", targetBody[0], w.Code)
		}
	}
	if api.requested != "" || api.snapshotCalls != 0 {
		t.Fatalf("foreign-origin requests reached upstream: run=%q snapshot=%d", api.requested, api.snapshotCalls)
	}
}

func TestKRAnalysisRejectsNonSessionDateWithDateSpecificMessage(t *testing.T) {
	api := &krResearchFixture{receipt: autotrader.KRRunReceipt{RunID: runID, Status: "pending"}}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: false}))
	if err != nil {
		t.Fatal(err)
	}
	r := httptestRequest(t, http.MethodPost, "/kr-analysis/run", "kind=grades&run=true&date=2026-12-10")
	r.Host = "example.com"
	r.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "선택한 기준일은 KRX 거래 세션이 아닙니다") || api.requested != "" {
		t.Fatalf("status=%d requested=%q body=%s", w.Code, api.requested, w.Body.String())
	}
}

func TestKRAnalysisDefaultsToPriorCalendarSessionAndShowsReadErrors(t *testing.T) {
	api := &failingReadsFixture{krResearchFixture{catalog: autotrader.KRScreenerCatalog{Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`)}}}}}
	calendar := &previousSessionCalendar{}
	nowFunc = func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, kst) }
	t.Cleanup(func() { nowFunc = time.Now })
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(calendar))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis", false, http.StatusOK)
	requireText(t, body, `value="2026-12-10"`, "저장된 스크리너 결과를 불러오지 못했습니다", "저장된 등급을 불러오지 못했습니다", "저장된 시장 온도를 불러오지 못했습니다", "기술 평가를 불러오지 못했습니다")
	if len(calendar.checked) == 0 || calendar.checked[0] != "2026-12-10" {
		t.Fatalf("calendar dates = %v", calendar.checked)
	}
}

func TestKRMarketSnapshotEmptyRowsAreUnavailableAndMarketCoverageIsVisible(t *testing.T) {
	view := buildMarketSnapshotView(autotrader.KRMarketSnapshot{RowCount: 12, MarketStatus: map[string]json.RawMessage{"KOSPI": json.RawMessage(`{"status":"failed","row_count":12,"reason":"timeout"}`), "KOSDAQ": json.RawMessage(`{"status":"failed","row_count":9}`)}})
	if !view.Unavailable || !view.Partial || view.ReceivedRows != 0 {
		t.Fatalf("view = %+v", view)
	}
}

type previousSessionCalendar struct{ checked []string }

func (f *previousSessionCalendar) IsKRXSession(_ context.Context, date string) (bool, error) {
	f.checked = append(f.checked, date)
	return date == "2026-12-10", nil
}

type failingReadsFixture struct{ krResearchFixture }

func (f failingReadsFixture) ScreenerRuns(context.Context, string, string) (autotrader.KRScreenerRuns, error) {
	return autotrader.KRScreenerRuns{}, errors.New("read failed")
}
func (f failingReadsFixture) Grades(context.Context, string) (autotrader.KRGrades, error) {
	return autotrader.KRGrades{}, errors.New("read failed")
}
func (f failingReadsFixture) MarketTemperatures(context.Context, string, string) (autotrader.KRMarketTemperatures, error) {
	return autotrader.KRMarketTemperatures{}, errors.New("read failed")
}
func (f failingReadsFixture) TechnicalRatings(context.Context, string) (autotrader.KRTechnicalRatings, error) {
	return autotrader.KRTechnicalRatings{}, errors.New("read failed")
}

type krResearchErrorFixture struct{ krResearchFixture }

func (f krResearchErrorFixture) ScreenerPresets(context.Context) (autotrader.KRScreenerCatalog, error) {
	return autotrader.KRScreenerCatalog{}, errors.New("upstream rejected")
}

func httptestRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	request, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

const (
	krUnavailableCalendarText = "KRX 거래 일정을 확인할 수 없습니다. 잠시 후 다시 시도해 주세요."
	krRunFailedText           = "실행 요청 결과를 확인하지 못했습니다. 이미 접수되었을 수 있으니 저장된 결과를 먼저 확인한 뒤 다시 요청해 주세요."
	krNotSessionText          = "선택한 기준일은 KRX 거래 세션이 아닙니다."
)

func postKR(t *testing.T, handler http.Handler, target, form string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptestRequest(t, http.MethodPost, target, form)
	r.Host = "example.com"
	r.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w
}

func TestKRMarketRankingIsSortedByChangeRateWithRankNumbers(t *testing.T) {
	api := &krResearchFixture{snapshot: autotrader.KRMarketSnapshot{
		SnapshotID: "snapshot-rank", PublishedAt: kstAt(16, 12, 0), Source: "naver_market_value", RowCount: 4,
		MarketStatus: map[string]json.RawMessage{"KOSPI": json.RawMessage(`{"status":"complete","row_count":2}`), "KOSDAQ": json.RawMessage(`{"status":"complete","row_count":2}`)},
		TopGainers: []autotrader.KRMarketRankingRow{
			{Market: "KOSPI", Symbol: "000004", Name: "넷째", ChangeRatePct: "2.00", AccumulatedTradingValueKRW: "1", MarketCapKRW: "1"},
			{Market: "KOSPI", Symbol: "000003", Name: "셋째", ChangeRatePct: "5.00", AccumulatedTradingValueKRW: "1", MarketCapKRW: "1"},
		},
		TopLosers: []autotrader.KRMarketRankingRow{
			{Market: "KOSDAQ", Symbol: "000001", Name: "첫째", ChangeRatePct: "-1.00", AccumulatedTradingValueKRW: "1", MarketCapKRW: "1"},
			{Market: "KOSDAQ", Symbol: "000002", Name: "둘째", ChangeRatePct: "5.00", AccumulatedTradingValueKRW: "1", MarketCapKRW: "1"},
		},
	}}
	h, err := New(&fixture{}, WithKRResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	response := postKR(t, h, "/movers/market-snapshot", "")
	if response.Code != http.StatusOK {
		t.Fatalf("snapshot status = %d: %s", response.Code, response.Body.String())
	}
	// Change rate, highest first; the tie at 5.00 goes to the lower symbol.
	rowPattern := regexp.MustCompile(`<tr data-change="([^"]+)"[^>]*><td>(\d*)</td><td>[^<]*</td><td>[^<]*<span class="muted">(\d+)</span>`)
	var got []string
	for _, match := range rowPattern.FindAllStringSubmatch(response.Body.String(), -1) {
		got = append(got, match[2]+"|"+match[3]+"|"+match[1])
	}
	want := []string{"1|000002|5", "2|000003|5", "3|000004|2", "4|000001|-1"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ranking rows (rank|symbol|change) = %v, want %v", got, want)
	}
}

func TestKRCalendarLookupFailureIsUnavailableAndSendsNoRunRequest(t *testing.T) {
	for _, tc := range []struct {
		name, path, form string
	}{
		{name: "screener run", path: "/kr-analysis/run", form: "kind=screener&preset=quantus_v2&run=true&date=2026-12-10"},
		{name: "grades run", path: "/kr-analysis/run", form: "kind=grades&run=true&date=2026-12-10"},
		{name: "benchmark request", path: "/kr-analysis/benchmark", form: "run=true&provider=quantus_signals&preset=rs&date=2026-12-10&current_preset=quantus_v2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &krResearchFixture{}
			h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{err: errors.New("calendar down")}))
			if err != nil {
				t.Fatal(err)
			}
			w := postKR(t, h, tc.path, tc.form)
			if w.Code != http.StatusServiceUnavailable || !strings.Contains(w.Body.String(), krUnavailableCalendarText) {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
			if api.requestCalls != 0 || api.requested != "" || api.captured != "" {
				t.Fatalf("upstream reached without a session check: run=%d path=%q captured=%q", api.requestCalls, api.requested, api.captured)
			}
		})
	}
}

func TestKRBenchmarkRejectsNonSessionDateBeforeCapture(t *testing.T) {
	api := &krResearchFixture{}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: false}))
	if err != nil {
		t.Fatal(err)
	}
	w := postKR(t, h, "/kr-analysis/benchmark", "run=true&provider=quantus_signals&preset=rs&date=2026-12-10&current_preset=quantus_v2")
	if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), krNotSessionText) || api.captured != "" {
		t.Fatalf("status=%d captured=%q body=%q", w.Code, api.captured, w.Body.String())
	}
}

func TestKRRunRequestFailureOrMissingRunIDIsBadGatewayAndIsNotRepeated(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		runs []autotrader.KRRunReceipt
	}{
		{name: "upstream error", err: errors.New("upstream timeout")},
		{name: "no runs in answer", runs: []autotrader.KRRunReceipt{}},
		{name: "invalid run ID", runs: []autotrader.KRRunReceipt{{RunID: "not-a-run", Status: "pending"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &krResearchFixture{requestErr: tc.err, requestRuns: tc.runs}
			h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
			if err != nil {
				t.Fatal(err)
			}
			w := postKR(t, h, "/kr-analysis/run", "kind=grades&run=true&date=2026-12-10")
			if w.Code != http.StatusBadGateway || !strings.Contains(w.Body.String(), krRunFailedText) {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
			if location := w.Header().Get("Location"); location != "" {
				t.Fatalf("redirect to %q after a failed run request", location)
			}
			if api.requestCalls != 1 {
				t.Fatalf("run request sent %d times, want once", api.requestCalls)
			}
		})
	}
}

func TestKRAnalysisPageShowsStatusReadFailureWithRunIDAndStoredResults(t *testing.T) {
	api := &krResearchFixture{
		catalog:   autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`), "family": json.RawMessage(`"quantus"`)}}},
		runs:      autotrader.KRScreenerRuns{Runs: []json.RawMessage{json.RawMessage(`{"status":"computed","checked":1,"passed":1,"undeterminable_symbols":0,"cutoff":"2026-12-11T15:30:00+09:00","rows":[{"rank":1,"symbol":"005930","metric_values":{"market_cap":"1000000"}}]}`)}},
		statusErr: errors.New("status down"),
	}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2&run_id="+runID+"&kind=screener", false, http.StatusOK)
	requireText(t, body, "실행 상태를 확인하지 못했습니다. 새로고침해 주세요.", "실행 "+runID, "005930")
	rejectText(t, body, `data-pending="true"`)
}

func TestKRAnalysisPageStatusTimeoutDoesNotUseStoredReadBudget(t *testing.T) {
	api := &blockingKRRunStatusFixture{
		krResearchFixture: &krResearchFixture{
			catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`), "family": json.RawMessage(`"quantus"`)}}},
			runs:    autotrader.KRScreenerRuns{Runs: []json.RawMessage{json.RawMessage(`{"status":"computed","checked":1,"passed":1,"undeterminable_symbols":0,"cutoff":"2026-12-11T15:30:00+09:00","rows":[{"rank":1,"symbol":"005930","metric_values":{"market_cap":"1000000"}}]}`)}},
			grades:  autotrader.KRGrades{Run: json.RawMessage(`{"id":"grade-run-1","cutoff":"2026-12-11T15:30:00+09:00","rows":[{"symbol":"005930","sector":"반도체","letters":{"composite_grade":"A"},"points":{}}]}`)},
			temps:   autotrader.KRMarketTemperatures{Sessions: []json.RawMessage{json.RawMessage(`{"session_date":"2026-12-11","composite":62.5,"long_trend":71.2,"short_trend":54.3,"rising_share":51.2,"near_high":40.1,"overheat_minus_oversold":4,"composite_basis":"inferred_equal_weight"}`)}},
		},
		ended: make(chan struct{}),
	}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2&run_id="+runID+"&kind=screener", false, http.StatusOK)
	select {
	case <-api.ended:
	case <-time.After(time.Second):
		t.Fatal("RunStatus did not end with its context")
	}
	requireText(t, body, "실행 상태를 확인하지 못했습니다. 새로고침해 주세요.", "실행 "+runID,
		"<td>005930</td><td>1000000</td>", "<td>005930</td><td>반도체</td><td>종합 등급 A</td>", "<td>2026-12-11</td><td>62.5</td>")
}

func TestKRAnalysisPageSuccessfulStatusReadShowsReceipt(t *testing.T) {
	api := &krResearchFixture{receipt: autotrader.KRRunReceipt{RunID: runID, Status: "pending"}}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2&run_id="+runID+"&kind=screener", false, http.StatusOK)
	requireText(t, body, "실행 중", `data-pending="true"`, runID)
}

func TestKRAnalysisPageCompletedStatusWinsAfterDeadlineDuringStoredRead(t *testing.T) {
	oldBudget := krRunStatusBudget
	krRunStatusBudget = 10 * time.Millisecond
	t.Cleanup(func() { krRunStatusBudget = oldBudget })

	api := &statusBeforeSlowStoredReadFixture{
		krResearchFixture: &krResearchFixture{
			catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`)}}},
			receipt: autotrader.KRRunReceipt{RunID: runID, Status: "pending"},
		},
		statusReturned: make(chan struct{}),
	}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2&run_id="+runID+"&kind=screener", false, http.StatusOK)
		requireText(t, body, "실행 중", `data-pending="true"`, runID)
		rejectText(t, body, "실행 상태를 확인하지 못했습니다. 새로고침해 주세요.")
		api.statusReturned = make(chan struct{})
	}
}

func TestKRAnalysisPageWritesJSONNumbersAsSent(t *testing.T) {
	api := &krResearchFixture{
		catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{{"id": json.RawMessage(`"quantus_v2"`), "family": json.RawMessage(`"quantus"`)}}},
		runs: autotrader.KRScreenerRuns{Runs: []json.RawMessage{json.RawMessage(
			`{"status":"computed","checked":1,"passed":1,"undeterminable_symbols":0,"cutoff":"2026-12-11T15:30:00+09:00","rows":[{"rank":1,"symbol":"005930","metric_values":{"amount":1234567890,"label":"abc","market_cap":1e6,"ratio":0.1}}]}`)}},
		grades: autotrader.KRGrades{Run: json.RawMessage(`{"id":"grade-run-numbers","cutoff":"2026-12-11T15:30:00+09:00","rows":[{"symbol":"005930","sector":"반도체","letters":{"value_grade":"A"},"points":{"per":0.1,"roe":1e6}}]}`)},
		temps:  autotrader.KRMarketTemperatures{Sessions: []json.RawMessage{json.RawMessage(`{"session_date":"2026-12-11","composite":1234567890,"long_trend":1e6,"composite_basis":"inferred_equal_weight"}`)}},
	}
	h, err := New(&fixture{}, WithKRResearch(api), WithKRSessionCalendar(&krCalendarFixture{session: true}))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2", false, http.StatusOK)
	requireText(t, body,
		"<td>005930</td><td>1234567890</td><td>abc</td><td>1000000</td><td>0.1</td>",
		"<td>005930</td><td>반도체</td><td>가치 점수 A</td><td>0.1</td><td>1000000</td>",
		"<td>2026-12-11</td><td>1234567890</td><td>1000000</td>",
	)
	rejectText(t, body, "e+06", "e+09")
}

func TestKRPlainNumberWritesExponentsOutInFull(t *testing.T) {
	for _, tc := range []struct{ literal, want string }{
		{"1234567890", "1234567890"},
		{"0.1", "0.1"},
		{"1e6", "1000000"},
		{"2.5E+3", "2500"},
		{"1.50e1", "15.0"},
		{"-1e-3", "-0.001"},
		{"0e5", "0"},
		{"0e0", "0"},
		{"0.00E+0", "0"},
		{"0", "0"},
		{"0.00", "0.00"},
		{"-0.00", "-0.00"},
		{"-0.0E+2", "-0"},
		{"0.10", "0.10"},
		{"1e39", "1" + strings.Repeat("0", 39)},
		{"1e40", "1e40"},
		{"1e-40", "1e-40"},
		{"1e100000000", "1e100000000"},
		{"-1e100000000", "-1e100000000"},
		{"1e99999999999999999999", "1e99999999999999999999"},
	} {
		if got := plainNumber(tc.literal); got != tc.want {
			t.Errorf("plainNumber(%s) = %q, want %q", tc.literal, got, tc.want)
		}
	}
}
