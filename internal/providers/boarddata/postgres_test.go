package boarddata

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/factortrail/internal/board"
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
		"candle close": prevCloseCandlesQuery, "session dates": prevSessionDatesQuery,
		"usual": usualQuery, "sector": sectorQuery,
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
	if !strings.Contains(prevSessionDatesQuery, "UNION") ||
		!strings.Contains(prevSessionDatesQuery, "SELECT DISTINCT session_date::text FROM public.krx_official_daily") ||
		!strings.Contains(prevSessionDatesQuery, "public.kr_candles_1d") {
		t.Error("session pin must combine official and stored daily session dates")
	}
}

func TestPrevSessionDatesQueryUsesBoundedReferenceDailyRange(t *testing.T) {
	query := strings.ToLower(prevSessionDatesQuery)
	dailyQuery := query[strings.Index(query, "public.kr_candles_1d"):]
	whereIndex := strings.Index(dailyQuery, "where")
	if whereIndex < 0 {
		t.Fatalf("stored daily session lookup is missing WHERE: %s", prevSessionDatesQuery)
	}
	where := dailyQuery[whereIndex:]
	if !strings.Contains(where, "time >= $3::timestamptz") || !strings.Contains(where, "time < $4::timestamptz") {
		t.Fatalf("stored daily session lookup must use a bounded time range: %s", prevSessionDatesQuery)
	}
	if strings.Contains(where, "time at time zone") {
		t.Fatalf("stored daily session lookup must not transform time in its predicates: %s", prevSessionDatesQuery)
	}
	if !strings.Contains(where, "symbol = '005930'") {
		t.Fatalf("stored daily session lookup must be limited to reference symbol 005930: %s", prevSessionDatesQuery)
	}
}

func TestPrevSessionDatesQueryChecksBoundedAnySymbolEvidence(t *testing.T) {
	query := strings.ToLower(prevSessionDatesQuery)
	for _, part := range []string{
		"from generate_series(1, $2::int)",
		"where exists (",
		"from public.kr_candles_1d as c",
		"c.time >= d.session_date::timestamp at time zone 'asia/seoul'",
		"c.time < (d.session_date + 1)::timestamp at time zone 'asia/seoul'",
		"from research.kr_candles_1m as m",
		"m.session_date_kst = d.session_date",
		"m.time_utc >= d.session_date::timestamp at time zone 'asia/seoul'",
		"m.time_utc < (d.session_date + 1)::timestamp at time zone 'asia/seoul'",
		"limit 1",
	} {
		if !strings.Contains(query, part) {
			t.Errorf("previous-session evidence query missing %q: %s", part, prevSessionDatesQuery)
		}
	}
}

func TestPrevSessionDateBoundsUseKSTMidnights(t *testing.T) {
	start, end, err := prevSessionDateBounds("2026-12-04")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := start.Format(time.RFC3339), "2026-11-19T00:00:00+09:00"; got != want {
		t.Errorf("start bound = %s, want %s", got, want)
	}
	if got, want := end.Format(time.RFC3339), "2026-12-04T00:00:00+09:00"; got != want {
		t.Errorf("end bound = %s, want %s", got, want)
	}
}

func TestWalkPrevSessionStepsOverHolidays(t *testing.T) {
	// 2026-12-25 (Fri) is a market holiday with no stored rows; 2026-12-03
	// is stored in the daily candles only (the official collector missed
	// it), which still pins it as a session.
	have := map[string]bool{
		"2026-12-24": true, "2026-12-23": true,
		"2026-12-04": true, "2026-12-03": true, "2026-12-02": true,
	}
	for date, want := range map[string]string{
		"2026-12-04": "2026-12-03",
		"2026-12-28": "2026-12-24",
		"2026-12-07": "2026-12-04",
		"2026-12-06": "2026-12-04",
		"not-a-date": "",
	} {
		if got := walkPrevSession(date, have); got != want {
			t.Errorf("walkPrevSession(%q) = %q, want %q", date, got, want)
		}
	}
	if got := walkPrevSession("2026-12-04", map[string]bool{}); got != "" {
		t.Errorf("walkPrevSession with no stored sessions = %q, want no pin", got)
	}
}

func TestWalkPrevSessionPinsAnyStoredSourceForTheLatestSession(t *testing.T) {
	// These maps model the dates returned by the minute-only and other-symbol
	// daily existence probes; neither session may fall back to an older official date.
	for source, have := range map[string]map[string]bool{
		"minute-only session":        {"2026-12-03": true, "2026-12-02": true},
		"other-symbol daily session": {"2026-12-03": true, "2026-12-02": true},
	} {
		if got := walkPrevSession("2026-12-04", have); got != "2026-12-03" {
			t.Errorf("%s pin = %q, want 2026-12-03", source, got)
		}
	}
}

// stubCalendar is an AT/XKRX calendar backed by a fixed session map.
type stubCalendar struct {
	sessions map[string]bool
	err      error
	calls    []string
}

func (s *stubCalendar) IsKRXSession(_ context.Context, date string) (bool, error) {
	s.calls = append(s.calls, date)
	if s.err != nil {
		return false, s.err
	}
	return s.sessions[date], nil
}

func TestResolvePrevSessionUsesCalendarFirst(t *testing.T) {
	ctx := context.Background()
	cal := &stubCalendar{sessions: map[string]bool{
		"2026-12-24": true, "2026-12-23": true, "2026-12-22": true,
		"2026-12-25": false, // market holiday, not a session
		"2026-12-03": true, "2026-12-02": true,
	}}
	// The session after the 2026-12-25 holiday pins the pre-holiday session.
	if pin, ok := resolvePrevSession(ctx, "2026-12-28", cal); !ok || pin != "2026-12-24" {
		t.Errorf("resolvePrevSession(2026-12-28) = %q, %v, want 2026-12-24, true", pin, ok)
	}
	for _, weekend := range []string{"2026-12-26", "2026-12-27"} {
		for _, call := range cal.calls {
			if call == weekend {
				t.Errorf("calendar consulted for weekend %q", weekend)
			}
		}
	}
	// An open trading day whose data is entirely missing still pins: the
	// close lookup then finds nothing and the board shows 기준 미확인
	// instead of an older close. No stored map is consulted at all.
	if pin, ok := resolvePrevSession(ctx, "2026-12-04", cal); !ok || pin != "2026-12-03" {
		t.Errorf("resolvePrevSession(2026-12-04) = %q, %v, want 2026-12-03, true", pin, ok)
	}
	if pin, ok := resolvePrevSession(ctx, "not-a-date", cal); !ok || pin != "" {
		t.Errorf("resolvePrevSession(bad date) = %q, %v, want no pin", pin, ok)
	}
	failing := &stubCalendar{err: errors.New("boom")}
	if _, ok := resolvePrevSession(ctx, "2026-12-28", failing); ok {
		t.Error("calendar failure must report false so the stored dates decide")
	}
}

func TestMemoCalendarCachesPerDate(t *testing.T) {
	ctx := context.Background()
	inner := &stubCalendar{sessions: map[string]bool{"2026-12-03": true, "2026-12-04": true}}
	memo := newMemoCalendar(inner)
	for range 2 {
		if ok, err := memo.IsKRXSession(ctx, "2026-12-03"); err != nil || !ok {
			t.Fatalf("IsKRXSession = %v, %v, want true, nil", ok, err)
		}
	}
	if len(inner.calls) != 1 {
		t.Errorf("memoized calendar re-queried: %v", inner.calls)
	}
	if _, err := memo.IsKRXSession(ctx, "2026-12-04"); err != nil {
		t.Fatal(err)
	}
	if len(inner.calls) != 2 {
		t.Errorf("want one upstream call per date, got %v", inner.calls)
	}
	failing := &stubCalendar{err: errors.New("boom")}
	failingMemo := newMemoCalendar(failing)
	for range 2 {
		if _, err := failingMemo.IsKRXSession(ctx, "2026-12-03"); err == nil {
			t.Fatal("calendar error must propagate")
		}
	}
	if len(failing.calls) != 2 {
		t.Errorf("errors must not cache: %d upstream calls", len(failing.calls))
	}
}

// The official close is read first and stays the basis; the stored daily candle
// of the same session is kept beside it so the board can mark a difference.
func TestAddPrevCloseKeepsOfficialAndStoredDaily(t *testing.T) {
	out := map[string]board.PrevClose{}
	official := func(symbol string, close float64) {
		addPrevClose(out, symbol, board.PrevClose{Close: close, Date: "2026-12-04", Source: "krx_official_daily"})
	}
	candle := func(symbol, day string, close float64) {
		addPrevClose(out, symbol, board.PrevClose{Close: close, Date: day, Source: "kr_candles_1d"})
	}
	official("005930", 188800)
	official("035720", 40000)
	candle("005930", "2026-12-04", 190900)
	candle("000650", "2026-12-04", 205000)
	candle("035720", "2026-12-03", 39000)

	if got := out["005930"]; got.Close != 188800 || got.Source != "krx_official_daily" || got.StoredDaily == nil || *got.StoredDaily != 190900 {
		t.Errorf("both sources = %+v", got)
	}
	if got := out["000650"]; got.Close != 205000 || got.Source != "kr_candles_1d" || got.StoredDaily != nil {
		t.Errorf("stored daily only = %+v", got)
	}
	if got := out["035720"]; got.StoredDaily != nil {
		t.Errorf("another session's candle attached = %+v", got)
	}
}

func TestIndustryQueriesReadOnlyGrantedTables(t *testing.T) {
	granted := []string{"public.kr_candles_1d", "public.kr_symbol_universe", "public.symbol_sectors",
		"public.krx_official_daily", "research.toss_sector_ranking_snapshots", "research.toss_sector_ranking_rows"}
	for name, query := range map[string]string{"sessions": industrySessionsQuery, "members": industryMembersQuery,
		"bars": industryBarsQuery, "toss": industryTossQuery, "official": industryOfficialDaysQuery} {
		if !strings.HasPrefix(strings.TrimSpace(query), "SELECT") {
			t.Errorf("%s query is not a SELECT: %s", name, query)
		}
		for _, from := range []string{" FROM ", " JOIN "} {
			for _, part := range strings.Split(query, from)[1:] {
				table := strings.Fields(part)[0]
				if strings.HasPrefix(table, "unnest(") || strings.HasPrefix(table, "(") {
					continue
				}
				ok := false
				for _, g := range granted {
					ok = ok || table == g
				}
				if !ok {
					t.Errorf("%s query reads %q outside the reader grants", name, table)
				}
			}
		}
	}
	if !strings.Contains(industrySessionsQuery, "symbol = ANY($2::text[])") || !strings.Contains(industrySessionsQuery, "HAVING COUNT(*) >= $3") {
		t.Errorf("session dates must come from a basket count, not one symbol: %s", industrySessionsQuery)
	}
	if strings.Contains(industryOfficialDaysQuery, "HAVING") || strings.Contains(industryOfficialDaysQuery, "COUNT") {
		t.Errorf("any valid official close proves a session; the day list must not need a row count: %s", industryOfficialDaysQuery)
	}
	if !strings.Contains(industryBarsQuery, "krx_official_daily") || !strings.Contains(industryBarsQuery, "o.listed_shares") {
		t.Error("bars must carry the official close and listed shares that confirm and compare them")
	}
	if !strings.Contains(industryBarsQuery, "c.time >=") || !strings.Contains(industryTossQuery, "ranking_type = 'TOP_GAINERS'") {
		t.Error("bar read must use the time range; Toss read must pick the 1d top-gainers ranking")
	}
}
