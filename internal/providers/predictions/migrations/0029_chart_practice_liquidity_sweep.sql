CREATE TABLE factortrail.chart_practice_liquidity_sweep (
    id bigint PRIMARY KEY DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass),
    market text NOT NULL CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    symbol text NOT NULL CHECK (char_length(symbol) BETWEEN 1 AND 64),
    tf text NOT NULL CHECK (tf IN ('1h', '4h', '12h', '1d')),
    direction text NOT NULL CHECK (direction IN ('bull', 'bear')),
    stop numeric NOT NULL CHECK (stop > 0 AND stop < 'Infinity'::numeric),
    target numeric NOT NULL CHECK (target > 0 AND target < 'Infinity'::numeric),
    deadline integer NOT NULL CHECK (deadline BETWEEN 1 AND 180),
    note text NOT NULL CHECK (char_length(note) <= 500),
    cursor_at timestamptz NOT NULL,
    saved_at timestamptz NOT NULL CHECK (cursor_at < saved_at),
    owner_email text NOT NULL CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    plan jsonb NOT NULL CHECK (jsonb_typeof(plan) = 'object' AND plan ?& ARRAY['Boundary', 'Entry'] AND jsonb_typeof(plan->'Entry') = 'string'),
    CHECK ((direction = 'bull' AND stop < target) OR (direction = 'bear' AND stop > target))
);

CREATE INDEX chart_practice_liquidity_sweep_owner
    ON factortrail.chart_practice_liquidity_sweep (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), market, symbol, id DESC);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_liquidity_sweep
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_liquidity_sweep ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_liquidity_sweep
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_liquidity_sweep ENABLE ALWAYS TRIGGER chart_practice_append_only;
