-- Practice chart lines (hk 9375): horizontal lines and boxes drawn during a
-- practice replay are stored in the same chart_lines table, marked by
-- practice_cursor_at (the cursor bar's open time when the line was drawn).
-- A practice line is visible only at or after that cursor. Boxes take two
-- anchors: the left and right bars, with the two prices as the zone edges.

ALTER TABLE factortrail.chart_lines
    DROP CONSTRAINT chart_lines_kind,
    ADD CONSTRAINT chart_lines_kind CHECK (kind IN ('horizontal', 'trend', 'channel', 'box')),
    DROP CONSTRAINT chart_lines_anchors,
    ADD CONSTRAINT chart_lines_anchors CHECK (
        (kind = 'horizontal' AND t2 IS NULL AND p2 IS NULL AND t3 IS NULL AND p3 IS NULL)
        OR (kind = 'trend' AND t2 IS NOT NULL AND p2 IS NOT NULL AND t3 IS NULL AND p3 IS NULL)
        OR (kind = 'channel' AND t2 IS NOT NULL AND p2 IS NOT NULL AND t3 IS NOT NULL AND p3 IS NOT NULL)
        OR (kind = 'box' AND t2 IS NOT NULL AND p2 IS NOT NULL AND t3 IS NULL AND p3 IS NULL)),
    ADD COLUMN practice_cursor_at timestamptz,
    ADD CONSTRAINT chart_lines_box_width CHECK (kind <> 'box' OR p1 <> p2),
    ADD CONSTRAINT chart_lines_practice_cursor CHECK (
        practice_cursor_at IS NULL
        OR (practice_cursor_at >= '2017-01-01T00:00:00Z'::timestamptz
            AND practice_cursor_at < created_at
            AND mod(extract(epoch FROM practice_cursor_at)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
            AND replay_as_of IS NULL
            AND kind IN ('horizontal', 'box')
            AND t1 <= practice_cursor_at
            AND (t2 IS NULL OR t2 <= practice_cursor_at)
            AND (t3 IS NULL OR t3 <= practice_cursor_at)));

-- The retire-only trigger compares every immutable column; practice_cursor_at
-- is one of them.
CREATE OR REPLACE FUNCTION factortrail.chart_lines_retire_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.retired_at IS NOT NULL THEN
        RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (line % is already retired)', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.retired_at IS NULL
        OR (NEW.id, NEW.created_at, NEW.replay_as_of, NEW.practice_cursor_at, NEW.symbol, NEW.tf, NEW.kind, NEW.t1, NEW.p1::text, NEW.t2, NEW.p2::text, NEW.t3, NEW.p3::text, NEW.label)
        IS DISTINCT FROM
        (OLD.id, OLD.created_at, OLD.replay_as_of, OLD.practice_cursor_at, OLD.symbol, OLD.tf, OLD.kind, OLD.t1, OLD.p1::text, OLD.t2, OLD.p2::text, OLD.t3, OLD.p3::text, OLD.label)
    THEN
        RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (UPDATE of retired_at alone)'
            USING ERRCODE = 'restrict_violation';
    END IF;
    NEW.retired_at := clock_timestamp();
    RETURN NEW;
END
$$;
