-- Chart quiz (hk 9182): a question on a real chart, its items (one concept and
-- the evidence for it each), the answers, the reveal and the grades. Same rules
-- as 0001: nothing here creates a role or a schema, every name is
-- schema-qualified (the pool runs with search_path = pg_catalog), the server
-- clock stamps created_at, and the serve role is meant to get SELECT and INSERT
-- only (docs/service.md); the triggers below refuse UPDATE, DELETE and TRUNCATE
-- for everyone but a table owner who lifts them.

CREATE TABLE factortrail.quiz_questions (
    id            bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at    timestamptz NOT NULL DEFAULT clock_timestamp(),
    author        text NOT NULL,
    symbol        text NOT NULL,
    tf            text NOT NULL,
    -- The data the operator may see ends here; later bars stay hidden until
    -- the reveal.
    cutoff_at     timestamptz NOT NULL,
    -- End of the window the answer key is judged on.
    outcome_until timestamptz NOT NULL,
    mode          text NOT NULL,
    prompt        text NOT NULL,
    source_ref    text,
    round_key     text,
    CONSTRAINT quiz_questions_author CHECK (author <> ''),
    CONSTRAINT quiz_questions_symbol CHECK (symbol ~ '^[A-Z0-9]+:[A-Z0-9._-]+$'),
    CONSTRAINT quiz_questions_tf CHECK (tf IN ('15m', '1h', '4h', '12h', '1d')),
    CONSTRAINT quiz_questions_mode CHECK (mode IN ('resolved', 'live')),
    CONSTRAINT quiz_questions_prompt CHECK (prompt <> ''),
    CONSTRAINT quiz_questions_cutoff CHECK (cutoff_at <= created_at),
    CONSTRAINT quiz_questions_outcome CHECK (outcome_until >= cutoff_at),
    -- A resolved question is judged on a window that is already over.
    CONSTRAINT quiz_questions_resolved CHECK (mode <> 'resolved' OR outcome_until <= created_at)
);

CREATE INDEX quiz_questions_created_idx ON factortrail.quiz_questions (created_at DESC, id DESC);
CREATE INDEX quiz_questions_round_idx ON factortrail.quiz_questions (round_key, created_at DESC);

CREATE TABLE factortrail.quiz_items (
    question_id  bigint NOT NULL,
    seq          integer NOT NULL,
    concept      text NOT NULL,
    lecture_tags integer[] NOT NULL,
    kind         text NOT NULL,
    answer_key   jsonb NOT NULL,
    evidence     jsonb NOT NULL,
    explanation  text NOT NULL,
    PRIMARY KEY (question_id, seq),
    CONSTRAINT quiz_items_question FOREIGN KEY (question_id) REFERENCES factortrail.quiz_questions (id),
    CONSTRAINT quiz_items_seq CHECK (seq > 0),
    CONSTRAINT quiz_items_concept CHECK (concept ~ '^[a-z][a-z0-9_]{1,40}$'),
    CONSTRAINT quiz_items_lecture_tags CHECK (
        COALESCE(array_ndims(lecture_tags), 1) = 1 AND array_position(lecture_tags, NULL::integer) IS NULL),
    CONSTRAINT quiz_items_kind CHECK (kind IN ('identify', 'level', 'yes_no', 'choice', 'plan', 'free', 'outcome_guess')),
    CONSTRAINT quiz_items_answer_key CHECK (jsonb_typeof(answer_key) = 'object'),
    CONSTRAINT quiz_items_evidence CHECK (jsonb_typeof(evidence) = 'object')
);

CREATE TABLE factortrail.quiz_answers (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    question_id bigint NOT NULL,
    item_seq    integer NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    answered_by text NOT NULL,
    answer      jsonb NOT NULL,
    rationale   text,
    CONSTRAINT quiz_answers_item FOREIGN KEY (question_id, item_seq) REFERENCES factortrail.quiz_items (question_id, seq),
    -- The target of the grades' foreign key, so a grade cannot name another item.
    CONSTRAINT quiz_answers_identity UNIQUE (id, question_id, item_seq),
    CONSTRAINT quiz_answers_answered_by CHECK (answered_by IN ('operator', 'claude_for_operator')),
    CONSTRAINT quiz_answers_answer CHECK (jsonb_typeof(answer) = 'object')
);

CREATE INDEX quiz_answers_question_idx ON factortrail.quiz_answers (question_id, item_seq, created_at);

-- At most one reveal per question. An answer stamped after it is kept and never
-- scored.
CREATE TABLE factortrail.quiz_reveals (
    question_id bigint PRIMARY KEY,
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    CONSTRAINT quiz_reveals_question FOREIGN KEY (question_id) REFERENCES factortrail.quiz_questions (id)
);

-- Several grades per answer are allowed; the latest by created_at is current.
CREATE TABLE factortrail.quiz_grades (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    question_id bigint NOT NULL,
    item_seq    integer NOT NULL,
    answer_id   bigint NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT clock_timestamp(),
    grader      text NOT NULL,
    result      text NOT NULL,
    reason      text,
    CONSTRAINT quiz_grades_answer FOREIGN KEY (answer_id, question_id, item_seq)
        REFERENCES factortrail.quiz_answers (id, question_id, item_seq),
    CONSTRAINT quiz_grades_grader CHECK (grader IN ('auto', 'claude', 'operator')),
    CONSTRAINT quiz_grades_result CHECK (result IN ('correct', 'partial', 'incorrect', 'ungraded'))
);

CREATE INDEX quiz_grades_question_idx ON factortrail.quiz_grades (question_id, answer_id, created_at);

CREATE FUNCTION factortrail.quiz_questions_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER quiz_questions_stamp BEFORE INSERT ON factortrail.quiz_questions
    FOR EACH ROW EXECUTE FUNCTION factortrail.quiz_questions_stamp();
ALTER TABLE factortrail.quiz_questions ENABLE ALWAYS TRIGGER quiz_questions_stamp;

-- Answers and the reveal of one question take the same transaction-scoped
-- advisory lock before they read the clock, so created_at orders them: the
-- reveal's transaction sees every answer stamped before it, and an answer
-- stamped after it is after the reveal for good. The first lock key is "ftqu".
CREATE FUNCTION factortrail.quiz_answers_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1718907253, (NEW.question_id % 2147483647)::integer);
    NEW.created_at := clock_timestamp();
    IF COALESCE(NEW.rationale, '') !~ '\S' AND EXISTS (
        SELECT 1 FROM factortrail.quiz_items i
        WHERE i.question_id = NEW.question_id AND i.seq = NEW.item_seq AND i.kind = 'identify'
    ) THEN
        RAISE EXCEPTION 'an identify answer needs a rationale'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'quiz_answers_rationale';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER quiz_answers_stamp BEFORE INSERT ON factortrail.quiz_answers
    FOR EACH ROW EXECUTE FUNCTION factortrail.quiz_answers_stamp();
ALTER TABLE factortrail.quiz_answers ENABLE ALWAYS TRIGGER quiz_answers_stamp;

CREATE FUNCTION factortrail.quiz_reveals_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    PERFORM pg_advisory_xact_lock(1718907253, (NEW.question_id % 2147483647)::integer);
    NEW.created_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER quiz_reveals_stamp BEFORE INSERT ON factortrail.quiz_reveals
    FOR EACH ROW EXECUTE FUNCTION factortrail.quiz_reveals_stamp();
ALTER TABLE factortrail.quiz_reveals ENABLE ALWAYS TRIGGER quiz_reveals_stamp;

-- A grade is only written for a revealed question (before that it would tell
-- the key), an answer made after the reveal is never scored, and a free item is
-- graded by claude alone.
CREATE FUNCTION factortrail.quiz_grades_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    IF NOT EXISTS (SELECT 1 FROM factortrail.quiz_reveals r WHERE r.question_id = NEW.question_id) THEN
        RAISE EXCEPTION 'question % is not revealed', NEW.question_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'quiz_grades_not_revealed';
    END IF;
    IF NEW.result <> 'ungraded' AND EXISTS (
        SELECT 1 FROM factortrail.quiz_answers a
        JOIN factortrail.quiz_reveals r ON r.question_id = a.question_id
        WHERE a.id = NEW.answer_id AND a.created_at > r.created_at
    ) THEN
        RAISE EXCEPTION 'answer % was made after the reveal', NEW.answer_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'quiz_grades_after_reveal';
    END IF;
    IF NEW.grader <> 'claude' AND EXISTS (
        SELECT 1 FROM factortrail.quiz_items i
        WHERE i.question_id = NEW.question_id AND i.seq = NEW.item_seq AND i.kind = 'free'
    ) THEN
        RAISE EXCEPTION 'a free item is graded by claude only'
            USING ERRCODE = 'check_violation', CONSTRAINT = 'quiz_grades_free_grader';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER quiz_grades_stamp BEFORE INSERT ON factortrail.quiz_grades
    FOR EACH ROW EXECUTE FUNCTION factortrail.quiz_grades_stamp();
ALTER TABLE factortrail.quiz_grades ENABLE ALWAYS TRIGGER quiz_grades_stamp;

CREATE FUNCTION factortrail.quiz_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.% is append-only (% refused)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER quiz_questions_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_questions
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_questions ENABLE ALWAYS TRIGGER quiz_questions_append_only;

CREATE TRIGGER quiz_items_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_items
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_items ENABLE ALWAYS TRIGGER quiz_items_append_only;

CREATE TRIGGER quiz_answers_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_answers
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_answers ENABLE ALWAYS TRIGGER quiz_answers_append_only;

CREATE TRIGGER quiz_reveals_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_reveals
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_reveals ENABLE ALWAYS TRIGGER quiz_reveals_append_only;

CREATE TRIGGER quiz_grades_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_grades
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_grades ENABLE ALWAYS TRIGGER quiz_grades_append_only;
