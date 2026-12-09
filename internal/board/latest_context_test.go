package board

import (
	"context"
	"errors"
	"fmt"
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
		News:        at.LatestContextPart{Status: "ok", Source: []any{"Naver", "연합"}, BasisTime: "2026-12-04T00:30:00Z", Items: []map[string]any{{"source": "Naver", "title": "LS ELECTRIC 실적", "basis_time": "2026-12-04T00:30:00Z", "first_received_at": "2026-12-04T00:40:00Z"}}},
		Disclosures: at.LatestContextPart{Status: "ok", Source: "DART", BasisTime: "2026-12-04T00:50:00Z", Items: []map[string]any{{"report_nm": "주요사항보고서", "date": "2026-12-04", "rcp_no": "20261204999999"}}},
		Calendar:    at.LatestContextPart{Status: "confirmed_none", Source: []any{"market_events", "DART"}, BasisTime: "2026-12-04T00:50:00Z"},
		InvestorFlows: at.LatestContextPart{Status: "ok", Items: []map[string]any{
			{"kind": "daily_investor_group", "scope": "market", "market_group": "foreign"},
			{"kind": "symbol_flow_source", "source": "toss_investor_rankings", "title": "시장 투자자 순위", "data": "market ranking"},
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
	requireText(t, page, `id="research-context"`, "리서치 자료 새로고침", "출처 AT latest-context")
	if calls.Load() != 0 {
		t.Fatalf("page GET made %d latest-context calls", calls.Load())
	}
	fragment := contextRequest(t, h, "/symbol/context?market=kr&symbol=010120&cutoff=2026-11-30T05%3A10%3A00Z")
	requireText(t, fragment, "조회 완료", "조회 완료, 자료 없음", "Naver · 연합", "시장 kr", "기준 시각 2026-12-04", "조회 시각 2026-12-04", "최초 수신", "KOFIA", "주요사항보고서", "20261204999999", "사후 복원")
	rejectText(t, fragment, "foreign", "시장 투자자 순위", "market ranking")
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
			if _, err := cache.read(context.Background(), "kr", "010120", false); err != nil {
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
	if _, err := cache.read(context.Background(), "kr", "010120", true); err == nil {
		t.Fatal("manual refresh unexpectedly succeeded")
	}
	value, ok, due := cache.cached("kr", "010120")
	if !ok || due || value.context.News.Items[0]["title"] != "LS ELECTRIC 실적" {
		t.Fatalf("failed refresh did not retain fresh attempt and stale content: ok=%v due=%v value=%+v", ok, due, value)
	}
	parts := contextParts(value, time.Time{}, cache.now())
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
	cache.mu.Lock()
	previousNow := cache.now()
	cache.now = func() time.Time { return previousNow.Add(6 * time.Minute) }
	cache.mu.Unlock()
	first := request(t, h, http.MethodGet, "/symbol?market=kr&run="+run.ID+"&symbol=010120", false, http.StatusOK)
	rejectText(t, first, `hx-trigger="load"`)
	page := request(t, h, http.MethodGet, "/symbol?detail=retro&market=kr&run="+run.ID+"&symbol=010120", false, http.StatusOK)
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

func TestLatestContextCacheEvictsLeastRecentlyUsedAndExpiresRetainedEntries(t *testing.T) {
	reader := latestContextFunc(func(_ context.Context, market, symbol string) (at.LatestResearchContext, error) {
		return at.LatestResearchContext{
			Market: market, Symbol: symbol,
			News: at.LatestContextPart{Status: "not_confirmed"},
		}, nil
	})
	cache := newLatestContextCache(reader)
	base := time.Date(2026, 12, 4, 1, 0, 0, 0, time.UTC)
	now := base
	cache.now = func() time.Time { return now }
	for i := 0; i < 256; i++ {
		symbol := fmt.Sprintf("S%04d", i)
		if _, err := cache.read(context.Background(), "us", symbol, false); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Second)
	}
	if _, ok, _ := cache.cached("us", "S0000"); !ok {
		t.Fatal("oldest entry was unexpectedly absent before refresh")
	}
	now = now.Add(time.Second)
	if _, err := cache.read(context.Background(), "us", "S0256", false); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if _, ok, _ := cache.cached("us", "S0000"); !ok {
		t.Fatal("most recently used entry was evicted")
	}
	if _, ok, _ := cache.cached("us", "S0001"); ok {
		t.Fatal("least recently used entry was retained over newer entries")
	}
	if _, ok, _ := cache.cached("us", "S0256"); !ok {
		t.Fatal("newest entry was evicted")
	}
	now = now.Add(16 * time.Minute)
	if _, ok, _ := cache.cached("us", "S0000"); ok {
		t.Fatal("entry remained cached beyond the configured retention period")
	}
}

func TestLatestContextCacheSnapshotsDoNotSharePartReceiptMap(t *testing.T) {
	reader := latestContextFunc(func(_ context.Context, market, symbol string) (at.LatestResearchContext, error) {
		return sampleLatestContext(), nil
	})
	cache := newLatestContextCache(reader)
	if _, err := cache.read(context.Background(), "kr", "010120", false); err != nil {
		t.Fatal(err)
	}
	snapshot, ok, _ := cache.cached("kr", "010120")
	if !ok {
		t.Fatal("cached snapshot is missing")
	}
	snapshot.partReceived["news"] = time.Time{}
	retained, ok, _ := cache.cached("kr", "010120")
	if !ok || retained.partReceived["news"].IsZero() {
		t.Fatal("caller mutation changed the cache's per-part receipt map")
	}
	readSnapshot, err := cache.read(context.Background(), "kr", "010120", false)
	if err != nil {
		t.Fatal(err)
	}
	readSnapshot.partReceived["news"] = time.Time{}
	retained, ok, _ = cache.cached("kr", "010120")
	if !ok || retained.partReceived["news"].IsZero() {
		t.Fatal("read result mutation changed the cache's per-part receipt map")
	}
}

func TestLatestContextFastReadsCloneReceiptMapBeforeConcurrentRefresh(t *testing.T) {
	reader := latestContextFunc(func(_ context.Context, market, symbol string) (at.LatestResearchContext, error) {
		return sampleLatestContext(), nil
	})
	cache := newLatestContextCache(reader)
	if _, err := cache.read(context.Background(), "kr", "010120", false); err != nil {
		t.Fatal(err)
	}
	cache.mu.Lock()
	snapshot := cache.values[contextKey("kr", "010120")]
	for i := 0; i < 20000; i++ {
		snapshot.partReceived["synthetic-"+fmt.Sprint(i)] = cache.now()
	}
	cache.values[contextKey("kr", "010120")] = snapshot
	cache.mu.Unlock()

	start := make(chan struct{})
	var wg sync.WaitGroup
	for _, force := range []bool{false, true} {
		force := force
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 100; i++ {
				if _, err := cache.read(context.Background(), "kr", "010120", force); err != nil {
					t.Errorf("read (force=%v): %v", force, err)
					return
				}
			}
		}()
	}
	close(start)
	wg.Wait()
}
