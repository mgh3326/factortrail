-- Keep cups out of the legacy reader during an application rollback. Both
-- tables allocate IDs from the same sequence so replay links stay unique.
CREATE TABLE factortrail.chart_practice_cup_handle (
    LIKE factortrail.chart_practice,
    cup_left_at timestamptz NOT NULL,
    cup_left numeric NOT NULL,
    cup_bottom_at timestamptz NOT NULL,
    cup_bottom numeric NOT NULL,
    cup_right_at timestamptz NOT NULL,
    cup_right numeric NOT NULL,
    cup_handle_at timestamptz NOT NULL,
    cup_handle numeric NOT NULL,
    PRIMARY KEY (id),
    CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    CHECK (char_length(symbol) BETWEEN 1 AND 64),
    CHECK (tf IN ('1h', '1d')),
    CHECK (kind = 'cup_handle' AND direction = 'bull'),
    CHECK (deadline BETWEEN 1 AND 180 AND char_length(note) <= 500),
    CHECK (cursor_at < saved_at),
    CHECK (cup_left_at < cup_bottom_at AND cup_bottom_at < cup_right_at AND
           cup_right_at < cup_handle_at AND cup_handle_at <= cursor_at),
    CHECK (cup_left > 0 AND cup_left < 'Infinity'::numeric AND
           cup_bottom > 0 AND cup_bottom < LEAST(cup_left, cup_right) AND
           cup_right < 'Infinity'::numeric AND cup_handle > 0 AND cup_handle < cup_right),
    CHECK (top = cup_right AND bottom = cup_bottom AND stop = cup_handle AND
           target > top AND target < 'Infinity'::numeric)
);

ALTER TABLE factortrail.chart_practice_cup_handle
    ALTER COLUMN id SET DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass);

CREATE INDEX chart_practice_cup_handle_symbol
    ON factortrail.chart_practice_cup_handle (market, symbol, id DESC);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_cup_handle
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_cup_handle ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_cup_handle
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_cup_handle ENABLE ALWAYS TRIGGER chart_practice_append_only;
