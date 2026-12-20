package board

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const orderProposalID = "00000000-0000-0000-0000-000000008471"

const (
	atPending      = "GET /trading/api/order-approvals/pending"
	atDetail       = "GET /trading/api/order-approvals/" + orderProposalID
	atApprove      = "POST /trading/api/order-approvals/" + orderProposalID + "/approve"
	atDeny         = "POST /trading/api/order-approvals/" + orderProposalID + "/deny"
	atLossCut      = "POST /trading/api/order-approvals/" + orderProposalID + "/loss-cut-confirm"
	atOrderPreview = "GET /trading/api/order-requests/preview"
	atOrderCreate  = "POST /trading/api/order-requests"
	atPlans        = "GET /trading/api/level-plans/v2"
)

func approvalItemJSON(nonce, hash, extra string) string {
	item := `{"proposal_id":"` + orderProposalID + `","symbol":"005930","market":"equity_kr","account_mode":"kis_live","broker_account_id":null,
	"side":"sell","order_type":"limit","action":"place","exit_intent":null,"requires_two_step":false,"card_kind":"manual","lifecycle_state":"proposed",
	"rungs":[{"rung_index":0,"side":"sell","quantity":"10","limit_price":"70000","notional":"700000","state":"pending_approval","broker_order_id":null,"filled_qty":null,"void_reason":null,"distance_pct":null}],
	"total_quantity":"10","total_notional":"700000","distance_pct":null,"distance_price_asof":null,"tier":null,"caveats":[],
	"valid_until":"2026-12-07T15:30:00+09:00","expires_in_seconds":3900,"approved_at":null,"approved_by_channel":null,"commit_lease_active":false,"actionable":true,"block_reason":null,
	"nonce":"` + nonce + `","approval_hash":"` + hash + `","approval_channel":"board"}`
	if extra != "" {
		item = strings.TrimSuffix(item, "}") + "," + extra + "}"
	}
	return item
}

func approvalDetailJSON(item string) string {
	return `{"as_of":"2026-12-07T10:00:00+09:00","item":` + item + `}`
}

const upstreamLegacyMinuteTable = "research." + "kr_candles_1m"

const previewOrderJSON = `{"market":"kr","symbol":"005930","session":"krx_regular","venue":"KRX","side":"buy","leg":"entry","order_type":"limit","limit_price":"70000","quantity":"10","notional":"700000","quote_currency":"KRW",
"estimated_cost":{"basis":"estimated","round_trip_cost_bps":"36","amount":"2520","currency":"KRW","policy_version":"7"},"estimated_cost_reason":null,"expiry":"2026-12-11T23:59:00+09:00","invalidation_price":"66000","stop_price":"67000","sell_target_price":"76000","strategy":"level_plan.r1"}`

func previewJSON(account, kind, refusal string) string {
	quoted := func(v string) string {
		if v == "" {
			return "null"
		}
		return `"` + v + `"`
	}
	if refusal == "" {
		refusal = "null"
	}
	return `{"success":true,"plan":{"market":"kr","plan_id":101,"plan_version":3,"latest_plan_version":3,"batch_id":7,"scoring_run_id":null,"symbol":"005930","state":"active","reason_code":null,"side":"buy","session":"krx_regular","venue":"KRX","account_type":"live","mock_only":false,"rule_version":"r1","expiry":"2026-12-11T23:59:00+09:00"},
	"accounts":[{"account":"kis_live","account_type":"live","refusal":null},{"account":"kis_mock","account_type":"mock","refusal":null},{"account":"toss_live","account_type":"live","refusal":{"error":"plan_mock_only","remedies":["watchlist_add_enables_live_next_plan"]}}],
	"account":` + quoted(account) + `,"account_type":` + quoted(kind) + `,"refusal":` + refusal + `,"order":` + previewOrderJSON + `,
	"quote":{"price":"70200","basis":"minute_bar_close","bar_start":"2026-12-07T09:58:00+09:00","first_received_at":"2026-12-07T09:59:05+09:00","venue":"KRX","source":"KIS","table":"` + upstreamLegacyMinuteTable + `"},"quote_reason":null}`
}

func createResultJSON(requestID, account, kind, outcome, proposal, detail string) string {
	return `{"success":true,"request_id":"` + requestID + `","replayed":false,"plan_id":101,"plan_version":3,"account":"` + account + `","account_type":"` + kind + `","outcome":"` + outcome + `","proposal_id":` + proposal + `,"approval_channel":null,"mock_ref":null,"order":` + previewOrderJSON + `,"detail":` + detail + `}`
}

func planBatchJSON(market string, rows ...string) string {
	return `{"success":true,"schema_version":"level-plans/v2","market":"` + market + `","batch_id":7,"session_date":"2026-12-07","cutoff_at":"2026-12-06T19:50:00+09:00","plans":[` + strings.Join(rows, ",") + `]}`
}

func planRowJSON(id, side, state string) string {
	return `{"plan_id":` + id + `,"plan_version":3,"symbol":"005930","state":"` + state + `","reason_code":null,"side":"` + side + `","session":"krx_regular","venue":"KRX","account_type":"live","quote_currency":"KRW","mock_only":false,"order_price":{"lower_bound":"70000","upper_bound":"70500"},"quantity":"10","notional":"700000","expiry":"2026-12-11T23:59:00+09:00","invalidation_price":null,"stop_price":"67000","sell_target_price":"76000"}`
}

type atReply struct {
	status int
	body   string
}

type atCall struct {
	Line, Query, Body, Token, Email, LevelToken string
}

// orderAT is a fake AT: replies are queued per "METHOD path[?market]"; the last
// reply of a queue repeats.
type orderAT struct {
	mu      sync.Mutex
	replies map[string][]atReply
	calls   []atCall
}

func (f *orderAT) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	line := r.Method + " " + r.URL.Path
	f.calls = append(f.calls, atCall{line, r.URL.RawQuery, string(body), r.Header.Get("X-Order-Approval-Token"), r.Header.Get("X-Operator-Email"), r.Header.Get("X-Level-Plans-Token")})
	if line == atPlans {
		line += "?" + r.URL.Query().Get("market")
	}
	queue := f.replies[line]
	if len(queue) == 0 {
		w.WriteHeader(http.StatusTeapot)
		return
	}
	if len(queue) > 1 {
		f.replies[line] = queue[1:]
	}
	if queue[0].status != 0 {
		w.WriteHeader(queue[0].status)
	}
	io.WriteString(w, queue[0].body)
}

func (f *orderAT) on(line string, replies ...atReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.replies[line] = replies
}

func (f *orderAT) ok(line, body string) { f.on(line, atReply{body: body}) }

func (f *orderAT) seen() []atCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]atCall(nil), f.calls...)
}

func (f *orderAT) posts() []atCall {
	var posts []atCall
	for _, call := range f.seen() {
		if strings.HasPrefix(call.Line, "POST ") {
			posts = append(posts, call)
		}
	}
	return posts
}

func (f *orderAT) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
}

func newOrderBoard(t *testing.T, levelToken string, source *fixture) (http.Handler, *orderAT) {
	t.Helper()
	fake := &orderAT{replies: map[string][]atReply{}}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := at.NewOrderBoard(srv.URL, "approval-token", levelToken)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(source, WithOrderBoard(client))
	if err != nil {
		t.Fatal(err)
	}
	return h, fake
}

func wantPage(t *testing.T, rec *httptest.ResponseRecorder, status int, texts ...string) string {
	t.Helper()
	body := rec.Body.String()
	if rec.Code != status {
		t.Fatalf("status %d, want %d. Body: %s", rec.Code, status, body)
	}
	requireText(t, body, texts...)
	return body
}

// wantPost checks one decision POST: AT's path, the board token, the Access
// email and the exact body.
func wantPost(t *testing.T, fake *orderAT, line, body string) {
	t.Helper()
	posts := fake.posts()
	if len(posts) != 1 {
		t.Fatalf("posts = %+v, want one", posts)
	}
	p := posts[0]
	if p.Line != line || p.Body != body || p.Token != "approval-token" || p.Email != "operator@example.com" || p.LevelToken != "" {
		t.Fatalf("post = %+v; want %s %s", p, line, body)
	}
}

// hidden returns the value of a hidden form field of the page.
func hidden(t *testing.T, body, name string) string {
	t.Helper()
	m := regexp.MustCompile(`name="` + name + `" value="([^"]*)"`).FindStringSubmatch(body)
	if m == nil {
		t.Fatalf("page lacks field %s: %s", name, body)
	}
	return m[1]
}

func decisionForm(extra ...string) url.Values {
	form := url.Values{"id": {orderProposalID}, "nonce": {"nonce-1"}, "approval_hash": {"hash-1"}}
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	return form
}

func TestApprovalInboxAndDetail(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.ok(atPending, `{"as_of":"2026-12-07T10:00:00+09:00","count":1,"items":[`+approvalItemJSON("nonce-1", "hash-1", "")+`]}`)
	fake.ok(atDetail, approvalDetailJSON(approvalItemJSON("nonce-1", "hash-1", "")))
	wantPage(t, get(h, "/order-approvals"), 200, "승인함", "005930", "kis_live", "매도", "700,000", "1시간 5분", `href="/order-approvals/proposal?id=`+orderProposalID+`"`, `href="/order-approvals">승인함`)
	body := wantPage(t, get(h, "/order-approvals/proposal?id="+orderProposalID), 200, "승인 상세", "70,000", "승인 대기", `value="approve"`, `value="deny"`)
	rejectText(t, body, "nonce-1", "hash-1", "미제공 %", "현재가 대비 미제공")
	// A quantity is shown as AT sent it: grouped and without padding, never rounded.
	fake.ok(atDetail, approvalDetailJSON(strings.ReplaceAll(approvalItemJSON("nonce-1", "hash-1", `"distance_pct":"-1.25","market":"equity_us"`), `"quantity":"10"`, `"quantity":"1234.50000000"`)))
	wantPage(t, get(h, "/order-approvals/proposal?id="+orderProposalID), 200, "1,234.5", "-1.25 %")
	fake.ok(atDetail, approvalDetailJSON(approvalItemJSON("nonce-1", "hash-1", "")))
	for _, call := range fake.seen() {
		if call.Token != "approval-token" || call.Email != "operator@example.com" || call.Body != "" {
			t.Fatalf("read call = %+v", call)
		}
	}
	if len(fake.posts()) != 0 {
		t.Fatal("viewing posted to AT")
	}

	fake.ok(atDetail, approvalDetailJSON(approvalItemJSON("", "hash-1", `"actionable":false,"block_reason":"nonce_used","nonce":null`)))
	body = wantPage(t, get(h, "/order-approvals/proposal?id="+orderProposalID), 200, "지금은 승인·거부할 수 없습니다", "이미 사용한 승인 요청입니다")
	rejectText(t, body, `value="approve"`, `value="deny"`)
	wantPage(t, get(h, "/order-approvals/confirm?id="+orderProposalID+"&action=approve"), 409, "지금은 승인할 수 없습니다", "이미 사용한 승인 요청입니다")

	fake.ok(atPending, `{"as_of":"2026-12-07T10:00:00+09:00","count":0,"items":[]}`)
	wantPage(t, get(h, "/order-approvals"), 200, "승인 대기 중인 제안이 없습니다")
}

func TestApproveAndDenyAreTwoClicks(t *testing.T) {
	for _, action := range []struct{ name, line, answer, headline string }{
		{"approve", atApprove, `{"handled":true,"reason":"approved","rung_results":[{"rung_index":0,"result":"submitted_acked"}]}`, "승인했고 주문이 접수되었습니다"},
		{"approve", atApprove, `{"handled":true,"reason":"approved","rung_results":[{"rung_index":0,"result":"guard_blocked"}]}`, "승인 처리됐지만 접수된 주문이 없습니다"},
		{"approve", atApprove, `{"handled":true,"reason":"needs_reconfirm","rung_results":[{"rung_index":0,"result":"needs_reconfirm"}]}`, "재확인이 필요합니다"},
		{"deny", atDeny, `{"handled":true,"reason":"denied","rejected_rungs":[0]}`, "거부했습니다"},
	} {
		h, fake := newOrderBoard(t, "", &fixture{})
		fake.ok(atDetail, approvalDetailJSON(approvalItemJSON("nonce-1", "hash-1", "")))
		fake.ok(action.line, action.answer)
		body := wantPage(t, get(h, "/order-approvals/confirm?id="+orderProposalID+"&action="+action.name), 200,
			`action="/order-approvals/`+action.name+`"`, "operator@example.com")
		if len(fake.posts()) != 0 {
			t.Fatal("the confirm page posted to AT")
		}
		form := url.Values{"id": {hidden(t, body, "id")}, "nonce": {hidden(t, body, "nonce")}, "approval_hash": {hidden(t, body, "approval_hash")},
			// A client-named operator is ignored.
			"operator_email": {"intruder@example.com"}, "confirmation_token": {"injected"}}
		rec := post(h, "/order-approvals/"+action.name, form, func(r *http.Request) { r.Header.Set("X-Operator-Email", "intruder@example.com") })
		wantPage(t, rec, 200, action.headline)
		wantPost(t, fake, action.line, `{"nonce":"nonce-1","approval_hash":"hash-1"}`)
	}
}

func TestLossCutNeedsTheSecondConfirmPage(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	first := approvalItemJSON("nonce-1", "hash-1", `"requires_two_step":true,"exit_intent":"loss_cut"`)
	second := approvalItemJSON("nonce-2", "hash-2", `"requires_two_step":true,"exit_intent":"loss_cut","card_kind":"loss_cut_confirmation","actionable":false,"block_reason":"not_human_card"`)
	fake.on(atDetail, atReply{body: approvalDetailJSON(first)}, atReply{body: approvalDetailJSON(second)})
	fake.ok(atApprove, `{"handled":true,"reason":"loss_cut_confirmation_required","proposal_id":"`+orderProposalID+`","confirmation_token":"confirm-token-1"}`)
	fake.ok(atLossCut, `{"handled":true,"reason":"approved","rung_results":[{"rung_index":0,"result":"submitted_resting"}]}`)

	wantPage(t, get(h, "/order-approvals/confirm?id="+orderProposalID+"&action=approve"), 200, "손실 매도 1차 확인", "손실 매도 (loss_cut)")
	page := wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 200, "손실 매도 2차 확인", `action="/order-approvals/loss-cut-confirm"`)
	wantPost(t, fake, atApprove, `{"nonce":"nonce-1","approval_hash":"hash-1"}`)
	fake.reset()
	form := url.Values{}
	for _, name := range []string{"id", "nonce", "approval_hash", "confirmation_token"} {
		form.Set(name, hidden(t, page, name))
	}
	wantPage(t, post(h, "/order-approvals/loss-cut-confirm", form), 200, "승인했고 주문이 접수되었습니다")
	wantPost(t, fake, atLossCut, `{"nonce":"nonce-2","approval_hash":"hash-2","confirmation_token":"confirm-token-1"}`)
}

func TestLossCutKeepsTheTokenWhenTheSecondReadFails(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.on(atDetail, atReply{status: 500, body: "boom"}, atReply{body: approvalDetailJSON(approvalItemJSON("nonce-2", "hash-2", ""))})
	fake.ok(atApprove, `{"handled":true,"reason":"loss_cut_confirmation_required","confirmation_token":"confirm-token-1"}`)
	// Not a gateway status: a proxy could replace that page and its form.
	page := wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 409, "아직 주문은 확정되지 않았습니다", `action="/order-approvals/loss-cut-review"`)
	rejectText(t, page, "처리 여부를 알 수 없습니다")
	fake.reset()
	again := post(h, "/order-approvals/loss-cut-review", url.Values{"id": {hidden(t, page, "id")}, "confirmation_token": {hidden(t, page, "confirmation_token")}})
	wantPage(t, again, 200, `action="/order-approvals/loss-cut-confirm"`, `value="confirm-token-1"`, `value="nonce-2"`)
	if len(fake.posts()) != 0 {
		t.Fatalf("re-reading decided something: %+v", fake.posts())
	}
}

func TestOrderPostsRefuseOtherOrigins(t *testing.T) {
	h, fake := newOrderBoard(t, "level-token", &fixture{})
	forms := map[string]url.Values{
		"/order-approvals/approve":          decisionForm(),
		"/order-approvals/deny":             decisionForm(),
		"/order-approvals/loss-cut-confirm": decisionForm("confirmation_token", "t"),
		"/order-approvals/loss-cut-review":  decisionForm("confirmation_token", "t"),
		"/order-requests":                   {"plan_id": {"101"}, "account": {"kis_live"}, "request_id": {strings.Repeat("a", 32)}},
	}
	for path, form := range forms {
		for name, mutate := range map[string]func(*http.Request){
			"no origin":      func(r *http.Request) { r.Header.Del("Origin") },
			"foreign origin": func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") },
			"null origin":    func(r *http.Request) { r.Header.Set("Origin", "null") },
		} {
			if rec := post(h, path, form, mutate); rec.Code != http.StatusNotFound {
				t.Errorf("%s %s = %d", path, name, rec.Code)
			}
		}
		// Without a verified identity nothing is sent either.
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://example.com")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s without identity = %d", path, rec.Code)
		}
	}
	if calls := fake.seen(); len(calls) != 0 {
		t.Fatalf("a refused POST reached AT: %+v", calls)
	}
}

func TestApprovalPagesShowEveryRefusalInKorean(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	for code, reason := range at.OrderRefusalCodes {
		var reply atReply
		switch code {
		case "at_disabled":
			reply = atReply{404, `{"detail":"Not Found"}`}
		case "gate_not_configured":
			reply = atReply{403, `{"detail":"Order approval board not configured"}`}
		case "token_rejected":
			reply = atReply{401, `{"detail":"Invalid order approval token"}`}
		case "operator_not_allowed":
			reply = atReply{403, `{"detail":"Operator not allowed"}`}
		case "level_token_rejected":
			reply = atReply{401, `{"detail":"Invalid level plans token"}`}
		case "level_token_not_configured":
			reply = atReply{403, `{"detail":"Level plans token not configured"}`}
		case "timeout":
			continue
		case "schema_mismatch":
			reply = atReply{200, `{}`}
		case "validation_error":
			reply = atReply{422, `{"detail":[]}`}
		case "upstream_unavailable":
			reply = atReply{409, `{"detail":{"error":"a_code_nobody_knows"}}`}
		default:
			reply = atReply{409, `{"detail":{"error":"` + code + `"}}`}
		}
		fake.on(atApprove, reply)
		body := post(h, "/order-approvals/approve", decisionForm()).Body.String()
		if !strings.Contains(body, "<code>"+code+"</code>") || !strings.Contains(body, reason) {
			t.Errorf("%s not shown: %s", code, body)
		}
		rejectText(t, body, "a_code_nobody_knows")
	}
}

func TestGateOffIsShownAsOffAtAT(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	off := atReply{404, `{"detail":"Not Found"}`}
	for _, line := range []string{atPending, atDetail, atOrderPreview, atOrderCreate, atDeny} {
		fake.on(line, off)
	}
	for name, rec := range map[string]*httptest.ResponseRecorder{
		"inbox":           get(h, "/order-approvals"),
		"detail":          get(h, "/order-approvals/proposal?id="+orderProposalID),
		"confirm":         get(h, "/order-approvals/confirm?id="+orderProposalID+"&action=deny"),
		"deny":            post(h, "/order-approvals/deny", decisionForm()),
		"preview":         get(h, "/order-requests/preview?plan_id=101"),
		"request confirm": get(h, "/order-requests/confirm?plan_id=101&account=kis_live"),
		"create":          post(h, "/order-requests", url.Values{"plan_id": {"101"}, "account": {"kis_live"}, "request_id": {strings.Repeat("a", 32)}}),
	} {
		body := rec.Body.String()
		if !strings.Contains(body, "AT에서 꺼져 있음") || strings.Contains(body, `class="order-retry"`) {
			t.Errorf("%s (%d): %s", name, rec.Code, body)
		}
	}
}

func candidateFixture() *fixture {
	run := testRun("kr")
	run.Symbol = "005930"
	run.Boards["buy"] = []at.ScoringRow{{Symbol: run.Symbol}}
	return &fixture{run: run}
}

const candidateURL = "/symbol?market=kr&run=" + runID + "&symbol=005930"

func TestCandidateDetailOffersRequestsFromCurrentPlans(t *testing.T) {
	h, fake := newOrderBoard(t, "level-token", candidateFixture())
	body := wantPage(t, get(h, candidateURL), 200, "승인 요청 · 현재 레벨 플랜", `hx-get="/order-requests/plans?market=kr&amp;symbol=005930"`)
	if len(fake.seen()) != 0 {
		t.Fatalf("the candidate page called AT itself: %+v", fake.seen())
	}
	rejectText(t, body, "플랜 읽기 꺼져 있음")

	fake.ok(atPlans+"?kr", planBatchJSON("kr", planRowJSON("101", "buy", "active"), planRowJSON("103", "reduce", "watch")))
	fake.ok(atPlans+"?kr_nxt", `{"success":false,"error":"no_batch","market":"kr_nxt"}`)
	body = wantPage(t, get(h, "/order-requests/plans?market=kr&symbol=005930"), 200,
		"#101 v3", "#103 v3", "축소(매도)", "관찰 (watch)", "70,000 – 70,500", "AT에 저장된 레벨 플랜 배치가 없습니다")
	// Every row has the button, whatever its side or state: AT's preview judges.
	if n := strings.Count(body, "승인 요청 만들기"); n != 2 {
		t.Fatalf("%d request buttons", n)
	}
	for _, call := range fake.seen() {
		if call.Line != atPlans || call.LevelToken != "level-token" || call.Token != "" {
			t.Fatalf("plan read = %+v", call)
		}
	}

	// One market failing leaves the other's rows.
	fake.on(atPlans+"?kr_nxt", atReply{401, `{"detail":"Invalid level plans token"}`})
	wantPage(t, get(h, "/order-requests/plans?market=kr&symbol=005930"), 200, "#101 v3", "level_token_rejected", "AT가 보드의 레벨 플랜 읽기 토큰을 거부했습니다")

	// LEVEL_PLANS_ENABLED off at AT.
	fake.on(atPlans+"?kr", atReply{404, `{"detail":"Not Found"}`})
	body = wantPage(t, get(h, "/order-requests/plans?market=kr&symbol=005930"), 200, "플랜 읽기 꺼져 있음")
	rejectText(t, body, "승인 요청 만들기")
}

func TestCandidateDetailWithoutLevelTokenOrOrderBoard(t *testing.T) {
	h, fake := newOrderBoard(t, "", candidateFixture())
	body := wantPage(t, get(h, candidateURL), 200, "플랜 읽기 꺼져 있음")
	rejectText(t, body, "승인 요청 만들기", "/order-requests/plans")
	body = wantPage(t, get(h, "/order-requests/plans?market=kr&symbol=005930"), 200, "플랜 읽기 꺼져 있음")
	rejectText(t, body, "승인 요청 만들기")
	if len(fake.seen()) != 0 {
		t.Fatalf("read without a token: %+v", fake.seen())
	}

	plain := handlerFor(t, candidateFixture())
	body = request(t, plain, "GET", candidateURL, false, 200)
	rejectText(t, body, "승인 요청", "승인함", "플랜 읽기")
	for _, path := range []string{"/order-approvals", "/order-requests/preview?plan_id=101", "/order-requests/plans?market=kr&symbol=005930"} {
		if rec := get(plain, path); rec.Code != http.StatusNotFound {
			t.Errorf("%s without the order board = %d", path, rec.Code)
		}
	}
}

func TestOrderRequestPreviewAndConfirmNeverCreate(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.ok(atOrderPreview, previewJSON("", "", ""))
	body := wantPage(t, get(h, "/order-requests/preview?plan_id=101"), 200, "플랜 값", "#101 v3", "70,000", "kis_live", "실계좌 · 보드 승인", "kis_mock", "모의 · 즉시 전송",
		"모의 전용 플랜이라 실계좌 요청을 만들 수 없습니다", "계좌를 고르면")
	rejectText(t, body, "확인 화면으로</button>", `name="request_id"`)

	fake.ok(atOrderPreview, previewJSON("kis_live", "live", ""))
	wantPage(t, get(h, "/order-requests/preview?plan_id=101&account=kis_live"), 200, "보드 승인함으로 갑니다", "확인 화면으로", "추정 2,520 KRW", "70,200")
	first := wantPage(t, get(h, "/order-requests/confirm?plan_id=101&account=kis_live"), 200, "승인 요청 확인", "보드 승인함으로 갑니다", "operator@example.com")
	second := wantPage(t, get(h, "/order-requests/confirm?plan_id=101&account=kis_live"), 200)
	a, b := hidden(t, first, "request_id"), hidden(t, second, "request_id")
	if !at.ValidRequestID(a) || a == b {
		t.Fatalf("request ids %q %q", a, b)
	}

	fake.ok(atOrderPreview, previewJSON("kis_mock", "mock", ""))
	wantPage(t, get(h, "/order-requests/confirm?plan_id=101&account=kis_mock"), 200, "곧바로 모의 주문을 보냅니다", "모의 주문 보내기")

	fake.ok(atOrderPreview, previewJSON("kis_live", "live", `{"error":"plan_expired"}`))
	body = wantPage(t, get(h, "/order-requests/confirm?plan_id=101&account=kis_live"), 409, "plan_expired", "플랜 유효기간이 지났습니다")
	rejectText(t, body, `name="request_id"`)
	if len(fake.posts()) != 0 {
		t.Fatalf("viewing created a request: %+v", fake.posts())
	}
}

func TestOrderRequestResultsDifferForMockAndLive(t *testing.T) {
	id := strings.Repeat("a", 32)
	for _, c := range []struct {
		account, kind, outcome, proposal, detail string
		want, reject                             []string
	}{
		{"kis_live", "live", "pending_operator_approval", `"` + orderProposalID + `"`, `{}`,
			[]string{"보드 승인 대기", `data-result="live"`, "/order-approvals/proposal?id=" + orderProposalID}, []string{"모의 계좌 결과", "order-retry"}},
		{"kis_mock", "mock", "accepted", "null", `{"correlation_id":"c-1"}`,
			[]string{"모의 계좌 결과 · 주문 접수", `data-result="mock"`, "c-1"}, []string{"보드 승인 대기", "order-retry"}},
		{"kis_mock", "mock", "rejected", "null", `{"error_code":"insufficient_cash"}`,
			[]string{"모의 계좌 결과 · 주문 거부", "insufficient_cash"}, []string{"보드 승인 대기"}},
		{"kis_live", "live", "not_published", `"` + orderProposalID + `"`, `{"code":"EXPIRED"}`,
			[]string{"게시하지 못했습니다", "제안 유효기간이 지났습니다"}, []string{"보드 승인 대기"}},
		{"kis_live", "live", "not_published", `"` + orderProposalID + `"`, `{"code":"never_heard_of_it"}`,
			[]string{"upstream_unavailable"}, []string{"보드 승인 대기"}},
		{"kis_live", "live", "unresolved", `"` + orderProposalID + `"`, `{"error_class":"TimeoutError"}`,
			[]string{"처리 결과를 확인할 수 없습니다", `value="` + id + `"`, "order-retry"}, []string{"보드 승인 대기"}},
	} {
		h, fake := newOrderBoard(t, "", &fixture{})
		fake.ok(atOrderCreate, createResultJSON(id, c.account, c.kind, c.outcome, c.proposal, c.detail))
		rec := post(h, "/order-requests", url.Values{"plan_id": {"101"}, "account": {c.account}, "request_id": {id}})
		body := wantPage(t, rec, 200, c.want...)
		rejectText(t, body, c.reject...)
		wantPost(t, fake, atOrderCreate, `{"plan_id":101,"account":"`+c.account+`","request_id":"`+id+`"}`)
	}
}

func TestOrderRequestRetryReusesTheRequestID(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.ok(atOrderPreview, previewJSON("kis_live", "live", ""))
	confirm := wantPage(t, get(h, "/order-requests/confirm?plan_id=101&account=kis_live"), 200)
	form := url.Values{}
	for _, name := range []string{"plan_id", "account", "request_id"} {
		form.Set(name, hidden(t, confirm, name))
	}
	id := form.Get("request_id")
	fake.on(atOrderCreate, atReply{500, "boom"}, atReply{body: createResultJSON(id, "kis_live", "live", "pending_operator_approval", `"`+orderProposalID+`"`, `{}`)})
	failed := wantPage(t, post(h, "/order-requests", form), 409, "upstream_unavailable", "처리 여부를 알 수 없습니다", "같은 요청 ID로 다시 보내기")
	retry := url.Values{}
	for _, name := range []string{"plan_id", "account", "request_id"} {
		retry.Set(name, hidden(t, failed, name))
	}
	wantPage(t, post(h, "/order-requests", retry), 200, "보드 승인 대기")
	posts := fake.posts()
	want := `{"plan_id":101,"account":"kis_live","request_id":"` + id + `"}`
	if len(posts) != 2 || posts[0].Body != want || posts[1].Body != want {
		t.Fatalf("posts = %+v", posts)
	}

	// A refusal decided before any write offers no retry.
	fake.on(atOrderCreate, atReply{409, `{"detail":{"error":"plan_not_active","reason":"below_threshold"}}`})
	body := wantPage(t, post(h, "/order-requests", form), 409, "plan_not_active", "플랜이 실행(active) 상태가 아닙니다", "below_threshold")
	rejectText(t, body, "order-retry", "처리 여부를 알 수 없습니다")
	fake.on(atOrderCreate, atReply{409, `{"detail":{"error":"mock_account_busy"}}`})
	wantPage(t, post(h, "/order-requests", form), 409, "mock_account_busy", "같은 요청 ID로 다시 보내기")
}

// browserSubmit posts a form of a page the way a browser navigates a plain
// form: it sends only the page's hidden fields, and Fetch derives Origin from
// the page's referrer policy, "null" under no-referrer.
func browserSubmit(t *testing.T, h http.Handler, page *httptest.ResponseRecorder, action string) *httptest.ResponseRecorder {
	t.Helper()
	body := page.Body.String()
	form := regexp.MustCompile(`(?s)<form[^>]*method="post" action="` + regexp.QuoteMeta(action) + `">(.*?)</form>`).FindStringSubmatch(body)
	if form == nil {
		t.Fatalf("page (%d) has no post form %s: %s", page.Code, action, body)
	}
	fields := url.Values{}
	for _, m := range regexp.MustCompile(`type="hidden" name="([^"]*)" value="([^"]*)"`).FindAllStringSubmatch(form[1], -1) {
		fields.Set(m[1], m[2])
	}
	policy := page.Header().Get("Referrer-Policy")
	return post(h, action, fields, func(r *http.Request) {
		if policy == "no-referrer" {
			r.Header.Set("Origin", "null")
		}
	})
}

func TestOrderFormsAreAcceptedFromABrowser(t *testing.T) {
	h, fake := newOrderBoard(t, "", &fixture{})
	lossCut := approvalItemJSON("nonce-1", "hash-1", `"requires_two_step":true`)
	fake.ok(atDetail, approvalDetailJSON(lossCut))
	fake.ok(atApprove, `{"handled":true,"reason":"loss_cut_confirmation_required","confirmation_token":"confirm-token-1"}`)
	fake.ok(atDeny, `{"handled":true,"reason":"denied","rejected_rungs":[0]}`)
	fake.ok(atLossCut, `{"handled":true,"reason":"approved","rung_results":[{"rung_index":0,"result":"submitted_acked"}]}`)

	second := browserSubmit(t, h, get(h, "/order-approvals/confirm?id="+orderProposalID+"&action=approve"), "/order-approvals/approve")
	wantPage(t, second, 200, "손실 매도 2차 확인")
	wantPage(t, browserSubmit(t, h, second, "/order-approvals/loss-cut-confirm"), 200, "승인했고 주문이 접수되었습니다")
	wantPage(t, browserSubmit(t, h, get(h, "/order-approvals/confirm?id="+orderProposalID+"&action=deny"), "/order-approvals/deny"), 200, "거부했습니다")

	confirm := get(h, "/order-approvals/confirm?id="+orderProposalID+"&action=approve")
	fake.on(atDetail, atReply{status: 500, body: "boom"}, atReply{body: approvalDetailJSON(lossCut)})
	failed := browserSubmit(t, h, confirm, "/order-approvals/approve")
	wantPage(t, browserSubmit(t, h, failed, "/order-approvals/loss-cut-review"), 200, "손실 매도 2차 확인")

	fake.ok(atOrderPreview, previewJSON("kis_live", "live", ""))
	request := get(h, "/order-requests/confirm?plan_id=101&account=kis_live")
	id := hidden(t, request.Body.String(), "request_id")
	fake.on(atOrderCreate,
		atReply{500, "boom"},
		atReply{body: createResultJSON(id, "kis_live", "live", "unresolved", `"`+orderProposalID+`"`, `{}`)},
		atReply{body: createResultJSON(id, "kis_live", "live", "pending_operator_approval", `"`+orderProposalID+`"`, `{}`)})
	fake.reset()
	failed = browserSubmit(t, h, request, "/order-requests")
	unresolved := browserSubmit(t, h, failed, "/order-requests")
	wantPage(t, browserSubmit(t, h, unresolved, "/order-requests"), 200, "보드 승인 대기")
	if posts := fake.posts(); len(posts) != 3 {
		t.Fatalf("posts = %+v", posts)
	}
}

func TestUnprovenRungIsNeverShownAsNotAccepted(t *testing.T) {
	results := func(values ...string) string {
		rungs := make([]string, len(values))
		for i, v := range values {
			rungs[i] = `{"rung_index":` + strconv.Itoa(i) + `,"result":"` + v + `"}`
		}
		return `"rung_results":[` + strings.Join(rungs, ",") + `]`
	}
	for _, c := range []struct {
		answer string
		status int
	}{
		{`{"handled":true,"reason":"approved",` + results("unverified") + `}`, 200},
		{`{"handled":true,"reason":"approved",` + results("submitted_acked", "unverified") + `}`, 200},
		{`{"handled":true,"reason":"approved",` + results("guard_blocked", "a_result_nobody_knows") + `}`, 200},
		{`{"handled":true,"reason":"approved_with_window_block",` + results("expired", "unverified") + `}`, 200},
		{`{"handled":true,"reason":"needs_reconfirm",` + results("needs_reconfirm", "unverified") + `}`, 200},
		// A refusal can carry rungs that were sent before it.
		{`{"handled":false,"reason":"approval_window_blocked",` + results("unverified", "needs_reconfirm") + `}`, 409},
		{`{"handled":false,"reason":"approval_window_blocked",` + results("submitted_acked", "needs_reconfirm") + `}`, 409},
	} {
		for action, form := range map[string]url.Values{atApprove: decisionForm(), atLossCut: decisionForm("confirmation_token", "t")} {
			h, fake := newOrderBoard(t, "", &fixture{})
			fake.ok(action, c.answer)
			path := "/order-approvals/approve"
			if action == atLossCut {
				path = "/order-approvals/loss-cut-confirm"
			}
			body := wantPage(t, post(h, path, form), c.status, "브로커 주문 내역을 확인하기 전에는 다시 승인하거나 새 승인 요청을 만들지 마세요")
			rejectText(t, body, "접수된 주문이 없습니다", "일부 주문만 접수되었습니다", "처리를 하지 못했습니다", "loss-cut-review")
			if c.status == 200 {
				requireText(t, body, "주문 접수 여부를 확인할 수 없습니다")
			} else {
				requireText(t, body, "<code>approval_window_blocked</code> · 접수되지 않은 단계의 사유: ")
			}
		}
	}

	// A refusal whose rungs all prove nothing was sent stays a plain refusal.
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.ok(atApprove, `{"handled":false,"reason":"mandate_fence_unavailable",`+results("guard_blocked")+`}`)
	body := wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 409, "승인 처리를 하지 못했습니다")
	rejectText(t, body, "브로커 주문 내역을 확인하기 전에는")
}

func TestOrderPagesShowPricesUnrounded(t *testing.T) {
	// Upbit quotes in KRW with ticks below one won.
	small := strings.NewReplacer(
		`"limit_price":"70000"`, `"limit_price":"7.35000000"`,
		`"stop_price":"67000"`, `"stop_price":"0.01870000"`,
		`"sell_target_price":"76000"`, `"sell_target_price":"7.9"`,
		`"invalidation_price":"66000"`, `"invalidation_price":"0.0042"`,
		`"price":"70200"`, `"price":"7.36"`,
		`"notional":"700000"`, `"notional":"73500.5"`,
		`"amount":"2520"`, `"amount":"26.46"`,
		`"lower_bound":"70000"`, `"lower_bound":"0.0187"`,
		`"upper_bound":"70500"`, `"upper_bound":"7.35"`,
		`"limit_price":"70000.00000000"`, `"limit_price":"7.35"`,
	)
	want := []string{"7.35 KRW", "0.0187", "7.9", "0.0042", "73,500.5", "26.46"}
	h, fake := newOrderBoard(t, "level-token", &fixture{})
	fake.ok(atOrderPreview, small.Replace(previewJSON("kis_live", "live", "")))
	for _, target := range []string{"/order-requests/preview?plan_id=101&account=kis_live", "/order-requests/confirm?plan_id=101&account=kis_live"} {
		wantPage(t, get(h, target), 200, append([]string{"7.36 ·"}, want...)...)
	}
	id := strings.Repeat("a", 32)
	fake.ok(atOrderCreate, small.Replace(createResultJSON(id, "kis_live", "live", "pending_operator_approval", `"`+orderProposalID+`"`, `{}`)))
	wantPage(t, post(h, "/order-requests", url.Values{"plan_id": {"101"}, "account": {"kis_live"}, "request_id": {id}}), 200, want...)

	fake.ok(atPlans+"?kr", small.Replace(planBatchJSON("kr", planRowJSON("101", "buy", "active"))))
	fake.ok(atPlans+"?kr_nxt", `{"success":false,"error":"no_batch","market":"kr_nxt"}`)
	wantPage(t, get(h, "/order-requests/plans?market=kr&symbol=005930"), 200, "0.0187 – 7.35", "73,500.5", "7.9")

	item := strings.ReplaceAll(approvalItemJSON("n", "h", `"market":"equity_us"`), `"limit_price":"70000"`, `"limit_price":"12.345"`)
	fake.ok(atDetail, approvalDetailJSON(item))
	wantPage(t, get(h, "/order-approvals/proposal?id="+orderProposalID), 200, "12.345")
}

// A proxy may replace a gateway error page, so no page that warns of an order
// which may be live is served with a gateway status.
func TestUnknownOutcomeWarningsAreNotGatewayErrors(t *testing.T) {
	const live = "브로커 주문 내역을 확인하기 전에는"
	const unknown = "처리 여부를 알 수 없습니다"
	for _, c := range []struct {
		name  string
		reply atReply
		want  string
	}{
		{"handled, unknown reason, accepted rung", atReply{body: `{"handled":true,"reason":"a_new_reason","rung_results":[{"rung_index":0,"result":"submitted_acked"}]}`}, live},
		{"handled, unknown reason, unverified rung", atReply{body: `{"handled":true,"reason":"a_new_reason","rung_results":[{"rung_index":0,"result":"unverified"}]}`}, live},
		{"refused, unknown reason, unverified rung", atReply{body: `{"handled":false,"reason":"a_new_reason","rung_results":[{"rung_index":0,"result":"unverified"}]}`}, live},
		{"handled, unknown reason, no rungs", atReply{body: `{"handled":true,"reason":"a_new_reason"}`}, unknown},
		{"server error", atReply{500, "boom"}, unknown},
		{"unreadable answer", atReply{200, `{}`}, unknown},
	} {
		for action, path := range map[string]string{atApprove: "/order-approvals/approve", atDeny: "/order-approvals/deny", atLossCut: "/order-approvals/loss-cut-confirm"} {
			h, fake := newOrderBoard(t, "", &fixture{})
			fake.on(action, c.reply)
			rec := post(h, path, decisionForm("confirmation_token", "t"))
			if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("%s %s = %d, want 409 with %q: %s", c.name, path, rec.Code, c.want, rec.Body.String())
			}
		}
	}

	// A failed read decided nothing and stays a gateway error.
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.on(atPending, atReply{500, "boom"})
	wantPage(t, get(h, "/order-approvals"), http.StatusBadGateway, "upstream_unavailable")
}

func TestLossCutFailurePagesWarnOfUnknownOutcome(t *testing.T) {
	const notConfirmed = "아직 주문은 확정되지 않았습니다"
	const unknownTitle = "처리 결과를 확인할 수 없습니다"
	const unknownText = "처리 여부를 알 수 없습니다"
	const checkBroker = "브로커 주문 내역을 확인하기 전에는"

	// A failed loss-cut-confirm POST may have consumed the nonce: the page
	// warns that the order may be live and offers only the read-only re-read.
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.on(atLossCut, atReply{status: 500, body: "boom"})
	body := wantPage(t, post(h, "/order-approvals/loss-cut-confirm", decisionForm("confirmation_token", "t")), 409,
		unknownTitle, unknownText, checkBroker, `action="/order-approvals/loss-cut-review"`)
	rejectText(t, body, notConfirmed)

	// The re-read path after that failure cannot claim the order was not
	// confirmed, whether the read fails or the binding is gone.
	for name, reply := range map[string]atReply{
		"read fails":   {status: 500, body: "boom"},
		"binding gone": {body: approvalDetailJSON(approvalItemJSON("", "hash-2", `"requires_two_step":true,"actionable":false,"block_reason":"nonce_used"`))},
	} {
		h, fake := newOrderBoard(t, "", &fixture{})
		fake.on(atDetail, reply)
		body := wantPage(t, post(h, "/order-approvals/loss-cut-review", url.Values{"id": {orderProposalID}, "confirmation_token": {"confirm-token-1"}}), 409,
			unknownTitle, unknownText, checkBroker)
		rejectText(t, body, notConfirmed)
		if len(fake.posts()) != 0 {
			t.Fatalf("%s: re-reading decided something: %+v", name, fake.posts())
		}
	}

	// A binding missing right after the first approval is also unknown: AT
	// could have consumed the nonce without publishing the second binding.
	h, fake = newOrderBoard(t, "", &fixture{})
	fake.on(atDetail, atReply{body: approvalDetailJSON(approvalItemJSON("", "hash-2", `"requires_two_step":true,"exit_intent":"loss_cut","card_kind":"loss_cut_confirmation","actionable":false,"block_reason":"not_human_card"`))})
	fake.ok(atApprove, `{"handled":true,"reason":"loss_cut_confirmation_required","proposal_id":"`+orderProposalID+`","confirmation_token":"confirm-token-1"}`)
	body = wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 409, unknownTitle, unknownText, checkBroker)
	rejectText(t, body, notConfirmed)

	// A read failure right after the first approval proves no loss sell was
	// sent, so that page keeps the not-confirmed wording and has no broker
	// warning.
	h, fake = newOrderBoard(t, "", &fixture{})
	fake.on(atDetail, atReply{status: 500, body: "boom"})
	fake.ok(atApprove, `{"handled":true,"reason":"loss_cut_confirmation_required","proposal_id":"`+orderProposalID+`","confirmation_token":"confirm-token-1"}`)
	body = wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 409, notConfirmed, `action="/order-approvals/loss-cut-review"`)
	rejectText(t, body, unknownTitle, unknownText, checkBroker)
}

func TestUnknownOutcomeTitlesSayResultUnknown(t *testing.T) {
	const title = "처리 결과를 확인할 수 없습니다"
	const unknownText = "처리 여부를 알 수 없습니다"
	const checkBroker = "브로커 주문 내역을 확인하기 전에는"

	for _, reply := range []atReply{
		{status: 500, body: "boom"},
		{body: `{"handled":false,"reason":"web_approval_dead_letter"}`},
	} {
		h, fake := newOrderBoard(t, "", &fixture{})
		fake.on(atApprove, reply)
		body := wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 409, title, unknownText, checkBroker)
		rejectText(t, body, "승인 처리를 하지 못했습니다")
	}

	id := strings.Repeat("a", 32)
	h, fake := newOrderBoard(t, "", &fixture{})
	fake.on(atOrderCreate, atReply{status: 500, body: "boom"})
	form := url.Values{"plan_id": {"101"}, "account": {"kis_live"}, "request_id": {id}}
	body := wantPage(t, post(h, "/order-requests", form), 409, title, unknownText, "같은 요청 ID로 다시 보내기")
	rejectText(t, body, "승인 요청을 만들지 못했습니다", checkBroker)

	// A refusal that proves nothing was sent keeps the specific title and no
	// broker warning.
	fake.on(atOrderCreate, atReply{status: 409, body: `{"detail":{"error":"plan_not_active","reason":"below_threshold"}}`})
	body = wantPage(t, post(h, "/order-requests", form), 409, "승인 요청을 만들지 못했습니다", "plan_not_active")
	rejectText(t, body, title, checkBroker)

	// The same scoping holds on the approval page.
	h, fake = newOrderBoard(t, "", &fixture{})
	fake.on(atApprove, atReply{status: 409, body: `{"detail":{"error":"nonce_used"}}`})
	body = wantPage(t, post(h, "/order-approvals/approve", decisionForm()), 409, "승인 처리를 하지 못했습니다", "nonce_used")
	rejectText(t, body, title, checkBroker)
}
