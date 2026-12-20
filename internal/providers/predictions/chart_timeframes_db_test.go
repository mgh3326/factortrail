package predictions

import (
	"context"
	"testing"
	"time"
)

// migratedThroughTimeframes applies the migrations up to 0019_chart_timeframes
// only, so that it stays the latest one and can be reversed.
func migratedThroughTimeframes(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version > "0019_chart_timeframes" {
			break
		}
		if _, err := s.applyOne(context.Background(), m); err != nil {
			t.Fatal(err)
		}
	}
	return s
}

func TestChartTimeframeMigrationPostgres(t *testing.T) {
	owner := migratedThroughTimeframes(t)
	ctx := context.Background()
	widened := func(want int) {
		t.Helper()
		for _, table := range timeframeTables {
			var n int
			if err := owner.pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
				WHERE conrelid = ('factortrail.' || $1)::regclass AND contype = 'c'
				  AND pg_get_constraintdef(oid) LIKE '%''12h''%'`, table).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n != want {
				t.Errorf("%s has %d checks naming 12h, want %d", table, n, want)
			}
		}
	}
	widened(1)

	// The serving role needs no new grant.
	serve := practiceServeStore(t, owner)
	at := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	row := PracticeRow{Market: "upbit", Symbol: "KRW-BTC", Kind: "order_block", Direction: "bull",
		Top: "100", Bottom: "90", Stop: "80", Target: "110", Deadline: 5, CursorAt: at}
	for _, tf := range []string{"4h", "12h"} {
		row.TF = tf
		if err := serve.InsertPractice(ctx, row); err != nil {
			t.Fatalf("save %s practice: %v", tf, err)
		}
	}
	if err := owner.MigrateDown(ctx, "0019_chart_timeframes"); err == nil {
		t.Fatal("reversed while rows use the new timeframes")
	}
	widened(1)

	drawn := migratedThroughTimeframes(t)
	line, err := drawn.InsertLine(ctx, Line{Symbol: "UPBIT:BTCKRW", TF: "12h", Kind: KindHorizontal,
		Anchors: []Anchor{{At: at.Add(12 * time.Hour), Price: "1"}}})
	if err != nil || line.TF != "12h" {
		t.Fatalf("12h line = %+v, %v", line, err)
	}
	if err := drawn.MigrateDown(ctx, "0019_chart_timeframes"); err == nil {
		t.Fatal("reversed while a 12h line is stored")
	}

	empty := migratedThroughTimeframes(t)
	if err := empty.MigrateDown(ctx, "0019_chart_timeframes"); err != nil {
		t.Fatal(err)
	}
	owner = empty
	widened(0)
}

func TestPracticeFifteenMinuteMigrationPostgres(t *testing.T) {
	const version = "0037_chart_practice_15m"
	ctx := context.Background()
	s, _ := migratedThrough(t, version)
	checks := func(want int) {
		t.Helper()
		for _, table := range []string{"chart_practice", "chart_practice_cup_handle", "chart_practice_diamond",
			"chart_practice_double", "chart_practice_fakeout", "chart_practice_channel",
			"chart_practice_liquidity_sweep", "chart_practice_structure"} {
			var n int
			err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_constraint
				WHERE conrelid = ('factortrail.' || $1)::regclass AND conname = $1 || '_tf_check'
				  AND pg_get_constraintdef(oid) LIKE '%''15m''%'`, table).Scan(&n)
			if err != nil || n != want {
				t.Fatalf("%s has %d timeframe checks allowing 15m, want %d: %v", table, n, want, err)
			}
		}
	}
	checks(1)
	if err := s.MigrateDown(ctx, version); err != nil {
		t.Fatal(err)
	}
	checks(0)

	s, _ = migratedThrough(t, version)
	serve := practiceServeStore(t, s)
	row := PracticeRow{Market: "upbit", Symbol: "KRW-BTC", TF: "15m", Kind: "order_block", Direction: "bull",
		OwnerEmail: "op@example.com", RRSide: "long", RREntry: "100", RRStop: "80", RRTarget: "110",
		Top: "100", Bottom: "90", Stop: "80", Target: "110", Deadline: 5, CursorAt: time.Date(2026, 1, 5, 0, 15, 0, 0, time.UTC)}
	if err := serve.InsertPractice(ctx, row); err != nil {
		t.Fatalf("save 15m practice: %v", err)
	}
	if err := s.MigrateDown(ctx, version); err == nil {
		t.Fatal("reversed while a 15m practice record is stored")
	}
	checks(1)
}
