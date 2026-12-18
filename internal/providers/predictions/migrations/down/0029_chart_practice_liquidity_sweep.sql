LOCK TABLE factortrail.chart_practice_liquidity_sweep IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_liquidity_sweep) THEN
        RAISE EXCEPTION 'liquidity sweep practice migration cannot be reversed while records exist';
    END IF;
END
$$;
DROP TABLE factortrail.chart_practice_liquidity_sweep;
