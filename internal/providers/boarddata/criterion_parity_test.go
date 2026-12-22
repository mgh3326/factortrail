package boarddata_test

import (
	"context"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/auth"
	"github.com/mgh3326/factortrail/internal/board"
	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/mcp"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/boarddata"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const (
	operator = "op@example.com"
	v1       = "criterion.learn-a.v1"
	v2       = "criterion.learn-a.v2"
)

// twoCriteria is the criteria store: two versions, no practice, no journal.
type twoCriteria struct{ board.CriteriaStore }

func (twoCriteria) ListCriterionVersions(context.Context, string) ([]predictions.CriterionVersion, error) {
	var out []predictions.CriterionVersion
	for n, strategy := range []string{v1, v2} {
		out = append(out, predictions.CriterionVersion{CriterionDraft: predictions.CriterionDraft{Key: "learn-a", Concept: "fakeout", State: "draft"},
			Version: n + 1, StrategyID: strategy})
	}
	return out, nil
}

func (twoCriteria) ListOwnedTopDownPractice(context.Context, string) ([]predictions.TopDownPracticeRow, error) {
	return nil, nil
}

func (twoCriteria) ListTradeJournalEntries(context.Context, string) ([]predictions.TradeJournalEntry, error) {
	return nil, nil
}

func order(id int64, episode, side, status string) *boarddata.FixtureOrder {
	opened := time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC).Add(time.Duration(id) * time.Minute)
	return &boarddata.FixtureOrder{ID: id, StrategyID: v1, Venue: "binance_spot_demo", AccountRef: "synthetic",
		EpisodeID: episode, Symbol: "SYNUSDT", Side: side, ClientOrderID: episode, Status: status, OpenedAt: &opened}
}

func text(s string) *string { return &s }

// planLeg is a level_plan_mock executor leg; filled is empty for no fill.
func planLeg(id int64, plan, leg, side, status, filled, price string) *boarddata.FixtureOrder {
	o := order(id, "plan-"+plan, side, status)
	o.ClientOrderID = "lpm-" + plan + "-" + leg
	o.Meta = map[string]any{"executor": "level_plan_mock", "leg": leg, "plan_id": plan, "plan_version": "1"}
	if filled != "" {
		o.Meta["filled_qty"] = filled
		o.Meta["fill_observed_at"] = o.OpenedAt.Format(time.RFC3339)
	}
	if side == "buy" {
		o.EntryPrice = text(price)
	} else {
		o.ExitPrice = text(price)
	}
	return o
}

// journal holds, under version 1: a closed journal entry (+1.5), a closed level
// plan (+6.5), a resting level plan, a resting and a partly filled journal
// entry, a canceled one and an uncertain one. Version 2 has nothing.
func journal() *boarddata.FixtureJournal {
	closed := order(1, "a", "buy", "closed")
	closed.EntryPrice, closed.ExitPrice, closed.RealizedPnL = text("10"), text("11.5"), text("1.5")
	at := closed.OpenedAt.Add(time.Hour)
	closed.ClosedAt = &at
	exit := order(2, "a", "sell", "closed")
	exit.ClientOrderID = "a-x"
	return &boarddata.FixtureJournal{Orders: []*boarddata.FixtureOrder{
		closed, exit,
		planLeg(3, "1", "entry", "buy", "filled", "2", "100"),
		planLeg(4, "1", "target", "sell", "filled", "2", "103.25"),
		planLeg(5, "2", "entry", "buy", "accepted", "", "90"),
		order(6, "r", "buy", "accepted"),
		order(7, "p", "buy", "partially_filled"),
		order(8, "c", "buy", "canceled"),
		order(9, "u", "buy", "sending"),
	}}
}

// plain is a value as its JSON reads, numbers kept exact.
func plain(t *testing.T, v any) any {
	t.Helper()
	encoded, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	decoder := json.NewDecoder(strings.NewReader(string(encoded)))
	decoder.UseNumber()
	if err := decoder.Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// tool calls one MCP tool and decodes its structured content into out.
func tool(t *testing.T, url, name string, args map[string]any, out any) {
	t.Helper()
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, url, strings.NewReader(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json, text/event-stream")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Result struct {
			IsError           bool            `json:"isError"`
			StructuredContent json.RawMessage `json:"structuredContent"`
		} `json:"result"`
	}
	if err := json.Unmarshal(raw, &reply); err != nil || reply.Result.IsError || reply.Result.StructuredContent == nil {
		t.Fatalf("%s: %v %s", name, err, raw)
	}
	decoder := json.NewDecoder(strings.NewReader(string(reply.Result.StructuredContent)))
	decoder.UseNumber()
	if err := decoder.Decode(out); err != nil {
		t.Fatal(err)
	}
}

type toolPage struct {
	Data []map[string]any `json:"data"`
}

func TestMockToolsAndCriterionReadTheSameJournal(t *testing.T) {
	source := journal().Reader()
	reader := criterionresults.Reader{Store: twoCriteria{}, Mock: source}
	handler, err := mcp.NewHandler(mcp.Options{Profile: "retro", Version: "test", MockRetro: source,
		CriterionResults: reader, OperatorEmails: []string{operator}})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()

	var trips, experiments toolPage
	var results criterionresults.Results
	tool(t, server.URL, "mock_round_trips", map[string]any{"strategy_id": v1}, &trips)
	tool(t, server.URL, "mock_experiments", map[string]any{"strategy_id": v1}, &experiments)
	tool(t, server.URL, "criterion_results", map[string]any{"key": "learn-a"}, &results)

	// Episodes: what criterion reads is row for row what the tool returns.
	strategy, limit := v1, 500
	got, err := source.StrategyTrips(context.Background(), &autotrader.MockRoundTripsParams{StrategyId: &strategy, Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	if want := plain(t, trips.Data); !reflect.DeepEqual(plain(t, got.Result["data"]), want) {
		t.Errorf("criterion rows = %v\ntool rows = %v", plain(t, got.Result["data"]), want)
	}

	// P&L and counts: criterion_results, mock_round_trips and mock_experiments agree.
	states := map[string]int{"open": 0, "closed": 0, "not_filled": 0, "unresolved": 0}
	var sum big.Rat
	for _, row := range trips.Data {
		states[row["state"].(string)]++
		if row["state"] == "closed" {
			pnl, ok := new(big.Rat).SetString(row["realized_pnl_amount"].(string))
			if !ok {
				t.Fatalf("row = %v", row)
			}
			sum.Add(&sum, pnl)
		}
	}
	if want := (map[string]int{"open": 3, "closed": 2, "not_filled": 1, "unresolved": 1}); !reflect.DeepEqual(states, want) {
		t.Fatalf("tool states = %v", states)
	}
	mock := results.Versions[0].Mock
	if mock.Status != criterionresults.MockOK || !reflect.DeepEqual(mock.States, states) || mock.Truncated || len(mock.Currencies) != 1 {
		t.Fatalf("v1 mock = %+v", mock)
	}
	usdt := mock.Currencies[0]
	if usdt.Currency != "USDT" || usdt.Closed != 2 || usdt.UnknownPnL != 0 || usdt.PnL == nil || *usdt.PnL != "8" || sum.RatString() != "8" {
		t.Errorf("v1 pnl = %+v, tool sum %s", usdt, sum.RatString())
	}
	if len(experiments.Data) != 1 || experiments.Data[0]["episode_pnl_amount"] != *usdt.PnL {
		t.Errorf("experiments = %v", experiments.Data)
	}
	// Two closed and the partly filled entry. The two resting entries are open
	// round trips and not fills.
	if mock.Fills == nil || *mock.Fills != 3 {
		t.Errorf("v1 mock = %+v", mock)
	}
	if none := results.Versions[1].Mock; none.Status != criterionresults.MockNoRunner {
		t.Errorf("v2 mock = %+v", none)
	}

	// The board page renders the same reader's numbers.
	if mock.Fills == nil {
		t.FailNow()
	}
	page, err := board.New(nil, board.WithCriteria(twoCriteria{}), board.WithCriterionResults(reader))
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/criteria/learn-a/results", nil)
	request = request.WithContext(auth.WithIdentity(request.Context(), auth.Identity{Email: operator}))
	response := httptest.NewRecorder()
	page.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /criteria/learn-a/results = %d %.200s", response.Code, response.Body.String())
	}
	cells := func(label, a, b string) string {
		return `<th scope="row">` + label + `</th><td>` + a + `</td><td>` + b + `</td>`
	}
	for _, want := range []string{
		cells("모의 체결", strconv.Itoa(*mock.Fills)+"건", "실행기 없음 (no runner yet)"),
		cells("모의 · 보유", "3", "—"),
		cells("모의 · 청산", "2", "—"),
		cells("모의 USDT 손익", "8", "—"),
	} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("page lacks %s", want)
		}
	}
}

// One strategy past the read cap is that version's alone: the next one is still
// read, and the capped one is neither "no runner" nor zero.
func TestCappedStrategyDoesNotHideTheNextVersion(t *testing.T) {
	fixture := &boarddata.FixtureJournal{}
	for id := range int64(5001) {
		fixture.Orders = append(fixture.Orders, order(id+1, "e"+strconv.FormatInt(id, 10), "buy", "canceled"))
	}
	healthy := order(9001, "h", "buy", "canceled")
	healthy.StrategyID = v2
	fixture.Orders = append(fixture.Orders, healthy)
	out, err := criterionresults.Reader{Store: twoCriteria{}, Mock: fixture.Reader()}.Read(context.Background(),
		criterionresults.Query{Owner: operator, Key: "learn-a"})
	if err != nil {
		t.Fatal(err)
	}
	if capped := out.Versions[0].Mock; capped.Status != criterionresults.MockUnavailable || capped.Fills != nil || len(capped.States) != 0 || len(capped.Currencies) != 0 || capped.Truncated {
		t.Errorf("v1 = %+v", capped)
	}
	if next := out.Versions[1].Mock; next.Status != criterionresults.MockOK || next.States["not_filled"] != 1 {
		t.Errorf("v2 = %+v", next)
	}
}

// A journal that cannot be read is unavailable, never "no runner", and is not
// waited out again for every version.
func TestJournalFailureIsReadOnce(t *testing.T) {
	fixture := journal()
	fixture.Fail = true
	out, err := criterionresults.Reader{Store: twoCriteria{}, Mock: fixture.Reader()}.Read(context.Background(),
		criterionresults.Query{Owner: operator, Key: "learn-a"})
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range out.Versions {
		if v.Mock.Status != criterionresults.MockUnavailable || v.Mock.Fills != nil || v.Mock.Message == criterionresults.NoRunnerMessage {
			t.Errorf("v%d = %+v", v.Version, v.Mock)
		}
	}
	if fixture.Reads != 1 {
		t.Errorf("journal read %d times", fixture.Reads)
	}
}

func TestCriterionDirectReadUsesOneTransactionPerStrategy(t *testing.T) {
	const episodes = 501
	fixture := &boarddata.FixtureJournal{}
	for id := range int64(episodes) {
		fixture.Orders = append(fixture.Orders, order(id+1, strconv.FormatInt(id, 10), "buy", "canceled"))
	}
	out, err := (criterionresults.Reader{Store: twoCriteria{}, Mock: fixture.Reader()}).Read(t.Context(),
		criterionresults.Query{Owner: operator, Key: "learn-a", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := out.Versions[0].Mock; fixture.Reads != 1 || got.Status != criterionresults.MockOK ||
		got.Truncated || got.States["not_filled"] != episodes {
		t.Fatalf("read transactions=%d, mock=%+v", fixture.Reads, got)
	}
}
