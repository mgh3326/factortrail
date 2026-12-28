package predictions

import (
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"
)

func validBlind() Prediction {
	open := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	return Prediction{
		Mode: ModeBlind, Author: "claude", Symbol: "UPBIT:BTCKRW", TF: "1h",
		CutoffAt: open.Add(-time.Minute), TargetBarOpenAt: open, Kind: KindCloseAbove,
		Level: "150000000.50", Probability: "0.62",
	}
}

func TestValidateRefusesWhatTheSchemaWouldRefuse(t *testing.T) {
	if err := validBlind().Validate(); err != nil {
		t.Fatalf("valid blind prediction refused: %v", err)
	}
	live := validBlind()
	live.Mode, live.CutoffAt = ModeLive, time.Time{}
	if err := live.Validate(); err != nil {
		t.Fatalf("valid live prediction refused: %v", err)
	}
	cases := map[string]func(*Prediction){
		"mode":              func(p *Prediction) { p.Mode = "paper" },
		"empty author":      func(p *Prediction) { p.Author = " " },
		"symbol shape":      func(p *Prediction) { p.Symbol = "btckrw" },
		"tf":                func(p *Prediction) { p.TF = "5m" },
		"kind":              func(p *Prediction) { p.Kind = "close_near" },
		"unaligned 1h":      func(p *Prediction) { p.TargetBarOpenAt = p.TargetBarOpenAt.Add(time.Minute) },
		"unaligned 4h":      func(p *Prediction) { p.TF = "4h"; p.TargetBarOpenAt = p.TargetBarOpenAt.Add(-time.Hour) },
		"fractional second": func(p *Prediction) { p.TargetBarOpenAt = p.TargetBarOpenAt.Add(time.Millisecond) },
		"cutoff after open": func(p *Prediction) { p.CutoffAt = p.TargetBarOpenAt.Add(time.Second) },
		"blind no cutoff":   func(p *Prediction) { p.CutoffAt = time.Time{} },
		"live with cutoff":  func(p *Prediction) { p.Mode = ModeLive },
		"level zero":        func(p *Prediction) { p.Level = "0" },
		"level float form":  func(p *Prediction) { p.Level = "1e3" },
		"level negative":    func(p *Prediction) { p.Level = "-5" },
		"probability > 1":   func(p *Prediction) { p.Probability = "1.01" },
		"probability sign":  func(p *Prediction) { p.Probability = "-0.1" },
		"rationale size":    func(p *Prediction) { p.Rationale = strings.Repeat("x", MaxRationale+1) },
		"context not obj":   func(p *Prediction) { p.Context = []byte(`[1]`) },
		"context not json":  func(p *Prediction) { p.Context = []byte(`{`) },
	}
	for name, mutate := range cases {
		p := validBlind()
		mutate(&p)
		if err := p.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
}

func TestValidateAcceptsEveryTimeframeOpen(t *testing.T) {
	for tf, step := range Timeframes {
		p := validBlind()
		p.TF = tf
		p.TargetBarOpenAt = time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
		p.CutoffAt = p.TargetBarOpenAt.Add(-step)
		if err := p.Validate(); err != nil {
			t.Errorf("%s: %v", tf, err)
		}
	}
}

func TestFilterValidate(t *testing.T) {
	now := time.Now()
	later := now.Add(time.Hour)
	for name, f := range map[string]Filter{
		"mode": {Mode: "x"}, "symbol": {Symbol: "x"}, "limit": {Limit: MaxListLimit + 1}, "range": {From: &later, To: &now},
	} {
		if err := f.Validate(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: err = %v, want ErrInvalid", name, err)
		}
	}
	if err := (Filter{Mode: ModeLive, Symbol: "UPBIT:BTCKRW", Limit: MaxListLimit, From: &now, To: &later}).Validate(); err != nil {
		t.Errorf("valid filter refused: %v", err)
	}
}

func TestDSNUsesTheBoardRules(t *testing.T) {
	for _, bad := range []string{"", "mysql://u@h/d", "postgres://h/d", "postgres://u@/d", "postgres://u@h", "postgres://u@h/d?host=other", "postgres://u@h/d?options=-c%20x", "postgres://u@h/d#f"} {
		if err := ValidateDSN(bad); err == nil {
			t.Errorf("%q accepted", bad)
		} else if strings.Contains(err.Error(), bad) && bad != "" {
			t.Errorf("error repeats the DSN: %v", err)
		}
	}
	for _, good := range []string{"postgres://u:p@h:5432/d", "postgresql://u@h/d?sslmode=verify-full"} {
		if err := ValidateDSN(good); err != nil {
			t.Errorf("%q refused: %v", good, err)
		}
	}
}

func TestCupPracticeMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, m := range all {
		if m.Version == "0007_chart_practice_cup_handle" {
			sql = m.SQL
		}
	}
	if sql == "" {
		t.Fatal("0007_chart_practice_cup_handle migration missing")
	}
	for _, want := range []string{
		"CREATE TABLE factortrail.chart_practice_cup_handle",
		"cup_left_at timestamptz NOT NULL", "cup_left numeric NOT NULL",
		"cup_bottom_at timestamptz NOT NULL", "cup_bottom numeric NOT NULL",
		"cup_right_at timestamptz NOT NULL", "cup_right numeric NOT NULL",
		"cup_handle_at timestamptz NOT NULL", "cup_handle numeric NOT NULL",
		"'cup_handle'", "factortrail.chart_practice_id_seq",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0007 migration lacks %q", want)
		}
	}
	if strings.Contains(sql, "ALTER TABLE factortrail.chart_practice\n") || strings.Contains(sql, "DROP ") {
		t.Error("0007 migration mutates legacy practice storage")
	}
}

func TestTopDownPracticeMigrationIsEmbedded(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, m := range all {
		if m.Version == "0015_chart_practice_top_down" {
			sql = m.SQL
		}
	}
	if sql == "" {
		t.Fatal("0015_chart_practice_top_down migration missing")
	}
	for _, want := range []string{
		"CREATE TABLE factortrail.chart_practice_top_down",
		"htf_trend text NOT NULL CHECK (htf_trend IN ('up', 'down', 'range'))",
		"zone_start_at timestamptz NOT NULL", "trigger_at timestamptz NOT NULL",
		"evidence text[] NOT NULL", "'htf_trend_agrees'", "'pattern'", "'other'",
		"target2 numeric", "chart_practice_append_only",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("0015 migration lacks %q", want)
		}
	}
	if strings.Contains(sql, "ALTER TABLE factortrail.chart_practice\n") {
		t.Error("0015 migration mutates legacy practice storage")
	}
}

func TestMigrationsAreOrderedAndStayInTheirSchema(t *testing.T) {
	all, err := Migrations()
	if err != nil || len(all) == 0 {
		t.Fatalf("Migrations() = %d, %v", len(all), err)
	}
	for i := 1; i < len(all); i++ {
		if all[i-1].Version >= all[i].Version {
			t.Errorf("not ordered: %s before %s", all[i-1].Version, all[i].Version)
		}
	}
	forbidden := regexp.MustCompile(`(?i)\b(CREATE\s+(ROLE|USER|SCHEMA|EXTENSION)|ALTER\s+(ROLE|USER)|DROP\s+(ROLE|SCHEMA)|GRANT|REVOKE|SET\s+search_path)\b`)
	// Every relation or function created is in the factortrail schema.
	created := regexp.MustCompile(`(?i)\bCREATE\s+(?:UNIQUE\s+)?(?:TABLE|INDEX|FUNCTION|TRIGGER)\s+(?:IF\s+NOT\s+EXISTS\s+)?(\S+)`)
	comments := regexp.MustCompile(`--[^\n]*`)
	bodies := regexp.MustCompile(`(?s)\$\$.*?\$\$`)
	for _, m := range all {
		code := bodies.ReplaceAllString(comments.ReplaceAllString(m.SQL, ""), "$$$$")
		if loc := forbidden.FindString(code); loc != "" {
			t.Errorf("%s contains %q", m.Version, loc)
		}
		for _, c := range created.FindAllStringSubmatch(code, -1) {
			if strings.Contains(c[0], "INDEX") || strings.Contains(c[0], "TRIGGER") {
				continue // named after the table; the ON clause is checked below
			}
			if !strings.HasPrefix(c[1], "factortrail.") {
				t.Errorf("%s creates %q outside the factortrail schema", m.Version, c[1])
			}
		}
		for _, on := range regexp.MustCompile(`(?i)\bON\s+(\S+)`).FindAllStringSubmatch(code, -1) {
			if !strings.HasPrefix(on[1], "factortrail.") {
				t.Errorf("%s refers to %q outside the factortrail schema", m.Version, on[1])
			}
		}
	}
}

func TestRRRecordMigrationKeepsLegacyRowsOwnerlessAndAddsScopedFields(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var sql string
	for _, migration := range all {
		if migration.Version == "0009_practice_rr_preferences" {
			sql = migration.SQL
		}
	}
	for _, want := range []string{
		"ADD COLUMN owner_email text", "ADD COLUMN rr_side text", "ADD COLUMN rr_entry numeric",
		"ADD COLUMN rr_stop numeric", "ADD COLUMN rr_target numeric", "factortrail.rr_record_preferences",
		"risk_percent numeric NOT NULL DEFAULT 1", "account_value numeric",
	} {
		if !strings.Contains(sql, want) {
			t.Errorf("migration missing %q", want)
		}
	}
	if strings.Contains(strings.ToUpper(sql), "UPDATE FACTORTRAIL.CHART_PRACTICE") {
		t.Fatal("migration must leave legacy rows unattributed")
	}
}

func TestDoublePracticeMigrationKeepsLegacyTableIsolated(t *testing.T) {
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version != "0010_chart_practice_double" {
			continue
		}
		for _, expected := range []string{
			"CREATE TABLE factortrail.chart_practice_double (",
			"nextval('factortrail.chart_practice_id_seq'::regclass)",
			"ALTER TABLE factortrail.chart_practice_double ENABLE ALWAYS TRIGGER chart_practice_append_only",
		} {
			if !strings.Contains(m.SQL, expected) {
				t.Errorf("double migration missing %q", expected)
			}
		}
		if strings.Contains(m.SQL, "ALTER TABLE factortrail.chart_practice\n") {
			t.Error("double migration changes the legacy practice table")
		}
		return
	}
	t.Fatal("missing double practice migration")
}

func TestLiveStockTiming(t *testing.T) {
	for _, tc := range []struct {
		symbol, day, closeUTC string
	}{
		{"KRX:005930", "2026-12-29", "06:30"},
		{"KRX:0167A0", "2026-11-19", "07:30"},
		{"NASDAQ:NVDA", "2026-11-27", "18:00"},
	} {
		t.Run(tc.symbol, func(t *testing.T) {
			p := validBlind()
			p.Mode, p.Symbol, p.TF, p.CutoffAt = ModeLive, tc.symbol, "1d", time.Time{}
			p.TargetBarOpenAt, _ = time.Parse(time.DateOnly, tc.day)
			if err := p.Validate(); err != nil || !p.liveStock() {
				t.Fatalf("invalid live stock: %v", err)
			}
			closeAt, _ := time.Parse(time.RFC3339, tc.day+"T"+tc.closeUTC+":00Z")
			if err := p.checkStockTiming(closeAt.Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			var rej *Rejected
			if err := p.checkStockTiming(closeAt); !errors.As(err, &rej) || rej.Constraint != "chart_predictions_live_timing" {
				t.Fatalf("at close: %v", err)
			}
			p.Mode = ModeBlind
			if p.liveStock() {
				t.Fatal("blind stock entered live check")
			}
		})
	}
	p := validBlind()
	p.Mode = ModeLive
	if p.liveStock() {
		t.Fatal("crypto entered stock timing check")
	}
}
