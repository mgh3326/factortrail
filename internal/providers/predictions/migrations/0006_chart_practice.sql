CREATE TABLE factortrail.chart_practice (
    id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    market text NOT NULL CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    symbol text NOT NULL CHECK (char_length(symbol) BETWEEN 1 AND 64),
    tf text NOT NULL CHECK (tf IN ('1h', '1d')),
    kind text NOT NULL CHECK (kind IN ('order_block', 'fvg', 'other')),
    direction text NOT NULL CHECK (direction IN ('bull', 'bear')),
    top numeric NOT NULL CHECK (top > 0 AND top < 'Infinity'::numeric),
    bottom numeric NOT NULL CHECK (bottom > 0 AND bottom < top),
    stop numeric NOT NULL CHECK (stop > 0 AND stop < 'Infinity'::numeric),
    target numeric NOT NULL CHECK (target > 0 AND target < 'Infinity'::numeric),
    deadline integer NOT NULL CHECK (deadline BETWEEN 1 AND 180),
    note text NOT NULL CHECK (char_length(note) <= 500),
    cursor_at timestamptz NOT NULL,
    saved_at timestamptz NOT NULL,
    CHECK ((direction = 'bull' AND stop <= bottom AND target > top) OR
           (direction = 'bear' AND stop >= top AND target < bottom)),
    CHECK (cursor_at < saved_at)
);

CREATE INDEX chart_practice_symbol ON factortrail.chart_practice (market, symbol, id DESC);

CREATE FUNCTION factortrail.chart_practice_stamp() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    NEW.saved_at := clock_timestamp();
    RETURN NEW;
END
$$;

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE FUNCTION factortrail.chart_practice_append_only() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'factortrail.chart_practice is append-only (% refused)', TG_OP
        USING ERRCODE = 'restrict_violation';
END
$$;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice ENABLE ALWAYS TRIGGER chart_practice_append_only;
