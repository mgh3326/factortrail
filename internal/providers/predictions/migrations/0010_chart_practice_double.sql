-- Keep double reversals out of the legacy reader during an application rollback.
CREATE TABLE factortrail.chart_practice_double (
    LIKE factortrail.chart_practice,
    double_anchors jsonb NOT NULL,
    PRIMARY KEY (id),
    CHECK (market IN ('upbit', 'binance', 'kr', 'us')),
    CHECK (char_length(symbol) BETWEEN 1 AND 64),
    CHECK (tf IN ('1h', '1d')),
    CHECK (deadline BETWEEN 1 AND 180 AND char_length(note) <= 500),
    CHECK (cursor_at < saved_at),
    CHECK (bottom > 0 AND bottom < top AND top < 'Infinity'::numeric),
    CHECK (stop > 0 AND target > 0 AND stop < 'Infinity'::numeric AND target < 'Infinity'::numeric),
    CHECK ((direction = 'bull' AND stop < bottom AND target > top) OR
           (direction = 'bear' AND stop > top AND target < bottom)),
    CHECK (
            double_anchors IS NOT NULL AND
            jsonb_typeof(double_anchors) = 'object' AND
            double_anchors ?& ARRAY['First', 'Neck', 'Second', 'FirstShape', 'SecondShape', 'EntryStyle'] AND
            owner_email IS NOT NULL AND char_length(owner_email) BETWEEN 1 AND 320 AND rr_side IS NOT NULL AND
            rr_entry IS NOT NULL AND rr_stop IS NOT NULL AND rr_target IS NOT NULL AND
            COALESCE(double_anchors ->> 'FirstShape', '') IN ('adam', 'eve') AND
            COALESCE(double_anchors ->> 'SecondShape', '') IN ('adam', 'eve') AND
            COALESCE(double_anchors ->> 'EntryStyle', '') IN ('next_open', 'retest_limit') AND
            rr_entry = CASE WHEN kind = 'double_bottom' THEN top ELSE bottom END AND
            rr_stop = stop AND rr_target = target AND
            ((kind = 'double_bottom' AND direction = 'bull' AND rr_side = 'long') OR
             (kind = 'double_top' AND direction = 'bear' AND rr_side = 'short'))
    )
);

ALTER TABLE factortrail.chart_practice_double
    ALTER COLUMN id SET DEFAULT nextval('factortrail.chart_practice_id_seq'::regclass);

CREATE INDEX chart_practice_double_owner
    ON factortrail.chart_practice_double (translate(owner_email, 'ABCDEFGHIJKLMNOPQRSTUVWXYZ', 'abcdefghijklmnopqrstuvwxyz'), market, symbol, id DESC);

CREATE TRIGGER chart_practice_stamp BEFORE INSERT ON factortrail.chart_practice_double
    FOR EACH ROW EXECUTE FUNCTION factortrail.chart_practice_stamp();
ALTER TABLE factortrail.chart_practice_double ENABLE ALWAYS TRIGGER chart_practice_stamp;

CREATE TRIGGER chart_practice_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON factortrail.chart_practice_double
    FOR EACH STATEMENT EXECUTE FUNCTION factortrail.chart_practice_append_only();
ALTER TABLE factortrail.chart_practice_double ENABLE ALWAYS TRIGGER chart_practice_append_only;
