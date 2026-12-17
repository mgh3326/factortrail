CREATE TABLE factortrail.quiz_requests (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    concepts text[] NOT NULL CHECK (cardinality(concepts) BETWEEN 1 AND 20),
    market text NOT NULL CHECK (market IN ('binance', 'upbit')),
    date_from timestamptz NOT NULL,
    date_to timestamptz NOT NULL CHECK (date_to > date_from),
    question_count integer NOT NULL CHECK (question_count BETWEEN 1 AND 200),
    deadline timestamptz NOT NULL CHECK (deadline > created_at)
);

ALTER TABLE factortrail.quiz_questions
    ADD COLUMN request_id bigint REFERENCES factortrail.quiz_requests (id),
    ADD COLUMN sealed_window boolean GENERATED ALWAYS AS (
        split_part(symbol, ':', 1) IN ('BINANCE', 'UPBIT')
        AND cutoff_at >= timestamptz '2026-07-01 00:00:00+00'
        AND cutoff_at < timestamptz '2027-01-01 00:00:00+00'
    ) STORED;
CREATE INDEX quiz_questions_request_idx ON factortrail.quiz_questions (request_id, created_at);
CREATE INDEX quiz_questions_duplicate_idx ON factortrail.quiz_questions (symbol, tf, cutoff_at);

CREATE TABLE factortrail.quiz_ratings (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    question_id bigint NOT NULL REFERENCES factortrail.quiz_reveals (question_id),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    rater text NOT NULL CHECK (length(rater) BETWEEN 1 AND 64),
    clarity integer NOT NULL CHECK (clarity BETWEEN 1 AND 5),
    key_correct text NOT NULL CHECK (key_correct IN ('yes', 'no', 'partly')),
    usefulness integer NOT NULL CHECK (usefulness BETWEEN 1 AND 5),
    difficulty text NOT NULL CHECK (difficulty IN ('easy', 'right', 'hard')),
    note text NOT NULL CHECK (length(note) <= 500)
);
CREATE INDEX quiz_ratings_latest_idx ON factortrail.quiz_ratings (question_id, rater, created_at DESC, id DESC);
CREATE TRIGGER quiz_ratings_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.quiz_ratings
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.quiz_append_only();
ALTER TABLE factortrail.quiz_ratings ENABLE ALWAYS TRIGGER quiz_ratings_append_only;

CREATE TABLE factortrail.quiz_save_refusals (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    author text NOT NULL CHECK (author <> ''),
    request_id bigint REFERENCES factortrail.quiz_requests (id)
);
CREATE INDEX quiz_save_refusals_created_idx ON factortrail.quiz_save_refusals (created_at);
