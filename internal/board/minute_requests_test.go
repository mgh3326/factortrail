package board

import (
	"context"
	"encoding/json"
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

type noMinuteBars struct{}

func (noMinuteBars) ReadSessionMinutes(_ context.Context, _, _ string, _ time.Time) ([]MinuteBar, error) {
	return nil, nil
}

type fixedMinuteBars []MinuteBar

func (bars fixedMinuteBars) ReadSessionMinutes(context.Context, string, string, time.Time) ([]MinuteBar, error) {
	return []MinuteBar(bars), nil
}

type fixedMinuteSessions []MinuteSession

func (s fixedMinuteSessions) CurrentMinuteRequestSessions(context.Context, string, string, time.Time) ([]MinuteSession, error) {
	return s, nil
}

func regularKRSession() fixedMinuteSessions {
	return fixedMinuteSessions{{Venue: "KRX", Session: "KRX_REGULAR", Start: time.Date(2026, 12, 2, 9, 0, 0, 0, kst), End: time.Date(2026, 12, 2, 15, 30, 0, 0, kst)}}
}

type countedMinuteSessions struct {
	sessions []MinuteSession
	calls    atomic.Int32
}

func (s *countedMinuteSessions) CurrentMinuteRequestSessions(context.Context, string, string, time.Time) ([]MinuteSession, error) {
	s.calls.Add(1)
	return s.sessions, nil
}

func TestConcurrentSymbolLoadsSubmitOneMinuteRequest(t *testing.T) {
	previousNow := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, kst) }
	defer func() { nowFunc = previousNow }()
	var submissions atomic.Int32
	completed := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/trading/api/research-minutes/requests" {
			http.NotFound(w, r)
			return
		}
		if got := r.Header.Get("X-Research-Minutes-Ingest-Token"); got != "server-only-token" {
			t.Errorf("request token = %q", got)
		}
		var key at.MinuteRequestKey
		if err := json.NewDecoder(r.Body).Decode(&key); err != nil {
			t.Errorf("decode request: %v", err)
		}
		if key != (at.MinuteRequestKey{Market: "kr", Symbol: "005930", Venue: "KRX", Session: "KRX_REGULAR"}) {
			t.Errorf("request key = %+v", key)
		}
		submissions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"state":"queued","first_bar_time":null,"last_bar_time":null}`)
		select {
		case completed <- struct{}{}:
		default:
		}
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930"}}
	handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, noMinuteBars{}, client, regularKRSession(), time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	const loads = 10
	var wg sync.WaitGroup
	for i := 0; i < loads; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/live-rsi/request?market=kr&run="+runID+"&board=buy&symbol=005930", nil)
			req.Header.Set("Origin", "http://example.com")
			req.Host = "example.com"
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusNoContent {
				t.Errorf("symbol load = %d %s", w.Code, w.Body.String())
			}
		}()
	}
	wg.Wait()
	select {
	case <-completed:
	case <-time.After(2 * time.Second):
		t.Fatal("background minute request did not complete")
	}
	if got := submissions.Load(); got != 1 {
		t.Fatalf("outbound minute requests = %d, want 1 for %d concurrent loads", got, loads)
	}
}

func TestClosedSessionDoesNotSubmitMinuteRequest(t *testing.T) {
	previousNow := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 5, 10, 0, 0, 0, kst) }
	defer func() { nowFunc = previousNow }()
	var submissions atomic.Int32
	submitted := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		select {
		case submitted <- struct{}{}:
		default:
		}
		http.Error(w, "unexpected", http.StatusInternalServerError)
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930"}}
	handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, noMinuteBars{}, client, nil, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, handler, http.MethodGet, "/symbol?market=kr&run="+runID+"&symbol=005930", false, http.StatusOK)
	requireText(t, body, "오늘 분봉 없음")
	select {
	case <-submitted:
		t.Fatal("closed session submitted a minute request")
	case <-time.After(50 * time.Millisecond):
	}
	if got := submissions.Load(); got != 0 {
		t.Fatalf("outbound minute requests in closed session = %d, want 0", got)
	}
}

func TestStaleMinuteBarsSubmitGapRequest(t *testing.T) {
	previousNow := nowFunc
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	defer func() { nowFunc = previousNow }()
	var submissions atomic.Int32
	completed := make(chan struct{}, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		submissions.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"state":"queued","first_bar_time":null,"last_bar_time":null}`)
		select {
		case completed <- struct{}{}:
		default:
		}
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930"}}
	staleBar := MinuteBar{At: now.Add(-11 * time.Minute), ReceivedAt: now.Add(-10 * time.Minute), Venue: "KRX", Close: 100}
	handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, fixedMinuteBars{staleBar}, client, regularKRSession(), time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/live-rsi/request?market=kr&run="+runID+"&board=buy&symbol=005930", nil)
	req.Header.Set("Origin", "http://example.com")
	req.Host = "example.com"
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("request route status %d: %s", w.Code, w.Body.String())
	}
	select {
	case <-completed:
	case <-time.After(2 * time.Second):
		t.Fatal("stale-bar gap request did not complete")
	}
	if got := submissions.Load(); got != 1 {
		t.Fatalf("outbound requests for stale bars = %d, want 1", got)
	}
}

func TestEndpointMinuteStatesRenderOnLiveRSIFragment(t *testing.T) {
	previousNow := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, kst) }
	defer func() { nowFunc = previousNow }()
	for _, tc := range []struct{ state, want string }{
		{"queued", "수집 중 · 계산 대기 (0/15)"},
		{"collecting", "수집 중 · 계산 대기 (0/15)"},
		{"filled", "계산 대기 (0/15)"},
		{"unsupported", "미지원"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet {
					http.Error(w, "unexpected method", http.StatusMethodNotAllowed)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"state":%q,"first_bar_time":null,"last_bar_time":"2026-12-02T01:00:00Z"}`, tc.state)
			}))
			defer upstream.Close()
			client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
			if err != nil {
				t.Fatal(err)
			}
			status, err := client.Status(context.Background(), at.MinuteRequestKey{Market: "kr", Symbol: "005930", Venue: "KRX", Session: "KRX_REGULAR"})
			if err != nil || status.LastBarTime == nil || !status.LastBarTime.Equal(time.Date(2026, 12, 2, 1, 0, 0, 0, time.UTC)) {
				t.Fatalf("status decode = %+v, err=%v", status, err)
			}
			run := testRun("kr")
			run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930"}}
			handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, noMinuteBars{}, client, regularKRSession(), time.Second, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			body := request(t, handler, http.MethodGet, "/live-rsi?market=kr&symbol=005930", true, http.StatusOK)
			if !strings.Contains(body, tc.want) || !strings.Contains(body, "2026-12-02 10:00 KST") {
				t.Fatalf("fragment state %q rendered without expected state/time: %s", tc.state, body)
			}
			if (tc.state != "unsupported") != strings.Contains(body, `hx-trigger="every 5s"`) {
				t.Errorf("polling state for %q is wrong: %s", tc.state, body)
			}
		})
	}
}

func TestLiveRSIStatusGETNeverSubmitsAndCandidatePOSTIsValidated(t *testing.T) {
	previousNow := nowFunc
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	defer func() { nowFunc = previousNow }()
	var posts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"state":"queued"}`))
			return
		}
		http.Error(w, "temporarily unavailable", http.StatusServiceUnavailable)
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930"}}
	sessions := regularKRSession()
	handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, noMinuteBars{}, client, sessions, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, handler, http.MethodGet, "/live-rsi?market=kr&symbol=005930", true, http.StatusOK)
	requireText(t, body, "수집 상태 확인 불가")
	if posts.Load() != 0 {
		t.Fatal("read-only status GET submitted a request")
	}
	for _, tc := range []struct {
		name, origin, symbol string
		want                 int
	}{
		{"cross-origin", "https://attacker.example", "005930", 0},
		{"not-a-candidate", "http://example.com", "999999", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/live-rsi/request?market=kr&run="+runID+"&board=buy&symbol="+tc.symbol, nil)
			req.Host = "example.com"
			req.Header.Set("Origin", tc.origin)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code == http.StatusNoContent {
				t.Fatal("invalid request was accepted")
			}
			if got := posts.Load(); int(got) != tc.want {
				t.Fatalf("outbound POST count=%d want %d", got, tc.want)
			}
		})
	}
	req := httptest.NewRequest(http.MethodPost, "/live-rsi/request?market=kr&run="+runID+"&board=buy&symbol=005930", nil)
	req.Host = "example.com"
	req.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("candidate request status=%d", w.Code)
	}
	deadline := time.Now().Add(time.Second)
	for posts.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if posts.Load() != 1 {
		t.Fatalf("candidate request outbound POSTs=%d want 1", posts.Load())
	}
}

func TestUSRegularGapIsIndependentOfPremarketBarAndCalendarSession(t *testing.T) {
	previousNow := nowFunc
	now := time.Date(2026, 12, 2, 9, 35, 0, 0, etLoc)
	nowFunc = func() time.Time { return now }
	defer func() { nowFunc = previousNow }()
	var submitted atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			var key at.MinuteRequestKey
			_ = json.NewDecoder(r.Body).Decode(&key)
			if key != (at.MinuteRequestKey{Market: "us", Symbol: "AAPL", Venue: "NASD", Session: "US_REGULAR"}) {
				t.Errorf("request key=%+v", key)
			}
			submitted.Add(1)
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"key":{"market":"us","symbol":"AAPL","venue":"NASD","session":"US_REGULAR"},"state":"queued"}`))
			return
		}
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
	if err != nil {
		t.Fatal(err)
	}
	run := testRun("us")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "AAPL"}}
	pre := MinuteBar{At: time.Date(2026, 12, 2, 9, 29, 0, 0, etLoc), ReceivedAt: now, Venue: "NASD", Close: 100}
	sessions := fixedMinuteSessions{{Venue: "NASD", Session: "US_REGULAR", Start: time.Date(2026, 12, 2, 9, 30, 0, 0, etLoc), End: time.Date(2026, 12, 2, 16, 0, 0, 0, etLoc)}}
	handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, fixedMinuteBars{pre}, client, sessions, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "/live-rsi/request?market=us&run="+runID+"&board=buy&symbol=AAPL", nil)
	req.Host = "example.com"
	req.Header.Set("Origin", "http://example.com")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent {
		t.Fatalf("candidate request status=%d", w.Code)
	}
	deadline := time.Now().Add(time.Second)
	for submitted.Load() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if submitted.Load() != 1 {
		t.Fatalf("regular-session gap requests=%d", submitted.Load())
	}
}

func TestRecentPartialBarsKeepPollingAnActiveRequest(t *testing.T) {
	previousNow := nowFunc
	now := time.Date(2026, 12, 2, 10, 0, 0, 0, kst)
	nowFunc = func() time.Time { return now }
	defer func() { nowFunc = previousNow }()
	var posts atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			posts.Add(1)
			http.Error(w, "unexpected submit", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"key":{"market":"kr","symbol":"005930","venue":"KRX","session":"KRX_REGULAR"},"state":"collecting"}`))
	}))
	defer upstream.Close()
	client, err := at.NewMinuteRequests(upstream.URL, "server-only-token")
	if err != nil {
		t.Fatal(err)
	}
	bar := MinuteBar{At: now.Add(-time.Minute), ReceivedAt: now, Venue: "KRX", Close: 100}
	handler, err := newHandlerWithCalendar(&fixture{run: testRun("kr")}, nil, fixedMinuteBars{bar}, client, regularKRSession(), time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, handler, http.MethodGet, "/live-rsi?market=kr&symbol=005930", true, http.StatusOK)
	requireText(t, body, "수집 중 · 계산 대기")
	if posts.Load() != 0 {
		t.Fatalf("active request was resubmitted %d times", posts.Load())
	}
}

func TestDisabledMinuteRequestFeatureDoesNotQueryCalendar(t *testing.T) {
	previousNow := nowFunc
	nowFunc = func() time.Time { return time.Date(2026, 12, 2, 10, 0, 0, 0, kst) }
	defer func() { nowFunc = previousNow }()
	run := testRun("kr")
	run.Boards["buy"] = []at.ScoringRow{{Symbol: "005930"}}
	sessions := &countedMinuteSessions{sessions: regularKRSession()}
	handler, err := newHandlerWithCalendar(&fixture{run: run}, nil, noMinuteBars{}, nil, sessions, time.Second, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	request(t, handler, http.MethodGet, "/symbol?market=kr&run="+runID+"&symbol=005930", false, http.StatusOK)
	if sessions.calls.Load() != 0 {
		t.Fatalf("calendar lookups with feature disabled=%d", sessions.calls.Load())
	}
}
