package board

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

func TestSymbolRendersProvenanceFromStoredRunWhenDetailProjectionOmitsIt(t *testing.T) {
	var symbolCalls, runCalls int
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/trading/api/candidate-scoring/runs/" + runID + "/symbols/207940":
			symbolCalls++
			fmt.Fprint(w, `{"run_id":"`+runID+`","market":"kr","session":"regular","cutoff_at":"2026-11-30T05:10:00Z","stored_at":"2026-11-30T05:11:00Z","symbol":"207940","boards":{"buy":[{"symbol":"207940","factors":{"sector_strength":{"usage":"used","validation_state":"validated"}}}],"sell":[]}}`)
		case "/trading/api/candidate-scoring/runs/" + runID:
			runCalls++
			fmt.Fprint(w, `{"run_id":"`+runID+`","market":"kr","session":"regular","cutoff_at":"2026-11-30T05:10:00Z","stored_at":"2026-11-30T05:11:00Z","boards":{"buy":[],"sell":[]},"factor_validation":{"sector_strength":{"validation_state":"validated","source":"daily_bars","source_state":"wired","first_stored_session":"2026-11-29"}}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()

	source, err := at.NewScoring(upstream.URL, "synthetic-token")
	if err != nil {
		t.Fatal(err)
	}
	h, err := NewWithDataUseReader(source, timestampReader{"sector_strength": time.Date(2026, 11, 30, 1, 2, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	body := request(t, h, http.MethodGet, "/symbol?market=kr&run="+runID+"&symbol=207940", false, http.StatusOK)
	requireText(t, body, "검증된 요인 · 섹터 강도", "가능 · 최초 적재 2026-11-29", "2026-11-30 10:02 KST")
	if symbolCalls != 1 || runCalls != 1 {
		t.Fatalf("API calls: symbol=%d run=%d, want one detail and one stored-run read", symbolCalls, runCalls)
	}
}

type timestampReader map[string]time.Time

func (r timestampReader) LatestStoredTimes(context.Context, string, string) map[string]time.Time {
	return r
}
