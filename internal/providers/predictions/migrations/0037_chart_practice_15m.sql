-- Allow 15m chart practice records (hk 9504).

ALTER TABLE factortrail.chart_practice
    DROP CONSTRAINT chart_practice_tf_check,
    ADD CONSTRAINT chart_practice_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_cup_handle
    DROP CONSTRAINT chart_practice_cup_handle_tf_check,
    ADD CONSTRAINT chart_practice_cup_handle_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_diamond
    DROP CONSTRAINT chart_practice_diamond_tf_check,
    ADD CONSTRAINT chart_practice_diamond_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_double
    DROP CONSTRAINT chart_practice_double_tf_check,
    ADD CONSTRAINT chart_practice_double_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_fakeout
    DROP CONSTRAINT chart_practice_fakeout_tf_check,
    ADD CONSTRAINT chart_practice_fakeout_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_channel
    DROP CONSTRAINT chart_practice_channel_tf_check,
    ADD CONSTRAINT chart_practice_channel_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_liquidity_sweep
    DROP CONSTRAINT chart_practice_liquidity_sweep_tf_check,
    ADD CONSTRAINT chart_practice_liquidity_sweep_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
ALTER TABLE factortrail.chart_practice_structure
    DROP CONSTRAINT chart_practice_structure_tf_check,
    ADD CONSTRAINT chart_practice_structure_tf_check CHECK (tf IN ('15m', '1h', '4h', '12h', '1d'));
