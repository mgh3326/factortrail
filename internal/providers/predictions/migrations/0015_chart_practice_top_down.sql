CREATE TABLE factortrail.chart_practice_top_down (
    id bigint PRIMARY KEY DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass),
    market text NOT NULL CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    symbol text NOT NULL CHECK (char_length(symbol) BETWEEN 1 AND 64),
    htf text NOT NULL CHECK (htf ~ '^[0-9]+[hdw]$'),
    htf_trend text NOT NULL CHECK (htf_trend IN ('up', 'down', 'range')),
    zone_tf text NOT NULL CHECK (zone_tf ~ '^[0-9]+[mhdw]$'),
    trigger_tf text NOT NULL CHECK (trigger_tf ~ '^[0-9]+[mhdw]$'),
    zone_start_at timestamptz NOT NULL,
    zone_end_at timestamptz NOT NULL,
    zone_top numeric NOT NULL CHECK (zone_top > 0 AND zone_top < 'Infinity'::numeric),
    zone_bottom numeric NOT NULL CHECK (zone_bottom > 0 AND zone_bottom < zone_top),
    trigger_at timestamptz NOT NULL,
    direction text NOT NULL CHECK (direction IN ('bull', 'bear')),
    entry numeric NOT NULL CHECK (entry > 0 AND entry < 'Infinity'::numeric),
    stop numeric NOT NULL CHECK (stop > 0 AND stop < 'Infinity'::numeric),
    target numeric NOT NULL CHECK (target > 0 AND target < 'Infinity'::numeric),
    target2 numeric CHECK (target2 IS NULL OR (target2 > 0 AND target2 < 'Infinity'::numeric)),
    deadline integer NOT NULL CHECK (deadline BETWEEN 1 AND 180),
    evidence text[] NOT NULL CHECK (
        cardinality(evidence) BETWEEN 1 AND 10 AND
        evidence <@ ARRAY['htf_trend_agrees', 'htf_zone', 'order_block', 'fvg', 'fakeout', 'sweep', 'level', 'channel', 'pattern', 'other']::text[]
    ),
    evidence_other text NOT NULL DEFAULT '' CHECK (
        char_length(evidence_other) <= 200 AND
        (('other' = ANY(evidence) AND evidence_other <> '') OR (NOT ('other' = ANY(evidence)) AND evidence_other = ''))
    ),
    note text NOT NULL CHECK (char_length(note) <= 500),
    owner_email text NOT NULL CHECK (char_length(owner_email) BETWEEN 1 AND 320),
    saved_at timestamptz NOT NULL,
    CHECK (htf <> zone_tf AND zone_tf <> trigger_tf AND htf <> trigger_tf),
    CHECK (zone_start_at < zone_end_at AND zone_end_at <= trigger_at AND trigger_at < saved_at),
    CHECK ((direction = 'bull' AND stop < entry AND target > entry) OR
           (direction = 'bear' AND stop > entry AND target < entry)),
    CHECK (target2 IS NULL OR
           (direction = 'bull' AND target2 > target) OR
           (direction = 'bear' AND target2 < target))
);

CREATE INDEX chart_practice_top_down_owner
    ON factortrail.chart_practice_top_down (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), market, symbol, id DESC);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_top_down
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_top_down ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_top_down
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_top_down ENABLE ALWAYS TRIGGER chart_practice_append_only;
