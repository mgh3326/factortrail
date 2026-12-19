LOCK TABLE factortrail.trade_journal_entries, factortrail.trade_journal_non_entries IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_non_entries)
        OR EXISTS (SELECT 1 FROM factortrail.trade_journal_entries WHERE operator_metadata <> '{}'::jsonb) THEN
        RAISE EXCEPTION 'journal plan migration cannot be reversed while operator records exist';
    END IF;
END
$$;

DROP TABLE factortrail.trade_journal_non_entries;
DROP FUNCTION factortrail.trade_journal_non_entries_append_only();
DROP TRIGGER trade_journal_require_operator_metadata ON factortrail.trade_journal_entries;
DROP FUNCTION factortrail.trade_journal_require_operator_metadata();
ALTER TABLE factortrail.trade_journal_entries
    ALTER COLUMN entry_price SET NOT NULL,
    DROP CONSTRAINT trade_journal_entries_entry_price_required,
    DROP CONSTRAINT trade_journal_entries_quantity_required,
    DROP COLUMN operator_metadata,
    ADD CONSTRAINT trade_journal_entries_quantity_required
        CHECK (quantity IS NOT NULL OR source = 'practice');
