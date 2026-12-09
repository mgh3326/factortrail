package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"testing"
	"time"
)

const syntheticRunID = "11111111-1111-4111-8111-111111111111"
const syntheticMeta = `"run_id":"` + syntheticRunID + `","market":"kr","session":"regular","cutoff_at":"2026-11-30T05:10:00Z","stored_at":"2026-11-30T05:11:00Z"`
const syntheticBoards = `"boards":{"buy":[],"sell":[]}`

func TestScoringDetailDecodesPolicyVersion(t *testing.T) {
	var run ScoringRun
	err := json.Unmarshal([]byte(`{"policy_version":"v4","boards":{"buy":[]}}`), &run)
	if err != nil {
		t.Fatal(err)
	}
	if run.PolicyVersion != "v4" {
		t.Fatalf("policy_version did not survive decode: %#v", run.PolicyVersion)
	}
}
func TestScoringDetailDecodesPlanMockFlagAndHoldingsObservation(t *testing.T) {
	var run ScoringRun
	err := json.Unmarshal([]byte(`{"level_plan":{"state":"active","mock_only":true},"boards":{"sell":[{"symbol":"SYN","factors":{},"holdings_oldest_observed_at":"2026-11-23T05:10:00Z"}]}}`), &run)
	if err != nil {
		t.Fatal(err)
	}
	if run.LevelPlan == nil || !run.LevelPlan.MockOnly {
		t.Fatalf("mock_only did not survive decode: %#v", run.LevelPlan)
	}
	observed := run.Boards["sell"][0].HoldingsOldestObservedAt
	if observed == nil || observed.UTC().Format(time.RFC3339) != "2026-11-23T05:10:00Z" {
		t.Fatalf("holdings_oldest_observed_at did not survive decode: %v", observed)
	}
}

func TestScoringRowDecodesDerivedLevelPlan(t *testing.T) {
	var run ScoringRun
	err := json.Unmarshal([]byte(`{"boards":{"buy":[{"symbol":"SYN","row_kind":"add_on","add_on_evidence":{"position_qty":"10"},"factors":{},"derived_level_plan":{`+
		`"symbol":"SYN","plan_version":2,"state":"active","reason_code":null,"rationale_codes":["swing_support"],`+
		`"quote_currency":"KRW","buy_limit_price":"100.10","buy_max_price":"105","quantity":"10","notional":"1001.00",`+
		`"sell_target_price":"120","stop_price":"95","invalidation_price":"90","valid_until":"2026-12-01T00:00:00Z",`+
		`"budget":"10000","budget_source":"default","data_cutoff":"2026-11-30T05:00:00+00:00","mock_only":false,`+
		`"observed_at":"2026-11-30T05:00:00Z","scoring_run_id":"`+syntheticRunID+`","derived_after_cutoff":true,`+
		`"input_sha256":"abc","market":"kr","rules_version":"r1"},"derived_level_plan_reason":null}],`+
		`"sell":[{"symbol":"SYN","factors":{},"derived_level_plan":null,"derived_level_plan_reason":"no_plan_for_run"}]}}`), &run)
	if err != nil {
		t.Fatal(err)
	}
	plan := run.Boards["buy"][0].DerivedLevelPlan
	if plan == nil || plan.State != "active" || plan.MockOnly {
		t.Fatalf("derived plan did not survive decode: %#v", plan)
	}
	row := run.Boards["buy"][0]
	if row.RowKind != "add_on" || row.AddOnEvidence["position_qty"] != "10" || plan.Inputs.ScoringRowKind != "" {
		t.Fatalf("row-kind plan input evidence did not survive decode: %#v", row)
	}
	if got := stringPtr(plan.BuyLimitPrice); got != "100.10" {
		t.Fatalf("buy_limit_price = %q, want exact decimal string", got)
	}
	if got := stringPtr(plan.Notional); got != "1001.00" {
		t.Fatalf("notional = %q, want exact decimal string", got)
	}
	if plan.ReasonCode != nil {
		t.Fatalf("reason_code = %q, want null for an active plan", *plan.ReasonCode)
	}
	if reason := run.Boards["sell"][0].DerivedLevelPlanReason; reason != "no_plan_for_run" {
		t.Fatalf("derived_level_plan_reason = %q, want no_plan_for_run", reason)
	}
	if run.Boards["sell"][0].DerivedLevelPlan != nil {
		t.Fatal("sell row without a plan must decode a nil plan")
	}
}

func TestScoringRowDecodesDerivedPlanInputRowKindWhenAvailable(t *testing.T) {
	var run ScoringRun
	if err := json.Unmarshal([]byte(`{"boards":{"buy":[{"symbol":"SYN","factors":{},"derived_level_plan":{"inputs":{"scoring_row_kind":"add_on"}}}]}}`), &run); err != nil {
		t.Fatal(err)
	}
	if got := run.Boards["buy"][0].DerivedLevelPlan.Inputs.ScoringRowKind; got != "add_on" {
		t.Fatalf("scoring_row_kind = %q, want add_on", got)
	}
}

func TestScoringRowDerivedPlanIgnoresUnknownFields(t *testing.T) {
	var run ScoringRun
	err := json.Unmarshal([]byte(`{"boards":{"buy":[{"symbol":"SYN","factors":{},"future_field":"kept",`+
		`"derived_level_plan":{"symbol":"SYN","plan_version":2,"state":"watch","reason_code":"missing_bars",`+
		`"rationale_codes":[],"quote_currency":"KRW","budget":"10000","budget_source":"default",`+
		`"data_cutoff":"2026-11-30T05:00:00+00:00","mock_only":true,"observed_at":"2026-11-30T05:00:00Z",`+
		`"scoring_run_id":"`+syntheticRunID+`","derived_after_cutoff":true,"input_sha256":"abc","market":"kr",`+
		`"rules_version":"r1","next_schema_field":{"nested":true}},"derived_level_plan_reason":null}]}}`), &run)
	if err != nil {
		t.Fatal(err)
	}
	plan := run.Boards["buy"][0].DerivedLevelPlan
	if plan == nil || plan.State != "watch" || !plan.MockOnly {
		t.Fatalf("compatible extension did not survive decode: %#v", plan)
	}
	if plan.ReasonCode == nil || *plan.ReasonCode != "missing_bars" {
		t.Fatalf("reason_code did not survive decode: %#v", plan)
	}
}

func TestScoringRowDecodesReducePlanEvidence(t *testing.T) {
	var run ScoringRun
	err := json.Unmarshal([]byte(`{"venue":"UPBIT","boards":{"buy":[],"sell":[{"symbol":"KRW-BTC","factors":{},"derived_level_plan":{`+
		`"symbol":"KRW-BTC","plan_version":2,"state":"active","reason_code":null,"rationale_codes":[],`+
		`"quote_currency":"KRW","buy_limit_price":null,"buy_max_price":null,"quantity":null,"notional":null,`+
		`"sell_target_price":"120","stop_price":"95","invalidation_price":null,"valid_until":"2026-12-08T03:17:00Z",`+
		`"budget":"10000","budget_source":"default","data_cutoff":"2026-12-07T03:17:00+00:00","last_bar_at":null,`+
		`"mock_only":false,"atr":null,"support_price":null,"resistance_price":null,"reason_detail":null,`+
		`"input_sha256":"abc","market":"upbit","rules_version":"r1","observed_at":"2026-12-07T03:17:00Z",`+
		`"scoring_run_id":"`+syntheticRunID+`","derived_after_cutoff":true,`+
		`"plan_id":90002,"batch_id":4101,"side":"reduce","horizon":"short","row_kind":null,`+
		`"trigger":{"kind":"bid_target_or_stop","params":{"target_price":"120","stop_price":"95","min_bid_depth":"5","session":"continuous","venue":"UPBIT","max_quote_age_seconds":"5"}},`+
		`"order_price":{"method":"limit_at_bid","lower_bound":"93","upper_bound":"120","params":{"stop_price":"95","max_slippage_bps":"100"}},`+
		`"held":{"decision":"reduce","reason":null,"table":{"cost_bps":"15","min_net_return":"0.015","max_slippage_bps":"100","prior_high_bars":"20"},`+
		`"quantity":{"held":"10","reserved_sell":"0","planned":"3","reservation_state":"known","reservation_reason":null},`+
		`"take_profit":{"price_basis":"swing_resistance","basis_price":"121","basis_known_at":"2026-12-07T03:00:00Z","reference_close":"100","target_price":"120","gross_return":"0.2","cost_bps":"15","net_return":"0.1985","min_net_return":"0.015","weak_basis":false,"net_below_minimum":false},`+
		`"stop":{"stop_price":"95","support_price":"94","price_basis":"swing_support","max_slippage_bps":"100"},"thesis":null},`+
		`"long_horizon":null},"derived_level_plan_reason":null}]}}`), &run)
	if err != nil {
		t.Fatal(err)
	}
	if run.Venue != "UPBIT" {
		t.Fatalf("venue = %q, want UPBIT", run.Venue)
	}
	plan := run.Boards["sell"][0].DerivedLevelPlan
	if plan == nil || plan.PlanID == nil || *plan.PlanID != 90002 || plan.Side == nil || *plan.Side != "reduce" {
		t.Fatalf("plan identity did not survive decode: %#v", plan)
	}
	if plan.Trigger == nil || plan.Trigger.Kind != "bid_target_or_stop" || plan.Trigger.Params["min_bid_depth"] != "5" {
		t.Fatalf("trigger did not survive decode: %#v", plan.Trigger)
	}
	if plan.OrderPrice == nil || plan.OrderPrice.Method != "limit_at_bid" || plan.OrderPrice.Params["max_slippage_bps"] != "100" {
		t.Fatalf("order price did not survive decode: %#v", plan.OrderPrice)
	}
	if plan.Held == nil || plan.Held.Decision != "reduce" || stringPtr(plan.Held.Quantity.Planned) != "3" {
		t.Fatalf("held basis did not survive decode: %#v", plan.Held)
	}
	if plan.Held.TakeProfit == nil || plan.Held.TakeProfit.TargetPrice != "120" || plan.Held.Stop == nil || plan.Held.Stop.StopPrice != "95" {
		t.Fatalf("price legs did not survive decode: %#v", plan.Held)
	}
}

func TestScoringRowDecodesLongHorizonHold(t *testing.T) {
	var run ScoringRun
	err := json.Unmarshal([]byte(`{"boards":{"buy":[],"sell":[{"symbol":"KRW-ETH","factors":{},"derived_level_plan":{`+
		`"symbol":"KRW-ETH","plan_version":2,"state":"watch","reason_code":"long_horizon_hold","rationale_codes":[],`+
		`"quote_currency":"KRW","budget":"10000","budget_source":"default","data_cutoff":"2026-12-07T03:17:00+00:00",`+
		`"mock_only":false,"input_sha256":"abc","market":"upbit","rules_version":"r1","observed_at":"2026-12-07T03:17:00Z",`+
		`"scoring_run_id":"`+syntheticRunID+`","derived_after_cutoff":true,`+
		`"plan_id":90003,"batch_id":4101,"side":"reduce","horizon":"long","row_kind":null,`+
		`"trigger":null,"order_price":null,`+
		`"long_horizon":{"judgement":"hold","thesis_state":"intact","next_review_date":"2026-12-14"},`+
		`"held":{"decision":"hold","reason":"thesis_intact","table":{"cost_bps":"15","min_net_return":"0.015","max_slippage_bps":"100","prior_high_bars":"20"},`+
		`"quantity":{"held":"4","reserved_sell":null,"planned":null,"reservation_state":"known","reservation_reason":null},`+
		`"take_profit":null,"stop":null,"thesis":{"state":"intact","judgement":"hold","next_review_date":"2026-12-14","source":"operator_declared","note":""}}}`+
		`}]}}`), &run)
	if err != nil {
		t.Fatal(err)
	}
	plan := run.Boards["sell"][0].DerivedLevelPlan
	if plan.LongHorizon == nil || plan.LongHorizon.Judgement == nil || *plan.LongHorizon.Judgement != "hold" ||
		plan.LongHorizon.ThesisState != "intact" || plan.LongHorizon.NextReviewDate != "2026-12-14" {
		t.Fatalf("long horizon did not survive decode: %#v", plan.LongHorizon)
	}
	if plan.Held == nil || plan.Held.Reason == nil || *plan.Held.Reason != "thesis_intact" ||
		plan.Held.Thesis == nil || plan.Held.Thesis.NextReviewDate != "2026-12-14" {
		t.Fatalf("hold thesis did not survive decode: %#v", plan.Held)
	}
}

func stringPtr(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func TestScoringReadPathAllowlist(t *testing.T) {
	const prefix = "/trading/api/candidate-scoring/runs"
	const token = "synthetic-scoring-read-token"
	const symbol = "SYN%2F"
	seen := make(chan string, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Header.Get("X-Candidate-Scoring-Read-Token") != token ||
			r.Header.Get("X-Retro-Read-Token") != "" || r.Header.Get("Authorization") != "" ||
			r.Header.Get("Accept") != "application/json" {
			t.Error("unexpected method or headers")
		}
		seen <- r.URL.RequestURI()
		switch r.URL.EscapedPath() {
		case prefix:
			fmt.Fprint(w, `{"runs":[{`+syntheticMeta+`}],"next_offset":null}`)
		case prefix + "/" + syntheticRunID:
			fmt.Fprint(w, "{"+syntheticMeta+","+syntheticBoards+"}")
		case prefix + "/" + syntheticRunID + "/symbols/SYN%252F":
			fmt.Fprint(w, "{"+syntheticMeta+","+syntheticBoards+`,"symbol":"`+symbol+`"}`)
		default:
			t.Error("unexpected path")
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	client, err := NewScoring(srv.URL, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if runs, err := client.Runs(ctx, "kr"); err != nil || len(runs) != 1 || runs[0].ID != syntheticRunID {
		t.Fatalf("list = %v, %v", runs, err)
	}
	if got := <-seen; got != prefix+"?limit=100&market=kr" {
		t.Fatalf("list URI = %q", got)
	}
	if runs, err := client.LatestRun(ctx, "kr"); err != nil || len(runs) != 1 || runs[0].ID != syntheticRunID {
		t.Fatalf("latest = %v, %v", runs, err)
	}
	if got := <-seen; got != prefix+"?limit=1&market=kr" {
		t.Fatalf("latest URI = %q", got)
	}
	if _, err := client.Run(ctx, "kr", syntheticRunID); err != nil {
		t.Fatal(err)
	}
	if got := <-seen; got != prefix+"/"+syntheticRunID {
		t.Fatalf("run URI = %q", got)
	}
	if result, err := client.Symbol(ctx, "kr", syntheticRunID, symbol); err != nil || result.Symbol != symbol {
		t.Fatalf("symbol = %q, %v", result.Symbol, err)
	}
	if got := <-seen; got != prefix+"/"+syntheticRunID+"/symbols/SYN%252F" {
		t.Fatalf("symbol URI = %q", got)
	}
	for _, err := range []error{
		client.get(ctx, path.Join(prefix, "orders"), "", "", nil, nil),
		func() error { _, err := client.Runs(ctx, "other"); return err }(),
		func() error { _, err := client.LatestRun(ctx, "other"); return err }(),
		func() error { _, err := client.Run(ctx, "kr", "../../orders"); return err }(),
		func() error { _, err := client.Symbol(ctx, "kr", syntheticRunID, "../orders"); return err }(),
	} {
		checkCallCode(t, err, ErrorCodeValidationError)
	}
	select {
	case got := <-seen:
		t.Fatalf("invalid input sent a request to %q", got)
	default:
	}
}

func checkCallCode(t *testing.T, err error, code ErrorCode) {
	t.Helper()
	var call *CallError
	if !errors.As(err, &call) || call.Code != code {
		t.Fatalf("error = %v, want %s", err, code)
	}
}

func TestScoringInvalidOrUnavailableResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		code   ErrorCode
	}{
		{"trailing JSON", 200, "{" + syntheticMeta + "," + syntheticBoards + "}{}", ErrorCodeSchemaMismatch},
		{"missing boards", 200, "{" + syntheticMeta + "}", ErrorCodeSchemaMismatch},
		{"missing ID", 200, "{" + syntheticBoards + "}", ErrorCodeSchemaMismatch},
		{"wrong ID", 200, "{" + strings.Replace(syntheticMeta, syntheticRunID, "22222222-2222-4222-8222-222222222222", 1) + "," + syntheticBoards + "}", ErrorCodeSchemaMismatch},
		{"wrong market", 200, "{" + strings.Replace(syntheticMeta, `"kr"`, `"us"`, 1) + "," + syntheticBoards + "}", ErrorCodeFeatureOff},
		{"wrong factor state", 200, "{" + syntheticMeta + `,"boards":{"buy":[{"symbol":"SYN","factors":{"flow":{"usage":"custom"}}}],"sell":[]}}`, ErrorCodeSchemaMismatch},
		{"oversize", 200, strings.Repeat(" ", DefaultMaxResponseBytes+1), ErrorCodeUpstreamUnavailable},
		{"redirect", 302, "synthetic-upstream-body", ErrorCodeUpstreamUnavailable},
		{"upstream refused", 403, "synthetic-upstream-body", ErrorCodeScopeDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/redirect-target" {
					t.Error("client followed redirect")
				}
				w.Header().Set("Location", "/redirect-target")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			client, err := NewScoring(srv.URL, "synthetic-token")
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.Run(context.Background(), "kr", syntheticRunID)
			checkCallCode(t, err, tc.code)
			if strings.Contains(err.Error(), "synthetic-upstream-body") {
				t.Fatal("upstream body escaped")
			}
		})
	}
}

func TestScoringConfig(t *testing.T) {
	for _, tc := range []struct{ base, token, setting string }{
		{"ftp://example.test", "synthetic-token", "FACTORTRAIL_SCORING_BASE_URL"},
		{"https://example.test/path", "synthetic-token", "FACTORTRAIL_SCORING_BASE_URL"},
		{"https://example.test?synthetic", "synthetic-token", "FACTORTRAIL_SCORING_BASE_URL"},
		{"https://synthetic@example.test", "synthetic-token", "FACTORTRAIL_SCORING_BASE_URL"},
		{"https://example.test", "synthetic\ntoken", "FACTORTRAIL_SCORING_READ_TOKEN"},
		{"https://example.test", "", "FACTORTRAIL_SCORING_READ_TOKEN"},
	} {
		_, err := NewScoring(tc.base, tc.token)
		if err == nil || !strings.Contains(err.Error(), tc.setting) || strings.Contains(err.Error(), "synthetic") {
			t.Fatalf("unexpected config error: %v", err)
		}
	}
}

// A change-trigger run (hk 8603) is listed like a schedule run: the list
// carries its `trigger` object and the page's `scoring_status`, neither of
// which may make the client reject the run or reorder the newest first.
func TestScoringRunsKeepsChangeTriggerRunNewestFirst(t *testing.T) {
	const changeID = "d15e4451-0000-4000-8000-000000000001"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"runs":[`+
			`{"run_id":"`+changeID+`","market":"kr","venue":"KRX","session":"regular","cutoff_at":"2026-12-09T04:28:00Z","stored_at":"2026-12-09T04:28:01Z","trigger":{"kind":"change","symbols":220},"price_basis_at":"2026-12-08T20:00:00+09:00"},`+
			`{`+syntheticMeta+`,"trigger":{"kind":"schedule"}}],`+
			`"next_offset":null,"scoring_status":{"market":"kr","latest_run":{"run_id":"`+changeID+`"}}}`)
	}))
	defer srv.Close()
	client, err := NewScoring(srv.URL, "synthetic-scoring-read-token")
	if err != nil {
		t.Fatal(err)
	}
	runs, err := client.Runs(context.Background(), "kr")
	if err != nil || len(runs) != 2 || runs[0].ID != changeID || runs[1].ID != syntheticRunID {
		t.Fatalf("runs = %v, %v", runs, err)
	}
	if b := runs[0].PriceBasisAt; b == nil || b.UTC().Format(time.RFC3339) != "2026-12-08T11:00:00Z" {
		t.Fatalf("change run price basis = %v", b)
	}
}
