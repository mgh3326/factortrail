package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/json/jsontext"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/bracketplans"
	"github.com/mgh3326/factortrail/internal/config"
)

type bracketPlanReaderFunc func(context.Context, string, string, int, time.Time) ([]bracketplans.Plan, error)

func (f bracketPlanReaderFunc) ListExecutableBracketPlans(ctx context.Context, account, cursor string, limit int, at time.Time) ([]bracketplans.Plan, error) {
	return f(ctx, account, cursor, limit, at)
}

const bracketPlansTestPath = "/api/bracket-plans?state=approved&account="

func TestBracketPlansAPIGates(t *testing.T) {
	for _, tc := range []struct {
		name, configured, provided string
		enabled                    bool
		want                       int
	}{
		{name: "off", configured: "test-token", provided: "test-token", want: 404},
		{name: "unset token", enabled: true, provided: "test-token", want: 403},
		{name: "wrong token", enabled: true, configured: "test-token", provided: "wrong", want: 401},
		{name: "cookie only", enabled: true, configured: "test-token", want: 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reader := bracketPlanReaderFunc(func(context.Context, string, string, int, time.Time) ([]bracketplans.Plan, error) {
				t.Fatal("rejected request read storage")
				return nil, nil
			})
			h := withBracketPlansAPI(http.NotFoundHandler(), config.Config{
				BracketPlansAPIEnabled: tc.enabled, BracketPlansToken: tc.configured,
			}, reader)
			r := httptest.NewRequest(http.MethodGet, bracketPlansTestPath+"kis_mock", nil)
			r.AddCookie(&http.Cookie{Name: "CF_Authorization", Value: "test-token"})
			if tc.provided != "" {
				r.Header.Set("X-Bracket-Plans-Token", tc.provided)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tc.want || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status %d, headers %v", w.Code, w.Header())
			}
		})
	}
}

func TestBracketPlansAPIContract(t *testing.T) {
	approved := bracketplans.Plan{
		Terms: bracketplans.Terms{
			Account: "kis_live", Market: "kr", Venue: "KRX", Symbol: "005930", Side: "buy", Quantity: "2",
			Entry:     bracketplans.Entry{Type: "limit", Trigger: "ask_at_or_below", Price: "100.00"},
			StopPrice: "99.50", TargetPrice: "101", ValidUntil: time.Now().UTC().Add(time.Hour),
		},
		ID: "9717b9d7-c78c-4767-81b8-f9842e7a6c95", Version: 2, CreatedAt: time.Now().UTC(),
		CreatedBy: "operator:owner&ops@example.com", State: bracketplans.Approved,
	}
	review, err := approved.ReviewForApproval()
	if err != nil {
		t.Fatal(err)
	}
	approved.Approval = &bracketplans.Approval{
		ID: "d00fc068-de39-4450-9ce3-3828b9000949", By: approved.CreatedBy, At: approved.CreatedAt,
		Channel: "pickle", PlanVersion: approved.Version, PlanSHA256: review.SHA256,
	}
	draft := approved
	draft.State, draft.Approval = bracketplans.Draft, nil
	mockDraft := draft
	mockDraft.Account = "kis_mock"
	var accountRead string
	reader := bracketPlanReaderFunc(func(_ context.Context, account, cursor string, limit int, at time.Time) ([]bracketplans.Plan, error) {
		accountRead = account
		if cursor != "" || limit != 201 || at.IsZero() {
			t.Fatalf("unexpected read cursor=%q limit=%d time=%v", cursor, limit, at)
		}
		if account == "kis_mock" {
			return []bracketplans.Plan{mockDraft}, nil
		}
		return []bracketplans.Plan{approved}, nil
	})
	h := withBracketPlansAPI(http.NotFoundHandler(), config.Config{
		BracketPlansAPIEnabled: true, BracketPlansToken: "test-token",
	}, reader)
	for _, account := range []string{"kis_mock", "kis_live"} {
		t.Run(account, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, bracketPlansTestPath+account, nil)
			r.Header.Set("X-Bracket-Plans-Token", "test-token")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || accountRead != account {
				t.Fatalf("status %d, account %q, response %s", w.Code, accountRead, w.Body.String())
			}
			var envelope map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			requireBracketKeys(t, envelope, "next_cursor", "plans", "read_at", "schema_version")
			var out bracketPlansResponse
			if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || out.SchemaVersion != "bracket-plan/v1" ||
				out.ReadAt.IsZero() || len(out.Plans) != 1 || out.Plans[0].Account != account {
				t.Fatalf("envelope: %+v %v", out, err)
			}
			var rows []map[string]json.RawMessage
			if err := json.Unmarshal(envelope["plans"], &rows); err != nil {
				t.Fatal(err)
			}
			row := rows[0]
			requireBracketKeys(t, row, "account", "approval", "created_at", "created_by", "entry", "market", "plan_id",
				"quantity", "side", "state", "stop_price", "symbol", "target_price", "valid_until", "venue", "version")
			var entry map[string]json.RawMessage
			if err := json.Unmarshal(row["entry"], &entry); err != nil {
				t.Fatal(err)
			}
			requireBracketKeys(t, entry, "price", "trigger", "type")
			if account == "kis_mock" {
				if out.Plans[0].State != bracketplans.Draft || string(row["approval"]) != "null" {
					t.Fatalf("mock draft: %s", envelope["plans"])
				}
				return
			}
			var a map[string]json.RawMessage
			if err := json.Unmarshal(row["approval"], &a); err != nil {
				t.Fatal(err)
			}
			requireBracketKeys(t, a, "approval_id", "approved_at", "approved_by", "channel", "plan_sha256", "plan_version")
			delete(row, "approval")
			raw, err := json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}
			canonical := jsontext.Value(raw)
			if err := canonical.Canonicalize(); err != nil {
				t.Fatal(err)
			}
			sum := sha256.Sum256(canonical)
			if string(canonical) != review.CanonicalPlan || string(a["plan_sha256"]) != `"`+hex.EncodeToString(sum[:])+`"` {
				t.Fatalf("canonical plan from API: %s; approval: %s", canonical, a["plan_sha256"])
			}
		})
	}
}

func requireBracketKeys(t *testing.T, object map[string]json.RawMessage, want ...string) {
	t.Helper()
	var keys []string
	for k := range object {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("object keys: %v; want %v", keys, want)
	}
}
