package main

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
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
	check := func(suffix, wantID, wantNext, wantCursor string, wantStorageLimit int) {
		t.Helper()
		w := request(suffix)
		var page struct {
			Plans  []bracketplans.Plan `json:"plans"`
			Cursor json.RawMessage     `json:"next_cursor"`
		}
		err := json.Unmarshal(w.Body.Bytes(), &page)
		if w.Code != http.StatusOK || err != nil || len(page.Plans) != 1 || page.Plans[0].ID != wantID ||
			string(page.Cursor) != wantNext || reader.cursor != wantCursor || reader.limit != wantStorageLimit {
			t.Fatalf("status=%d response=%s storage cursor=%q limit=%d err=%v", w.Code, w.Body, reader.cursor, reader.limit, err)
		}
	}
	check("&limit=1", first, `"`+first+`"`, "", 2)
	check("&limit=1&cursor="+first, next, "null", first, 2)
	check("&cursor="+first, next, "null", first, 201)
	for _, invalid := range []string{"&limit=501", "&limit=0", "&limit=1&limit=2", "&cursor=bogus"} {
		if w := request(invalid); w.Code != http.StatusBadRequest {
			t.Fatalf("%s returned %d", invalid, w.Code)
		}
	}
	if reader.calls != 3 {
		t.Fatalf("invalid page requests reached storage, calls=%d", reader.calls)
	}
}

func TestBracketPlansAPILegacyDecoder(t *testing.T) {
	plan := bracketplans.Plan{
		ID: "00000000-0000-4000-8000-000000000001", State: "draft",
		Terms: bracketplans.Terms{Account: "kis_mock", ValidUntil: time.Now().Add(time.Hour)},
	}
	for _, tc := range []struct {
		name  string
		plans []bracketplans.Plan
	}{
		{name: "empty"},
		{name: "single", plans: []bracketplans.Plan{plan}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := &pagedBracketReader{plans: tc.plans}
			h := withBracketPlansAPI(http.NotFoundHandler(), config.Config{
				BracketPlansAPIEnabled: true, BracketPlansToken: "test-token",
			}, reader)
			r := httptest.NewRequest(http.MethodGet, "/api/bracket-plans?state=approved&account=kis_mock", nil)
			r.Header.Set("X-Bracket-Plans-Token", "test-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			// The unpaged fillwire decoder accepts only these three fields.
			var response struct {
				SchemaVersion string              `json:"schema_version"`
				ReadAt        string              `json:"read_at"`
				Plans         []bracketplans.Plan `json:"plans"`
			}
			err := jsonv2.Unmarshal(w.Body.Bytes(), &response, jsonv2.RejectUnknownMembers(true))
			if w.Code != http.StatusOK || err != nil || response.SchemaVersion != bracketplans.SchemaVersion ||
				response.Plans == nil || len(response.Plans) != len(tc.plans) || reader.limit != 0 {
				t.Fatalf("strict decoder: status=%d response=%s err=%v", w.Code, w.Body, err)
			}
		})
	}
}
