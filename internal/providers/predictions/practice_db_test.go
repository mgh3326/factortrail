package predictions

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPracticeStoreRoundTrip(t *testing.T) {
	s := migrated(t)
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
		Market: "upbit", Symbol: "KRW-ETH", TF: "1h", Kind: "cup_handle", Direction: "bull",
		Top: "101", Bottom: "80", Stop: "96", Target: "120",
		Deadline: 20, Note: "컵", CursorAt: at.Add(5 * time.Hour),
		Cup: &PracticeCupAnchors{
			LeftAt: at, BottomAt: at.Add(2 * time.Hour), RightAt: at.Add(3 * time.Hour), HandleAt: at.Add(4 * time.Hour),
			Left: "100", Bottom: "80", Right: "101", Handle: "96",
		},
	}
	if err := s.InsertPractice(ctx, cup); err != nil {
		t.Fatalf("insert cup_handle: %v", err)
	}
	rows, err = s.ListPractice(ctx, cup.Market, cup.Symbol)
	if err != nil || len(rows) != 1 {
		t.Fatalf("ListPractice cup = %+v, %v", rows, err)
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
	for _, sql := range []string{
		"UPDATE factortrail.chart_practice SET note = ''",
		"DELETE FROM factortrail.chart_practice",
		"TRUNCATE factortrail.chart_practice",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v", sql, err)
		}
	}
}
