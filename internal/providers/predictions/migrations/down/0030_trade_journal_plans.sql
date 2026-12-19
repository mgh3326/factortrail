DROP TABLE factortrail.trade_journal_non_entries;
DROP FUNCTION factortrail.trade_journal_non_entries_append_only();
-- The down migration aborts atomically if a risk-percent entry has no quantity.
ALTER TABLE factortrail.trade_journal_entries
    DROP CONSTRAINT trade_journal_entries_quantity_required,
    DROP COLUMN operator_metadata,
    ADD CONSTRAINT trade_journal_entries_quantity_required
        CHECK (quantity IS NOT NULL OR source = 'practice');
