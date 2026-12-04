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
		if !strings.Contains(query, "venue, session_segment, close::double precision, retrieved_at") || !strings.Contains(query, "ORDER BY venue, time_utc") {
			t.Errorf("%s query missing venue, session or receipt timestamp: %s", name, query)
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

func TestMoverQueriesAreSchemaQualifiedReadOnlySelects(t *testing.T) {
	queries := map[string]string{
		"captures": moverCapturesQuery, "received": moverReceivedQuery, "capture one": moverCaptureOneQuery,
		"received one": moverReceivedOneQuery, "investor": listedInvestorQuery, "sector ranking": listedSectorQuery,
		"bars": moverBarsQuery, "bar exists": barExistsQuery, "official close": prevCloseOfficialQuery,
		"candle close": prevCloseCandlesQuery, "usual": usualQuery, "sector": sectorQuery,
	}
	tables := []string{"invest_momentum_event_snapshots", "kr_candles_1m", "krx_official_daily", "kr_candles_1d", "symbol_sectors", "kr_symbol_universe", "toss_investor_ranking_rows", "toss_sector_members"}
	for name, query := range queries {
		fields := strings.Fields(strings.ToUpper(query))
		if len(fields) == 0 || fields[0] != "SELECT" {
			t.Errorf("%s is not a SELECT: %s", name, query)
		}
		for _, verb := range []string{"INSERT ", "UPDATE ", "DELETE ", "DROP ", "ALTER "} {
			if strings.Contains(strings.ToUpper(query), verb) {
				t.Errorf("%s contains %s", name, verb)
			}
		}
	}
	for _, table := range tables {
		found := false
		for _, query := range queries {
			for _, schema := range []string{"public.", "research."} {
				found = found || strings.Contains(query, schema+table)
			}
		}
		if !found {
			t.Errorf("no schema-qualified use of %s", table)
		}
	}
	if !strings.Contains(moverBarsQuery, "session_date_kst = $1::date") || !strings.Contains(usualQuery, "venue = 'KRX'") {
		t.Error("bar queries must filter by the KST session date and keep KRX apart")
	}
	if !strings.Contains(prevCloseOfficialQuery, "session_date = $2::date") ||
		strings.Contains(prevCloseOfficialQuery, "session_date <") ||
		!strings.Contains(prevCloseCandlesQuery, "::date = $2::date") ||
		strings.Contains(prevCloseCandlesQuery, "::date < $2") {
		t.Error("prev-close queries must read exactly the previous session, never an older close")
	}
	if !strings.Contains(prevCloseCandlesQuery, "close IS NOT NULL") {
		t.Error("prev-close candle query must skip null closes")
	}
}

func TestPrevKRSessionSkipsWeekendsOnly(t *testing.T) {
	for date, want := range map[string]string{
		"2026-12-04": "2026-12-03",
		"2026-12-07": "2026-12-04",
		"2026-12-08": "2026-12-07",
		"2026-12-06": "2026-12-04",
		"not-a-date": "",
	} {
		if got := prevKRSession(date); got != want {
			t.Errorf("prevKRSession(%q) = %q, want %q", date, got, want)
		}
	}
}
