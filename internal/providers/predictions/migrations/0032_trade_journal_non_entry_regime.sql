ALTER TABLE factortrail.trade_journal_non_entries
    ADD COLUMN regime text NOT NULL DEFAULT 'unknown',
    ADD CONSTRAINT trade_journal_non_entries_regime_check CHECK (regime IN ('trend', 'range', 'unknown'));

-- Older writers can append nonempty metadata without fields they do not know.
CREATE OR REPLACE FUNCTION factortrail.trade_journal_require_operator_metadata() RETURNS trigger
LANGUAGE plpgsql
AS $$
DECLARE
    previous_metadata jsonb;
BEGIN
    SELECT operator_metadata INTO previous_metadata
    FROM factortrail.trade_journal_entries
    WHERE entry_id = NEW.entry_id AND version = NEW.version - 1;

    IF NEW.operator_metadata = '{}'::jsonb AND previous_metadata - ARRAY['regime', 'cost_unknown'] <> '{}'::jsonb THEN
        RAISE EXCEPTION 'journal version must retain operator metadata'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_require_operator_metadata';
    END IF;
    IF previous_metadata ? 'regime' AND NOT (NEW.operator_metadata ? 'regime') THEN
        NEW.operator_metadata := NEW.operator_metadata || jsonb_build_object('regime', previous_metadata->'regime');
    END IF;
    IF previous_metadata ? 'cost_unknown' AND NOT (NEW.operator_metadata ? 'cost_unknown') THEN
        NEW.operator_metadata := NEW.operator_metadata || jsonb_build_object('cost_unknown', previous_metadata->'cost_unknown');
    END IF;
    RETURN NEW;
END
$$;
