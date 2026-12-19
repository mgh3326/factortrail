LOCK TABLE factortrail.trade_journal_non_entries IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_non_entries WHERE regime <> 'unknown') THEN
        RAISE EXCEPTION 'journal regime migration cannot be reversed while classified non-entries exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.trade_journal_non_entries DROP COLUMN regime;
