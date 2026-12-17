-- Quiz author corrections (hk 9299). quiz_questions is append-only, so a question
-- saved under a placeholder author (a prompt template that never filled in the
-- writer's name, stored as "AUTHOR") cannot be rewritten. A correction row names
-- the author the question should be filed under. Reads show the latest
-- correction and keep the stored author beside it as stored_author.
--
-- Same rules as 0012: schema-qualified names, the server clock stamps created_at,
-- UPDATE, DELETE and TRUNCATE are refused for everyone, and the serve role is
-- meant to get SELECT and INSERT only (docs/service.md).

-- The author rule for new questions: the writer's own lowercase service name, and
-- not a placeholder in any case. NOT VALID: stored rows are checked by nothing
-- and never rewritten.
ALTER TABLE factortrail.quiz_questions ADD CONSTRAINT quiz_questions_author_name
    CHECK (author ~ '^[a-z][a-z0-9_-]{1,30}$' AND lower(author) NOT IN ('author', 'writer', 'name', 'unknown'))
    NOT VALID;

CREATE TABLE factortrail.quiz_author_corrections (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    question_id  bigint NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    author       text NOT NULL,
    corrected_by text NOT NULL,
    reason       text NOT NULL,
    CONSTRAINT quiz_author_corrections_question FOREIGN KEY (question_id) REFERENCES factortrail.quiz_questions (id),
    CONSTRAINT quiz_author_corrections_author CHECK (
        author ~ '^[a-z][a-z0-9_-]{1,30}$' AND lower(author) NOT IN ('author', 'writer', 'name', 'unknown')),
    CONSTRAINT quiz_author_corrections_corrected_by CHECK (corrected_by <> ''),
    CONSTRAINT quiz_author_corrections_reason CHECK (reason <> '')
);

-- The latest correction of a question is the first row of this index.
CREATE INDEX quiz_author_corrections_question_idx
    ON factortrail.quiz_author_corrections (question_id, created_at DESC, id DESC);

CREATE FUNCTION factortrail.quiz_author_corrections_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER quiz_author_corrections_stamp BEFORE INSERT ON factortrail.quiz_author_corrections
    FOR EACH ROW EXECUTE FUNCTION factortrail.quiz_author_corrections_stamp();
ALTER TABLE factortrail.quiz_author_corrections ENABLE ALWAYS TRIGGER quiz_author_corrections_stamp;

CREATE TRIGGER quiz_author_corrections_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_author_corrections
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_author_corrections ENABLE ALWAYS TRIGGER quiz_author_corrections_append_only;

-- The operator's confirmed corrections (hk 9299, operator answer on the seed
-- scope). A correction is written only for a row that matches every fact the
-- operator read from the deployment: the id, the stored placeholder author, the
-- stored created_at, symbol, tf and cutoff_at. An installation where none of
-- these match gets no rows and no error, and a row that differs in any fact is
-- left alone.
INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
SELECT q.id, v.author, 'operator', 'placeholder author, operator confirmed 2026-12-17'
FROM (VALUES
    (6, 'muse', '2026-12-17 08:38:10.473026+00'::timestamptz, 'BINANCE:BTCUSDT', '4h', '2026-06-10 00:00:00+00'::timestamptz),
    (7, 'muse', '2026-12-17 08:38:13.760728+00'::timestamptz, 'BINANCE:ETHUSDT', '4h', '2026-05-20 00:00:00+00'::timestamptz),
    (8, 'muse', '2026-12-17 08:38:16.693193+00'::timestamptz, 'BINANCE:SOLUSDT', '1h', '2026-12-17 08:00:00+00'::timestamptz),
    (9, 'muse', '2026-12-17 08:38:19.757714+00'::timestamptz, 'UPBIT:BTCKRW', '1h', '2026-12-17 08:00:00+00'::timestamptz),
    (20, 'dots', '2026-12-17 09:38:56.471487+00'::timestamptz, 'BINANCE:BTCUSDT', '4h', '2026-06-10 00:00:00+00'::timestamptz),
    (21, 'dots', '2026-12-17 09:38:57.567373+00'::timestamptz, 'BINANCE:ETHUSDT', '4h', '2026-05-20 00:00:00+00'::timestamptz),
    (22, 'dots', '2026-12-17 09:38:58.377995+00'::timestamptz, 'BINANCE:SOLUSDT', '1h', '2026-12-17 09:00:00+00'::timestamptz),
    (23, 'dots', '2026-12-17 09:38:59.073946+00'::timestamptz, 'UPBIT:BTCKRW', '1h', '2026-12-17 09:00:00+00'::timestamptz)
) AS v(question_id, author, created_at, symbol, tf, cutoff_at),
    factortrail.quiz_questions q
WHERE q.id = v.question_id
  AND q.author = 'AUTHOR'
  AND q.created_at = v.created_at
  AND q.symbol = v.symbol
  AND q.tf = v.tf
  AND q.cutoff_at = v.cutoff_at;
