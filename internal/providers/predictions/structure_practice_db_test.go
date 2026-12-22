package predictions

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	// Each case takes a valid row on an unused key, changes one thing, and
	// names the constraint that must refuse it. The unchanged row then inserts.
	const (
		table                    = "chart_practice_structure"
		checkViolation           = "23514"
		uniqueViolation          = "23505"
		barNotBeforeSessionCheck = table + "_check"  // CHECK (bar_at >= session_start)
		barBeforeSavedCheck      = table + "_check1" // CHECK (bar_at < saved_at)
	)
	refused := func(name string, row StructurePracticeRow, code, constraint string) {
		t.Helper()
		err := s.InsertStructurePractice(ctx, row)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != code || pgErr.ConstraintName != constraint {
			t.Errorf("%s: insert = %v, want %s from %s", name, err, code, constraint)
		}
	}
	valid := wantFirst
	valid.ID, valid.SavedAt = 0, time.Time{}
	for i, tc := range []struct {
		name, constraint string
		change           func(*StructurePracticeRow)
	}{
		{"market", table + "_market_check", func(r *StructurePracticeRow) { r.Market = "nyse" }},
		{"symbol", table + "_symbol_check", func(r *StructurePracticeRow) { r.Symbol = "" }},
		{"tf", table + "_tf_check", func(r *StructurePracticeRow) { r.TF = "1w" }},
		{"owner", table + "_owner_email_check", func(r *StructurePracticeRow) { r.OwnerEmail = "" }},
		{"state", table + "_state_check", func(r *StructurePracticeRow) { r.State = "wrong" }},
		{"price", table + "_reference_price_check", func(r *StructurePracticeRow) { r.ReferencePrice = "-1" }},
		{"expected_state", table + "_expected_state_check", func(r *StructurePracticeRow) { r.ExpectedState = "" }},
		{"rule_version", table + "_rule_version_check", func(r *StructurePracticeRow) { r.RuleVersion = "" }},
		{"bar before session start", barNotBeforeSessionCheck, func(r *StructurePracticeRow) { r.SessionStart = r.BarAt.Add(time.Hour) }},
		{"bar after server time", barBeforeSavedCheck, func(r *StructurePracticeRow) { r.BarAt = time.Now().UTC().Add(time.Hour) }},
	} {
		row := valid
		row.BarAt = second.Add(time.Duration(i+1) * time.Hour)
		bad := row
		tc.change(&bad)
		refused(tc.name, bad, checkViolation, tc.constraint)
		if err := s.InsertStructurePractice(ctx, row); err != nil {
			t.Fatalf("%s: unchanged row refused: %v", tc.name, err)
		}
	}
	duplicate := valid // already stored; only the state differs
	duplicate.State = "review"
	refused("duplicate", duplicate, uniqueViolation, table+"_step")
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
	if err != nil || !slices.Contains(applied, structurePracticeMigration) {
		t.Fatalf("migrate = %v, %v; want %s applied", applied, err, structurePracticeMigration)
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
	rollbackAfter(t, s, structurePracticeMigration)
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
	rollbackAfter(t, s, structurePracticeMigration)
	if err := s.MigrateDown(ctx, structurePracticeMigration); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with records = %v", err)
	}
	if !exists() {
		t.Fatal("refused down removed the table")
	}
}
