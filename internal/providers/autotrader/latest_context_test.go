package autotrader

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestLatestContextUsesResearchMinutesTokenAndDecodesParts(t *testing.T) {
	var calls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodGet || r.URL.Path != latestContextPath || r.URL.Query().Get("market") != "kr" || r.URL.Query().Get("symbol") != "010120" {
			t.Errorf("request = %s %s", r.Method, r.URL.String())
		}
		if got := r.Header.Get(minuteRequestHeader); got != "synthetic" {
			t.Errorf("research-minutes token = %q", got)
		}
		fmt.Fprint(w, `{"market":"kr","symbol":"010120","read_at":"2026-12-04T01:00:00Z","news":{"status":"ok","items":[{"title":"headline"}]},"disclosures":{"status":"confirmed_none","items":[]},"calendar_events":{"status":"not_confirmed","items":[]},"investor_flows":{"status":"ok","items":[]},"provider_calls":1}`)
	}))
	defer server.Close()
	client, err := NewMinuteRequests(server.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.LatestContext(context.Background(), "kr", "010120")
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || result.News.Status != "ok" || result.Disclosures.Status != "confirmed_none" || result.News.Items[0]["title"] != "headline" {
		t.Fatalf("calls=%d result=%+v", calls, result)
	}
}

func TestLatestContextNormalizesNumericKoreanSymbolBeforeRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("symbol"); got != "010120" {
			t.Errorf("normalized symbol query = %q, want 010120", got)
		}
		fmt.Fprint(w, `{"market":"kr","symbol":"010120","news":{"status":"ok","source":["Naver","연합"],"basis_time":"2026-12-04T00:30:00Z","items":[{"title":"headline"}]}}`)
	}))
	defer server.Close()
	client, err := NewMinuteRequests(server.URL, "synthetic")
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.LatestContext(context.Background(), "kr", "10120")
	if err != nil {
		t.Fatal(err)
	}
	if result.Symbol != "010120" || result.News.Source == nil || result.News.BasisTime == nil {
		t.Fatalf("normalized response or provenance not decoded: %+v", result)
	}
}
