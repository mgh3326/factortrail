-- Factortrail-owned virtual trade plans (hk 8845): a plan is a zone, a stop and
-- up to three targets that an author made public at published_at. Scoring is
-- never stored; it is computed from bars when read. Same rules as
-- chart_predictions: append-only for every role except the owner, and the
-- server clock stamps created_at.

CREATE TABLE factortrail.trade_plans (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    author_kind  text NOT NULL,
    author       text NOT NULL,
    symbol       text NOT NULL,
    tf           text NOT NULL,
    side         text NOT NULL,
    published_at timestamptz NOT NULL,
    source_ref   text,
    entry_low    numeric NOT NULL,
    entry_high   numeric NOT NULL,
    entry_rule   text NOT NULL,
    stop         numeric NOT NULL,
    targets      numeric[] NOT NULL,
    partial      text NOT NULL,
    expires_at   timestamptz NOT NULL,
    rationale    text,
    -- What was known at published_at, computed by the server before the insert
    -- (see internal/plancontext); immutable with the row like every column.
    context      jsonb NOT NULL,
    -- Set by the stamp trigger from created_at and published_at; a client
    -- value is replaced, and the CHECK below keeps it consistent.
    record_mode  text NOT NULL,
    CONSTRAINT trade_plans_author_kind CHECK (author_kind IN ('operator', 'claude', 'analyst', 'rule')),
    CONSTRAINT trade_plans_author CHECK (author <> ''),
    CONSTRAINT trade_plans_symbol CHECK (symbol ~ '^[A-Z0-9]+:[A-Z0-9._-]+$'),
    CONSTRAINT trade_plans_tf CHECK (tf IN ('15m', '1h', '4h', '1d')),
    CONSTRAINT trade_plans_side CHECK (side IN ('long', 'short')),
    CONSTRAINT trade_plans_entry_rule CHECK (entry_rule IN ('touch', 'close_back')),
    CONSTRAINT trade_plans_partial CHECK (partial IN ('none', 'half_at_t1_then_stop_to_entry')),
    CONSTRAINT trade_plans_record_mode CHECK (record_mode IN ('live', 'retro')),
    CONSTRAINT trade_plans_context CHECK (jsonb_typeof(context) = 'object'),
    CONSTRAINT trade_plans_zone CHECK (entry_low > 0 AND entry_low <= entry_high),
    -- One flat array of one to three numbers: array_length('{}') and targets[1] of a
    -- 2-D array are NULL, which a CHECK lets through, so each test is spelled out.
    CONSTRAINT trade_plans_target_count CHECK (
        COALESCE(array_ndims(targets), 0) = 1
        AND COALESCE(cardinality(targets), 0) BETWEEN 1 AND 3
        AND array_position(targets, NULL::numeric) IS NULL),
    -- A long's stop is below the zone and its targets rise above it; a short is
    -- the mirror. targets[2] and targets[3] are NULL when the array is shorter.
    CONSTRAINT trade_plans_geometry CHECK (
        (side = 'long' AND stop > 0 AND stop < entry_low AND targets[1] > entry_high
            AND (targets[2] IS NULL OR targets[2] > targets[1])
            AND (targets[3] IS NULL OR targets[3] > targets[2]))
        OR (side = 'short' AND stop > entry_high AND targets[1] > 0 AND targets[1] < entry_low
            AND (targets[2] IS NULL OR (targets[2] > 0 AND targets[2] < targets[1]))
            AND (targets[3] IS NULL OR (targets[3] > 0 AND targets[3] < targets[2])))),
    CONSTRAINT trade_plans_expiry CHECK (expires_at > published_at),
    -- A plan can be told no more than five minutes before it is recorded.
    CONSTRAINT trade_plans_published_not_future CHECK (published_at <= created_at + 300 * interval '1 second'),
    CONSTRAINT trade_plans_record_mode_rule CHECK (
        record_mode = CASE WHEN created_at <= published_at + 300 * interval '1 second' THEN 'live' ELSE 'retro' END)
);

CREATE INDEX trade_plans_symbol_created_idx ON factortrail.trade_plans (symbol, created_at DESC);
CREATE INDEX trade_plans_created_idx ON factortrail.trade_plans (created_at DESC);

CREATE FUNCTION factortrail.trade_plans_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    NEW.record_mode := CASE WHEN NEW.created_at <= NEW.published_at + 300 * interval '1 second' THEN 'live' ELSE 'retro' END;
    RETURN NEW;
END
$$;

CREATE TRIGGER trade_plans_stamp BEFORE INSERT ON factortrail.trade_plans
    FOR EACH ROW EXECUTE FUNCTION factortrail.trade_plans_stamp();
ALTER TABLE factortrail.trade_plans ENABLE ALWAYS TRIGGER trade_plans_stamp;

CREATE FUNCTION factortrail.trade_plans_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.trade_plans is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER trade_plans_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.trade_plans
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.trade_plans_append_only();
ALTER TABLE factortrail.trade_plans ENABLE ALWAYS TRIGGER trade_plans_append_only;
