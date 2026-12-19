ALTER TABLE factortrail.trade_journal_entries
    ADD COLUMN operator_metadata jsonb NOT NULL DEFAULT '{}'::jsonb,
    ADD CONSTRAINT trade_journal_operator_metadata_object CHECK (jsonb_typeof(operator_metadata) = 'object');

ALTER TABLE factortrail.trade_journal_entries
    DROP CONSTRAINT trade_journal_entries_quantity_required,
    ADD CONSTRAINT trade_journal_entries_quantity_required CHECK (
        quantity IS NOT NULL OR source = 'practice'
        OR (source = 'manual' AND COALESCE(operator_metadata #>> '{plan,risk_pct}', '') <> '')
    );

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

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'ft_serve') THEN
        GRANT SELECT, INSERT ON factortrail.trade_journal_non_entries TO ft_serve;
    END IF;
END
$$;
