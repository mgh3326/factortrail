CREATE TABLE factortrail.trade_journal_cycles (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_email text NOT NULL CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    rules text[] NOT NULL CHECK (cardinality(rules) <= 3 AND array_position(rules, NULL) IS NULL),
    entry_ids bigint[],
    met boolean[],
    summary text NOT NULL DEFAULT '',
    saved_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK (
        (entry_ids IS NULL AND met IS NULL AND summary = '') OR
        (entry_ids IS NOT NULL AND cardinality(entry_ids) = 10 AND array_position(entry_ids, NULL) IS NULL
         AND met IS NOT NULL AND cardinality(met) = cardinality(rules) AND array_position(met, NULL) IS NULL
         AND char_length(btrim(summary)) BETWEEN 1 AND 500)
    )
);

CREATE INDEX trade_journal_cycles_owner ON factortrail.trade_journal_cycles (owner_email, id DESC);

CREATE FUNCTION factortrail.trade_journal_cycles_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_journal_cycles is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER trade_journal_cycles_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_cycles
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.trade_journal_cycles_append_only();
ALTER TABLE factortrail.trade_journal_cycles ENABLE ALWAYS TRIGGER trade_journal_cycles_append_only;
