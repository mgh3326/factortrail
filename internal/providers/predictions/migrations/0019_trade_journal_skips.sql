-- Pending journal queue (hk 9275): an append-only skip table, and two journal
-- columns that a numbers-only entry cannot always fill.
--
-- A skip row removes an upstream item from the pending queue; an undo is a
-- later row with skipped = false. The newest row of one (owner, source,
-- source_ref) counts. The serve role is meant to get SELECT and INSERT only
-- (docs/service.md); the trigger refuses UPDATE, DELETE and TRUNCATE.

CREATE TABLE factortrail.trade_journal_skips (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_email  text NOT NULL,
    source       text NOT NULL,
    source_ref   text NOT NULL,
    skipped      boolean NOT NULL,
    saved_at     timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT trade_journal_skips_owner CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    CONSTRAINT trade_journal_skips_source CHECK (source IN ('live', 'practice')),
    CONSTRAINT trade_journal_skips_source_ref CHECK (char_length(source_ref) BETWEEN 1 AND 200)
);

CREATE FUNCTION factortrail.trade_journal_skips_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.saved_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE FUNCTION factortrail.trade_journal_skips_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_journal_skips is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER trade_journal_skips_stamp BEFORE INSERT ON factortrail.trade_journal_skips
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_journal_skips_stamp();
ALTER TABLE factortrail.trade_journal_skips ENABLE ALWAYS TRIGGER trade_journal_skips_stamp;

CREATE TRIGGER trade_journal_skips_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_journal_skips
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.trade_journal_skips_append_only();
ALTER TABLE factortrail.trade_journal_skips ENABLE ALWAYS TRIGGER trade_journal_skips_append_only;

CREATE INDEX trade_journal_skips_owner
    ON factortrail.trade_journal_skips (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), source, source_ref, id DESC);

-- A live trade recorded with its numbers only has no stop when the upstream
-- record has none: it stays NULL (R unknown), never zero. Writing or reviewing
-- the entry needs the stop. The stop checks of 0018 already pass on NULL.
ALTER TABLE factortrail.trade_journal_entries ALTER COLUMN initial_stop DROP NOT NULL;
ALTER TABLE factortrail.trade_journal_entries ADD CONSTRAINT trade_journal_entries_stop_required
    CHECK (initial_stop IS NOT NULL OR (source = 'live' AND review_state = 'draft'));

-- A practice plan records no quantity.
ALTER TABLE factortrail.trade_journal_entries ALTER COLUMN quantity DROP NOT NULL;
ALTER TABLE factortrail.trade_journal_entries ADD CONSTRAINT trade_journal_entries_quantity_required
    CHECK (quantity IS NOT NULL OR source = 'practice');
