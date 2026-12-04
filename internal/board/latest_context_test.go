package board

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

type latestContextFunc func(context.Context, string, string) (at.LatestResearchContext, error)

func (f latestContextFunc) LatestContext(ctx context.Context, market, symbol string) (at.LatestResearchContext, error) {
	return f(ctx, market, symbol)
}

func sampleLatestContext() at.LatestResearchContext {
	return at.LatestResearchContext{
		Market: "kr", Symbol: "010120", ReadAt: time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC),
		News:        at.LatestContextPart{Status: "ok", Items: []map[string]any{{"source": "Naver", "title": "LS ELECTRIC 실적", "basis_time": "2026-12-04T00:30:00Z", "first_received_at": "2026-12-04T00:40:00Z"}}},
		Disclosures: at.LatestContextPart{Status: "confirmed_none"},
		Calendar:    at.LatestContextPart{Status: "not_confirmed"},
		InvestorFlows: at.LatestContextPart{Status: "ok", Items: []map[string]any{
			{"kind": "daily_investor_group", "scope": "market", "market_group": "foreign"},
			{"kind": "symbol_flow_source", "scope": "symbol", "source": "KOFIA", "basis_time": "2026-12-04T00:45:00Z", "data": "symbol flow"},
		}},
	}
}

func contextRequest(t *testing.T, handler http.Handler, path string) string {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, path, nil)
	r.Header.Set("Origin", "http://"+r.Host)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("context POST %s = %d: %s", path, w.Code, w.Body.String())
	}
	return w.Body.String()
}

func TestSymbolDetailLoadsLatestContextOnceAndShowsScopedProvenance(t *testing.T) {
	var calls atomic.Int32
	reader := latestContextFunc(func(context.Context, string, string) (at.LatestResearchContext, error) {
		calls.Add(1)
		return sampleLatestContext(), nil
	})
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "010120", Name: "LS ELECTRIC"}}
	h, err := New(&fixture{run: run}, WithLatestContext(reader))
	if err != nil {
		t.Fatal(err)
	}
	pagePath := "/symbol?market=kr&run=" + run.ID + "&symbol=010120"
	page := request(t, h, http.MethodGet, pagePath, false, http.StatusOK)
	requireText(t, page, `id="research-context"`, `hx-trigger="load"`, "출처 AT latest-context")
	if calls.Load() != 0 {
		t.Fatalf("page GET made %d latest-context calls", calls.Load())
	}
	fragment := contextRequest(t, h, "/symbol/context?market=kr&symbol=010120&cutoff=2026-11-30T05%3A10%3A00Z")
	requireText(t, fragment, "조회 완료", "조회 완료, 자료 없음", "조회 실패·미확인", "Naver", "시장 kr", "기준 시각 2026-12-04", "최초 수신", "KOFIA", "사후 복원")
	rejectText(t, fragment, "foreign")
	if calls.Load() != 1 {
		t.Fatalf("first detail open made %d calls, want 1", calls.Load())
	}
	page = request(t, h, http.MethodGet, pagePath, false, http.StatusOK)
	if calls.Load() != 1 {
		t.Fatalf("fresh reopen made %d calls, want 1 total", calls.Load())
	}
	if strings.Contains(page, `id="research-context" class="panel research-context" aria-label="최신 종목 리서치 컨텍스트" hx-post=`) {
		t.Fatal("fresh context was marked for an automatic refresh")
	}
	contextRequest(t, h, "/symbol/context?market=kr&symbol=010120&refresh=true&cutoff=2026-11-30T05%3A10%3A00Z")
	if calls.Load() != 2 {
		t.Fatalf("manual refresh made %d calls, want 2 total", calls.Load())
	}
}

func TestLatestContextConcurrentOpensShareRequestAndFailureRendersStale(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	fail := false
	reader := latestContextFunc(func(context.Context, string, string) (at.LatestResearchContext, error) {
		if calls.Add(1) == 1 {
			time.Sleep(30 * time.Millisecond)
			return sampleLatestContext(), nil
		}
		mu.Lock()
		defer mu.Unlock()
		if fail {
			return at.LatestResearchContext{}, errors.New("provider failed")
		}
		return sampleLatestContext(), nil
	})
	cache := newLatestContextCache(reader)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := cache.read("kr", "010120", false); err != nil {
				t.Errorf("read: %v", err)
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("concurrent opens made %d calls, want 1", calls.Load())
	}
	mu.Lock()
	fail = true
	mu.Unlock()
	if _, err := cache.read("kr", "010120", true); err == nil {
		t.Fatal("manual refresh unexpectedly succeeded")
	}
	value, ok, stale := cache.cached("kr", "010120")
	if !ok || !stale || value.context.News.Items[0]["title"] != "LS ELECTRIC 실적" {
		t.Fatalf("failed refresh did not retain stale content: ok=%v stale=%v value=%+v", ok, stale, value)
	}
	parts := contextParts(value, time.Time{}, true)
	if parts[0].Status != "stale" || parts[0].Label != "마지막 저장값" {
		t.Fatalf("stale state = %+v", parts[0])
	}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "010120"}}
	h, err := New(&fixture{run: run}, WithLatestContext(reader), func(s *server) { s.contextCache = cache })
	if err != nil {
		t.Fatal(err)
	}
	fragment := contextRequest(t, h, "/symbol/context?market=kr&symbol=010120&refresh=true")
	requireText(t, fragment, "마지막 저장값", "LS ELECTRIC 실적", "data-state=\"stale\"")
	page := request(t, h, http.MethodGet, "/symbol?market=kr&run="+run.ID+"&symbol=010120", false, http.StatusOK)
	if !strings.Contains(page, `id="research-context" class="panel research-context" aria-label="최신 종목 리서치 컨텍스트" hx-post=`) {
		t.Fatal("stale context was not scheduled for a refresh on detail open")
	}
	fragment = contextRequest(t, h, "/symbol/context?market=kr&symbol=010120")
	requireText(t, fragment, "마지막 저장값")
	if calls.Load() != 4 {
		t.Fatalf("stale reopen call count = %d, want 4", calls.Load())
	}
}

func TestUnsupportedSymbolRefreshHasNoAction(t *testing.T) {
	run := testRun("binance")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "BTCUSDT"}}
	h, err := New(&fixture{run: run})
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/symbol?market=binance&run="+run.ID+"&symbol=BTCUSDT", false, http.StatusOK)
	requireText(t, body, "미지원", `data-state="unsupported"`)
	rejectText(t, body, `hx-post="/symbol/prices?`)
}
