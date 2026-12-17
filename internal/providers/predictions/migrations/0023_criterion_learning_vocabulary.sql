-- Criteria vocabulary for the learning set (hk 9292): three concepts, two
-- breakout entry rules and the projection target. Only CHECKs widen: no column,
-- table or grant changes, and no stored row changes. The entry_ladder CHECK from
-- 0022 still allows a ladder with limit_at_level only.
ALTER TABLE factortrail.criterion_versions
    DROP CONSTRAINT criterion_versions_concept_check,
    ADD CONSTRAINT criterion_versions_concept_check CHECK (concept IN ('fakeout', 'order_block', 'fvg',
        'liquidity_sweep', 'adam_eve', 'diamond', 'cup_handle', 'head_shoulders', 'trendline',
        'channel', 'double', 'trap')),
    DROP CONSTRAINT criterion_versions_entry_rule_check,
    ADD CONSTRAINT criterion_versions_entry_rule_check CHECK (entry_rule IN ('retest', 'close_back_inside',
        'limit_at_level', 'breakout_touch', 'close_beyond'));

-- IS TRUE: a missing anchor compares as NULL, which a CHECK would let through.
CREATE OR REPLACE FUNCTION factortrail.criterion_targets_ok(targets jsonb) RETURNS boolean
LANGUAGE sql IMMUTABLE STRICT
AS $$
    SELECT CASE
        WHEN targets = '{"kind":"opposite_level"}'::jsonb THEN true
        WHEN targets ->> 'kind' = 'r_multiple' AND jsonb_typeof(targets -> 'r_multiples') = 'array' THEN
            targets - 'kind' - 'r_multiples' = '{}'::jsonb
            AND jsonb_array_length(targets -> 'r_multiples') BETWEEN 1 AND 20
            AND NOT jsonb_path_exists(targets -> 'r_multiples', '$[*] ? (@.type() != "number" || @ <= 0)')
        WHEN targets ->> 'kind' = 'projection' AND jsonb_typeof(targets -> 'multiples') = 'array' THEN
            (targets - 'kind' - 'multiples' - 'anchor' = '{}'::jsonb
                AND targets -> 'anchor' IN ('"neckline"'::jsonb, '"breakout_level"'::jsonb,
                    '"pattern_low"'::jsonb, '"pattern_high"'::jsonb)
                AND jsonb_array_length(targets -> 'multiples') BETWEEN 1 AND 4
                AND NOT EXISTS (
                    SELECT 1 FROM jsonb_array_elements(targets -> 'multiples') AS multiples(value)
                    WHERE CASE WHEN jsonb_typeof(value) = 'number'
                        THEN value <= '0'::jsonb OR value > '5'::jsonb
                        ELSE true END
                )) IS TRUE
        ELSE false END
$$;
