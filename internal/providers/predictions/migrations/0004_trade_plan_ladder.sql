-- Optional entry ladder on a trade plan (hk 8863): the entry zone split into
-- limit levels, each with the share of the position it takes, for example 25%
-- at the top of an order block, 25% in the middle and 50% at the bottom.
--
-- Additive and nullable: a plan written before this migration, or without a
-- ladder, keeps both columns NULL and is scored exactly as before. The columns
-- sit on the existing append-only table, so the row trigger that refuses an
-- UPDATE or DELETE covers them too, and the table-level SELECT and INSERT the
-- serve role already holds on factortrail.trade_plans covers the new columns:
-- no new table, so no new GRANT. The CHECK function below is created by the
-- owner like every function of this schema and is executable by PUBLIC (this
-- file revokes nothing), which is how the serve role's INSERT evaluates it.

ALTER TABLE factortrail.trade_plans
    ADD COLUMN ladder_prices  numeric[],
    ADD COLUMN ladder_weights numeric[];

-- True for a plan without a ladder. Otherwise: touch rule, one to five levels
-- as two flat arrays of the same length, no NULLs, distinct positive prices
-- inside or at [zone_low, zone_high], positive weights summing to exactly one.
CREATE FUNCTION factortrail.trade_plan_ladder_ok(
    zone_low numeric, zone_high numeric, entry_rule text, prices numeric[], weights numeric[])
RETURNS boolean
LANGUAGE sql
IMMUTABLE
AS $$
    SELECT CASE
        WHEN prices IS NULL AND weights IS NULL THEN true
        WHEN prices IS NULL OR weights IS NULL THEN false
        WHEN entry_rule <> 'touch' THEN false
        WHEN COALESCE(array_ndims(prices), 0) <> 1 OR COALESCE(array_ndims(weights), 0) <> 1 THEN false
        WHEN cardinality(prices) NOT BETWEEN 1 AND 5 OR cardinality(prices) <> cardinality(weights) THEN false
        WHEN array_position(prices, NULL::numeric) IS NOT NULL OR array_position(weights, NULL::numeric) IS NOT NULL THEN false
        ELSE
            (SELECT bool_and(p > 0 AND p >= zone_low AND p <= zone_high) FROM unnest(prices) AS p)
            AND (SELECT bool_and(w > 0) FROM unnest(weights) AS w)
            AND (SELECT count(DISTINCT p) FROM unnest(prices) AS p) = cardinality(prices)
            AND (SELECT sum(w) FROM unnest(weights) AS w) = 1
    END
$$;

ALTER TABLE factortrail.trade_plans
    ADD CONSTRAINT trade_plans_ladder CHECK (
        factortrail.trade_plan_ladder_ok(entry_low, entry_high, entry_rule, ladder_prices, ladder_weights));
