CREATE TABLE factortrail.quiz_archive_events (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    question_id  bigint NOT NULL REFERENCES factortrail.quiz_questions (id),
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    action       text NOT NULL,
    reason       text,
    note         text,
    actor        text NOT NULL,
    replaced_by  bigint REFERENCES factortrail.quiz_questions (id),
    CONSTRAINT quiz_archive_events_action CHECK (action IN ('archived', 'restored')),
    CONSTRAINT quiz_archive_events_reason CHECK (
        (action = 'restored' AND reason IS NULL) OR
        (action = 'archived' AND reason IS NOT NULL AND reason IN ('repeat', 'replaced', 'outdated', 'operator_request'))),
    CONSTRAINT quiz_archive_events_replacement CHECK (
        (replaced_by IS NOT NULL) = (action = 'archived' AND reason IS NOT DISTINCT FROM 'replaced')),
    CONSTRAINT quiz_archive_events_distinct_question CHECK (replaced_by <> question_id),
    CONSTRAINT quiz_archive_events_note CHECK (char_length(note) <= 500),
    CONSTRAINT quiz_archive_events_actor CHECK (btrim(actor) <> '')
);

CREATE INDEX quiz_archive_events_question_idx
    ON factortrail.quiz_archive_events (question_id, created_at DESC, id DESC);

CREATE FUNCTION factortrail.quiz_archive_events_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER quiz_archive_events_stamp BEFORE INSERT ON factortrail.quiz_archive_events
    FOR EACH ROW EXECUTE FUNCTION factortrail.quiz_archive_events_stamp();
ALTER TABLE factortrail.quiz_archive_events ENABLE ALWAYS TRIGGER quiz_archive_events_stamp;

CREATE TRIGGER quiz_archive_events_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_archive_events
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_archive_events ENABLE ALWAYS TRIGGER quiz_archive_events_append_only;
