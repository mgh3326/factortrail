LOCK TABLE factortrail.trade_journal_entries, factortrail.trade_journal_skips IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_skips) OR
       EXISTS (SELECT 1 FROM factortrail.trade_journal_entries WHERE initial_stop IS NULL OR quantity IS NULL) THEN
        RAISE EXCEPTION 'trade journal skip migration cannot be reversed while rows use it'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.trade_journal_entries DROP CONSTRAINT trade_journal_entries_stop_required;
ALTER TABLE factortrail.trade_journal_entries DROP CONSTRAINT trade_journal_entries_quantity_required;
ALTER TABLE factortrail.trade_journal_entries ALTER COLUMN initial_stop SET NOT NULL;
ALTER TABLE factortrail.trade_journal_entries ALTER COLUMN quantity SET NOT NULL;
DROP TABLE factortrail.trade_journal_skips;
DROP FUNCTION factortrail.trade_journal_skips_stamp();
DROP FUNCTION factortrail.trade_journal_skips_append_only();
