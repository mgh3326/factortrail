package board

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type krResearchFixture struct {
	snapshot  autotrader.KRMarketSnapshot
	catalog   autotrader.KRScreenerCatalog
	runs      autotrader.KRScreenerRuns
	grades    autotrader.KRGrades
	temps     autotrader.KRMarketTemperatures
	ratings   autotrader.KRTechnicalRatings
	receipt   autotrader.KRRunReceipt
	requested string
}

func (f *krResearchFixture) MarketSnapshot(context.Context, int) (autotrader.KRMarketSnapshot, error) {
	return f.snapshot, nil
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
	return autotrader.KRRunReceiptList{Runs: []autotrader.KRRunReceipt{f.receipt}}, nil
}
func (f *krResearchFixture) RunStatus(context.Context, string) (autotrader.KRRunReceipt, error) {
	return f.receipt, nil
}

func TestMoversPageRequestsAndSortsSnapshotRanking(t *testing.T) {
	api := &krResearchFixture{snapshot: autotrader.KRMarketSnapshot{
		SnapshotID: "snapshot-1", PublishedAt: kstAt(16, 12, 0), Source: "naver_market_value", RowCount: 4200,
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
	panel := request(t, h, http.MethodPost, "/movers/market-snapshot", false, http.StatusOK)
	requireText(t, panel, "네이버 금융 시가총액", "삼성전자", "3.25%", "3,000,000,000원", `data-rank-sort="cap"`, "4200종목")
}

func TestKRAnalysisRendersFixtureRunsAndRequestsRecompute(t *testing.T) {
	api := &krResearchFixture{
		catalog: autotrader.KRScreenerCatalog{SchemaVersion: "kr-screener/v1", Presets: []map[string]json.RawMessage{
			{"id": json.RawMessage(`"quantus_v2"`), "family": json.RawMessage(`"quantus"`)},
			{"id": json.RawMessage(`"toss_10"`), "family": json.RawMessage(`"toss_v1"`)},
		}},
		runs:    autotrader.KRScreenerRuns{Runs: []json.RawMessage{json.RawMessage(`{"status":"computed","checked":4200,"passed":1,"undeterminable_symbols":3,"cutoff":"2026-12-11T15:30:00+09:00","rows":[{"rank":1,"symbol":"005930","metric_values":{"market_cap":"1000000","technical_rating":0.75}}]}`)}},
		grades:  autotrader.KRGrades{Run: json.RawMessage(`{"id":"grade-run-1","cutoff":"2026-12-11T15:30:00+09:00","rows":[{"symbol":"005930","sector":"반도체","letters":{"value_grade":"A"},"points":{"value_grade":"82"}}]}`)},
		temps:   autotrader.KRMarketTemperatures{Sessions: []json.RawMessage{json.RawMessage(`{"session_date":"2026-12-11","composite":62.5,"long_trend":71.2,"short_trend":54.3,"rising_share":51.2,"near_high":40.1,"overheat_minus_oversold":4,"composite_basis":"inferred_equal_weight"}`)}},
		ratings: autotrader.KRTechnicalRatings{SchemaVersion: "technical-rating/v1", Ratings: []autotrader.KRTechnicalRatingRow{{Symbol: "005930", RatingAll: "0.75"}}},
		receipt: autotrader.KRRunReceipt{RunID: runID, Status: "pending"},
	}
	h, err := New(&fixture{}, WithKRResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis?date=2026-12-11&preset=quantus_v2&run_id="+runID+"&kind=screener", false, http.StatusOK)
	requireText(t, body, "국내 종목 스크리너", "퀀터스 v2 · quantus_v2", "확인 4200종목", "판정 불가 3종목", "2026-12-11T15:30:00&#43;09:00", "기술 평가", "0.75", "시장 온도", "실행 중")
	post := httptestRequest(t, http.MethodPost, "/kr-analysis/run", "kind=grades&run=true&date=2026-12-11")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, post)
	if response.Code != http.StatusSeeOther || api.requested != "/trading/api/kr-screener/grades" {
		t.Fatalf("response=%d, requested=%q, body=%s", response.Code, api.requested, response.Body.String())
	}
	if location := response.Header().Get("Location"); !strings.Contains(location, "run_id="+runID) || !strings.Contains(location, "kind=grades") {
		t.Fatalf("redirect location = %q", location)
	}
}

func TestKRAnalysisMapsUpstreamFailuresToKoreanAndRejectsBadRequests(t *testing.T) {
	failing := &krResearchErrorFixture{krResearchFixture{catalog: autotrader.KRScreenerCatalog{Presets: []map[string]json.RawMessage{}}}}
	h, err := New(&fixture{}, WithKRResearch(failing))
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/kr-analysis", false, http.StatusOK)
	requireText(t, body, "분석 자료를 불러오지 못했습니다")
	post := httptestRequest(t, http.MethodPost, "/kr-analysis/run", "kind=unknown&run=true&date=2026-12-11")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, post)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("invalid run status = %d", response.Code)
	}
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
