package predictions

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// migratedThrough applies the migrations up to and including version, so that
// MigrateDown(version) still finds it the latest after later ones are added.
func migratedThrough(t *testing.T, version string) (*Store, Migration) {
	t.Helper()
	s := newTestStore(t)
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if _, err := s.applyOne(context.Background(), m); err != nil {
			t.Fatal(err)
		}
		if m.Version == version {
			return s, m
		}
	}
	t.Fatalf("missing migration %s", version)
	return nil, Migration{}
}

// rollbackAfter rolls back every newer migration so version is latest again.
// MigrateDown requires the latest applied version; tests that apply every
// pending migration then roll back their own should not break when later
// migrations are added.
func rollbackAfter(t *testing.T, s *Store, version string) {
	t.Helper()
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Version == version {
			return
		}
		if err := s.MigrateDown(context.Background(), all[i].Version); err != nil {
			t.Fatalf("rollback later migration %s: %v", all[i].Version, err)
		}
	}
	t.Fatalf("missing migration %s", version)
}

func TestTradeJournalSkipAndUndoAreAppendOnly(t *testing.T) {
	s, _ := migratedThrough(t, "0020_trade_journal_skips")
	ctx := context.Background()
	const owner = "owner@example.com"
	a, b := TradeJournalRef{"live", "trade-a"}, TradeJournalRef{"practice", "7"}
	if err := s.SaveTradeJournalSkips(ctx, owner, []TradeJournalRef{a, b}, true); err != nil {
		t.Fatal(err)
	}
	refs := func(who string) []TradeJournalRef {
		t.Helper()
		skips, err := s.ListTradeJournalSkips(ctx, who)
		if err != nil {
			t.Fatal(err)
		}
		var out []TradeJournalRef
		for _, skip := range skips {
			if skip.SavedAt.IsZero() {
				t.Fatalf("skip without a time: %+v", skip)
			}
			out = append(out, skip.TradeJournalRef)
		}
		return out
	}
	if got := refs("OWNER@example.com"); len(got) != 2 {
		t.Fatalf("skips = %v", got)
	}
	if got := refs("other@example.com"); len(got) != 0 {
		t.Fatalf("another owner sees %v", got)
	}
	if err := s.SaveTradeJournalSkips(ctx, owner, []TradeJournalRef{a}, false); err != nil {
		t.Fatal(err)
	}
	if got := refs(owner); !reflect.DeepEqual(got, []TradeJournalRef{b}) {
		t.Fatalf("after undo = %v", got)
	}
	if err := s.SaveTradeJournalSkips(ctx, owner, []TradeJournalRef{a}, true); err != nil {
		t.Fatal(err)
	}
	if got := refs(owner); !reflect.DeepEqual(got, []TradeJournalRef{a, b}) {
		t.Fatalf("skipped again = %v", got)
	}
	var rows int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM factortrail.trade_journal_skips").Scan(&rows); err != nil || rows != 4 {
		t.Fatalf("rows = %d, %v; want every skip and undo kept", rows, err)
	}
	// One bad item stores none of its batch.
	if err := s.SaveTradeJournalSkips(ctx, owner, []TradeJournalRef{{"live", "trade-z"}, {"manual", "1"}}, true); !errors.Is(err, ErrInvalid) {
		t.Fatalf("bad batch = %v", err)
	}
	if got := refs(owner); len(got) != 2 {
		t.Fatalf("after a bad batch = %v", got)
	}
	for _, sql := range []string{
		"UPDATE factortrail.trade_journal_skips SET skipped = false",
		"DELETE FROM factortrail.trade_journal_skips",
		"TRUNCATE factortrail.trade_journal_skips",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%q error = %v, want append-only refusal", sql, err)
		}
	}
	if err := s.MigrateDown(ctx, "0020_trade_journal_skips"); err == nil || !strings.Contains(err.Error(), "cannot be reversed") {
		t.Fatalf("down with skip rows = %v", err)
	}
}

func TestTradeJournalNumbersOnlyRowsAndOneEntryPerItem(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	live := journalDBRow()
	live.Source, live.SourceRef, live.ReviewState, live.InitialStop = "live", "trade-a", "draft", ""
	stored, err := s.SaveTradeJournalEntry(ctx, live)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := s.GetTradeJournalEntry(ctx, live.OwnerEmail, stored.EntryID); err != nil || got.InitialStop != "" {
		t.Fatalf("unknown stop = %q, %v", got.InitialStop, err)
	}
	if _, err := s.ReviewTradeJournalEntry(ctx, live.OwnerEmail, stored.EntryID); !errors.Is(err, ErrInvalid) {
		t.Fatalf("review without a stop = %v", err)
	}
	if _, err := s.SaveTradeJournalEntry(ctx, live); !errors.Is(err, ErrTradeJournalDuplicate) {
		t.Fatalf("second entry = %v", err)
	}
	practice := journalDBRow()
	practice.Source, practice.SourceRef, practice.Quantity, practice.PnL = "practice", "trade-a", "", ""
	other, err := s.SaveTradeJournalEntry(ctx, practice)
	if err != nil || other.Quantity != "" {
		t.Fatalf("same ref of another source = %+v, %v", other, err)
	}
	if _, err := s.DeleteTradeJournalEntry(ctx, live.OwnerEmail, stored.EntryID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveTradeJournalEntry(ctx, live); err != nil {
		t.Fatalf("entry after delete = %v", err)
	}
	for i, tc := range []struct {
		constraint string
		mutate     func(*journalSQLValues)
	}{
		{"trade_journal_entries_stop_required", func(v *journalSQLValues) { v.InitialStop = "" }},
		{"trade_journal_entries_quantity_required", func(v *journalSQLValues) { v.Quantity = "" }},
	} {
		v := validJournalSQLValues(800001 + int64(i))
		tc.mutate(&v)
		// insertJournalDirect casts the two columns without NULLIF.
		_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_entries
			(entry_id, version, owner_email, source, market, symbol, side, opened_at, entry_price, initial_stop, quantity, fee, currency)
			VALUES ($1, 1, $2, 'manual', 'kr', 'SYNTH', 'long', now(), 100, NULLIF($3, '')::numeric, NULLIF($4, '')::numeric, 0, 'KRW')`,
			v.EntryID, v.OwnerEmail, v.InitialStop, v.Quantity)
		if !journalRefused(err, tc.constraint) {
			t.Errorf("%s: %v", tc.constraint, err)
		}
	}
}

func TestTradeJournalSkipMigrationKeepsEntriesAndReverses(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	const version = "0020_trade_journal_skips"
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var skips Migration
	for _, m := range all {
		if m.Version == version {
			skips = m
			break
		}
		if _, err := s.applyOne(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	// A row stored before 0020 keeps its stop and quantity.
	if err := insertJournalDirect(ctx, s, validJournalSQLValues(900001)); err != nil {
		t.Fatal(err)
	}
	if applied, err := s.applyOne(ctx, skips); err != nil || !applied {
		t.Fatalf("apply = %v, %v", applied, err)
	}
	if err := s.MigrateDown(ctx, version); err != nil {
		t.Fatal(err)
	}
	var reversed bool
	if err := s.pool.QueryRow(ctx, `SELECT to_regclass('factortrail.trade_journal_skips') IS NULL AND
		(SELECT count(*) FROM information_schema.columns WHERE table_schema = 'factortrail'
		 AND table_name = 'trade_journal_entries' AND column_name IN ('initial_stop', 'quantity') AND is_nullable = 'NO') = 2`,
	).Scan(&reversed); err != nil || !reversed {
		t.Fatalf("reversed = %v, %v", reversed, err)
	}
}
