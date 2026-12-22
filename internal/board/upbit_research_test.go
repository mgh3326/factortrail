package board

import (
	"context"
	"encoding/json"
	"html"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type upbitResearchFixture struct {
	snapshot    autotrader.UpbitMarketSnapshot
	snapshotErr error
	temps       autotrader.CoinTemperatures
	tempErr     error
	signals     autotrader.CoinSignals
	signalErr   error
	compare     map[string]autotrader.KRBenchmarkComparison
	compareErr  map[string]error

	snapshotLimit int
	tempRange     string
	signalDay     string
	compared      []string
}

func TestKRWPriceTextKeepsExactDecimal(t *testing.T) {
	for _, test := range []struct {
		raw, want string
		value     float64
	}{
		{raw: "3.45", value: 3.45, want: "3.45원"},
		{raw: "1.99", value: 1.99, want: "1.99원"},
		{raw: "12.5", value: 12.5, want: "12.5원"},
		{raw: "1234.50", value: 1234.5, want: "1,234.5원"},
		{raw: "100.0", value: 100, want: "100원"},
		{raw: "100", value: 100, want: "100원"},
		{raw: "0.5", value: 0.5, want: "0.5원"},
		{raw: "0", value: 0, want: "—"},
		{raw: "1.2345e3", value: 1234.5, want: "1,234.5원"},
		{raw: "1e1000", value: math.Inf(1), want: "1e1000원"},
	} {
		if got := krwPriceText(test.value, test.raw); got != test.want {
			t.Errorf("krwPriceText(%q) = %q, want %q", test.raw, got, test.want)
		}
	}
}

func (f *upbitResearchFixture) UpbitMarketSnapshot(_ context.Context, limit int) (autotrader.UpbitMarketSnapshot, error) {
	f.snapshotLimit = limit
	return f.snapshot, f.snapshotErr
}

func (f *upbitResearchFixture) CoinMarketTemperatures(_ context.Context, from, to string) (autotrader.CoinTemperatures, error) {
	f.tempRange = from + ".." + to
	return f.temps, f.tempErr
}

func (f *upbitResearchFixture) CoinSignals(_ context.Context, day string) (autotrader.CoinSignals, error) {
	f.signalDay = day
	return f.signals, f.signalErr
}

func (f *upbitResearchFixture) CoinBenchmarkCompare(_ context.Context, provider, preset, day string) (autotrader.KRBenchmarkComparison, error) {
	f.compared = append(f.compared, provider+":"+preset+":"+day)
	if err := f.compareErr[provider]; err != nil {
		return autotrader.KRBenchmarkComparison{}, err
	}
	return f.compare[provider], nil
}

// upbitFixture is a settled-session board: "now" is 2026-12-12 10:00 UTC, so
// every coin read is for the UTC day 2026-12-11.
func upbitFixture(t *testing.T) *upbitResearchFixture {
	t.Helper()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	previous := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = previous })
	ten, zero := 10, 0
	return &upbitResearchFixture{
		snapshot: autotrader.UpbitMarketSnapshot{
			SnapshotID:      "snap-upbit-1",
			FirstReceivedAt: time.Date(2026, 12, 11, 0, 0, 1, 0, time.UTC),
			PublishedAt:     time.Date(2026, 12, 11, 0, 0, 2, 0, time.UTC),
			Rankings: autotrader.UpbitRankings{
				Gainers:     []autotrader.UpbitRankingRow{upbitRow("KRW-BTC", "비트코인", "123000000", "0.0123", "98765432100")},
				Losers:      []autotrader.UpbitRankingRow{upbitRow("KRW-XRP", "리플", "0.5", "-0.0250", "1000")},
				TradedValue: []autotrader.UpbitRankingRow{upbitRow("KRW-ETH", "이더리움", "5000000", "0.0010", "2000000000")},
			},
		},
		temps: autotrader.CoinTemperatures{SchemaVersion: "crypto-market-temperature/v1", Sessions: []autotrader.CoinTemperatureSession{
			{SessionDate: "2026-12-10", Composite: "37.7", LongTrend: "50.0", ShortTrend: "30.0", RisingShare: "40.0", NearHigh: "20.0", OverheatMinusOversold: "5.0"},
			{SessionDate: "2026-12-11", Composite: "41.2", LongTrend: "55.5", ShortTrend: "40.0", RisingShare: "", NearHigh: "30.0", OverheatMinusOversold: "12.5"},
			{SessionDate: "2026-12-12", Composite: "99.9"},
		}},
		signals: autotrader.CoinSignals{SchemaVersion: "coin-signals/v1", SessionDate: "2026-12-11", Total: 1, Signals: []autotrader.CoinSignal{
			{Symbol: "KRW-ETH", Name: "이더리움", Exchange: "UPBIT", Signal: "high52", Stage: "near", FirstCapturedAt: "2026-12-11T00:10:00+00:00"},
		}},
		compare: map[string]autotrader.KRBenchmarkComparison{
			"quantus_signals": {
				Provider: "quantus_signals", Preset: "vol", SessionDate: "2026-12-11", Market: "coin",
				BenchmarkRunID: "bench-q", BenchmarkStatus: "complete", BenchmarkTotal: &ten, BenchmarkObserved: 12,
				BenchmarkComparable: &ten, OursRunID: strPtr("ours-1"), Status: "complete", OverlapAll: &zero,
				OursOnly: []string{"KRW-XRP"},
				TheirsOnly: []struct {
					Symbol string  `json:"symbol"`
					Reason *string `json:"reason"`
				}{{Symbol: "KRW-SOL"}},
			},
			"tradingview_screener": {
				Provider: "tradingview_screener", Preset: "vol", SessionDate: "2026-12-11", Market: "coin",
				BenchmarkRunID: "bench-t", BenchmarkStatus: "complete", BenchmarkObserved: 5, Status: "complete",
			},
		},
		compareErr: map[string]error{},
	}
}

func upbitRow(market, name, price, change, value string) autotrader.UpbitRankingRow {
	return autotrader.UpbitRankingRow{
		Market: market, KoreanName: name, TradePrice: jsonNumber(price), SignedChangeRate: jsonNumber(change),
		AccTradePrice24h: jsonNumber(value), ProviderTime: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
		FirstReceivedAt: time.Date(2026, 12, 11, 0, 0, 1, 0, time.UTC),
	}
}

func strPtr(value string) *string { return &value }

func jsonNumber(value string) json.Number { return json.Number(value) }

func TestUpbitTabRendersCoinPanelsForTheSettledSession(t *testing.T) {
	api := upbitFixture(t)
	api.signals.Total = 3
	h, err := New(&fixture{}, WithUpbitResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	body := html.UnescapeString(request(t, h, http.MethodGet, "/movers?market=upbit&coin_preset=vol", false, http.StatusOK))
	requireText(t, body,
		"업비트 순위 가져오기", "요청하면 업비트 순위를 표시합니다.",
		"코인 시장 온도", "기준일 2026-12-11", "전일 2026-12-10", "최신 2026-12-11",
		"종합 온도", "장기 추세", "단기 추세", "상승 비율", "52주 고점 근접", "과열−과매도",
		"41.2", "37.7", "+3.5", "55.5",
		"코인 확정 신호", "KRW-ETH", "이더리움", "52주 신고가", "신고가 근접", "업비트",
		"퀀터스 COIN 신호", "TradingView 코인 스크리너",
		"퀀터스 COIN 종가 날짜 기준", "실시간 근사 · 직전 종료 UTC 일봉 기준",
		"업비트 KRW 비교 가능 관측 10종목", "상위 10개 중복", "KRW-XRP", "KRW-SOL",
		"확정 신호 3건 · 앞 1건만 표시",
		"토스는 코인 미지원",
	)
	rejectText(t, body, "업비트 코인별 시세 스냅샷", `data-missing-source="movers"`, "오늘 움직임은 국내부터 제공합니다", "99.9")
	if api.tempRange != "2026-12-04..2026-12-11" {
		t.Fatalf("temperature range = %q, want the 7 days up to the settled session", api.tempRange)
	}
	if api.signalDay != "2026-12-11" {
		t.Fatalf("signal session = %q, want 2026-12-11", api.signalDay)
	}
	want := []string{"quantus_signals:vol:2026-12-11", "tradingview_screener:vol:2026-12-11"}
	if strings.Join(api.compared, "|") != strings.Join(want, "|") {
		t.Fatalf("benchmark calls = %v, want %v (Toss has no coin capture and is never asked)", api.compared, want)
	}
	fallback := request(t, h, http.MethodGet, "/movers?market=upbit&coin_preset=bogus", false, http.StatusOK)
	if !strings.Contains(fallback, `value="high52" selected`) {
		t.Fatal("unknown coin preset did not fall back to 52주 신고가")
	}
	request(t, h, http.MethodGet, "/movers?market=upbit", true, http.StatusNotFound)
}

func TestUpbitSnapshotButtonRanksRowsWithProviderAndReceiptTimes(t *testing.T) {
	api := upbitFixture(t)
	h, err := New(&fixture{}, WithUpbitResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	post := httptest.NewRequest(http.MethodPost, "/movers/upbit-snapshot", nil)
	post.Host = "example.com"
	post.Header.Set("Origin", "http://example.com")
	response := httptest.NewRecorder()
	h.ServeHTTP(response, post)
	if response.Code != http.StatusOK {
		t.Fatalf("snapshot status = %d: %s", response.Code, response.Body.String())
	}
	panel := html.UnescapeString(response.Body.String())
	requireText(t, panel,
		"상승률 상위", "하락률 상위", "거래대금 상위",
		"비트코인", "KRW-BTC", "123,000,000원", "+1.23%", "98,765,432,100원",
		"리플", "0.5원", "-2.50%",
		"발행 2026-12-11 09:00:02 KST", "우리 수신 2026-12-11 09:00:01 KST",
		"2026-12-11 09:00:00 KST",
		"종목별 상위 20개",
	)
	if api.snapshotLimit != upbitSnapshotLimit {
		t.Fatalf("snapshot limit = %d, want %d", api.snapshotLimit, upbitSnapshotLimit)
	}

	foreign := httptest.NewRequest(http.MethodPost, "/movers/upbit-snapshot", nil)
	foreign.Host = "example.com"
	foreign.Header.Set("Origin", "http://evil.example")
	refused := httptest.NewRecorder()
	h.ServeHTTP(refused, foreign)
	if refused.Code != http.StatusForbidden {
		t.Fatalf("foreign origin status = %d, want 403", refused.Code)
	}
}

func TestUpbitSnapshotFailureAndEmptyRankingsStayInKorean(t *testing.T) {
	api := upbitFixture(t)
	api.snapshotErr = &autotrader.CallError{Status: http.StatusServiceUnavailable}
	h, err := New(&fixture{}, WithUpbitResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	post := func() string {
		req := httptest.NewRequest(http.MethodPost, "/movers/upbit-snapshot", nil)
		req.Host = "example.com"
		req.Header.Set("Origin", "http://example.com")
		response := httptest.NewRecorder()
		h.ServeHTTP(response, req)
		return response.Body.String()
	}
	requireText(t, post(), "업비트 순위를 가져오지 못했습니다. 잠시 후 다시 시도해 주세요.")
	rejectText(t, post(), "data-rank-sort", "<table")

	api.snapshotErr = nil
	api.snapshot.Rankings.Gainers, api.snapshot.Rankings.Losers, api.snapshot.Rankings.TradedValue = nil, nil, nil
	requireText(t, post(), "업비트 스냅샷에 표시할 종목이 없습니다.")
}

func TestUpbitCoinReadFailuresDegradeOnlyTheirPanel(t *testing.T) {
	api := upbitFixture(t)
	api.tempErr = &autotrader.CallError{Status: http.StatusBadGateway}
	api.signalErr = &autotrader.CallError{Status: http.StatusBadGateway}
	api.compareErr["quantus_signals"] = &autotrader.CallError{Status: http.StatusNotFound}
	h, err := New(&fixture{}, WithUpbitResearch(api))
	if err != nil {
		t.Fatal(err)
	}
	body := html.UnescapeString(request(t, h, http.MethodGet, "/movers?market=upbit", false, http.StatusOK))
	requireText(t, body,
		"코인 시장 온도 자료를 불러오지 못했습니다.",
		"코인 확정 신호 자료를 불러오지 못했습니다.",
		"해당 세션의 벤치마크 결과가 아직 없습니다.",
		"TradingView 코인 스크리너",
		"토스는 코인 미지원",
	)
	rejectText(t, body, "저장된 코인 시장 온도가 없습니다.", "선택한 기준 세션에 저장된 확정 신호가 없습니다.")

	api.tempErr, api.signalErr = nil, nil
	api.temps = autotrader.CoinTemperatures{SchemaVersion: "crypto-market-temperature/v1", Sessions: nil}
	api.signals.Signals = nil
	api.compareErr = map[string]error{
		"quantus_signals":      &autotrader.CallError{Status: http.StatusConflict, Reason: "session_mismatch"},
		"tradingview_screener": &autotrader.CallError{Status: http.StatusConflict},
	}
	body = html.UnescapeString(request(t, h, http.MethodGet, "/movers?market=upbit", false, http.StatusOK))
	requireText(t, body,
		"저장된 코인 시장 온도가 없습니다.",
		"선택한 기준 세션에 저장된 확정 신호가 없습니다.",
		"세션 불일치로 비교할 수 없습니다.",
		"장중 수집 또는 세션 확인 불가로 비교할 수 없습니다.",
	)
}

func TestCoinSessionIsTheLastSettledUTCDay(t *testing.T) {
	kst := time.FixedZone("KST", 9*60*60)
	for _, tt := range []struct {
		name string
		now  time.Time
		want string
	}{
		{"UTC afternoon", time.Date(2026, 12, 11, 15, 30, 0, 0, time.UTC), "2026-12-10"},
		{"KST early morning is still the previous UTC day", time.Date(2026, 12, 12, 0, 30, 0, 0, kst), "2026-12-10"},
		{"after UTC midnight", time.Date(2026, 12, 12, 0, 1, 0, 0, time.UTC), "2026-12-11"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := coinSessionDay(tt.now); got != tt.want {
				t.Fatalf("coinSessionDay(%v) = %q, want %q", tt.now, got, tt.want)
			}
		})
	}
}
