package predictions

import (
	"errors"
	"strings"
	"testing"
)

func journalTestAssessment() TradeJournalAssessment {
	return TradeJournalAssessment{
		EntryID: 1, EntryVersion: 1, OwnerEmail: "owner@example.com", Author: "claude",
		TradeJournalGrades: TradeJournalGrades{PlanBeforeEntry: "met", StopRespected: "not_met",
			RRAtLeast15: "unknown", WithHTFTrend: "met", GroundsCountOK: "met"},
		Findings: "synthetic finding", NextAction: "synthetic action",
	}
}

func TestTradeJournalAssessmentValidate(t *testing.T) {
	ok := journalTestAssessment()
	ok.Author = strings.Repeat("가", TradeJournalAuthorMax)
	ok.Findings = strings.Repeat("가", TradeJournalFindingsMax)
	ok.NextAction = strings.Repeat("가", TradeJournalNextActionMax)
	if err := ok.Validate(); err != nil {
		t.Fatalf("limits refused: %v", err)
	}
	for name, mutate := range map[string]func(*TradeJournalAssessment){
		"no owner":          func(a *TradeJournalAssessment) { a.OwnerEmail = "" },
		"no entry":          func(a *TradeJournalAssessment) { a.EntryID = 0 },
		"no version":        func(a *TradeJournalAssessment) { a.EntryVersion = 0 },
		"plan grade":        func(a *TradeJournalAssessment) { a.PlanBeforeEntry = "" },
		"stop grade":        func(a *TradeJournalAssessment) { a.StopRespected = "yes" },
		"rr grade":          func(a *TradeJournalAssessment) { a.RRAtLeast15 = "Met" },
		"htf grade":         func(a *TradeJournalAssessment) { a.WithHTFTrend = "n/a" },
		"grounds grade":     func(a *TradeJournalAssessment) { a.GroundsCountOK = "" },
		"blank author":      func(a *TradeJournalAssessment) { a.Author = " " },
		"long author":       func(a *TradeJournalAssessment) { a.Author = strings.Repeat("a", TradeJournalAuthorMax+1) },
		"blank findings":    func(a *TradeJournalAssessment) { a.Findings = "" },
		"long findings":     func(a *TradeJournalAssessment) { a.Findings = strings.Repeat("가", TradeJournalFindingsMax+1) },
		"nul findings":      func(a *TradeJournalAssessment) { a.Findings = "a\x00" },
		"blank next action": func(a *TradeJournalAssessment) { a.NextAction = "" },
		"long next action":  func(a *TradeJournalAssessment) { a.NextAction = strings.Repeat("가", TradeJournalNextActionMax+1) },
	} {
		a := journalTestAssessment()
		mutate(&a)
		if err := a.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error = %v, want ErrInvalid", name, err)
		}
	}
}

func TestTradeJournalAssessmentMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, migration := range all {
		if migration.Version == "0019_trade_journal_assessments" {
			sql = migration.SQL
		}
	}
	for _, want := range []string{
		"CREATE TABLE factortrail.trade_journal_assessments",
		"BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_assessments",
		"ENABLE ALWAYS TRIGGER trade_journal_assessments_append_only",
		"ENABLE ALWAYS TRIGGER trade_journal_assessments_stamp",
		"NEW.created_at := clock_timestamp();",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0019 migration lacks %q", want)
		}
	}
	down, err := migrationFiles.ReadFile("migrations/down/0019_trade_journal_assessments.sql")
	if err != nil || !strings.Contains(string(down), "DROP TABLE factortrail.trade_journal_assessments") {
		t.Fatalf("0019 down migration = %q, %v", down, err)
	}
}
