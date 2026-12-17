-- Criteria results (hk 9289): a top-down practice plan and a journal entry may
-- name the criterion version they followed. Both columns are null on every
-- earlier row and on rows saved without a criterion. Only columns, constraints
-- and a trigger are added; the existing table grants cover the new columns.
--
-- criterion_versions is keyed by criterion id, so there is no foreign key on
-- (key, version): the trigger checks it at insert. Criteria, practice plans and
-- journal entries are all append-only, so a row that passed stays right.

ALTER TABLE factortrail.chart_practice_top_down
    ADD COLUMN criterion_key text,
    ADD COLUMN criterion_version integer,
    ADD CONSTRAINT chart_practice_top_down_criterion_pair CHECK ((criterion_key IS NULL) = (criterion_version IS NULL));

ALTER TABLE factortrail.trade_journal_entries
    ADD COLUMN criterion_key text,
    ADD COLUMN criterion_version integer,
    ADD CONSTRAINT trade_journal_entries_criterion_pair CHECK ((criterion_key IS NULL) = (criterion_version IS NULL));

CREATE FUNCTION factortrail.criterion_reference_ok() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    -- Nested so that a row naming no criterion reads no criteria table: a
    -- single condition is permission-checked as a whole.
    IF NEW.criterion_key IS NOT NULL THEN
        IF NOT EXISTS (
            SELECT 1 FROM factortrail.criteria c
            JOIN factortrail.criterion_versions v ON v.criterion_id = c.id
            WHERE c.key = NEW.criterion_key AND v.version = NEW.criterion_version
        ) THEN
            RAISE EXCEPTION 'criterion % version % is not saved', NEW.criterion_key, NEW.criterion_version
                USING ERRCODE = 'check_violation', CONSTRAINT = 'criterion_reference';
        END IF;
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER criterion_reference BEFORE INSERT ON factortrail.chart_practice_top_down
    FOR EACH ROW EXECUTE FUNCTION factortrail.criterion_reference_ok();
ALTER TABLE factortrail.chart_practice_top_down ENABLE ALWAYS TRIGGER criterion_reference;

CREATE TRIGGER criterion_reference BEFORE INSERT ON factortrail.trade_journal_entries
    FOR EACH ROW EXECUTE FUNCTION factortrail.criterion_reference_ok();
ALTER TABLE factortrail.trade_journal_entries ENABLE ALWAYS TRIGGER criterion_reference;
