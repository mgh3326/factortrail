package predictions

import (
	"context"
	"testing"
	"time"
)

// An older writer appended a live version without the cost_unknown key. A
// review that appends the next version must keep its costs unknown.
func TestTradeJournalLegacyLiveVersionKeepsCostsUnknownOnReview(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	const owner = "owner@example.com"
	opened := time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC)
	var entryID int64
	if err := s.pool.QueryRow(ctx, "SELECT nextval('factortrail.trade_journal_entry_id_seq'::regclass)").Scan(&entryID); err != nil {
		t.Fatal(err)
	}
	// Version 1 with the default empty operator_metadata: no cost_unknown key.
	if _, err := s.pool.Exec(ctx, insertTradeJournalVersionSQL("", ""),
		entryID, 1, owner, "live", "legacy-live-1", "kr", "SYNTH", "long", opened, nil,
		"100", "", "90", []string{}, "[]", "2", "0", "", "KRW", "", "", []string{}, "", "", "", "draft", false); err != nil {
		t.Fatal(err)
	}
	before, err := s.GetTradeJournalEntry(ctx, owner, entryID)
	if err != nil || !before.CostUnknown {
		t.Fatalf("legacy live version = %+v, %v; want costs unknown", before, err)
	}
	reviewed, err := s.ReviewTradeJournalEntry(ctx, owner, entryID)
	if err != nil || reviewed.Version != 2 || reviewed.ReviewState != "reviewed" || !reviewed.CostUnknown {
		t.Fatalf("review = %+v, %v; want version 2 reviewed with costs unknown", reviewed, err)
	}
	stored, err := s.GetTradeJournalEntry(ctx, owner, entryID)
	if err != nil || !stored.CostUnknown {
		t.Fatalf("stored after review = %+v, %v; want costs unknown", stored, err)
	}
}
