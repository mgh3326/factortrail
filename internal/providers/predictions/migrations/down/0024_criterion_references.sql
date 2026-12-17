LOCK TABLE factortrail.chart_practice_top_down, factortrail.trade_journal_entries IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_top_down WHERE criterion_key IS NOT NULL) OR
       EXISTS (SELECT 1 FROM factortrail.trade_journal_entries WHERE criterion_key IS NOT NULL) THEN
        RAISE EXCEPTION 'criterion references migration cannot be reversed while rows name a criterion'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TRIGGER criterion_reference ON factortrail.chart_practice_top_down;
DROP TRIGGER criterion_reference ON factortrail.trade_journal_entries;
DROP FUNCTION factortrail.criterion_reference_ok();
ALTER TABLE factortrail.chart_practice_top_down DROP CONSTRAINT chart_practice_top_down_criterion_pair,
    DROP COLUMN criterion_key, DROP COLUMN criterion_version;
ALTER TABLE factortrail.trade_journal_entries DROP CONSTRAINT trade_journal_entries_criterion_pair,
    DROP COLUMN criterion_key, DROP COLUMN criterion_version;
