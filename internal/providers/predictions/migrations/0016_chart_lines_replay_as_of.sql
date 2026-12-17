-- Replay chart lines (hk 9263): a line drawn at a past replay point stores
-- that point in replay_as_of while created_at stays the server clock. The
-- replay point is a past instant, not before 2017-01-01, and every anchor is
-- at or before it. A live line keeps replay_as_of NULL.

ALTER TABLE factortrail.chart_lines
    ADD COLUMN replay_as_of timestamptz,
    ADD CONSTRAINT chart_lines_replay_as_of CHECK (
        replay_as_of IS NULL
        OR (replay_as_of >= '2017-01-01T00:00:00Z'::timestamptz
            AND replay_as_of < created_at
            AND t1 <= replay_as_of
            AND (t2 IS NULL OR t2 <= replay_as_of)
            AND (t3 IS NULL OR t3 <= replay_as_of))
    );

-- The retire-only trigger compares every immutable column. replay_as_of is
-- one of them: a retire may not change it either.
CREATE OR REPLACE FUNCTION factortrail.chart_lines_retire_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.retired_at IS NOT NULL THEN
        RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (line % is already retired)', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.retired_at IS NULL
        OR (NEW.id, NEW.created_at, NEW.replay_as_of, NEW.symbol, NEW.tf, NEW.kind, NEW.t1, NEW.p1::text, NEW.t2, NEW.p2::text, NEW.t3, NEW.p3::text, NEW.label)
        IS DISTINCT FROM
        (OLD.id, OLD.created_at, OLD.replay_as_of, OLD.symbol, OLD.tf, OLD.kind, OLD.t1, OLD.p1::text, OLD.t2, OLD.p2::text, OLD.t3, OLD.p3::text, OLD.label)
    THEN
        RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (UPDATE of retired_at alone)'
            USING ERRCODE = 'restrict_violation';
    END IF;
    NEW.retired_at := clock_timestamp();
    RETURN NEW;
END
$$;
