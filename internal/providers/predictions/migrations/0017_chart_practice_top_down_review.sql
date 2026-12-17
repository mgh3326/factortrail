-- Top-down practice (hk 9272): where a plan was saved from, the replay session
-- it belongs to, and the reviews written about it. Rows stay append-only: a
-- correction of a review is a new row.

ALTER TABLE factortrail.chart_practice_top_down
    ADD COLUMN source text NOT NULL DEFAULT 'board' CHECK (source IN ('board', 'assistant')),
    ADD COLUMN session_ref text NOT NULL DEFAULT '' CHECK (session_ref ~ '^[A-Za-z0-9_.:-]{0,64}$');

CREATE TABLE factortrail.chart_practice_top_down_review (
    id bigint PRIMARY KEY DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass),
    practice_id bigint NOT NULL REFERENCES factortrail.chart_practice_top_down (id),
    stop_reason text NOT NULL CHECK (stop_reason IN ('grounds_broken', 'stop_too_tight', 'against_htf_trend', 'entered_early', 'volatility', 'other')),
    lesson text NOT NULL CHECK (char_length(lesson) BETWEEN 1 AND 1000),
    reentry_evidence text[] NOT NULL DEFAULT '{}' CHECK (
        cardinality(reentry_evidence) <= 10 AND
        reentry_evidence <@ ARRAY['htf_trend_agrees', 'htf_zone', 'order_block', 'fvg', 'fakeout', 'sweep', 'level', 'channel', 'pattern', 'other']::text[]
    ),
    saved_at timestamptz NOT NULL
);

CREATE INDEX chart_practice_top_down_review_practice
    ON factortrail.chart_practice_top_down_review (practice_id, id DESC);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_top_down_review
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_top_down_review ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_top_down_review
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_top_down_review ENABLE ALWAYS TRIGGER chart_practice_append_only;
