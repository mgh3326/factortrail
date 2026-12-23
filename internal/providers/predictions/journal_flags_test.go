package predictions

import (
	"slices"
	"testing"
	"time"
)

func journalFlagFixture(side string) TradeJournalEntry {
	opened := time.Unix(100, 0)
	closed := opened.Add(time.Hour)
	stop, exit := "90", "120"
	if side == "short" {
		stop, exit = "110", "80"
	}
	return TradeJournalEntry{Side: side, OpenedAt: opened, ClosedAt: &closed,
		EntryPrice: "100", ExitPrice: exit, InitialStop: stop, Quantity: "10",
		Plan: &TradeJournalPlan{Side: side, RecordedAt: opened.Add(-time.Second), EntryPrice: "100", InitialStop: stop, Quantity: "10"}}
}

func TestEvaluateTradeJournalFlags(t *testing.T) {
	for _, tc := range []struct {
		name, side string
		change     func(*TradeJournalEntry)
		flag       TradeJournalFlagKey
		want       TradeJournalFlagState
	}{
		{"long profitable chase", "long", func(e *TradeJournalEntry) { e.EntryPrice = "100.101" }, JournalChase, JournalFlagRaised},
		{"short profitable chase", "short", func(e *TradeJournalEntry) { e.EntryPrice = "99.899" }, JournalChase, JournalFlagRaised},
		{"long chase tolerance", "long", func(e *TradeJournalEntry) { e.EntryPrice = "100.1" }, JournalChase, JournalFlagClear},
		{"short chase tolerance", "short", func(e *TradeJournalEntry) { e.EntryPrice = "99.9" }, JournalChase, JournalFlagClear},
		{"long late stop", "long", func(e *TradeJournalEntry) { e.ExitPrice = "89.899" }, JournalLateStop, JournalFlagRaised},
		{"short late stop", "short", func(e *TradeJournalEntry) { e.ExitPrice = "110.101" }, JournalLateStop, JournalFlagRaised},
		{"long stop tolerance", "long", func(e *TradeJournalEntry) { e.ExitPrice = "89.9" }, JournalLateStop, JournalFlagClear},
		{"short stop tolerance", "short", func(e *TradeJournalEntry) { e.ExitPrice = "110.1" }, JournalLateStop, JournalFlagClear},
		{"long oversize", "long", func(e *TradeJournalEntry) { e.Quantity = "10.501" }, JournalOversize, JournalFlagRaised},
		{"short oversize", "short", func(e *TradeJournalEntry) { e.InitialStop = "110.501" }, JournalOversize, JournalFlagRaised},
		{"loss exactly 105 percent", "long", func(e *TradeJournalEntry) { e.Quantity = "10.5" }, JournalOversize, JournalFlagClear},
		{"over risk cap without quantity", "short", func(e *TradeJournalEntry) { e.Plan.RiskPct, e.Plan.Quantity = "5.01", "" }, JournalOversize, JournalFlagRaised},
		{"risk cap without quantity", "long", func(e *TradeJournalEntry) { e.Plan.RiskPct, e.Plan.Quantity = "5", "" }, JournalOversize, JournalFlagUnknown},
		{"long unplanned add", "long", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity = "99", "12" }, JournalUnplannedAdd, JournalFlagRaised},
		{"short unplanned add", "short", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity = "101", "12" }, JournalUnplannedAdd, JournalFlagRaised},
		{"quantity exactly 105 percent", "short", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity = "101", "10.5" }, JournalUnplannedAdd, JournalFlagClear},
		{"averaging at tolerance", "long", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity = "99.9", "12" }, JournalUnplannedAdd, JournalFlagClear},
		{"independent risk cap", "long", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity, e.Plan.RiskPct = "99", "12", "6" }, JournalOversize, JournalFlagRaised},
		{"same quantity excess", "long", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity = "99", "12" }, JournalOversize, JournalFlagClear},
		{"independent stop distance", "long", func(e *TradeJournalEntry) { e.EntryPrice, e.Quantity, e.InitialStop = "99", "12", "80" }, JournalOversize, JournalFlagRaised},
		{"missing actual entry", "long", func(e *TradeJournalEntry) { e.EntryPrice = "" }, JournalChase, JournalFlagUnknown},
		{"open trade", "long", func(e *TradeJournalEntry) { e.ClosedAt = nil }, JournalLateStop, JournalFlagUnknown},
		{"missing exit", "long", func(e *TradeJournalEntry) { e.ExitPrice = "" }, JournalLateStop, JournalFlagUnknown},
		{"missing actual stop", "long", func(e *TradeJournalEntry) { e.InitialStop = "" }, JournalOversize, JournalFlagUnknown},
		{"missing quantity", "long", func(e *TradeJournalEntry) { e.Quantity = "" }, JournalUnplannedAdd, JournalFlagUnknown},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := journalFlagFixture(tc.side)
			tc.change(&e)
			flags := EvaluateTradeJournalFlags(e)
			i := slices.IndexFunc(flags, func(f TradeJournalFlag) bool { return f.Key == tc.flag })
			if i < 0 || flags[i].State != tc.want || len(flags[i].Numbers) == 0 {
				t.Fatalf("want %s %s with numbers, got %+v", tc.flag, tc.want, flags)
			}
		})
	}
}

func TestJournalFlagsSideMismatch(t *testing.T) {
	e := journalFlagFixture("long")
	e.Side, e.ExitPrice, e.InitialStop = "short", "95", "110"
	flags := EvaluateTradeJournalFlags(e)
	for _, key := range []TradeJournalFlagKey{JournalChase, JournalLateStop, JournalUnplannedAdd} {
		i := slices.IndexFunc(flags, func(f TradeJournalFlag) bool { return f.Key == key })
		if i < 0 || flags[i].State != JournalFlagUnknown || flags[i].Reason != "side_mismatch" || len(flags[i].Numbers) == 0 {
			t.Fatalf("%s = %+v, want unknown side_mismatch with numbers", key, flags[i])
		}
	}
	oversize := flags[slices.IndexFunc(flags, func(f TradeJournalFlag) bool { return f.Key == JournalOversize })]
	if oversize.State == JournalFlagUnknown {
		t.Fatalf("direction-independent oversize stayed unknown: %+v", oversize)
	}
	second := e
	second.EntryID = 2
	if got := TradeJournalPauseFlags([]TradeJournalEntry{e, second}); len(got) != 0 {
		t.Fatalf("side-mismatch directional flags counted toward the pause: %v", got)
	}
}

func TestJournalFlagSplitEntryEdges(t *testing.T) {
	for _, tc := range []struct{ side, atEdge, beyond, edge string }{
		{"long", "102.101", "102.101001", "102"},
		{"short", "99.899", "99.898999", "100"},
	} {
		t.Run(tc.side, func(t *testing.T) {
			e := journalFlagFixture(tc.side)
			e.Plan.EntryLevels = []TradeJournalTPLevel{{Price: "102", Weight: "0.5"}, {Price: "100", Weight: "0.5"}}
			e.EntryPrice = tc.atEdge
			if f := EvaluateTradeJournalFlags(e)[0]; f.State != JournalFlagClear || f.Numbers["planned_entry_edge"] != tc.edge || f.Numbers["price_tolerance"] != "0.101" {
				t.Fatalf("edge comparison: %+v", f)
			}
			e.EntryPrice = tc.beyond
			if f := EvaluateTradeJournalFlags(e)[0]; f.State != JournalFlagRaised {
				t.Fatalf("beyond edge: %+v", f)
			}
		})
	}
}

func TestJournalFlagsRequireTimelyPlan(t *testing.T) {
	for _, tc := range []struct {
		reason string
		change func(*TradeJournalEntry)
	}{
		{"no_plan", func(e *TradeJournalEntry) { e.Plan = nil }},
		{"late_plan", func(e *TradeJournalEntry) { e.Plan.RecordedAt = e.OpenedAt }},
		{"late_plan", func(e *TradeJournalEntry) { e.PlanLockedAt = &e.Plan.RecordedAt }},
	} {
		e := journalFlagFixture("long")
		tc.change(&e)
		for _, f := range EvaluateTradeJournalFlags(e) {
			if f.State != JournalFlagUnknown || f.Reason != tc.reason {
				t.Fatalf("want unknown %s, got %+v", tc.reason, f)
			}
		}
	}
}

func TestTradeJournalPauseFlags(t *testing.T) {
	entry := func(id int64, closed time.Time, entryPrice string) TradeJournalEntry {
		e := journalFlagFixture("long")
		e.EntryID, e.ClosedAt, e.EntryPrice = id, &closed, entryPrice
		return e
	}
	now := time.Unix(10000, 0)
	first := entry(9, now.Add(-time.Hour), "100.2")
	second := entry(2, now, "100.2")
	unknown := entry(3, now.Add(time.Minute), "100.2")
	unknown.Plan = nil
	clear := entry(4, now.Add(2*time.Minute), "100")
	partial := entry(6, now.Add(3*time.Minute), "")
	other := entry(5, now.Add(30*time.Minute), "100")
	other.ExitPrice = "80"
	for _, tc := range []struct {
		name    string
		entries []TradeJournalEntry
		want    []TradeJournalFlagKey
	}{
		{"one", []TradeJournalEntry{first}, nil},
		{"two", []TradeJournalEntry{second, first}, []TradeJournalFlagKey{JournalChase}},
		{"skip unknown", []TradeJournalEntry{unknown, first, second}, []TradeJournalFlagKey{JournalChase}},
		{"latest clear", []TradeJournalEntry{unknown, first, clear, second}, nil},
		{"partially evaluated latest", []TradeJournalEntry{first, second, partial}, nil},
		{"different flag", []TradeJournalEntry{first, other, second}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := TradeJournalPauseFlags(tc.entries); !slices.Equal(got, tc.want) {
				t.Fatalf("pause = %v, want %v", got, tc.want)
			}
		})
	}
}
