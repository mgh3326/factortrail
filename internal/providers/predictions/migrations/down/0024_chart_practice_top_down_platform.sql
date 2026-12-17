LOCK TABLE factortrail.chart_practice_top_down IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_top_down WHERE platform IS NOT NULL) THEN
        RAISE EXCEPTION '0024_chart_practice_top_down_platform cannot be reversed with tagged practice history';
    END IF;
END
$$;
ALTER TABLE factortrail.chart_practice_top_down DROP COLUMN platform;
