package predictions

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// journalItemLockClass is the advisory-lock class that serialises new entries
// of one upstream item.
const journalItemLockClass = 1718895477

// checkNewTradeJournalItem refuses a second entry for one upstream item. The
// lock is held until tx ends, so two saves cannot both pass.
func checkNewTradeJournalItem(ctx context.Context, tx pgx.Tx, entry TradeJournalEntry) error {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1::int,
		hashtext(lower($2::text) || chr(31) || $3::text || chr(31) || $4::text))`,
		journalItemLockClass, entry.OwnerEmail, entry.Source, entry.SourceRef); err != nil {
		return mapError(err)
	}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (
		SELECT 1 FROM (
			SELECT DISTINCT ON (entry_id) source, source_ref, deleted
			FROM factortrail.trade_journal_entries
			WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
			ORDER BY entry_id, version DESC
		) e WHERE NOT e.deleted AND e.source = $2::text AND e.source_ref = $3::text)`,
		entry.OwnerEmail, entry.Source, entry.SourceRef).Scan(&exists); err != nil {
		return mapError(err)
	}
	if exists {
		return ErrTradeJournalDuplicate
	}
	return nil
}

// ListTradeJournalSkips returns the items that are skipped now, newest first.
func (s *Store) ListTradeJournalSkips(ctx context.Context, owner string) ([]TradeJournalSkip, error) {
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	rows, err := s.pool.Query(ctx, `SELECT source, source_ref, saved_at FROM (
		SELECT DISTINCT ON (source, source_ref) id, source, source_ref, skipped, saved_at
		FROM factortrail.trade_journal_skips
		WHERE `+journalOwnerExpr+` = translate($1::text, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
		ORDER BY source, source_ref, id DESC
	) e WHERE skipped ORDER BY id DESC`, owner)
	if err != nil {
		return nil, mapError(err)
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (TradeJournalSkip, error) {
		var skip TradeJournalSkip
		err := r.Scan(&skip.Source, &skip.Ref, &skip.SavedAt)
		skip.SavedAt = skip.SavedAt.UTC()
		return skip, err
	})
}

// SaveTradeJournalSkips appends one row per item in one transaction: skipped
// true takes the items off the pending queue, false puts them back.
func (s *Store) SaveTradeJournalSkips(ctx context.Context, owner string, items []TradeJournalRef, skipped bool) error {
	if err := validateTradeJournalOwner(owner); err != nil {
		return err
	}
	sources, refs := make([]string, len(items)), make([]string, len(items))
	for i, item := range items {
		if err := item.Validate(); err != nil {
			return err
		}
		sources[i], refs[i] = item.Source, item.Ref
	}
	if len(items) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	// One statement is one transaction: all items are stored or none.
	_, err := s.pool.Exec(ctx, `INSERT INTO factortrail.trade_journal_skips (owner_email, source, source_ref, skipped)
		SELECT $1::text, t.source, t.source_ref, $4::boolean
		FROM unnest($2::text[], $3::text[]) AS t(source, source_ref)`, owner, sources, refs, skipped)
	if err != nil {
		return mapError(err)
	}
	return nil
}
