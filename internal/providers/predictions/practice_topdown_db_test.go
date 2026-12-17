package predictions

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func validTopDownPracticeRow() TopDownPracticeRow {
	base := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	return TopDownPracticeRow{
		Market: "binance", Symbol: "BTCUSDT", HTF: "1d", HTFTrend: "up", ZoneTF: "4h", TriggerTF: "1h",
		ZoneStartAt: base, ZoneEndAt: base.Add(8 * time.Hour), ZoneTop: "105", ZoneBottom: "100",
		TriggerAt: base.Add(12 * time.Hour), Direction: "bull", Entry: "101", Stop: "99", Target: "105", Target2: "107",
		Deadline: 12, Evidence: []string{"htf_trend_agrees", "htf_zone", "order_block"}, Note: "계획 메모",
		OwnerEmail: "Owner@example.com",
	}
}

func TestTopDownPracticeStoreRoundTrip(t *testing.T) {
	owner := migrated(t)
	s := practiceServeStore(t, owner)
	ctx := context.Background()
	want := validTopDownPracticeRow()
	if err := s.InsertTopDownPractice(ctx, want); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListTopDownPractice(ctx, "owner@example.com", want.Market, want.Symbol, 0, 10)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListTopDownPractice = %+v, %v", rows, err)
	}
	got := rows[0]
	if got.ID <= 0 || got.SavedAt.IsZero() {
		t.Fatalf("missing server stamps: %+v", got)
	}
	want.ID, want.SavedAt = got.ID, got.SavedAt
	got.ZoneStartAt, got.ZoneEndAt, got.TriggerAt = got.ZoneStartAt.UTC(), got.ZoneEndAt.UTC(), got.TriggerAt.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	owned, err := s.ListOwnedTopDownPractice(ctx, "owner@example.com")
	if err != nil || len(owned) != 1 || owned[0].ID != got.ID {
		t.Fatalf("ListOwnedTopDownPractice = %+v, %v", owned, err)
	}
	if other, err := s.ListTopDownPractice(ctx, "other@example.com", want.Market, want.Symbol, 0, 10); err != nil || len(other) != 0 {
		t.Fatalf("record exposed to another principal: %+v, %v", other, err)
	}
	if _, err := owner.pool.Exec(ctx, "UPDATE factortrail.chart_practice_top_down SET note = 'changed' WHERE id = $1", got.ID); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Fatalf("append-only update: %v", err)
	}

	bad := want
	bad.ID, bad.SavedAt = 0, time.Time{}
	bad.Target = bad.Entry
	if err := s.InsertTopDownPractice(ctx, bad); err == nil {
		t.Fatal("accepted target on the wrong side of entry")
	}
	bad = want
	bad.ID, bad.SavedAt = 0, time.Time{}
	bad.Evidence = []string{"other"}
	bad.EvidenceOther = ""
	if err := s.InsertTopDownPractice(ctx, bad); err == nil {
		t.Fatal("accepted other evidence without text")
	}
}

func TestTopDownPracticePageBeforeID(t *testing.T) {
	s := practiceServeStore(t, migrated(t))
	ctx := context.Background()
	const owner = "owner@example.com"
	row := validTopDownPracticeRow()
	for _, note := range []string{"first", "second", "third"} {
		row.Note = note
		if err := s.InsertTopDownPractice(ctx, row); err != nil {
			t.Fatal(err)
		}
	}
	page, err := s.ListTopDownPractice(ctx, owner, row.Market, row.Symbol, 0, 2)
	if err != nil || len(page) != 2 || page[0].Note != "third" || page[1].Note != "second" {
		t.Fatalf("first page = %+v, %v", page, err)
	}
	older, err := s.ListTopDownPractice(ctx, owner, row.Market, row.Symbol, page[1].ID, 2)
	if err != nil || len(older) != 1 || older[0].Note != "first" {
		t.Fatalf("older page = %+v, %v", older, err)
	}
}

func TestTopDownMigrationDownAndUp(t *testing.T) {
	const version = "0015_chart_practice_top_down"
	s := newTestStore(t)
	ctx := context.Background()
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var topDown Migration
	for _, migration := range migrations {
		if migration.Version > version {
			break
		}
		if _, err := s.applyOne(ctx, migration); err != nil {
			t.Fatal(err)
		}
		topDown = migration
	}
	if topDown.Version != version {
		t.Fatalf("missing migration %s", version)
	}
	if err := s.MigrateDown(ctx, version); err != nil {
		t.Fatal(err)
	}
	var removed bool
	err = s.pool.QueryRow(ctx, `SELECT to_regclass('factortrail.chart_practice_top_down') IS NULL
		AND NOT EXISTS (SELECT 1 FROM factortrail.schema_migrations WHERE version = $1)`, version).Scan(&removed)
	if err != nil || !removed {
		t.Fatalf("table and ledger entry removed = %v, %v", removed, err)
	}
	applied, err := s.applyOne(ctx, topDown)
	if err != nil || !applied {
		t.Fatalf("reapply = %v, %v", applied, err)
	}
	if err := s.InsertTopDownPractice(ctx, validTopDownPracticeRow()); err != nil {
		t.Fatal(err)
	}
	if err := s.MigrateDown(ctx, version); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with rows = %v", err)
	}
}

func TestTopDownPlatformMigrationAndStoreRoundTrip(t *testing.T) {
	const version = "0024_chart_practice_top_down_platform"
	owner := newTestStore(t)
	ctx := context.Background()
	migrations, err := Migrations()
	if err != nil || len(migrations) == 0 {
		t.Fatalf("migrations: %v", err)
	}
	var platform Migration
	criteriaApplied, vocabularyApplied := false, false
	for _, m := range migrations {
		if m.Version == version {
			platform = m
			break
		}
		if _, err := owner.applyOne(ctx, m); err != nil {
			t.Fatal(err)
		}
		criteriaApplied = criteriaApplied || m.Version == "0022_criterion_execution_rules"
		vocabularyApplied = vocabularyApplied || m.Version == "0023_criterion_learning_vocabulary"
	}
	if !criteriaApplied || !vocabularyApplied {
		t.Fatal("both criteria migrations must precede the platform migration")
	}
	s := practiceServeStore(t, owner)
	row := validTopDownPracticeRow()
	if err := s.InsertTopDownPractice(ctx, row); err != nil {
		t.Fatal(err)
	}
	if applied, err := owner.applyOne(ctx, platform); err != nil || !applied {
		t.Fatalf("platform migration applied = %v, err = %v", applied, err)
	}
	if err := owner.MigrateDown(ctx, version); err != nil {
		t.Fatalf("rollback with only untagged rows: %v", err)
	}
	if applied, err := owner.applyOne(ctx, platform); err != nil || !applied {
		t.Fatalf("platform migration reapplied = %v, err = %v", applied, err)
	}
	row.Platform = new("tradingview_paper")
	stored, err := s.InsertAssistantTopDownPractice(ctx, row, "")
	if err != nil || stored.Platform == nil || *stored.Platform != *row.Platform {
		t.Fatalf("assistant insert: platform %v, err %v", stored.Platform, err)
	}
	records, err := s.ListTopDownRecords(ctx, TopDownFilter{Owner: "owner@example.com", Limit: 2})
	if err != nil || len(records) != 2 || records[0].Platform == nil ||
		*records[0].Platform != *row.Platform || records[1].Platform != nil {
		t.Fatalf("assistant list: %+v, %v", records, err)
	}
	plans, err := s.ListTopDownPractice(ctx, "owner@example.com", row.Market, row.Symbol, 0, 2)
	if err != nil || len(plans) != 2 || plans[0].Platform == nil ||
		*plans[0].Platform != *row.Platform || plans[1].Platform != nil {
		t.Fatalf("board list: %+v, %v", plans, err)
	}
	if err := owner.MigrateDown(ctx, version); err == nil || !strings.Contains(err.Error(), "cannot be reversed with tagged practice history") {
		t.Fatalf("rollback with tagged history: %v", err)
	}
	records, err = s.ListTopDownRecords(ctx, TopDownFilter{Owner: "owner@example.com", Limit: 1})
	if err != nil || len(records) != 1 || records[0].Platform == nil || *records[0].Platform != *row.Platform {
		t.Fatalf("tagged history after refused rollback: %+v, %v", records, err)
	}
	row.Platform = new("unknown")
	if _, err := s.InsertAssistantTopDownPractice(ctx, row, ""); err == nil {
		t.Fatal("database accepted an unknown platform")
	}
}
