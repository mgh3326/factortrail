package autotrader

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"unicode"
)

const testProposalID = "00000000-0000-0000-0000-000000008471"
const testUpstreamLegacyMinuteTable = "research." + "kr_candles_1m"

// testPendingItem is one TraderApprovalItem plus the router's binding fields.
const testPendingItem = `{"proposal_id":"` + testProposalID + `","symbol":"005930","market":"equity_kr","account_mode":"kis_live","broker_account_id":null,
"side":"buy","order_type":"limit","action":"place","exit_intent":null,"requires_two_step":false,"card_kind":"manual","lifecycle_state":"pending_approval",
"rungs":[{"rung_index":0,"side":"buy","quantity":"10","limit_price":"70000","notional":"700000","state":"pending_approval","broker_order_id":null,"filled_qty":null,"void_reason":null,"distance_pct":"-0.28"}],
"total_quantity":"10","total_notional":"700000","distance_pct":"-0.28","distance_price_asof":"2026-12-07T09:59:00+09:00","tier":null,"caveats":["thin_book"],
"valid_until":"2026-12-07T15:30:00+09:00","expires_in_seconds":19800,"approved_at":null,"approved_by_channel":null,"commit_lease_active":false,"actionable":true,"block_reason":null,
"nonce":"nonce-1","approval_hash":"hash-1","approval_channel":"board","target_broker_order_id":null,"target_order_snapshot":null}`

const testPlanOrder = `{"market":"kr","symbol":"005930","session":"krx_regular","venue":"KRX","side":"buy","leg":"entry","order_type":"limit","limit_price":"70000","quantity":"10","notional":"700000","quote_currency":"KRW",
"estimated_cost":{"basis":"estimated","round_trip_cost_bps":"36","amount":"2520","currency":"KRW","rate_source":"trading_policy.order_proposals.auto_approve.round_trip_cost_bps","policy_version":"7","policy_content_hash":"abc"},
"estimated_cost_reason":null,"expiry":"2026-12-11T23:59:00+09:00","invalidation_price":"66000","stop_price":"67000","sell_target_price":"76000","strategy":"level_plan.level-plan-v2-rule-1"}`

const testPreview = `{"success":true,"plan":{"market":"kr","plan_id":101,"plan_version":3,"batch_id":7,"scoring_run_id":null,"symbol":"005930","state":"active","reason_code":null,"side":"buy","session":"krx_regular","venue":"KRX","account_type":"live","mock_only":false,"rule_version":"level-plan-v2-rule-1","expiry":"2026-12-11T23:59:00+09:00","latest_plan_version":3},
"accounts":[{"account":"kis_live","account_type":"live","refusal":null},{"account":"kis_mock","account_type":"mock","refusal":{"error":"mock_account_disabled","reason":"missing:KIS_MOCK_APP_KEY"}}],
"account":"kis_live","account_type":"live","refusal":null,"order":` + testPlanOrder + `,
"quote":{"price":"70200","basis":"minute_bar_close","bar_start":"2026-12-07T09:58:00+09:00","first_received_at":"2026-12-07T09:59:05+09:00","venue":"KRX","source":"KIS","table":"` + testUpstreamLegacyMinuteTable + `"},"quote_reason":null}`

const testLiveResult = `{"success":true,"request_id":"` + testRequestID + `","replayed":false,"plan_id":101,"plan_version":3,"account":"kis_live","account_type":"live","outcome":"pending_operator_approval","proposal_id":"` + testProposalID + `","approval_channel":"board","mock_ref":null,"order":` + testPlanOrder + `,"detail":{}}`

const testLevelPlans = `{"success":true,"schema_version":"level-plans/v2","market":"kr","batch_id":7,"scoring_run_id":null,"generated_at":"2026-12-06T20:00:00+09:00","cutoff_at":"2026-12-06T19:50:00+09:00","session_date":"2026-12-07","rules_version":"r1","params":{},"watchlist_state":"present","warnings":[],"plan_count":2,
"plans":[{"plan_id":101,"batch_id":7,"plan_version":3,"symbol":"005930","state":"active","reason_code":null,"rationale_codes":[],"quote_currency":"KRW","session":"krx_regular","venue":"KRX","account_type":"live","side":"buy","rule_version":"r1","horizon":"short","v2_source":"stored","trigger":{"kind":"ask_at_or_below","params":{}},"order_price":{"method":"limit_at_plan","lower_bound":"70000","upper_bound":"70500","params":null},"quantity":"10","notional":"700000","expiry":"2026-12-11T23:59:00+09:00","invalidation_price":"66000","stop_price":"67000","sell_target_price":"76000","long_horizon":null,"mock_only":false,"budget":"1000000","budget_source":"watchlist","data_cutoff":"2026-12-06T19:50:00+09:00","last_bar_at":null,"atr":null,"support_price":null,"resistance_price":null,"reason_detail":null,"held":null,"input_sha256":"x"},
{"plan_id":103,"batch_id":7,"plan_version":3,"symbol":"005930","state":"watch","reason_code":"below_threshold","side":"reduce","session":"krx_regular","venue":"KRX","account_type":"live","quote_currency":"KRW","mock_only":true,"order_price":null,"quantity":null,"notional":null,"expiry":null,"invalidation_price":null,"stop_price":null,"sell_target_price":null}]}`

type seenRequest struct {
	Method, Path, Query, Body string
	Header                    http.Header
}

type orderFake struct {
	mu     sync.Mutex
	seen   []seenRequest
	status int
	body   string
}

func (f *orderFake) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, seenRequest{r.Method, r.URL.Path, r.URL.RawQuery, string(body), r.Header.Clone()})
	if f.status != 0 {
		w.WriteHeader(f.status)
	}
	io.WriteString(w, f.body)
}

func (f *orderFake) answer(status int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.body, f.seen = status, body, nil
}

func (f *orderFake) one(t *testing.T) seenRequest {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.seen) != 1 {
		t.Fatalf("AT saw %d requests, want 1: %+v", len(f.seen), f.seen)
	}
	return f.seen[0]
}

func newOrderClient(t *testing.T, levelToken string) (*OrderBoard, *orderFake) {
	t.Helper()
	fake := &orderFake{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := NewOrderBoard(srv.URL, "approval-token", levelToken)
	if err != nil {
		t.Fatal(err)
	}
	return client, fake
}

// wantOperatorRequest checks the exact line, headers and body of one call to
// the approval or order request routes.
func wantOperatorRequest(t *testing.T, got seenRequest, method, path, query, body string) {
	t.Helper()
	if got.Method != method || got.Path != path || got.Query != query || got.Body != body {
		t.Fatalf("request = %s %s ?%s %s; want %s %s ?%s %s", got.Method, got.Path, got.Query, got.Body, method, path, query, body)
	}
	if v := got.Header.Values("X-Order-Approval-Token"); len(v) != 1 || v[0] != "approval-token" {
		t.Fatalf("approval token header = %v", v)
	}
	if v := got.Header.Values("X-Operator-Email"); len(v) != 1 || v[0] != "operator@example.com" {
		t.Fatalf("operator header = %v", v)
	}
	if got.Header.Get("X-Level-Plans-Token") != "" || got.Header.Get("X-Strategy-Approval-Token") != "" {
		t.Fatalf("another credential was sent: %v", got.Header)
	}
	if body != "" && got.Header.Get("Content-Type") != "application/json" {
		t.Fatalf("content type = %q", got.Header.Get("Content-Type"))
	}
}

const operator = "operator@example.com"

func TestOrderApprovalReadsRoundTrip(t *testing.T) {
	client, fake := newOrderClient(t, "level-token")
	fake.answer(0, `{"as_of":"2026-12-07T10:00:00+09:00","count":1,"items":[`+testPendingItem+`]}`)
	page, err := client.Pending(context.Background(), operator)
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("Pending = %+v, %v", page, err)
	}
	wantOperatorRequest(t, fake.one(t), "GET", "/trading/api/order-approvals/pending", "", "")
	item := page.Items[0]
	nonce, hash, ok := item.Binding()
	if !ok || nonce != "nonce-1" || hash != "hash-1" || item.Symbol != "005930" || !item.Actionable ||
		len(item.Rungs) != 1 || *item.Rungs[0].LimitPrice != "70000" || *item.ApprovalChannel != "board" {
		t.Fatalf("item = %+v", item)
	}

	fake.answer(0, `{"as_of":"2026-12-07T10:00:00+09:00","item":`+testPendingItem+`}`)
	detail, err := client.Proposal(context.Background(), operator, testProposalID)
	if err != nil || detail.Item.ProposalID != testProposalID {
		t.Fatalf("Proposal = %+v, %v", detail, err)
	}
	wantOperatorRequest(t, fake.one(t), "GET", "/trading/api/order-approvals/"+testProposalID, "", "")

	fake.answer(0, `{"as_of":"x","count":0,"items":[]}`)
	if page, err := client.Pending(context.Background(), operator); err != nil || len(page.Items) != 0 {
		t.Fatalf("empty inbox = %+v, %v", page, err)
	}
}

func TestOrderDecisionsSendExactBodies(t *testing.T) {
	client, fake := newOrderClient(t, "")
	base := ApprovalDecision{ProposalID: testProposalID, Nonce: "nonce-1", ApprovalHash: "hash-1", OperatorEmail: operator}
	plain := `{"nonce":"nonce-1","approval_hash":"hash-1"}`
	for _, c := range []struct {
		action, token, body, answer, reason string
	}{
		{ApprovalApprove, "", plain, `{"handled":true,"reason":"approved","proposal_id":"` + testProposalID + `","results":["submitted_acked"],"rung_results":[{"rung_index":0,"result":"submitted_acked"}]}`, ApprovalApproved},
		{ApprovalApprove, "", plain, `{"handled":true,"reason":"approved_with_window_block","rung_results":[]}`, ApprovalPartlyWindowBlocked},
		{ApprovalApprove, "", plain, `{"handled":true,"reason":"needs_reconfirm","rung_results":[{"rung_index":0,"result":"needs_reconfirm"}]}`, ApprovalNeedsReconfirm},
		{ApprovalApprove, "", plain, `{"handled":true,"reason":"loss_cut_confirmation_required","proposal_id":"` + testProposalID + `","confirmation_token":"confirm-1"}`, ApprovalLossCutRequired},
		{ApprovalDeny, "", plain, `{"handled":true,"reason":"denied","rejected_rungs":[0,1]}`, ApprovalDenied},
		{ApprovalLossCutConfirm, "confirm-1", `{"nonce":"nonce-1","approval_hash":"hash-1","confirmation_token":"confirm-1"}`, `{"handled":true,"reason":"approved","rung_results":[{"rung_index":0,"result":"submitted_resting"}]}`, ApprovalApproved},
	} {
		fake.answer(0, c.answer)
		d := base
		d.Action, d.ConfirmationToken = c.action, c.token
		outcome, err := client.Decide(context.Background(), d)
		if err != nil || outcome.Reason != c.reason {
			t.Fatalf("%s: %+v, %v", c.action, outcome, err)
		}
		wantOperatorRequest(t, fake.one(t), "POST", "/trading/api/order-approvals/"+testProposalID+"/"+c.action, "", c.body)
		switch c.reason {
		case ApprovalLossCutRequired:
			if outcome.ConfirmationToken != "confirm-1" {
				t.Fatalf("confirmation token = %q", outcome.ConfirmationToken)
			}
		case ApprovalDenied:
			if len(outcome.RejectedRungs) != 2 {
				t.Fatalf("rejected rungs = %v", outcome.RejectedRungs)
			}
		}
	}
}

func TestOrderDecisionRefusesBadInputWithoutCallingAT(t *testing.T) {
	client, fake := newOrderClient(t, "")
	good := ApprovalDecision{ProposalID: testProposalID, Action: ApprovalApprove, Nonce: "n", ApprovalHash: "h", OperatorEmail: operator}
	for name, mutate := range map[string]func(*ApprovalDecision){
		"id":                    func(d *ApprovalDecision) { d.ProposalID = "../pending" },
		"action":                func(d *ApprovalDecision) { d.Action = "cancel" },
		"nonce":                 func(d *ApprovalDecision) { d.Nonce = "" },
		"hash":                  func(d *ApprovalDecision) { d.ApprovalHash = "" },
		"operator":              func(d *ApprovalDecision) { d.OperatorEmail = "" },
		"header injection":      func(d *ApprovalDecision) { d.OperatorEmail = "a@b\r\nX: y" },
		"token on approve":      func(d *ApprovalDecision) { d.ConfirmationToken = "t" },
		"confirm without token": func(d *ApprovalDecision) { d.Action = ApprovalLossCutConfirm },
	} {
		fake.answer(0, `{}`)
		d := good
		mutate(&d)
		_, err := client.Decide(context.Background(), d)
		wantCode(t, name, err, "validation_error")
		if len(fake.seen) != 0 {
			t.Fatalf("%s reached AT", name)
		}
	}
}

func TestOrderRequestRoundTrip(t *testing.T) {
	client, fake := newOrderClient(t, "level-token")
	fake.answer(0, testPreview)
	preview, err := client.Preview(context.Background(), operator, 101, "kis_live")
	if err != nil {
		t.Fatal(err)
	}
	wantOperatorRequest(t, fake.one(t), "GET", "/trading/api/order-requests/preview", "account=kis_live&plan_id=101", "")
	if preview.Plan.PlanVersion != 3 || preview.AccountType != "live" || preview.Refusal != nil || preview.Order.LimitPrice != "70000" ||
		preview.Order.EstimatedCost.Amount != "2520" || preview.Quote.Price != "70200" || len(preview.Accounts) != 2 ||
		preview.Accounts[0].Refusal != nil || preview.Accounts[1].Refusal.Code != "mock_account_disabled" ||
		preview.Accounts[1].Refusal.Detail != "missing:KIS_MOCK_APP_KEY" {
		t.Fatalf("preview = %+v", preview)
	}

	// Without an account the parameter is omitted.
	fake.answer(0, strings.Replace(testPreview, `"account":"kis_live","account_type":"live","refusal":null,"order"`, `"account":null,"account_type":null,"refusal":null,"order"`, 1))
	if _, err := client.Preview(context.Background(), operator, 101, ""); err != nil {
		t.Fatal(err)
	}
	wantOperatorRequest(t, fake.one(t), "GET", "/trading/api/order-requests/preview", "plan_id=101", "")

	fake.answer(0, testLiveResult)
	request := OrderRequest{PlanID: 101, Account: "kis_live", RequestID: testRequestID, OperatorEmail: operator}
	result, err := client.CreateRequest(context.Background(), request)
	if err != nil || result.Outcome != RequestPendingApproval || *result.ProposalID != testProposalID {
		t.Fatalf("CreateRequest = %+v, %v", result, err)
	}
	wantOperatorRequest(t, fake.one(t), "POST", "/trading/api/order-requests", "",
		`{"plan_id":101,"account":"kis_live","request_id":"`+testRequestID+`"}`)
}

func TestOrderRequestOutcomes(t *testing.T) {
	client, fake := newOrderClient(t, "")
	result := func(account, kind, outcome, proposal, detail string) string {
		return `{"request_id":"` + testRequestID + `","replayed":true,"plan_id":101,"plan_version":3,"account":"` + account + `","account_type":"` + kind + `","outcome":"` + outcome + `","proposal_id":` + proposal + `,"mock_ref":null,"order":` + testPlanOrder + `,"detail":` + detail + `}`
	}
	quoted := `"` + testProposalID + `"`
	for _, c := range []struct{ account, kind, outcome, proposal, detail string }{
		{"kis_live", "live", RequestPendingApproval, quoted, `{}`},
		{"kis_live", "live", RequestNotPublished, quoted, `{"code":"EXPIRED"}`},
		{"kis_live", "live", RequestUnresolved, quoted, `{"error_class":"TimeoutError"}`},
		{"kis_mock", "mock", RequestAccepted, "null", `{"correlation_id":"c-1","ledger_id":9}`},
		{"kis_mock", "mock", RequestRejected, "null", `{"error_code":"insufficient_cash"}`},
		{"kis_mock", "mock", RequestUncertain, "null", `{"reason":"already_claimed"}`},
		{"kis_mock", "mock", RequestUnresolved, "null", `{"result_unrecorded":true}`},
	} {
		fake.answer(0, result(c.account, c.kind, c.outcome, c.proposal, c.detail))
		got, err := client.CreateRequest(context.Background(), OrderRequest{PlanID: 101, Account: c.account, RequestID: testRequestID, OperatorEmail: operator})
		if err != nil || got.Outcome != c.outcome || !got.Replayed {
			t.Fatalf("%s %s: %+v, %v", c.kind, c.outcome, got, err)
		}
	}
	got := OrderRequestResult{}
	fake.answer(0, result("kis_mock", "mock", RequestAccepted, "null", `{"ledger_id":9,"error_code":"two words here"}`))
	got, err := client.CreateRequest(context.Background(), OrderRequest{PlanID: 101, Account: "kis_mock", RequestID: testRequestID, OperatorEmail: operator})
	if err != nil || got.DetailText("ledger_id") != "9" || got.DetailText("error_code") != "" || got.DetailText("absent") != "" {
		t.Fatalf("detail text: %+v, %v", got, err)
	}
	// Outcomes that do not fit the account type, and unknown ones, are failures.
	for _, c := range []struct{ name, body, code string }{
		{"mock pending", result("kis_mock", "mock", RequestPendingApproval, quoted, `{}`), "schema_mismatch"},
		{"live accepted", result("kis_mock", "live", RequestAccepted, quoted, `{}`), "schema_mismatch"},
		{"pending without proposal", result("kis_mock", "live", RequestPendingApproval, "null", `{}`), "schema_mismatch"},
		{"unknown outcome", result("kis_mock", "mock", "teleported", "null", `{}`), "upstream_unavailable"},
		{"other request", strings.Replace(result("kis_mock", "mock", RequestAccepted, "null", `{}`), testRequestID, strings.Repeat("a", 32), 1), "schema_mismatch"},
	} {
		fake.answer(0, c.body)
		_, err := client.CreateRequest(context.Background(), OrderRequest{PlanID: 101, Account: "kis_mock", RequestID: testRequestID, OperatorEmail: operator})
		wantCode(t, c.name, err, c.code)
	}
}

func TestLevelPlansRoundTrip(t *testing.T) {
	client, fake := newOrderClient(t, "level-token")
	fake.answer(0, testLevelPlans)
	batch, err := client.LevelPlans(context.Background(), "kr", "005930")
	if err != nil || len(batch.Plans) != 2 || batch.NoBatch {
		t.Fatalf("LevelPlans = %+v, %v", batch, err)
	}
	got := fake.one(t)
	if got.Method != "GET" || got.Path != "/trading/api/level-plans/v2" || got.Query != "market=kr&symbol=005930" {
		t.Fatalf("request = %+v", got)
	}
	if v := got.Header.Values("X-Level-Plans-Token"); len(v) != 1 || v[0] != "level-token" {
		t.Fatalf("level token = %v", v)
	}
	if got.Header.Get("X-Order-Approval-Token") != "" || got.Header.Get("X-Operator-Email") != "" {
		t.Fatalf("level read sent approval credentials: %v", got.Header)
	}
	// Both sides and states are kept: AT's preview judges them.
	if batch.Plans[0].PlanID != 101 || batch.Plans[0].OrderPrice.LowerBound != "70000" || batch.Plans[1].Side != "reduce" || batch.Plans[1].State != "watch" {
		t.Fatalf("plans = %+v", batch.Plans)
	}

	fake.answer(0, `{"success":false,"error":"no_batch","market":"kr_nxt"}`)
	if batch, err := client.LevelPlans(context.Background(), "kr_nxt", "005930"); err != nil || !batch.NoBatch {
		t.Fatalf("no batch = %+v, %v", batch, err)
	}
	fake.answer(0, testLevelPlans)
	_, err = client.LevelPlans(context.Background(), "kr", "000660")
	wantCode(t, "another symbol's rows", err, "schema_mismatch")

	off, offFake := newOrderClient(t, "")
	_, err = off.LevelPlans(context.Background(), "kr", "005930")
	wantCode(t, "no token", err, "at_disabled")
	if off.LevelPlansEnabled() || len(offFake.seen) != 0 {
		t.Fatal("plan reading is on without a token")
	}
}

func wantCode(t *testing.T, name string, err error, code string) *OrderRefusal {
	t.Helper()
	var refusal *OrderRefusal
	if !errors.As(err, &refusal) || refusal.Code != code {
		t.Fatalf("%s: err = %v, want code %s", name, err, code)
	}
	reason := OrderRefusalCodes[refusal.Code]
	if strings.IndexFunc(reason, func(r rune) bool { return unicode.Is(unicode.Hangul, r) }) < 0 {
		t.Fatalf("%s: code %s has no Korean reason: %q", name, code, reason)
	}
	return refusal
}

// orderRoutes calls every route once.
func orderRoutes(client *OrderBoard) map[string]func() error {
	ctx := context.Background()
	decide := func(action, token string) func() error {
		return func() error {
			_, err := client.Decide(ctx, ApprovalDecision{ProposalID: testProposalID, Action: action, Nonce: "n", ApprovalHash: "h", ConfirmationToken: token, OperatorEmail: operator})
			return err
		}
	}
	return map[string]func() error{
		"pending": func() error { _, err := client.Pending(ctx, operator); return err },
		"detail":  func() error { _, err := client.Proposal(ctx, operator, testProposalID); return err },
		"approve": decide(ApprovalApprove, ""),
		"deny":    decide(ApprovalDeny, ""),
		"confirm": decide(ApprovalLossCutConfirm, "t"),
		"preview": func() error { _, err := client.Preview(ctx, operator, 101, "kis_live"); return err },
		"create": func() error {
			_, err := client.CreateRequest(ctx, OrderRequest{PlanID: 101, Account: "kis_live", RequestID: testRequestID, OperatorEmail: operator})
			return err
		},
		"level plans": func() error { _, err := client.LevelPlans(ctx, "kr", "005930"); return err },
	}
}

func TestOrderGateRefusalsOnEveryRoute(t *testing.T) {
	client, fake := newOrderClient(t, "level-token")
	for route, call := range orderRoutes(client) {
		gates := []struct {
			status     int
			body, code string
		}{
			{404, `{"detail":"Not Found"}`, "at_disabled"},
			{403, `{"detail":"Order approval board not configured"}`, "gate_not_configured"},
			{401, `{"detail":"Invalid order approval token"}`, "token_rejected"},
			{403, `{"detail":"Operator not allowed"}`, "operator_not_allowed"},
		}
		if route == "level plans" {
			gates = gates[:1]
			gates = append(gates, []struct {
				status     int
				body, code string
			}{
				{403, `{"detail":"Level plans token not configured"}`, "level_token_not_configured"},
				{403, `{"detail":"Level plans token header not configured"}`, "level_token_not_configured"},
				{401, `{"detail":"Invalid level plans token"}`, "level_token_rejected"},
			}...)
		}
		gates = append(gates, []struct {
			status     int
			body, code string
		}{
			{404, `{"detail":"something else"}`, "upstream_unavailable"},
			{409, `{"detail":{"error":"brand_new_code"}}`, "upstream_unavailable"},
			{500, `Internal Server Error`, "upstream_unavailable"},
			{302, ``, "upstream_unavailable"},
			{422, `{"detail":[{"loc":["body"],"msg":"bad"}]}`, "validation_error"},
			{200, `not json`, "schema_mismatch"},
		}...)
		for _, gate := range gates {
			fake.answer(gate.status, gate.body)
			wantCode(t, route+" "+gate.body, call(), gate.code)
		}
	}
}

func TestOrderApprovalRouterRefusals(t *testing.T) {
	client, fake := newOrderClient(t, "")
	routes := orderRoutes(client)
	// app/routers/order_approvals_board.py: GET detail answers a string, POSTs
	// an object.
	fake.answer(404, `{"detail":"proposal_not_found"}`)
	wantCode(t, "detail", routes["detail"](), "proposal_not_found")
	for code, status := range map[string]int{
		"proposal_not_found": 404, "confirmation_token_required": 400, "binding_missing": 409,
		"nonce_used": 409, "binding_stale": 409, "board_action_unsupported": 409,
	} {
		for _, route := range []string{"approve", "deny", "confirm"} {
			fake.answer(status, `{"detail":{"error":"`+code+`"}}`)
			wantCode(t, route, routes[route](), code)
		}
	}
}

// atUnhandledReasons are the reasons a 200 {"handled":false} decision can
// carry, read from auto_trader@df84a9f.
var atUnhandledReasons = strings.Fields(`
invalid_web_approval_action approval_actor_invalid binding_stale web_approval_in_progress web_approval_dead_letter
internal_error lease_held mandate_fence_unavailable approval_window_blocked loss_cut_confirmation_dispatch_failed
EXPIRED INVALID_VALID_UNTIL DEFER_SESSION_CLOSED CALENDAR_UNKNOWN NO_EXECUTABLE_WINDOW
approval_nonce_missing approval_dispatch_snapshot_missing approval_callback_subject_mismatch
approval_dispatch_pending approval_dispatch_sent_superseded approval_dispatch_failed approval_dispatch_partial_failed approval_dispatch_failed_superseded
approval_dispatch_attempt_mismatch nonce_mismatch nonce_replay approval_membership_revision_mismatch approval_membership_digest_mismatch
approval_card_action_mismatch approval_dispatch_state_invalid approval_dispatch_card_kind_invalid auto_veto_not_available auto_veto_nonce_requires_vc
loss_cut_confirmation_missing loss_cut_confirmation_invalid loss_cut_confirmation_expired loss_cut_confirmation_principal_mismatch
loss_cut_confirmation_token_invalid loss_cut_confirmation_binding_mismatch loss_cut_confirmation_requires_loss_cut loss_cut_confirmation_actor_invalid
loss_cut_confirmation_has_no_eligible_rungs loss_cut_first_nonce_not_consumed loss_cut_confirmation_retrospective_missing
loss_cut_confirmation_invalid_average_cost loss_cut_confirmation_position_scope_invalid loss_cut_confirmation_quantity_exceeds_sellable
mandate_budget_exceeded mandate_sector_cap mandate_open_loss_cut mandate_tranche_below_one_share mandate_symbol_not_allowed mandate_parking_symbol
mandate_symbol_reserved mandate_binding_mismatch mandate_account_mismatch mandate_terms_not_current mandate_expired mandate_binding_broken
mandate_request_stale mandate_approver_not_allowed mandate_invalid_transition mandate_invalid_fields mandate_plan_not_active mandate_tranche_duplicate
mandate_tranche_uncertain mandate_scope_unknown mandate_unsupported mandate_batch_open mandate_batch_expired mandate_batch_answered
mandate_card_superseded mandate_nonce_mismatch mandate_calendar_unknown mandate_unreadable mandate_drawdown_frozen mandate_plan_amount_exceeded
mandate_thesis_not_broken mandate_activation_missing mandate_tranche_not_activated mandate_terms_missing mandate_switch_off mandate_auto_dispatch_active
`)

func TestOrderUnhandledDecisionReasons(t *testing.T) {
	client, fake := newOrderClient(t, "")
	approve := orderRoutes(client)["approve"]
	for _, reason := range atUnhandledReasons {
		fake.answer(0, `{"handled":false,"reason":"`+reason+`","rung_results":[{"rung_index":0,"result":"guard_blocked"}]}`)
		refusal := wantCode(t, reason, approve(), reason)
		if len(refusal.RungResults) != 1 {
			t.Fatalf("%s lost the rung results", reason)
		}
	}
	for raw, want := range map[string]struct{ code, detail string }{
		"proposal_superseded_by:" + testProposalID:        {"proposal_superseded_by", testProposalID},
		"proposal_superseded_by:unknown":                  {"proposal_superseded_by", "unknown"},
		"proposal_terminal:voided":                        {"proposal_terminal", "voided"},
		"approval_window:EXPIRED":                         {"EXPIRED", ""},
		"approval_window:DEFER_SESSION_CLOSED:nxt_closed": {"DEFER_SESSION_CLOSED", "nxt_closed"},
		"approval_window:SOMETHING_NEW":                   {"approval_window_blocked", "SOMETHING_NEW"},
		"a brand new reason with prose":                   {"upstream_unavailable", ""},
	} {
		fake.answer(0, `{"handled":false,"reason":"`+raw+`"}`)
		if refusal := wantCode(t, raw, approve(), want.code); refusal.Detail != want.detail {
			t.Fatalf("%s: detail %q, want %q", raw, refusal.Detail, want.detail)
		}
	}
	fake.answer(0, `{"handled":true,"reason":"something_new"}`)
	wantCode(t, "unknown handled reason", approve(), "upstream_unavailable")
	fake.answer(0, `{"handled":true,"reason":"loss_cut_confirmation_required"}`)
	wantCode(t, "loss cut without token", approve(), "schema_mismatch")
	fake.answer(0, `{"reason":"approved"}`)
	wantCode(t, "no handled", approve(), "schema_mismatch")
}

func TestOrderRequestRefusals(t *testing.T) {
	client, fake := newOrderClient(t, "")
	routes := orderRoutes(client)
	// app/services/order_requests/vocabulary.py REFUSAL_CODES.
	codes := strings.Fields(`plan_not_found plan_not_executable plan_not_active plan_expired plan_superseded plan_order_incomplete
		account_not_allowed_for_market plan_side_not_supported plan_mock_only board_channel_disabled order_proposals_disabled
		proposal_refused mock_account_disabled mock_preflight_refused mock_account_busy request_id_conflict`)
	if len(codes) != 16 {
		t.Fatalf("%d codes", len(codes))
	}
	for _, code := range codes {
		status := 409
		if code == "plan_not_found" {
			status = 404
		}
		for _, route := range []string{"preview", "create"} {
			fake.answer(status, `{"detail":{"error":"`+code+`"}}`)
			wantCode(t, route, routes[route](), code)
		}
		// The same object inside a 200 preview.
		fake.answer(0, strings.Replace(testPreview, `"refusal":null,"order"`, `"refusal":{"error":"`+code+`"},"order"`, 1))
		preview, err := client.Preview(context.Background(), operator, 101, "kis_live")
		if err != nil || preview.Refusal == nil || preview.Refusal.Code != code {
			t.Fatalf("preview refusal %s: %+v, %v", code, preview.Refusal, err)
		}
	}
	fake.answer(409, `{"detail":{"error":"plan_mock_only","remedies":["watchlist_add_enables_live_next_plan","us_plan_strategy_must_be_live_in_registry","made_up"]}}`)
	refusal := wantCode(t, "remedies", routes["create"](), "plan_mock_only")
	if len(refusal.Remedies) != 2 {
		t.Fatalf("remedies = %v", refusal.Remedies)
	}
	fake.answer(409, `{"detail":{"error":"proposal_refused","reason":"some english prose from AT"}}`)
	if refusal := wantCode(t, "prose", routes["create"](), "proposal_refused"); refusal.Detail != "" {
		t.Fatalf("prose was kept: %q", refusal.Detail)
	}
	fake.answer(409, `{"detail":{"error":"mock_preflight_refused","reason":"price_off_tick"}}`)
	if refusal := wantCode(t, "reason", routes["create"](), "mock_preflight_refused"); refusal.Detail != "price_off_tick" {
		t.Fatalf("reason = %q", refusal.Detail)
	}
}

func TestNewOrderBoardValidatesSettings(t *testing.T) {
	for name, args := range map[string][3]string{
		"no base":    {"", "t", ""},
		"path":       {"http://127.0.0.1:1/api", "t", ""},
		"no token":   {"http://127.0.0.1:1", "", ""},
		"bad token":  {"http://127.0.0.1:1", "a b", ""},
		"bad level":  {"http://127.0.0.1:1", "t", "a\nb"},
		"user info":  {"http://u:p@127.0.0.1:1", "t", ""},
		"bad scheme": {"ftp://127.0.0.1:1", "t", ""},
	} {
		if _, err := NewOrderBoard(args[0], args[1], args[2]); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
