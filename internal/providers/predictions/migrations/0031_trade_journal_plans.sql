ALTER TABLE factortrail.trade_journal_entries
    ADD COLUMN operator_metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD CONSTRAINT trade_journal_operator_metadata_object CHECK (jsonb_typeof(operator_metadata) = 'object');

ALTER TABLE factortrail.trade_journal_entries
    DROP CONSTRAINT trade_journal_entries_quantity_required,
    ADD CONSTRAINT trade_journal_entries_quantity_required CHECK (
        quantity IS NOT NULL OR source = 'practice'
        OR (source = 'manual' AND COALESCE(operator_metadata #>> '{plan,risk_pct}', '') <> '')
    );

ALTER TABLE factortrail.trade_journal_entries
    ALTER COLUMN entry_price DROP NOT NULL,
    ADD CONSTRAINT trade_journal_entries_entry_price_required CHECK (
        entry_price IS NOT NULL OR (source = 'manual' AND
            jsonb_typeof(operator_metadata #> '{plan,entry_levels}') IS NOT DISTINCT FROM 'array')
    );

-- Previous images omit operator_metadata when they append journal versions.
CREATE FUNCTION factortrail.trade_journal_require_operator_metadata() RETURNS trigger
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

CREATE TRIGGER trade_journal_require_operator_metadata BEFORE INSERT ON factortrail.trade_journal_entries
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_require_operator_metadata();
ALTER TABLE factortrail.trade_journal_entries ENABLE ALWAYS TRIGGER trade_journal_require_operator_metadata;

CREATE TABLE factortrail.trade_journal_non_entries (
    id bigint PRIMARY KEY DEFAULT nextval('factortrail.trade_journal_entry_id_seq'::regclass),
    owner_email text NOT NULL CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    symbol text NOT NULL CHECK (char_length(btrim(symbol)) BETWEEN 1 AND 64),
    tf text NOT NULL CHECK (tf IN ('15m', '1h', '4h', '12h', '1d')),
    considered_at timestamptz NOT NULL,
    setup_tags text[] NOT NULL CHECK (cardinality(setup_tags) <= 10),
    reason text NOT NULL CHECK (reason IN ('rule_kept_skip', 'missed', 'other')),
    note text NOT NULL CHECK (char_length(note) <= 2000),
    saved_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE INDEX trade_journal_non_entries_owner ON factortrail.trade_journal_non_entries
    (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), id DESC);

CREATE TRIGGER trade_journal_non_entries_setup_tags_ok BEFORE INSERT ON factortrail.trade_journal_non_entries
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_entries_setup_tags_ok();
ALTER TABLE factortrail.trade_journal_non_entries ENABLE ALWAYS TRIGGER trade_journal_non_entries_setup_tags_ok;

CREATE FUNCTION factortrail.trade_journal_non_entries_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_journal_non_entries is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER trade_journal_non_entries_append_only BEFORE UPDATE OR DELETE OR TRUNCATE
    ON factortrail.trade_journal_non_entries FOR EACH STATEMENT
    EXECUTE FUNCTION factortrail.trade_journal_non_entries_append_only();
ALTER TABLE factortrail.trade_journal_non_entries ENABLE ALWAYS TRIGGER trade_journal_non_entries_append_only;
