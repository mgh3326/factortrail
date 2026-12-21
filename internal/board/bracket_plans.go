package board

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/bracketplans"
)

// BracketPlanStore is the bracket plan storage the pages use. The actor is
// "operator:<email>" from the verified Access identity of the request.
type BracketPlanStore interface {
	ListBracketPlans(context.Context, string, time.Time) ([]bracketplans.Plan, error)
	SaveBracketPlan(context.Context, string, int, bracketplans.Terms, string) (bracketplans.Review, error)
	ApproveBracketPlan(context.Context, string, int, string, string, string) (bracketplans.Approval, error)
	CancelBracketPlan(context.Context, string, string) error
}

// WithBracketPlans enables the bracket plan pages: create a plan, read its
// canonical form, approve that exact version on the board, and cancel it.
// Without it the pages do not exist.
func WithBracketPlans(store BracketPlanStore) Option {
	return func(s *server) { s.bracket = store }
}

// bracketPlanKST reads and shows the operator's valid_until times. Korea has
// no daylight saving time, so a fixed offset is exact.
var bracketPlanKST = time.FixedZone("KST", 9*60*60)

const bracketPlanTimeLayout = "2006-01-02T15:04"

var bracketStateLabel = map[string]string{
	bracketplans.Draft:     "초안",
	bracketplans.Approved:  "승인됨",
	bracketplans.Cancelled: "취소됨",
	bracketplans.Expired:   "만료됨",
}

var bracketChannelLabel = map[string]string{"board": "보드", "pickle": "Pickle"}

// bracketPlanRow is one plan as the list and the detail show it.
type bracketPlanRow struct {
	Plan       bracketplans.Plan
	State      string
	ValidUntil string
	Approval   string
	Execution  string
}

func newBracketPlanRow(p bracketplans.Plan) bracketPlanRow {
	row := bracketPlanRow{
		Plan:       p,
		State:      bracketStateLabel[p.State],
		ValidUntil: p.ValidUntil.In(bracketPlanKST).Format("2006-01-02 15:04") + " KST",
		Approval:   "미승인",
		// The execution report source is chosen in hk 9560; until it is read
		// here the page says so instead of showing a guess.
		Execution: "아직 연결되지 않음 (hk 9560)",
	}
	if p.Approval != nil {
		row.Approval = "승인 · 채널 " + bracketChannelLabel[p.Approval.Channel] + " · v" + strconv.Itoa(p.Approval.PlanVersion) +
			" · " + p.Approval.At.In(bracketPlanKST).Format("2006-01-02 15:04") + " KST"
	}
	return row
}

type bracketPlanDetail struct {
	Row        bracketPlanRow
	Review     bracketplans.Review
	CanApprove bool
	CanCancel  bool
	Notice     string
}

// bracketFormPage is the create form. Field carries one message per broken
// field; Summary lists them in form order.
type bracketFormPage struct {
	ID      string
	Values  url.Values
	Summary []string
	Field   map[string]string
	Error   string
}

// bracketOperator answers 404 without a verified operator identity, as the
// other operator pages do, and returns the actor the store records.
func (s server) bracketOperator(w http.ResponseWriter, r *http.Request) (string, bool) {
	w.Header().Set("Cache-Control", "no-store")
	// These pages post plain forms; same-origin keeps the real Origin (see orderOperator).
	w.Header().Set("Referrer-Policy", "same-origin")
	identity, ok := auth.IdentityFrom(r.Context())
	if !ok || strings.TrimSpace(identity.Email) == "" {
		http.NotFound(w, r)
		return "", false
	}
	return "operator:" + auth.PrincipalKey(identity.Email), true
}

// bracketPoster is bracketOperator for a POST, which also needs a same-origin Origin.
func (s server) bracketPoster(w http.ResponseWriter, r *http.Request) (string, bool) {
	actor, ok := s.bracketOperator(w, r)
	if !ok {
		return "", false
	}
	if !sameOrigin(r) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return "", false
	}
	return actor, true
}

func (s server) bracketPlansPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.bracketOperator(w, r); !ok {
		return
	}
	plans, err := s.bracket.ListBracketPlans(r.Context(), "", time.Now().UTC())
	if err != nil {
		s.bracketMessage(w, r, "브래킷 계획을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	sort.SliceStable(plans, func(i, j int) bool { return plans[i].CreatedAt.After(plans[j].CreatedAt) })
	rows := make([]bracketPlanRow, 0, len(plans))
	for _, p := range plans {
		rows = append(rows, newBracketPlanRow(p))
	}
	s.render(w, r, "bracket-plans", rows, http.StatusOK)
}

func (s server) bracketPlanForm(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.bracketOperator(w, r); !ok {
		return
	}
	// The ID is fixed per form, so a retried submit reaches the same plan.
	s.renderBracketForm(w, r, bracketFormPage{
		ID: uuid.NewString(),
		Values: url.Values{
			"account": {bracketplans.MockAccount}, "market": {"kr"}, "venue": {"KRX"},
			"entry_trigger": {"ask_at_or_below"},
		},
	}, http.StatusOK)
}

func (s server) bracketPlanCreate(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.bracketPoster(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	id := r.PostForm.Get("plan_id")
	if _, err := uuid.Parse(id); err != nil {
		id = uuid.NewString()
	}
	page := bracketFormPage{ID: id, Values: r.PostForm}
	terms, problems := bracketTermsFromForm(r.PostForm, time.Now())
	if len(problems) > 0 {
		page.setProblems(problems)
		s.renderBracketForm(w, r, page, http.StatusUnprocessableEntity)
		return
	}
	review, err := s.bracket.SaveBracketPlan(r.Context(), id, 0, terms, actor)
	switch {
	case err == nil:
		http.Redirect(w, r, "/bracket-plans/"+review.ID, http.StatusSeeOther)
	case errors.Is(err, bracketplans.ErrConflict):
		// The ID already holds a different plan: a new ID keeps the old one intact.
		page.ID = uuid.NewString()
		page.Error = "이 계획 ID는 이미 다른 내용으로 저장되었습니다. 새 계획으로 다시 입력하세요."
		s.renderBracketForm(w, r, page, http.StatusConflict)
	case errors.Is(err, bracketplans.ErrInvalid):
		page.Error = "입력 값을 다시 확인하세요."
		s.renderBracketForm(w, r, page, http.StatusUnprocessableEntity)
	default:
		// Keep the ID: submitting the same values again returns this plan.
		page.Error = "계획을 저장하지 못했습니다. 같은 값으로 다시 제출하면 같은 계획으로 처리됩니다."
		s.renderBracketForm(w, r, page, http.StatusServiceUnavailable)
	}
}

func (s server) bracketPlanDetailPage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.bracketOperator(w, r); !ok {
		return
	}
	p, found, err := s.findBracketPlan(r)
	if err != nil {
		s.bracketMessage(w, r, "브래킷 계획을 불러오지 못했습니다.", http.StatusServiceUnavailable)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	s.renderBracketDetail(w, r, p, "", http.StatusOK)
}

// findBracketPlan returns the latest version of the plan named in the path.
func (s server) findBracketPlan(r *http.Request) (bracketplans.Plan, bool, error) {
	plans, err := s.bracket.ListBracketPlans(r.Context(), "", time.Now().UTC())
	if err != nil {
		return bracketplans.Plan{}, false, err
	}
	id := r.PathValue("id")
	for _, p := range plans {
		if p.ID == id {
			return p, true, nil
		}
	}
	return bracketplans.Plan{}, false, nil
}

func (s server) renderBracketDetail(w http.ResponseWriter, r *http.Request, p bracketplans.Plan, notice string, status int) {
	review, err := p.ReviewForApproval()
	if err != nil {
		http.Error(w, "Internal Server Error", http.StatusInternalServerError)
		return
	}
	s.render(w, r, "bracket-plan-detail", bracketPlanDetail{
		Row:        newBracketPlanRow(p),
		Review:     review,
		CanApprove: p.State == bracketplans.Draft,
		CanCancel:  p.State == bracketplans.Draft || p.State == bracketplans.Approved,
		Notice:     notice,
	}, status)
}

// bracketPlanApprove records the approval of the version and hash the operator
// saw. The store refuses any other version or hash.
func (s server) bracketPlanApprove(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.bracketPoster(w, r)
	if !ok {
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := r.ParseForm(); err != nil {
		http.Error(w, "잘못된 요청입니다.", http.StatusBadRequest)
		return
	}
	// A missing or malformed version parses to 0, which the store reports as invalid.
	version, _ := strconv.Atoi(r.PostForm.Get("plan_version"))
	id := r.PathValue("id")
	if _, err := s.bracket.ApproveBracketPlan(r.Context(), id, version, r.PostForm.Get("plan_sha256"), actor, "board"); err != nil {
		s.bracketFailure(w, r, err)
		return
	}
	http.Redirect(w, r, "/bracket-plans/"+id, http.StatusSeeOther)
}

func (s server) bracketPlanCancel(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.bracketPoster(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if err := s.bracket.CancelBracketPlan(r.Context(), id, actor); err != nil {
		s.bracketFailure(w, r, err)
		return
	}
	http.Redirect(w, r, "/bracket-plans/"+id, http.StatusSeeOther)
}

// bracketFailure answers a refused approval or cancel with the reason, not the store's text.
func (s server) bracketFailure(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, bracketplans.ErrNotFound):
		http.NotFound(w, r)
	case errors.Is(err, bracketplans.ErrConflict):
		s.bracketMessage(w, r, "승인 화면을 연 뒤 계획이 바뀌었습니다. 계획을 다시 확인한 뒤 승인하세요.", http.StatusConflict)
	case errors.Is(err, bracketplans.ErrInactive):
		s.bracketMessage(w, r, "취소되었거나 만료된 계획입니다. 승인하거나 취소를 다시 기록할 수 없습니다.", http.StatusConflict)
	case errors.Is(err, bracketplans.ErrInvalid):
		s.bracketMessage(w, r, "요청 값이 올바르지 않습니다.", http.StatusUnprocessableEntity)
	default:
		s.bracketMessage(w, r, "브래킷 계획을 기록하지 못했습니다. 잠시 뒤 다시 시도하세요.", http.StatusServiceUnavailable)
	}
}

func (s server) bracketMessage(w http.ResponseWriter, r *http.Request, message string, status int) {
	s.render(w, r, "bracket-plan-message", message, status)
}

func (s server) renderBracketForm(w http.ResponseWriter, r *http.Request, page bracketFormPage, status int) {
	s.render(w, r, "bracket-plan-form", page, status)
}

func (p *bracketFormPage) setProblems(problems []bracketplans.FieldProblem) {
	p.Field = make(map[string]string, len(problems))
	for _, problem := range problems {
		p.Summary = append(p.Summary, problem.Message)
		p.Field[problem.Field] = problem.Message
	}
}

// bracketTermsFromForm reads the form into plan terms. valid_until is typed in
// KST and stored in UTC. The first message per field wins.
func bracketTermsFromForm(values url.Values, now time.Time) (bracketplans.Terms, []bracketplans.FieldProblem) {
	terms := bracketplans.Terms{
		Account:     values.Get("account"),
		Market:      values.Get("market"),
		Venue:       strings.TrimSpace(values.Get("venue")),
		Symbol:      strings.ToUpper(strings.TrimSpace(values.Get("symbol"))),
		Side:        "buy",
		Quantity:    strings.TrimSpace(values.Get("quantity")),
		Entry:       bracketplans.Entry{Type: "limit", Price: strings.TrimSpace(values.Get("entry_price")), Trigger: values.Get("entry_trigger")},
		StopPrice:   strings.TrimSpace(values.Get("stop_price")),
		TargetPrice: strings.TrimSpace(values.Get("target_price")),
	}
	var problems []bracketplans.FieldProblem
	if raw := strings.TrimSpace(values.Get("valid_until")); raw == "" {
		problems = append(problems, bracketplans.FieldProblem{Field: "valid_until", Message: "유효기간을 입력하세요."})
	} else if at, err := time.ParseInLocation(bracketPlanTimeLayout, raw, bracketPlanKST); err != nil {
		problems = append(problems, bracketplans.FieldProblem{Field: "valid_until", Message: "유효기간은 날짜와 시각(KST)으로 입력하세요."})
	} else {
		terms.ValidUntil = at.UTC()
	}
	seen := make(map[string]bool, len(problems))
	for _, p := range problems {
		seen[p.Field] = true
	}
	for _, p := range terms.Problems(now) {
		if !seen[p.Field] {
			seen[p.Field] = true
			problems = append(problems, p)
		}
	}
	return terms, problems
}
