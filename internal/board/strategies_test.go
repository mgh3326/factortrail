package board

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	at "github.com/mgh3326/factortrail/internal/providers/autotrader"
)

const strategySHA = "0123456789abcdef0123456789abcdef01234567"

const strategyBudgetJSON = `"budget":{"market_budget_krw":"3000000","default_symbol_budget_krw":"1500000"}`

const strategyList = `{"market":null,"strategies":[
 {"strategy_id":"live_one","code_sha":"` + strategySHA + `","markets":["binance"],"stage":"live","version":9,` + strategyBudgetJSON + `,"history":[{"version":9,"code_sha":"` + strategySHA + `","markets":["binance"],"stage":"live","recorded_at":"2026-12-03T05:00:00Z","evidence_refs":["decision/x"],"metrics":{"profit_factor_after_cost":"1.76","trades":215,"net_after_costs":"184.1"}}]},
 {"strategy_id":"cand_one","code_sha":"` + strategySHA + `","markets":["binance","upbit"],"stage":"live_candidate","version":4,` + strategyBudgetJSON + `,"history":[{"version":4,"code_sha":"` + strategySHA + `","markets":["binance","upbit"],"stage":"live_candidate","recorded_at":"2026-12-03T04:00:00Z","evidence_refs":["evidence/b"],"metrics":{"profit_factor_after_cost":"1.40","trades":232,"net_after_costs":"88.8"}}]},
 {"strategy_id":"mock_one","code_sha":"` + strategySHA + `","markets":["kr"],"stage":"mock_running","version":2,` + strategyBudgetJSON + `,"history":[{"version":2,"code_sha":"` + strategySHA + `","markets":["kr"],"stage":"mock_running","recorded_at":"2026-12-02T04:00:00Z","evidence_refs":["evidence/c"],"metrics":{}}]},
 {"strategy_id":"bt_one","code_sha":"` + strategySHA + `","markets":["kr"],"stage":"backtest_passed","version":1,` + strategyBudgetJSON + `,"history":[{"version":1,"code_sha":"` + strategySHA + `","markets":["kr"],"stage":"backtest_passed","recorded_at":"2026-12-01T04:00:00Z","evidence_refs":["evidence/d"],"metrics":{}}]}
]}`

type fakeAT struct {
	activityCalls    []string
	mu               sync.Mutex
	posts            []fakePost
	gets             int
	refuse           string
	refuseSt         int
	refuseOnce       bool
	listStatus       int
	replayed         bool
	activityStatuses map[string]int
	emptyActivity    bool
	activityResponse string
}

type fakePost struct {
	Path, Email, Token, Body string
}

type strategyActionErrorSource struct{ err error }

func (strategyActionErrorSource) List(context.Context) ([]at.Strategy, error) { return nil, nil }
func (strategyActionErrorSource) Activity(context.Context, string) (at.StrategyActivity, error) {
	return at.StrategyActivity{}, nil
}
func (s strategyActionErrorSource) Approve(context.Context, at.StrategyAction) (at.StrategyActionResult, error) {
	return at.StrategyActionResult{}, s.err
}
func (s strategyActionErrorSource) Pause(context.Context, at.StrategyAction) (at.StrategyActionResult, error) {
	return at.StrategyActionResult{}, s.err
}
func (strategyActionErrorSource) ApprovalsEnabled() bool { return true }

func (f *fakeAT) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Method == http.MethodGet {
		if strings.HasSuffix(r.URL.Path, "/activity") {
			parts := strings.Split(r.URL.Path, "/")
			id := parts[len(parts)-2]
			f.activityCalls = append(f.activityCalls, id)
			if status := f.activityStatuses[id]; status != 0 {
				w.WriteHeader(status)
				io.WriteString(w, `{"detail":"unavailable"}`)
				return
			}
			if f.activityResponse != "" {
				io.WriteString(w, f.activityResponse)
				return
			}
			if f.emptyActivity {
				io.WriteString(w, `{"strategy_id":"`+id+`","stage":"backtest_passed","history":[],"status":"research","signals":[],"fills":[],"why_not_bought":{"level_plan_watch_reasons":[],"executor_refusals":[]},"next_review_date":null,"sources":{"mock_strategy_orders":{"available":true},"kis_mock_signal_ledger":{"available":true},"kiwoom_mock_signal_ledger":{"available":true},"kis_mock_order_ledger":{"available":true},"kiwoom_mock_order_ledger":{"available":true},"level_plan_watch_reasons":{"available":true},"kis_live_p2_nxt_events":{"available":true},"kis_us_daymarket_pilot_events":{"available":true},"level_plan_executor_refusals":{"available":false,"reason":"not_persisted"}}}`)
				return
			}
			status := "research"
			if id == "live_one" {
				status = "live_running"
			} else if id == "mock_one" {
				status = "mock_running"
			}
			extra := ""
			switch id {
			case "mock_one":
				extra = `"planned_orders":` + plannedOrdersJSON + `,"execution_children":` + executionChildrenJSON + `,`
			case "live_one":
				extra = `"planned_orders":[],"execution_children":[],`
			}
			io.WriteString(w, `{"strategy_id":"`+id+`","stage":"mock_running","history":[],"status":"`+status+`",`+extra+`"signals":[{"source":"kis_mock_signal_ledger","symbol":"005930","side":"buy","intended_quantity":2,"intended_price":"71000","created_at":"2026-12-03T05:01:00Z"}],"fills":[{"source":"kis_mock_order_ledger","symbol":"005930","side":"buy","quantity":2,"price":"71000","venue":"KIS","created_at":"2026-12-03T05:02:00Z"}],"why_not_bought":{"level_plan_watch_reasons":[{"market":"kr","symbol":"000660","reason_code":"below_threshold","reason_detail":"점수가 기준보다 낮음"}],"executor_refusals":[]},"next_review_date":"2026-12-10","sources":{"kis_mock_signal_ledger":{"available":true},"kis_mock_order_ledger":{"available":true},"kiwoom_mock_order_ledger":{"available":false,"reason":"UndefinedTable"},"level_plan_watch_reasons":{"available":true},"level_plan_executor_refusals":{"available":false,"reason":"not_persisted"}`+activitySources(id)+`}}`)
			return
		}
		f.gets++
		if f.listStatus != 0 {
			w.WriteHeader(f.listStatus)
			io.WriteString(w, `{"detail":"unavailable"}`)
			return
		}
		io.WriteString(w, strategyList)
		return
	}
	body, _ := io.ReadAll(r.Body)
	f.posts = append(f.posts, fakePost{r.URL.Path, r.Header.Get("X-Operator-Email"), r.Header.Get("X-Strategy-Approval-Token"), string(body)})
	if f.refuse != "" {
		w.WriteHeader(f.refuseSt)
		io.WriteString(w, `{"detail":"`+f.refuse+`"}`)
		if f.refuseOnce {
			f.refuse = ""
			f.refuseOnce = false
			f.replayed = true
		}
		return
	}
	id := strings.Split(r.URL.Path, "/")[5]
	if f.replayed {
		io.WriteString(w, `{"strategy_id":"`+id+`","stage":"paused","version":5,"replayed":true}`)
		return
	}
	io.WriteString(w, `{"strategy_id":"`+id+`","stage":"live","version":10}`)
}

func newStrategiesBoard(t *testing.T, approvalToken string) (http.Handler, *fakeAT) {
	t.Helper()
	fake := &fakeAT{}
	srv := httptest.NewServer(fake)
	t.Cleanup(srv.Close)
	client, err := at.NewStrategies(srv.URL, "read-token", approvalToken)
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(&fixture{}, WithStrategies(client))
	if err != nil {
		t.Fatal(err)
	}
	return h, fake
}

func asOperator(r *http.Request) *http.Request {
	return r.WithContext(auth.WithIdentity(r.Context(), auth.Identity{Email: "operator@example.com", ExpiresAt: time.Now().Add(time.Hour)}))
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, asOperator(httptest.NewRequest(http.MethodGet, target, nil)))
	return rec
}

func post(h http.Handler, target string, form url.Values, mutate ...func(*http.Request)) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", "http://example.com")
	for _, m := range mutate {
		m(req)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, asOperator(req))
	return rec
}

func confirmForm(id string) url.Values {
	return url.Values{"strategy": {id}, "code_sha": {strategySHA}, "market": {"binance"}, "request_id": {"0123456789abcdef0123456789abcdef"}}
}

func TestStrategiesPageShowsDetailAndButtonsOnlyOnTheRightStages(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	initial := get(h, "/strategies").Body.String()
	if len(fake.activityCalls) != 0 || !strings.Contains(initial, "전략 활동 열기") {
		t.Fatalf("strategy first screen = activity calls %v", fake.activityCalls)
	}
	rec := get(h, "/strategies?activity=live_one")
	if len(fake.activityCalls) != 1 || fake.activityCalls[0] != "live_one" {
		t.Fatalf("strategy detail calls = %v", fake.activityCalls)
	}
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	body := rec.Body.String()
	for _, want := range []string{strategySHA, "binance, upbit", "시장 3000000 KRW · 기본 종목 1500000 KRW", "1.76", "232", "88.8", "evidence/b", "decision/x", "단계 이력", "/strategies\">전략", "실전 실행 중", "최근 신호", "최근 체결", "2026-12-03T05:01:00Z", "005930", "buy", "수량 2", "가격 71000", "KIS", "below_threshold", "점수가 기준보다 낮음", "2026-12-10", "미제공", "not_persisted", "조회 실패", "UndefinedTable"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Group order: live, live_candidate, mock_running, backtest.
	last := -1
	for _, id := range []string{"live_one", "cand_one", "mock_one", "bt_one"} {
		i := strings.Index(body, `id="strategy-`+id+`"`)
		if i <= last {
			t.Errorf("%s out of group order", id)
		}
		last = i
	}
	article := func(id string) string {
		start := strings.Index(body, `id="strategy-`+id+`"`)
		end := strings.Index(body[start:], "</article>")
		return body[start : start+end]
	}
	for id, want := range map[string]struct{ approve, pause bool }{
		"live_one": {false, true}, "cand_one": {true, false}, "mock_one": {false, false}, "bt_one": {false, false},
	} {
		a := article(id)
		if got := strings.Contains(a, `value="approve"`); got != want.approve {
			t.Errorf("%s approve button = %v", id, got)
		}
		if got := strings.Contains(a, `value="pause"`); got != want.pause {
			t.Errorf("%s pause button = %v", id, got)
		}
	}
}

func TestStrategyActivityRowReadsNestedLiveEventFields(t *testing.T) {
	row := at.StrategyActivityRow{
		"source":  []byte(`"kis_live_p2_nxt_events"`),
		"at":      []byte(`"2026-12-03T05:02:00Z"`),
		"payload": []byte(`{"symbol":"005930","side":"sell","quantity":3,"price":"71200","venue":"NXT"}`),
	}
	got := strategyActivityRow(row)
	if got.Time != "2026-12-03T05:02:00Z" || got.Symbol != "005930" || got.Side != "sell" || got.Quantity != "3" || got.Price != "71200" || got.Venue != "NXT" {
		t.Fatalf("activity row = %+v", got)
	}
}

func TestStrategyActivityRowPrefersFillPriceToPlannedPrice(t *testing.T) {
	row := at.StrategyActivityRow{
		"source":  []byte(`"kis_mock_order_ledger"`),
		"price":   []byte(`"71000"`),
		"payload": []byte(`{"fill_price":"71234","intended_price":"70900"}`),
	}
	if got := strategyActivityRow(row).Price; got != "71234" {
		t.Fatalf("activity fill price = %q", got)
	}
}

func TestStrategyActivityMockOrderPricesStaySideSpecific(t *testing.T) {
	for _, tc := range []struct {
		side, want string
	}{
		{"buy", "entry"}, {"sell", "exit"},
	} {
		row := at.StrategyActivityRow{
			"source":      []byte(`"mock_strategy_orders"`),
			"side":        []byte(`"` + tc.side + `"`),
			"entry_price": []byte(`"entry"`),
			"exit_price":  []byte(`"exit"`),
		}
		if got := strategyActivityRow(row).Price; got != tc.want {
			t.Errorf("%s mock order price = %q, want %q", tc.side, got, tc.want)
		}
	}
}

func TestStrategiesPageShowsATActivityUnavailableStatuses(t *testing.T) {
	for _, status := range []int{http.StatusUnauthorized, http.StatusNotFound, http.StatusInternalServerError} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			h, fake := newStrategiesBoard(t, "")
			fake.activityStatuses = map[string]int{"mock_one": status}
			rec := get(h, "/strategies?activity=mock_one")
			body := rec.Body.String()
			if rec.Code != http.StatusOK || !strings.Contains(body, "조회 불가") {
				t.Fatalf("status %d body %s", rec.Code, body)
			}
			wantFailure := "AT 조회 불가 (HTTP " + strconv.Itoa(status)
			if status == http.StatusInternalServerError {
				wantFailure = "AT 조회 실패 (HTTP 500)"
			}
			if !strings.Contains(body, wantFailure) {
				t.Fatalf("status %d failure text missing %q", status, wantFailure)
			}
			if status == http.StatusNotFound && strings.Contains(body, "전략 없음") {
				t.Fatalf("404 activity failure misidentifies strategy: %s", body)
			}
			start := strings.Index(body, `id="strategy-mock_one"`)
			end := strings.Index(body[start:], "</article>")
			article := body[start : start+end]
			if strings.Contains(article, "표시할 신호가 없습니다") || strings.Contains(article, "원천 상태를 제공하지 않았습니다") {
				t.Fatalf("unavailable activity was rendered as empty data: %s", article)
			}
		})
	}
}

func TestStrategiesPageActivityListSourceAvailability(t *testing.T) {
	tests := []struct {
		name, list, row, failed, missing, expected string
	}{
		{"signals empty all read", "signals", `"signals":[]`, "", "", "표시할 신호가 없습니다."},
		{"fills empty all read", "fills", `"fills":[]`, "", "", "표시할 체결이 없습니다."},
		{"watch empty all read", "watch", `"why_not_bought":{"level_plan_watch_reasons":[]}`, "", "", "조회된 레벨 플랜 매수 보류 사유가 없습니다."},
		{"signals empty failed", "signals", `"signals":[]`, "kis_mock_signal_ledger", "", "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · kis_mock_signal_ledger"},
		{"fills empty failed", "fills", `"fills":[]`, "kiwoom_mock_order_ledger", "", "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · kiwoom_mock_order_ledger"},
		{"watch empty failed", "watch", `"why_not_bought":{"level_plan_watch_reasons":[]}`, "level_plan_watch_reasons", "", "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · level_plan_watch_reasons"},
		{"signals missing source", "signals", `"signals":[]`, "", "kis_mock_signal_ledger", "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · kis_mock_signal_ledger"},
		{"fills missing source", "fills", `"fills":[]`, "", "kis_mock_order_ledger", "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · kis_mock_order_ledger"},
		{"watch missing source", "watch", `"why_not_bought":{"level_plan_watch_reasons":[]}`, "", "level_plan_watch_reasons", "조회하지 못한 원천이 있어 없다고 할 수 없습니다 · level_plan_watch_reasons"},
		{"signals rows and failed source", "signals", `"signals":[{"source":"kis_mock_signal_ledger","symbol":"005930","side":"buy","intended_quantity":1,"intended_price":"70000"}]`, "kis_mock_signal_ledger", "", "조회 실패 원천: kis_mock_signal_ledger"},
		{"fills rows and failed source", "fills", `"fills":[{"source":"kis_mock_order_ledger","symbol":"005930","side":"buy","quantity":1,"fill_price":"70100"}]`, "kis_mock_order_ledger", "", "조회 실패 원천: kis_mock_order_ledger"},
		{"watch rows and failed source", "watch", `"why_not_bought":{"level_plan_watch_reasons":[{"market":"kr","symbol":"005930","reason_code":"watch"}]}`, "level_plan_watch_reasons", "", "조회 실패 원천: level_plan_watch_reasons"},
		{"not persisted ignored", "watch", `"why_not_bought":{"level_plan_watch_reasons":[]}`, "", "", "조회된 레벨 플랜 매수 보류 사유가 없습니다."},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h, fake := newStrategiesBoard(t, "")
			fake.activityResponse = activityResponse(tc.list, tc.row, tc.failed, tc.missing, tc.name == "not persisted ignored")
			body := get(h, "/strategies?activity=mock_one").Body.String()
			if !strings.Contains(body, tc.expected) {
				t.Errorf("page lacks %q", tc.expected)
			}
			if strings.Contains(tc.name, "rows") && !strings.Contains(body, "005930") {
				t.Errorf("available rows disappeared after source failure")
			}
			if tc.name == "not persisted ignored" {
				for _, none := range []string{"표시할 신호가 없습니다.", "표시할 체결이 없습니다.", "조회된 레벨 플랜 매수 보류 사유가 없습니다."} {
					if !strings.Contains(body, none) {
						t.Errorf("not_persisted changed list status; missing %q", none)
					}
				}
				if strings.Contains(body, "조회하지 못한 원천이 있어 없다고 할 수 없습니다") || strings.Contains(body, "조회 실패 원천:") {
					t.Errorf("not_persisted changed list status")
				}
			}
		})
	}
}

func activityResponse(list, row, failed, missing string, notPersisted bool) string {
	names := []string{"mock_strategy_orders", "kis_mock_signal_ledger", "kiwoom_mock_signal_ledger", "kis_mock_order_ledger", "kiwoom_mock_order_ledger", "level_plan_watch_reasons", "kis_live_p2_nxt_events", "kis_us_daymarket_pilot_events"}
	var sources []string
	for _, name := range names {
		if name == missing {
			continue
		}
		if name == failed {
			sources = append(sources, fmt.Sprintf(`%q:{"available":false,"reason":"offline"}`, name))
		} else {
			sources = append(sources, fmt.Sprintf(`%q:{"available":true}`, name))
		}
	}
	if notPersisted {
		sources = append(sources, `"level_plan_executor_refusals":{"available":false,"reason":"not_persisted"}`)
	}
	signals, fills, watch := `"signals":[]`, `"fills":[]`, `"why_not_bought":{"level_plan_watch_reasons":[]}`
	switch list {
	case "signals":
		signals = row
	case "fills":
		fills = row
	case "watch":
		watch = row
	}
	return `{"strategy_id":"mock_one","stage":"mock_running","history":[],"status":"research",` + signals + `,` + fills + `,` + watch + `,"sources":{` + strings.Join(sources, ",") + `}}`
}

func TestStrategiesPageKeepsEmptyActivityMessagesInListItems(t *testing.T) {
	h, fake := newStrategiesBoard(t, "")
	fake.emptyActivity = true
	body := get(h, "/strategies?activity=mock_one").Body.String()
	for _, want := range []string{
		`<ul><li>표시할 신호가 없습니다.</li></ul>`,
		`<ul><li>표시할 체결이 없습니다.</li></ul>`,
		`<ul><li>조회된 레벨 플랜 매수 보류 사유가 없습니다.</li></ul>`,
		`<code>level_plan_executor_refusals</code>: 미제공 · 사유: <code>not_persisted</code>`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("empty activity page lacks list item %q", want)
		}
	}
}

func TestStrategiesApprovalHiddenWithoutToken(t *testing.T) {
	h, fake := newStrategiesBoard(t, "")
	body := get(h, "/strategies").Body.String()
	if strings.Contains(body, `value="approve"`) || strings.Contains(body, `value="pause"`) || !strings.Contains(body, "cand_one") {
		t.Fatal("read-only page must list strategies and hide both buttons")
	}
	if rec := get(h, "/strategies/confirm?strategy=cand_one&action=approve"); rec.Code != http.StatusNotFound {
		t.Errorf("confirm status %d", rec.Code)
	}
	for _, action := range []string{"approve", "pause"} {
		if rec := post(h, "/strategies/"+action, confirmForm("cand_one")); rec.Code != http.StatusNotFound {
			t.Errorf("%s status %d", action, rec.Code)
		}
	}
	if len(fake.posts) != 0 {
		t.Fatalf("AT got %d writes", len(fake.posts))
	}
}

func TestStrategyConfirmShowsWhatIsDecidedAndMintsRequestIDPerClick(t *testing.T) {
	h, _ := newStrategiesBoard(t, "approval-token")
	rec := get(h, "/strategies/confirm?strategy=cand_one&action=approve")
	body := rec.Body.String()
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	for _, want := range []string{"cand_one", strategySHA, "binance, upbit", "시장 3000000 KRW", "operator@example.com", `action="/strategies/approve"`, `name="market" value="binance"`, `name="market" value="upbit"`, `required`} {
		if !strings.Contains(body, want) {
			t.Errorf("confirm page lacks %q", want)
		}
	}
	idOf := func(body string) string {
		_, rest, _ := strings.Cut(body, `name="request_id" value="`)
		id, _, _ := strings.Cut(rest, `"`)
		return id
	}
	first, second := idOf(body), idOf(get(h, "/strategies/confirm?strategy=cand_one&action=approve").Body.String())
	if !at.ValidRequestID(first) || first == second {
		t.Fatalf("request ids %q %q", first, second)
	}
	// The wrong stage for the action has no confirm step.
	if rec := get(h, "/strategies/confirm?strategy=cand_one&action=pause"); rec.Code != http.StatusConflict {
		t.Errorf("pause of a candidate: status %d", rec.Code)
	}
	if rec := get(h, "/strategies/confirm?strategy=mock_one&action=approve"); rec.Code != http.StatusConflict {
		t.Errorf("approve of a mock strategy: status %d", rec.Code)
	}
	if rec := get(h, "/strategies/confirm?strategy=nope&action=approve"); rec.Code != http.StatusNotFound {
		t.Errorf("unknown strategy: status %d", rec.Code)
	}
}

func TestStrategyPostUsesAuthContextEmailAndIgnoresClientEmail(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	form := confirmForm("cand_one")
	for _, name := range []string{"email", "operator_email", "X-Operator-Email", "operator"} {
		form.Set(name, "attacker@example.com")
	}
	rec := post(h, "/strategies/approve?email=attacker@example.com", form, func(r *http.Request) {
		r.Header.Set("X-Operator-Email", "attacker@example.com")
		r.Header.Set("Cf-Access-Authenticated-User-Email", "attacker@example.com")
	})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "live") {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.posts) != 1 {
		t.Fatalf("AT writes: %d", len(fake.posts))
	}
	p := fake.posts[0]
	if p.Email != "operator@example.com" || p.Token != "approval-token" || p.Path != "/trading/api/strategy-registry/strategies/cand_one/approve" {
		t.Fatalf("AT saw %+v", p)
	}
	if strings.Contains(p.Body, "attacker") || !strings.Contains(p.Body, `"request_id":"0123456789abcdef0123456789abcdef"`) || !strings.Contains(p.Body, strategySHA) || !strings.Contains(p.Body, `"market":"binance"`) || strings.Contains(p.Body, "version") {
		t.Fatalf("AT body %s", p.Body)
	}
	if rec := post(h, "/strategies/pause", confirmForm("live_one")); rec.Code != http.StatusOK || !strings.HasSuffix(fake.posts[1].Path, "/live_one/pause") {
		t.Fatalf("pause: %d %+v", rec.Code, fake.posts)
	}
}

func TestStrategyPostNeedsIdentitySameOriginAndWellFormedFields(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	noIdentity := httptest.NewRequest(http.MethodPost, "/strategies/approve", strings.NewReader(confirmForm("cand_one").Encode()))
	noIdentity.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	noIdentity.Header.Set("Origin", "http://example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, noIdentity)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("no identity: status %d", rec.Code)
	}
	if rec := post(h, "/strategies/approve", confirmForm("cand_one"), func(r *http.Request) { r.Header.Del("Origin") }); rec.Code != http.StatusNotFound {
		t.Errorf("no origin: status %d", rec.Code)
	}
	if rec := post(h, "/strategies/approve", confirmForm("cand_one"), func(r *http.Request) { r.Header.Set("Origin", "http://evil.example") }); rec.Code != http.StatusNotFound {
		t.Errorf("cross origin: status %d", rec.Code)
	}
	for name, mutate := range map[string]func(url.Values){
		"bad id":      func(f url.Values) { f.Set("strategy", "../x") },
		"bad request": func(f url.Values) { f.Set("request_id", "short") },
		"bad market":  func(f url.Values) { f.Set("market", "mars") },
		"no market":   func(f url.Values) { f.Del("market") },
	} {
		form := confirmForm("cand_one")
		mutate(form)
		if rec := post(h, "/strategies/approve", form); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status %d", name, rec.Code)
		}
	}
	if len(fake.posts) != 0 {
		t.Fatalf("AT got %d writes", len(fake.posts))
	}
}

func TestStrategyPostAcceptsEveryRegistryMarket(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	form := confirmForm("cand_one")
	form.Set("market", "us")
	if rec := post(h, "/strategies/approve", form); rec.Code != http.StatusOK {
		t.Fatalf("approve us: status %d body %s", rec.Code, rec.Body.String())
	}
	if len(fake.posts) != 1 || !strings.Contains(fake.posts[0].Body, `"market":"us"`) {
		t.Fatalf("AT saw %+v", fake.posts)
	}
}

func TestStrategyConfirmPauseSaysTheWholeStrategyStops(t *testing.T) {
	h, _ := newStrategiesBoard(t, "approval-token")
	body := get(h, "/strategies/confirm?strategy=live_one&action=pause").Body.String()
	if !strings.Contains(body, "전략 전체가 멈춥니다") || !strings.Contains(body, "새 live_candidate와 새 승인") {
		t.Fatalf("pause confirm does not state the scope: %s", body)
	}
}

func TestStrategyReplayedResultDoesNotClaimTheCurrentStage(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	fake.replayed = true
	body := post(h, "/strategies/pause", confirmForm("live_one")).Body.String()
	if !strings.Contains(body, "이미 처리된 요청입니다") || strings.Contains(body, "현재 단계 paused") || strings.Contains(body, "중지했습니다") {
		t.Fatalf("replayed result claims a current stage: %s", body)
	}
}

func TestStrategyATRefusalIsShownByItsCode(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	// Every code AT answers with shows under its own name with its Korean reason.
	for code, status := range map[string]int{
		"strategy_not_found":            http.StatusConflict,
		"not_live_candidate":            http.StatusConflict,
		"not_live":                      http.StatusConflict,
		"code_sha_mismatch":             http.StatusConflict,
		"market_mismatch":               http.StatusConflict,
		"request_id_conflict":           http.StatusConflict,
		"approval_role_not_provisioned": http.StatusConflict,
	} {
		fake.refuse, fake.refuseSt = code, status
		rec := post(h, "/strategies/approve", confirmForm("cand_one"))
		body := rec.Body.String()
		if rec.Code != status || !strings.Contains(body, "<code>"+code+"</code>") || !strings.Contains(body, at.StrategyRefusalCodes[code]) {
			t.Fatalf("%s: status %d body %s", code, rec.Code, body)
		}
	}
	fake.refuse, fake.refuseSt = "code_sha_mismatch", http.StatusConflict
	if body := post(h, "/strategies/approve", confirmForm("cand_one")).Body.String(); !strings.Contains(body, "코드 SHA가 현재 등록된 값과 다릅니다") {
		t.Fatalf("code_sha_mismatch reason missing: %s", body)
	}
	fake.refuse, fake.refuseSt = "made_up_code", http.StatusConflict
	body := post(h, "/strategies/approve", confirmForm("cand_one")).Body.String()
	if strings.Contains(body, "made_up_code") || !strings.Contains(body, "<code>upstream_unavailable</code>") {
		t.Fatalf("unknown code must collapse to upstream_unavailable: %s", body)
	}
}

func TestStrategyUnknownActionOutcomeCanRetrySameRequest(t *testing.T) {
	for _, action := range []string{"approve", "pause"} {
		for _, code := range []string{"timeout", "upstream_unavailable", "schema_mismatch"} {
			t.Run(action+"/"+code, func(t *testing.T) {
				h, fake := newStrategiesBoard(t, "approval-token")
				fake.refuse, fake.refuseSt = code, http.StatusGatewayTimeout
				form := confirmForm("cand_one")
				first := post(h, "/strategies/"+action, form)
				body := first.Body.String()
				if first.Code != http.StatusConflict || !strings.Contains(body, "처리 결과를 확인할 수 없습니다") || !strings.Contains(body, "결정이 이미 기록되었을 수 있습니다") {
					t.Fatalf("status %d body %s", first.Code, body)
				}
				for key, value := range map[string]string{"strategy": "cand_one", "code_sha": strategySHA, "market": "binance", "request_id": "0123456789abcdef0123456789abcdef"} {
					want := `name="` + key + `" value="` + value + `"`
					if !strings.Contains(body, want) {
						t.Errorf("form lacks %s: %s", want, body)
					}
				}
				if !strings.Contains(body, "/strategies/"+action) || !strings.Contains(body, "cand_one") || !strings.Contains(body, "binance") || !strings.Contains(body, actionText[action]) {
					t.Errorf("retry form does not name repeated action: %s", body)
				}
			})
		}
	}
}

func TestStrategyPlainActionErrorCanRetryAndReplay(t *testing.T) {
	h, err := New(&fixture{}, WithStrategies(strategyActionErrorSource{err: fmt.Errorf("plain failure")}))
	if err != nil {
		t.Fatal(err)
	}
	form := confirmForm("cand_one")
	first := post(h, "/strategies/approve", form)
	if first.Code != http.StatusConflict || !strings.Contains(first.Body.String(), "처리 결과를 확인할 수 없습니다") {
		t.Fatalf("first status %d body %s", first.Code, first.Body.String())
	}
	if !strings.Contains(first.Body.String(), `name="request_id" value="0123456789abcdef0123456789abcdef"`) {
		t.Fatalf("retry form lost original ID: %s", first.Body.String())
	}
}

func TestStrategyUnknownFailureRetryReplaysSameRequestID(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	fake.refuse, fake.refuseSt, fake.refuseOnce = "timeout", http.StatusGatewayTimeout, true
	form := confirmForm("cand_one")
	first := post(h, "/strategies/pause", form)
	if first.Code != http.StatusConflict || !strings.Contains(first.Body.String(), `name="request_id" value="0123456789abcdef0123456789abcdef"`) {
		t.Fatalf("first status %d body %s", first.Code, first.Body.String())
	}
	second := post(h, "/strategies/pause", form)
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), "이미 처리된 요청입니다") || len(fake.posts) != 2 {
		t.Fatalf("second status %d body %s posts=%+v", second.Code, second.Body.String(), fake.posts)
	}
	want := `"request_id":"0123456789abcdef0123456789abcdef"`
	if !strings.Contains(fake.posts[0].Body, want) || !strings.Contains(fake.posts[1].Body, want) {
		t.Fatalf("retry changed the AT request ID: %+v", fake.posts)
	}
}

func TestStrategyKnownActionRefusalsDoNotRetry(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	for _, code := range []string{"approval_role_not_provisioned"} {
		fake.refuse, fake.refuseSt = code, http.StatusConflict
		rec := post(h, "/strategies/approve", confirmForm("cand_one"))
		body := rec.Body.String()
		if rec.Code != http.StatusConflict || !strings.Contains(body, "승인하지 못했습니다") || !strings.Contains(body, "<code>"+code+"</code>") || strings.Contains(body, `<form method="post"`) {
			t.Errorf("%s: status %d body %s", code, rec.Code, body)
		}
	}
	fake.refuse = "code_sha_mismatch"
	rec := post(h, "/strategies/approve", confirmForm("cand_one"))
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "코드 SHA가 현재 등록된 값과 다릅니다") || strings.Contains(rec.Body.String(), `<form method="post"`) {
		t.Fatalf("conflict refusal changed: status %d body %s", rec.Code, rec.Body.String())
	}
	for _, code := range []string{"approval_disabled"} {
		h, err := New(&fixture{}, WithStrategies(strategyActionErrorSource{err: &at.StrategyRefusal{Code: code}}))
		if err != nil {
			t.Fatal(err)
		}
		rec := post(h, "/strategies/approve", confirmForm("cand_one"))
		if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "승인하지 못했습니다") || !strings.Contains(rec.Body.String(), "<code>"+code+"</code>") || strings.Contains(rec.Body.String(), `<form method="post"`) {
			t.Errorf("%s: status %d body %s", code, rec.Code, rec.Body.String())
		}
	}
}

func TestStrategyRetryFailureValuesAreEscaped(t *testing.T) {
	h, err := New(&fixture{}, WithStrategies(strategyActionErrorSource{err: fmt.Errorf("plain failure")}))
	if err != nil {
		t.Fatal(err)
	}
	form := confirmForm("cand_one")
	form.Set("code_sha", `sha<"`)
	rec := post(h, "/strategies/approve", form)
	body := rec.Body.String()
	for _, escaped := range []string{`sha&lt;&#34;`} {
		if !strings.Contains(body, escaped) {
			t.Errorf("missing escaped value %q in %s", escaped, body)
		}
	}
}

func TestStrategyConfirmReadFailureKeepsGatewayStatus(t *testing.T) {
	h, fake := newStrategiesBoard(t, "approval-token")
	fake.listStatus = http.StatusServiceUnavailable
	rec := get(h, "/strategies/confirm?strategy=cand_one&action=approve")
	if rec.Code != http.StatusBadGateway {
		t.Fatalf("confirm list read failure status %d body %s", rec.Code, rec.Body.String())
	}
}

func TestStrategiesAbsentWhenNotConfigured(t *testing.T) {
	h, err := New(&fixture{})
	if err != nil {
		t.Fatal(err)
	}
	if rec := get(h, "/strategies"); rec.Code != http.StatusNotFound {
		t.Errorf("/strategies status %d", rec.Code)
	}
	if rec := get(h, "/"); strings.Contains(rec.Body.String(), "/strategies") {
		t.Error("nav link shown without the page")
	}
}
