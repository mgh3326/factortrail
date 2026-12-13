package predictions

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func dbPlan(published time.Time) TradePlan {
	p := goodPlan()
	p.Symbol, p.TF = "BINANCE:BTCUSDT", "1h"
	p.PublishedAt, p.ExpiresAt = published, published.Add(24*time.Hour)
	p.Context = json.RawMessage(`{"version":1,"volume":{"unavailable":"bars_unavailable"}}`)
	return p
}

func TestPlanRecordModeIsComputedByTheDatabase(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	now := time.Now().UTC()
	live, err := s.InsertPlan(ctx, dbPlan(now.Add(-time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if live.RecordMode != RecordLive {
		t.Errorf("plan published a minute ago = %s, want live", live.RecordMode)
	}
	if d := time.Since(live.CreatedAt); d < 0 || d > time.Minute {
		t.Errorf("created_at = %v, want the server clock", live.CreatedAt)
	}
	retro, err := s.InsertPlan(ctx, dbPlan(now.Add(-6*time.Minute)))
	if err != nil {
		t.Fatal(err)
	}
	if retro.RecordMode != RecordRetro {
		t.Errorf("plan published six minutes ago = %s, want retro", retro.RecordMode)
	}
	old, err := s.InsertPlan(ctx, dbPlan(now.Add(-72*time.Hour)))
	if err != nil || old.RecordMode != RecordRetro {
		t.Fatalf("old plan = %+v, %v", old, err)
	}
	// a client cannot set the mode: the column is not in the insert, and the
	// table refuses a row whose mode disagrees with its times
	_, err = s.pool.Exec(ctx, `INSERT INTO factortrail.trade_plans
		(author_kind, author, symbol, tf, side, published_at, entry_low, entry_high, entry_rule, stop, targets, partial, expires_at, context, record_mode)
		VALUES ('rule','x','BINANCE:BTCUSDT','1h','long', now() - interval '3 days', 100, 110, 'touch', 90, '{120}', 'none', now() + interval '1 day', '{}', 'live')`)
	if err != nil {
		t.Fatalf("the stamp trigger should overwrite a supplied mode, got %v", err)
	}
	var mode string
	if err := s.pool.QueryRow(ctx, `SELECT record_mode FROM factortrail.trade_plans ORDER BY id DESC LIMIT 1`).Scan(&mode); err != nil || mode != RecordRetro {
		t.Errorf("supplied live mode stored as %q (%v), want retro", mode, err)
	}
}

func TestPlanRoundTripKeepsDecimalsTargetsAndContext(t *testing.T) {
	s := migrated(t)
	p := dbPlan(time.Now().UTC())
	p.SourceRef, p.Rationale = "https://example.test/p/1", "0.618-0.786 되돌림"
	p.EntryLow, p.EntryHigh, p.Stop, p.Targets = "57157.25", "58748.73", "56000.00", []string{"62000.5", "65000"}
	row, err := s.InsertPlan(t.Context(), p)
	if err != nil {
		t.Fatal(err)
	}
	if row.EntryLow != "57157.25" || row.EntryHigh != "58748.73" || row.Stop != "56000.00" || len(row.Targets) != 2 || row.Targets[0] != "62000.5" || row.Targets[1] != "65000" {
		t.Errorf("row = %+v", row)
	}
	if row.SourceRef == nil || *row.SourceRef != p.SourceRef || row.Rationale == nil || !strings.Contains(string(row.Context), "bars_unavailable") {
		t.Errorf("row = %+v", row)
	}
	rows, err := s.ListPlans(t.Context(), PlanFilter{AuthorKind: AuthorAnalyst, RecordMode: RecordLive, Symbol: "BINANCE:BTCUSDT"})
	if err != nil || len(rows) != 1 || rows[0].ID != row.ID {
		t.Fatalf("list = %+v, %v", rows, err)
	}
	if none, err := s.ListPlans(t.Context(), PlanFilter{RecordMode: RecordRetro}); err != nil || len(none) != 0 {
		t.Errorf("retro list = %+v, %v", none, err)
	}
}

func TestPlanTableRefusesAClientThatSkipsTheGoChecks(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	insert := func(side, stop, targets, published string) error {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_plans
			(author_kind, author, symbol, tf, side, published_at, entry_low, entry_high, entry_rule, stop, targets, partial, expires_at, context)
			VALUES ('rule','x','BINANCE:BTCUSDT','1h','`+side+`', `+published+`, 100, 110, 'touch', `+stop+`, '`+targets+`', 'none', now() + interval '1 day', '{}')`)
		return err
	}
	for name, tc := range map[string]struct{ side, stop, targets, published, constraint string }{
		"long stop in the zone":   {"long", "105", "{120}", "now()", "trade_plans_geometry"},
		"long targets fall":       {"long", "90", "{130,120}", "now()", "trade_plans_geometry"},
		"short stop below":        {"short", "90", "{80}", "now()", "trade_plans_geometry"},
		"first target in zone":    {"long", "90", "{105}", "now()", "trade_plans_geometry"},
		"four targets":            {"long", "90", "{120,130,140,150}", "now()", "trade_plans_target_count"},
		"no target":               {"long", "90", "{}", "now()", "trade_plans_target_count"},
		"a 2-D array":             {"long", "90", "{{120,130}}", "now()", "trade_plans_target_count"},
		"a NULL target":           {"long", "90", "{120,NULL}", "now()", "trade_plans_target_count"},
		"published in the future": {"long", "90", "{120}", "now() + interval '1 hour'", "trade_plans_published_not_future"},
	} {
		err := insert(tc.side, tc.stop, tc.targets, tc.published)
		if err == nil || !strings.Contains(err.Error(), tc.constraint) {
			t.Errorf("%s: err = %v, want %s", name, err, tc.constraint)
		}
	}
	if err := insert("long", "90", "{120,130,140}", "now()"); err != nil {
		t.Errorf("a valid long: %v", err)
	}
	if err := insert("short", "120", "{90,80}", "now()"); err != nil {
		t.Errorf("a valid short: %v", err)
	}
	// through the store a refusal is a *Rejected naming the constraint
	p := dbPlan(time.Now().UTC().Add(10 * time.Minute)) // Validate allows it, the table does not
	_, err := s.InsertPlan(ctx, p)
	var rejected *Rejected
	if !errors.As(err, &rejected) || rejected.Constraint != "trade_plans_published_not_future" {
		t.Errorf("err = %v, want Rejected(trade_plans_published_not_future)", err)
	}
}

func TestPlanTableIsAppendOnly(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	if _, err := s.InsertPlan(ctx, dbPlan(time.Now().UTC())); err != nil {
		t.Fatal(err)
	}
	for name, sql := range map[string]string{
		"update":   "UPDATE factortrail.trade_plans SET stop = 1",
		"delete":   "DELETE FROM factortrail.trade_plans",
		"truncate": "TRUNCATE factortrail.trade_plans",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: err = %v, want the append-only refusal", name, err)
		}
	}
}

func TestPlanLadderRoundTripAndPlansWithoutOneKeepNullColumns(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	p := dbPlan(time.Now().UTC())
	p.EntryLow, p.EntryHigh, p.Stop, p.Targets = "57157.25", "58748.73", "56000.00", []string{"62000.5"}
	p.Ladder = []LadderLevel{{"58748.73", "0.25"}, {"57953.000", "0.25"}, {"57157.25", "0.5"}}
	row, err := s.InsertPlan(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if len(row.Ladder) != 3 || row.Ladder[0] != (LadderLevel{"58748.73", "0.25"}) || row.Ladder[1] != (LadderLevel{"57953.000", "0.25"}) || row.Ladder[2] != (LadderLevel{"57157.25", "0.5"}) {
		t.Errorf("ladder = %+v, want the decimals and the order as written", row.Ladder)
	}
	plain, err := s.InsertPlan(ctx, dbPlan(time.Now().UTC()))
	if err != nil || len(plain.Ladder) != 0 {
		t.Fatalf("plan without a ladder = %+v, %v", plain, err)
	}
	var nulls int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM factortrail.trade_plans WHERE id = $1 AND ladder_prices IS NULL AND ladder_weights IS NULL`, plain.ID).Scan(&nulls); err != nil || nulls != 1 {
		t.Errorf("a plan without a ladder must keep both columns NULL: %d, %v", nulls, err)
	}
	rows, err := s.ListPlans(ctx, PlanFilter{})
	if err != nil || len(rows) != 2 || len(rows[0].Ladder) != 0 || len(rows[1].Ladder) != 3 {
		t.Fatalf("list = %+v, %v", rows, err)
	}
	// the new columns are as append-only as the rest
	if _, err := s.pool.Exec(ctx, "UPDATE factortrail.trade_plans SET ladder_weights = '{1}'"); err == nil || !strings.Contains(err.Error(), "append-only") {
		t.Errorf("update of the ladder: %v, want the append-only refusal", err)
	}
}

func TestPlanTableRefusesABrokenLadder(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	insert := func(rule, prices, weights string) error {
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_plans
			(author_kind, author, symbol, tf, side, published_at, entry_low, entry_high, entry_rule, stop, targets, partial, expires_at, context, ladder_prices, ladder_weights)
			VALUES ('rule','x','BINANCE:BTCUSDT','1h','long', now(), 100, 110, '`+rule+`', 90, '{120}', 'none', now() + interval '1 day', '{}', `+prices+`, `+weights+`)`)
		return err
	}
	for name, tc := range map[string]struct{ rule, prices, weights string }{
		"weights below one":      {"touch", "'{110,105,100}'", "'{0.25,0.25,0.4}'"},
		"weights above one":      {"touch", "'{110,100}'", "'{0.6,0.6}'"},
		"price above the zone":   {"touch", "'{111,100}'", "'{0.5,0.5}'"},
		"price below the zone":   {"touch", "'{110,99}'", "'{0.5,0.5}'"},
		"duplicate price":        {"touch", "'{105,105}'", "'{0.5,0.5}'"},
		"zero weight":            {"touch", "'{110,100}'", "'{0,1}'"},
		"negative weight":        {"touch", "'{110,100}'", "'{-0.5,1.5}'"},
		"lengths differ":         {"touch", "'{110,105,100}'", "'{0.5,0.5}'"},
		"six levels":             {"touch", "'{110,108,106,104,102,100}'", "'{0.2,0.2,0.2,0.2,0.1,0.1}'"},
		"empty":                  {"touch", "'{}'", "'{}'"},
		"a NULL price":           {"touch", "'{110,NULL}'", "'{0.5,0.5}'"},
		"a 2-D array":            {"touch", "'{{110,100}}'", "'{{0.5,0.5}}'"},
		"prices without weights": {"touch", "'{110}'", "NULL"},
		"weights without prices": {"touch", "NULL", "'{1}'"},
		"close_back":             {"close_back", "'{110}'", "'{1}'"},
	} {
		err := insert(tc.rule, tc.prices, tc.weights)
		if err == nil || !strings.Contains(err.Error(), "trade_plans_ladder") {
			t.Errorf("%s: err = %v, want trade_plans_ladder", name, err)
		}
	}
	if err := insert("touch", "'{110,105.5,100}'", "'{0.25,0.25,0.5}'"); err != nil {
		t.Errorf("a valid ladder: %v", err)
	}
	if err := insert("close_back", "NULL", "NULL"); err != nil {
		t.Errorf("close_back without a ladder: %v", err)
	}
	// through the store a refusal is a *Rejected naming the constraint
	p := dbPlan(time.Now().UTC())
	p.EntryLow, p.EntryHigh, p.Stop, p.Targets = "100", "110", "90", []string{"120"}
	p.Ladder = []LadderLevel{{"110", "0.5"}, {"100", "0.5"}}
	if _, err := s.InsertPlan(ctx, p); err != nil {
		t.Fatalf("valid ladder through the store: %v", err)
	}
}

// 0004 is additive: a plan stored by the migrations before it, without the
// ladder columns, reads back as a plan without a ladder.
func TestLadderMigrationKeepsAPlanStoredBeforeIt(t *testing.T) {
	s := newTestStore(t)
	ctx := t.Context()
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var ladder Migration
	for _, m := range all {
		if strings.HasSuffix(m.Version, "trade_plan_ladder") {
			ladder = m
			continue
		}
		if ladder.Version != "" {
			break
		}
		if _, err := s.pool.Exec(ctx, m.SQL); err != nil {
			t.Fatalf("%s: %v", m.Version, err)
		}
	}
	if ladder.Version == "" {
		t.Fatal("no trade_plan_ladder migration")
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_plans
		(author_kind, author, symbol, tf, side, published_at, entry_low, entry_high, entry_rule, stop, targets, partial, expires_at, context)
		VALUES ('rule','old','BINANCE:BTCUSDT','1h','long', now(), 100, 110, 'close_back', 90, '{120}', 'none', now() + interval '1 day', '{}')`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, ladder.SQL); err != nil {
		t.Fatalf("applying 0004 over a stored plan: %v", err)
	}
	rows, err := s.ListPlans(ctx, PlanFilter{})
	if err != nil || len(rows) != 1 || rows[0].Author != "old" || len(rows[0].Ladder) != 0 || rows[0].EntryRule != RuleCloseBack {
		t.Fatalf("plan after 0004 = %+v, %v", rows, err)
	}
}

// The serve role holds SELECT and INSERT on the table and nothing else (docs/service.md);
// the ladder CHECK runs for it too.
func TestServeRoleInsertsAndReadsALadderPlan(t *testing.T) {
	s := migrated(t)
	ctx := t.Context()
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		t.Fatal(err)
	}
	role := "ft_serve_" + hex.EncodeToString(buf)
	for _, sql := range []string{
		"CREATE ROLE " + role + " NOLOGIN",
		"GRANT USAGE ON SCHEMA factortrail TO " + role,
		"GRANT SELECT, INSERT ON factortrail.trade_plans TO " + role,
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA factortrail TO " + role,
	} {
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	t.Cleanup(func() {
		_, _ = s.pool.Exec(ctx, "DROP OWNED BY "+role)
		_, _ = s.pool.Exec(ctx, "DROP ROLE IF EXISTS "+role)
	})
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "SET ROLE "+role); err != nil {
		t.Fatal(err)
	}
	defer conn.Exec(ctx, "RESET ROLE") //nolint:errcheck
	insert := func(weights string) error {
		_, err := conn.Exec(ctx, `INSERT INTO factortrail.trade_plans
			(author_kind, author, symbol, tf, side, published_at, entry_low, entry_high, entry_rule, stop, targets, partial, expires_at, context, ladder_prices, ladder_weights)
			VALUES ('rule','x','BINANCE:BTCUSDT','1h','long', now(), 100, 110, 'touch', 90, '{120}', 'none', now() + interval '1 day', '{}', '{110,105,100}', '`+weights+`')`)
		return err
	}
	if err := insert("{0.25,0.25,0.5}"); err != nil {
		t.Fatalf("serve role inserting a ladder plan: %v", err)
	}
	if err := insert("{0.25,0.25,0.4}"); err == nil || !strings.Contains(err.Error(), "trade_plans_ladder") {
		t.Errorf("serve role inserting a broken ladder: %v", err)
	}
	var prices string
	if err := conn.QueryRow(ctx, "SELECT ladder_prices::text FROM factortrail.trade_plans").Scan(&prices); err != nil || prices != "{110,105,100}" {
		t.Errorf("serve role reading the ladder = %q, %v", prices, err)
	}
}
