-- Trade journal assessments (hk 9277): an assistant's post-trade reading of
-- one journal entry version. Append-only: a later assessment of the same entry
-- is a new row and the highest id is the current one. An assessment never
-- edits the entry. The serve role is meant to get SELECT and INSERT only
-- (docs/service.md); the triggers below refuse UPDATE, DELETE and TRUNCATE.
--
-- There is no foreign key to trade_journal_entries: PostgreSQL would then
-- refuse a TRUNCATE of the entries before their append-only trigger runs. The
-- entries never lose a row, so the insert check below is enough.

CREATE TABLE factortrail.trade_journal_assessments (
    id                  bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    entry_id            bigint NOT NULL,
    -- The entry version the assessment was written against.
    entry_version       integer NOT NULL,
    owner_email         text NOT NULL,
    author              text NOT NULL,
    plan_before_entry   text NOT NULL,
    stop_respected      text NOT NULL,
    rr_at_least_1_5     text NOT NULL,
    with_htf_trend      text NOT NULL,
    grounds_count_ok    text NOT NULL,
    findings            text NOT NULL,
    next_action         text NOT NULL,
    created_at          timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT trade_journal_assessments_author CHECK (char_length(author) BETWEEN 1 AND 64),
    CONSTRAINT trade_journal_assessments_grades CHECK (
        plan_before_entry IN ('met', 'not_met', 'unknown') AND
        stop_respected IN ('met', 'not_met', 'unknown') AND
        rr_at_least_1_5 IN ('met', 'not_met', 'unknown') AND
        with_htf_trend IN ('met', 'not_met', 'unknown') AND
        grounds_count_ok IN ('met', 'not_met', 'unknown')
    ),
    CONSTRAINT trade_journal_assessments_findings CHECK (char_length(findings) BETWEEN 1 AND 2000),
    CONSTRAINT trade_journal_assessments_next_action CHECK (char_length(next_action) BETWEEN 1 AND 300)
);

-- Server clock stamps created_at; the named entry version must exist for the
-- same owner and the entry must not be deleted.
CREATE FUNCTION factortrail.trade_journal_assessments_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    IF NOT EXISTS (
        SELECT 1 FROM factortrail.trade_journal_entries e
        WHERE e.entry_id = NEW.entry_id AND e.version = NEW.entry_version
          AND translate(e.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
            = translate(NEW.owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz')
    ) OR EXISTS (
        SELECT 1 FROM factortrail.trade_journal_entries e
        WHERE e.entry_id = NEW.entry_id AND e.deleted
    ) THEN
        RAISE EXCEPTION 'trade_journal_assessments entry % version % does not exist for this owner', NEW.entry_id, NEW.entry_version
            USING ERRCODE = 'check_violation', CONSTRAINT = 'trade_journal_assessments_entry';
    END IF;
    RETURN NEW;
END
$$;

CREATE FUNCTION factortrail.trade_journal_assessments_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_journal_assessments is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER trade_journal_assessments_stamp BEFORE INSERT ON factortrail.trade_journal_assessments
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_assessments_stamp();
ALTER TABLE factortrail.trade_journal_assessments ENABLE ALWAYS TRIGGER trade_journal_assessments_stamp;

CREATE TRIGGER trade_journal_assessments_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_assessments
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.trade_journal_assessments_append_only();
ALTER TABLE factortrail.trade_journal_assessments ENABLE ALWAYS TRIGGER trade_journal_assessments_append_only;

CREATE INDEX trade_journal_assessments_entry
    ON factortrail.trade_journal_assessments (entry_id, id DESC);
