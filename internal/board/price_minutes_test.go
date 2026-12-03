package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type storedBarsFunc func(context.Context, *at.GetBarsParams) (at.Result, error)

func (f storedBarsFunc) GetBars(ctx context.Context, params *at.GetBarsParams) (at.Result, error) {
	return f(ctx, params)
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
	requireText(t, page, "hx-trigger=\"load\"", "/symbol/prices?")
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
	requireText(t, partial, "부분 수신", "164600", "남은 범위", "queued", "minute-1", "KRX_REGULAR", "KIS", "14:01:01", "14:12:02")
	complete := refresh()
	requireText(t, complete, "조회 범위 완료", "164600")
	rejectText(t, complete, "남은 범위", "queued")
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
	requireText(t, page, "010120", "저장 점수 없음", "hx-trigger=\"load\"", "hx-post=\"/symbol/prices?")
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
	requireText(t, w.Body.String(), "612000", "611000", "KRX_REGULAR", "KIS", "14:12:02")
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
			{Time: run.CutoffAt.Add(-2 * time.Minute), FirstReceivedAt: &run.CutoffAt, ClosePrice: ptrString("164600")},
			{Time: run.CutoffAt.Add(-time.Minute), FirstReceivedAt: &run.StoredAt, ClosePrice: ptrString("164700")},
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
	requireText(t, body, "&#43;75.4점", "164600", "사후 복원 · 점수 미반영</h3><ul>\n<li>164700", "수신 시각 미확인 1개")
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
