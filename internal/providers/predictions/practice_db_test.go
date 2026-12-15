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
		"GRANT USAGE ON SEQUENCE factortrail.chart_practice_id_seq TO ",
	} {
		if _, err := owner.pool.Exec(ctx, grant+role); err != nil {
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
	rows, err := s.ListPractice(ctx, want.Market, want.Symbol)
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
		Cup: &PracticeCupAnchors{
			LeftAt: at, BottomAt: at.Add(2 * time.Hour), RightAt: at.Add(3 * time.Hour), HandleAt: at.Add(4 * time.Hour),
			Left: "100", Bottom: "80", Right: "101", Handle: "80",
		},
	}
	if err := s.InsertPractice(ctx, cup); err != nil {
		t.Fatalf("insert cup_handle: %v", err)
	}
	rows, err = s.ListPractice(ctx, cup.Market, cup.Symbol)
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
	for _, table := range []string{"factortrail.chart_practice", "factortrail.chart_practice_cup_handle"} {
		for _, sql := range []string{"UPDATE " + table + " SET note = ''", "DELETE FROM " + table, "TRUNCATE " + table} {
			if _, err := owner.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
				t.Errorf("%s: %v", sql, err)
			}
		}
	}
}
