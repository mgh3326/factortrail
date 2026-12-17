package predictions

import (
	"strings"
	"testing"
)

func TestTradeJournalSkipMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, migration := range all {
		if migration.Version == "0020_trade_journal_skips" {
			sql = migration.SQL
		}
	}
	for _, want := range []string{
		"CREATE TABLE factortrail.trade_journal_skips",
		"BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_skips",
		"ENABLE ALWAYS TRIGGER trade_journal_skips_append_only",
		"ALTER COLUMN initial_stop DROP NOT NULL", "source = 'live' AND review_state = 'draft'",
		"ALTER COLUMN quantity DROP NOT NULL", "quantity IS NOT NULL OR source = 'practice'",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0020 migration lacks %q", want)
		}
	}
	down, err := migrationFiles.ReadFile("migrations/down/0020_trade_journal_skips.sql")
	if err != nil || !strings.Contains(string(down), "DROP TABLE factortrail.trade_journal_skips") {
		t.Fatalf("0020 down migration = %q, %v", down, err)
	}
}

func TestTradeJournalUnknownStopAndQuantityRules(t *testing.T) {
	for _, tc := range []struct {
		name, source, state, stop, quantity string
		ok                                  bool
	}{
		{"live draft without stop", "live", "draft", "", "2.5", true},
		{"live written without stop", "live", "written", "", "2.5", false},
		{"live reviewed without stop", "live", "reviewed", "", "2.5", false},
		{"manual draft without stop", "manual", "draft", "", "2.5", false},
		{"practice draft without stop", "practice", "draft", "", "2.5", false},
		{"practice without quantity", "practice", "written", "90.25", "", true},
		{"practice zero quantity", "practice", "written", "90.25", "0", false},
		{"live without quantity", "live", "draft", "90.25", "", false},
		{"manual without quantity", "manual", "written", "90.25", "", false},
		{"live stop on the gain side", "live", "draft", "101", "2.5", false},
	} {
		e := journalDBRow()
		e.Source, e.ReviewState, e.InitialStop, e.Quantity = tc.source, tc.state, tc.stop, tc.quantity
		if err := e.Validate(nil); (err == nil) != tc.ok {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	e := journalDBRow()
	e.InitialStop = ""
	if d := DeriveTradeJournal(e); d.R != nil || d.Result != "" || d.PnL == nil {
		t.Errorf("derived without a stop = %+v", d)
	}
}

func TestTradeJournalRefValidate(t *testing.T) {
	for ref, ok := range map[TradeJournalRef]bool{
		{"live", "trade-1"}: true, {"practice", "7"}: true, {"manual", "x"}: false, {"live", ""}: false,
		{"live", strings.Repeat("a", TradeJournalSourceRefMax+1)}: false, {"live", "a\x00"}: false,
	} {
		if err := ref.Validate(); (err == nil) != ok {
			t.Errorf("%+v: %v", ref, err)
		}
	}
}
