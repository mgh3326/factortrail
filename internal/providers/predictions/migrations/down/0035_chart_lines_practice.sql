LOCK TABLE factortrail.chart_practice_lines IN ACCESS EXCLUSIVE MODE;
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM factortrail.chart_practice_lines) THEN
        RAISE EXCEPTION 'practice chart lines migration cannot be reversed while records exist'
            USING ERRCODE = 'restrict_violation';
    END IF;
END
$$;
DROP TABLE factortrail.chart_practice_lines;
DROP FUNCTION factortrail.chart_practice_lines_stamp();
DROP FUNCTION factortrail.chart_practice_lines_retire_only();
DROP FUNCTION factortrail.chart_practice_lines_no_delete();
