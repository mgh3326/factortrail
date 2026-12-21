package board

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/bracketplans"
)

// memBracket keeps plans the way the store does: one latest version per plan,
// approval only for the version and hash named, and a cancel that stays cancelled.
type memBracket struct {
	plans     []bracketplans.Plan
	approvals []bracketplans.Approval
	cancelled []string
}

func (m *memBracket) index(id string) int {
	for i, p := range m.plans {
		if p.ID == id {
			return i
		}
	}
	return -1
}

func (m *memBracket) ListBracketPlans(_ context.Context, _ string, _ time.Time) ([]bracketplans.Plan, error) {
	return append([]bracketplans.Plan(nil), m.plans...), nil
}

func (m *memBracket) SaveBracketPlan(_ context.Context, id string, expected int, terms bracketplans.Terms, actor string) (bracketplans.Review, error) {
	if m.index(id) >= 0 {
		return bracketplans.Review{}, bracketplans.ErrConflict
	}
	if err := terms.Validate(time.Now()); err != nil {
		return bracketplans.Review{}, err
	}
	p := bracketplans.Plan{ID: id, Version: 1, Terms: terms, CreatedAt: time.Now().UTC().Truncate(time.Microsecond), CreatedBy: actor, State: bracketplans.Draft}
	m.plans = append(m.plans, p)
	return p.ReviewForApproval()
}

func (m *memBracket) ApproveBracketPlan(_ context.Context, id string, version int, sha, actor, channel string) (bracketplans.Approval, error) {
	i := m.index(id)
	if i < 0 {
		return bracketplans.Approval{}, bracketplans.ErrNotFound
	}
	p := &m.plans[i]
	review, err := p.ReviewForApproval()
	if err != nil {
		return bracketplans.Approval{}, err
	}
	if p.Version != version || review.SHA256 != sha {
		return bracketplans.Approval{}, bracketplans.ErrConflict
	}
	if p.State == bracketplans.Cancelled || p.State == bracketplans.Expired {
		return bracketplans.Approval{}, bracketplans.ErrInactive
	}
	if p.Approval != nil {
		return *p.Approval, nil
	}
	a := bracketplans.Approval{ID: uuid.NewString(), By: actor, At: time.Now().UTC(), Channel: channel, PlanVersion: version, PlanSHA256: sha}
	p.Approval, p.State = &a, bracketplans.Approved
	m.approvals = append(m.approvals, a)
	return a, nil
}

func (m *memBracket) CancelBracketPlan(_ context.Context, id, _ string) error {
	i := m.index(id)
	if i < 0 {
		return bracketplans.ErrNotFound
	}
	if m.plans[i].State == bracketplans.Cancelled {
		return nil
	}
	if m.plans[i].State == bracketplans.Expired {
		return bracketplans.ErrInactive
	}
	m.plans[i].State = bracketplans.Cancelled
	m.cancelled = append(m.cancelled, id)
	return nil
}

func bracketHandler(t *testing.T, store BracketPlanStore) http.Handler {
	t.Helper()
	h, err := New(nil, WithBracketPlans(store))
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func validBracketForm(id string) url.Values {
	return url.Values{
		"plan_id": {id}, "account": {"kis_mock"}, "market": {"kr"}, "venue": {"KRX"}, "symbol": {"005930"},
		"quantity": {"2"}, "entry_price": {"100.00"}, "entry_trigger": {"ask_at_or_below"},
		"stop_price": {"99.50"}, "target_price": {"101.00"},
		"valid_until": {time.Now().Add(72 * time.Hour).In(bracketPlanKST).Format(bracketPlanTimeLayout)},
	}
}

func TestBracketPlansNeedOperatorIdentity(t *testing.T) {
	mem := &memBracket{}
	h := bracketHandler(t, mem)
	// A service token carries no operator email, so it must be refused like an anonymous caller.
	service := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Service: "automation"})))
	})
	id := uuid.NewString()
	for _, tc := range []struct {
		method, path string
		form         url.Values
	}{
		{http.MethodGet, "/bracket-plans", nil},
		{http.MethodGet, "/bracket-plans/new", nil},
		{http.MethodPost, "/bracket-plans/new", validBracketForm(id)},
		{http.MethodGet, "/bracket-plans/" + id, nil},
		{http.MethodPost, "/bracket-plans/" + id + "/approve", url.Values{"plan_version": {"1"}, "plan_sha256": {"x"}}},
		{http.MethodPost, "/bracket-plans/" + id + "/cancel", nil},
	} {
		for name, handler := range map[string]http.Handler{"anonymous": h, "service token": service} {
			var code int
			if tc.method == http.MethodPost {
				code = postChart(handler, tc.path, tc.form, false, sameOriginHeader).Code
			} else {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
				code = w.Code
			}
			if code != http.StatusNotFound {
				t.Errorf("%s %s as %s = %d, want 404", tc.method, tc.path, name, code)
			}
		}
	}
	if len(mem.plans) != 0 || len(mem.approvals) != 0 || len(mem.cancelled) != 0 {
		t.Errorf("refused requests changed the store: plans=%d approvals=%d cancelled=%d", len(mem.plans), len(mem.approvals), len(mem.cancelled))
	}
}

func TestBracketPlanCreateShowsFieldMessages(t *testing.T) {
	mem := &memBracket{}
	op := withOperator(bracketHandler(t, mem), "op@example.com")
	form := validBracketForm(uuid.NewString())
	form.Set("symbol", "12")
	form.Set("quantity", "1.5")
	form.Set("target_price", "99")
	w := postChart(op, "/bracket-plans/new", form, false, sameOriginHeader)
	if w.Code != http.StatusUnprocessableEntity {
		t.Fatalf("invalid plan returned %d, want 422. Body: %s", w.Code, w.Body.String())
	}
	requireText(t, w.Body.String(),
		"국내 종목은 6자리 코드입니다(예: 005930).",
		"국내·미국 주식 수량은 정수여야 합니다.",
		"목표가는 진입가보다 높아야 합니다.",
		`name="symbol" required maxlength="64" value="12"`)
	if len(mem.plans) != 0 {
		t.Errorf("invalid plan was stored: %d", len(mem.plans))
	}
}

func TestBracketPlanCreateApproveRecordsBoardChannel(t *testing.T) {
	mem := &memBracket{}
	op := withOperator(bracketHandler(t, mem), "op@example.com")
	id := uuid.NewString()
	w := postChart(op, "/bracket-plans/new", validBracketForm(id), false, sameOriginHeader)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/bracket-plans/"+id {
		t.Fatalf("create = %d %q, want 303 to the plan", w.Code, w.Header().Get("Location"))
	}
	review, err := mem.plans[0].ReviewForApproval()
	if err != nil {
		t.Fatal(err)
	}
	detail := request(t, op, http.MethodGet, "/bracket-plans/"+id, false, http.StatusOK)
	// html/template escapes the quotes of the canonical JSON inside <pre>.
	escaped := strings.ReplaceAll(review.CanonicalPlan, `"`, "&#34;")
	requireText(t, detail, escaped, review.SHA256,
		`name="plan_version" value="1"`, `name="plan_sha256" value="`+review.SHA256+`"`)

	// A stale version and a wrong hash are both refused, and neither records an approval.
	stale := postChart(op, "/bracket-plans/"+id+"/approve", url.Values{"plan_version": {"2"}, "plan_sha256": {review.SHA256}}, false, sameOriginHeader)
	if stale.Code != http.StatusConflict {
		t.Errorf("stale version approve = %d, want 409", stale.Code)
	}
	wrong := postChart(op, "/bracket-plans/"+id+"/approve", url.Values{"plan_version": {"1"}, "plan_sha256": {strings.Repeat("0", 64)}}, false, sameOriginHeader)
	if wrong.Code != http.StatusConflict {
		t.Errorf("wrong hash approve = %d, want 409", wrong.Code)
	}
	if len(mem.approvals) != 0 {
		t.Fatalf("refused approvals were recorded: %+v", mem.approvals)
	}

	ok := postChart(op, "/bracket-plans/"+id+"/approve", url.Values{"plan_version": {"1"}, "plan_sha256": {review.SHA256}}, false, sameOriginHeader)
	if ok.Code != http.StatusSeeOther {
		t.Fatalf("approve = %d, want 303. Body: %s", ok.Code, ok.Body.String())
	}
	if len(mem.approvals) != 1 {
		t.Fatalf("approvals = %d, want 1", len(mem.approvals))
	}
	a := mem.approvals[0]
	if a.Channel != "board" || a.PlanVersion != 1 || a.PlanSHA256 != review.SHA256 || a.By != "operator:op@example.com" {
		t.Errorf("approval = %+v, want board channel, version 1, the reviewed hash, and the operator", a)
	}
	list := request(t, op, http.MethodGet, "/bracket-plans", false, http.StatusOK)
	requireText(t, list, "승인됨", "채널 보드")
}

func TestBracketPlanCancelIsRecordedAndStopsApproval(t *testing.T) {
	mem := &memBracket{}
	op := withOperator(bracketHandler(t, mem), "op@example.com")
	id := uuid.NewString()
	postChart(op, "/bracket-plans/new", validBracketForm(id), false, sameOriginHeader)

	noOrigin := postChart(op, "/bracket-plans/"+id+"/cancel", nil, false, "")
	if noOrigin.Code != http.StatusForbidden || len(mem.cancelled) != 0 {
		t.Fatalf("cancel without same origin = %d, cancelled=%v; want 403 and no record", noOrigin.Code, mem.cancelled)
	}
	w := postChart(op, "/bracket-plans/"+id+"/cancel", nil, false, sameOriginHeader)
	if w.Code != http.StatusSeeOther {
		t.Fatalf("cancel = %d, want 303", w.Code)
	}
	if len(mem.cancelled) != 1 || mem.cancelled[0] != id {
		t.Fatalf("cancelled = %v, want [%s]", mem.cancelled, id)
	}
	requireText(t, request(t, op, http.MethodGet, "/bracket-plans", false, http.StatusOK), "취소됨")

	review, _ := mem.plans[0].ReviewForApproval()
	late := postChart(op, "/bracket-plans/"+id+"/approve", url.Values{"plan_version": {"1"}, "plan_sha256": {review.SHA256}}, false, sameOriginHeader)
	if late.Code != http.StatusConflict || len(mem.approvals) != 0 {
		t.Errorf("approve after cancel = %d, approvals=%d; want 409 and none", late.Code, len(mem.approvals))
	}
}

func TestBracketPlanUnknownIDIsNotFound(t *testing.T) {
	op := withOperator(bracketHandler(t, &memBracket{}), "op@example.com")
	request(t, op, http.MethodGet, "/bracket-plans/"+uuid.NewString(), false, http.StatusNotFound)
}
