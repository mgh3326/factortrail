LOCK TABLE factortrail.chart_practice_structure IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_structure) THEN
        RAISE EXCEPTION 'structure practice migration cannot be reversed while records exist';
    END IF;
END
$$;
DROP TABLE factortrail.chart_practice_structure;
