package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/factortrail/internal/providers/binancepublic"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// memTopDown is an in-memory TopDownStore with the store's own review checks.
type memTopDown struct {
	rows    []predictions.TopDownRecord
	reviews []predictions.TopDownReview
	filters []predictions.TopDownFilter
	failure error
}

func (m *memTopDown) InsertAssistantTopDownPractice(_ context.Context, row predictions.TopDownPracticeRow, ref string) (predictions.TopDownRecord, error) {
	if m.failure != nil {
		return predictions.TopDownRecord{}, m.failure
	}
	row.ID, row.SavedAt = int64(len(m.rows)+1), nowFunc()
	rec := predictions.TopDownRecord{TopDownPracticeRow: row, Source: predictions.TopDownSourceAssistant, SessionRef: ref}
	m.rows = append(m.rows, rec)
	return rec, nil
}

func (m *memTopDown) ListTopDownRecords(_ context.Context, f predictions.TopDownFilter) ([]predictions.TopDownRecord, error) {
	m.filters = append(m.filters, f)
	var out []predictions.TopDownRecord
	for i := len(m.rows) - 1; i >= 0 && len(out) < f.Limit; i-- {
		out = append(out, m.rows[i])
	}
	return out, m.failure
}

func (m *memTopDown) InsertTopDownReview(_ context.Context, owner string, r predictions.TopDownReview) (predictions.TopDownReview, error) {
	if err := r.Validate(); err != nil {
		return predictions.TopDownReview{}, err
	}
	for _, row := range m.rows {
		if row.ID == r.PracticeID && row.OwnerEmail == owner {
			if err := r.CheckNewGround(row.Evidence); err != nil {
				return predictions.TopDownReview{}, err
			}
			r.ID, r.SavedAt = int64(100+len(m.reviews)), nowFunc()
			m.reviews = append(m.reviews, r)
			return r, nil
		}
	}
	return predictions.TopDownReview{}, predictions.ErrNoPractice
}

func (m *memTopDown) LatestTopDownReviews(_ context.Context, ids []int64) (map[int64]predictions.TopDownReview, error) {
	out := map[int64]predictions.TopDownReview{}
	for _, r := range m.reviews {
		if slices.Contains(ids, r.PracticeID) {
			out[r.PracticeID] = r
		}
	}
	return out, nil
}

// madeKlines serves 1h and 4h bars for any time before until. A bar is flat
// around 101 unless set says otherwise, and missing drops one.
type madeKlines struct {
	until   time.Time
	set     map[time.Time][4]string // 1h open time: open, high, low, close
	missing map[time.Time]bool
	err     error
}

func (k madeKlines) ClosedUntil(_ context.Context, _, tf string, cutoff time.Time, count int) ([]binancepublic.Kline, error) {
	if k.err != nil {
		return nil, k.err
	}
	step := map[string]time.Duration{"1h": time.Hour, "4h": 4 * time.Hour}[tf]
	if cutoff.After(k.until) {
		cutoff = k.until
	}
	var out []binancepublic.Kline
	for at := cutoff.Truncate(step).Add(-step); len(out) < count; at = at.Add(-step) {
		if tf == "1h" && k.missing[at] {
			continue
		}
		v := [4]string{"101", "102", "100.5", "101"}
		if tf == "1h" {
			if s, ok := k.set[at]; ok {
				v = s
			}
		}
		out = append(out, binancepublic.Kline{Open: at, Close: at.Add(step), O: v[0], H: v[1], L: v[2], C: v[3], BaseVolume: "1"})
	}
	slices.Reverse(out)
	return out, nil
}

var tdNow = time.Date(2026, 12, 17, 9, 0, 0, 0, time.UTC)

func fixTopDownClock(t *testing.T) {
	t.Helper()
	nowFunc = func() time.Time { return tdNow }
	t.Cleanup(func() { nowFunc = time.Now })
}

func topDownArgs(trigger time.Time) map[string]any {
	day := trigger.Truncate(24 * time.Hour)
	return map[string]any{
		"market": "binance", "symbol": "BTCUSDT", "htf": "1d", "htf_trend": "up", "zone_tf": "4h", "trigger_tf": "1h",
		"zone_start_at": day.Add(-8 * time.Hour).Format(time.RFC3339), "zone_end_at": day.Add(-4 * time.Hour).Format(time.RFC3339),
		"zone_top": "100", "zone_bottom": "99", "trigger_at": trigger.Add(90 * time.Minute).Format(time.RFC3339),
		"direction": "bull", "entry": "100", "stop": "98", "target": "104", "target2": "108", "deadline": 4,
		"evidence": []string{"htf_zone", "order_block", "fvg"}, "note": " replay ", "session_ref": "tv:2026-12-17.a",
	}
}

func topDownServer(t *testing.T, store TopDownStore, klines KlineReader) *retroServer {
	t.Helper()
	return predServer(t, Options{TopDown: store, Klines: klines, OperatorEmails: []string{"Op@Example.com"}})
}

func decodeContent[T any](t *testing.T, tr toolResult) (out T) {
	t.Helper()
	if tr.IsError {
		t.Fatalf("tool error: %+v", tr.Content)
	}
	if err := json.Unmarshal(tr.StructuredContent, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

var topDownToolNames = []string{"chart_practice_review", "chart_practice_topdown_list", "chart_practice_topdown_record"}

func TestTopDownToolsNeedExactlyOneOperator(t *testing.T) {
	for _, tc := range []struct {
		name   string
		emails []string
		listed bool
	}{
		{"none", nil, false},
		{"blank", []string{" "}, false},
		{"one", []string{"op@example.com"}, true},
		{"one written twice", []string{"op@example.com", "OP@example.com"}, true},
		{"two", []string{"op@example.com", "other@example.com"}, false},
	} {
		names := toolNamesOf(t, predServer(t, Options{TopDown: &memTopDown{}, OperatorEmails: tc.emails}))
		for _, n := range topDownToolNames {
			if slices.Contains(names, n) != tc.listed {
				t.Errorf("%s: %s listed = %v, want %v", tc.name, n, !tc.listed, tc.listed)
			}
		}
	}
	// Without a store nothing is listed, whoever is configured.
	if names := toolNamesOf(t, predServer(t, Options{OperatorEmails: []string{"op@example.com"}})); len(names) != 0 && slices.Contains(names, topDownToolNames[2]) {
		t.Errorf("listed without a store: %v", names)
	}
}

func TestTopDownRecordStoresTheBoardShapedRow(t *testing.T) {
	fixTopDownClock(t)
	mem := &memTopDown{}
	s := topDownServer(t, mem, madeKlines{until: tdNow})
	trigger := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	out := decodeContent[topDownRecordOut](t, s.call(t, "chart_practice_topdown_record", topDownArgs(trigger)))
	if len(mem.rows) != 1 {
		t.Fatalf("stored %d rows", len(mem.rows))
	}
	row := mem.rows[0]
	// The cutoff was 30 minutes into the next bar: the trigger is the last closed one.
	if !row.TriggerAt.Equal(trigger) || !out.TriggerClosedAt.Equal(trigger.Add(time.Hour)) || !out.Row.TriggerAt.Equal(trigger) {
		t.Errorf("trigger = %v closed %v", row.TriggerAt, out.TriggerClosedAt)
	}
	if row.OwnerEmail != "op@example.com" || out.Row.Source != "assistant" || out.Row.SessionRef != "tv:2026-12-17.a" || row.Note != "replay" {
		t.Errorf("row = %+v", out.Row)
	}
	if row.ZoneTop != "100" || row.ZoneBottom != "99" || !row.ZoneStartAt.Equal(trigger.Truncate(24*time.Hour).Add(-8*time.Hour)) {
		t.Errorf("zone = %s %s %v", row.ZoneTop, row.ZoneBottom, row.ZoneStartAt)
	}
	if out.SealedWindow || out.SealedWindowNote != "" {
		t.Errorf("sealed outside the window: %+v", out)
	}
}

// A bar missing at the cutoff must not move the trigger back to an older bar.
func TestTopDownRecordRefusesAGapAtTheCutoff(t *testing.T) {
	fixTopDownClock(t)
	trigger := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	mem := &memTopDown{}
	gapped := topDownServer(t, mem, madeKlines{until: tdNow, missing: map[time.Time]bool{trigger: true}})
	tr := gapped.call(t, "chart_practice_topdown_record", topDownArgs(trigger))
	if !tr.IsError || !strings.Contains(fmt.Sprintf("%s", tr.Content), codeIncompleteHistory) || len(mem.rows) != 0 {
		t.Fatalf("result = %+v, stored %d rows", tr, len(mem.rows))
	}
	// A cutoff on the bar's close takes that bar.
	args := topDownArgs(trigger)
	args["trigger_at"] = trigger.Add(time.Hour).Format(time.RFC3339)
	out := decodeContent[topDownRecordOut](t, topDownServer(t, mem, madeKlines{until: tdNow}).call(t, "chart_practice_topdown_record", args))
	if !out.Row.TriggerAt.Equal(trigger) {
		t.Errorf("trigger = %v", out.Row.TriggerAt)
	}
}

func TestTopDownRecordAppliesTheSaveRules(t *testing.T) {
	fixTopDownClock(t)
	mem := &memTopDown{}
	s := topDownServer(t, mem, madeKlines{until: tdNow})
	trigger := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	day := trigger.Truncate(24 * time.Hour)
	for name, change := range map[string]map[string]any{
		"market without three timeframes": {"market": "upbit"},
		"wrong order":                     {"zone_tf": "1h", "trigger_tf": "4h"},
		"future cutoff":                   {"trigger_at": tdNow.Add(time.Hour).Format(time.RFC3339)},
		"zone bar after the trigger":      {"zone_end_at": day.Add(12 * time.Hour).Format(time.RFC3339)},
		"zone off the bar grid":           {"zone_start_at": day.Add(-7 * time.Hour).Format(time.RFC3339)},
		"flat zone":                       {"zone_bottom": "100"},
		"target on the wrong side":        {"target": "99"},
		"second target inside the first":  {"target2": "102"},
		"no evidence":                     {"evidence": []string{}},
		"repeated evidence":               {"evidence": []string{"fvg", "fvg"}},
		"other without text":              {"evidence": []string{"other"}},
		"text without other":              {"evidence_other": "x"},
		"long note":                       {"note": strings.Repeat("가", 501)},
		"deadline":                        {"deadline": 181},
		"session_ref syntax":              {"session_ref": "has space"},
		"session_ref length":              {"session_ref": strings.Repeat("a", 65)},
	} {
		args := topDownArgs(trigger)
		for k, v := range change {
			args[k] = v
		}
		if tr := s.call(t, "chart_practice_topdown_record", args); !tr.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(mem.rows) != 0 {
		t.Fatalf("a refused plan was stored: %+v", mem.rows)
	}
	broken := topDownServer(t, mem, madeKlines{until: tdNow, set: map[time.Time][4]string{trigger: {"x", "102", "100", "101"}}})
	if tr := broken.call(t, "chart_practice_topdown_record", topDownArgs(trigger)); !tr.IsError || len(mem.rows) != 0 {
		t.Errorf("a trigger bar without prices was accepted: %+v", tr)
	}
	failing := topDownServer(t, mem, madeKlines{err: errors.New("secret upstream text")})
	tr := failing.call(t, "chart_practice_topdown_record", topDownArgs(trigger))
	if !tr.IsError || !strings.HasPrefix(tr.Content[0].Text, codeUpstream) || strings.Contains(tr.Content[0].Text, "secret") {
		t.Errorf("upstream failure = %+v", tr)
	}
}

func TestTopDownRecordFlagsTheSealedWindow(t *testing.T) {
	fixTopDownClock(t)
	mem := &memTopDown{}
	s := topDownServer(t, mem, madeKlines{until: tdNow})
	out := decodeContent[topDownRecordOut](t, s.call(t, "chart_practice_topdown_record",
		topDownArgs(time.Date(2026, 8, 1, 12, 0, 0, 0, time.UTC))))
	if !out.SealedWindow || out.SealedWindowNote != sealedNote || len(mem.rows) != 1 {
		t.Errorf("inside the window: %+v, stored %d", out, len(mem.rows))
	}
	from, to := time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC), time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		market string
		at     time.Time
		want   bool
	}{
		{"binance", from.Add(-time.Nanosecond), false},
		{"binance", from, true},
		{"binance", to.Add(-time.Nanosecond), true},
		{"binance", to, false},
		{"upbit", from, false},
	} {
		if got := sealed(tc.market, tc.at); got != tc.want {
			t.Errorf("sealed(%s, %v) = %v", tc.market, tc.at, got)
		}
	}
}

func TestTopDownListScoresAndAggregates(t *testing.T) {
	fixTopDownClock(t)
	win := time.Date(2026, 5, 10, 12, 0, 0, 0, time.UTC)
	loss := time.Date(2026, 5, 12, 12, 0, 0, 0, time.UTC)
	flat := time.Date(2026, 5, 14, 12, 0, 0, 0, time.UTC)
	gap := time.Date(2026, 5, 16, 12, 0, 0, 0, time.UTC)
	recent := tdNow.Add(-2 * time.Hour)
	klines := madeKlines{
		until: tdNow,
		set: map[time.Time][4]string{
			win.Add(time.Hour):     {"101", "102", "99.5", "101"},    // fills at 100
			win.Add(2 * time.Hour): {"101", "104.5", "100.5", "104"}, // half at 104
			win.Add(3 * time.Hour): {"104", "108.5", "103", "108"},   // half at 108
			loss.Add(time.Hour):    {"101", "102", "97.5", "98"},     // fills and stops
			// Across the gap the row would read as stopped.
			gap.Add(time.Hour):     {"101", "102", "99.5", "101"},
			gap.Add(3 * time.Hour): {"101", "102", "97.5", "98"},
		},
		missing: map[time.Time]bool{gap.Add(2 * time.Hour): true},
	}
	row := func(id int64, at time.Time, source string, evidence ...string) predictions.TopDownRecord {
		return predictions.TopDownRecord{Source: source, TopDownPracticeRow: predictions.TopDownPracticeRow{
			ID: id, Market: "binance", Symbol: "BTCUSDT", HTF: "1d", ZoneTF: "4h", TriggerTF: "1h", TriggerAt: at,
			Direction: "bull", Entry: "100", Stop: "98", Target: "104", Target2: "108", Deadline: 4,
			Evidence: evidence, OwnerEmail: "op@example.com",
		}}
	}
	mem := &memTopDown{rows: []predictions.TopDownRecord{
		row(1, win, "assistant", "htf_zone", "fvg", "sweep", "level"),
		row(2, loss, "board", "fvg"),
		row(3, flat, "assistant", "fvg", "level"),
		row(4, gap, "assistant", "fvg", "level"),
		row(5, recent, "board", "fvg"),
	}}
	mem.reviews = []predictions.TopDownReview{
		{ID: 1, PracticeID: 2, StopReason: "volatility", Lesson: "old"},
		{ID: 2, PracticeID: 2, StopReason: "entered_early", Lesson: "new"},
	}
	s := topDownServer(t, mem, klines)
	out := decodeContent[topDownListOut](t, s.call(t, "chart_practice_topdown_list", map[string]any{
		"market": "binance", "symbol": "BTCUSDT", "session_ref": "s1",
		"saved_from": "2026-05-01T09:00:00+09:00", "saved_to": "2026-06-01T00:00:00Z",
	}))
	f := mem.filters[0]
	if f.Owner != "op@example.com" || f.Market != "binance" || f.Symbol != "BTCUSDT" || f.SessionRef != "s1" ||
		f.From == nil || !f.From.Equal(time.Date(2026, 5, 1, 0, 0, 0, 0, time.UTC)) || f.To == nil || f.Limit != defaultTopDownList+1 {
		t.Errorf("filter = %+v", f)
	}
	if out.Count != 5 || out.Truncated {
		t.Fatalf("count = %d truncated = %v", out.Count, out.Truncated)
	}
	byID := map[int64]topDownListRow{}
	for _, r := range out.Rows {
		byID[r.ID] = r
	}
	for id, want := range map[int64]struct {
		event, r, reason string
		count            int
	}{
		1: {"tp1_then_tp2", "2.88", "", 4},             // 3R less 0.125R
		2: {"stopped", "-1.13", "", 1},                 // -1R less 0.125R
		3: {"not_entered", "0.00", "", 2},              // no fill, no cost
		4: {"unknown", "", "missing or incomplete", 2}, // a bar is missing
		5: {"pending", "", "", 1},                      // its window is still open
	} {
		got := byID[id]
		if got.Outcome.Event != want.event || got.Outcome.RAfterCost != want.r || got.EvidenceCount != want.count ||
			(want.reason == "") != (got.Outcome.Reason == "") || !strings.Contains(got.Outcome.Reason, want.reason) {
			t.Errorf("row %d = %+v count %d", id, got.Outcome, got.EvidenceCount)
		}
	}
	if byID[1].Review != nil || byID[2].Review == nil || byID[2].Review.Lesson != "new" {
		t.Errorf("reviews = %+v %+v", byID[1].Review, byID[2].Review)
	}
	text := func(v *string) string {
		if v == nil {
			return "null"
		}
		return *v
	}
	var got []string
	for _, a := range append(append([]*topDownAggregate(nil), out.ByEvidenceCount...), out.BySource...) {
		got = append(got, strings.Join([]string{a.Group, string(rune('0' + a.Rows)), string(rune('0' + a.Decided)), text(a.WinRate), text(a.AverageR)}, " "))
	}
	want := []string{
		"1 2 1 0.0000 -1.13", "2 2 0 null null", "3+ 1 1 1.0000 2.88",
		"board 2 1 0.0000 -1.13", "assistant 3 1 1.0000 2.88",
	}
	if !slices.Equal(got, want) {
		t.Errorf("aggregates = %q, want %q", got, want)
	}

	limited := decodeContent[topDownListOut](t, s.call(t, "chart_practice_topdown_list", map[string]any{"limit": 2}))
	if limited.Count != 2 || !limited.Truncated || limited.ByEvidenceCount[0].Rows != 1 {
		t.Errorf("limited = %d %v %+v", limited.Count, limited.Truncated, limited.ByEvidenceCount[0])
	}
}

func TestTopDownListKeepsRowsWhenBarsCannotBeRead(t *testing.T) {
	fixTopDownClock(t)
	mem := &memTopDown{rows: []predictions.TopDownRecord{{Source: "board", TopDownPracticeRow: predictions.TopDownPracticeRow{
		ID: 1, Market: "binance", Symbol: "BTCUSDT", TriggerTF: "1h", TriggerAt: tdNow.Add(-24 * time.Hour), Deadline: 4,
		Evidence: []string{"fvg"},
	}}}}
	for name, klines := range map[string]KlineReader{"failing": madeKlines{err: errors.New("down")}, "absent": nil} {
		out := decodeContent[topDownListOut](t, topDownServer(t, mem, klines).call(t, "chart_practice_topdown_list", map[string]any{}))
		if out.Count != 1 || out.Rows[0].Outcome.Event != "unknown" || out.Rows[0].Outcome.Reason == "" {
			t.Errorf("%s: %+v", name, out.Rows)
		}
	}
}

func TestTopDownReviewIsAppendedAndChecked(t *testing.T) {
	fixTopDownClock(t)
	mem := &memTopDown{rows: []predictions.TopDownRecord{{TopDownPracticeRow: predictions.TopDownPracticeRow{
		ID: 7, Evidence: []string{"fvg", "level"}, OwnerEmail: "op@example.com",
	}}}}
	s := topDownServer(t, mem, nil)
	args := func() map[string]any {
		return map[string]any{"practice_id": 7, "stop_reason": "entered_early", "lesson": "wait for the close"}
	}
	for name, change := range map[string]map[string]any{
		"unknown practice": {"practice_id": 8},
		"unlisted reason":  {"stop_reason": "bad_luck"},
		"long lesson":      {"lesson": strings.Repeat("가", 1001)},
		"empty lesson":     {"lesson": "  "},
		"unlisted ground":  {"reentry_evidence": []string{"hope"}},
		"no new ground":    {"reentry_evidence": []string{"fvg"}},
		"unknown argument": {"id": 1},
	} {
		a := args()
		for k, v := range change {
			a[k] = v
		}
		if tr := s.call(t, "chart_practice_review", a); !tr.IsError {
			t.Errorf("%s: accepted", name)
		}
	}
	if len(mem.reviews) != 0 {
		t.Fatalf("refused reviews were stored: %+v", mem.reviews)
	}
	first := decodeContent[topDownReviewOut](t, s.call(t, "chart_practice_review", args()))
	a := args()
	a["reentry_evidence"], a["lesson"] = []string{"fvg", "sweep"}, strings.Repeat("가", 1000)
	second := decodeContent[topDownReviewOut](t, s.call(t, "chart_practice_review", a))
	if len(mem.reviews) != 2 || first.ID == second.ID || first.ReentryEvidence == nil || len(second.ReentryEvidence) != 2 {
		t.Errorf("reviews = %+v %+v", first, second)
	}
}

func TestTopDownToolDescriptions(t *testing.T) {
	result, _ := topDownServer(t, &memTopDown{}, nil).rpc(t, "tools/list", map[string]any{})
	text := strings.ToLower(string(result))
	for _, word := range []string{"course", "lecture", "video", "youtube"} {
		if strings.Contains(text, word) {
			t.Errorf("a tool description says %q", word)
		}
	}
	for _, want := range []string{"0.25% round-trip cost", "replay cutoff", "append-only"} {
		if !strings.Contains(text, want) {
			t.Errorf("descriptions lack %q", want)
		}
	}
}
