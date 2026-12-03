package autotrader

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLatestMinuteStates(t *testing.T) {
	key := MinuteRequestKey{Market: "kr", Symbol: "066570", Venue: "KRX", Session: "KRX_REGULAR"}
	for _, status := range []LatestStatus{LatestOK, LatestSessionClosed, LatestNoData, LatestPartial, LatestUnsupported, LatestProviderError, LatestAuthFailure} {
		t.Run(string(status), func(t *testing.T) {
			fake := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != "GET" || r.URL.Path != "/trading/api/research-minutes/latest" ||
					q.Get("market") != key.Market || q.Get("symbol") != key.Symbol || q.Get("venue") != key.Venue ||
					q.Get("session") != key.Session || q.Get("minutes") != "30" || r.Header.Get(minuteRequestHeader) != "test-token" {
					t.Errorf("unexpected latest request: %s %s", r.Method, r.URL)
				}
				if status == LatestAuthFailure {
					w.WriteHeader(http.StatusUnauthorized)
					return
				}
				state := "complete"
				if status == LatestPartial {
					state = "partial"
				}
				fmt.Fprintf(w, `{"quote_status":%q,"bars_status":%q,"minute_read":{"state":%q},"provider_calls":1}`, status, status, state)
			}))
			defer fake.Close()
			client, err := NewMinuteRequests(fake.URL, "test-token")
			if err != nil {
				t.Fatal(err)
			}
			result, err := client.Latest(t.Context(), key)
			if status == LatestAuthFailure {
				if LatestErrorStatus(err) != status {
					t.Fatalf("unexpected auth result: %v", err)
				}
				return
			}
			if err != nil || result.Key != key || result.QuoteStatus != status || result.BarsStatus != status || result.ProviderCalls != 1 {
				t.Fatalf("unexpected result: %+v, %v", result, err)
			}
		})
	}
}
