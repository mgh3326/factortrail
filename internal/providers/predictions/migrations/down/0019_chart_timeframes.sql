LOCK TABLE factortrail.chart_practice, factortrail.chart_practice_cup_handle,
    factortrail.chart_practice_diamond, factortrail.chart_practice_double,
    factortrail.chart_practice_fakeout, factortrail.chart_lines,
    factortrail.position_events IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice WHERE tf IN ('4h', '12h')) OR
       EXISTS (SELECT 1 FROM factortrail.chart_practice_cup_handle WHERE tf IN ('4h', '12h')) OR
       EXISTS (SELECT 1 FROM factortrail.chart_practice_diamond WHERE tf IN ('4h', '12h')) OR
       EXISTS (SELECT 1 FROM factortrail.chart_practice_double WHERE tf IN ('4h', '12h')) OR
       EXISTS (SELECT 1 FROM factortrail.chart_practice_fakeout WHERE tf IN ('4h', '12h')) OR
       EXISTS (SELECT 1 FROM factortrail.chart_lines WHERE tf = '12h') OR
       EXISTS (SELECT 1 FROM factortrail.position_events WHERE tf = '12h') THEN
        RAISE EXCEPTION 'chart timeframes migration cannot be reversed while rows use them'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.chart_practice
    DROP CONSTRAINT chart_practice_tf_check,
    ADD CONSTRAINT chart_practice_tf_check CHECK (tf IN ('1h', '1d'));
ALTER TABLE factortrail.chart_practice_cup_handle
    DROP CONSTRAINT chart_practice_cup_handle_tf_check,
    ADD CONSTRAINT chart_practice_cup_handle_tf_check CHECK (tf IN ('1h', '1d'));
ALTER TABLE factortrail.chart_practice_diamond
    DROP CONSTRAINT chart_practice_diamond_tf_check,
    ADD CONSTRAINT chart_practice_diamond_tf_check CHECK (tf IN ('1h', '1d'));
ALTER TABLE factortrail.chart_practice_double
    DROP CONSTRAINT chart_practice_double_tf_check,
    ADD CONSTRAINT chart_practice_double_tf_check CHECK (tf IN ('1h', '1d'));
ALTER TABLE factortrail.chart_practice_fakeout
    DROP CONSTRAINT chart_practice_fakeout_tf_check,
    ADD CONSTRAINT chart_practice_fakeout_tf_check CHECK (tf IN ('1h', '1d'));

ALTER TABLE factortrail.chart_lines
    DROP CONSTRAINT chart_lines_tf,
    ADD CONSTRAINT chart_lines_tf CHECK (tf IN ('15m', '1h', '4h', '1d'));
ALTER TABLE factortrail.position_events
    DROP CONSTRAINT position_events_tf,
    ADD CONSTRAINT position_events_tf CHECK (tf IN ('15m', '1h', '4h', '1d'));

CREATE OR REPLACE FUNCTION factortrail.tf_seconds(tf text) RETURNS integer
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$ SELECT CASE tf WHEN '15m' THEN 900 WHEN '1h' THEN 3600 WHEN '4h' THEN 14400 WHEN '1d' THEN 86400 END $$;
