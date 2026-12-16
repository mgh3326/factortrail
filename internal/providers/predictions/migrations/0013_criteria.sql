CREATE TABLE factortrail.criteria (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    key        text NOT NULL UNIQUE CHECK (key ~ '^[a-z][a-z0-9_-]{0,63}$'),
    created_at timestamptz NOT NULL DEFAULT clock_timestamp()
);

CREATE FUNCTION factortrail.criterion_conditions_ok(conditions jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT
AS $$
    SELECT CASE WHEN jsonb_typeof(conditions) <> 'object' THEN false ELSE NOT EXISTS (
        SELECT 1 FROM jsonb_each(conditions)
        WHERE (CASE key
            WHEN 'allowed_structures' THEN jsonb_typeof(value) = 'array'
                AND NOT jsonb_path_exists(value, '$[*] ? (@.type() != "string" || @ == "")')
            WHEN 'min_r' THEN jsonb_typeof(value) = 'number' AND value > '0'::jsonb
            WHEN 'max_bars_between' THEN CASE WHEN jsonb_typeof(value) = 'number'
                THEN (value::numeric BETWEEN 1 AND 2147483647) AND value::numeric = trunc(value::numeric)
                ELSE false END
            WHEN 'min_box_height_pct' THEN jsonb_typeof(value) = 'number' AND value > '0'::jsonb AND value <= '100'::jsonb
            WHEN 'direction' THEN value IN ('"long"'::jsonb, '"short"'::jsonb, '"both"'::jsonb)
            ELSE false END) IS NOT TRUE
    ) END
$$;

CREATE FUNCTION factortrail.criterion_symbols_ok(symbols jsonb, market text) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT
AS $$
    SELECT CASE WHEN jsonb_typeof(symbols -> market) = 'array' THEN (
        symbols - market = '{}'::jsonb AND jsonb_array_length(symbols -> market) BETWEEN 1 AND 100
        AND NOT EXISTS (
            SELECT 1 FROM jsonb_array_elements(symbols -> market) AS symbol(value)
            WHERE jsonb_typeof(value) <> 'string' OR (value #>> '{}') !~ '^[A-Z0-9][A-Z0-9._:-]{0,39}$'
        )
    ) ELSE false END
$$;

CREATE FUNCTION factortrail.criterion_targets_ok(targets jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT
AS $$
    SELECT CASE
        WHEN targets = '{"kind":"opposite_level"}'::jsonb THEN true
        WHEN targets ->> 'kind' = 'r_multiple' AND jsonb_typeof(targets -> 'r_multiples') = 'array' THEN
            targets - 'kind' - 'r_multiples' = '{}'::jsonb
            AND jsonb_array_length(targets -> 'r_multiples') BETWEEN 1 AND 20
            AND NOT jsonb_path_exists(targets -> 'r_multiples', '$[*] ? (@.type() != "number" || @ <= 0)')
        ELSE false END
$$;

CREATE TABLE factortrail.criterion_versions (
    criterion_id    bigint NOT NULL REFERENCES factortrail.criteria (id),
    version         integer NOT NULL CHECK (version > 0),
    created_at      timestamptz NOT NULL DEFAULT clock_timestamp(),
    strategy_id     text NOT NULL UNIQUE,
    concept         text NOT NULL CHECK (concept IN ('fakeout', 'order_block', 'fvg', 'liquidity_sweep',
        'adam_eve', 'diamond', 'cup_handle', 'head_shoulders', 'trendline')),
    markets         text[] NOT NULL,
    watched_symbols jsonb NOT NULL CHECK (factortrail.criterion_symbols_ok(watched_symbols, markets[1])),
    timeframes      text[] NOT NULL CHECK (
        cardinality(timeframes) BETWEEN 1 AND 5 AND array_ndims(timeframes) = 1
        AND timeframes <@ ARRAY['15m', '1h', '4h', '12h', '1d']),
    conditions      jsonb NOT NULL CHECK (factortrail.criterion_conditions_ok(conditions)),
    entry_rule      text NOT NULL CHECK (entry_rule IN ('retest', 'close_back_inside', 'limit_at_level')),
    stop_rule       text NOT NULL CHECK (stop_rule IN ('beyond_extreme', 'box_edge')),
    targets         jsonb NOT NULL CHECK (factortrail.criterion_targets_ok(targets)),
    risk_kind       text NOT NULL,
    risk_value      double precision NOT NULL CHECK (
        risk_value > 0 AND risk_value < 'Infinity'::double precision AND
        ((risk_kind = 'fraction' AND risk_value <= 1) OR risk_kind = 'fixed_amount')),
    mock_account    text NOT NULL,
    state           text NOT NULL CHECK (state IN ('draft', 'active', 'paused')),
    note            text NOT NULL CHECK (octet_length(note) <= 4000),
    PRIMARY KEY (criterion_id, version),
    CONSTRAINT criterion_market_account CHECK (CASE mock_account
        WHEN 'kiwoom_mock' THEN markets = ARRAY['kr']
        WHEN 'kiwoom_mock_us' THEN markets = ARRAY['us']
        WHEN 'binance_spot_demo' THEN markets = ARRAY['binance']
        WHEN 'alpaca_paper' THEN markets = ARRAY['us']
        ELSE false END)
);

CREATE FUNCTION factortrail.criterion_stamp() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    NEW.created_at := clock_timestamp();
    IF TG_TABLE_NAME = 'criterion_versions' THEN
        SELECT 'criterion.' || key || '.v' || NEW.version INTO NEW.strategy_id
        FROM factortrail.criteria WHERE id = NEW.criterion_id;
    END IF;
    RETURN NEW;
END
$$;

CREATE TRIGGER criteria_stamp BEFORE INSERT ON factortrail.criteria
    FOR EACH ROW EXECUTE FUNCTION factortrail.criterion_stamp();
ALTER TABLE factortrail.criteria ENABLE ALWAYS TRIGGER criteria_stamp;

CREATE TRIGGER criterion_versions_stamp BEFORE INSERT ON factortrail.criterion_versions
    FOR EACH ROW EXECUTE FUNCTION factortrail.criterion_stamp();
ALTER TABLE factortrail.criterion_versions ENABLE ALWAYS TRIGGER criterion_versions_stamp;

CREATE FUNCTION factortrail.criterion_append_only() RETURNS trigger
LANGUAGE plpgsql
AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.% is append-only (% refused)', TG_TABLE_NAME, TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER criteria_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.criteria
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.criterion_append_only();
ALTER TABLE factortrail.criteria ENABLE ALWAYS TRIGGER criteria_append_only;

CREATE TRIGGER criterion_versions_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.criterion_versions
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.criterion_append_only();
ALTER TABLE factortrail.criterion_versions ENABLE ALWAYS TRIGGER criterion_versions_append_only;
