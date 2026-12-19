LOCK TABLE factortrail.trade_journal_entries IN ACCESS EXCLUSIVE MODE;
LOCK TABLE factortrail.trade_journal_non_entries IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.trade_journal_non_entries WHERE regime <> 'unknown')
        OR EXISTS (SELECT 1 FROM factortrail.trade_journal_entries
                   WHERE operator_metadata ?| ARRAY['regime', 'cost_unknown']) THEN
        RAISE EXCEPTION 'journal regime migration cannot be reversed while setup metadata exists'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.trade_journal_non_entries DROP COLUMN regime;

CREATE OR REPLACE FUNCTION factortrail.trade_journal_require_operator_metadata() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF NEW.operator_metadata = '{}'::jsonb AND EXISTS (
        SELECT 1 FROM factortrail.trade_journal_entries
        WHERE entry_id = NEW.entry_id AND version = NEW.version - 1
          AND operator_metadata <> '{}'::jsonb
    ) THEN
        RAISE EXCEPTION 'journal version must retain operator metadata'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_require_operator_metadata';
    END IF;
    RETURN NEW;
END
$$;
