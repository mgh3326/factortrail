package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/collectionusage"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type storedBarsFunc func(context.Context, *at.GetBarsParams) (at.Result, error)

func (f storedBarsFunc) GetBars(ctx context.Context, params *at.GetBarsParams) (at.Result, error) {
	return f(ctx, params)
}

func postLatestContext(t *testing.T, handler http.Handler, path string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.Header.Set("Origin", "http://"+r.Host)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestStoredMinuteBoardReadRecordsCollectionHit(t *testing.T) {
	usage := collectionusage.New()
	reader := storedBarsFunc(func(context.Context, *at.GetBarsParams) (at.Result, error) {
		return at.Result{"data": []any{}}, nil
	})
	server := server{storedMinutes: reader, collectionUsage: usage}
	view := server.symbolPrices(context.Background(), selection{Market: "kr"}, testRun("kr"), "005930", url.Values{"price_mode": []string{"retro"}})
	if view.Stored == nil {
		t.Fatalf("stored minutes were not returned: %+v", view)
	}
	if _, ok := usage.LastUsed("board", "research.kr_candles_1m"); !ok {
		t.Fatal("successful stored-minute board read did not record the table hit")
	}
}

func TestLatestSymbolPricesRenderRSIFromLatestAndStoredBars(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	now := base.Add(75 * time.Minute)
	closes := make([]float64, 15)
	for i := range closes {
		closes[i] = float64(i + 1)
	}
	closes[14] = 13
	var minuteJSON strings.Builder
	for i := 45; i < 75; i++ {
		if minuteJSON.Len() > 0 {
			minuteJSON.WriteByte(',')
		}
		barAt := base.Add(time.Duration(i) * time.Minute)
		fmt.Fprintf(&minuteJSON, `{"source":"KIS","market_time":%q,"close":%g}`, barAt.Format(time.RFC3339), closes[i/5])
	}
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprintf(w, `{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"read_at":%q,"quote":{"status":"ok"},"minute_read":{"status":"ok","state":"complete","bars":[%s]},"provider_calls":1}`, now.Format(time.RFC3339), minuteJSON.String())
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	var stored []MinuteBar
	for i := 0; i < 45; i++ {
		stored = append(stored, MinuteBar{At: base.Add(time.Duration(i) * time.Minute), Venue: "KRX", Session: "KRX_REGULAR", Close: closes[i/5]})
	}
	sessions := fixedMinuteSessions{{Venue: "KRX", Session: "KRX_REGULAR", Start: time.Date(2026, 12, 2, 9, 0, 0, 0, kst), End: time.Date(2026, 12, 2, 15, 30, 0, 0, kst)}}
	handler, err := newHandlerWithCalendarAndDataUse(&fixture{}, nil, nil, fixedMinuteBars(stored), nil, sessions, time.Second, time.Second, WithPriceMinutes(client, sessions, nil))
	if err != nil {
		t.Fatal(err)
	}
	oldNow := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = oldNow })
	status, body := postLatestContext(t, handler, "/symbol/prices?market=kr&symbol=005930")
	if status != http.StatusOK {
		t.Fatalf("latest price response = %d: %s", status, body)
	}
	if !strings.Contains(body, "KIS &#43; 저장 분봉") {
		t.Fatalf("latest RSI provenance missing: %s", body)
	}
	requireText(t, body, "분봉 RSI-14", "Wilder", "calculate_rsi_series", "RSI 1m", "RSI 5m", "88.94", "KRX", "KRX_REGULAR", "2026-12-02 11:14:00 KST")
	if calls.Load() != 1 {
		t.Fatalf("latest endpoint calls = %d, want one", calls.Load())
	}
}

func TestLatestSymbolPricesRenderPendingRSICount(t *testing.T) {
	base := time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)
	now := base.Add(14 * time.Minute)
	var minuteJSON strings.Builder
	for i := 0; i < 14; i++ {
		if minuteJSON.Len() > 0 {
			minuteJSON.WriteByte(',')
		}
		barAt := base.Add(time.Duration(i) * time.Minute)
		fmt.Fprintf(&minuteJSON, `{"source":"KIS","market_time":%q,"close":%d}`, barAt.Format(time.RFC3339), 100+i)
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"read_at":%q,"quote":{"status":"ok"},"minute_read":{"status":"ok","state":"complete","bars":[%s]},"provider_calls":0}`, now.Format(time.RFC3339), minuteJSON.String())
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	sessions := fixedMinuteSessions{{Venue: "KRX", Session: "KRX_REGULAR", Start: time.Date(2026, 12, 2, 9, 0, 0, 0, kst), End: time.Date(2026, 12, 2, 15, 30, 0, 0, kst)}}
	handler, err := newHandlerWithCalendarAndDataUse(&fixture{}, nil, nil, nil, nil, sessions, time.Second, time.Second, WithPriceMinutes(client, sessions, nil))
	if err != nil {
		t.Fatal(err)
	}
	oldNow := nowFunc
	nowFunc = func() time.Time { return now }
	t.Cleanup(func() { nowFunc = oldNow })
	status, body := postLatestContext(t, handler, "/symbol/prices?market=kr&symbol=005930")
	if status != http.StatusOK {
		t.Fatalf("latest price response = %d: %s", status, body)
	}
	requireText(t, body, "계산 대기 (14/15)", "계산 대기 (2/15)", "KIS", "KRX_REGULAR")
}

func researchPart(body, title string) string {
	titleAt := strings.Index(body, "<h3>"+title+"</h3>")
	if titleAt < 0 {
		return ""
	}
	start := strings.LastIndex(body[:titleAt], `<section class="research-context-part"`)
	if start < 0 {
		return ""
	}
	end := strings.Index(body[titleAt:], "</section>")
	if end < 0 {
		return ""
	}
	return body[start : titleAt+end+len("</section>")]
}

func TestLatestContextRendersPartMetadataDARTAndLegacyFlowAfterSlowResponse(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/trading/api/research-minutes/latest-context" || r.URL.Query().Get("market") != "us" || r.URL.Query().Get("symbol") != "AAPL" {
			t.Errorf("unexpected latest-context request %s", r.URL.String())
		}
		time.Sleep(3100 * time.Millisecond)
		fmt.Fprint(w, `{"market":"us","symbol":"AAPL","read_at":"2026-12-04T01:00:00Z","news":{"status":"ok","source":["Finnhub","stored_news"],"basis_time":"2026-12-04T00:30:00Z","items":[{"title":"Apple report","source":"Finnhub","published_at":"2026-12-04T00:30:00Z","first_received_at":"2026-12-04T00:40:00Z"}]},"disclosures":{"status":"ok","source":"DART","basis_time":"2026-12-04T00:45:00Z","items":[{"report_nm":"주요사항보고서","date":"2026-12-04","rcp_no":"20261204999999"}]},"calendar_events":{"status":"confirmed_none","source":"market_events","basis_time":"2026-12-04T00:50:00Z","items":[]},"investor_flows":{"status":"ok","source":"investor flows","basis_time":"2026-12-04T00:55:00Z","items":[{"kind":"symbol_flow_source","source":"toss_investor_rankings","title":"시장 투자자 순위","data":{"rank":1}},{"kind":"symbol_flow_source","scope":"symbol","source":"KOFIA","data":{"amount":"10"}}]},"provider_calls":3}`)
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(&fixture{}, WithPriceMinutes(client, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	status, body := postLatestContext(t, handler, "/symbol/context?market=us&symbol=aapl")
	if status != http.StatusOK {
		t.Fatalf("context response = %d: %s", status, body)
	}
	if elapsed := time.Since(started); elapsed < 3*time.Second {
		t.Fatalf("latest-context returned after %s, before the delayed provider response", elapsed)
	}
	requireText(t, body, "Finnhub · stored_news", "기준 시각 2026-12-04 09:30", "조회 시각 2026-12-04 10:00", "Apple report", "주요사항보고서", "20261204999999", "조회 완료, 자료 없음", "KOFIA")
	rejectText(t, body, "시장 투자자 순위", `"rank":1`)
	if calls.Load() != 1 {
		t.Fatalf("latest-context calls = %d, want 1", calls.Load())
	}
}

func TestLatestContextFailureCooldownDeduplicatesDelayedOpenButManualRefreshRetries(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(&fixture{}, WithPriceMinutes(client, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/symbol/context?market=kr&symbol=010120", "/symbol/context?market=kr&symbol=010120"} {
		status, body := postLatestContext(t, handler, path)
		if status != http.StatusOK {
			t.Fatalf("cold read response = %d: %s", status, body)
		}
		requireText(t, body, "조회 실패·미확인")
	}
	if calls.Load() != 1 {
		t.Fatalf("delayed cold open made %d upstream calls, want one", calls.Load())
	}
	status, body := postLatestContext(t, handler, "/symbol/context?market=kr&symbol=010120&refresh=true")
	if status != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("explicit retry status/calls = %d/%d: %s", status, calls.Load(), body)
	}
}

func TestLatestContextRefreshRetainsUsablePartsAndDoesNotStaleEmptyParts(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch calls.Add(1) {
		case 1:
			fmt.Fprint(w, `{"market":"us","symbol":"AAPL","read_at":"2026-12-04T01:00:00Z","news":{"status":"ok","source":"Finnhub","basis_time":"2026-12-04T00:30:00Z","items":[{"title":"saved headline"}]},"disclosures":{"status":"unsupported","source":"DART","items":[]},"calendar_events":{"status":"not_confirmed","items":[]},"investor_flows":{"status":"not_confirmed","items":[]},"provider_calls":1}`)
		case 2:
			fmt.Fprint(w, `{"market":"us","symbol":"AAPL","read_at":"2026-12-04T01:05:00Z","news":{"status":"not_confirmed","items":[]},"disclosures":{"status":"unsupported","source":"DART","items":[]},"calendar_events":{"status":"not_confirmed","items":[]},"investor_flows":{"status":"stale","items":[{"kind":"symbol_flow_source","source":"toss_investor_rankings","data":{"rank":1}}]},"provider_calls":0}`)
		default:
			fmt.Fprint(w, `{"market":"us","symbol":"AAPL","read_at":"2026-12-04T01:10:00Z","news":{"status":"confirmed_none","source":"Finnhub","basis_time":"2026-12-04T01:10:00Z","items":[]},"disclosures":{"status":"unsupported","source":"DART","items":[]},"calendar_events":{"status":"not_confirmed","items":[]},"investor_flows":{"status":"not_confirmed","items":[]},"provider_calls":0}`)
		}
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(&fixture{}, WithPriceMinutes(client, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	_, first := postLatestContext(t, handler, "/symbol/context?market=us&symbol=AAPL")
	requireText(t, first, "saved headline")
	_, second := postLatestContext(t, handler, "/symbol/context?market=us&symbol=AAPL&refresh=true")
	requireText(t, second, "마지막 저장값", "saved headline", `data-state="unsupported"`, `data-state="not_confirmed"`)
	requireText(t, researchPart(second, "뉴스"), `data-state="stale"`, "마지막 저장값", "saved headline")
	requireText(t, researchPart(second, "종목 투자자 수급"), `data-state="not_confirmed"`)
	rejectText(t, researchPart(second, "종목 투자자 수급"), `data-state="stale"`, `rank`)
	requireText(t, researchPart(second, "일정"), "기준 시각 미확인", "조회 시각 2026-12-04 10:05")
	_, third := postLatestContext(t, handler, "/symbol/context?market=us&symbol=AAPL&refresh=true")
	requireText(t, third, "조회 완료, 자료 없음")
	rejectText(t, third, "saved headline")
	if calls.Load() != 3 {
		t.Fatalf("latest-context refreshes = %d, want 3", calls.Load())
	}
}

func TestSymbolLatestFirstOpenRefreshAndAuthFailure(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/trading/api/research-minutes/latest" || r.URL.Query().Get("venue") != "KRX" {
			t.Errorf("unexpected AT request %s", r.URL)
		}
		const prefix = `"key":{"market":"kr","symbol":"066570","venue":"KRX","session":"KRX_REGULAR"},"read_at":"2026-11-30T05:12:02Z",`
		const bar = `{"source":"KIS","market_time":"2026-11-30T05:00:00Z","first_received_at":"2026-11-30T05:01:01Z","close":"164600"}`
		switch calls.Add(1) {
		case 1:
			fmt.Fprintf(w, `{%s"quote":{"status":"ok"},"minute_read":{"status":"partial","bars":[%s],"state":"partial","remaining_start":"2026-11-30T05:01:00Z","remaining_end":"2026-11-30T05:08:00Z","request_id":"minute-1","request_state":"queued"},"provider_calls":1}`, prefix, bar)
		case 2:
			fmt.Fprintf(w, `{%s"quote":{"status":"ok"},"minute_read":{"status":"ok","bars":[%s],"state":"complete"},"provider_calls":0}`, prefix, bar)
		default:
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("kr")
	for i := 0; i < 25; i++ {
		run.Boards["buy"] = append(run.Boards["buy"], at.ScoringRow{Symbol: fmt.Sprintf("SYN%02d", i)})
	}
	run.Boards["buy"][0].Symbol = "066570"
	handler, err := New(&fixture{run: run}, WithPriceMinutes(client, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	request(t, handler, http.MethodGet, "/?market=kr&run="+run.ID, false, http.StatusOK)
	if calls.Load() != 0 {
		t.Fatal("board list called latest")
	}
	path := "/symbol?market=kr&run=" + run.ID + "&symbol=066570"
	page := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, page, "/symbol/prices?")
	rejectText(t, page, `hx-trigger="load"`)
	requireText(t, request(t, handler, http.MethodGet, path+"&detail=retro", false, http.StatusOK), `hx-trigger="load"`)
	request(t, handler, http.MethodHead, path, false, http.StatusOK)
	postPath := "/symbol/prices?market=kr&run=" + run.ID + "&symbol=066570"
	request(t, handler, http.MethodPost, postPath, false, http.StatusNotFound)
	if calls.Load() != 0 {
		t.Fatal("document GET, HEAD or originless POST called latest")
	}
	refresh := func() string {
		r := httptest.NewRequest(http.MethodPost, postPath, nil)
		r.Header.Set("Origin", "http://"+r.Host)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("refresh status %d: %s", w.Code, w.Body.String())
		}
		return w.Body.String()
	}
	partial := refresh()
	requireText(t, partial, "부분 수신", "164,600", "남은 범위", "queued", "minute-1", "KRX_REGULAR", "KIS", "14:01:01", "14:12:02")
	complete := refresh()
	requireText(t, complete, "조회 범위 완료", "164,600")
	rejectText(t, complete, "남은 범위", "queued")
	rejectText(t, complete, "분봉 RSI-14")
	authFailure := refresh()
	requireText(t, authFailure, "인증 실패")
	rejectText(t, authFailure, "데이터 없음 확인")
}

func TestRunlessLatestSymbolFirstEntryUsesLatestClient(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.URL.Path != "/trading/api/research-minutes/latest" || r.URL.Query().Get("symbol") != "010120" {
			t.Errorf("unexpected AT request %s", r.URL)
		}
		fmt.Fprint(w, `{"key":{"market":"kr","symbol":"010120","venue":"KRX","session":"KRX_REGULAR"},"read_at":"2026-11-30T05:12:02Z","quote":{"status":"ok","source":"KIS","market_time":"2026-11-30T05:11:00Z","first_received_at":"2026-11-30T05:11:02Z","price":"612000"},"minute_read":{"status":"ok","bars":[{"source":"KIS","market_time":"2026-11-30T05:10:00Z","first_received_at":"2026-11-30T05:10:02Z","close":"611000"}],"state":"complete"},"provider_calls":1}`)
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := New(&fixture{run: testRun("kr")}, WithPriceMinutes(client, nil, nil))
	if err != nil {
		t.Fatal(err)
	}
	page := request(t, handler, http.MethodGet, "/symbol?market=kr&symbol=010120", false, http.StatusOK)
	requireText(t, page, "010120", "저장 점수 없음", "hx-post=\"/symbol/prices?")
	if calls.Load() != 0 {
		t.Fatal("rendering a run-less detail page called latest before its first-entry request")
	}
	refresh := httptest.NewRequest(http.MethodPost, "/symbol/prices?market=kr&symbol=010120", nil)
	refresh.Header.Set("Origin", "http://"+refresh.Host)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, refresh)
	if w.Code != http.StatusOK {
		t.Fatalf("first-entry refresh status %d: %s", w.Code, w.Body.String())
	}
	requireText(t, w.Body.String(), "612,000", "611,000", "KRX_REGULAR", "KIS", "14:12:02")
	requireText(t, w.Body.String(), "hx-post=\"/symbol/prices?")
	if calls.Load() != 1 {
		t.Fatalf("latest calls = %d, want 1", calls.Load())
	}
	refresh.Header.Set("Origin", "http://"+refresh.Host)
	w = httptest.NewRecorder()
	handler.ServeHTTP(w, refresh)
	if w.Code != http.StatusOK || calls.Load() != 2 {
		t.Fatalf("explicit refresh status/calls = %d/%d, want 200/2: %s", w.Code, calls.Load(), w.Body.String())
	}
}

func TestSymbolRetrospectiveCutoffAndReadError(t *testing.T) {
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "066570", BuyStrength: "377/500"}}
	var fail bool
	stored := storedBarsFunc(func(_ context.Context, params *at.GetBarsParams) (at.Result, error) {
		if fail {
			return at.Result{"data": []at.BarRow{}, "unknowns": []map[string]string{{"field": "data", "reason": "upstream_error"}}}, nil
		}
		if params.Symbol != "066570" || params.Tf != "1m" || params.From.String() != "2026-11-30" {
			t.Fatalf("unexpected params %+v", params)
		}
		return at.Result{"data": []at.BarRow{
			{Time: run.CutoffAt.Add(-2 * time.Minute), FirstReceivedAt: &run.CutoffAt, ClosePrice: ptrString("164600.0"), Currency: "KRW", Venue: ptrString("NTX")},
			{Time: run.CutoffAt.Add(-time.Minute), FirstReceivedAt: &run.StoredAt, ClosePrice: ptrString("164700.0")},
			{Time: run.CutoffAt, FirstReceivedAt: &run.StoredAt, ClosePrice: ptrString("164800")},
			{Time: run.CutoffAt.Add(-3 * time.Minute), ClosePrice: ptrString("164900")},
		}}, nil
	})
	run.StoredAt = run.CutoffAt.Add(2 * time.Minute)
	handler, err := New(&fixture{run: run}, WithPriceMinutes(nil, nil, stored))
	if err != nil {
		t.Fatal(err)
	}
	path := "/symbol?market=kr&run=" + run.ID + "&symbol=066570&price_mode=retro"
	body := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, body, "&#43;75.4점", "164,600 · NTX", "사후 복원 · 점수 미반영</h3><ul>\n<li>164,700 · 거래소 미확인", "수신 시각 미확인 1개")
	if got := run.Boards["buy"][0].BuyStrength; got != "377/500" {
		t.Fatalf("stored score changed after retrospective view: %q", got)
	}
	rejectText(t, body, "164800", "164900")
	fail = true
	body = request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, body, "제공처 오류")
	rejectText(t, body, "컷오프 전 수신이 확인된 분봉 없음")
}

func ptrString(value string) *string { return &value }

func TestUSCutoffUsesKSTDatesAndContinuesStoredPages(t *testing.T) {
	run := testRun("us")
	run.CutoffAt = time.Date(2026, 12, 2, 11, 0, 0, 0, etLoc)
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "AAPL"}}
	stored := storedBarsFunc(func(_ context.Context, params *at.GetBarsParams) (at.Result, error) {
		if params.From.String() != "2026-12-02" || params.To.String() != "2026-12-03" {
			t.Errorf("KST query range = %s to %s", params.From, params.To)
		}
		if params.Cursor == nil {
			beforeSession := time.Date(2026, 12, 1, 19, 59, 0, 0, etLoc)
			return at.Result{"data": []at.BarRow{
				{Time: beforeSession, FirstReceivedAt: &run.CutoffAt, ClosePrice: ptrString("111.11")},
			}, "next_cursor": "more:bars"}, nil
		}
		if *params.Cursor != "more:bars" {
			t.Errorf("cursor=%q", *params.Cursor)
		}
		return at.Result{"data": []at.BarRow{
			{Time: run.CutoffAt.Add(-time.Minute), FirstReceivedAt: &run.CutoffAt, ClosePrice: ptrString("222.22")},
		}}, nil
	})
	handler, err := New(&fixture{run: run}, WithPriceMinutes(nil, nil, stored))
	if err != nil {
		t.Fatal(err)
	}
	path := "/symbol?market=us&run=" + run.ID + "&symbol=AAPL&price_mode=retro"
	body := request(t, handler, http.MethodGet, path, false, http.StatusOK)
	requireText(t, body, "price_cursor=more%3Abars", "다음 분봉")
	rejectText(t, body, "111.11")
	body = request(t, handler, http.MethodGet, path+"&price_cursor=more%3Abars", false, http.StatusOK)
	requireText(t, body, "222.22")
}
