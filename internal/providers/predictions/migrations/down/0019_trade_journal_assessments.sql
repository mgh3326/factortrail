LOCK TABLE factortrail.trade_journal_assessments IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_assessments) THEN
        RAISE EXCEPTION 'trade journal assessment migration cannot be reversed while rows exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.trade_journal_assessments;
DROP FUNCTION factortrail.trade_journal_assessments_stamp();
DROP FUNCTION factortrail.trade_journal_assessments_append_only();
