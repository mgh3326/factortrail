package predictions

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestStructurePracticeStoreAppendOnlyAndServerStamp(t *testing.T) {
	owner := migrated(t)
	s := practiceServeStore(t, owner)
	ctx := context.Background()
	role := pgx.Identifier{owner.pool.Config().ConnConfig.Database + "_serve"}.Sanitize()
	if _, err := owner.pool.Exec(ctx, "GRANT SELECT, INSERT ON factortrail.chart_practice_structure TO "+role); err != nil {
		t.Fatal(err)
	}
	session := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC)
	first, second := session, session.Add(time.Hour)
	before := time.Now().UTC().Add(-time.Minute)
	wantFirst := StructurePracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "owner@example.com",
		SessionStart: session, BarAt: first, State: "kept", ReferencePrice: "100.001",
		ExpectedState: "kept", RuleVersion: "structure-v1",
	}
	wantSecond := StructurePracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "owner@example.com",
		SessionStart: session, BarAt: second, State: "undecided",
		ExpectedState: "review", RuleVersion: "structure-v1",
	}
	if err := s.InsertStructurePractice(ctx, wantFirst); err != nil {
		t.Fatal(err)
	}
	if err := s.InsertStructurePractice(ctx, wantSecond); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListStructurePractice(ctx, "owner@example.com", "upbit", "KRW-BTC", "1h", session)
	if err != nil || len(rows) != 2 {
		t.Fatalf("ListStructurePractice = %+v, %v", rows, err)
	}
	gotFirst, gotSecond := rows[0], rows[1]
	for i := range rows {
		rows[i].SessionStart = rows[i].SessionStart.UTC()
		rows[i].BarAt = rows[i].BarAt.UTC()
		rows[i].SavedAt = rows[i].SavedAt.UTC()
	}
	gotFirst, gotSecond = rows[0], rows[1]
	if gotFirst.ID <= 0 || gotSecond.ID <= gotFirst.ID || gotFirst.SavedAt.IsZero() ||
		!gotFirst.SavedAt.After(first) || gotFirst.SavedAt.Before(before) ||
		!gotFirst.SessionStart.Equal(session) || !gotFirst.BarAt.Equal(first) {
		t.Fatalf("stamped rows = %+v %+v", gotFirst, gotSecond)
	}
	wantFirst.ID, wantFirst.SavedAt = gotFirst.ID, gotFirst.SavedAt
	wantSecond.ID, wantSecond.SavedAt = gotSecond.ID, gotSecond.SavedAt
	if !reflect.DeepEqual(gotFirst, wantFirst) || !reflect.DeepEqual(gotSecond, wantSecond) {
		t.Fatalf("rows = %+v %+v, want %+v %+v", gotFirst, gotSecond, wantFirst, wantSecond)
	}
	other, err := s.ListStructurePractice(ctx, "other@example.com", "upbit", "KRW-BTC", "1h", session)
	if err != nil || len(other) != 0 {
		t.Fatalf("other owner rows = %+v, %v", other, err)
	}
	otherSession, err := s.ListStructurePractice(ctx, "owner@example.com", "upbit", "KRW-BTC", "1h", session.Add(-time.Hour))
	if err != nil || len(otherSession) != 0 {
		t.Fatalf("other session rows = %+v, %v", otherSession, err)
	}
	for name, bad := range map[string]StructurePracticeRow{
		"state":     {Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "owner@example.com", SessionStart: session, BarAt: second, State: "wrong"},
		"price":     {Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "owner@example.com", SessionStart: session, BarAt: second, State: "kept", ReferencePrice: "-1"},
		"order":     {Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "owner@example.com", SessionStart: second, BarAt: first, State: "kept"},
		"duplicate": {Market: "upbit", Symbol: "KRW-BTC", TF: "1h", OwnerEmail: "owner@example.com", SessionStart: session, BarAt: first, State: "review"},
	} {
		if err := s.InsertStructurePractice(ctx, bad); err == nil {
			t.Errorf("%s insert accepted", name)
		}
	}
	for _, sql := range []string{
		"UPDATE factortrail.chart_practice_structure SET state = 'review'",
		"DELETE FROM factortrail.chart_practice_structure",
		"TRUNCATE factortrail.chart_practice_structure",
	} {
		if _, err := owner.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("owner %s: %v", sql, err)
		}
		if _, err := s.pool.Exec(ctx, sql); err == nil {
			t.Errorf("serve role ran %s", sql)
		}
	}
}

func TestStructurePracticeMigrationUpDown(t *testing.T) {
	s, _ := migratedThrough(t, "0032_trade_journal_non_entry_regime")
	ctx := context.Background()
	applied, err := s.Migrate(ctx)
	if err != nil || !reflect.DeepEqual(applied, []string{structurePracticeMigration, quizDrillMigration}) {
		t.Fatalf("migrate = %v, %v", applied, err)
	}
	exists := func() bool {
		t.Helper()
		var ok bool
		if err := s.pool.QueryRow(ctx, "SELECT to_regclass('factortrail.chart_practice_structure') IS NOT NULL").Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !exists() {
		t.Fatal("chart_practice_structure missing after migrate")
	}
	if err := s.MigrateDown(ctx, quizDrillMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, structurePracticeMigration); err != nil {
		t.Fatal(err)
	}
	if exists() {
		t.Fatal("chart_practice_structure still present after down")
	}
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if !exists() {
		t.Fatal("chart_practice_structure missing after re-migrate")
	}
	at := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Hour)
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.chart_practice_structure
		(market, symbol, tf, owner_email, session_start, bar_at, state, expected_state, rule_version)
		VALUES ('upbit', 'KRW-BTC', '1h', 'owner@example.com', $1, $2, 'kept', 'kept', 'structure-v1')`, at, at); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, quizDrillMigration); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, structurePracticeMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with records = %v", err)
	}
	if !exists() {
		t.Fatal("refused down removed the table")
	}
}
