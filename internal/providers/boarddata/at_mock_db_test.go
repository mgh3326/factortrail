package boarddata

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgh3326/factortrail/internal/criterionresults"
	"github.com/mgh3326/factortrail/internal/providers/autotrader"
	"github.com/mgh3326/factortrail/internal/providers/predictions"
)

// The repository CI supplies FACTORTRAIL_TEST_POSTGRES_DSN. This file creates
// an isolated disposable database there; local runs skip instead of starting a
// PostgreSQL server.
func mockDBFixture(t *testing.T) (*pgx.Conn, string, string) {
	t.Helper()
	adminDSN := os.Getenv("FACTORTRAIL_TEST_POSTGRES_DSN")
	if adminDSN == "" {
		t.Skip("FACTORTRAIL_TEST_POSTGRES_DSN is not set; database fixture runs in CI")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, adminDSN)
	if err != nil {
		t.Fatal("connect to configured test database")
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		admin.Close(ctx)
		t.Fatal("create isolated database name")
	}
	dbName := "ft_mock_" + hex.EncodeToString(random[:])
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+pgx.Identifier{dbName}.Sanitize()); err != nil {
		admin.Close(ctx)
		t.Fatal("create isolated fixture database")
	}
	t.Cleanup(func() {
		_, _ = admin.Exec(context.Background(), "DROP DATABASE "+pgx.Identifier{dbName}.Sanitize()+" WITH (FORCE)")
		_ = admin.Close(context.Background())
	})
	cfg, err := pgx.ParseConfig(adminDSN)
	if err != nil {
		t.Fatal("parse test database connection")
	}
	cfg.Database = dbName
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatal("connect to isolated fixture database")
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	ddl := []string{
		`CREATE SCHEMA review`,
		`CREATE TABLE review.mock_strategy_orders (
			id bigint PRIMARY KEY,
			strategy_id text NOT NULL,
			venue text NOT NULL,
			account_ref text NOT NULL,
			episode_id text NOT NULL,
			symbol text NOT NULL,
			side text NOT NULL,
			qty numeric,
			notional numeric,
			client_order_id text,
			broker_order_id text,
			status text NOT NULL,
			opened_at timestamptz,
			closed_at timestamptz,
			entry_price numeric,
			exit_price numeric,
			realized_pnl numeric,
			meta jsonb
		)`,
		`CREATE TABLE review.zone_ladder_mock_candidates (
			account_ref text NOT NULL,
			candidate_key text NOT NULL,
			symbol text NOT NULL,
			active boolean NOT NULL DEFAULT false,
			payload jsonb,
			PRIMARY KEY (account_ref, candidate_key)
		)`,
	}
	for _, q := range ddl {
		if _, err := conn.Exec(ctx, q); err != nil {
			t.Fatalf("prepare mock fixture database: %v", err)
		}
	}
	return conn, adminDSN, dbName
}

func mockRole(t *testing.T, conn *pgx.Conn, prefix string) string {
	t.Helper()
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		t.Fatal(err)
	}
	role := prefix + "_" + hex.EncodeToString(random[:])
	ctx := context.Background()
	if _, err := conn.Exec(ctx, "CREATE ROLE "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatalf("create fixture role: %v", err)
	}
	t.Cleanup(func() {
		_, _ = conn.Exec(context.Background(), "DROP OWNED BY "+pgx.Identifier{role}.Sanitize())
		_, _ = conn.Exec(context.Background(), "DROP ROLE "+pgx.Identifier{role}.Sanitize())
	})
	if _, err := conn.Exec(ctx, "GRANT USAGE ON SCHEMA review TO "+pgx.Identifier{role}.Sanitize()); err != nil {
		t.Fatalf("grant schema usage: %v", err)
	}
	return role
}

func mockRolePostgres(t *testing.T, adminDSN, dbName, role string) *Postgres {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(adminDSN)
	if err != nil {
		t.Fatal("parse fixture pool configuration")
	}
	cfg.ConnConfig.Database = dbName
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+pgx.Identifier{role}.Sanitize())
		return err
	}
	pool, err := pgxpool.NewWithConfig(context.Background(), cfg)
	if err != nil {
		t.Fatal("open fixture role pool")
	}
	t.Cleanup(pool.Close)
	return &Postgres{pool: pool}
}

func mustExecMock(t *testing.T, conn *pgx.Conn, sql string) {
	t.Helper()
	if _, err := conn.Exec(context.Background(), sql); err != nil {
		t.Fatalf("fixture SQL: %v", err)
	}
}

func insertLegacyClosed(t *testing.T, conn *pgx.Conn, id int64, strategy, venue, episode string, pnl string) {
	t.Helper()
	mustExecMock(t, conn, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, qty, client_order_id, status, opened_at, closed_at, entry_price, exit_price, realized_pnl)
		VALUES (`+itoa(id)+`, '`+strategy+`', '`+venue+`', 'demo', '`+episode+`', 'SYN', 'buy', 1, '`+episode+`', 'closed', '2026-01-02T14:30:00Z', '2026-01-02T15:30:00Z', 100, 103, `+pnl+`)`)
	mustExecMock(t, conn, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, qty, client_order_id, status, opened_at, closed_at, entry_price, exit_price)
		VALUES (`+itoa(id+1)+`, '`+strategy+`', '`+venue+`', 'demo', '`+episode+`', 'SYN', 'sell', 1, '`+episode+`-x', 'closed', '2026-01-02T14:30:00Z', '2026-01-02T15:30:00Z', 100, 103)`)
}

func insertZoneClosed(t *testing.T, conn *pgx.Conn, id int64) {
	t.Helper()
	mustExecMock(t, conn, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, qty, client_order_id, status, opened_at, closed_at, entry_price, exit_price, meta)
		VALUES (`+itoa(id)+`, '`+zoneStrategy+`', '`+zoneVenue+`', 'demo', 'ETHUSDT:ob:1', 'ETHUSDT', 'buy', 1, 'zl-buy', 'closed', '2026-01-02T14:30:00Z', '2026-01-02T14:31:00Z', 100, NULL,
		'{"zone_arm":"ob","leg":{"name":"buy-0","side":"buy","qty":"1","price":"100","tif":"GTC"},"zone_evidence":{"order_id":"Z1","status":"FILLED","trades":[{"id":"1","qty":"1","price":"100","time_ms":1767364200000,"base_fee":"0"}]}}'::jsonb)`)
	mustExecMock(t, conn, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, qty, client_order_id, status, opened_at, closed_at, entry_price, exit_price, meta)
		VALUES (`+itoa(id+1)+`, '`+zoneStrategy+`', '`+zoneVenue+`', 'demo', 'ETHUSDT:ob:1', 'ETHUSDT', 'sell', 1, 'zl-sell', 'closed', '2026-01-02T14:30:00Z', '2026-01-02T15:30:00Z', NULL, 110,
		'{"zone_arm":"ob","leg":{"name":"t1","side":"sell","qty":"1","price":"110","tif":"GTC"},"zone_evidence":{"order_id":"Z2","status":"FILLED","trades":[{"id":"2","qty":"1","price":"110","time_ms":1767367800000,"base_fee":"0"}]}}'::jsonb)`)
	mustExecMock(t, conn, `INSERT INTO review.zone_ladder_mock_candidates (account_ref, candidate_key, symbol, active, payload)
		VALUES ('demo', 'ETHUSDT:ob:1', 'ETHUSDT', false, '{"status":"t1_t2","legs":[],"dust":null}'::jsonb)`)
}

func itoa(n int64) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}

func TestMockDBReadersProductionFixtures(t *testing.T) {
	conn, adminDSN, dbName := mockDBFixture(t)
	ctx := context.Background()
	noGrant := mockRole(t, conn, "ft_mock_nogrant")
	db := mockRolePostgres(t, adminDSN, dbName, noGrant)
	limit := 100

	var alive int
	if err := db.pool.QueryRow(ctx, "SELECT 1").Scan(&alive); err != nil || alive != 1 {
		t.Fatalf("unrelated pool query with missing mock grants = %d, %v; want 1", alive, err)
	}
	res, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &limit})
	if err != nil {
		t.Fatalf("mock round trips without grants returned error: %v", err)
	}
	if res["total"] != nil {
		t.Fatalf("round trips without grants total = %v, want nil", res["total"])
	}
	raw, _ := json.Marshal(res)
	if !strings.Contains(string(raw), `"field":"source.mock_strategy_orders"`) || !strings.Contains(string(raw), `"field":"total","reason":"count_unavailable"`) || !strings.Contains(string(raw), `"data":[]`) || !strings.Contains(string(raw), `"unknowns":[`) {
		t.Fatalf("missing grant envelope = %s", raw)
	}
	exp, err := db.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &limit})
	if err != nil || exp["total"] != nil {
		t.Fatalf("mock experiments without grants = %v, %v; want unknown total envelope", exp, err)
	}
	expRaw, _ := json.Marshal(exp)
	if !strings.Contains(string(expRaw), `"field":"source.mock_strategy_orders"`) {
		t.Fatalf("experiments without grants envelope = %s", expRaw)
	}

	mustExecMock(t, conn, "GRANT SELECT ON review.mock_strategy_orders TO "+pgx.Identifier{noGrant}.Sanitize())
	mustExecMock(t, conn, "GRANT SELECT ON review.zone_ladder_mock_candidates TO "+pgx.Identifier{noGrant}.Sanitize())
	empty, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	emptyRaw, _ := json.Marshal(empty)
	if !strings.Contains(string(emptyRaw), `"total":0`) || !strings.Contains(string(emptyRaw), `"data":[]`) || !strings.Contains(string(emptyRaw), `"unknowns":[]`) {
		t.Fatalf("empty round trips envelope = %s", emptyRaw)
	}
	emptyExp, err := db.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	emptyExpRaw, _ := json.Marshal(emptyExp)
	if !strings.Contains(string(emptyExpRaw), `"total":0`) || !strings.Contains(string(emptyExpRaw), `"data":[]`) || !strings.Contains(string(emptyExpRaw), `"unknowns":[]`) {
		t.Fatalf("empty experiments envelope = %s", emptyExpRaw)
	}

	mustExecMock(t, conn, "TRUNCATE review.mock_strategy_orders, review.zone_ladder_mock_candidates")
	insertLegacyClosed(t, conn, 1, "SYN_EARLY", "alpaca_paper", "early", "1")
	insertLegacyClosed(t, conn, 3, "SYN_LATE", "alpaca_paper", "late", "2")
	one := 1
	first, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &one})
	if err != nil {
		t.Fatal(err)
	}
	firstData := first["data"].([]map[string]any)
	if len(firstData) != 1 || first["truncated"] != true || first["next_cursor"] == nil {
		t.Fatalf("first page = %+v", first)
	}
	next, ok := first["next_cursor"].(string)
	if !ok || next == "" {
		t.Fatalf("next cursor = %v", first["next_cursor"])
	}
	second, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &one, Cursor: &next})
	if err != nil {
		t.Fatal(err)
	}
	if second["truncated"] != false || len(second["data"].([]map[string]any)) != 1 {
		t.Fatalf("second page = %+v", second)
	}
	digest := readerParamsDigest("mock_round_trips", map[string]*string{"strategy_id": nil, "venue": nil})
	past := encodeCursor(99, digest)
	after, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &one, Cursor: &past})
	if err != nil {
		t.Fatal(err)
	}
	if len(after["data"].([]map[string]any)) != 0 || after["truncated"] != false || after["next_cursor"] != nil {
		t.Fatalf("past-end page = %+v", after)
	}
	bad := "o1-00000000"
	if _, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &one, Cursor: &bad}); err == nil {
		t.Fatal("foreign cursor accepted by production loader")
	}
	zero := 0
	if _, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &zero}); err == nil {
		t.Fatal("limit 0 accepted by production loader")
	}
	if _, err := db.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &zero}); err == nil {
		t.Fatal("experiment limit 0 accepted by production loader")
	}

	candFail := mockRole(t, conn, "ft_mock_candfail")
	dbCandFail := mockRolePostgres(t, adminDSN, dbName, candFail)
	mustExecMock(t, conn, "GRANT SELECT ON review.mock_strategy_orders TO "+pgx.Identifier{candFail}.Sanitize())
	mustExecMock(t, conn, "TRUNCATE review.mock_strategy_orders, review.zone_ladder_mock_candidates")
	insertLegacyClosed(t, conn, 1, "SYN_PRICED", "alpaca_paper", "priced", "3")
	insertZoneClosed(t, conn, 10)
	zoneRound, err := dbCandFail.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	zoneRoundRaw, _ := json.Marshal(zoneRound)
	if zoneRound["total"] != nil || !strings.Contains(string(zoneRoundRaw), `"field":"source.zone_ladder_mock_candidates"`) || len(zoneRound["data"].([]map[string]any)) != 2 {
		t.Fatalf("candidate failure round trips = %s", zoneRoundRaw)
	}

	all, err := dbCandFail.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	allRaw, _ := json.Marshal(all)
	total, ok := all["total"].(int)
	if !ok || total != 2 {
		t.Fatalf("experiments total = %v, want 2 groups", all["total"])
	}
	rows := all["data"].([]map[string]any)
	var priced, zone map[string]any
	zoneIndex := -1
	for i, row := range rows {
		switch row["strategy_id"] {
		case "SYN_PRICED":
			priced = row
		case zoneStrategy:
			zone = row
			zoneIndex = i
		}
	}
	if priced == nil || priced["episode_pnl_amount"] != "3" {
		t.Fatalf("unaffected priced experiment = %+v, want pnl 3", priced)
	}
	if zone == nil || zone["episode_pnl_amount"] != nil {
		t.Fatalf("zone experiment with candidate failure = %+v, want null pnl", zone)
	}
	if zone["planned_count"] != 2 || zone["sent_count"] != 2 || zone["filled_count"] != 2 {
		t.Fatalf("zone counts not preserved: %+v", zone)
	}
	wantUnknown := `"field":"data.` + itoa(int64(zoneIndex)) + `.episode_pnl_amount","reason":"incomplete_evidence"`
	if !strings.Contains(string(allRaw), wantUnknown) {
		t.Fatalf("candidate failure experiment unknown missing %s: %s", wantUnknown, allRaw)
	}

	pageOne, err := dbCandFail.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &one})
	if err != nil {
		t.Fatal(err)
	}
	if pageOne["truncated"] != true || len(pageOne["data"].([]map[string]any)) != 1 || pageOne["data"].([]map[string]any)[0]["strategy_id"] != "SYN_PRICED" {
		t.Fatalf("experiments first page = %+v", pageOne)
	}
	expNext, ok := pageOne["next_cursor"].(string)
	if !ok || expNext == "" {
		t.Fatalf("experiments next cursor = %v", pageOne["next_cursor"])
	}
	pageTwo, err := dbCandFail.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &one, Cursor: &expNext})
	if err != nil {
		t.Fatal(err)
	}
	pageTwoRows := pageTwo["data"].([]map[string]any)
	if pageTwo["truncated"] != false || len(pageTwoRows) != 1 || pageTwoRows[0]["strategy_id"] != zoneStrategy || pageTwoRows[0]["episode_pnl_amount"] != nil {
		t.Fatalf("experiments second page = %+v", pageTwo)
	}
	expDigest := readerParamsDigest("mock_experiments", map[string]*string{"strategy_id": nil})
	pastExp := encodeCursor(99, expDigest)
	expAfter, err := dbCandFail.MockExperiments(ctx, &autotrader.MockExperimentsParams{Limit: &one, Cursor: &pastExp})
	if err != nil {
		t.Fatal(err)
	}
	if len(expAfter["data"].([]map[string]any)) != 0 || expAfter["truncated"] != false {
		t.Fatalf("experiments past-end page = %+v", expAfter)
	}

	mustExecMock(t, conn, "TRUNCATE review.mock_strategy_orders, review.zone_ladder_mock_candidates")
	mustExecMock(t, conn, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, status)
		SELECT g, 'SYN_CAP', 'alpaca_paper', 'demo', 'ep-' || g, 'SYN', 'buy', 'closed' FROM generate_series(1, 5001) g`)
	capped, err := db.MockRoundTrips(ctx, &autotrader.MockRoundTripsParams{Limit: &limit})
	if err != nil {
		t.Fatal(err)
	}
	cappedRaw, _ := json.Marshal(capped)
	if capped["total"] != nil || len(capped["data"].([]map[string]any)) != 0 || !strings.Contains(string(cappedRaw), `"field":"source.mock_strategy_orders"`) {
		t.Fatalf("capped source envelope = %s", cappedRaw)
	}
}

const snapshotStrategy = "criterion.snapshot.v1"

type snapshotCriteria struct{}

func (snapshotCriteria) ListCriterionVersions(context.Context, string) ([]predictions.CriterionVersion, error) {
	return []predictions.CriterionVersion{{Version: 1, StrategyID: snapshotStrategy}}, nil
}

func (snapshotCriteria) ListOwnedTopDownPractice(context.Context, string) ([]predictions.TopDownPracticeRow, error) {
	return nil, nil
}

func (snapshotCriteria) ListTradeJournalEntries(context.Context, string) ([]predictions.TradeJournalEntry, error) {
	return nil, nil
}

type snapshotTripRecorder struct {
	mockStore
	refs map[string]int
}

func (s snapshotTripRecorder) record(result autotrader.Result) {
	for _, row := range result["data"].([]map[string]any) {
		s.refs[row["round_trip_ref"].(string)]++
	}
}

func (s snapshotTripRecorder) StrategyTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (criterionresults.StrategyPage, error) {
	page, err := s.mockStore.StrategyTrips(ctx, params)
	if err == nil && page.Missing == criterionresults.MissingNothing {
		s.record(page.Result)
	}
	return page, err
}

func (s snapshotTripRecorder) MockRoundTrips(ctx context.Context, params *autotrader.MockRoundTripsParams) (autotrader.Result, error) {
	result, err := s.mockStore.MockRoundTrips(ctx, params)
	if err == nil {
		s.record(result)
	}
	return result, err
}

func TestCriterionMockSnapshotWhileEntryFills(t *testing.T) {
	writer, adminDSN, dbName := mockDBFixture(t)
	role := mockRole(t, writer, "criterion_snapshot")
	mustExecMock(t, writer, "GRANT SELECT ON review.mock_strategy_orders TO "+pgx.Identifier{role}.Sanitize())
	db := mockRolePostgres(t, adminDSN, dbName, role)
	mustExecMock(t, writer, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, client_order_id, status, opened_at, realized_pnl)
		SELECT i, 'criterion.snapshot.v1', 'binance_spot_demo', 'paper', i::text, 'SYNUSDT', 'buy', i::text,
			'closed', '2026-05-04 00:00:00Z'::timestamptz + i * interval '1 second', 1
		FROM generate_series(1, 501) AS ids(i)`)
	mustExecMock(t, writer, `INSERT INTO review.mock_strategy_orders
		(id, strategy_id, venue, account_ref, episode_id, symbol, side, client_order_id, status, opened_at)
		VALUES (0, 'criterion.snapshot.v1', 'binance_spot_demo', 'paper', 'waiting', 'SYNUSDT', 'buy',
			'waiting', 'accepted', '2026-05-04 00:00:00Z')`)

	for _, paged := range []bool{false, true} {
		name := "direct"
		if paged {
			name = "paged control"
		}
		t.Run(name, func(t *testing.T) {
			mustExecMock(t, writer, `UPDATE review.mock_strategy_orders
				SET status = 'accepted', opened_at = '2026-05-04 00:00:00Z' WHERE id = 0`)
			reads := 0
			source := snapshotTripRecorder{refs: make(map[string]int), mockStore: mockStore{
				read: func(ctx context.Context, load func(context.Context, pgx.Tx) error) error {
					reads++
					return db.readAT(ctx, func(ctx context.Context, tx pgx.Tx) error {
						if err := load(ctx, tx); err != nil || reads != 1 {
							return err
						}
						// Move the waiting entry from the beginning to the end
						// using another connection before the reader commits.
						mustExecMock(t, writer, `UPDATE review.mock_strategy_orders
							SET status = 'filled', opened_at = '2026-05-05 00:00:00Z' WHERE id = 0`)
						var status string
						if err := tx.QueryRow(ctx, "SELECT status FROM review.mock_strategy_orders WHERE id = 0").Scan(&status); err != nil {
							t.Fatal(err)
						}
						if status != "accepted" {
							t.Fatalf("open read observed status %q after concurrent commit", status)
						}
						return nil
					})
				},
			}}
			var mock criterionresults.MockSource = source
			if paged {
				// Expose just the paged tool, so criterionresults follows its cursors.
				mock = struct{ criterionresults.MockSource }{source}
			}
			result, err := (criterionresults.Reader{Store: snapshotCriteria{}, Mock: mock}).Read(t.Context(),
				criterionresults.Query{Key: "snapshot", Owner: "fixture@example.test"})
			if err != nil {
				t.Fatal(err)
			}
			got := result.Versions[0].Mock
			if got.Status != criterionresults.MockOK || got.Truncated || len(got.Currencies) != 1 || got.Currencies[0].PnL == nil || got.Fills == nil {
				t.Fatalf("incomplete result: %+v", got)
			}

			waiting := makeRef("mock_round_trip", snapshotStrategy+"|binance_spot_demo|waiting")
			if paged {
				if reads != 2 || source.refs[waiting] != 2 || len(source.refs) != 501 ||
					got.States["closed"] != 500 || *got.Currencies[0].PnL != "500" {
					t.Fatalf("paged control: reads=%d distinct=%d waiting=%d result=%+v pnl=%s",
						reads, len(source.refs), source.refs[waiting], got, *got.Currencies[0].PnL)
				}
				return
			}
			if reads != 1 || len(source.refs) != 502 || got.States["open"] != 1 || got.States["closed"] != 501 ||
				*got.Fills != 501 || *got.Currencies[0].PnL != "501" {
				t.Fatalf("snapshot: reads=%d distinct=%d result=%+v fills=%d pnl=%s",
					reads, len(source.refs), got, *got.Fills, *got.Currencies[0].PnL)
			}
			for ref, count := range source.refs {
				if count != 1 {
					t.Errorf("episode %s appeared %d times", ref, count)
				}
			}
		})
	}
}
