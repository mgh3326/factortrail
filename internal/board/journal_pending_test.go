package board

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

const pendingOwner = "owner@example.com"

type memSkip struct {
	owner   string
	ref     predictions.TradeJournalRef
	skipped bool
	at      time.Time
}

// pendingMemory is memJournal with skips and the store's one-entry-per-item rule.
type pendingMemory struct {
	*memJournal
	rows              []memSkip
	listErr, writeErr error
}

func (m *pendingMemory) ListTradeJournalSkips(_ context.Context, owner string) ([]predictions.TradeJournalSkip, error) {
	if m.listErr != nil {
		return nil, m.listErr
	}
	seen := map[predictions.TradeJournalRef]bool{}
	var out []predictions.TradeJournalSkip
	for i := len(m.rows) - 1; i >= 0; i-- {
		row := m.rows[i]
		if row.owner != owner || seen[row.ref] {
			continue
		}
		seen[row.ref] = true
		if row.skipped {
			out = append(out, predictions.TradeJournalSkip{TradeJournalRef: row.ref, SavedAt: row.at})
		}
	}
	return out, nil
}

func (m *pendingMemory) SaveTradeJournalSkips(_ context.Context, owner string, items []predictions.TradeJournalRef, skipped bool) error {
	if m.writeErr != nil {
		return m.writeErr
	}
	for _, item := range items {
		if err := item.Validate(); err != nil {
			return err
		}
		m.rows = append(m.rows, memSkip{owner: owner, ref: item, skipped: skipped, at: nowFunc()})
	}
	return nil
}

func (m *pendingMemory) SaveTradeJournalEntry(ctx context.Context, entry predictions.TradeJournalEntry) (predictions.TradeJournalEntry, error) {
	if m.writeErr != nil {
		return predictions.TradeJournalEntry{}, m.writeErr
	}
	if entry.EntryID == 0 && entry.Source != "manual" {
		for _, e := range m.entries {
			if !e.Deleted && e.Source == entry.Source && e.SourceRef == entry.SourceRef {
				return predictions.TradeJournalEntry{}, predictions.ErrTradeJournalDuplicate
			}
		}
	}
	return m.memJournal.SaveTradeJournalEntry(ctx, entry)
}

func (m *pendingMemory) bySource(source, ref string) (predictions.TradeJournalEntry, bool) {
	for _, e := range m.entries {
		if e.Source == source && e.SourceRef == ref {
			return e, true
		}
	}
	return predictions.TradeJournalEntry{}, false
}

type pendingPractices struct {
	topDownMemory
	err error
}

func (m *pendingPractices) ListOwnedTopDownPractice(_ context.Context, owner string) ([]predictions.TopDownPracticeRow, error) {
	var rows []predictions.TopDownPracticeRow
	for i := len(m.plans) - 1; i >= 0; i-- {
		if m.plans[i].OwnerEmail == owner {
			rows = append(rows, m.plans[i])
		}
	}
	return rows, m.err
}

// fakeLive serves retro_trades pages keyed by the request cursor.
type fakeLive struct {
	pages map[string]autotrader.Result
	err   error
	calls []autotrader.RetroTradesParams
}

func (f *fakeLive) RetroTrades(_ context.Context, p *autotrader.RetroTradesParams) (autotrader.Result, error) {
	f.calls = append(f.calls, *p)
	if f.err != nil {
		return nil, f.err
	}
	cursor := ""
	if p.Cursor != nil {
		cursor = *p.Cursor
	}
	return f.pages[cursor], nil
}

func liveRow(ref, symbol string) map[string]any {
	return map[string]any{
		"trade_ref": ref, "symbol": symbol, "market": "kr", "side": "buy",
		"entry_at": "2026-01-02T01:00:00Z", "exit_at": "2026-01-03T02:30:00Z",
		"quantity": "4", "entry_price": "100", "exit_price": "112", "currency": "KRW",
		"realized_amount": "46", "realized_currency": "KRW",
	}
}

func livePage(rows ...map[string]any) autotrader.Result {
	data := []any{}
	for _, row := range rows {
		data = append(data, row)
	}
	return autotrader.Result{"data": data, "total": json.Number("1"), "truncated": false, "next_cursor": nil, "unknowns": []any{}}
}

// pendingPlan is a long plan on the fixture bars of pendingBars.
func pendingPlan(id int64, entry, stop, target, target2 string, deadline int) predictions.TopDownPracticeRow {
	return predictions.TopDownPracticeRow{ID: id, Market: "binance", Symbol: "BTCUSDT", HTF: "1d", ZoneTF: "4h", TriggerTF: "1h",
		TriggerAt: topDownTriggerBar().At, Direction: "bull", Entry: entry, Stop: stop, Target: target, Target2: target2,
		Deadline: deadline, Evidence: []string{"fvg"}, OwnerEmail: pendingOwner}
}

// pendingBars: the bar after the trigger fills an entry of 100, the next one
// reaches 9999.
func pendingBars() *binancepublic.Reader {
	at := topDownTriggerBar().At
	var candles [][]any
	for i := -3; i < 5; i++ {
		start := at.Add(time.Duration(i) * time.Hour)
		o, h, l, c := "101", "102", "100", "101"
		switch {
		case i == 1:
			h, l = "103", "98"
		case i > 1:
			h = "9999"
		}
		candles = append(candles, []any{start.UnixMilli(), o, h, l, c, "12", start.Add(time.Hour).UnixMilli() - 1})
	}
	return binancepublic.NewWithTransport(roundTrip(func(*http.Request) (*http.Response, error) {
		raw, err := json.Marshal(candles)
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(string(raw)))}, err
	}))
}

type pendingRig struct {
	h        http.Handler
	journal  *pendingMemory
	practice *pendingPractices
	live     *fakeLive
}

func newPendingRig(t *testing.T, live *fakeLive, plans ...predictions.TopDownPracticeRow) pendingRig {
	t.Helper()
	nowFunc = func() time.Time { return topDownTriggerBar().At.Add(8 * time.Hour) }
	t.Cleanup(func() { nowFunc = time.Now })
	rig := pendingRig{journal: &pendingMemory{memJournal: newMemJournal()}, practice: &pendingPractices{}, live: live}
	rig.practice.plans = plans
	opts := []Option{WithBinance(&fakeBinance{klines: pendingBars()}), WithChartPractice(rig.practice), WithTradeJournal(rig.journal)}
	if live != nil {
		opts = append(opts, WithLiveTrades(live))
	}
	h, err := New(&fixture{}, opts...)
	if err != nil {
		t.Fatal(err)
	}
	rig.h = withOperator(h, pendingOwner)
	return rig
}

func (rig pendingRig) page(t *testing.T, query string, status int) string {
	t.Helper()
	return request(t, rig.h, http.MethodGet, "/journal/pending"+query, false, status)
}

func (rig pendingRig) act(t *testing.T, action string, status int, keys ...string) *httptest.ResponseRecorder {
	t.Helper()
	rec := journalPost(t, rig.h, "/journal/pending/act", url.Values{"action": {action}, "days": {"30"}, "item": keys}, "http://example.com")
	if rec.Code != status {
		t.Fatalf("%s %v = %d, want %d: %s", action, keys, rec.Code, status, rec.Body.String())
	}
	return rec
}

// pendingKeys are the items that still have their own action form.
func pendingKeys(body string) []string {
	var keys []string
	// Bulk forms carry a class; a row's own form does not.
	for _, f := range regexp.MustCompile(`(?s)<form method="post" action="/journal/pending/act">.*?</form>`).FindAllString(body, -1) {
		if m := regexp.MustCompile(`name="item" value="([^"]+)"`).FindStringSubmatch(f); m != nil && strings.Contains(f, `value="skip"`) {
			keys = append(keys, m[1])
		}
	}
	slices.Sort(keys)
	return keys
}

func wantKeys(t *testing.T, body string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := pendingKeys(body); !reflect.DeepEqual(got, want) && (len(got) > 0 || len(want) > 0) {
		t.Fatalf("pending = %v, want %v\n%s", got, want, body)
	}
}

func TestPendingSelectsUnjournaledDecidedItems(t *testing.T) {
	live := &fakeLive{pages: map[string]autotrader.Result{"": livePage(liveRow("trade-a", "AAA"), liveRow("trade-b", "BBB"),
		liveRow("trade-c", "CCC"), liveRow("trade-d", "DDD"))}}
	open := pendingPlan(3, "90", "85", "105", "", 100)
	other := pendingPlan(4, "100", "95", "105", "110", 5)
	other.OwnerEmail = "other@example.com"
	rig := newPendingRig(t, live,
		pendingPlan(1, "100", "95", "105", "110", 5), // decided: both targets
		pendingPlan(2, "90", "85", "105", "", 3),     // decided: not entered
		open, other)
	journaled := handlerJournalEntry(1, "BBB")
	journaled.Source, journaled.SourceRef = "live", "trade-b"
	deleted := handlerJournalEntry(2, "CCC")
	deleted.Source, deleted.SourceRef, deleted.Deleted = "live", "trade-c", true
	manual := handlerJournalEntry(3, "DDD")
	manual.SourceRef = "trade-d" // another source's key is not this item's
	rig.journal.entries = map[int64]predictions.TradeJournalEntry{1: journaled, 2: deleted, 3: manual}
	rig.journal.rows = []memSkip{{owner: pendingOwner, ref: predictions.TradeJournalRef{Source: "live", Ref: "trade-a"}, skipped: true}}

	body := rig.page(t, "", http.StatusOK)
	wantKeys(t, body, "live:trade-c", "live:trade-d", "practice:1", "practice:2")
	requireText(t, body, "건너뛴 항목", "AAA",
		// live columns: side, times, entry, exit, quantity, P&L, source
		"<td>롱</td><td>2026-01-02 10:00 KST</td><td>2026-01-03 11:30 KST</td><td>100</td><td>112</td><td>4</td><td>46 KRW</td><td>실거래</td>",
		// practice: both halves give R 1.5 = average exit 107.5
		"<td>100</td><td>107.5</td><td>—</td><td>1.50R</td><td>연습</td>",
		"<td>—</td><td>—</td><td>—</td><td>미진입</td><td>연습</td>", "진입하지 않아 숫자만 기록할 수 없습니다.")
	rejectText(t, body, "대기 중인 항목이 없습니다.", "결과를 알 수 없습니다")
}

func TestPendingWindowExtendsByThirtyDaysToAYear(t *testing.T) {
	live := &fakeLive{pages: map[string]autotrader.Result{"": livePage()}}
	rig := newPendingRig(t, live)
	day := func(s string) openapi_types.Date {
		d, err := time.Parse(time.DateOnly, s)
		if err != nil {
			t.Fatal(err)
		}
		return openapi_types.Date{Time: d}
	}
	body := rig.page(t, "", http.StatusOK)
	requireText(t, body, "더 불러오기", `name="days" value="60"`, "대기 중인 항목이 없습니다.")
	// now is 2026-01-05 20:00 UTC, so the KST day is 2026-01-06.
	if got := live.calls[0]; got.From != day("2025-12-08") || got.To != day("2026-01-06") || *got.Limit != 500 {
		t.Fatalf("30-day query = %s..%s limit %d", got.From, got.To, *got.Limit)
	}
	requireText(t, rig.page(t, "?days=360", http.StatusOK), `name="days" value="365"`)
	rejectText(t, rig.page(t, "?days=365", http.StatusOK), "더 불러오기")
	if got := live.calls[2]; got.From != day("2025-01-07") {
		t.Fatalf("365-day query from %s", got.From)
	}
	for _, bad := range []string{"?days=29", "?days=366", "?days=x"} {
		rig.page(t, bad, http.StatusNotFound)
	}
}

func TestPendingSkipUndoAndBulkSkip(t *testing.T) {
	live := &fakeLive{pages: map[string]autotrader.Result{"": livePage(liveRow("trade-a", "AAA"), liveRow("trade-b", "BBB"))}}
	rig := newPendingRig(t, live, pendingPlan(1, "100", "95", "105", "110", 5))
	rec := rig.act(t, "skip", http.StatusSeeOther, "live:trade-a")
	if got := rec.Header().Get("Location"); got != "/journal/pending?days=30" {
		t.Fatalf("redirect = %q", got)
	}
	body := rig.page(t, "", http.StatusOK)
	wantKeys(t, body, "live:trade-b", "practice:1")
	requireText(t, body, `value="undo">되돌리기`, `name="item" value="live:trade-a"`, "AAA")
	if len(rig.journal.entries) != 0 {
		t.Fatal("a skip made a journal entry")
	}

	rig.act(t, "undo", http.StatusSeeOther, "live:trade-a")
	body = rig.page(t, "", http.StatusOK)
	wantKeys(t, body, "live:trade-a", "live:trade-b", "practice:1")
	rejectText(t, body, "건너뛴 항목</h2>")
	if len(rig.journal.rows) != 2 {
		t.Fatalf("skip rows = %d, want an append for skip and for undo", len(rig.journal.rows))
	}

	// 전체 건너뛰기 sends exactly the listed keys.
	all := regexp.MustCompile(`(?s)<form method="post" action="/journal/pending/act" class="chart-pos-form">.*?</form>`).FindString(body)
	var keys []string
	for _, m := range regexp.MustCompile(`name="item" value="([^"]+)"`).FindAllStringSubmatch(all, -1) {
		keys = append(keys, m[1])
	}
	requireText(t, all, "전체 건너뛰기")
	if len(keys) != 3 {
		t.Fatalf("bulk skip keys = %v", keys)
	}
	rig.act(t, "skip", http.StatusSeeOther, keys...)
	wantKeys(t, rig.page(t, "", http.StatusOK))

	for _, bad := range []url.Values{
		{"action": {"skip"}, "item": {"manual:1"}},
		{"action": {"delete"}, "item": {"live:trade-a"}},
		{"action": {"skip"}, "days": {"9999"}},
	} {
		if rec := journalPost(t, rig.h, "/journal/pending/act", bad, "http://example.com"); rec.Code != http.StatusBadRequest {
			t.Fatalf("%v = %d, want 400", bad, rec.Code)
		}
	}
	before := len(rig.journal.rows)
	if rec := journalPost(t, rig.h, "/journal/pending/act", url.Values{"action": {"skip"}, "item": {"live:trade-a"}}, "http://evil.example"); rec.Code != http.StatusNotFound || len(rig.journal.rows) != before {
		t.Fatalf("cross-origin skip = %d", rec.Code)
	}
	rig.journal.writeErr = errors.New("down")
	requireText(t, rig.act(t, "skip", http.StatusServiceUnavailable, "live:trade-a").Body.String(), "건너뛰기 기록을 저장하지 못했습니다.")
}

func TestPendingKeepsRecordedTaxWhenTheFeeIsZeroOrAbsent(t *testing.T) {
	cases := []struct {
		ref      string
		fee, tax any
		included bool
		want     string
	}{
		{"zero-fee", "0", "3", false, "3"},
		{"no-fee", nil, "3", false, "3"},
		{"zero-tax", "2", "0", false, "2"},
		{"included", "0", "3", true, "0"},
		{"negative-tax", "2", "-3", false, "2"},
	}
	var rows []map[string]any
	var keys []string
	for _, c := range cases {
		row := liveRow(c.ref, "AAA")
		row["costs"] = map[string]any{"recorded": map[string]any{"fee": c.fee, "tax": c.tax, "currency": "KRW", "fee_includes_tax": c.included}}
		rows = append(rows, row)
		keys = append(keys, "live:"+c.ref)
	}
	rig := newPendingRig(t, &fakeLive{pages: map[string]autotrader.Result{"": livePage(rows...)}})
	rig.act(t, "record", http.StatusSeeOther, keys...)
	for _, c := range cases {
		if got, ok := rig.journal.bySource("live", c.ref); !ok || got.Fee != c.want {
			t.Errorf("%s: fee = %q, want %q", c.ref, got.Fee, c.want)
		}
	}
}

func TestPendingRecordsNumbersOnly(t *testing.T) {
	stopped := liveRow("trade-stop", "STP")
	stopped["initial_stop"] = "95"
	wrongStop := liveRow("trade-wrong", "WRG")
	wrongStop["initial_stop"] = "105"
	usd := liveRow("trade-usd", "USX")
	usd["market"], usd["currency"], usd["realized_currency"] = "us", "USD", "KRW"
	usd["costs"] = map[string]any{"recorded": map[string]any{"fee": "1.5", "tax": "0.25", "currency": "USD", "fee_includes_tax": false}}
	noQty := liveRow("trade-noqty", "NOQ")
	noQty["quantity"] = nil
	live := &fakeLive{pages: map[string]autotrader.Result{"": livePage(liveRow("trade-a", "AAA"), stopped, wrongStop, usd, noQty)}}
	rig := newPendingRig(t, live,
		pendingPlan(1, "100", "95", "105", "110", 5),
		pendingPlan(2, "90", "85", "105", "", 3))

	body := rig.page(t, "", http.StatusOK)
	requireText(t, body, "알 수 없음", "필요한 값이 없어 숫자만 기록할 수 없습니다.")
	rec := rig.act(t, "record", http.StatusSeeOther, "live:trade-a")
	if rec.Header().Get("Location") != "/journal/pending?days=30" {
		t.Fatalf("redirect = %q", rec.Header().Get("Location"))
	}
	got, ok := rig.journal.bySource("live", "trade-a")
	closed := time.Date(2026, 1, 3, 2, 30, 0, 0, time.UTC)
	if !ok || got.ReviewState != "draft" || got.InitialStop != "" || got.Market != "kr" || got.Symbol != "AAA" || got.Side != "long" ||
		got.EntryPrice != "100" || got.ExitPrice != "112" || got.Quantity != "4" || got.PnL != "46" || got.Fee != "0" || got.Currency != "KRW" ||
		!got.OpenedAt.Equal(time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC)) || got.ClosedAt == nil || !got.ClosedAt.Equal(closed) ||
		got.EntryReason != "" || got.OwnerEmail != pendingOwner {
		t.Fatalf("live entry = %+v", got)
	}
	// R is unknown, not zero.
	if d := predictions.DeriveTradeJournal(got); d.R != nil || d.Result != "" {
		t.Fatalf("derived R = %v %q", d.R, d.Result)
	}
	detail := request(t, rig.h, http.MethodGet, "/journal/"+itoa(got.EntryID), false, http.StatusOK)
	requireText(t, detail, "100 · 112 · 알 수 없음", "<dt>R</dt><dd>—</dd>")
	rejectText(t, detail, "복기 완료</button>")

	// 전체 기록하기 sends only recordable keys.
	body = rig.page(t, "", http.StatusOK)
	bulk := regexp.MustCompile(`(?s)<input type="hidden" name="days" value="30">(<input type="hidden" name="item" value="[^"]+">)+\s*<button type="submit" name="action" value="record">전체 기록하기`).FindString(body)
	var keys []string
	for _, m := range regexp.MustCompile(`name="item" value="([^"]+)"`).FindAllStringSubmatch(bulk, -1) {
		keys = append(keys, m[1])
	}
	slices.Sort(keys)
	if want := []string{"live:trade-stop", "live:trade-usd", "live:trade-wrong", "practice:1"}; !reflect.DeepEqual(keys, want) {
		t.Fatalf("bulk record keys = %v, want %v", keys, want)
	}
	rig.act(t, "record", http.StatusSeeOther, keys...)
	if got, _ := rig.journal.bySource("live", "trade-stop"); got.InitialStop != "95" {
		t.Fatalf("upstream stop = %q", got.InitialStop)
	}
	if got, _ := rig.journal.bySource("live", "trade-wrong"); got.InitialStop != "" {
		t.Fatalf("stop on the gain side = %q", got.InitialStop)
	}
	if got, _ := rig.journal.bySource("live", "trade-usd"); got.PnL != "" || got.Fee != "1.75" || got.Currency != "USD" || got.Market != "us" {
		t.Fatalf("US entry = %+v", got)
	}
	practice, ok := rig.journal.bySource("practice", "1")
	if !ok || practice.EntryPrice != "100" || practice.InitialStop != "95" || practice.ExitPrice != "107.5" || practice.Quantity != "" ||
		practice.PnL != "" || practice.Currency != "USDT" || !reflect.DeepEqual(practice.Targets, []string{"105", "110"}) ||
		!practice.OpenedAt.Equal(topDownTriggerBar().At.Add(time.Hour)) || practice.ClosedAt == nil ||
		!practice.ClosedAt.Equal(topDownTriggerBar().At.Add(2*time.Hour)) {
		t.Fatalf("practice entry = %+v", practice)
	}
	if d := predictions.DeriveTradeJournal(practice); d.R == nil || d.R.Cmp(big.NewRat(3, 2)) != 0 || d.PnL != nil {
		t.Fatalf("practice derived = %+v", d)
	}
	body = rig.page(t, "", http.StatusOK)
	wantKeys(t, body, "live:trade-noqty", "practice:2")

	// A blocked or already recorded item is refused, not stored twice.
	entries := len(rig.journal.entries)
	for _, key := range []string{"live:trade-a", "live:trade-noqty", "practice:2", "live:trade-gone"} {
		requireText(t, rig.act(t, "record", http.StatusConflict, key).Body.String(), "0건을 기록했고 1건은 기록하지 못했습니다.")
	}
	if len(rig.journal.entries) != entries {
		t.Fatalf("entries = %d, want %d", len(rig.journal.entries), entries)
	}
}

func TestPendingPracticeShortExitMatchesR(t *testing.T) {
	row := pendingPlan(9, "100", "105", "90", "", 5)
	row.Direction = "bear"
	item := practicePendingItem(pendingOwner, row, topDownOutcome{EntryFilled: true, EntryPrice: "100",
		EntryAt: topDownTriggerBar().At, Event: practiceEvent{Key: "deadline_exit", At: topDownTriggerBar().At},
		R: "2.00", exactR: big.NewRat(2, 1)})
	if item.Entry.Side != "short" || item.Entry.ExitPrice != "90" || item.Blocked != "" {
		t.Fatalf("short item = %+v", item)
	}
}

func TestPendingWritePrefillsAndSavesWithSource(t *testing.T) {
	live := &fakeLive{pages: map[string]autotrader.Result{"": livePage(liveRow("trade-a", "AAA"))}}
	rig := newPendingRig(t, live, pendingPlan(1, "100", "95", "105", "110", 5))
	body := rig.page(t, "", http.StatusOK)
	link := regexp.MustCompile(`href="(/journal/new\?[^"]*live%3Atrade-a[^"]*)"`).FindStringSubmatch(body)
	if link == nil {
		t.Fatal("no write link")
	}
	form := request(t, rig.h, http.MethodGet, html.UnescapeString(link[1]), false, http.StatusOK)
	requireText(t, form, `name="pending" value="live:trade-a"`, `name="symbol" maxlength="64" value="AAA"`,
		`name="opened_at" value="2026-01-02T10:00"`, `name="closed_at" value="2026-01-03T11:30"`,
		`name="entry_price" inputmode="decimal" value="100"`, `name="exit_price" inputmode="decimal" value="112"`,
		`name="quantity" inputmode="decimal" value="4" required`, `name="pnl" inputmode="decimal" value="46"`,
		`name="initial_stop" inputmode="decimal" value="" required`, "원본 기록에 최초 손절가가 없습니다.")

	post := url.Values{"pending": {"live:trade-a"}, "market": {"kr"}, "symbol": {"AAA"}, "side": {"long"}, "currency": {"KRW"},
		"opened_at": {"2026-01-02T10:00"}, "closed_at": {"2026-01-03T11:30"}, "entry_price": {"100"}, "exit_price": {"112"},
		"quantity": {"4"}, "fee": {"0"}, "pnl": {"46"}, "review_state": {"draft"}, "lesson": {"kept"}}
	rec := journalPost(t, rig.h, "/journal/new", post, "http://example.com")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("save without stop = %d", rec.Code)
	}
	requireText(t, rec.Body.String(), "최초 손절가를 입력하세요.", `name="pending" value="live:trade-a"`, "kept")
	if len(rig.journal.entries) != 0 {
		t.Fatal("saved without a stop")
	}
	post.Set("initial_stop", "90")
	if rec = journalPost(t, rig.h, "/journal/new", post, "http://example.com"); rec.Code != http.StatusSeeOther {
		t.Fatalf("save = %d: %s", rec.Code, rec.Body.String())
	}
	got, ok := rig.journal.bySource("live", "trade-a")
	if !ok || got.InitialStop != "90" || got.Lesson != "kept" {
		t.Fatalf("saved = %+v", got)
	}
	wantKeys(t, rig.page(t, "", http.StatusOK), "practice:1")
	// A second save of the same item, and a prefill of it, are refused.
	rec = journalPost(t, rig.h, "/journal/new", post, "http://example.com")
	if rec.Code != http.StatusConflict {
		t.Fatalf("second save = %d", rec.Code)
	}
	requireText(t, rec.Body.String(), "이미 일지가 있는 항목입니다.")
	request(t, rig.h, http.MethodGet, "/journal/new?pending=live%3Atrade-a&days=30", false, http.StatusNotFound)

	// Editing a numbers-only live entry needs the stop too.
	draft := got
	draft.InitialStop = ""
	rig.journal.entries[got.EntryID] = draft
	post.Del("pending")
	post.Del("initial_stop")
	post.Set("base_version", "1")
	rec = journalPost(t, rig.h, "/journal/"+itoa(got.EntryID), post, "http://example.com")
	if rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("edit without stop = %d", rec.Code)
	}
	requireText(t, rec.Body.String(), "최초 손절가를 입력하세요.")

	// Practice has no quantity; the form keeps it optional.
	form = request(t, rig.h, http.MethodGet, "/journal/new?pending=practice%3A1&days=30", false, http.StatusOK)
	requireText(t, form, `name="pending" value="practice:1"`, `name="exit_price" inputmode="decimal" value="107.5"`,
		`name="initial_stop" inputmode="decimal" value="95" required`, `name="quantity" inputmode="decimal" value="">`)
	practice := url.Values{"pending": {"practice:1"}, "market": {"binance"}, "symbol": {"BTCUSDT"}, "side": {"long"}, "currency": {"USDT"},
		"opened_at": {"2026-01-05T22:00"}, "entry_price": {"100"}, "initial_stop": {"95"}, "fee": {"0"}, "review_state": {"written"}}
	if rec = journalPost(t, rig.h, "/journal/new", practice, "http://example.com"); rec.Code != http.StatusSeeOther {
		t.Fatalf("practice save = %d: %s", rec.Code, rec.Body.String())
	}
	if got, ok := rig.journal.bySource("practice", "1"); !ok || got.Quantity != "" {
		t.Fatalf("practice saved = %+v", got)
	}
	practice.Set("pending", "manual:1")
	if rec = journalPost(t, rig.h, "/journal/new", practice, "http://example.com"); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad pending key = %d", rec.Code)
	}
}

func TestPendingUnknownReadsNeverSayNothingPending(t *testing.T) {
	const empty = "대기 중인 항목이 없습니다."
	section := func(body, title string) string {
		t.Helper()
		m := regexp.MustCompile(`(?s)<h2>` + title + `</h2>.*?</section>`).FindString(body)
		if m == "" {
			t.Fatalf("no %s section: %s", title, body)
		}
		return m
	}
	partialNoTotal := livePage()
	partialNoTotal["total"] = nil
	truncated := livePage()
	truncated["truncated"] = true
	unread := livePage()
	unread["unknowns"] = []any{map[string]any{"field": "data", "reason": "upstream_unavailable"}}
	for name, tc := range map[string]struct {
		live *fakeLive
		want string
	}{
		"failed call":    {&fakeLive{err: errors.New("boom")}, "실거래 조회에 실패해"},
		"no data field":  {&fakeLive{pages: map[string]autotrader.Result{"": {}}}, "실거래 조회에 실패해"},
		"not configured": {nil, "실거래 조회가 설정되어 있지 않아"},
		"count unknown":  {&fakeLive{pages: map[string]autotrader.Result{"": partialNoTotal}}, "완전하지 않습니다"},
		"truncated":      {&fakeLive{pages: map[string]autotrader.Result{"": truncated}}, "완전하지 않습니다"},
		"data unknown":   {&fakeLive{pages: map[string]autotrader.Result{"": unread}}, "완전하지 않습니다"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newPendingRig(t, tc.live)
			live := section(rig.page(t, "", http.StatusOK), "실거래")
			requireText(t, live, tc.want, `role="alert"`)
			rejectText(t, live, empty)
		})
	}

	// Practice: an unreadable outcome and a failed store read.
	kr := pendingPlan(1, "100", "95", "105", "", 5)
	kr.Market = "kr" // no chart is configured for kr
	gap := pendingPlan(2, "100", "95", "105", "", 5)
	gap.TriggerAt = gap.TriggerAt.Add(-200 * time.Hour)
	rig := newPendingRig(t, &fakeLive{pages: map[string]autotrader.Result{"": livePage()}}, kr, gap)
	practice := section(rig.page(t, "", http.StatusOK), "연습")
	requireText(t, practice, "연습 기록 2건은 봉 자료를 확인할 수 없어 결과를 알 수 없습니다.")
	rejectText(t, practice, empty)
	rig.practice.err = errors.New("down")
	practice = section(rig.page(t, "", http.StatusOK), "연습")
	requireText(t, practice, "연습 기록을 불러오지 못해")
	rejectText(t, practice, empty)

	// Without the journal or the skips nothing can be called pending.
	rig.journal.listErr = errors.New("down")
	body := rig.page(t, "", http.StatusServiceUnavailable)
	requireText(t, body, "작성 대기 항목을 확인할 수 없습니다.")
	rejectText(t, body, empty, "<h2>")
	rig.act(t, "record", http.StatusServiceUnavailable, "live:trade-a")

	// A record during an upstream failure stores nothing.
	rig = newPendingRig(t, &fakeLive{err: errors.New("boom")})
	requireText(t, rig.act(t, "record", http.StatusServiceUnavailable, "live:trade-a").Body.String(), "실거래 조회에 실패해")
	body = request(t, rig.h, http.MethodGet, "/journal/new?pending=live%3Atrade-a&days=30", false, http.StatusServiceUnavailable)
	requireText(t, body, "실거래 조회에 실패해")
	if len(rig.journal.entries) != 0 {
		t.Fatal("recorded without an upstream read")
	}
}

func TestPendingReadsEveryLivePage(t *testing.T) {
	first := livePage(liveRow("trade-a", "AAA"))
	first["next_cursor"], first["truncated"] = "c2", true
	live := &fakeLive{pages: map[string]autotrader.Result{"": first, "c2": livePage(liveRow("trade-b", "BBB"), liveRow("trade-a", "AAA"))}}
	rig := newPendingRig(t, live)
	body := rig.page(t, "", http.StatusOK)
	wantKeys(t, body, "live:trade-a", "live:trade-b")
	rejectText(t, body, "완전하지 않습니다")

	// A row without a storable id has no actions and stays out of bulk ones.
	noRef := liveRow("", "ZZZ")
	noRef["trade_ref"] = nil
	long := liveRow(strings.Repeat("a", predictions.TradeJournalSourceRefMax+1), "LNG")
	rig = newPendingRig(t, &fakeLive{pages: map[string]autotrader.Result{"": livePage(noRef, long)}})
	body = rig.page(t, "", http.StatusOK)
	requireText(t, body, "ZZZ", "LNG", "식별자가 없어 처리할 수 없습니다.")
	rejectText(t, body, `name="item"`, "전체 건너뛰기")
	wantKeys(t, body)
}

func TestPendingRouteAndLink(t *testing.T) {
	rig := newPendingRig(t, nil)
	requireText(t, request(t, rig.h, http.MethodGet, "/journal", false, http.StatusOK), `href="/journal/pending"`)
	// A journal store without skips has no queue.
	plain := journalHandlerFor(t, newMemJournal())
	rejectText(t, request(t, plain, http.MethodGet, "/journal", false, http.StatusOK), `href="/journal/pending"`)
	request(t, plain, http.MethodGet, "/journal/pending", false, http.StatusNotFound)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

func TestLivePendingNetRRequiresCompleteCostsOrNetPnL(t *testing.T) {
	for _, tc := range []struct {
		name, realized, costs string
		wantNet               bool
	}{
		{"missing costs", "null", "null", false},
		{"partial costs", "null", `{"recorded":{"currency":"KRW","fee":"0","fee_includes_tax":false}}`, false},
		{"complete zero", "null", `{"recorded":{"currency":"KRW","fee":"0","tax":"0","fee_includes_tax":false}}`, true},
		{"supplied net pnl", `"10"`, "null", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var row liveTradeRow
			payload := `{"entry_price":"100","exit_price":"110","quantity":"1","initial_stop":"90",
				"market":"kr","side":"buy","currency":"KRW","realized_currency":"KRW","realized_amount":` + tc.realized + `,"costs":` + tc.costs + `}`
			if err := json.Unmarshal([]byte(payload), &row); err != nil {
				t.Fatal(err)
			}
			entry := livePendingItem("owner@example.com", row).Entry
			d := predictions.DeriveTradeJournal(entry)
			if (d.NetR != nil) != tc.wantNet || d.PnL == nil {
				t.Fatalf("cost unknown = %t, net R = %v, PnL = %v", entry.CostUnknown, d.NetR, d.PnL)
			}
		})
	}
}
