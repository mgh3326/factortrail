package predictions

import (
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
