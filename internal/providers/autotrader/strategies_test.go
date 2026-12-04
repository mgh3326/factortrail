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
		if r.Method != http.MethodGet || r.URL.Path != "/trading/api/strategy-approval/strategies" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if r.Header.Get("X-Strategy-Registry-Token") != "read-token" || r.Header.Get("X-Strategy-Approval-Token") != "" || r.Header.Get("X-Operator-Email") != "" {
			t.Errorf("list sent wrong credentials: %v", r.Header)
		}
		io.WriteString(w, `{"strategies":[{"strategy_id":"trend_tsmom_v1","code_sha":"`+testSHA+`","markets":["binance"],"budget_krw":"60000.5","stage":"live_candidate","version":7,
		"metrics":{"profit_factor_after_cost":1.4,"trades":232,"net_after_cost":"88.8"},"evidence_refs":["evidence/2026-12-03/tv-backtest-trend-tsmom-v1"],
		"history":[{"version":6,"stage":"mock_running","at":"2026-12-02T01:00:00Z","evidence_refs":["a"]}]}]}`)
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
	if st.StrategyID != "trend_tsmom_v1" || st.Version != 7 || st.BudgetKRW.String() != "60000.5" || st.Metrics.ProfitFactor.String() != "1.4" ||
		*st.Metrics.Trades != 232 || len(st.History) != 1 || st.History[0].Stage != "mock_running" {
		t.Fatalf("decoded wrong: %+v", st)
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

func TestStrategiesApproveSendsApprovalTokenAndOperator(t *testing.T) {
	var gotPath, gotEmail, gotToken string
	var gotBody map[string]any
	srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotEmail, gotToken = r.URL.Path, r.Header.Get("X-Operator-Email"), r.Header.Get("X-Strategy-Approval-Token")
		if r.Method != http.MethodPost || r.Header.Get("X-Strategy-Registry-Token") != "read-token" {
			t.Errorf("unexpected request %s %v", r.Method, r.Header)
		}
		json.NewDecoder(r.Body).Decode(&gotBody)
		io.WriteString(w, `{"strategy_id":"trend_tsmom_v1","stage":"live","version":8}`)
	})
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	result, err := client.Approve(context.Background(), StrategyAction{StrategyID: "trend_tsmom_v1", CodeSHA: testSHA, Version: 7, RequestID: testRequestID, OperatorEmail: "op@example.com"})
	if err != nil || result.Stage != "live" || result.Version != 8 {
		t.Fatalf("Approve = %+v, %v", result, err)
	}
	if gotPath != "/trading/api/strategy-approval/strategies/trend_tsmom_v1/approve" || gotEmail != "op@example.com" || gotToken != "approval-token" {
		t.Fatalf("path %q email %q token %q", gotPath, gotEmail, gotToken)
	}
	if gotBody["code_sha"] != testSHA || gotBody["request_id"] != testRequestID || gotBody["version"] != float64(7) || len(gotBody) != 3 {
		t.Fatalf("body = %v", gotBody)
	}
	if _, err := client.Pause(context.Background(), StrategyAction{StrategyID: "trend_tsmom_v1", CodeSHA: testSHA, RequestID: testRequestID, OperatorEmail: "op@example.com"}); err != nil || !strings.HasSuffix(gotPath, "/pause") {
		t.Fatalf("Pause path %q err %v", gotPath, err)
	}
}

func TestStrategiesRefusalCodesAreClosed(t *testing.T) {
	for _, tc := range []struct {
		name, body, want string
		status           int
	}{
		{"known", `{"code":"not_live_candidate","detail":"x"}`, "not_live_candidate", 409},
		{"unknown code", `{"code":"made_up"}`, "upstream_unavailable", 409},
		{"html body", `<html>boom</html>`, "upstream_unavailable", 502},
		{"auth", `{"code":"approval_token_invalid"}`, "approval_token_invalid", 401},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, _ := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			})
			client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
			_, err := client.Approve(context.Background(), StrategyAction{StrategyID: "a", CodeSHA: testSHA, RequestID: testRequestID, OperatorEmail: "op@example.com"})
			var refusal *StrategyRefusal
			if !errors.As(err, &refusal) || refusal.Code != tc.want || refusal.Status != tc.status {
				t.Fatalf("err = %v, want code %s status %d", err, tc.want, tc.status)
			}
			if strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "detail") {
				t.Fatalf("upstream body leaked: %v", err)
			}
		})
	}
}

func TestStrategiesActionNeverCallsWithoutTokenOrValidInput(t *testing.T) {
	srv, calls := newStrategiesFake(t, func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, `{}`) })
	valid := StrategyAction{StrategyID: "a", CodeSHA: testSHA, RequestID: testRequestID, OperatorEmail: "op@example.com"}
	readOnly, _ := NewStrategies(srv.URL, "read-token", "")
	if _, err := readOnly.Approve(context.Background(), valid); err == nil || !strings.Contains(err.Error(), "approval_disabled") {
		t.Fatalf("read-only Approve err = %v", err)
	}
	client, _ := NewStrategies(srv.URL, "read-token", "approval-token")
	for name, mutate := range map[string]func(*StrategyAction){
		"empty email":  func(a *StrategyAction) { a.OperatorEmail = "" },
		"header split": func(a *StrategyAction) { a.OperatorEmail = "a@b.c\r\nX: y" },
		"bad id":       func(a *StrategyAction) { a.StrategyID = "a/b" },
		"bad sha":      func(a *StrategyAction) { a.CodeSHA = "abc" },
		"bad request":  func(a *StrategyAction) { a.RequestID = "short" },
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
