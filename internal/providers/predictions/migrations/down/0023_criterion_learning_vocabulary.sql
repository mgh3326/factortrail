LOCK TABLE factortrail.criterion_versions IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.criterion_versions
        WHERE concept IN ('channel', 'double', 'trap')
            OR entry_rule IN ('breakout_touch', 'close_beyond')
            OR targets ->> 'kind' = 'projection') THEN
        RAISE EXCEPTION 'criterion vocabulary migration cannot be reversed while rows use it'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

ALTER TABLE factortrail.criterion_versions
    DROP CONSTRAINT criterion_versions_concept_check,
    ADD CONSTRAINT criterion_versions_concept_check CHECK (concept IN ('fakeout', 'order_block', 'fvg',
        'liquidity_sweep', 'adam_eve', 'diamond', 'cup_handle', 'head_shoulders', 'trendline')),
    DROP CONSTRAINT criterion_versions_entry_rule_check,
    ADD CONSTRAINT criterion_versions_entry_rule_check CHECK (entry_rule IN ('retest', 'close_back_inside',
        'limit_at_level'));

CREATE OR REPLACE FUNCTION factortrail.criterion_targets_ok(targets jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT
AS $$
    SELECT CASE
        WHEN targets = '{"kind":"opposite_level"}'::jsonb THEN true
        WHEN targets ->> 'kind' = 'r_multiple' AND jsonb_typeof(targets -> 'r_multiples') = 'array' THEN
            targets - 'kind' - 'r_multiples' = '{}'::jsonb
            AND jsonb_array_length(targets -> 'r_multiples') BETWEEN 1 AND 20
            AND NOT jsonb_path_exists(targets -> 'r_multiples', '$[*] ? (@.type() != "number" || @ <= 0)')
        ELSE false END
$$;
