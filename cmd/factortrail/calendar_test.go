package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func calendarProvider(t *testing.T, body string, status int, gotQuery *string) *autotrader.Provider {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gotQuery != nil {
			*gotQuery = r.URL.Path + "?" + r.URL.RawQuery
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("synthetic-token-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := autotrader.New(autotrader.Config{BaseURL: server.URL, TokenFile: token})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func calendarRow(phase, state string) string {
	return fmt.Sprintf(`{"market":"kr","symbol":"005930","origin":"fixed","venue":"KRX","session":"KRX_REGULAR",`+
		`"session_start":"2026-12-24T00:00:00Z","session_end":"2026-12-24T06:30:00Z",`+
		`"phase":%q,"state":%q,"reason":"trade_bars_received"}`, phase, state)
}

func TestKRXSessionCalendarReadsRegularSessions(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		body    string
		status  int
		want    bool
		wantErr bool
	}{
		{"ended session", `{"data":[` + calendarRow("ended", "observed") + `]}`, 200, true, false},
		{"open session", `{"data":[` + calendarRow("open", "delayed") + `]}`, 200, true, false},
		{"holiday", `{"data":[` + calendarRow("not_trading_day", "closed") + `]}`, 200, false, false},
		{"unknown phase", `{"data":[` + calendarRow("unknown", "null") + `]}`, 200, false, true},
		{"unrecognized phase", `{"data":[` + calendarRow("mid_break", "observed") + `]}`, 200, false, true},
		{"null phase", `{"data":[{"market":"kr","symbol":"005930","origin":"fixed","venue":"KRX","session":"KRX_REGULAR","phase":null}]}`, 200, false, true},
		{"empty data", `{"data":[]}`, 200, false, true},
		{"upstream failure", `{"error":"upstream_unavailable"}`, 500, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var query string
			cal := krxSessionCalendar{provider: calendarProvider(t, tc.body, tc.status, &query)}
			got, err := cal.IsKRXSession(ctx, "2026-12-24")
			if tc.wantErr && err == nil {
				t.Fatalf("IsKRXSession = %v, want an error", got)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("IsKRXSession error = %v", err)
			}
			if !tc.wantErr && got != tc.want {
				t.Fatalf("IsKRXSession = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestKRXSessionCalendarQueriesTheSessionDate(t *testing.T) {
	var query string
	cal := krxSessionCalendar{provider: calendarProvider(t, `{"data":[`+calendarRow("ended", "observed")+`]}`, 200, &query)}
	if _, err := cal.IsKRXSession(context.Background(), "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	want := "/trading/api/retro/v1/session_observation?date=2026-12-24&market=kr"
	if query != want {
		t.Fatalf("calendar query = %q, want %q", query, want)
	}
	if _, err := cal.IsKRXSession(context.Background(), "not-a-date"); err == nil {
		t.Fatal("bad date must be an error")
	}
}

// TestKRXSessionCalendarBoundsSlowUpstream fails the lookup on its own
// timeout instead of spending the movers read's shared deadline.
func TestKRXSessionCalendarBoundsSlowUpstream(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(6 * time.Second)
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"data":[`+calendarRow("ended", "observed")+`]}`)
	}))
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("synthetic-token-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := autotrader.New(autotrader.Config{BaseURL: server.URL, TokenFile: token})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	_, err = krxSessionCalendar{provider: provider}.IsKRXSession(context.Background(), "2026-12-24")
	elapsed := time.Since(start)
	if err == nil {
		t.Fatal("a hanging calendar must fail fast, got a session answer")
	}
	if elapsed >= 6*time.Second {
		t.Fatalf("calendar spent the read budget: took %v", elapsed)
	}
}

// countingCalendar serves one regular session day and counts the requests.
func countingCalendar(t *testing.T, status int, body string, calls *atomic.Int32) *autotrader.Provider {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprint(w, body)
	}))
	t.Cleanup(server.Close)
	token := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(token, []byte("synthetic-token-0123456789\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	provider, err := autotrader.New(autotrader.Config{BaseURL: server.URL, TokenFile: token})
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

// TestKRXSessionCalendarAsksATOncePerDate: the session-observation read ran
// 24.6 s of SQL upstream, so each KST date is asked once, however many
// requests need it (hk 8880).
func TestKRXSessionCalendarAsksATOncePerDate(t *testing.T) {
	var calls atomic.Int32
	cal := newKRXSessionCalendar(countingCalendar(t, 200, `{"data":[`+calendarRow("ended", "observed")+`]}`, &calls))
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if ok, err := cal.IsKRXSession(context.Background(), "2026-12-24"); err != nil || !ok {
				t.Errorf("IsKRXSession = %v, %v", ok, err)
			}
		}()
	}
	wg.Wait()
	if _, err := cal.IsKRXSession(context.Background(), "2026-12-24"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 1 {
		t.Fatalf("AT calls for one date = %d, want 1", calls.Load())
	}
	if _, err := cal.IsKRXSession(context.Background(), "2026-12-25"); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("AT calls for two dates = %d, want 2", calls.Load())
	}
	if _, err := cal.IsKRXSession(context.Background(), "not-a-date"); err == nil || calls.Load() != 2 {
		t.Fatalf("a bad date must fail without a call: err=%v calls=%d", err, calls.Load())
	}
}

// TestKRXSessionCalendarFailureIsRetriedAfterItsCooldown: a failed lookup is
// not repeated by every request, and is asked again once the cooldown passed.
func TestKRXSessionCalendarFailureIsRetriedAfterItsCooldown(t *testing.T) {
	var calls atomic.Int32
	now := time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC)
	cal := newKRXSessionCalendar(countingCalendar(t, 500, `{"error":"upstream_unavailable"}`, &calls))
	cal.answers.Now = func() time.Time { return now }
	for range 3 {
		if _, err := cal.IsKRXSession(context.Background(), "2026-12-24"); err == nil {
			t.Fatal("a failed lookup must be an error")
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("a failure was retried by %d calls inside the cooldown, want 1", calls.Load())
	}
	now = now.Add(calendarFailureTTL)
	_, _ = cal.IsKRXSession(context.Background(), "2026-12-24")
	if calls.Load() != 2 {
		t.Fatalf("calls after the cooldown = %d, want 2", calls.Load())
	}
}
