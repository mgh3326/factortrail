package boarddata

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestPostgresPoolSettings(t *testing.T) {
	cfg, err := postgresConfig("postgres://reader:synthetic@db.example.test/board?sslmode=require")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MaxConns != 4 || cfg.MinConns != 0 || cfg.MinIdleConns != 0 {
		t.Fatal("pool must be bounded and open connections on demand")
	}
	conn := cfg.ConnConfig
	if conn.ConnectTimeout != operationTimeout || conn.DefaultQueryExecMode != pgx.QueryExecModeExec {
		t.Fatal("unexpected PostgreSQL execution settings")
	}
	for key, want := range map[string]string{
		"default_transaction_read_only": "on",
		"statement_timeout":             "1500",
		"search_path":                   "pg_catalog",
	} {
		if conn.RuntimeParams[key] != want {
			t.Errorf("unexpected PostgreSQL startup parameter %s", key)
		}
	}
}

func TestLiveRSIQueriesMatchResearchCandleSchemas(t *testing.T) {
	for name, query := range map[string]string{"KR": krSessionMinutesQuery, "US": usSessionMinutesQuery} {
		if !strings.Contains(query, "venue, close::double precision, retrieved_at") || !strings.Contains(query, "ORDER BY venue, time_utc") {
			t.Errorf("%s query missing venue or receipt timestamp: %s", name, query)
		}
		if strings.Contains(query, "exchange") {
			t.Errorf("%s query references a non-schema exchange column: %s", name, query)
		}
	}
	if !strings.Contains(usSessionMinutesQuery, "session_date = $2") {
		t.Fatalf("US query must use indexed session_date: %s", usSessionMinutesQuery)
	}
}

func TestUSListingVenueQueryUsesActiveUniverse(t *testing.T) {
	if !strings.Contains(usListingVenueQuery, "public.us_symbol_universe") ||
		!strings.Contains(usListingVenueQuery, "exchange FROM") ||
		!strings.Contains(usListingVenueQuery, "symbol = $1") ||
		!strings.Contains(usListingVenueQuery, "is_active IS TRUE") {
		t.Fatalf("US listing venue query does not resolve one active exchange: %s", usListingVenueQuery)
	}
}

func TestUSSessionDateRollsAtEightPMEastern(t *testing.T) {
	et := time.FixedZone("ET", -5*60*60)
	cases := []struct {
		at   time.Time
		want string
	}{
		{time.Date(2026, 11, 30, 19, 59, 0, 0, et), "2026-11-30"},
		{time.Date(2026, 11, 30, 20, 0, 0, 0, et), "2026-12-01"},
	}
	for _, tc := range cases {
		if got := usSessionDate(tc.at); got != tc.want {
			t.Errorf("usSessionDate(%s) = %s, want %s", tc.at, got, tc.want)
		}
	}
}

func TestPostgresRejectsStartupOptionOverride(t *testing.T) {
	_, err := postgresConfig("postgres://reader:synthetic@db.example.test/board?options=-c+default_transaction_read_only%3Doff")
	if err == nil {
		t.Fatal("accepted a startup option override")
	}
}
