LOCK TABLE factortrail.chart_practice_top_down IN ACCESS EXCLUSIVE MODE;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_top_down) THEN
        RAISE EXCEPTION 'chart_practice_top_down migration cannot be reversed while rows exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;

DROP TABLE factortrail.chart_practice_top_down;
