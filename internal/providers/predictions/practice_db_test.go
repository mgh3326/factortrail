package predictions

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// practiceServeStore uses the deployment grants on a disposable non-owner role.
func practiceServeStore(t *testing.T, owner *Store) *Store {
	t.Helper()
	ctx := context.Background()
	role := pgx.Identifier{owner.pool.Config().ConnConfig.Database + "_serve"}.Sanitize()
	if _, err := owner.pool.Exec(ctx, "CREATE ROLE "+role); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, stmt := range []string{"DROP OWNED BY ", "DROP ROLE "} {
			if _, err := owner.pool.Exec(ctx, stmt+role); err != nil {
				t.Error(err)
			}
		}
	})
	for _, grant := range []string{
		"GRANT USAGE ON SCHEMA factortrail TO ",
		"GRANT SELECT, INSERT ON factortrail.chart_practice TO ",
		"GRANT SELECT, INSERT ON factortrail.chart_practice_cup_handle TO ",
		"GRANT SELECT, INSERT ON factortrail.chart_practice_diamond TO ",
		"GRANT SELECT, INSERT ON factortrail.chart_practice_double TO ",
		"GRANT SELECT, INSERT ON factortrail.chart_practice_fakeout TO ",
		"GRANT SELECT, INSERT ON factortrail.chart_practice_top_down TO ",
		"GRANT USAGE ON ALL SEQUENCES IN SCHEMA factortrail TO ",
	} {
		if _, err := owner.pool.Exec(ctx, grant+role); err != nil {
			t.Fatal(err)
		}
	}
	// Historical migration tests may start before channel storage exists.
	var hasLiquidityTable bool
	if err := owner.pool.QueryRow(ctx, "SELECT to_regclass('factortrail.chart_practice_liquidity_sweep') IS NOT NULL").Scan(&hasLiquidityTable); err != nil {
		t.Fatal(err)
	}
	if hasLiquidityTable {
		if _, err := owner.pool.Exec(ctx, "GRANT SELECT, INSERT ON factortrail.chart_practice_liquidity_sweep TO "+role); err != nil {
			t.Fatal(err)
		}
	}
	var hasChannelTable bool
	if err := owner.pool.QueryRow(ctx, "SELECT to_regclass('factortrail.chart_practice_channel') IS NOT NULL").Scan(&hasChannelTable); err != nil {
		t.Fatal(err)
	}
	if hasChannelTable {
		if _, err := owner.pool.Exec(ctx, "GRANT SELECT, INSERT ON factortrail.chart_practice_channel TO "+role); err != nil {
			t.Fatal(err)
		}
	}
	cfg := owner.pool.Config()
	cfg.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
		_, err := conn.Exec(ctx, "SET ROLE "+role)
		return err
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &Store{pool: pool}
}

func TestPracticeStoreRoundTrip(t *testing.T) {
	owner := migrated(t)
	s := practiceServeStore(t, owner)
	ctx := context.Background()
	at := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC)
	want := PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "order_block", Direction: "bull",
		Top: "100.001", Bottom: "90.002", Stop: "80.003", Target: "110.004",
		Deadline: 15, Note: "연습", CursorAt: at,
	}
	if err := s.InsertPractice(ctx, want); err != nil {
		t.Fatal(err)
	}
	other := want
	other.Market = "binance"
	if err := s.InsertPractice(ctx, other); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListPractice(ctx, "", want.Market, want.Symbol)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListPractice = %+v, %v", rows, err)
	}
	got := rows[0]
	if got.ID <= 0 || !got.SavedAt.After(at) {
		t.Fatalf("missing server stamps: %+v", got)
	}
	want.ID, want.SavedAt = got.ID, got.SavedAt
	got.CursorAt = got.CursorAt.UTC()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	cup := PracticeRow{
		Market: "upbit", Symbol: want.Symbol, TF: "1h", Kind: "cup_handle", Direction: "bull",
		Top: "101", Bottom: "80", Stop: "80", Target: "121",
		Deadline: 20, Note: "컵", CursorAt: at.Add(5 * time.Hour),
		OwnerEmail: "owner@example.com", RRSide: "long", RREntry: "101", RRStop: "80", RRTarget: "121",
		Cup: &PracticeCupAnchors{
			LeftAt: at, BottomAt: at.Add(2 * time.Hour), RightAt: at.Add(3 * time.Hour), HandleAt: at.Add(4 * time.Hour),
			Left: "100", Bottom: "80", Right: "101", Handle: "80",
		},
	}
	if err := s.InsertPractice(ctx, cup); err != nil {
		t.Fatalf("insert cup_handle: %v", err)
	}
	rows, err = s.ListPractice(ctx, cup.OwnerEmail, cup.Market, cup.Symbol)
	if err != nil || len(rows) != 2 || rows[1].ID != want.ID || rows[0].ID <= rows[1].ID {
		t.Fatalf("ListPractice cup = %+v, %v", rows, err)
	}
	var legacyCount int
	err = owner.pool.QueryRow(ctx, `SELECT count(*) FROM factortrail.chart_practice
		WHERE market = $1 AND symbol = $2`, want.Market, want.Symbol).Scan(&legacyCount)
	if err != nil || legacyCount != 1 {
		t.Fatalf("legacy reader count = %d, %v", legacyCount, err)
	}
	gotCup := rows[0]
	if gotCup.Cup == nil || !gotCup.Cup.LeftAt.Equal(cup.Cup.LeftAt) || !gotCup.Cup.BottomAt.Equal(cup.Cup.BottomAt) ||
		!gotCup.Cup.RightAt.Equal(cup.Cup.RightAt) || !gotCup.Cup.HandleAt.Equal(cup.Cup.HandleAt) ||
		gotCup.Cup.Left != cup.Cup.Left || gotCup.Cup.Bottom != cup.Cup.Bottom ||
		gotCup.Cup.Right != cup.Cup.Right || gotCup.Cup.Handle != cup.Cup.Handle {
		t.Fatalf("cup anchors = %+v, want %+v", gotCup.Cup, cup.Cup)
	}
	bad := cup
	bad.Symbol = "KRW-XRP"
	bad.Cup = nil
	if err := s.InsertPractice(ctx, bad); err == nil {
		t.Error("cup_handle without anchors accepted")
	}
	diamond := PracticeRow{
		Market: "upbit", Symbol: want.Symbol, TF: "1h", Kind: PracticeDiamond, Direction: "bear",
		Top: "130.125", Bottom: "90", Stop: "130.125", Target: "0",
		Deadline: 4, CursorAt: at.Add(5 * time.Hour),
		OwnerEmail: "owner@example.com", RRSide: "short", RREntry: "110", RRStop: "120", RRTarget: "90",
		Diamond: &PracticeDiamondAnchors{
			Start:     PracticeDiamondPoint{At: at, Price: "110"},
			High:      PracticeDiamondPoint{At: at.Add(2 * time.Hour), Price: "130.125"},
			Low:       PracticeDiamondPoint{At: at.Add(time.Hour), Price: "90"},
			LowerHigh: PracticeDiamondPoint{At: at.Add(4 * time.Hour), Price: "124"},
			HigherLow: PracticeDiamondPoint{At: at.Add(3 * time.Hour), Price: "100"},
		},
	}
	if err := s.InsertPractice(ctx, diamond); err != nil {
		t.Fatalf("insert diamond: %v", err)
	}
	rows, err = s.ListPractice(ctx, diamond.OwnerEmail, diamond.Market, diamond.Symbol)
	if err != nil || len(rows) != 3 || rows[0].ID <= rows[1].ID || rows[1].Cup == nil || rows[2].ID != want.ID {
		t.Fatalf("ListPractice diamond = %+v, %v", rows, err)
	}
	gotDiamond := rows[0].Diamond
	if gotDiamond == nil {
		t.Fatal("missing diamond anchors")
	}
	for _, point := range []*PracticeDiamondPoint{
		&gotDiamond.Start, &gotDiamond.High, &gotDiamond.Low, &gotDiamond.LowerHigh, &gotDiamond.HigherLow,
	} {
		point.At = point.At.UTC()
	}
	if *gotDiamond != *diamond.Diamond {
		t.Fatalf("diamond anchors = %+v, want %+v", gotDiamond, diamond.Diamond)
	}
	owned, legacy, err := s.ListOwnedPractice(ctx, "owner@example.com")
	if err != nil || len(owned) != 2 || legacy != 2 {
		t.Fatalf("owned practice rows=%d legacy=%d err=%v", len(owned), legacy, err)
	}
	badDiamond := diamond
	badDiamond.Diamond = nil
	if err := s.InsertPractice(ctx, badDiamond); err == nil {
		t.Error("diamond without anchors accepted")
	}

	for _, table := range []string{"factortrail.chart_practice", "factortrail.chart_practice_cup_handle", "factortrail.chart_practice_diamond"} {
		for _, sql := range []string{"UPDATE " + table + " SET note = ''", "DELETE FROM " + table, "TRUNCATE " + table} {
			if _, err := owner.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
				t.Errorf("%s: %v", sql, err)
			}
		}
	}
}

func TestDoublePracticeUsesOwnedRiskColumns(t *testing.T) {
	s := practiceServeStore(t, migrated(t))
	ctx := context.Background()
	at := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC)
	row := PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "double_bottom", Direction: "bull",
		Top: "100", Bottom: "91", Stop: "90.9", Target: "110", Deadline: 15,
		CursorAt: at.Add(4 * time.Hour), OwnerEmail: "owner@example.com", RRSide: "long",
		RREntry: "100", RRStop: "90.9", RRTarget: "110",
		Double: &PracticeDoubleAnchors{
			First:      PracticeDiamondPoint{At: at, Price: "90"},
			Neck:       PracticeDiamondPoint{At: at.Add(time.Hour), Price: "100"},
			Second:     PracticeDiamondPoint{At: at.Add(2 * time.Hour), Price: "91"},
			FirstShape: "adam", SecondShape: "eve", EntryStyle: "retest_limit",
		},
	}
	invalid := row
	invalid.OwnerEmail = ""
	if err := s.InsertPractice(ctx, invalid); err == nil {
		t.Fatal("accepted a double plan without a login")
	}
	if err := s.InsertPractice(ctx, row); err != nil {
		t.Fatal(err)
	}
	var legacyCount int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM factortrail.chart_practice WHERE owner_email = $1", row.OwnerEmail).Scan(&legacyCount); err != nil || legacyCount != 0 {
		t.Fatalf("legacy reader sees %d double plans: %v", legacyCount, err)
	}
	rows, err := s.ListPractice(ctx, "other@example.com", row.Market, row.Symbol)
	if err != nil || len(rows) != 0 {
		t.Fatalf("another login read %d rows: %v", len(rows), err)
	}
	for _, read := range []func() ([]PracticeRow, error){
		func() ([]PracticeRow, error) { return s.ListPractice(ctx, row.OwnerEmail, row.Market, row.Symbol) },
		func() ([]PracticeRow, error) {
			rows, _, err := s.ListOwnedPractice(ctx, row.OwnerEmail)
			return rows, err
		},
	} {
		rows, err := read()
		if err != nil || len(rows) != 1 {
			t.Fatalf("owned list: %+v, %v", rows, err)
		}
		got := rows[0]
		if !reflect.DeepEqual(got.Double, row.Double) || got.OwnerEmail != row.OwnerEmail ||
			got.RRSide != row.RRSide || got.RREntry != row.RREntry || got.RRStop != row.RRStop || got.RRTarget != row.RRTarget {
			t.Fatalf("owned double round trip: %+v, anchors %+v", got, got.Double)
		}
	}
}

func TestPracticeFakeoutStoreRoundTrip(t *testing.T) {
	owner := migrated(t)
	store := practiceServeStore(t, owner)
	ctx := context.Background()
	cursor := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC)
	plan := PracticeFakeoutPlan{Boundary: PracticeBoundary{
		Key: "line:7:upper", Kind: KindChannel, Edge: "upper", Label: "채널 상단",
		Price: "100/3", CreatedAt: cursor.Add(-time.Hour),
	}, RetestBars: 3, Target2: "55", BreakEven: true}
	want := PracticeRow{
		Kind: PracticeFakeout, Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Direction: "bull",
		Stop: "30", Target: "40", Deadline: 180, CursorAt: cursor, Note: "거짓 돌파",
		OwnerEmail: "Owner@example.com", Fakeout: &plan,
	}
	if err := store.InsertPractice(ctx, want); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListPractice(ctx, "owner@example.com", want.Market, want.Symbol)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read fakeout: %+v, %v", rows, err)
	}
	got := rows[0]
	if !reflect.DeepEqual(got.Fakeout, &plan) || got.Kind != want.Kind || got.Direction != want.Direction ||
		got.Stop != want.Stop || got.Target != want.Target || !got.CursorAt.Equal(want.CursorAt) || got.ID <= 0 || got.SavedAt.IsZero() {
		t.Fatalf("saved fakeout: %+v, plan %+v", got, got.Fakeout)
	}
	if other, err := store.ListPractice(ctx, "other@example.com", want.Market, want.Symbol); err != nil || len(other) != 0 {
		t.Fatalf("record exposed to another principal: %+v, %v", other, err)
	}
	if _, err := owner.pool.Exec(ctx, "UPDATE factortrail.chart_practice_fakeout SET note = 'changed' WHERE id = $1", got.ID); err == nil {
		t.Fatal("fakeout record accepted an update")
	}
}

func TestPracticeLadderTargetRoundTrip(t *testing.T) {
	s := practiceServeStore(t, migrated(t))
	ctx := context.Background()
	const owner = "owner@example.com"
	row := PracticeRow{
		Market: "upbit", Symbol: "KRW-BTC", TF: "1h", Kind: "fvg", Direction: "bull",
		Top: "12", Bottom: "10", Stop: "9", Target: "20",
		RRSide: "long", RREntry: "12", RRStop: "9", RRTarget: "26",
		Deadline: 4, CursorAt: time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC), OwnerEmail: owner,
	}
	if err := s.InsertPractice(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.LadderTarget2 = "24"
	if err := s.InsertPractice(ctx, row); err != nil {
		t.Fatal(err)
	}
	check := func(rows []PracticeRow, err error) {
		t.Helper()
		if err != nil || len(rows) != 2 {
			t.Fatalf("rows = %+v, %v", rows, err)
		}
		if rows[0].LadderTarget2 != "24" || rows[1].LadderTarget2 != "" ||
			rows[0].RRTarget != "26" || rows[1].RRTarget != "26" {
			t.Fatalf("independent targets did not round trip: %+v", rows)
		}
	}
	check(s.ListPractice(ctx, owner, row.Market, row.Symbol))
	rows, _, err := s.ListOwnedPractice(ctx, owner)
	check(rows, err)
}

func TestPracticeChannelStoreRoundTrip(t *testing.T) {
	owner := migrated(t)
	store := practiceServeStore(t, owner)
	ctx := context.Background()
	const email = "owner@example.com"
	signal := time.Date(2026, 1, 5, 3, 0, 0, 0, time.UTC)
	for _, kind := range []string{PracticeChannelTouch, PracticeChannelRetest} {
		plan := &PracticeChannelPlan{Upper: "301/3", Lower: "271/3", Slope: "-1/3"}
		if kind == PracticeChannelRetest {
			plan.Liquidity = []string{"85", "80"}
		}
		want := PracticeRow{Kind: kind, Market: "upbit", Symbol: "KRW-BTC", TF: "4h", Direction: "bear",
			CursorAt: signal, OwnerEmail: email, Channel: plan, Deadline: 7}
		if err := store.InsertPractice(ctx, want); err != nil {
			t.Fatal(err)
		}
		rows, err := store.ListPractice(ctx, email, want.Market, want.Symbol)
		if err != nil || len(rows) == 0 {
			t.Fatalf("ListPractice = %+v, %v", rows, err)
		}
		got := rows[0]
		if got.ID <= 0 || !got.SavedAt.After(signal) {
			t.Fatalf("missing server stamp: %+v", got)
		}
		want.ID, want.SavedAt = got.ID, got.SavedAt
		got.CursorAt = got.CursorAt.UTC()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, want %+v", got, want)
		}
		if rows, err := store.ListPractice(ctx, "other@example.com", want.Market, want.Symbol); err != nil || len(rows) != 0 {
			t.Fatalf("another owner saw %+v (%v)", rows, err)
		}
	}
	if _, err := owner.pool.Exec(ctx, "TRUNCATE factortrail.chart_practice_channel"); err == nil {
		t.Fatal("channel practice must be append-only")
	}
}

func TestPracticeLiquiditySweepStoreRoundTrip(t *testing.T) {
	owner := migrated(t)
	store := practiceServeStore(t, owner)
	ctx := context.Background()
	cursor := time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC)
	plan := &PracticeFakeoutPlan{
		Boundary: PracticeBoundary{Kind: PracticeLiquiditySweep, Label: "동일 저점", Price: "92", CreatedAt: cursor.Add(-time.Hour)},
		Entry:    "95", BreakEven: true,
	}
	row := PracticeRow{
		Kind: PracticeLiquiditySweep, Market: "upbit", Symbol: "KRW-BTC", TF: "12h", Direction: "bull",
		Stop: "90", Target: "105", Deadline: 5, CursorAt: cursor, OwnerEmail: "Owner@example.com", Fakeout: plan,
	}
	if err := store.InsertPractice(ctx, row); err != nil {
		t.Fatal(err)
	}
	rows, err := store.ListPractice(ctx, "owner@example.com", row.Market, row.Symbol)
	if err != nil || len(rows) != 1 || rows[0].Kind != row.Kind || rows[0].TF != row.TF ||
		rows[0].Stop != row.Stop || rows[0].Target != row.Target || !reflect.DeepEqual(rows[0].Fakeout, plan) {
		t.Fatalf("liquidity practice round trip: %+v, %v", rows, err)
	}
	if other, err := store.ListPractice(ctx, "other@example.com", row.Market, row.Symbol); err != nil || len(other) != 0 {
		t.Fatalf("record exposed to another principal: %+v, %v", other, err)
	}
	if _, err := owner.pool.Exec(ctx, "UPDATE factortrail.chart_practice_liquidity_sweep SET note = 'changed'"); err == nil {
		t.Fatal("liquidity sweep record accepted an update")
	}
}
