package autotrader

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const swingToken = "synthetic-scoring-read-token"

// swingServer answers every request with status and body and records the
// request URI and token header of the last call.
type swingServer struct {
	status int
	body   string
	uri    string
	token  string
	calls  int
}

func (s *swingServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.calls++
	s.uri = r.URL.RequestURI()
	s.token = r.Header.Get("X-Candidate-Scoring-Read-Token")
	w.WriteHeader(s.status)
	_, _ = io.WriteString(w, s.body)
}

func swingClient(t *testing.T, s *swingServer) *Scoring {
	t.Helper()
	srv := httptest.NewServer(s)
	t.Cleanup(srv.Close)
	client, err := NewScoring(srv.URL, swingToken)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

const swingDay = `{"schema_version":"kr-swing-signals/v1","session_date":"2026-12-03","signals":[` +
	`{"signal_id":7,"rule_version":"kr-swing-200d-v1","session_date":"2026-12-03","symbol":"SYN001","group":"A",` +
	`"display_only":false,"close":"10500","conditions":{"breakout":true,"aligned":true,"value_ok":true,` +
	`"prior_high":"10200","sma20":"9800","sma60":"9500","sma120":"9100","median_value_krw":"4000000000",` +
	`"relative_strength_20":"0.12","capture_after_open":true},` +
	`"capture_time":"2026-12-03T09:06:12+09:00","capture_source":"krx_official_daily",` +
	`"first_enterable_at":"2026-12-04T09:00:00+09:00","universe_basis":"synthetic-universe","status":"completed",` +
	`"outcomes":[{"kind":"horizon","horizon":1,"fill_status":"filled","entry_session":"2026-12-04","entry_price":"10550",` +
	`"exit_session":"2026-12-04","net_return":"0.0121","mfe":"0.03","mae":"-0.01","touch_result":null,"touch_session":null},` +
	`{"kind":"first_touch","horizon":20,"fill_status":"filled","entry_session":"2026-12-04","entry_price":"10550",` +
	`"exit_session":null,"net_return":null,"mfe":"0.12","mae":"-0.02","touch_result":"target","touch_session":"2026-12-17"}]},` +
	`{"signal_id":8,"rule_version":"kr-swing-200d-v1","session_date":"2026-12-03","symbol":"SYN002","group":"B",` +
	`"display_only":true,"close":"5000","conditions":{"breakout":true,"aligned":null,"value_ok":false},` +
	`"capture_time":"2026-12-03T09:25:14+09:00","capture_source":"kr_candles_1d",` +
	`"first_enterable_at":"2026-12-04T09:00:00+09:00","universe_basis":"synthetic-universe","status":"observing",` +
	`"outcomes":[]}]}`

func TestKRSwingSignalsDecodesDayAndSendsReadGate(t *testing.T) {
	s := &swingServer{status: http.StatusOK, body: swingDay}
	got, err := swingClient(t, s).KRSwingSignals(context.Background(), "2026-12-03")
	if err != nil {
		t.Fatalf("KRSwingSignals() error = %v", err)
	}
	if s.uri != "/trading/api/kr-swing/signals?date=2026-12-03" {
		t.Fatalf("request URI = %q", s.uri)
	}
	if s.token != swingToken {
		t.Fatal("candidate-scoring read token was not sent")
	}
	if len(got.Signals) != 2 {
		t.Fatalf("signals = %d, want 2", len(got.Signals))
	}
	a := got.Signals[0]
	if a.Group != "A" || a.Status != "completed" || a.DisplayOnly || a.Close != "10500" {
		t.Fatalf("signal A = %+v", a)
	}
	if a.Conditions.Breakout == nil || !*a.Conditions.Breakout || a.Conditions.PriorHigh == nil || *a.Conditions.PriorHigh != "10200" {
		t.Fatalf("conditions A = %+v", a.Conditions)
	}
	if want := time.Date(2026, 12, 3, 9, 6, 12, 0, time.FixedZone("KST", 9*3600)); !a.CaptureTime.Equal(want) {
		t.Fatalf("capture_time = %v, want %v", a.CaptureTime, want)
	}
	if len(a.Outcomes) != 2 || a.Outcomes[1].Horizon != 20 || a.Outcomes[1].TouchResult == nil || *a.Outcomes[1].TouchResult != "target" {
		t.Fatalf("outcomes A = %+v", a.Outcomes)
	}
	b := got.Signals[1]
	if !b.DisplayOnly || b.Status != "observing" || len(b.Outcomes) != 0 {
		t.Fatalf("signal B = %+v", b)
	}
	if b.Conditions.Aligned != nil {
		t.Fatalf("a key AT did not store must read as unknown, got %v", *b.Conditions.Aligned)
	}
}

func TestKRSwingSignalsDecodesCaptureAfterOpenInEveryForm(t *testing.T) {
	for _, tc := range []struct {
		name    string
		body    string
		wantNil bool
		want    bool
	}{
		{"true", swingDay, false, true},
		{"false", swingWith(`"capture_after_open":true`, `"capture_after_open":false`), false, false},
		{"null", swingWith(`"capture_after_open":true`, `"capture_after_open":null`), true, false},
		{"absent", swingWith(`,"capture_after_open":true`, ``), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &swingServer{status: http.StatusOK, body: tc.body}
			got, err := swingClient(t, s).KRSwingSignals(context.Background(), "2026-12-03")
			if err != nil {
				t.Fatalf("KRSwingSignals() error = %v", err)
			}
			flag := got.Signals[0].Conditions.CaptureAfterOpen
			if tc.wantNil {
				if flag != nil {
					t.Fatalf("capture_after_open = %v, want unknown (nil)", *flag)
				}
			} else if flag == nil || *flag != tc.want {
				t.Fatalf("capture_after_open = %v, want %v", flag, tc.want)
			}
			raw, err := json.Marshal(got.Signals[0].Conditions)
			if err != nil {
				t.Fatalf("marshal conditions: %v", err)
			}
			if tc.wantNil {
				if strings.Contains(string(raw), "capture_after_open") {
					t.Fatalf("unknown capture_after_open must stay absent from the AT answer: %s", raw)
				}
				return
			}
			wantKey := fmt.Sprintf(`"capture_after_open":%t`, tc.want)
			if !strings.Contains(string(raw), wantKey) {
				t.Fatalf("encoded conditions %s missing %s", raw, wantKey)
			}
		})
	}
}

func TestKRSwingSignalsEmptyDayIsAValidAnswer(t *testing.T) {
	s := &swingServer{status: http.StatusOK, body: `{"schema_version":"kr-swing-signals/v1","session_date":"2026-12-03","signals":[]}`}
	got, err := swingClient(t, s).KRSwingSignals(context.Background(), "2026-12-03")
	if err != nil {
		t.Fatalf("empty day must not be an error: %v", err)
	}
	if got.Signals == nil || len(got.Signals) != 0 {
		t.Fatalf("empty day signals = %#v", got.Signals)
	}
}

func TestKRSwingSignalsUpstreamFailuresKeepTheirCode(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   ErrorCode
	}{
		{"401 missing token", http.StatusUnauthorized, `{"code":"auth_missing"}`, ErrorCodeAuthMissing},
		{"401 wrong token", http.StatusUnauthorized, `{"code":"auth_invalid"}`, ErrorCodeAuthInvalid},
		{"401 without a code", http.StatusUnauthorized, `not json`, ErrorCodeAuthInvalid},
		{"403 scope", http.StatusForbidden, `{"code":"scope_denied"}`, ErrorCodeScopeDenied},
		{"404 feature off", http.StatusNotFound, `{"code":"feature_off"}`, ErrorCodeFeatureOff},
		{"503 unavailable", http.StatusServiceUnavailable, `{"code":"upstream_unavailable"}`, ErrorCodeUpstreamUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &swingServer{status: tc.status, body: tc.body}
			_, err := swingClient(t, s).KRSwingSignals(context.Background(), "2026-12-03")
			checkCallCode(t, err, tc.code)
		})
	}
}

func TestKRSwingSignalsRejectsUnexpectedShapes(t *testing.T) {
	bad := map[string]string{
		"other schema version": `{"schema_version":"kr-swing-signals/v2","session_date":"2026-12-03","signals":[]}`,
		"other session date":   `{"schema_version":"kr-swing-signals/v1","session_date":"2026-12-02","signals":[]}`,
		"null signals":         `{"schema_version":"kr-swing-signals/v1","session_date":"2026-12-03","signals":null}`,
		"unknown group":        swingWith(`"group":"A"`, `"group":"D"`),
		"unknown status":       swingWith(`"status":"completed"`, `"status":"won"`),
		"unknown fill status":  swingWith(`"kind":"horizon","horizon":1,"fill_status":"filled"`, `"kind":"horizon","horizon":1,"fill_status":"maybe"`),
		"unknown horizon":      swingWith(`"kind":"horizon","horizon":1`, `"kind":"horizon","horizon":7`),
		"missing close":        swingWith(`"close":"10500"`, `"close":""`),
		"other session row":    swingWith(`"session_date":"2026-12-03","symbol":"SYN002"`, `"session_date":"2026-12-02","symbol":"SYN002"`),
	}
	for name, body := range bad {
		t.Run(name, func(t *testing.T) {
			s := &swingServer{status: http.StatusOK, body: body}
			_, err := swingClient(t, s).KRSwingSignals(context.Background(), "2026-12-03")
			checkCallCode(t, err, ErrorCodeSchemaMismatch)
		})
	}
}

// swingWith swaps one fragment of the valid day for a broken one. The
// fragment must occur exactly once in swingDay.
func swingWith(old, replacement string) string {
	if strings.Count(swingDay, old) != 1 {
		panic(fmt.Sprintf("fragment %q occurs %d times", old, strings.Count(swingDay, old)))
	}
	return strings.Replace(swingDay, old, replacement, 1)
}

func TestKRSwingSignalsRejectsAnInvalidDateBeforeAnyRequest(t *testing.T) {
	s := &swingServer{status: http.StatusOK, body: swingDay}
	client := swingClient(t, s)
	for _, date := range []string{"", "2026-1-3", "2026-12-03T00:00:00Z", "20261203"} {
		_, err := client.KRSwingSignals(context.Background(), date)
		checkCallCode(t, err, ErrorCodeValidationError)
	}
	if s.calls != 0 {
		t.Fatalf("invalid dates reached the server %d times", s.calls)
	}
}
