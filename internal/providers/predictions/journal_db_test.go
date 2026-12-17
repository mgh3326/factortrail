package predictions

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

func journalDBRow() TradeJournalEntry {
	opened := time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC)
	closed := opened.Add(2 * time.Hour)
	return TradeJournalEntry{
		OwnerEmail: "owner@example.com", Source: "manual", SourceRef: "ref-1",
		Market: "kr", Symbol: "SYNTH", Side: "long",
		OpenedAt: opened, ClosedAt: &closed, EntryPrice: "100.5", ExitPrice: "120", InitialStop: "90.25",
		Targets:  []string{"110", "125.5"},
		TPLevels: []TradeJournalTPLevel{{Price: "110", Weight: "0.25"}, {Price: "125", Weight: "0.75"}},
		Quantity: "2.5", Fee: "1.5", Currency: "KRW", Emotion: "calm", Style: "swing",
		SetupTags:   []string{"order_block", "fvg"},
		EntryReason: "synthetic entry note", ExitReason: "synthetic exit note", Lesson: "synthetic lesson",
		ReviewState: "written",
	}
}

func journalRefused(err error, constraint string) bool {
	if err == nil {
		return false
	}
	var pgErr *pgconn.PgError
	return strings.Contains(err.Error(), constraint) || (errors.As(err, &pgErr) && pgErr.ConstraintName == constraint)
}

func TestTradeJournalStoreRoundTripAndVersioning(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	want := journalDBRow()
	first, err := s.SaveTradeJournalEntry(ctx, want)
	if err != nil {
		t.Fatal(err)
	}
	if first.EntryID <= 0 || first.Version != 1 || first.SavedAt.IsZero() {
		t.Fatalf("first save missing server metadata: %+v", first)
	}
	want.EntryID, want.Version, want.SavedAt = first.EntryID, 1, first.SavedAt
	if !reflect.DeepEqual(first, want) {
		t.Fatalf("first save = %+v, want %+v", first, want)
	}
	got, err := s.GetTradeJournalEntry(ctx, "owner@example.com", first.EntryID)
	if err != nil || !reflect.DeepEqual(got, first) {
		t.Fatalf("GetTradeJournalEntry = %+v, %v, want %+v", got, err, first)
	}
	if other, err := s.GetTradeJournalEntry(ctx, "other@example.com", first.EntryID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("another owner read entry: %+v, %v", other, err)
	}

	edited := journalDBRow()
	edited.EntryID = first.EntryID
	edited.Version = first.Version
	edited.Lesson = "revised synthetic lesson"
	secondVersion, err := s.SaveTradeJournalEntry(ctx, edited)
	if err != nil {
		t.Fatal(err)
	}
	if secondVersion.EntryID != first.EntryID || secondVersion.Version != 2 || secondVersion.Lesson != edited.Lesson {
		t.Fatalf("edit version = %+v", secondVersion)
	}
	got, err = s.GetTradeJournalEntry(ctx, "owner@example.com", first.EntryID)
	if err != nil || got.Version != 2 || got.Lesson != edited.Lesson {
		t.Fatalf("Get after edit = %+v, %v", got, err)
	}
	stale := journalDBRow()
	stale.EntryID = first.EntryID
	stale.Version = first.Version
	stale.Lesson = "stale synthetic lesson"
	if _, err := s.SaveTradeJournalEntry(ctx, stale); !errors.Is(err, ErrTradeJournalConflict) {
		t.Fatalf("stale edit error = %v, want ErrTradeJournalConflict", err)
	}
	got, err = s.GetTradeJournalEntry(ctx, "owner@example.com", first.EntryID)
	if err != nil || got.Version != 2 || got.Lesson != edited.Lesson {
		t.Fatalf("stale edit changed current entry = %+v, %v", got, err)
	}

	otherEntry := journalDBRow()
	otherEntry.Symbol = "OTHER"
	created, err := s.SaveTradeJournalEntry(ctx, otherEntry)
	if err != nil {
		t.Fatal(err)
	}
	if created.EntryID <= first.EntryID {
		t.Fatalf("entry ids did not advance: first %d new %d", first.EntryID, created.EntryID)
	}
	rows, err := s.ListTradeJournalEntries(ctx, "owner@example.com")
	if err != nil || len(rows) != 2 || rows[0].EntryID != created.EntryID || rows[1].EntryID != first.EntryID || rows[1].Version != 2 {
		t.Fatalf("ListTradeJournalEntries = %+v, %v", rows, err)
	}
	if rows, err := s.ListTradeJournalEntries(ctx, "other@example.com"); err != nil || len(rows) != 0 {
		t.Fatalf("another owner list = %+v, %v", rows, err)
	}
	if _, err := s.SaveTradeJournalEntry(ctx, func() TradeJournalEntry {
		e := edited
		e.EntryID = created.EntryID
		e.OwnerEmail = "other@example.com"
		return e
	}()); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("another owner edited entry: %v", err)
	}

	reviewed, err := s.ReviewTradeJournalEntry(ctx, "owner@example.com", first.EntryID)
	if err != nil {
		t.Fatal(err)
	}
	if reviewed.Version != 3 || reviewed.ReviewState != "reviewed" || reviewed.ReviewedAt == nil {
		t.Fatalf("review version = %+v", reviewed)
	}
	again, err := s.ReviewTradeJournalEntry(ctx, "owner@example.com", first.EntryID)
	if err != nil || again.Version != reviewed.Version || !reflect.DeepEqual(again, reviewed) {
		t.Fatalf("second review = %+v, %v; want unchanged %+v", again, err, reviewed)
	}
	var count, maxVersion int
	if err := s.pool.QueryRow(ctx, `SELECT count(*), max(version) FROM factortrail.trade_journal_entries WHERE entry_id = $1`,
		first.EntryID).Scan(&count, &maxVersion); err != nil || count != 3 || maxVersion != 3 {
		t.Fatalf("version rows after review = %d, max %d, %v; want 3, 3", count, maxVersion, err)
	}

	tombstone, err := s.DeleteTradeJournalEntry(ctx, "owner@example.com", first.EntryID)
	if err != nil {
		t.Fatal(err)
	}
	if tombstone.EntryID != first.EntryID || tombstone.Version != 4 || !tombstone.Deleted {
		t.Fatalf("tombstone = %+v", tombstone)
	}
	if _, err := s.GetTradeJournalEntry(ctx, "owner@example.com", first.EntryID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("Get deleted entry error = %v, want not found", err)
	}
	rows, err = s.ListTradeJournalEntries(ctx, "owner@example.com")
	if err != nil || len(rows) != 1 || rows[0].EntryID != created.EntryID {
		t.Fatalf("list after delete = %+v, %v", rows, err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*), max(version), bool_and(deleted)
		FROM factortrail.trade_journal_entries WHERE entry_id = $1`, first.EntryID).Scan(&count, &maxVersion, new(bool)); err != nil || count != 4 || maxVersion != 4 {
		t.Fatalf("tombstone rows = %d, max %d, %v; want 4, 4", count, maxVersion, err)
	}
	var deleted bool
	if err := s.pool.QueryRow(ctx, `SELECT deleted FROM factortrail.trade_journal_entries
		WHERE entry_id = $1 ORDER BY version DESC LIMIT 1`, first.EntryID).Scan(&deleted); err != nil || !deleted {
		t.Fatalf("latest version deleted = %v, %v", deleted, err)
	}
	edited.EntryID = first.EntryID
	if _, err := s.SaveTradeJournalEntry(ctx, edited); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("save after delete error = %v, want not found", err)
	}
	if _, err := s.DeleteTradeJournalEntry(ctx, "owner@example.com", first.EntryID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("second delete error = %v, want not found", err)
	}
	if _, err := s.ReviewTradeJournalEntry(ctx, "owner@example.com", first.EntryID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("review after delete error = %v, want not found", err)
	}
	if _, err := s.ReviewTradeJournalEntry(ctx, "other@example.com", created.EntryID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("another owner reviewed entry: %v", err)
	}
	for _, sql := range []string{
		"UPDATE factortrail.trade_journal_entries SET lesson = 'x'",
		"DELETE FROM factortrail.trade_journal_entries",
		"TRUNCATE factortrail.trade_journal_entries",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%q error = %v, want append-only refusal", sql, err)
		}
	}
}

func TestTradeJournalOwnerTagsRoundTripLimitAndRetire(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	const owner = "owner@example.com"
	first, err := s.AddTradeJournalTag(ctx, owner, "first setup")
	if err != nil {
		t.Fatal(err)
	}
	if first.ID <= 0 || first.Label != "first setup" || first.SavedAt.IsZero() || first.RetiredAt != nil {
		t.Fatalf("added tag = %+v", first)
	}
	tags, err := s.ListTradeJournalTags(ctx, owner)
	if err != nil || len(tags) != 1 || tags[0].ID != first.ID || tags[0].Label != first.Label {
		t.Fatalf("ListTradeJournalTags = %+v, %v", tags, err)
	}
	if _, err := s.AddTradeJournalTag(ctx, owner, "First Setup"); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate active tag error = %v, want ErrInvalid", err)
	}
	for _, bad := range []string{"fvg", "FVG", strings.Repeat("가", TradeJournalTagMaxLength+1), " spaced"} {
		if _, err := s.AddTradeJournalTag(ctx, owner, bad); err == nil || !errors.Is(err, ErrInvalid) {
			t.Errorf("bad tag %q error = %v, want ErrInvalid", bad, err)
		}
	}
	for i := range TradeJournalTagLimit - 1 {
		if _, err := s.AddTradeJournalTag(ctx, owner, "tag-"+string(rune('A'+i))); err != nil {
			t.Fatalf("tag %d: %v", i, err)
		}
	}
	if _, err := s.AddTradeJournalTag(ctx, owner, "over-limit"); err == nil || !errors.Is(err, ErrInvalid) {
		t.Fatalf("31st active tag error = %v, want ErrInvalid", err)
	}
	retired, err := s.RetireTradeJournalTag(ctx, owner, first.ID)
	if err != nil || retired.RetiredAt == nil || retired.ID != first.ID {
		t.Fatalf("retired tag = %+v, %v", retired, err)
	}
	tags, err = s.ListTradeJournalTags(ctx, owner)
	if err != nil || len(tags) != TradeJournalTagLimit-1 {
		t.Fatalf("list after retire = %d tags, %v; want %d", len(tags), err, TradeJournalTagLimit-1)
	}
	replacement, err := s.AddTradeJournalTag(ctx, owner, "first setup")
	if err != nil || replacement.ID == first.ID {
		t.Fatalf("re-add after retire = %+v, %v", replacement, err)
	}
	if _, err := s.RetireTradeJournalTag(ctx, owner, first.ID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("second retire error = %v, want not found", err)
	}
	if _, err := s.RetireTradeJournalTag(ctx, "other@example.com", replacement.ID); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("another owner retire error = %v, want not found", err)
	}
	if _, err := s.RetireTradeJournalTag(ctx, owner, replacement.ID+999); !errors.Is(err, ErrTradeJournalNotFound) {
		t.Fatalf("missing tag retire error = %v, want not found", err)
	}
	var retiredCount int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM factortrail.trade_journal_tags WHERE retired_at IS NOT NULL`).Scan(&retiredCount); err != nil || retiredCount != 1 {
		t.Fatalf("retired rows = %d, %v; want 1", retiredCount, err)
	}
	for _, sql := range []string{
		"UPDATE factortrail.trade_journal_tags SET label = 'renamed'",
		"DELETE FROM factortrail.trade_journal_tags",
		"TRUNCATE factortrail.trade_journal_tags",
	} {
		if _, err := s.pool.Exec(ctx, sql); err == nil || !strings.Contains(err.Error(), "insert and retire") {
			t.Errorf("%q error = %v, want insert and retire refusal", sql, err)
		}
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_tags (owner_email, label)
		VALUES ('direct@example.com', 'FVG')`); !journalRefused(err, "trade_journal_tags_label") {
		t.Errorf("direct fixed-key tag insert error = %v, want trade_journal_tags_label", err)
	}
}

type journalSQLValues struct {
	EntryID                            int64
	Version                            int
	OwnerEmail, Source                 string
	Market, Symbol, Side               string
	OpenedAt                           time.Time
	EntryPrice, ExitPrice, InitialStop string
	Targets                            []string
	TPJSON                             string
	Quantity, Fee, PnL, Currency       string
	Emotion, Style                     string
	SetupTags                          []string
	EntryReason, ExitReason, Lesson    string
	ReviewState                        string
}

func validJournalSQLValues(id int64) journalSQLValues {
	return journalSQLValues{
		EntryID: id, Version: 1, OwnerEmail: "direct@example.com", Source: "manual", Market: "kr", Symbol: "SYNTH",
		Side: "long", OpenedAt: time.Date(2026, 1, 5, 2, 0, 0, 0, time.UTC), EntryPrice: "100", ExitPrice: "120",
		InitialStop: "90", Targets: []string{"110", "125.5"},
		TPJSON: `[{"price":"110","weight":"0.5"},{"price":"120","weight":"0.5"}]`, Quantity: "2", Fee: "1",
		Currency: "KRW", Emotion: "calm", Style: "swing", SetupTags: []string{"order_block"},
		EntryReason: "entry", ExitReason: "exit", Lesson: "lesson", ReviewState: "written",
	}
}

func insertJournalDirect(ctx context.Context, s *Store, v journalSQLValues) error {
	if v.Targets == nil {
		v.Targets = []string{}
	}
	if v.SetupTags == nil {
		v.SetupTags = []string{}
	}
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_entries
		(entry_id, version, owner_email, source, market, symbol, side, opened_at, entry_price, exit_price,
		 initial_stop, targets, tp_levels, quantity, fee, pnl, currency, emotion, style, setup_tags,
		 entry_reason, exit_reason, lesson, review_state)
		VALUES ($1::bigint, $2::int, $3::text, $4::text, $5::text, $6::text, $7::text, $8::timestamptz,
		 $9::text::numeric, NULLIF($10::text, '')::numeric, $11::text::numeric,
		 ARRAY(SELECT x::numeric FROM unnest($12::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n),
		 $13::text::jsonb, $14::text::numeric, $15::text::numeric, NULLIF($16::text, '')::numeric,
		 $17::text, NULLIF($18::text, ''), NULLIF($19::text, ''), $20::text[], $21::text, $22::text, $23::text, $24::text)`,
		v.EntryID, v.Version, v.OwnerEmail, v.Source, v.Market, v.Symbol, v.Side, v.OpenedAt,
		v.EntryPrice, v.ExitPrice, v.InitialStop, v.Targets, v.TPJSON, v.Quantity, v.Fee, v.PnL,
		v.Currency, v.Emotion, v.Style, v.SetupTags, v.EntryReason, v.ExitReason, v.Lesson, v.ReviewState)
	return err
}

func TestTradeJournalDatabaseRefusesInvalidRows(t *testing.T) {
	s := migrated(t)
	ctx := context.Background()
	valid := validJournalSQLValues(700001)
	if err := insertJournalDirect(ctx, s, valid); err != nil {
		t.Fatalf("valid direct insert: %v", err)
	}
	for i, tc := range []struct {
		constraint string
		mutate     func(*journalSQLValues)
	}{
		{"trade_journal_entries_source", func(v *journalSQLValues) { v.Source = "broker" }},
		{"trade_journal_entries_market", func(v *journalSQLValues) { v.Market = "nasdaq" }},
		{"trade_journal_entries_side", func(v *journalSQLValues) { v.Side = "buy" }},
		{"trade_journal_entries_stop_side", func(v *journalSQLValues) { v.InitialStop = "101" }},
		{"trade_journal_entries_stop_side", func(v *journalSQLValues) { v.Side = "short"; v.InitialStop = "99" }},
		{"trade_journal_entries_entry_price", func(v *journalSQLValues) { v.EntryPrice = "0" }},
		{"trade_journal_entries_initial_stop", func(v *journalSQLValues) { v.InitialStop = "0" }},
		{"trade_journal_entries_exit_price", func(v *journalSQLValues) { v.ExitPrice = "-1" }},
		{"trade_journal_entries_quantity", func(v *journalSQLValues) { v.Quantity = "0" }},
		{"trade_journal_entries_fee", func(v *journalSQLValues) { v.Fee = "-1" }},
		{"trade_journal_entries_pnl", func(v *journalSQLValues) { v.PnL = "NaN" }},
		{"trade_journal_entries_targets", func(v *journalSQLValues) { v.Targets = []string{"110", "120", "130", "140"} }},
		{"trade_journal_entries_targets", func(v *journalSQLValues) { v.Targets = []string{"0"} }},
		{"trade_journal_entries_tp_levels", func(v *journalSQLValues) {
			v.TPJSON = `[{"price":"110","weight":"0.4"},{"price":"120","weight":"0.4"}]`
		}},
		{"trade_journal_entries_tp_levels", func(v *journalSQLValues) { v.TPJSON = `[{"price":"x","weight":"1"}]` }},
		{"trade_journal_entries_emotion", func(v *journalSQLValues) { v.Emotion = "happy" }},
		{"trade_journal_entries_style", func(v *journalSQLValues) { v.Style = "day" }},
		{"trade_journal_entries_setup_tags", func(v *journalSQLValues) { v.SetupTags = []string{"unknown"} }},
		{"trade_journal_entries_setup_tags", func(v *journalSQLValues) { v.SetupTags = []string{strings.Repeat("가", TradeJournalTagMaxLength+1)} }},
		{"trade_journal_entries_reasons", func(v *journalSQLValues) { v.Lesson = strings.Repeat("가", TradeJournalTextMax+1) }},
		{"trade_journal_entries_review", func(v *journalSQLValues) { v.ReviewState = "done" }},
		{"trade_journal_entries_version", func(v *journalSQLValues) { v.Version = 2 }},
	} {
		values := validJournalSQLValues(700002 + int64(i))
		tc.mutate(&values)
		if err := insertJournalDirect(ctx, s, values); !journalRefused(err, tc.constraint) {
			t.Errorf("%s case %d: error = %v, want %s", tc.constraint, i, err, tc.constraint)
		}
	}
}
