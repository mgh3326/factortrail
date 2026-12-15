-- Keep diamonds out of the legacy reader during an application rollback. Both
-- tables allocate IDs from the same sequence so replay links stay unique.
CREATE TABLE factortrail.chart_practice_diamond (
    LIKE factortrail.chart_practice,
    start_at timestamptz NOT NULL,
    start_price numeric NOT NULL,
    high_at timestamptz NOT NULL,
    apex_high numeric NOT NULL,
    low_at timestamptz NOT NULL,
    apex_low numeric NOT NULL,
    lower_high_at timestamptz NOT NULL,
    lower_high numeric NOT NULL,
    higher_low_at timestamptz NOT NULL,
    higher_low numeric NOT NULL,
    PRIMARY KEY (id),
    CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    CHECK (char_length(symbol) BETWEEN 1 AND 64),
    CHECK (tf IN ('1h', '1d')),
    CHECK (kind = 'diamond' AND direction IN ('bull', 'bear')),
    CHECK (deadline BETWEEN 1 AND 180 AND char_length(note) <= 500),
    CHECK (cursor_at < saved_at),
    CHECK (start_at < LEAST(high_at, low_at) AND
           GREATEST(high_at, low_at) < LEAST(lower_high_at, higher_low_at) AND
           GREATEST(lower_high_at, higher_low_at) <= cursor_at),
    CHECK (apex_low > 0 AND apex_high < 'Infinity'::numeric AND
           apex_low < start_price AND start_price < apex_high AND
           apex_low < higher_low AND higher_low < lower_high AND lower_high < apex_high),
    CHECK (top = apex_high AND bottom = apex_low AND target = 0 AND
           stop = CASE direction WHEN 'bull' THEN apex_low ELSE apex_high END)
);

ALTER TABLE factortrail.chart_practice_diamond
    ALTER COLUMN id SET DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass);

CREATE INDEX chart_practice_diamond_symbol
    ON factortrail.chart_practice_diamond (market, symbol, id DESC);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_diamond
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_diamond ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_diamond
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_diamond ENABLE ALWAYS TRIGGER chart_practice_append_only;
