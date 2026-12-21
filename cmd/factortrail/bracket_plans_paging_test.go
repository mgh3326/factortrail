package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/bracketplans"
	"github.com/mgh3326/factortrail/internal/config"
)

type pagedBracketReader struct {
	cursor string
	limit  int
	calls  int
	plans  []bracketplans.Plan
}

func (f *pagedBracketReader) ListBracketPlans(context.Context, string, time.Time) ([]bracketplans.Plan, error) {
	return f.plans, nil
}

func (f *pagedBracketReader) ListExecutableBracketPlans(_ context.Context, _, cursor string, limit int, _ time.Time) ([]bracketplans.Plan, error) {
	f.cursor, f.limit = cursor, limit
	f.calls++
	if cursor != "" {
		return f.plans[1:], nil
	}
	return f.plans, nil
}

func TestBracketPlansAPICursor(t *testing.T) {
	first := "00000000-0000-4000-8000-000000000001"
	next := "00000000-0000-4000-8000-000000000002"
	terms := bracketplans.Terms{Account: "kis_mock", ValidUntil: time.Now().Add(time.Hour)}
	reader := &pagedBracketReader{plans: []bracketplans.Plan{
		{Terms: terms, ID: first, State: "draft"}, {Terms: terms, ID: next, State: "draft"},
	}}
	h := withBracketPlansAPI(http.NotFoundHandler(), config.Config{
		BracketPlansAPIEnabled: true, BracketPlansToken: "test-token",
	}, reader)
	request := func(suffix string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, "/api/bracket-plans?state=approved&account=kis_mock"+suffix, nil)
		r.Header.Set("X-Bracket-Plans-Token", "test-token")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	check := func(suffix, wantID, wantNext, wantCursor string) {
		t.Helper()
		w := request(suffix)
		var page struct {
			Plans  []bracketplans.Plan `json:"plans"`
			Cursor json.RawMessage     `json:"next_cursor"`
		}
		err := json.Unmarshal(w.Body.Bytes(), &page)
		if w.Code != http.StatusOK || err != nil || len(page.Plans) != 1 || page.Plans[0].ID != wantID ||
			string(page.Cursor) != wantNext || reader.cursor != wantCursor || reader.limit != 2 {
			t.Fatalf("status=%d response=%s storage cursor=%q limit=%d err=%v", w.Code, w.Body, reader.cursor, reader.limit, err)
		}
	}
	check("&limit=1", first, `"`+first+`"`, "")
	check("&limit=1&cursor="+first, next, "null", first)
	for _, invalid := range []string{"&limit=501", "&limit=0", "&limit=1&limit=2", "&cursor=bogus"} {
		if w := request(invalid); w.Code != http.StatusBadRequest {
			t.Fatalf("%s returned %d", invalid, w.Code)
		}
	}
	if reader.calls != 2 {
		t.Fatalf("invalid page requests reached storage, calls=%d", reader.calls)
	}
}
