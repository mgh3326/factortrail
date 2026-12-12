-- Factortrail-owned chart predictions. The schema and its owner role are
-- provisioned once outside this file; nothing here creates a role, a schema
-- or touches another schema. Every name is schema-qualified because the pool
-- runs with search_path = pg_catalog.

CREATE FUNCTION factortrail.tf_seconds(tf text) RETURNS integer
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$ SELECT CASE tf WHEN '15m' THEN 900 WHEN '1h' THEN 3600 WHEN '4h' THEN 14400 WHEN '1d' THEN 86400 END $$;

CREATE TABLE factortrail.chart_predictions (
    id                 bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at         timestamptz NOT NULL DEFAULT clock_timestamp(),
    mode               text NOT NULL,
    author             text NOT NULL,
    symbol             text NOT NULL,
    tf                 text NOT NULL,
    cutoff_at          timestamptz NOT NULL,
    target_bar_open_at timestamptz NOT NULL,
    kind               text NOT NULL,
    level              numeric NOT NULL,
    probability        numeric NOT NULL,
    invalidation       text,
    rationale          text,
    context            jsonb,
    CONSTRAINT chart_predictions_mode CHECK (mode IN ('live', 'blind')),
    CONSTRAINT chart_predictions_author CHECK (author <> ''),
    CONSTRAINT chart_predictions_symbol CHECK (symbol ~ '^[A-Z0-9]+:[A-Z0-9._-]+$'),
    CONSTRAINT chart_predictions_tf CHECK (tf IN ('15m', '1h', '4h', '1d')),
    CONSTRAINT chart_predictions_kind CHECK (kind IN ('close_above', 'close_below', 'touch_above', 'touch_below')),
    CONSTRAINT chart_predictions_probability CHECK (probability >= 0 AND probability <= 1),
    CONSTRAINT chart_predictions_target_aligned CHECK (
        mod(extract(epoch FROM target_bar_open_at)::numeric, factortrail.tf_seconds(tf)::numeric) = 0),
    -- A live prediction is made before the target bar closes; its data cutoff
    -- is the server clock at the moment of writing.
    CONSTRAINT chart_predictions_live_timing CHECK (
        mode <> 'live' OR (
            cutoff_at = created_at
            AND created_at < target_bar_open_at + factortrail.tf_seconds(tf) * interval '1 second')),
    -- A blind prediction saw data only up to a cutoff at or before the target
    -- bar's open, and is written after that cutoff.
    CONSTRAINT chart_predictions_blind_timing CHECK (
        mode <> 'blind' OR (cutoff_at <= target_bar_open_at AND cutoff_at < created_at))
);

CREATE INDEX chart_predictions_symbol_created_idx ON factortrail.chart_predictions (symbol, created_at DESC);
CREATE INDEX chart_predictions_created_idx ON factortrail.chart_predictions (created_at DESC);

-- The server clock stamps every row: a client-supplied created_at is replaced,
-- and a live row's cutoff is that same instant. As with the trigger below, the
-- table's owner can disable it; every other role cannot.
CREATE FUNCTION factortrail.chart_predictions_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    IF NEW.mode = 'live' THEN
        NEW.cutoff_at := NEW.created_at;
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER chart_predictions_stamp BEFORE INSERT ON factortrail.chart_predictions
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_predictions_stamp();
ALTER TABLE factortrail.chart_predictions ENABLE ALWAYS TRIGGER chart_predictions_stamp;

-- Append-only for every role except the table's owner. An ALWAYS trigger fires
-- even under session_replication_role = replica, and a statement trigger fires
-- even when no row matches, so DELETE on an empty table is refused too. The
-- owner can still ALTER TABLE ... DISABLE TRIGGER, so `factortrail migrate`
-- (the owner) is the only role that can lift this; `serve` runs as a non-owner
-- role with SELECT and INSERT only.
CREATE FUNCTION factortrail.chart_predictions_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.chart_predictions is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER chart_predictions_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_predictions
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_predictions_append_only();
ALTER TABLE factortrail.chart_predictions ENABLE ALWAYS TRIGGER chart_predictions_append_only;
