package criterionresults

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const owner = "op@example.com"

var now = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

type memStore struct {
	versions []predictions.CriterionVersion
	practice []predictions.TopDownPracticeRow
	journal  []predictions.TradeJournalEntry
}

func (m *memStore) ListCriterionVersions(_ context.Context, key string) ([]predictions.CriterionVersion, error) {
	var out []predictions.CriterionVersion
	for _, v := range m.versions {
		if key == "" || v.Key == key {
			out = append(out, v)
		}
	}
	return out, nil
}

func (m *memStore) ListOwnedTopDownPractice(_ context.Context, who string) ([]predictions.TopDownPracticeRow, error) {
	var out []predictions.TopDownPracticeRow
	for _, r := range m.practice {
		if r.OwnerEmail == who {
			out = append(out, r)
		}
	}
	return out, nil
}

func (m *memStore) ListTradeJournalEntries(_ context.Context, who string) ([]predictions.TradeJournalEntry, error) {
	var out []predictions.TradeJournalEntry
	for _, e := range m.journal {
		if e.OwnerEmail == who {
			out = append(out, e)
		}
	}
	return out, nil
}

func version(n int, stopRule string, minR float64) predictions.CriterionVersion {
	return predictions.CriterionVersion{
		CriterionDraft: predictions.CriterionDraft{Key: "learn-a", Concept: "pullback", Markets: []string{"crypto"}, StopRule: stopRule,
			Conditions: predictions.CriterionConditions{MinR: &minR}, State: "study"},
		Version: n, CreatedAt: now.Add(time.Duration(n-10) * 24 * time.Hour),
		StrategyID: "criterion.learn-a.v" + string(rune('0'+n)),
	}
}

// madeKlines serves flat bars around 101 unless set says otherwise.
type madeKlines map[time.Time][4]string

func (k madeKlines) ClosedUntil(_ context.Context, _, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	var out []binancepublic.Kline
	for at := cutoff.Truncate(time.Hour).Add(-time.Hour); len(out) < count; at = at.Add(-time.Hour) {
		v, ok := k[at]
		if !ok {
			v = [4]string{"101", "102", "100.5", "101"}
		}
		out = append(out, binancepublic.Kline{Open: at, Close: at.Add(time.Hour), O: v[0], H: v[1], L: v[2], C: v[3], BaseVolume: "1"})
	}
	slices.Reverse(out)
	return out, nil
}

func practiceRow(version int, trigger time.Time) predictions.TopDownPracticeRow {
	row := predictions.TopDownPracticeRow{Market: "binance", Symbol: "SYNUSDT", TriggerTF: "1h", TriggerAt: trigger, Direction: "bull",
		Entry: "100", Stop: "98", Target: "104", Target2: "108", Deadline: 4, OwnerEmail: owner, SavedAt: now.Add(-time.Hour)}
	if version > 0 {
		row.Criterion = predictions.CriterionRef{Key: "learn-a", Version: version}
	}
	return row
}

func entry(version int, exit, currency string, closed time.Time) predictions.TradeJournalEntry {
	e := predictions.TradeJournalEntry{OwnerEmail: owner, Source: "practice", Side: "long", EntryPrice: "100", ExitPrice: exit,
		InitialStop: "98", Quantity: "1", Fee: "0", Currency: currency, OpenedAt: closed.Add(-time.Hour), ClosedAt: &closed}
	if version > 0 {
		e.Criterion = predictions.CriterionRef{Key: "learn-a", Version: version}
	}
	return e
}

var (
	winAt  = time.Date(2026, 5, 4, 0, 0, 0, 0, time.UTC)
	stopAt = time.Date(2026, 5, 5, 0, 0, 0, 0, time.UTC)
	flatAt = time.Date(2026, 5, 6, 0, 0, 0, 0, time.UTC)

	klines = madeKlines{
		// Fills at 100, then both targets: R 3, after the 0.125 cost 2.875.
		winAt.Add(time.Hour):     {"101", "101", "99.5", "101"},
		winAt.Add(2 * time.Hour): {"101", "109", "100.5", "108"},
		// Fills and stops on one bar: R -1, after cost -1.125.
		stopAt.Add(time.Hour): {"101", "101", "97", "101"},
	}
)

func twoVersions() *memStore {
	upbit := practiceRow(1, winAt)
	upbit.Market = "upbit"
	foreign := practiceRow(1, winAt)
	foreign.OwnerEmail = "other@example.com"
	return &memStore{
		versions: []predictions.CriterionVersion{version(1, "swing low", 2), version(2, "swing low", 3)},
		practice: []predictions.TopDownPracticeRow{
			practiceRow(1, winAt), practiceRow(1, stopAt), practiceRow(1, flatAt), upbit, foreign,
			practiceRow(2, winAt), practiceRow(0, winAt),
		},
		journal: []predictions.TradeJournalEntry{
			entry(1, "104", "USDT", winAt), // R 2, +4
			entry(1, "99", "USDT", stopAt), // R -0.5, -1
			entry(1, "", "USDT", flatAt),   // no exit: R, result and P&L unknown
			entry(1, "102", "KRW", flatAt), // R 1, +2
			entry(2, "98", "USDT", winAt),  // R -1, -2
			entry(0, "110", "USDT", winAt), // names no criterion
		},
	}
}

func reader(store Store, mock MockSource) Reader {
	return Reader{Store: store, Klines: klines, Mock: mock, Now: func() time.Time { return now }}
}

func read(t *testing.T, r Reader, q Query) Results {
	t.Helper()
	q.Owner, q.Key = owner, "learn-a"
	out, err := r.Read(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func str(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestPerVersionAggregates(t *testing.T) {
	out := read(t, reader(twoVersions(), nil), Query{})
	if len(out.Versions) != 2 || out.Versions[0].Version != 1 || out.Versions[1].StrategyID != "criterion.learn-a.v2" {
		t.Fatalf("versions = %+v", out.Versions)
	}
	p := out.Versions[0].Practice
	wantOutcomes := map[string]int{"pending": 0, "not_entered": 1, "stopped": 1, "tp1_then_stop": 0, "tp1_then_tp2": 1, "deadline_exit": 0, "unknown": 1}
	// (2.875 - 1.125) / 2: the unfilled and the unreadable plan are in no average.
	if p.Count != 4 || p.Decided != 2 || p.UnknownR != 1 || str(p.AverageR) != "0.88" || !reflect.DeepEqual(p.Outcomes, wantOutcomes) {
		t.Errorf("v1 practice = %+v average %s", p, str(p.AverageR))
	}
	j := out.Versions[0].Journal
	// R 2, -0.5 and 1 are known; the open entry counts apart and not as zero.
	if j.Count != 4 || j.Results != 3 || j.UnknownR != 1 || str(j.WinRate) != "0.6667" || str(j.AverageR) != "0.83" {
		t.Errorf("v1 journal = %+v win %s avg %s", j.Totals, str(j.WinRate), str(j.AverageR))
	}
	if len(j.Currencies) != 2 || j.Currencies[0].Currency != "KRW" || str(j.Currencies[0].PnL) != "2" ||
		j.Currencies[1].Count != 3 || str(j.Currencies[1].PnL) != "3" || j.Currencies[1].UnknownPnL != 1 || str(j.Currencies[1].AverageR) != "0.75" {
		t.Errorf("v1 currencies = %+v", j.Currencies)
	}
}

// Rows saved against version 1 stay on it when version 2 is added.
func TestLaterVersionDoesNotTakeOldRows(t *testing.T) {
	store := twoVersions()
	later := store.versions[1]
	store.versions = store.versions[:1]
	store.practice = store.practice[:5]
	store.journal = store.journal[:4]
	before := read(t, reader(store, nil), Query{}).Versions[0]
	store.versions = append(store.versions, later)
	after := read(t, reader(store, nil), Query{})
	if !reflect.DeepEqual(before.Practice, after.Versions[0].Practice) || !reflect.DeepEqual(before.Journal, after.Versions[0].Journal) {
		t.Errorf("v1 changed: %+v -> %+v", before, after.Versions[0])
	}
	empty := after.Versions[1]
	if empty.Practice.Count != 0 || empty.Practice.AverageR != nil || empty.Journal.Count != 0 || empty.Journal.WinRate != nil || empty.Journal.AverageR != nil {
		t.Errorf("v2 = %+v %+v", empty.Practice, empty.Journal)
	}
}

func TestVersionChangesAndSelection(t *testing.T) {
	out := read(t, reader(twoVersions(), nil), Query{Version: 2})
	if len(out.Versions) != 1 || out.Versions[0].Version != 2 {
		t.Fatalf("versions = %+v", out.Versions)
	}
	// Changes are against version 1 even when only version 2 is asked for.
	want := []Change{{Field: "conditions.min_r", Before: "2", After: "3"}}
	if !reflect.DeepEqual(out.Versions[0].Changes, want) {
		t.Errorf("changes = %+v", out.Versions[0].Changes)
	}
	added := changes(map[string]string{"a": "1"}, map[string]string{"b": "2"})
	if !reflect.DeepEqual(added, []Change{{"a", "1", ""}, {"b", "", "2"}}) {
		t.Errorf("added and removed = %+v", added)
	}
}

func TestPeriodAndBadQueries(t *testing.T) {
	store := twoVersions()
	store.practice[0].SavedAt = now.AddDate(0, -3, 0)
	old := read(t, reader(store, nil), Query{Period: "month"})
	// Only the practice saved this month counts; every journal entry closed in May.
	if old.From == nil || old.Versions[0].Practice.Count != 3 || old.Versions[0].Journal.Count != 0 {
		t.Errorf("month = from %v practice %d journal %d", old.From, old.Versions[0].Practice.Count, old.Versions[0].Journal.Count)
	}
	r := reader(store, nil)
	for _, q := range []Query{{Owner: owner, Key: "learn-a", Period: "year"}, {Key: "learn-a"}, {Owner: owner}, {Owner: owner, Key: "learn-a", Version: -1}} {
		if _, err := r.Read(context.Background(), q); !errors.Is(err, predictions.CriterionInvalidArgument) {
			t.Errorf("%+v: %v", q, err)
		}
	}
	for _, q := range []Query{{Owner: owner, Key: "learn-b"}, {Owner: owner, Key: "learn-a", Version: 9}} {
		if _, err := r.Read(context.Background(), q); !errors.Is(err, predictions.CriterionNotFound) {
			t.Errorf("%+v: %v", q, err)
		}
	}
}

// memMock serves synthetic AT pages, one row per page.
type memMock struct {
	rows  map[string][]map[string]any
	err   error
	calls int
}

func (m *memMock) MockRoundTrips(_ context.Context, p *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	m.calls++
	if m.err != nil {
		return nil, m.err
	}
	rows := m.rows[*p.StrategyId]
	at := 0
	if p.Cursor != nil {
		at = int((*p.Cursor)[0] - '0')
	}
	result := autotrader.Result{"data": []any{}, "next_cursor": nil, "truncated": false, "total": json.Number("0")}
	if at < len(rows) {
		result["data"] = []any{rows[at]}
	}
	if at+1 < len(rows) {
		result["next_cursor"] = string(rune('0' + at + 1))
		result["truncated"] = true
	}
	return result, nil
}

func trip(strategy, state, currency string, pnl any) map[string]any {
	return map[string]any{"strategy_id": strategy, "mode": "mock", "state": state, "currency": currency,
		"realized_pnl_amount": pnl, "opened_at": "2026-05-04T00:00:00Z", "fill_time": nil, "closed_at": nil}
}

func tripAwaitingFill(strategy string) map[string]any {
	return map[string]any{"strategy_id": strategy, "mode": "mock", "state": "open", "reason": "awaiting_fill",
		"currency": "USD", "realized_pnl_amount": nil, "opened_at": "2026-05-04T00:00:00Z", "fill_time": nil, "closed_at": nil,
		"legs": []any{map[string]any{"role": "entry", "status": "accepted"}}}
}

func tripPartialAwaitingFill(strategy string) map[string]any {
	return map[string]any{"strategy_id": strategy, "mode": "mock", "state": "open", "reason": "awaiting_fill",
		"currency": "USD", "realized_pnl_amount": nil, "opened_at": "2026-05-04T00:00:00Z",
		"fill_time": "2026-05-04T00:02:00Z", "closed_at": nil,
		"legs": []any{map[string]any{"role": "entry", "status": "partially_filled"}}}
}

func TestMockFillsMatchTheVersionStrategy(t *testing.T) {
	v1 := "criterion.learn-a.v1"
	mock := &memMock{rows: map[string][]map[string]any{v1: {
		trip(v1, "closed", "USD", "3.00"), trip(v1, "closed", "USD", nil), trip(v1, "open", "USD", nil),
		tripAwaitingFill(v1), tripPartialAwaitingFill(v1), trip(v1, "not_filled", "USD", nil), trip("criterion.learn-a.v2", "closed", "USD", "100"),
	}}}
	out := read(t, reader(twoVersions(), mock), Query{})
	got := out.Versions[0].Mock
	if got.Status != MockOK || got.Fills == nil || *got.Fills != 4 || got.Truncated || got.States["not_filled"] != 1 {
		t.Fatalf("v1 mock = %+v", got)
	}
	if got.States["open"] != 3 {
		t.Fatalf("v1 open states = %d, want 3", got.States["open"])
	}
	if len(got.Currencies) != 1 || got.Currencies[0].Closed != 2 || str(got.Currencies[0].PnL) != "3" || got.Currencies[0].UnknownPnL != 1 {
		t.Errorf("v1 currencies = %+v", got.Currencies)
	}
	// Nothing runs v2: a message, never a zero.
	none := out.Versions[1].Mock
	if none.Status != MockNoRunner || none.Message != "no runner yet" || none.Fills != nil {
		t.Errorf("v2 mock = %+v", none)
	}
}

type envelopeMock struct{ result autotrader.Result }

func (m envelopeMock) MockRoundTrips(context.Context, *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	return m.result, nil
}

func TestMockIncompleteEnvelopeIsUnavailableNotNoRunner(t *testing.T) {
	for _, tc := range []struct {
		name   string
		result autotrader.Result
	}{
		{"orders source failure", autotrader.Result{
			"data": []any{}, "truncated": false, "next_cursor": nil, "total": nil,
			"unknowns": []any{map[string]any{"field": "source.mock_strategy_orders", "reason": "upstream_error"}},
		}},
		{"candidate source failure with rows", autotrader.Result{
			"data": []any{trip("criterion.learn-a.v1", "closed", "USD", "3")}, "truncated": false, "next_cursor": nil, "total": nil,
			"unknowns": []any{map[string]any{"field": "source.zone_ladder_mock_candidates", "reason": "upstream_error"}},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := read(t, reader(twoVersions(), envelopeMock{result: tc.result}), Query{})
			got := out.Versions[0].Mock
			if got.Status != MockUnavailable || got.Fills != nil {
				t.Fatalf("mock with incomplete envelope = %+v, want unavailable", got)
			}
		})
	}
}

type incompleteFirstMock struct{ calls int }

func (m *incompleteFirstMock) MockRoundTrips(_ context.Context, p *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	m.calls++
	if *p.StrategyId == "criterion.learn-a.v1" {
		return autotrader.Result{
			"data":      []any{trip("criterion.learn-a.v1", "closed", "USD", "3")},
			"truncated": false, "next_cursor": nil, "total": nil,
			"unknowns": []any{map[string]any{"field": "source.mock_strategy_orders", "reason": "unavailable"}},
		}, nil
	}
	return autotrader.Result{
		"data":      []any{trip(*p.StrategyId, "closed", "USD", "3")},
		"truncated": false, "next_cursor": nil, "total": json.Number("1"),
	}, nil
}

func TestIncompleteFirstVersionDoesNotSupersedeLaterVersion(t *testing.T) {
	mock := &incompleteFirstMock{}
	out := read(t, reader(twoVersions(), mock), Query{})
	v1 := out.Versions[0].Mock
	if v1.Status != MockUnavailable || v1.Fills != nil {
		t.Fatalf("v1 incomplete = %+v, want unavailable", v1)
	}
	v2 := out.Versions[1].Mock
	if v2.Status != MockOK || v2.Fills == nil || *v2.Fills != 1 || len(v2.Currencies) != 1 || str(v2.Currencies[0].PnL) != "3" {
		t.Fatalf("v2 healthy = %+v, want ok fills 1 pnl 3", v2)
	}
	if mock.calls != 2 {
		t.Fatalf("calls = %d, want 2", mock.calls)
	}
}

type slowIncompleteMock struct {
	calls int
	delay time.Duration
}

func (m *slowIncompleteMock) MockRoundTrips(ctx context.Context, _ *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	m.calls++
	timer := time.NewTimer(m.delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
	}
	return autotrader.Result{
		"data": []any{}, "truncated": false, "next_cursor": nil, "total": nil,
		"unknowns": []any{map[string]any{"field": "source.mock_strategy_orders", "reason": "unavailable"}},
	}, nil
}

type slowKlines struct {
	base  madeKlines
	delay time.Duration
}

func (k slowKlines) ClosedUntil(ctx context.Context, market, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-time.After(k.delay):
	}
	return k.base.ClosedUntil(ctx, market, tf, cutoff, count)
}

func TestPracticeLatencyDoesNotConsumeMockBudget(t *testing.T) {
	old := mockReadBudget
	mockReadBudget = 40 * time.Millisecond
	t.Cleanup(func() { mockReadBudget = old })
	store := &memStore{
		versions: []predictions.CriterionVersion{version(1, "swing low", 2)},
		practice: []predictions.TopDownPracticeRow{practiceRow(1, winAt)},
	}
	mock := &memMock{rows: map[string][]map[string]any{
		"criterion.learn-a.v1": {trip("criterion.learn-a.v1", "closed", "USD", "3.00")},
	}}
	r := Reader{Store: store, Klines: slowKlines{base: klines, delay: 80 * time.Millisecond}, Mock: mock, Now: func() time.Time { return now }}
	out, err := r.Read(context.Background(), Query{Owner: owner, Key: "learn-a"})
	if err != nil {
		t.Fatal(err)
	}
	got := out.Versions[0].Mock
	if got.Status != MockOK || got.Fills == nil || *got.Fills != 1 {
		t.Fatalf("mock after practice latency = %+v, want ok fills 1", got)
	}
}

func TestMockReadBudgetBoundsAcrossVersions(t *testing.T) {
	old := mockReadBudget
	mockReadBudget = 100 * time.Millisecond
	t.Cleanup(func() { mockReadBudget = old })
	store := &memStore{}
	for n := 1; n <= 6; n++ {
		store.versions = append(store.versions, version(n, "swing low", 2))
	}
	mock := &slowIncompleteMock{delay: 30 * time.Millisecond}
	start := time.Now()
	out := read(t, reader(store, mock), Query{})
	elapsed := time.Since(start)
	for _, v := range out.Versions {
		if v.Mock.Status != MockUnavailable || v.Mock.Fills != nil {
			t.Fatalf("v%d mock = %+v, want unavailable", v.Version, v.Mock)
		}
	}
	if mock.calls >= len(store.versions) {
		t.Fatalf("calls = %d across %d versions, want the shared budget to stop calls", mock.calls, len(store.versions))
	}
	if elapsed > 2*time.Second {
		t.Fatalf("mock reads took %v, want bounded by the shared budget", elapsed)
	}
}

func TestMockReadFailureIsNotZeroOrNoRunner(t *testing.T) {
	mock := &memMock{err: errors.New("down")}
	out := read(t, reader(twoVersions(), mock), Query{})
	for _, v := range out.Versions {
		if v.Mock.Status != MockUnavailable || v.Mock.Fills != nil || v.Mock.Message == NoRunnerMessage {
			t.Errorf("v%d mock = %+v", v.Version, v.Mock)
		}
	}
	if mock.calls != 1 {
		t.Errorf("read %d times after a failure", mock.calls)
	}
	if got := read(t, reader(twoVersions(), nil), Query{}).Versions[0].Mock; got.Status != MockUnavailable || got.Fills != nil {
		t.Errorf("no upstream = %+v", got)
	}
}
