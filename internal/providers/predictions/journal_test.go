package predictions

import (
	"errors"
	"math/big"
	"strings"
	"testing"
	"time"
)

func journalTestEntry() TradeJournalEntry {
	return TradeJournalEntry{
		OwnerEmail: "owner@example.com", Source: "manual", Market: "kr", Symbol: "SYNTH", Side: "long",
		OpenedAt: time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC), EntryPrice: "100", InitialStop: "90",
		Quantity: "10", Fee: "5", Currency: "KRW", ReviewState: "draft",
	}
}

func journalRat(r *big.Rat) string {
	if r == nil {
		return ""
	}
	return r.RatString()
}

func TestTradeJournalMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, migration := range all {
		if migration.Version == "0018_trade_journal" {
			sql = migration.SQL
		}
	}
	if sql == "" {
		t.Fatal("0018_trade_journal migration missing")
	}
	for _, want := range []string{
		"CREATE TABLE factortrail.trade_journal_entries",
		"CREATE TABLE factortrail.trade_journal_tags",
		"entry_id      bigint NOT NULL DEFAULT nextval('factortrail.trade_journal_entry_id_seq'::regclass)",
		"source_ref    text", "opened_at     timestamptz NOT NULL", "closed_at     timestamptz",
		"targets       numeric[] NOT NULL DEFAULT '{}'", "tp_levels     jsonb NOT NULL DEFAULT '[]'::jsonb",
		"setup_tags    text[] NOT NULL DEFAULT '{}'", "review_state  text NOT NULL DEFAULT 'draft'",
		"reviewed_at   timestamptz", "deleted       boolean NOT NULL DEFAULT false",
		"trade_journal_entries_source CHECK (source IN ('manual', 'live', 'practice'))",
		"trade_journal_entries_emotion CHECK (emotion IS NULL OR emotion IN ('calm', 'confident', 'impatient', 'anxious'))",
		"trade_journal_entries_style CHECK (style IS NULL OR style IN ('scalp', 'swing', 'position'))",
		"trade_journal_entries_stop_side CHECK", "trade_journal_entries_append_only",
		"trade_journal_tags_retire_only", "trade_journal_tags_no_delete",
		"trade_journal_entries ENABLE ALWAYS TRIGGER trade_journal_entries_setup_tags_ok",
		"trade_journal_tags_label CHECK (char_length(label) BETWEEN 1 AND 20",
		"at most 30 active tags per owner",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0018 migration lacks %q", want)
		}
	}
	down, err := migrationFiles.ReadFile("migrations/down/0018_trade_journal.sql")
	if err != nil || !strings.Contains(string(down), "DROP TABLE factortrail.trade_journal_entries") ||
		!strings.Contains(string(down), "DROP FUNCTION factortrail.trade_journal_tp_levels_ok(jsonb)") {
		t.Fatalf("0018 down migration = %q, %v", down, err)
	}
}

func TestDeriveTradeJournalTable(t *testing.T) {
	for _, tc := range []struct {
		name       string
		entry      TradeJournalEntry
		wantR      string
		wantResult string
		wantPnL    string
		wantReturn string
	}{
		{
			name:  "long win derives pnl and return from prices and fee",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "90", ExitPrice: "120", Quantity: "10", Fee: "5", Side: "long"},
			wantR: "2", wantResult: "win", wantPnL: "195", wantReturn: "39/2",
		},
		{
			name:  "long loss",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "90", ExitPrice: "85", Quantity: "10", Fee: "5", Side: "long"},
			wantR: "-3/2", wantResult: "loss", wantPnL: "-155", wantReturn: "-31/2",
		},
		{
			name:  "short win mirrors the price difference",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "110", ExitPrice: "80", Quantity: "4", Fee: "2", Side: "short"},
			wantR: "2", wantResult: "win", wantPnL: "78", wantReturn: "39/2",
		},
		{
			name:  "short loss",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "110", ExitPrice: "115", Quantity: "4", Fee: "2", Side: "short"},
			wantR: "-3/2", wantResult: "loss", wantPnL: "-62", wantReturn: "-31/2",
		},
		{
			name:  "draw inside the band on the long side",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "50", ExitPrice: "102", Quantity: "10", Fee: "0", Side: "long"},
			wantR: "1/25", wantResult: "draw", wantPnL: "20", wantReturn: "2",
		},
		{
			name:  "draw inside the band on the short side",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "110", ExitPrice: "99.6", Quantity: "10", Fee: "0", Side: "short"},
			wantR: "1/25", wantResult: "draw", wantPnL: "4", wantReturn: "2/5",
		},
		{
			name:  "win boundary at exactly positive 0.05",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "40", ExitPrice: "103", Quantity: "10", Fee: "0", Side: "long"},
			wantR: "1/20", wantResult: "win", wantPnL: "30", wantReturn: "3",
		},
		{
			name:  "loss boundary at exactly negative 0.05",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "40", ExitPrice: "97", Quantity: "10", Fee: "0", Side: "long"},
			wantR: "-1/20", wantResult: "loss", wantPnL: "-30", wantReturn: "-3",
		},
		{
			name:  "just inside the loss side is draw",
			entry: TradeJournalEntry{EntryPrice: "1000", InitialStop: "900", ExitPrice: "995.1", Quantity: "1", Fee: "0", Side: "long"},
			wantR: "-49/1000", wantResult: "draw", wantPnL: "-49/10", wantReturn: "-49/100",
		},
		{
			name:  "zero R is draw",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "90", ExitPrice: "100", Quantity: "2", Fee: "1", Side: "long"},
			wantR: "0", wantResult: "draw", wantPnL: "-1", wantReturn: "-1/2",
		},
		{
			name:  "missing exit has no R result or derived pnl",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "90", Quantity: "10", Fee: "5", Side: "long"},
		},
		{
			name:    "provided pnl is kept when exit is missing",
			entry:   TradeJournalEntry{EntryPrice: "100", InitialStop: "90", Quantity: "10", Fee: "5", Side: "long", PnL: "-12.5"},
			wantPnL: "-25/2", wantReturn: "-5/4",
		},
		{
			name:  "provided pnl overrides the price calculation",
			entry: TradeJournalEntry{EntryPrice: "100", InitialStop: "90", ExitPrice: "120", Quantity: "10", Fee: "5", Side: "long", PnL: "7.5"},
			wantR: "2", wantResult: "win", wantPnL: "15/2", wantReturn: "3/4",
		},
		{
			name:  "fractional quantity",
			entry: TradeJournalEntry{EntryPrice: "10", InitialStop: "5", ExitPrice: "12", Quantity: "0.5", Fee: "0", Side: "long"},
			wantR: "2/5", wantResult: "win", wantPnL: "1", wantReturn: "20",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := DeriveTradeJournal(tc.entry)
			if journalRat(got.R) != tc.wantR {
				t.Errorf("R = %q, want %q", journalRat(got.R), tc.wantR)
			}
			if got.Result != tc.wantResult {
				t.Errorf("result = %q, want %q", got.Result, tc.wantResult)
			}
			if journalRat(got.PnL) != tc.wantPnL {
				t.Errorf("pnl = %q, want %q", journalRat(got.PnL), tc.wantPnL)
			}
			if journalRat(got.ReturnPct) != tc.wantReturn {
				t.Errorf("return pct = %q, want %q", journalRat(got.ReturnPct), tc.wantReturn)
			}
		})
	}
}

func TestTradeJournalValidateAcceptsValidEntries(t *testing.T) {
	entries := []TradeJournalEntry{journalTestEntry()}
	withTargets := journalTestEntry()
	withTargets.Targets = []string{"110", "120.5", "130"}
	withTargets.TPLevels = []TradeJournalTPLevel{{Price: "110", Weight: "0.25"}, {Price: "120", Weight: "0.75"}}
	withTargets.ExitPrice = "120"
	closed := time.Date(2026, 1, 5, 4, 0, 0, 0, time.UTC)
	withTargets.ClosedAt = &closed
	withTargets.SourceRef = "manual-note"
	withTargets.Emotion = "calm"
	withTargets.Style = "swing"
	withTargets.SetupTags = []string{"htf_trend_agrees", "order_block", "my setup"}
	withTargets.EntryReason = "entry"
	withTargets.ExitReason = "exit"
	withTargets.Lesson = "lesson"
	withTargets.PnL = "-5"
	withTargets.ReviewState = "written"
	entries = append(entries, withTargets)
	short := journalTestEntry()
	short.Side = "short"
	short.InitialStop = "110"
	short.ExitPrice = "90"
	short.SetupTags = []string{"other"}
	entries = append(entries, short)
	longest := journalTestEntry()
	longest.EntryReason = strings.Repeat("가", TradeJournalTextMax)
	longest.ExitReason = strings.Repeat("나", TradeJournalTextMax)
	longest.Lesson = strings.Repeat("다", TradeJournalTextMax)
	entries = append(entries, longest)

	for _, entry := range entries {
		if err := entry.Validate([]string{"my setup", "retired setup"}); err != nil {
			t.Errorf("valid entry refused: %v (%+v)", err, entry)
		}
	}
}

func TestTradeJournalValidateVocabularyRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(*TradeJournalEntry)
		owner  []string
	}{
		{"missing owner", func(e *TradeJournalEntry) { e.OwnerEmail = "" }, nil},
		{"long owner", func(e *TradeJournalEntry) { e.OwnerEmail = strings.Repeat("a", TradeJournalOwnerMax+1) }, nil},
		{"missing source", func(e *TradeJournalEntry) { e.Source = "" }, nil},
		{"unknown source", func(e *TradeJournalEntry) { e.Source = "broker" }, nil},
		{"source ref too long", func(e *TradeJournalEntry) { e.SourceRef = strings.Repeat("a", TradeJournalSourceRefMax+1) }, nil},
		{"unknown market", func(e *TradeJournalEntry) { e.Market = "nasdaq" }, nil},
		{"missing symbol", func(e *TradeJournalEntry) { e.Symbol = "" }, nil},
		{"long symbol", func(e *TradeJournalEntry) { e.Symbol = strings.Repeat("A", TradeJournalSymbolMax+1) }, nil},
		{"unknown side", func(e *TradeJournalEntry) { e.Side = "buy" }, nil},
		{"zero opened_at", func(e *TradeJournalEntry) { e.OpenedAt = time.Time{} }, nil},
		{"closed before opened", func(e *TradeJournalEntry) {
			early := e.OpenedAt.Add(-time.Minute)
			e.ClosedAt = &early
		}, nil},
		{"empty entry price", func(e *TradeJournalEntry) { e.EntryPrice = "" }, nil},
		{"zero entry price", func(e *TradeJournalEntry) { e.EntryPrice = "0" }, nil},
		{"negative entry price", func(e *TradeJournalEntry) { e.EntryPrice = "-1" }, nil},
		{"exponent entry price", func(e *TradeJournalEntry) { e.EntryPrice = "1e2" }, nil},
		{"trailing dot entry price", func(e *TradeJournalEntry) { e.EntryPrice = "100." }, nil},
		{"zero initial stop", func(e *TradeJournalEntry) { e.InitialStop = "0" }, nil},
		{"long stop at entry", func(e *TradeJournalEntry) { e.InitialStop = "100" }, nil},
		{"long stop above entry", func(e *TradeJournalEntry) { e.InitialStop = "101" }, nil},
		{"short stop below entry", func(e *TradeJournalEntry) { e.Side = "short"; e.InitialStop = "99" }, nil},
		{"short stop at entry", func(e *TradeJournalEntry) { e.Side = "short"; e.InitialStop = "100" }, nil},
		{"bad exit price", func(e *TradeJournalEntry) { e.ExitPrice = "oops" }, nil},
		{"zero exit price", func(e *TradeJournalEntry) { e.ExitPrice = "0" }, nil},
		{"too many targets", func(e *TradeJournalEntry) { e.Targets = []string{"110", "120", "130", "140"} }, nil},
		{"bad target", func(e *TradeJournalEntry) { e.Targets = []string{"110", "x"} }, nil},
		{"zero target", func(e *TradeJournalEntry) { e.Targets = []string{"0"} }, nil},
		{"too many tp levels", func(e *TradeJournalEntry) {
			e.TPLevels = make([]TradeJournalTPLevel, 0, 6)
			for range 6 {
				e.TPLevels = append(e.TPLevels, TradeJournalTPLevel{Price: "110", Weight: "1"})
			}
		}, nil},
		{"bad tp price", func(e *TradeJournalEntry) { e.TPLevels = []TradeJournalTPLevel{{Price: "x", Weight: "1"}} }, nil},
		{"zero tp weight", func(e *TradeJournalEntry) { e.TPLevels = []TradeJournalTPLevel{{Price: "110", Weight: "0"}} }, nil},
		{"tp weights below one", func(e *TradeJournalEntry) {
			e.TPLevels = []TradeJournalTPLevel{{Price: "110", Weight: "0.5"}, {Price: "120", Weight: "0.4"}}
		}, nil},
		{"tp weights above one", func(e *TradeJournalEntry) {
			e.TPLevels = []TradeJournalTPLevel{{Price: "110", Weight: "0.6"}, {Price: "120", Weight: "0.5"}}
		}, nil},
		{"zero quantity", func(e *TradeJournalEntry) { e.Quantity = "0" }, nil},
		{"bad quantity", func(e *TradeJournalEntry) { e.Quantity = "ten" }, nil},
		{"quantity beyond numeric precision", func(e *TradeJournalEntry) {
			e.Quantity = "0." + strings.Repeat("0", tradeJournalMaxFractionDigits) + "1"
		}, nil},
		{"pnl beyond numeric precision", func(e *TradeJournalEntry) {
			e.PnL = "-0." + strings.Repeat("0", tradeJournalMaxFractionDigits) + "1"
		}, nil},
		{"negative fee", func(e *TradeJournalEntry) { e.Fee = "-1" }, nil},
		{"empty fee", func(e *TradeJournalEntry) { e.Fee = "" }, nil},
		{"bad pnl", func(e *TradeJournalEntry) { e.PnL = "abc" }, nil},
		{"exponent pnl", func(e *TradeJournalEntry) { e.PnL = "1e3" }, nil},
		{"missing currency", func(e *TradeJournalEntry) { e.Currency = "" }, nil},
		{"long currency", func(e *TradeJournalEntry) { e.Currency = strings.Repeat("K", TradeJournalCurrencyMax+1) }, nil},
		{"unknown emotion", func(e *TradeJournalEntry) { e.Emotion = "happy" }, nil},
		{"unknown style", func(e *TradeJournalEntry) { e.Style = "day" }, nil},
		{"too many tags", func(e *TradeJournalEntry) {
			for i := range TradeJournalTagsMax + 1 {
				e.SetupTags = append(e.SetupTags, "tag-"+string(rune('a'+i)))
			}
		}, func() []string {
			owner := make([]string, 0, TradeJournalTagsMax+1)
			for i := range TradeJournalTagsMax + 1 {
				owner = append(owner, "tag-"+string(rune('a'+i)))
			}
			return owner
		}()},
		{"empty tag", func(e *TradeJournalEntry) { e.SetupTags = []string{""} }, nil},
		{"unknown tag", func(e *TradeJournalEntry) { e.SetupTags = []string{"order_block", "nope"} }, []string{"my setup"}},
		{"long tag", func(e *TradeJournalEntry) { e.SetupTags = []string{strings.Repeat("가", TradeJournalTagMaxLength+1)} }, nil},
		{"duplicate tag", func(e *TradeJournalEntry) { e.SetupTags = []string{"order_block", "order_block"} }, nil},
		{"long entry reason", func(e *TradeJournalEntry) { e.EntryReason = strings.Repeat("가", TradeJournalTextMax+1) }, nil},
		{"long exit reason", func(e *TradeJournalEntry) { e.ExitReason = strings.Repeat("가", TradeJournalTextMax+1) }, nil},
		{"long lesson", func(e *TradeJournalEntry) { e.Lesson = strings.Repeat("가", TradeJournalTextMax+1) }, nil},
		{"missing review state", func(e *TradeJournalEntry) { e.ReviewState = "" }, nil},
		{"unknown review state", func(e *TradeJournalEntry) { e.ReviewState = "done" }, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			entry := journalTestEntry()
			tc.mutate(&entry)
			err := entry.Validate(tc.owner)
			if err == nil || !errors.Is(err, ErrInvalid) {
				t.Fatalf("Validate() error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestValidateTradeJournalTagLabel(t *testing.T) {
	for _, good := range []string{"my setup", "쉽게", "level2", strings.Repeat("가", TradeJournalTagMaxLength)} {
		if err := ValidateTradeJournalTagLabel(good); err != nil {
			t.Errorf("label %q refused: %v", good, err)
		}
	}
	for _, bad := range []string{"", " ", " leading", "trailing ", strings.Repeat("가", TradeJournalTagMaxLength+1), "FVG", "other", "fakeout"} {
		if err := ValidateTradeJournalTagLabel(bad); err == nil || !errors.Is(err, ErrInvalid) {
			t.Errorf("label %q error = %v, want ErrInvalid", bad, err)
		}
	}
}

func TestTradeJournalNetR(t *testing.T) {
	for _, tc := range []struct {
		name, side, stop, exit, qty, pnl, want string
	}{
		{"long", "long", "90", "120", "10", "", "39/20"},
		{"short", "short", "110", "80", "10", "", "39/20"},
		{"supplied net pnl", "long", "90", "", "10", "-15", "-3/20"},
		{"zero net pnl", "long", "90", "100.5", "10", "", "0"},
		{"no stop", "long", "", "120", "10", "", ""},
		{"no quantity", "long", "90", "120", "", "195", ""},
		{"zero risk", "long", "100", "120", "10", "", ""},
		{"open", "long", "90", "", "10", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := journalTestEntry()
			e.Side, e.InitialStop, e.ExitPrice, e.Quantity, e.PnL = tc.side, tc.stop, tc.exit, tc.qty, tc.pnl
			if got := journalRat(DeriveTradeJournal(e).NetR); got != tc.want {
				t.Errorf("net R = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestTradeJournalRegimeValidation(t *testing.T) {
	for _, regime := range []string{"", "unknown", "trend", "range", "volatile"} {
		e := journalTestEntry()
		e.Regime = regime
		nonEntry := TradeJournalNonEntry{OwnerEmail: e.OwnerEmail, Symbol: e.Symbol, TF: "1h",
			ConsideredAt: e.OpenedAt, Reason: "missed", Regime: regime}
		for _, err := range []error{e.Validate(nil), nonEntry.validate(nil)} {
			if regime == "volatile" && !errors.Is(err, ErrInvalid) || regime != "volatile" && err != nil {
				t.Errorf("validate regime %q: %v", regime, err)
			}
		}
	}
}
