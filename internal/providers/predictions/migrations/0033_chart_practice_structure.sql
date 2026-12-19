CREATE TABLE factortrail.chart_practice_structure (
    id bigint PRIMARY KEY DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass),
    market text NOT NULL CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    symbol text NOT NULL CHECK (char_length(symbol) BETWEEN 1 AND 64),
    tf text NOT NULL CHECK (tf IN ('1h', '4h', '12h', '1d')),
    owner_email text NOT NULL CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    session_start timestamptz NOT NULL,
    bar_at timestamptz NOT NULL,
    state text NOT NULL CHECK (state IN ('kept', 'review', 'opposite', 'undecided')),
    reference_price numeric CHECK (reference_price IS NULL OR (reference_price > 0 AND reference_price < 'Infinity'::numeric)),
    expected_state text NOT NULL CHECK (expected_state IN ('kept', 'review', 'opposite', 'undecided')),
    rule_version text NOT NULL CHECK (char_length(rule_version) BETWEEN 1 AND 64),
    saved_at timestamptz NOT NULL,
    CHECK (bar_at >= session_start),
    CHECK (bar_at < saved_at)
);

CREATE UNIQUE INDEX chart_practice_structure_step
    ON factortrail.chart_practice_structure (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), market, symbol, tf, session_start, bar_at);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_structure
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_structure ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_structure
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_structure ENABLE ALWAYS TRIGGER chart_practice_append_only;
