-- Chart practice on 4h and 12h bars, and 12h saved lines and virtual positions
-- (hk 9143). Only CHECK constraints widen: no column, table or grant changes.

-- The practice tables took 1h and 1d only.
ALTER TABLE factortrail.chart_practice
    DROP CONSTRAINT chart_practice_tf_check,
    ADD CONSTRAINT chart_practice_tf_check CHECK (tf IN ('1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_cup_handle
    DROP CONSTRAINT chart_practice_cup_handle_tf_check,
    ADD CONSTRAINT chart_practice_cup_handle_tf_check CHECK (tf IN ('1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_diamond
    DROP CONSTRAINT chart_practice_diamond_tf_check,
    ADD CONSTRAINT chart_practice_diamond_tf_check CHECK (tf IN ('1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_double
    DROP CONSTRAINT chart_practice_double_tf_check,
    ADD CONSTRAINT chart_practice_double_tf_check CHECK (tf IN ('1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_fakeout
    DROP CONSTRAINT chart_practice_fakeout_tf_check,
    ADD CONSTRAINT chart_practice_fakeout_tf_check CHECK (tf IN ('1h', '4h', '12h', '1d'));

-- Saved lines align their anchors with tf_seconds, which had no 12h. Adding a
-- value changes no stored row's answer.
CREATE OR REPLACE FUNCTION factortrail.tf_seconds(tf text) RETURNS integer
LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
AS $$ SELECT CASE tf WHEN '15m' THEN 900 WHEN '1h' THEN 3600 WHEN '4h' THEN 14400 WHEN '12h' THEN 43200 WHEN '1d' THEN 86400 END $$;

ALTER TABLE factortrail.chart_lines
    DROP CONSTRAINT chart_lines_tf,
    ADD CONSTRAINT chart_lines_tf CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));

ALTER TABLE factortrail.position_events
    DROP CONSTRAINT position_events_tf,
    ADD CONSTRAINT position_events_tf CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
