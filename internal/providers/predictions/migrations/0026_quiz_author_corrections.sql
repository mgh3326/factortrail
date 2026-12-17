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

-- The operator's confirmed corrections (hk 9299). Each row is written only for a
-- question whose stored author is still a placeholder, so a fresh database, where
-- none of these ids exists, gets no rows and no error.
INSERT INTO factortrail.quiz_author_corrections (question_id, author, corrected_by, reason)
SELECT q.id, v.author, 'operator', 'placeholder author, operator confirmed 2026-12-17'
FROM (VALUES (6, 'muse'), (7, 'muse'), (8, 'muse'), (9, 'muse'),
             (20, 'dots'), (21, 'dots'), (22, 'dots'), (23, 'dots')) AS v(question_id, author),
     factortrail.quiz_questions q
WHERE q.id = v.question_id AND lower(q.author) IN ('author', 'writer', 'name', 'unknown');
