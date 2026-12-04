package autotrader

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"
)

const testSHA = "0123456789abcdef0123456789abcdef01234567"
const testRequestID = "0123456789abcdef0123456789abcdef"

func newStrategiesFake(t *testing.T, handler http.HandlerFunc) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestStrategiesListSendsReadTokenAndDecodes(t *testing.T) {
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/strategy-registry/strategies" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Strategy-Registry-Token") != "read-token" || r.Header.Get("X-Strategy-Approval-Token") != "" || r.Header.Get("X-Operator-Email") != "" {
			t.Errorf("list sent wrong credentials: %v", r.Header)
		}
		io.WriteString(w, `{"market":null,"strategies":[{"strategy_id":"trend_tsmom_v1","code_sha":"`+testSHA+`","markets":["binance"],"stage":"live_candidate","version":7,
		"price_inputs":["close"],"non_price_inputs":[],"budget":{"market_budget_krw":"3000000","default_symbol_budget_krw":"1500000"},
		"history":[{"version":7,"code_sha":"`+testSHA+`","markets":["binance"],"stage":"live_candidate","recorded_at":"2026-12-03T01:00:00Z","evidence_refs":["evidence/2026-12-03/tv-backtest-trend-tsmom-v1"],"metrics":{"profit_factor_after_cost":1.4,"trades":232,"net_after_costs":"88.8"},"live_decision_ref":null},
		{"version":6,"stage":"mock_running","recorded_at":"2026-12-02T01:00:00Z","evidence_refs":["a"],"metrics":{}}]}]}`)
	})
	client, err := NewStrategies(srv.URL, "read-token", "")
	if err != nil {
		t.Fatal(err)
	}
	if client.ApprovalsEnabled() {
		t.Fatal("approvals enabled without a token")
	}
	list, err := client.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v", list, err)
	}
	st := list[0]
	if st.StrategyID != "trend_tsmom_v1" || st.Version != 7 || st.Stage != "live_candidate" || st.Markets[0] != "binance" ||
		st.Budget.MarketKRW != "3000000" || st.Budget.DefaultSymbolKRW != "1500000" || len(st.History) != 2 || st.History[1].Stage != "mock_running" {
		t.Fatalf("decoded wrong: %+v", st)
	}
	latest, ok := st.Latest()
	if m := latest.Metrics(); !ok || latest.Version != 7 || m.ProfitFactor.String() != "1.4" || *m.Trades != 232 ||
		m.NetAfterCost.String() != "88.8" || latest.EvidenceRefs[0] != "evidence/2026-12-03/tv-backtest-trend-tsmom-v1" ||
		latest.RecordedAt.IsZero() {
		t.Fatalf("latest = %+v ok=%v", latest, ok)
	}
}

func TestStrategyMetricsMalformedValueDoesNotFailTheList(t *testing.T) {
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"strategies":[{"strategy_id":"a","code_sha":"`+testSHA+`","markets":["kr"],"stage":"live","version":2,
		"history":[{"version":2,"stage":"live","recorded_at":"2026-12-03T05:00:00Z","evidence_refs":["x"],"metrics":{"trades":232.5}},
		{"version":1,"stage":"mock_running","recorded_at":"2026-12-02T05:00:00Z","evidence_refs":["y"],"metrics":{"profit_factor_after_cost":"Infinity","trades":7}}]}]}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "")
	list, err := client.List(context.Background())
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v, %v; a malformed metric must not fail the list", list, err)
	}
	latest, _ := list[0].Latest()
	if m := latest.Metrics(); m.Trades != nil || m.ProfitFactor != nil || m.NetAfterCost != nil {
		t.Fatalf("malformed metrics read as %+v; want nil", m)
	}
}

func TestStrategyLatestIsTheCurrentVersionEvent(t *testing.T) {
	st := Strategy{Version: 3, History: []StrategyStageEvent{{Version: 3, Stage: "live"}, {Version: 2, Stage: "mock_running"}}}
	if got, ok := st.Latest(); !ok || got.Stage != "live" {
		t.Fatalf("Latest = %+v %v", got, ok)
	}
	if _, ok := (Strategy{Version: 9, History: []StrategyStageEvent{{Version: 2}}}).Latest(); ok {
		t.Fatal("Latest found an event for a version the history does not hold")
	}
}

func TestStrategiesListRejectsMalformedAnswers(t *testing.T) {
	for name, body := range map[string]string{
		"not json":    `nope`,
		"no list":     `{}`,
		"bad sha":     `{"strategies":[{"strategy_id":"a","code_sha":"xyz","stage":"live"}]}`,
		"bad id":      `{"strategies":[{"strategy_id":"../a","code_sha":"` + testSHA + `","stage":"live"}]}`,
		"empty stage": `{"strategies":[{"strategy_id":"a","code_sha":"` + testSHA + `","stage":""}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
			client, _ := NewStrategies(srv.URL, "read-token", "")
			_, err := client.List(context.Background())
			var refusal *StrategyRefusal
			if !errors.As(err, &refusal) || refusal.Code != "schema_mismatch" {
				t.Fatalf("err = %v, want schema_mismatch", err)
			}
		})
	}
}

func TestStrategyActivityReadsRegistryAndSourceAvailability(t *testing.T) {
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/strategy-registry/strategies/trend_tsmom_v1/activity" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Strategy-Registry-Token") != "read-token" || r.Header.Get("X-Strategy-Approval-Token") != "" || r.Header.Get("X-Operator-Email") != "" {
			t.Errorf("activity sent wrong credentials: %v", r.Header)
		}
		io.WriteString(w, `{"strategy_id":"trend_tsmom_v1","stage":"mock_running","history":[{"version":2,"stage":"mock_running","at":"2026-12-03T05:00:00Z"}],"status":"mock_running","signals":[{"source":"kis_mock_signal_ledger","symbol":"005930","side":"buy","intended_quantity":2,"intended_price":"71000","created_at":"2026-12-03T05:01:00Z"}],"fills":[],"why_not_bought":{"level_plan_watch_reasons":[],"executor_refusals":[]},"next_review_date":null,"sources":{"kis_mock_signal_ledger":{"available":true},"level_plan_executor_refusals":{"available":false,"reason":"not_persisted"}}}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "")
	activity, err := client.Activity(context.Background(), "trend_tsmom_v1")
	if err != nil {
		t.Fatal(err)
	}
	if activity.StrategyID != "trend_tsmom_v1" || activity.Status != "mock_running" || len(activity.History) != 1 || len(activity.Signals) != 1 || len(activity.Fills) != 0 {
		t.Fatalf("activity = %+v", activity)
	}
	if got := string(activity.Signals[0]["symbol"]); got != `"005930"` {
		t.Fatalf("signal symbol = %s", got)
	}
	refusal := activity.Sources["level_plan_executor_refusals"]
	if refusal.Available || refusal.Reason != "not_persisted" {
		t.Fatalf("unavailable source = %+v", refusal)
	}
}

func TestStrategyActivityMapsHTTPFailures(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(status)
				io.WriteString(w, `{"detail":"private upstream response"}`)
			})
			client, _ := NewStrategies(srv.URL, "read-token", "")
			_, err := client.Activity(context.Background(), "trend_tsmom_v1")
			var refusal *StrategyRefusal
			if !errors.As(err, &refusal) || refusal.Code != "upstream_unavailable" || refusal.Status != status {
				t.Fatalf("Activity error = %v, want upstream_unavailable HTTP %d", err, status)
			}
			if strings.Contains(err.Error(), "private upstream response") {
				t.Fatalf("upstream body leaked: %v", err)
			}
		})
	}
}

func TestStrategyActivityRejectsMalformedData(t *testing.T) {
	for name, body := range map[string]string{
		"wrong strategy":   `{"strategy_id":"other","stage":"live","status":"live_running","signals":[],"fills":[],"why_not_bought":{},"sources":{}}`,
		"unknown status":   `{"strategy_id":"a","stage":"live","status":"active","signals":[],"fills":[],"why_not_bought":{},"sources":{}}`,
		"too many signals": `{"strategy_id":"a","stage":"live","status":"live_running","signals":[{}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}, {}],"fills":[],"why_not_bought":{},"sources":{}}`,
		"too many planned orders": `{"strategy_id":"a","stage":"live","status":"live_running","signals":[],"fills":[],"why_not_bought":{},"sources":{},"planned_orders":[` +
			strings.TrimSuffix(strings.Repeat("{},", 121), ",") + `]}`,
		"too many E1 children": `{"strategy_id":"a","stage":"live","status":"live_running","signals":[],"fills":[],"why_not_bought":{},"sources":{},"execution_children":[` +
			strings.TrimSuffix(strings.Repeat("{},", 21), ",") + `]}`,
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, body) })
			client, _ := NewStrategies(srv.URL, "read-token", "")
			_, err := client.Activity(context.Background(), "a")
			var refusal *StrategyRefusal
			if !errors.As(err, &refusal) || refusal.Code != "schema_mismatch" {
				t.Fatalf("Activity error = %v, want schema_mismatch", err)
			}
		})
	}
}

// TestStrategiesApproveSendsAContractBody pins the AT request exactly: the
// path under the registry, the approval token and operator headers, and a body
// of request_id, code_sha and market only.
func TestStrategiesApproveSendsAContractBody(t *testing.T) {
	var gotPath, gotEmail, gotToken string
	var gotBody map[string]any
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotEmail, gotToken = r.URL.Path, r.Header.Get("X-Operator-Email"), r.Header.Get("X-Strategy-Approval-Token")
		if r.Method != http.MethodPost || r.Header.Get("X-Strategy-Registry-Token") != "read-token" {
			t.Errorf("unexpected request %s %v", r.Method, r.Header)
		}
		json.NewDecoder(r.Body).Decode(&gotBody)
		io.WriteString(w, `{"strategy_id":"trend_tsmom_v1","action":"approve","approval_id":"id-1","version":8,"stage":"live","created_at":"2026-12-05T01:00:00Z","replayed":false}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	result, err := client.Approve(context.Background(), StrategyAction{StrategyID: "trend_tsmom_v1", CodeSHA: testSHA, Market: "binance", RequestID: testRequestID, OperatorEmail: "op@example.com"})
	if err != nil || result.Stage != "live" || result.Version != 8 || result.StrategyID != "trend_tsmom_v1" {
		t.Fatalf("Approve = %+v, %v", result, err)
	}
	if gotPath != "/trading/api/strategy-registry/strategies/trend_tsmom_v1/approve" || gotEmail != "op@example.com" || gotToken != "approval-token" {
		t.Fatalf("path %q email %q token %q", gotPath, gotEmail, gotToken)
	}
	if gotBody["code_sha"] != testSHA || gotBody["request_id"] != testRequestID || gotBody["market"] != "binance" || len(gotBody) != 3 {
		t.Fatalf("body = %v", gotBody)
	}
}

func TestStrategiesPauseRoundTrip(t *testing.T) {
	var gotPath string
	var gotBody map[string]any
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		json.NewDecoder(r.Body).Decode(&gotBody)
		io.WriteString(w, `{"strategy_id":"live_one","action":"pause","approval_id":"id-2","version":10,"stage":"paused","replayed":false}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	result, err := client.Pause(context.Background(), StrategyAction{StrategyID: "live_one", CodeSHA: testSHA, Market: "kr", RequestID: testRequestID, OperatorEmail: "op@example.com"})
	if err != nil || gotPath != "/trading/api/strategy-registry/strategies/live_one/pause" || result.Version != 10 {
		t.Fatalf("Pause path %q result %+v err %v", gotPath, result, err)
	}
	if gotBody["market"] != "kr" || len(gotBody) != 3 {
		t.Fatalf("pause body = %v", gotBody)
	}
}

// TestStrategiesUSMarketRoundTrip: AT's registry enum includes "us" (the
// level-plan strategy promoted through this board path), so approve and pause
// must send it.
func TestStrategiesUSMarketRoundTrip(t *testing.T) {
	var bodies []map[string]any
	var paths []string
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		bodies, paths = append(bodies, body), append(paths, r.URL.Path)
		io.WriteString(w, `{"strategy_id":"level_plan.level-plan-v2-rule-1","action":"x","approval_id":"id","version":4,"stage":"live","replayed":false}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	action := StrategyAction{StrategyID: "level_plan.level-plan-v2-rule-1", CodeSHA: testSHA, Market: "us", RequestID: testRequestID, OperatorEmail: "op@example.com"}
	if _, err := client.Approve(context.Background(), action); err != nil {
		t.Fatalf("approve us: %v", err)
	}
	if _, err := client.Pause(context.Background(), action); err != nil {
		t.Fatalf("pause us: %v", err)
	}
	for i, action := range []string{"approve", "pause"} {
		if bodies[i]["market"] != "us" || len(bodies[i]) != 3 || !strings.HasSuffix(paths[i], "/"+action) {
			t.Fatalf("%s sent %q %v", action, paths[i], bodies[i])
		}
	}
}

// TestStrategyActionReportsReplay: a replayed request answers with the stage its
// first approval recorded; the flag lets the page say so.
func TestStrategyActionReportsReplay(t *testing.T) {
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"strategy_id":"trend_tsmom_v1","action":"pause","approval_id":"id-1","version":5,"stage":"paused","replayed":true}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	result, err := client.Pause(context.Background(), StrategyAction{StrategyID: "trend_tsmom_v1", CodeSHA: testSHA, Market: "binance", RequestID: testRequestID, OperatorEmail: "op@example.com"})
	if err != nil || !result.Replayed || result.Stage != "paused" {
		t.Fatalf("Pause = %+v, %v; want a replayed result", result, err)
	}
}

// TestStrategyRefusalsAreShownByTheirCode runs every code AT answers with
// through the client: each one reaches the page under its own code, with a
// Korean reason in StrategyRefusalCodes.
func TestStrategyRefusalsAreShownByTheirCode(t *testing.T) {
	for _, tc := range []struct {
		code   string
		status int
	}{
		{"strategy_not_found", http.StatusNotFound},
		{"not_live_candidate", http.StatusConflict},
		{"not_live", http.StatusConflict},
		{"code_sha_mismatch", http.StatusConflict},
		{"market_mismatch", http.StatusConflict},
		{"request_id_conflict", http.StatusConflict},
		{"approval_role_not_provisioned", http.StatusServiceUnavailable},
	} {
		t.Run(tc.code, func(t *testing.T) {
			srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, `{"detail":"`+tc.code+`"}`)
			})
			client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
			_, err := client.Approve(context.Background(), StrategyAction{StrategyID: "a", CodeSHA: testSHA, Market: "binance", RequestID: testRequestID, OperatorEmail: "op@example.com"})
			var refusal *StrategyRefusal
			if !errors.As(err, &refusal) || refusal.Code != tc.code || refusal.Status != tc.status {
				t.Fatalf("err = %v, want code %s status %d", err, tc.code, tc.status)
			}
			if reason := StrategyRefusalCodes[tc.code]; !hasHangul(reason) {
				t.Fatalf("code %s has no Korean reason: %q", tc.code, reason)
			}
		})
	}
}

func TestStrategyRefusalsCollapseToUpstreamUnavailable(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		status int
	}{
		"unknown code":    {`{"detail":"made_up_code"}`, http.StatusConflict},
		"gate prose 403":  {`{"detail":"Operator not allowed"}`, http.StatusForbidden},
		"gate prose 401":  {`{"detail":"Invalid strategy approval token"}`, http.StatusUnauthorized},
		"old code body":   {`{"code":"not_live_candidate"}`, http.StatusConflict},
		"html body":       {`<html>boom</html>`, http.StatusBadGateway},
		"local-only code": {`{"detail":"approval_disabled"}`, http.StatusConflict},
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
			_, err := client.Approve(context.Background(), StrategyAction{StrategyID: "a", CodeSHA: testSHA, Market: "binance", RequestID: testRequestID, OperatorEmail: "op@example.com"})
			var refusal *StrategyRefusal
			if !errors.As(err, &refusal) || refusal.Code != "upstream_unavailable" || refusal.Status != tc.status {
				t.Fatalf("err = %v, want upstream_unavailable status %d", err, tc.status)
			}
			if strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "detail") || strings.Contains(err.Error(), "Operator") || strings.Contains(err.Error(), "made_up") {
				t.Fatalf("upstream body leaked: %v", err)
			}
		})
	}
}

func TestStrategiesActionNeverCallsWithoutTokenOrValidInput(t *testing.T) {
	srv, calls := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) })
	valid := StrategyAction{StrategyID: "a", CodeSHA: testSHA, Market: "binance", RequestID: testRequestID, OperatorEmail: "op@example.com"}
	readOnly, _ := NewStrategies(srv.URL, "read-token", "")
	if _, err := readOnly.Approve(context.Background(), valid); err == nil || !strings.Contains(err.Error(), "approval_disabled") {
		t.Fatalf("read-only Approve err = %v", err)
	}
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	for name, mutate := range map[string]func(*StrategyAction){
		"empty email":    func(a *StrategyAction) { a.OperatorEmail = "" },
		"header split":   func(a *StrategyAction) { a.OperatorEmail = "a@b.c\r\nX: y" },
		"bad id":         func(a *StrategyAction) { a.StrategyID = "a/b" },
		"bad sha":        func(a *StrategyAction) { a.CodeSHA = "abc" },
		"bad request":    func(a *StrategyAction) { a.RequestID = "short" },
		"no market":      func(a *StrategyAction) { a.Market = "" },
		"unknown market": func(a *StrategyAction) { a.Market = "mars" },
	} {
		a := valid
		mutate(&a)
		if _, err := client.Approve(context.Background(), a); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("AT was called %d times", calls.Load())
	}
}

func TestNewStrategiesValidatesSettings(t *testing.T) {
	for name, args := range map[string][3]string{
		"path":          {"http://127.0.0.1:1/x", "t", ""},
		"bad url":       {"nope", "t", ""},
		"no read token": {"http://127.0.0.1:1", "", ""},
		"bad approval":  {"http://127.0.0.1:1", "t", "a b"},
	} {
		if _, err := NewStrategies(args[0], args[1], args[2]); err == nil {
			t.Errorf("%s: want error", name)
		}
	}
	id, err := NewRequestID()
	if err != nil || !ValidRequestID(id) {
		t.Fatalf("NewRequestID = %q, %v", id, err)
	}
}

func hasHangul(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Hangul, r) {
			return true
		}
	}
	return false
}
