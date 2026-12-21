package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/bracketplans"
)

type bracketPlanFake struct {
	calls       []string
	plan        bracketplans.Plan
	approvalErr error
}

func (f *bracketPlanFake) SaveBracketPlan(_ context.Context, id string, _ int, terms bracketplans.Terms, actor string) (bracketplans.Review, error) {
	if err := terms.Validate(time.Now()); err != nil {
		return bracketplans.Review{}, err
	}
	f.calls = append(f.calls, "create")
	f.plan = bracketplans.Plan{
		Terms: terms, ID: id, Version: 1,
		CreatedAt: time.Now().UTC(), CreatedBy: actor, State: bracketplans.Draft,
	}
	return f.plan.ReviewForApproval()
}

func (f *bracketPlanFake) ApproveBracketPlan(_ context.Context, id string, version int, sha, actor, channel string) (bracketplans.Approval, error) {
	f.calls = append(f.calls, "approve")
	if f.approvalErr != nil {
		return bracketplans.Approval{}, f.approvalErr
	}
	review, err := f.plan.ReviewForApproval()
	if err != nil {
		return bracketplans.Approval{}, err
	}
	if id != review.ID || version != review.Version || sha != review.SHA256 {
		return bracketplans.Approval{}, bracketplans.ErrConflict
	}
	return bracketplans.Approval{ID: "d00fc068-de39-4450-9ce3-3828b9000949", By: actor,
		At: time.Now().UTC(), Channel: channel, PlanVersion: version, PlanSHA256: sha}, nil
}

func (f *bracketPlanFake) CancelBracketPlan(context.Context, string, string) error {
	f.calls = append(f.calls, "cancel")
	return nil
}

func (f *bracketPlanFake) ListBracketPlans(context.Context, string, time.Time) ([]bracketplans.Plan, error) {
	f.calls = append(f.calls, "list")
	return []bracketplans.Plan{f.plan}, nil
}

func TestBracketPlanMCP(t *testing.T) {
	store := &bracketPlanFake{}
	h, err := NewHandler(Options{Profile: "retro", Version: "test", BracketPlans: store})
	if err != nil {
		t.Fatal(err)
	}
	server := func(id auth.Identity) *retroServer {
		t.Helper()
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if id.Email != "" || id.Service != "" {
				r = r.WithContext(auth.WithIdentity(r.Context(), id))
			}
			h.ServeHTTP(w, r)
		}))
		t.Cleanup(srv.Close)
		return &retroServer{mcp: srv, logs: &bytes.Buffer{}}
	}
	create := map[string]any{
		"plan_id": "7a0bc181-5a55-40e6-b895-c4c32a868403", "account": "kis_live", "market": "kr", "venue": "KRX", "symbol": "005930",
		"side": "buy", "quantity": "3", "entry": map[string]any{"type": "limit", "trigger": "none", "price": "100"},
		"stop_price": "99", "target_price": "101", "valid_until": time.Now().Add(time.Hour).Format(time.RFC3339),
	}
	approve := map[string]any{"plan_id": "id", "plan_version": 1, "plan_sha256": "sha"}
	for _, id := range []auth.Identity{{}, {Service: "machine"}} {
		s := server(id)
		for name, args := range map[string]map[string]any{
			"bracket_plan_create": create, "bracket_plan_approve": approve,
			"bracket_plan_cancel": {"plan_id": "id"}, "bracket_plan_list": {},
		} {
			if result := s.call(t, name, args); !result.IsError {
				t.Fatalf("%s accepted %#v", name, id)
			}
		}
	}
	if len(store.calls) != 0 {
		t.Fatalf("unauthenticated store calls: %v", store.calls)
	}

	s := server(auth.Identity{Email: "Owner@example.com"})
	create["target_price"] = "100"
	if result := s.call(t, "bracket_plan_create", create); !result.IsError || len(store.calls) != 0 {
		t.Fatalf("invalid target: %+v, calls %v", result, store.calls)
	}
	create["target_price"] = "101"
	result := s.call(t, "bracket_plan_create", create)
	var review bracketplans.Review
	if err := json.Unmarshal(result.StructuredContent, &review); err != nil || len(review.SHA256) != 64 ||
		review.Version != 1 || review.CanonicalPlan == "" || store.plan.CreatedBy != "operator:owner@example.com" ||
		len(store.calls) != 1 || store.calls[0] != "create" {
		t.Fatalf("create: %s, %v, calls %v", result.text(), err, store.calls)
	}
	approve["plan_id"], approve["plan_version"], approve["plan_sha256"] = review.ID, review.Version, review.SHA256
	store.approvalErr = bracketplans.ErrPickleLiveApproval
	if result := s.call(t, "bracket_plan_approve", approve); !result.IsError ||
		!strings.Contains(result.text(), "pickle_live_approval_requires_confirmation_code") {
		t.Fatalf("live refusal reason: %s", result.text())
	}
	store.approvalErr = nil
	create["account"] = bracketplans.MockAccount
	create["plan_id"] = "7a0bc181-5a55-40e6-b895-c4c32a868404"
	result = s.call(t, "bracket_plan_create", create)
	if err := json.Unmarshal(result.StructuredContent, &review); err != nil {
		t.Fatalf("mock create: %s, %v", result.text(), err)
	}
	approve["plan_id"], approve["plan_version"], approve["plan_sha256"] = review.ID, review.Version, review.SHA256
	result = s.call(t, "bracket_plan_approve", approve)
	var approval bracketplans.Approval
	if err := json.Unmarshal(result.StructuredContent, &approval); err != nil || approval.Channel != "pickle" ||
		approval.By != "operator:owner@example.com" || approval.PlanSHA256 != review.SHA256 {
		t.Fatalf("approve: %s, %v", result.text(), err)
	}
	if result := s.call(t, "bracket_plan_list", map[string]any{}); result.IsError {
		t.Fatalf("list: %s", result.text())
	}
	if result := s.call(t, "bracket_plan_cancel", map[string]any{"plan_id": review.ID}); result.IsError {
		t.Fatalf("cancel: %s", result.text())
	}
}
