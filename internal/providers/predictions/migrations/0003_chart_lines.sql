-- Factortrail-owned operator chart lines (hk 8843): horizontal lines,
-- trendlines and channels the operator, or a session drawing for the operator,
-- saves next to a chart. Same rules as 0001: nothing here creates a role or a
-- schema, and every name is schema-qualified (the pool runs with
-- search_path = pg_catalog).
--
-- A line is inserted once and may be retired once. Retiring is a guarded
-- UPDATE of retired_at alone (no new row): the row trigger below refuses every
-- other change, and DELETE and TRUNCATE are refused outright. created_at and
-- retired_at come from the server clock.

CREATE TABLE factortrail.chart_lines (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    symbol     text NOT NULL,
    tf         text NOT NULL,
    kind       text NOT NULL,
    -- Anchor points: 1 for horizontal, 2 for trend, 3 for channel. For a
    -- channel the first two anchors fix the base line and the third gives the
    -- parallel one. Times are bar open times aligned to tf in UTC.
    t1         timestamptz NOT NULL,
    p1         numeric NOT NULL,
    t2         timestamptz,
    p2         numeric,
    t3         timestamptz,
    p3         numeric,
    label      text,
    retired_at timestamptz,
    CONSTRAINT chart_lines_symbol CHECK (symbol ~ '^[A-Z0-9]+:[A-Z0-9._-]+$'),
    CONSTRAINT chart_lines_tf CHECK (tf IN ('15m', '1h', '4h', '1d')),
    CONSTRAINT chart_lines_kind CHECK (kind IN ('horizontal', 'trend', 'channel')),
    CONSTRAINT chart_lines_label CHECK (label IS NULL OR (label <> '' AND char_length(label) <= 200)),
    CONSTRAINT chart_lines_prices CHECK (p1 > 0 AND (p2 IS NULL OR p2 > 0) AND (p3 IS NULL OR p3 > 0)),
    CONSTRAINT chart_lines_anchors CHECK (
        (kind = 'horizontal' AND t2 IS NULL AND p2 IS NULL AND t3 IS NULL AND p3 IS NULL)
        OR (kind = 'trend' AND t2 IS NOT NULL AND p2 IS NOT NULL AND t3 IS NULL AND p3 IS NULL)
        OR (kind = 'channel' AND t2 IS NOT NULL AND p2 IS NOT NULL AND t3 IS NOT NULL AND p3 IS NOT NULL)),
    CONSTRAINT chart_lines_aligned CHECK (
        mod(extract(epoch FROM t1)::numeric, factortrail.tf_seconds(tf)::numeric) = 0
        AND (t2 IS NULL OR mod(extract(epoch FROM t2)::numeric, factortrail.tf_seconds(tf)::numeric) = 0)
        AND (t3 IS NULL OR mod(extract(epoch FROM t3)::numeric, factortrail.tf_seconds(tf)::numeric) = 0)),
    -- The first two anchors are in time order, so a trend or channel base line
    -- has a slope.
    CONSTRAINT chart_lines_order CHECK (t2 IS NULL OR t1 < t2),
    -- A channel has width: its third anchor is not on the base line.
    CONSTRAINT chart_lines_channel_width CHECK (
        kind <> 'channel'
        OR (p2 - p1) * extract(epoch FROM t3 - t1)::numeric <> (p3 - p1) * extract(epoch FROM t2 - t1)::numeric),
    CONSTRAINT chart_lines_retired_after CHECK (retired_at IS NULL OR retired_at >= created_at)
);

CREATE INDEX chart_lines_active_idx ON factortrail.chart_lines (symbol, tf, created_at DESC) WHERE retired_at IS NULL;
CREATE INDEX chart_lines_created_idx ON factortrail.chart_lines (created_at DESC);

-- A new line is active and stamped by the server clock: a client-supplied
-- created_at or retired_at is replaced. As in 0001, the table's owner can
-- disable the triggers; every other role cannot.
CREATE FUNCTION factortrail.chart_lines_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    NEW.retired_at := NULL;
    RETURN NEW;
END
$$;

CREATE TRIGGER chart_lines_stamp BEFORE INSERT ON factortrail.chart_lines
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_lines_stamp();
ALTER TABLE factortrail.chart_lines ENABLE ALWAYS TRIGGER chart_lines_stamp;

-- The only UPDATE is the retire: retired_at goes from NULL to the server
-- clock and nothing else changes. A second retire, a change of any other
-- column, and a "un-retire" are refused. Numbers are compared as text so that
-- a change of scale alone is also a change.
CREATE FUNCTION factortrail.chart_lines_retire_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    IF OLD.retired_at IS NOT NULL THEN
        RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (line % is already retired)', OLD.id
            USING ERRCODE = 'restrict_violation';
    END IF;
    IF NEW.retired_at IS NULL
        OR (NEW.id, NEW.created_at, NEW.symbol, NEW.tf, NEW.kind, NEW.t1, NEW.p1::text, NEW.t2, NEW.p2::text, NEW.t3, NEW.p3::text, NEW.label)
        IS DISTINCT FROM
        (OLD.id, OLD.created_at, OLD.symbol, OLD.tf, OLD.kind, OLD.t1, OLD.p1::text, OLD.t2, OLD.p2::text, OLD.t3, OLD.p3::text, OLD.label)
    THEN
        RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (UPDATE of retired_at alone)'
            USING ERRCODE = 'restrict_violation';
    END IF;
    NEW.retired_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER chart_lines_retire_only BEFORE UPDATE ON factortrail.chart_lines
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_lines_retire_only();
ALTER TABLE factortrail.chart_lines ENABLE ALWAYS TRIGGER chart_lines_retire_only;

-- DELETE and TRUNCATE are refused for every role except the owner, who can
-- lift the trigger. A statement trigger fires even when no row matches.
CREATE FUNCTION factortrail.chart_lines_no_delete() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.chart_lines is insert and retire only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER chart_lines_no_delete BEFORE DELETE OR TRUNCATE ON factortrail.chart_lines
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_lines_no_delete();
ALTER TABLE factortrail.chart_lines ENABLE ALWAYS TRIGGER chart_lines_no_delete;
