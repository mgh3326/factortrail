package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memJournalStore is an in-memory JournalStore with the store's own checks.
// entries holds current versions only, newest entry id first.
type memJournalStore struct {
	entries           []predictions.TradeJournalEntry
	assessments       []predictions.TradeJournalAssessment
	owners            []string
	failure           error
	assessmentFailure error
	afterEntryRead    func()
}

func (m *memJournalStore) ReadTradeJournalList(_ context.Context, owner string, _ bool, selectEntries func([]predictions.TradeJournalEntry, []predictions.TradeJournalNonEntry) []int64) (map[int64]predictions.TradeJournalAssessment, error) {
	if m.failure != nil {
		return nil, m.failure
	}
	m.owners = append(m.owners, owner)
	var out []predictions.TradeJournalEntry
	for _, e := range m.entries {
		if !e.Deleted && e.OwnerEmail == owner {
			out = append(out, e)
		}
	}
	assessments := slices.Clone(m.assessments)
	if m.afterEntryRead != nil {
		m.afterEntryRead()
	}
	ids := selectEntries(out, nil)
	latest := map[int64]predictions.TradeJournalAssessment{}
	if len(ids) == 0 {
		return latest, nil
	}
	if m.assessmentFailure != nil {
		return nil, m.assessmentFailure
	}
	for _, a := range assessments {
		if a.OwnerEmail == owner && slices.Contains(ids, a.EntryID) {
			latest[a.EntryID] = a
		}
	}
	return latest, nil
}

func (m *memJournalStore) InsertTradeJournalAssessment(_ context.Context, a predictions.TradeJournalAssessment) (predictions.TradeJournalAssessment, error) {
	if err := a.Validate(); err != nil {
		return predictions.TradeJournalAssessment{}, err
	}
	for _, e := range m.entries {
		if e.EntryID == a.EntryID && e.OwnerEmail == a.OwnerEmail && !e.Deleted && a.EntryVersion <= e.Version {
			a.ID, a.CreatedAt = int64(len(m.assessments)+1), tdNow
			m.assessments = append(m.assessments, a)
			return a, nil
		}
	}
	return predictions.TradeJournalAssessment{}, predictions.ErrTradeJournalNotFound
}

func journalMCPEntry(id int64) predictions.TradeJournalEntry {
	opened := time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC).AddDate(0, 0, int(id))
	closed := opened.Add(2 * time.Hour)
	return predictions.TradeJournalEntry{
		EntryID: id, Version: 2, OwnerEmail: "op@example.com", Source: "manual", Market: "kr", Symbol: "SYNTH",
		Side: "long", OpenedAt: opened, ClosedAt: &closed, EntryPrice: "100", ExitPrice: "120", InitialStop: "90",
		Quantity: "10", Fee: "5", Currency: "KRW", ReviewState: "written", SavedAt: closed,
	}
}

func journalServer(t *testing.T, store JournalStore) *retroServer {
	t.Helper()
	return predServer(t, Options{Journal: store, OperatorEmails: []string{"Op@Example.com"}})
}

func assessmentArgs() map[string]any {
	return map[string]any{
		"entry_id": 1, "entry_version": 2, "author": " claude ", "plan_before_entry": "met", "stop_respected": "not_met",
		"rr_at_least_1_5": "unknown", "with_htf_trend": "met", "grounds_count_ok": "met",
		"findings": " synthetic finding ", "next_action": " synthetic action ",
	}
}

var journalToolNames = []string{"journal_assessment_save", "journal_list"}

func TestJournalToolsNeedAStoreAndExactlyOneOperator(t *testing.T) {
	for _, tc := range []struct {
		name   string
		o      Options
		listed bool
	}{
		{"no store", Options{OperatorEmails: []string{"op@example.com"}}, false},
		{"no operator", Options{Journal: &memJournalStore{}}, false},
		{"one", Options{Journal: &memJournalStore{}, OperatorEmails: []string{"op@example.com", "OP@example.com"}}, true},
		{"two", Options{Journal: &memJournalStore{}, OperatorEmails: []string{"op@example.com", "other@example.com"}}, false},
	} {
		names := toolNamesOf(t, predServer(t, tc.o))
		for _, n := range journalToolNames {
			if slices.Contains(names, n) != tc.listed {
				t.Errorf("%s: %s listed = %v, want %v", tc.name, n, !tc.listed, tc.listed)
			}
		}
	}
}

func TestJournalToolSchemas(t *testing.T) {
	s := journalServer(t, &memJournalStore{})
	result, _ := s.rpc(t, "tools/list", map[string]any{})
	var list struct {
		Tools []struct {
			Name        string `json:"name"`
			Annotations struct {
				ReadOnlyHint bool `json:"readOnlyHint"`
			} `json:"annotations"`
			InputSchema struct {
				Required             []string                   `json:"required"`
				Properties           map[string]json.RawMessage `json:"properties"`
				AdditionalProperties json.RawMessage            `json:"additionalProperties"`
			} `json:"inputSchema"`
		} `json:"tools"`
	}
	if err := json.Unmarshal(result, &list); err != nil {
		t.Fatal(err)
	}
	want := map[string]struct {
		readOnly        bool
		required, props []string
	}{
		"journal_list": {true, nil, []string{"closed_from", "closed_to", "cursor", "limit", "market", "review_state", "symbol"}},
		"journal_assessment_save": {false,
			[]string{"entry_id", "entry_version", "author", "plan_before_entry", "stop_respected", "rr_at_least_1_5",
				"with_htf_trend", "grounds_count_ok", "findings", "next_action"},
			[]string{"author", "entry_id", "entry_version", "findings", "grounds_count_ok", "next_action",
				"plan_before_entry", "rr_at_least_1_5", "stop_respected", "with_htf_trend"}},
	}
	seen := 0
	for _, tl := range list.Tools {
		w, ok := want[tl.Name]
		if !ok {
			continue
		}
		seen++
		var props []string
		for name := range tl.InputSchema.Properties {
			props = append(props, name)
		}
		slices.Sort(props)
		if tl.Annotations.ReadOnlyHint != w.readOnly || !slices.Equal(tl.InputSchema.Required, w.required) || !slices.Equal(props, w.props) {
			t.Errorf("%s: readOnly %v required %v props %v", tl.Name, tl.Annotations.ReadOnlyHint, tl.InputSchema.Required, props)
		}
		if string(tl.InputSchema.AdditionalProperties) != `false` && !strings.Contains(string(tl.InputSchema.AdditionalProperties), "not") {
			t.Errorf("%s accepts unknown arguments: %s", tl.Name, tl.InputSchema.AdditionalProperties)
		}
	}
	if seen != len(want) {
		t.Fatalf("listed %d journal tools", seen)
	}
}

func TestJournalListRowsFiltersAndCursor(t *testing.T) {
	open := journalMCPEntry(4)
	open.ClosedAt, open.ExitPrice, open.ReviewState = nil, "", "draft"
	gone := journalMCPEntry(3)
	gone.Deleted = true
	other := journalMCPEntry(5)
	other.OwnerEmail = "other@example.com"
	btc := journalMCPEntry(2)
	btc.Market, btc.Symbol, btc.Side, btc.InitialStop, btc.ExitPrice = "binance", "BTCUSDT", "short", "103", "99"
	mem := &memJournalStore{entries: []predictions.TradeJournalEntry{other, open, gone, btc, journalMCPEntry(1)}}
	s := journalServer(t, mem)
	list := func(args map[string]any) journalListOut {
		t.Helper()
		return decodeContent[journalListOut](t, s.call(t, "journal_list", args))
	}
	ids := func(o journalListOut) (out []int64) {
		for _, e := range o.Entries {
			out = append(out, e.EntryID)
		}
		return out
	}

	all := list(map[string]any{})
	if !slices.Equal(ids(all), []int64{4, 2, 1}) || all.Count != 3 || all.NextCursor != "" {
		t.Fatalf("all = %v count %d cursor %q", ids(all), all.Count, all.NextCursor)
	}
	if mem.owners[0] != "op@example.com" {
		t.Errorf("owner = %q", mem.owners[0])
	}
	won, short := all.Entries[2], all.Entries[1]
	if won.Version != 2 || won.EntryPrice != "100" || won.PnL != "" || won.Assessment != nil || won.ClosedAt == nil ||
		*won.Derived.R != "2" || *won.Derived.Result != "win" || *won.Derived.PnL != "195" || *won.Derived.ReturnPct != "19.5" {
		t.Errorf("closed row = %+v derived %+v", won, won.Derived)
	}
	// 1/3 R does not terminate and is rounded to six decimals, as on the board.
	if *short.Derived.R != "0.333333" || *short.Derived.PnL != "5" || *short.Derived.ReturnPct != "0.5" {
		t.Errorf("short derived = %s %s %s", *short.Derived.R, *short.Derived.PnL, *short.Derived.ReturnPct)
	}
	if o := all.Entries[0]; o.ClosedAt != nil || o.Derived.R != nil || o.Derived.Result != nil || o.Derived.PnL != nil || o.Derived.ReturnPct != nil {
		t.Errorf("open row = %+v", o.Derived)
	}
	raw := s.call(t, "journal_list", map[string]any{"symbol": "BTCUSDT"}).StructuredContent
	for _, key := range []string{`"targets":[]`, `"tp_levels":[]`, `"setup_tags":[]`, `"assessment":null`, `"reviewed_at":null`} {
		if !strings.Contains(compact(t, raw), key) {
			t.Errorf("row lacks %s: %s", key, raw)
		}
	}

	closed1 := journalMCPEntry(1).ClosedAt.Format(time.RFC3339)
	closed2 := btc.ClosedAt.Format(time.RFC3339)
	for _, tc := range []struct {
		name string
		args map[string]any
		want []int64
	}{
		{"symbol", map[string]any{"symbol": "BTCUSDT"}, []int64{2}},
		{"market", map[string]any{"market": "kr"}, []int64{4, 1}},
		{"review_state", map[string]any{"review_state": "draft"}, []int64{4}},
		{"closed_from inclusive", map[string]any{"closed_from": closed2}, []int64{2}},
		{"closed_to exclusive", map[string]any{"closed_to": closed2}, []int64{1}},
		{"closed range", map[string]any{"closed_from": closed1, "closed_to": closed2}, []int64{1}},
	} {
		if got := ids(list(tc.args)); !slices.Equal(got, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, got, tc.want)
		}
	}

	first := list(map[string]any{"limit": 2})
	if !slices.Equal(ids(first), []int64{4, 2}) || first.NextCursor != "2" {
		t.Fatalf("page 1 = %v %q", ids(first), first.NextCursor)
	}
	second := list(map[string]any{"limit": 2, "cursor": first.NextCursor})
	if !slices.Equal(ids(second), []int64{1}) || second.NextCursor != "" {
		t.Fatalf("page 2 = %v %q", ids(second), second.NextCursor)
	}
	// An exactly full last page offers no cursor.
	if full := list(map[string]any{"limit": 3}); full.NextCursor != "" {
		t.Errorf("cursor after the last row = %q", full.NextCursor)
	}

	for _, bad := range []map[string]any{
		{"limit": 0}, {"limit": 201}, {"cursor": "x"}, {"cursor": "0"}, {"market": "nasdaq"}, {"review_state": "done"},
		{"closed_from": "yesterday"}, {"owner_email": "other@example.com"},
	} {
		if tr := s.call(t, "journal_list", bad); !tr.IsError {
			t.Errorf("%v accepted", bad)
		}
	}
	mem.failure = errors.New("secret dsn")
	if tr := s.call(t, "journal_list", map[string]any{}); !tr.IsError || !strings.Contains(tr.text(), codeStoreUnavailable) || strings.Contains(tr.text(), "secret") {
		t.Errorf("store failure = %s", tr.text())
	}
}

func TestJournalAssessmentSaveAndLatestInList(t *testing.T) {
	entry := journalMCPEntry(1)
	mem := &memJournalStore{entries: []predictions.TradeJournalEntry{entry}}
	s := journalServer(t, mem)

	first := decodeContent[journalAssessmentOut](t, s.call(t, "journal_assessment_save", assessmentArgs()))
	got := mem.assessments[0]
	if got.OwnerEmail != "op@example.com" || got.Author != "claude" || got.Findings != "synthetic finding" ||
		got.NextAction != "synthetic action" || got.EntryVersion != 2 || got.PlanBeforeEntry != "met" ||
		got.StopRespected != "not_met" || got.RRAtLeast15 != "unknown" || got.WithHTFTrend != "met" || got.GroundsCountOK != "met" {
		t.Fatalf("stored = %+v", got)
	}
	if first.ID != 1 || !first.CreatedAt.Equal(tdNow) || first.StopRespected != "not_met" || first.RRAtLeast15 != "unknown" {
		t.Errorf("returned = %+v", first)
	}

	// A later assessment, written against an older version, is the latest one.
	later := assessmentArgs()
	later["entry_version"], later["next_action"] = 1, "second action"
	decodeContent[journalAssessmentOut](t, s.call(t, "journal_assessment_save", later))
	row := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{})).Entries[0]
	if row.Assessment == nil || row.Assessment.ID != 2 || row.Assessment.NextAction != "second action" || row.Assessment.EntryVersion != 1 || row.Version != 2 {
		t.Fatalf("latest = %+v", row.Assessment)
	}
	if len(mem.assessments) != 2 || mem.entries[0].Version != entry.Version || mem.entries[0].Lesson != entry.Lesson {
		t.Errorf("an assessment changed something else: %d rows, %+v", len(mem.assessments), mem.entries[0])
	}
}

func TestJournalAssessmentSaveRefusals(t *testing.T) {
	gone := journalMCPEntry(3)
	gone.Deleted = true
	other := journalMCPEntry(5)
	other.OwnerEmail = "other@example.com"
	mem := &memJournalStore{entries: []predictions.TradeJournalEntry{other, gone, journalMCPEntry(1)}}
	s := journalServer(t, mem)
	required := []string{"entry_id", "entry_version", "author", "plan_before_entry", "stop_respected", "rr_at_least_1_5",
		"with_htf_trend", "grounds_count_ok", "findings", "next_action"}
	for _, key := range required {
		a := assessmentArgs()
		delete(a, key)
		if tr := s.call(t, "journal_assessment_save", a); !tr.IsError {
			t.Errorf("missing %s accepted", key)
		}
	}
	for name, change := range map[string]struct {
		key   string
		value any
	}{
		"unknown grade":    {"plan_before_entry", "yes"},
		"empty grade":      {"grounds_count_ok", ""},
		"long author":      {"author", strings.Repeat("a", predictions.TradeJournalAuthorMax+1)},
		"blank author":     {"author", "  "},
		"long findings":    {"findings", strings.Repeat("가", predictions.TradeJournalFindingsMax+1)},
		"blank findings":   {"findings", " "},
		"long next action": {"next_action", strings.Repeat("가", predictions.TradeJournalNextActionMax+1)},
		"zero entry":       {"entry_id", 0},
		"zero version":     {"entry_version", 0},
		"owner argument":   {"owner_email", "other@example.com"},
	} {
		a := assessmentArgs()
		a[change.key] = change.value
		if tr := s.call(t, "journal_assessment_save", a); !tr.IsError {
			t.Errorf("%s accepted", name)
		}
	}
	for name, id := range map[string]int{"missing entry": 99, "tombstone": 3, "another owner": 5} {
		a := assessmentArgs()
		a["entry_id"] = id
		if tr := s.call(t, "journal_assessment_save", a); !tr.IsError || !strings.Contains(tr.text(), codeNotFound) {
			t.Errorf("%s: %s", name, tr.text())
		}
	}
	if len(mem.assessments) != 0 {
		t.Fatalf("refused calls stored %d rows", len(mem.assessments))
	}
}

func TestJournalListSnapshotAndAssessmentFailure(t *testing.T) {
	entry := journalMCPEntry(1)
	assessment := predictions.TradeJournalAssessment{ID: 1, EntryID: 1, EntryVersion: entry.Version, OwnerEmail: entry.OwnerEmail}
	mem := &memJournalStore{entries: []predictions.TradeJournalEntry{entry}, assessments: []predictions.TradeJournalAssessment{assessment}}
	mem.afterEntryRead = func() {
		mem.entries[0].Version++
		next := assessment
		next.ID, next.EntryVersion = 2, mem.entries[0].Version
		mem.assessments = append(mem.assessments, next)
		mem.afterEntryRead = nil
	}
	s := journalServer(t, mem)
	for _, want := range []int{2, 3} {
		rows := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{})).Entries
		if len(rows) != 1 || rows[0].Version != want || rows[0].Assessment == nil || rows[0].Assessment.EntryVersion != want {
			t.Fatalf("snapshot for version %d = %+v", want, rows)
		}
	}
	mem.assessmentFailure = errors.New("assessment read failed")
	if tr := s.call(t, "journal_list", map[string]any{}); !tr.IsError || !strings.Contains(tr.text(), codeStoreUnavailable) || strings.Contains(tr.text(), "assessment read failed") {
		t.Errorf("assessment failure = %s", tr.text())
	}
	out := decodeContent[journalListOut](t, s.call(t, "journal_list", map[string]any{"symbol": "ABSENT"}))
	if out.Count != 0 {
		t.Fatalf("filtered list = %+v", out)
	}
}
