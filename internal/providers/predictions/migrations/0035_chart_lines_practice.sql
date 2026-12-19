-- Practice chart lines (hk 9375): horizontal lines and boxes drawn during a
-- practice replay live in their own table, so an older release rolling back
-- past this migration never reads them as live chart lines. practice_cursor_at
-- is the cursor bar's open time when the line was drawn; a practice line is
-- visible only at or after that cursor. Boxes take two anchors: the left and
-- right bars, with the two prices as the zone edges.

CREATE TABLE factortrail.chart_practice_lines (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    practice_cursor_at timestamptz NOT NULL,
    symbol             text NOT NULL,
    tf                 text NOT NULL,
    kind               text NOT NULL,
    t1                 timestamptz NOT NULL,
    p1                 numeric NOT NULL,
    t2                 timestamptz,
    p2                 numeric,
    label              text,
    retired_at         timestamptz,
    CONSTRAINT chart_practice_lines_symbol CHECK (symbol ~ '^[A-Z0-9]+:[A-Z0-9._-]+$'),
    CONSTRAINT chart_practice_lines_tf CHECK (tf IN ('15m', '1h', '4h', '12h', '1d')),
    CONSTRAINT chart_practice_lines_kind CHECK (kind IN ('horizontal', 'box')),
    CONSTRAINT chart_practice_lines_label CHECK (label IS NULL OR (label <> '' AND char_length(label) <= 200)),
    CONSTRAINT chart_practice_lines_prices CHECK (p1 > 0 AND (p2 IS NULL OR p2 > 0)),
    CONSTRAINT chart_practice_lines_anchors CHECK (
        (kind = 'horizontal' AND t2 IS NULL AND p2 IS NULL)
        OR (kind = 'box' AND t2 IS NOT NULL AND p2 IS NOT NULL)),
    CONSTRAINT chart_practice_lines_aligned CHECK (
        mod(extract(epoch FROM practice_cursor_at)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
        AND mod(extract(epoch FROM t1)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
        AND (t2 IS NULL OR mod(extract(epoch FROM t2)::numeric, factortrail.tf_seconds(tf)::numeric) = 0)),
    CONSTRAINT chart_practice_lines_order CHECK (t2 IS NULL OR t1 < t2),
    CONSTRAINT chart_practice_lines_box_width CHECK (kind <> 'box' OR p1 <> p2),
    CONSTRAINT chart_practice_lines_cursor CHECK (
        practice_cursor_at >= '2017-01-01T00:00:00Z'::timestamptz
        AND practice_cursor_at < created_at
        AND t1 <= practice_cursor_at
        AND (t2 IS NULL OR t2 <= practice_cursor_at)),
    CONSTRAINT chart_practice_lines_retired_after CHECK (retired_at IS NULL OR retired_at >= created_at)
);

CREATE INDEX chart_practice_lines_active_idx ON factortrail.chart_practice_lines (symbol, tf, created_at DESC) WHERE retired_at IS NULL;
CREATE INDEX chart_practice_lines_created_idx ON factortrail.chart_practice_lines (created_at DESC);

CREATE FUNCTION factortrail.chart_practice_lines_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    NEW.retired_at := NULL;
    RETURN NEW;
END
$$;

CREATE TRIGGER chart_practice_lines_stamp BEFORE INSERT ON factortrail.chart_practice_lines
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_lines_stamp();
ALTER TABLE factortrail.chart_practice_lines ENABLE ALWAYS TRIGGER chart_practice_lines_stamp;

CREATE FUNCTION factortrail.chart_practice_lines_retire_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.retired_at IS NOT NULL THEN
        RAISE EXCEPTION 'factortrail.chart_practice_lines is insert and retire only (line % is already retired)', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.retired_at IS NULL
        OR (NEW.id, NEW.created_at, NEW.practice_cursor_at, NEW.symbol, NEW.tf, NEW.kind, NEW.t1, NEW.p1::text, NEW.t2, NEW.p2::text, NEW.label)
        IS DISTINCT FROM
        (OLD.id, OLD.created_at, OLD.practice_cursor_at, OLD.symbol, OLD.tf, OLD.kind, OLD.t1, OLD.p1::text, OLD.t2, OLD.p2::text, OLD.label)
    THEN
        RAISE EXCEPTION 'factortrail.chart_practice_lines is insert and retire only (UPDATE of retired_at alone)'
            USING ERRCODE = 'restrict_violation';
    END IF;
    NEW.retired_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER chart_practice_lines_retire_only BEFORE UPDATE ON factortrail.chart_practice_lines
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_lines_retire_only();
ALTER TABLE factortrail.chart_practice_lines ENABLE ALWAYS TRIGGER chart_practice_lines_retire_only;

CREATE FUNCTION factortrail.chart_practice_lines_no_delete() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.chart_practice_lines is insert and retire only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER chart_practice_lines_no_delete BEFORE DELETE OR TRUNCATE ON factortrail.chart_practice_lines
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_lines_no_delete();
ALTER TABLE factortrail.chart_practice_lines ENABLE ALWAYS TRIGGER chart_practice_lines_no_delete;
