-- Factortrail-owned virtual positions (hk 8872): a position is a chain of
-- append-only events, an `open` event and the later actions on it (stop set or
-- moved, target set, take partial, stop to breakeven, cancel unfilled, close).
-- Fills are never stored. They are decided from stored 1m bars when the
-- position is read, using only bars that open strictly after the event time.
--
-- Same rules as 0002: nothing here creates a role or a schema, every name is
-- schema-qualified (the pool runs with search_path = pg_catalog), every column
-- is immutable, the server clock stamps created_at, and the serve role is
-- meant to get SELECT and INSERT only (docs/service.md); the triggers below
-- refuse UPDATE, DELETE and TRUNCATE for everyone but a table owner who lifts
-- them.

-- True for a ladder of one to five levels as two flat arrays of the same
-- length, no NULLs, distinct positive prices, positive weights summing to
-- exactly one. Created by the owner like every function of this schema and
-- executable by PUBLIC (this file revokes nothing), which is how the serve
-- role's INSERT evaluates the CHECK that names it, so it comes first.
CREATE FUNCTION factortrail.position_ladder_ok(prices numeric[], weights numeric[])
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT CASE
        WHEN prices IS NULL OR weights IS NULL THEN false
        WHEN COALESCE(array_ndims(prices), 0) <> 1 OR COALESCE(array_ndims(weights), 0) <> 1 THEN false
        WHEN cardinality(prices) NOT BETWEEN 1 AND 5 OR cardinality(prices) <> cardinality(weights) THEN false
        WHEN array_position(prices, NULL::numeric) IS NOT NULL OR array_position(weights, NULL::numeric) IS NOT NULL THEN false
        ELSE
            (SELECT bool_and(p > 0) FROM unnest(prices) AS p)
            AND (SELECT bool_and(w > 0) FROM unnest(weights) AS w)
            AND (SELECT count(DISTINCT p) FROM unnest(prices) AS p) = cardinality(prices)
            AND (SELECT sum(w) FROM unnest(weights) AS w) = 1
    END
$$;

CREATE TABLE factortrail.position_events (
    id           bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    -- The id of the position's open event. An open event is its own position;
    -- the stamp trigger sets it, and a client value is replaced.
    position_id  bigint NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT clock_timestamp(),
    type         text NOT NULL,
    -- Who acted: the board login email, or the name of the session.
    actor        text NOT NULL,
    -- The chart the action was taken on.
    chart_market text NOT NULL,
    symbol       text NOT NULL,
    tf           text NOT NULL,
    -- open only
    side         text,
    quantity     numeric,
    notional     numeric,
    entry_kind   text,
    ladder_prices  numeric[],
    ladder_weights numeric[],
    -- The trade plan an open event started from. Not a foreign key: a
    -- REFERENCES would make TRUNCATE of trade_plans fail with an FK error
    -- before its append-only trigger refuses it. The stamp trigger checks it.
    plan_id      bigint,
    -- stop_set, stop_moved, target_set: the price. take_partial: the limit
    -- price, NULL for a market partial.
    price        numeric,
    -- take_partial: the share of the open quantity, above 0 and below 1.
    fraction     numeric,
    note         text,
    CONSTRAINT position_events_type CHECK (type IN
        ('open', 'stop_set', 'stop_moved', 'target_set', 'take_partial', 'stop_to_breakeven', 'cancel_unfilled', 'close')),
    CONSTRAINT position_events_actor CHECK (actor <> '' AND char_length(actor) <= 320),
    CONSTRAINT position_events_chart_market CHECK (
        (chart_market = 'upbit' AND symbol LIKE 'UPBIT:%') OR (chart_market = 'binance' AND symbol LIKE 'BINANCE:%')),
    CONSTRAINT position_events_symbol CHECK (symbol ~ '^[A-Z0-9]+:[A-Z0-9._-]+$'),
    CONSTRAINT position_events_tf CHECK (tf IN ('15m', '1h', '4h', '1d')),
    CONSTRAINT position_events_note CHECK (note IS NULL OR char_length(note) <= 500),
    CONSTRAINT position_events_plan CHECK (plan_id IS NULL OR plan_id > 0),
    CONSTRAINT position_events_position CHECK (position_id > 0 AND (type <> 'open' OR position_id = id)),
    -- Each type carries exactly its own columns. A CHECK passes when its
    -- expression is NULL, so every branch is spelled to be true or false and
    -- the whole is wrapped in COALESCE.
    CONSTRAINT position_events_shape CHECK (COALESCE(CASE type
        WHEN 'open' THEN
            side IN ('long', 'short')
            AND ((quantity IS NOT NULL AND quantity > 0 AND notional IS NULL)
                 OR (notional IS NOT NULL AND notional > 0 AND quantity IS NULL))
            AND price IS NULL AND fraction IS NULL
            AND ((entry_kind = 'market' AND ladder_prices IS NULL AND ladder_weights IS NULL)
                 OR (entry_kind = 'limit' AND factortrail.position_ladder_ok(ladder_prices, ladder_weights)))
        WHEN 'stop_set' THEN price IS NOT NULL AND price > 0 AND fraction IS NULL
        WHEN 'stop_moved' THEN price IS NOT NULL AND price > 0 AND fraction IS NULL
        WHEN 'target_set' THEN price IS NOT NULL AND price > 0 AND fraction IS NULL
        WHEN 'take_partial' THEN (price IS NULL OR price > 0) AND fraction IS NOT NULL AND fraction > 0 AND fraction < 1
        ELSE price IS NULL AND fraction IS NULL
    END, false)),
    CONSTRAINT position_events_open_columns CHECK (type = 'open' OR (
        side IS NULL AND quantity IS NULL AND notional IS NULL AND entry_kind IS NULL
        AND ladder_prices IS NULL AND ladder_weights IS NULL AND plan_id IS NULL))
);

CREATE INDEX position_events_position_idx ON factortrail.position_events (position_id, id);
CREATE INDEX position_events_symbol_idx ON factortrail.position_events (symbol, id DESC) WHERE type = 'open';

-- The server clock stamps every event. An open event is its own position; any
-- other event must name an open event of the same symbol, and nothing follows
-- a close. The refusals are CHECK violations that name a constraint, so the
-- store reports them as a rejection like any other.
CREATE FUNCTION factortrail.position_events_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    IF NEW.type = 'open' THEN
        NEW.position_id := NEW.id;
        IF NEW.plan_id IS NOT NULL AND NOT EXISTS (
            SELECT 1 FROM factortrail.trade_plans p WHERE p.id = NEW.plan_id
        ) THEN
            RAISE EXCEPTION 'trade plan % does not exist', NEW.plan_id
                USING ERRCODE = 'check_violation', CONSTRAINT = 'position_events_plan_ref';
        END IF;
        RETURN NEW;
    END IF;
    IF NOT EXISTS (
        SELECT 1 FROM factortrail.position_events o
        WHERE o.id = NEW.position_id AND o.type = 'open' AND o.symbol = NEW.symbol
    ) THEN
        RAISE EXCEPTION 'position % is not an open event of %', NEW.position_id, NEW.symbol
            USING ERRCODE = 'check_violation', CONSTRAINT = 'position_events_open_ref';
    END IF;
    IF EXISTS (
        SELECT 1 FROM factortrail.position_events c
        WHERE c.position_id = NEW.position_id AND c.type = 'close'
    ) THEN
        RAISE EXCEPTION 'position % is closed', NEW.position_id
            USING ERRCODE = 'check_violation', CONSTRAINT = 'position_events_after_close';
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER position_events_stamp BEFORE INSERT ON factortrail.position_events
    FOR EACH ROW EXECUTE FUNCTION factortrail.position_events_stamp();
ALTER TABLE factortrail.position_events ENABLE ALWAYS TRIGGER position_events_stamp;

CREATE FUNCTION factortrail.position_events_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.position_events is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER position_events_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.position_events
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.position_events_append_only();
ALTER TABLE factortrail.position_events ENABLE ALWAYS TRIGGER position_events_append_only;
