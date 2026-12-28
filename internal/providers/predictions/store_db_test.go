package predictions

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// EnvTestPostgres names an admin PostgreSQL URL (a role that can CREATE
// DATABASE) for these tests. They create a throwaway database of their own,
// build the factortrail schema inside it, and drop it afterwards. Without the
// variable the tests skip; CI provides a PostgreSQL service container. No
// test touches an existing database.
const EnvTestPostgres = "FACTORTRAIL_TEST_POSTGRES_DSN"

// newTestStore returns a Store on a fresh database with an empty factortrail
// schema and no migration applied.
func newTestStore(t *testing.T) *Store {
	t.Helper()
	admin := os.Getenv(EnvTestPostgres)
	if admin == "" {
		t.Skip(EnvTestPostgres + " is not set; the database tests run in CI")
	}
	ctx := context.Background()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	name := "ft_pred_" + hex.EncodeToString(buf)
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect admin: %v", err)
	}
	if _, err := conn.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		conn.Close(ctx)
		t.Fatalf("create database: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
		conn.Close(ctx)
	})
	u, err := url.Parse(admin)
	if err != nil {
		t.Fatal(err)
	}
	u.Path = "/" + name
	store, err := Open(ctx, u.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if _, err := store.pool.Exec(ctx, "CREATE SCHEMA factortrail"); err != nil {
		t.Fatalf("create schema: %v", err)
	}
	return store
}

func migrated(t *testing.T) *Store {
	t.Helper()
	s := newTestStore(t)
	if _, err := s.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return s
}

func TestMigrateAppliesOnceAndRerunAppliesNone(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	first, err := s.Migrate(ctx)
	if err != nil {
		t.Fatal(err)
	}
	all, _ := Migrations()
	if len(first) != len(all) || first[0] != all[0].Version {
		t.Fatalf("first run applied %v, want every migration %d", first, len(all))
	}
	second, err := s.Migrate(ctx)
	if err != nil || len(second) != 0 {
		t.Fatalf("rerun applied %v, %v; want none", second, err)
	}
	var recorded int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM factortrail.schema_migrations").Scan(&recorded); err != nil || recorded != len(all) {
		t.Fatalf("schema_migrations rows = %d, %v; want %d", recorded, err, len(all))
	}
}

func TestMigrateNeedsTheSchemaAndDoesNotCreateIt(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, "DROP SCHEMA factortrail"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Migrate(ctx); err == nil {
		t.Fatal("Migrate succeeded without the factortrail schema")
	}
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM pg_namespace WHERE nspname = 'factortrail'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("schema exists after a refused migrate: n=%d err=%v", n, err)
	}
}

// The pool here connects as the schema owner (the CI admin), so these checks
// exercise the triggers themselves: a non-owner serve role is also refused by
// missing privileges, see TestServeRoleIsAppendOnlyAndStampedButOwnerCanDisableTriggers.
func TestAppendOnlyTriggersRefuseUpdateDeleteTruncate(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	statements := map[string]string{
		"update":   "UPDATE factortrail.chart_predictions SET author = 'x'",
		"delete":   "DELETE FROM factortrail.chart_predictions",
		"truncate": "TRUNCATE factortrail.chart_predictions",
	}
	check := func(when string) {
		for name, sql := range statements {
			_, err := s.pool.Exec(ctx, sql)
			if err == nil || !strings.Contains(err.Error(), "append-only") {
				t.Errorf("%s %s: err = %v, want append-only refusal", when, name, err)
			}
		}
	}
	check("empty table")
	if _, err := s.Insert(ctx, livePrediction(t)); err != nil {
		t.Fatal(err)
	}
	check("with a row")
	var n int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM factortrail.chart_predictions").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v; want 1", n, err)
	}
	// Replica mode skips ordinary triggers; the ALWAYS triggers still fire. A
	// role that may not set it is refused earlier, which also ends in an error.
	// (Disabling the trigger is a different matter: see the owner test below.)
	if _, err := s.pool.Exec(ctx, "BEGIN; SET LOCAL session_replication_role = replica; DELETE FROM factortrail.chart_predictions; COMMIT"); err == nil {
		t.Error("delete succeeded under session_replication_role = replica")
	}
}

// TestServeRoleIsAppendOnlyAndStampedButOwnerCanDisableTriggers runs the
// guarantees as the role `serve` must use: a non-owner with schema USAGE,
// SELECT and INSERT on the table and USAGE on its sequences, nothing more. The
// owner is the documented exception: it can disable the triggers.
func TestServeRoleIsAppendOnlyAndStampedButOwnerCanDisableTriggers(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_serve_" + hex.EncodeToString(buf)
	for _, sql := range []string{
		"CREATE ROLE " + role + " NOLOGIN",
		"GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT SELECT, INSERT ON factortrail.chart_predictions TO " + role,
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA factortrail TO " + role,
	} {
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	t.Cleanup(func() {
		// Roles are cluster-wide: drop it before the database goes away.
		_, _ = s.pool.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = s.pool.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})

	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET ROLE "+role); err != nil {
		t.Fatalf("set role: %v", err)
	}
	// The connection returns to the pool with its role reset.
	defer conn.Exec(ctx, "RESET ROLE") //nolint:errcheck

	// A client-supplied created_at and cutoff_at are replaced for this role too.
	var created, cutoff time.Time
	err = conn.QueryRow(ctx, `INSERT INTO factortrail.chart_predictions
		(created_at, mode, author, symbol, tf, cutoff_at, target_bar_open_at, kind, level, probability)
		VALUES ('2000-01-01T00:00:00Z', 'live', 'a', 'UPBIT:BTCKRW', '1h', '2000-01-01T00:00:00Z', $1, 'close_above', 1, 0.5)
		RETURNING created_at, cutoff_at`, livePrediction(t).TargetBarOpenAt).Scan(&created, &cutoff)
	if err != nil {
		t.Fatalf("serve role insert: %v", err)
	}
	if created.Year() < 2026 || !cutoff.Equal(created) {
		t.Errorf("serve role: client-supplied created_at survived: created=%v cutoff=%v", created, cutoff)
	}

	// Nothing edits, deletes or truncates, and the role cannot lift the triggers.
	for name, sql := range map[string]string{
		"update":          "UPDATE factortrail.chart_predictions SET author = 'x'",
		"delete":          "DELETE FROM factortrail.chart_predictions",
		"truncate":        "TRUNCATE factortrail.chart_predictions",
		"disable trigger": "ALTER TABLE factortrail.chart_predictions DISABLE TRIGGER chart_predictions_append_only",
		"disable all":     "ALTER TABLE factortrail.chart_predictions DISABLE TRIGGER ALL",
		"drop trigger":    "DROP TRIGGER chart_predictions_append_only ON factortrail.chart_predictions",
	} {
		if _, err := conn.Exec(ctx, sql); err == nil {
			t.Errorf("serve role %s succeeded", name)
		}
	}
	var n int
	if err := conn.QueryRow(ctx, "SELECT count(*) FROM factortrail.chart_predictions").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after refused statements = %d, %v; want 1", n, err)
	}
	if _, err := conn.Exec(ctx, "RESET ROLE"); err != nil {
		t.Fatal(err)
	}

	// The owner exception, stated by the docs: it can disable the trigger. The
	// transaction is rolled back, so the schema is unchanged.
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, "ALTER TABLE factortrail.chart_predictions DISABLE TRIGGER chart_predictions_append_only"); err != nil {
		t.Fatalf("owner could not disable the trigger: %v", err)
	}
	if _, err := tx.Exec(ctx, "DELETE FROM factortrail.chart_predictions"); err != nil {
		t.Errorf("owner delete with the trigger disabled: %v; the docs say the owner can lift the guarantee", err)
	}
}

func livePrediction(t *testing.T) Prediction {
	t.Helper()
	return Prediction{
		Mode: ModeLive, Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h",
		// The next full hour: still open whenever the test runs.
		TargetBarOpenAt: time.Now().UTC().Truncate(time.Hour).Add(time.Hour), Kind: KindCloseAbove,
		Level: "150000000.50", Probability: "0.62",
	}
}

func TestLiveIsStampedByTheServerClockAndCutoffEqualsIt(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	before := time.Now()
	row, err := s.Insert(ctx, livePrediction(t))
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now()
	if row.CreatedAt.Before(before.Add(-time.Minute)) || row.CreatedAt.After(after.Add(time.Minute)) {
		t.Errorf("created_at %v is not near now (%v..%v)", row.CreatedAt, before, after)
	}
	if !row.CutoffAt.Equal(row.CreatedAt) {
		t.Errorf("live cutoff_at %v != created_at %v", row.CutoffAt, row.CreatedAt)
	}
	// A client-supplied created_at and cutoff_at are overwritten.
	var created, cutoff time.Time
	err = s.pool.QueryRow(ctx, `INSERT INTO factortrail.chart_predictions
		(created_at, mode, author, symbol, tf, cutoff_at, target_bar_open_at, kind, level, probability)
		VALUES ('2000-01-01T00:00:00Z', 'live', 'a', 'UPBIT:BTCKRW', '1h', '2000-01-01T00:00:00Z', $1, 'close_above', 1, 0.5)
		RETURNING created_at, cutoff_at`, livePrediction(t).TargetBarOpenAt).Scan(&created, &cutoff)
	if err != nil {
		t.Fatal(err)
	}
	if created.Year() < 2026 || !cutoff.Equal(created) {
		t.Errorf("client-supplied created_at survived: created=%v cutoff=%v", created, cutoff)
	}
}

func TestLiveAfterTargetCloseIsRejectedByTheDatabase(t *testing.T) {
	s := migrated(t)
	p := livePrediction(t)
	p.TargetBarOpenAt = p.TargetBarOpenAt.Add(-4 * time.Hour) // closed two hours ago
	_, err := s.Insert(context.Background(), p)
	var rej *Rejected
	if !errors.As(err, &rej) || rej.Constraint != "chart_predictions_live_timing" {
		t.Fatalf("err = %v, want Rejected live_timing", err)
	}
}

func TestBlindTimingIsEnforcedByTheDatabase(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	open := time.Now().UTC().Truncate(time.Hour).Add(-5 * time.Hour)
	ok := Prediction{
		Mode: ModeBlind, Author: "claude", Symbol: "BINANCE:BTCUSDT", TF: "1h",
		CutoffAt: open.Add(-time.Minute), TargetBarOpenAt: open, Kind: KindTouchBelow,
		Level: "90000", Probability: "0.4",
	}
	if _, err := s.Insert(ctx, ok); err != nil {
		t.Fatalf("valid blind refused: %v", err)
	}
	// Cutoff after the target open: refused by Validate, and by the table when
	// the same row is written raw.
	if _, err := s.Insert(ctx, withCutoff(ok, open.Add(time.Second))); !errors.Is(err, ErrInvalid) {
		t.Errorf("Insert err = %v, want ErrInvalid", err)
	}
	raw := `INSERT INTO factortrail.chart_predictions
		(mode, author, symbol, tf, cutoff_at, target_bar_open_at, kind, level, probability)
		VALUES ('blind', 'a', 'BINANCE:BTCUSDT', '1h', $1, $2, 'close_above', 1, 0.5)`
	futureOpen := time.Now().UTC().Truncate(time.Hour).Add(3 * time.Hour)
	for name, c := range map[string][2]time.Time{
		"after target open": {open.Add(time.Second), open},
		// Before its target open, but not yet in the past: only cutoff < created_at fails.
		"in the future": {time.Now().UTC().Add(time.Hour).Truncate(time.Second), futureOpen},
	} {
		cutoff, target := c[0], c[1]
		_, err := s.pool.Exec(ctx, raw, cutoff, target)
		if err == nil || !strings.Contains(err.Error(), "chart_predictions_blind_timing") {
			t.Errorf("raw insert with cutoff %s: err = %v, want blind_timing", name, err)
		}
	}
	// A future cutoff through Insert is a database refusal, not a Validate one.
	future := time.Now().UTC().Truncate(time.Hour).Add(time.Hour)
	p := withCutoff(ok, future)
	p.TargetBarOpenAt = future.Add(time.Hour)
	var rej *Rejected
	if _, err := s.Insert(ctx, p); !errors.As(err, &rej) || rej.Constraint != "chart_predictions_blind_timing" {
		t.Errorf("future cutoff: err = %v, want Rejected blind_timing", err)
	}
}

func withCutoff(p Prediction, c time.Time) Prediction { p.CutoffAt = c; return p }

func TestUnalignedTargetIsRejectedByTheDatabase(t *testing.T) {
	s := migrated(t)
	_, err := s.pool.Exec(context.Background(), `INSERT INTO factortrail.chart_predictions
		(mode, author, symbol, tf, cutoff_at, target_bar_open_at, kind, level, probability)
		VALUES ('live', 'a', 'UPBIT:BTCKRW', '4h', now(), $1, 'close_above', 1, 0.5)`,
		time.Now().UTC().Truncate(4*time.Hour).Add(time.Hour))
	if err == nil || !strings.Contains(err.Error(), "chart_predictions_target_aligned") {
		t.Fatalf("err = %v, want target_aligned", err)
	}
}

func TestDecimalsAndFieldsRoundTripExactly(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	for _, tc := range []struct{ level, prob string }{
		{"150000000.50", "0.62"},
		{"0.00000001", "0"},
		{"123456789012345678.123456789", "1"},
		{"90000", "0.350"},
	} {
		p := livePrediction(t)
		p.Level, p.Probability = tc.level, tc.prob
		p.Invalidation, p.Rationale = "close below 149M", "근거: 4h 피벗 위"
		p.Context = []byte(`{"pivots":["150000000.50"],"n":2}`)
		row, err := s.Insert(ctx, p)
		if err != nil {
			t.Fatalf("%s: %v", tc.level, err)
		}
		if row.Level != tc.level || row.Probability != tc.prob {
			t.Errorf("stored level/probability = %q/%q, want %q/%q", row.Level, row.Probability, tc.level, tc.prob)
		}
		if row.Invalidation == nil || *row.Invalidation != p.Invalidation || row.Rationale == nil || *row.Rationale != p.Rationale {
			t.Errorf("text fields did not round-trip: %+v", row)
		}
		if !strings.Contains(string(row.Context), `"150000000.50"`) {
			t.Errorf("context = %s", row.Context)
		}
	}
	rows, err := s.List(ctx, Filter{})
	if err != nil || len(rows) != 4 {
		t.Fatalf("List = %d rows, %v", len(rows), err)
	}
}

func TestListFiltersAndOrdersNewestFirst(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	mk := func(symbol, author string) Row {
		p := livePrediction(t)
		p.Symbol, p.Author = symbol, author
		r, err := s.Insert(ctx, p)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	a := mk("UPBIT:BTCKRW", "claude")
	b := mk("BINANCE:BTCUSDT", "claude")
	c := mk("UPBIT:BTCKRW", "robin")

	all, err := s.List(ctx, Filter{})
	if err != nil || len(all) != 3 || all[0].ID != c.ID || all[1].ID != b.ID || all[2].ID != a.ID {
		t.Fatalf("order = %v, %v; want newest first %d,%d,%d", ids(all), err, c.ID, b.ID, a.ID)
	}
	if got, _ := s.List(ctx, Filter{Symbol: "UPBIT:BTCKRW"}); len(got) != 2 {
		t.Errorf("symbol filter = %v", ids(got))
	}
	if got, _ := s.List(ctx, Filter{Author: "robin"}); len(got) != 1 || got[0].ID != c.ID {
		t.Errorf("author filter = %v", ids(got))
	}
	if got, _ := s.List(ctx, Filter{Mode: ModeBlind}); len(got) != 0 {
		t.Errorf("mode filter = %v", ids(got))
	}
	if got, _ := s.List(ctx, Filter{Limit: 2}); len(got) != 2 {
		t.Errorf("limit = %v", ids(got))
	}
	from, to := b.CreatedAt, c.CreatedAt
	if got, _ := s.List(ctx, Filter{From: &from, To: &to}); len(got) != 1 || got[0].ID != b.ID {
		t.Errorf("from/to (from inclusive, to exclusive) = %v, want [%d]", ids(got), b.ID)
	}
}

func ids(rows []Row) []int64 {
	out := make([]int64, len(rows))
	for i, r := range rows {
		out[i] = r.ID
	}
	return out
}

func TestLateStockInsertRollsBack(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	// Pin the database stamp inside the old 24-hour window on a past date.
	_, err := s.pool.Exec(ctx, `CREATE OR REPLACE FUNCTION factortrail.chart_predictions_stamp() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			NEW.created_at := NEW.target_bar_open_at + interval '6 hours 30 minutes';
			NEW.cutoff_at := NEW.created_at;
			RETURN NEW;
		END
		$$`)
	if err != nil {
		t.Fatal(err)
	}
	p := livePrediction(t)
	p.Symbol, p.TF = "KRX:005930", "1d"
	p.TargetBarOpenAt = time.Date(2026, 12, 29, 0, 0, 0, 0, time.UTC)
	var rej *Rejected
	if _, err := s.Insert(ctx, p); !errors.As(err, &rej) || rej.Constraint != "chart_predictions_live_timing" {
		t.Fatalf("late insert: %v", err)
	}
	if rows, err := s.List(ctx, Filter{}); err != nil || len(rows) != 0 {
		t.Fatalf("after rollback: rows=%v err=%v", rows, err)
	}
}
