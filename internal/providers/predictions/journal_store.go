package predictions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// journalOwnerExpr matches an owner email case-insensitively, the same way
// the practice tables do. The right side is normalised once by translate, so
// the expression index on the left still applies.
const journalOwnerExpr = "translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')"

// journalLockBase keeps an entry's version append serialised apart from every
// other advisory key this schema uses.
const journalLockBase int64 = 0x7b_0000_0000_0000

var tradeJournalColumns = `entry_id, version, owner_email, source, COALESCE(source_ref, ''),
	market, symbol, side, opened_at, closed_at, entry_price::text, COALESCE(exit_price::text, ''),
	COALESCE(initial_stop::text, ''), COALESCE(array_to_json(targets)::text, '[]'), COALESCE(tp_levels::text, '[]'),
	COALESCE(quantity::text, ''), fee::text, COALESCE(pnl::text, ''), currency, COALESCE(emotion, ''), COALESCE(style, ''),
	setup_tags, entry_reason, exit_reason, lesson, review_state, reviewed_at, saved_at, deleted,
	` + criterionRefColumns("trade_journal_entries") + ", COALESCE(to_jsonb(trade_journal_entries)->>'operator_metadata', '{}')"

func insertTradeJournalVersionSQL(refNames, refValues string) string {
	return `INSERT INTO factortrail.trade_journal_entries
	(entry_id, version, owner_email, source, source_ref, market, symbol, side, opened_at, closed_at,
	 entry_price, exit_price, initial_stop, targets, tp_levels, quantity, fee, pnl, currency, emotion, style,
	 setup_tags, entry_reason, exit_reason, lesson, review_state, deleted` + refNames + `)
	VALUES ($1::bigint, $2::int, $3::text, $4::text, NULLIF($5::text, ''), $6::text, $7::text, $8::text,
	 $9::timestamptz, $10::timestamptz, $11::text::numeric, NULLIF($12::text, '')::numeric, NULLIF($13::text, '')::numeric,
	 ARRAY(SELECT x::numeric FROM unnest($14::text[]) WITH ORDINALITY AS t(x, n) ORDER BY n),
	 $15::text::jsonb, NULLIF($16::text, '')::numeric, $17::text::numeric, NULLIF($18::text, '')::numeric, $19::text,
	 NULLIF($20::text, ''), NULLIF($21::text, ''), $22::text[], $23::text, $24::text, $25::text, $26::text, $27::boolean` + refValues + `)
	RETURNING ` + tradeJournalColumns
}

type tradeJournalScanner interface {
	Scan(dest ...any) error
}

func scanTradeJournalEntry(r tradeJournalScanner) (TradeJournalEntry, error) {
	var e TradeJournalEntry
	var targetJSON, tpJSON, metadataJSON string
	var closedAt, reviewedAt *time.Time
	err := r.Scan(&e.EntryID, &e.Version, &e.OwnerEmail, &e.Source, &e.SourceRef,
		&e.Market, &e.Symbol, &e.Side, &e.OpenedAt, &closedAt, &e.EntryPrice, &e.ExitPrice,
		&e.InitialStop, &targetJSON, &tpJSON, &e.Quantity, &e.Fee, &e.PnL, &e.Currency,
		&e.Emotion, &e.Style, &e.SetupTags, &e.EntryReason, &e.ExitReason, &e.Lesson,
		&e.ReviewState, &reviewedAt, &e.SavedAt, &e.Deleted,
		&e.Criterion.Key, &e.Criterion.Version, &metadataJSON)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	var targets []json.Number
	if err := json.Unmarshal([]byte(targetJSON), &targets); err != nil {
		return TradeJournalEntry{}, err
	}
	for _, target := range targets {
		e.Targets = append(e.Targets, target.String())
	}
	if err := json.Unmarshal([]byte(tpJSON), &e.TPLevels); err != nil {
		return TradeJournalEntry{}, err
	}
	var meta tradeJournalMetadata
	if err := json.Unmarshal([]byte(metadataJSON), &meta); err != nil {
		return TradeJournalEntry{}, err
	}
	e.Regime = meta.Regime
	e.CostUnknown = meta.CostUnknown != nil && *meta.CostUnknown
	// A live version without the key predates the cost confirmation; its costs were never confirmed.
	if e.Source == "live" && meta.CostUnknown == nil {
		e.CostUnknown = true
	}
	e.Plan, e.PlanLockedAt, e.OperatorReview = meta.Plan, meta.PlanLockedAt, meta.OperatorReview
	e.OpenedAt = e.OpenedAt.UTC()
	e.SavedAt = e.SavedAt.UTC()
	if closedAt != nil {
		c := closedAt.UTC()
		e.ClosedAt = &c
	}
	if reviewedAt != nil {
		r := reviewedAt.UTC()
		e.ReviewedAt = &r
	}
	return e, nil
}

func scanTradeJournalTag(r tradeJournalScanner) (TradeJournalTag, error) {
	var t TradeJournalTag
	err := r.Scan(&t.ID, &t.OwnerEmail, &t.Label, &t.SavedAt, &t.RetiredAt)
	if err != nil {
		return TradeJournalTag{}, err
	}
	t.SavedAt = t.SavedAt.UTC()
	if t.RetiredAt != nil {
		r := t.RetiredAt.UTC()
		t.RetiredAt = &r
	}
	return t, nil
}

func insertTradeJournalVersion(ctx context.Context, tx pgx.Tx, entry TradeJournalEntry) (TradeJournalEntry, error) {
	if entry.SetupTags == nil {
		entry.SetupTags = []string{}
	}
	if entry.Targets == nil {
		entry.Targets = []string{}
	}
	levels := entry.TPLevels
	if levels == nil {
		levels = []TradeJournalTPLevel{}
	}
	tpJSON, err := json.Marshal(levels)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	var closedAt *time.Time
	if entry.ClosedAt != nil {
		c := entry.ClosedAt.UTC()
		closedAt = &c
	}
	refNames, refValues, refArgs := entry.Criterion.columns(27)
	args := append([]any{entry.EntryID, entry.Version, entry.OwnerEmail, entry.Source, entry.SourceRef, entry.Market, entry.Symbol,
		entry.Side, entry.OpenedAt.UTC(), closedAt, entry.EntryPrice, entry.ExitPrice, entry.InitialStop,
		entry.Targets, string(tpJSON), entry.Quantity, entry.Fee, entry.PnL, entry.Currency, entry.Emotion,
		entry.Style, entry.SetupTags, entry.EntryReason, entry.ExitReason, entry.Lesson, entry.ReviewState, entry.Deleted}, refArgs...)
	meta := tradeJournalMetadata{Plan: entry.Plan, PlanLockedAt: entry.PlanLockedAt, OperatorReview: entry.OperatorReview, Regime: entry.Regime}
	if entry.Source == "live" {
		meta.CostUnknown = &entry.CostUnknown
	}
	if meta != (tradeJournalMetadata{}) {
		data, err := json.Marshal(meta)
		if err != nil {
			return TradeJournalEntry{}, err
		}
		refNames += ", operator_metadata"
		refValues += fmt.Sprintf(", $%d::text::jsonb", len(args)+1)
		args = append(args, string(data))
	}
	stored, err := scanTradeJournalEntry(tx.QueryRow(ctx, insertTradeJournalVersionSQL(refNames, refValues), args...))
	if err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	return stored, nil
}

// tradeJournalOwnerLabels returns every owner-defined label, active or
// retired, for validating setup_tags.
func (s *Store) tradeJournalOwnerLabels(ctx context.Context, owner string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT label FROM factortrail.trade_journal_tags
		WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		ORDER BY id`, owner)
	if err != nil {
		return nil, mapError(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (string, error) {
		var label string
		err := r.Scan(&label)
		return label, err
	})
}

func latestTradeJournalTx(ctx context.Context, tx pgx.Tx, owner string, entryID int64) (TradeJournalEntry, error) {
	entry, err := scanTradeJournalEntry(tx.QueryRow(ctx, `SELECT `+tradeJournalColumns+`
		FROM factortrail.trade_journal_entries
		WHERE entry_id = $1
		  AND `+journalOwnerExpr+` = translate($2::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		ORDER BY version DESC LIMIT 1`, entryID, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	if err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	return entry, nil
}

// SaveTradeJournalEntry appends a version row. A zero EntryID creates a new
// entry id and version 1; a known EntryID appends version+1 under the entry's
// advisory lock, requiring the same owner, a non-deleted current row, and
// entry.Version equal to the current version (ErrTradeJournalConflict when
// the edit was based on an older version). A new live or practice entry is
// refused with ErrTradeJournalDuplicate while its item still has one.
func (s *Store) SaveTradeJournalEntry(ctx context.Context, entry TradeJournalEntry) (TradeJournalEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	var ownerTags []string
	if len(entry.SetupTags) > 0 {
		var err error
		ownerTags, err = s.tradeJournalOwnerLabels(ctx, entry.OwnerEmail)
		if err != nil {
			return TradeJournalEntry{}, err
		}
	}
	if err := validateTradeJournalOwner(entry.OwnerEmail); err != nil {
		return TradeJournalEntry{}, err
	}
	if err := entry.OperatorReview.validate(); err != nil {
		return TradeJournalEntry{}, err
	}
	entry.Deleted = false
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var current TradeJournalEntry
	if entry.EntryID != 0 {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", journalLockBase+entry.EntryID); err != nil {
			return TradeJournalEntry{}, mapError(err)
		}
		current, err = latestTradeJournalTx(ctx, tx, entry.OwnerEmail, entry.EntryID)
		if err != nil {
			return TradeJournalEntry{}, err
		}
		if current.Deleted {
			return TradeJournalEntry{}, ErrTradeJournalNotFound
		}
		if entry.Version != current.Version {
			return TradeJournalEntry{}, ErrTradeJournalConflict
		}
		entry.OwnerEmail = current.OwnerEmail
		if entry.Regime == "" {
			entry.Regime = current.Regime
		}
		entry.Version = current.Version + 1
	}
	// Keep default metadata empty for legacy entries. An explicitly cleared
	// regime on a classified entry still needs a nonempty metadata snapshot.
	if entry.Regime == TradeJournalUnknownRegime && current.Regime == "" {
		entry.Regime = ""
	}
	// PostgreSQL stores timestamptz to microsecond precision.
	entry.OpenedAt = entry.OpenedAt.Truncate(time.Microsecond)
	if err := applyJournalPlan(&entry, current, time.Now().UTC().Truncate(time.Microsecond)); err != nil {
		return TradeJournalEntry{}, err
	}
	if err := entry.Validate(ownerTags); err != nil {
		return TradeJournalEntry{}, err
	}
	if entry.EntryID == 0 {
		if entry.Source != "manual" && entry.SourceRef != "" {
			if err := checkNewTradeJournalItem(ctx, tx, entry); err != nil {
				return TradeJournalEntry{}, err
			}
		}
		if err := tx.QueryRow(ctx, "SELECT nextval('factortrail.trade_journal_entry_id_seq'::regclass)").Scan(&entry.EntryID); err != nil {
			return TradeJournalEntry{}, mapError(err)
		}
		entry.Version = 1
	}
	stored, err := insertTradeJournalVersion(ctx, tx, entry)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	return stored, nil
}

// GetTradeJournalEntry returns the current version, or ErrTradeJournalNotFound
// when the entry is missing, belongs to another owner, or is a tombstone.
func (s *Store) GetTradeJournalEntry(ctx context.Context, owner string, entryID int64) (TradeJournalEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return getTradeJournalEntry(ctx, s.pool, owner, entryID)
}

func getTradeJournalEntry(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, owner string, entryID int64) (TradeJournalEntry, error) {
	if entryID <= 0 {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	entry, err := scanTradeJournalEntry(q.QueryRow(ctx, `SELECT `+tradeJournalColumns+`
		FROM factortrail.trade_journal_entries
		WHERE entry_id = $1
		  AND `+journalOwnerExpr+` = translate($2::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		ORDER BY version DESC LIMIT 1`, entryID, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	if err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	if entry.Deleted {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	return entry, nil
}

// ListTradeJournalEntries returns the current version of every non-deleted
// entry for owner, newest entry id first.
func (s *Store) ListTradeJournalEntries(ctx context.Context, owner string) ([]TradeJournalEntry, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	return listTradeJournalEntries(ctx, s.pool, owner)
}

func listTradeJournalEntries(ctx context.Context, q journalCycleReader, owner string) ([]TradeJournalEntry, error) {
	rows, err := q.Query(ctx, `SELECT * FROM (
		SELECT DISTINCT ON (entry_id) `+tradeJournalColumns+`
		FROM factortrail.trade_journal_entries
		WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		ORDER BY entry_id, version DESC
	) e WHERE NOT deleted ORDER BY entry_id DESC`, owner)
	if err != nil {
		return nil, mapError(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TradeJournalEntry, error) {
		return scanTradeJournalEntry(r)
	})
}

// ReviewTradeJournalEntry appends a version with review_state reviewed. A
// current version that is already reviewed is returned without a new row.
func (s *Store) ReviewTradeJournalEntry(ctx context.Context, owner string, entryID int64) (TradeJournalEntry, error) {
	return s.reviewTradeJournalEntry(ctx, owner, entryID, 0, nil)
}

// SaveTradeJournalReview appends the operator's checklist and one change under
// the same lock as the transition to reviewed.
func (s *Store) SaveTradeJournalReview(ctx context.Context, owner string, entryID int64, version int, review TradeJournalOperatorReview) (TradeJournalEntry, error) {
	if version <= 0 {
		return TradeJournalEntry{}, invalid("base version is required")
	}
	if err := review.validate(); err != nil {
		return TradeJournalEntry{}, err
	}
	return s.reviewTradeJournalEntry(ctx, owner, entryID, version, &review)
}

func (s *Store) reviewTradeJournalEntry(ctx context.Context, owner string, entryID int64, version int, review *TradeJournalOperatorReview) (TradeJournalEntry, error) {
	if entryID <= 0 {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", journalLockBase+entryID); err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	current, err := latestTradeJournalTx(ctx, tx, owner, entryID)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	if current.Deleted {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	if version > 0 && current.Version != version {
		return TradeJournalEntry{}, ErrTradeJournalConflict
	}
	if current.ReviewState == "reviewed" && review == nil {
		return current, nil
	}
	if current.InitialStop == "" {
		return TradeJournalEntry{}, invalid("initial_stop is required before review")
	}
	current.Version++
	current.ReviewState = "reviewed"
	current.ReviewedAt = nil
	if review != nil {
		current.OperatorReview = review
	}
	stored, err := insertTradeJournalVersion(ctx, tx, current)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	return stored, nil
}

// DeleteTradeJournalEntry appends a tombstone version. A deleted entry is
// absent from Get and List and its chain cannot be appended to again.
func (s *Store) DeleteTradeJournalEntry(ctx context.Context, owner string, entryID int64) (TradeJournalEntry, error) {
	if entryID <= 0 {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock($1::bigint)", journalLockBase+entryID); err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	current, err := latestTradeJournalTx(ctx, tx, owner, entryID)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	if current.Deleted {
		return TradeJournalEntry{}, ErrTradeJournalNotFound
	}
	current.Version++
	current.Deleted = true
	stored, err := insertTradeJournalVersion(ctx, tx, current)
	if err != nil {
		return TradeJournalEntry{}, err
	}
	if err := tx.Commit(ctx); err != nil {
		return TradeJournalEntry{}, mapError(err)
	}
	return stored, nil
}

// ListTradeJournalTags returns the owner's active tags in insertion order.
func (s *Store) ListTradeJournalTags(ctx context.Context, owner string) ([]TradeJournalTag, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT id, owner_email, label, saved_at, retired_at
		FROM factortrail.trade_journal_tags
		WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		  AND retired_at IS NULL
		ORDER BY id`, owner)
	if err != nil {
		return nil, mapError(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TradeJournalTag, error) {
		return scanTradeJournalTag(r)
	})
}

// AddTradeJournalTag appends an active owner tag. One owner may hold at most
// TradeJournalTagLimit active tags and an active label is unique per owner.
func (s *Store) AddTradeJournalTag(ctx context.Context, owner, label string) (TradeJournalTag, error) {
	if err := validateTradeJournalOwner(owner); err != nil {
		return TradeJournalTag{}, err
	}
	if err := ValidateTradeJournalTagLabel(label); err != nil {
		return TradeJournalTag{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(1718895476, hashtext(lower(btrim($1::text))))",
		strings.TrimSpace(owner)); err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	var count int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM factortrail.trade_journal_tags
		WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		  AND retired_at IS NULL`, strings.TrimSpace(owner)).Scan(&count); err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	if count >= TradeJournalTagLimit {
		return TradeJournalTag{}, invalid("at most %d active tags per owner", TradeJournalTagLimit)
	}
	var duplicate bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM factortrail.trade_journal_tags
		WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		  AND retired_at IS NULL AND lower(label) = lower($2::text))`,
		strings.TrimSpace(owner), label).Scan(&duplicate); err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	if duplicate {
		return TradeJournalTag{}, invalid("an active tag with that label already exists")
	}
	tag, err := scanTradeJournalTag(tx.QueryRow(ctx, `INSERT INTO factortrail.trade_journal_tags (owner_email, label)
		VALUES ($1::text, $2::text)
		RETURNING id, owner_email, label, saved_at, retired_at`, strings.TrimSpace(owner), label))
	if err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	if err := tx.Commit(ctx); err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	return tag, nil
}

// RetireTradeJournalTag retires one active tag of owner. The row stays in the
// append-only table and is hidden from ListTradeJournalTags.
func (s *Store) RetireTradeJournalTag(ctx context.Context, owner string, id int64) (TradeJournalTag, error) {
	if id <= 0 {
		return TradeJournalTag{}, ErrTradeJournalNotFound
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	tag, err := scanTradeJournalTag(s.pool.QueryRow(ctx, `UPDATE factortrail.trade_journal_tags
		SET retired_at = clock_timestamp()
		WHERE id = $1
		  AND `+journalOwnerExpr+` = translate($2::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		  AND retired_at IS NULL
		RETURNING id, owner_email, label, saved_at, retired_at`, id, owner))
	if errors.Is(err, pgx.ErrNoRows) {
		return TradeJournalTag{}, ErrTradeJournalNotFound
	}
	if err != nil {
		return TradeJournalTag{}, mapError(err)
	}
	return tag, nil
}
